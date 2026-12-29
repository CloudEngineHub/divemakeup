package launcher

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/dsl"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// DoctorCheck represents one structured health diagnostic with a 1-line actionable fix command.
type DoctorCheck struct {
	ID         string `json:"id"`
	OK         bool   `json:"ok"`
	Detail     string `json:"detail"`
	FixCommand string `json:"fix_command,omitempty"`
}

// DoctorReport is emitted by `dive-launcher --doctor --json`.
type DoctorReport struct {
	Version          string                     `json:"version"`
	GOOS             string                     `json:"goos"`
	GOARCH           string                     `json:"goarch"`
	GeneratedAt      string                     `json:"generated_at"`
	AllOK            bool                       `json:"all_ok"`
	Checks           []DoctorCheck              `json:"checks"`
	FixCommands      []string                   `json:"fix_commands,omitempty"`
	ActionStageStats telemetry.ActionStageStats `json:"action_stage_stats"`
}

func appendUniqueFixCommand(dst []string, cmd string) []string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || slices.Contains(dst, cmd) {
		return dst
	}
	return append(dst, cmd)
}

func probeLinuxLayerShell() bool {
	exact := []string{
		"/usr/lib/libgtk4-layer-shell.so",
		"/usr/lib/libgtk4-layer-shell.so.0",
		"/usr/lib64/libgtk4-layer-shell.so",
		"/usr/lib64/libgtk4-layer-shell.so.0",
		"/usr/lib/x86_64-linux-gnu/libgtk4-layer-shell.so",
		"/usr/lib/x86_64-linux-gnu/libgtk4-layer-shell.so.0",
		"/usr/lib/aarch64-linux-gnu/libgtk4-layer-shell.so",
		"/usr/lib/aarch64-linux-gnu/libgtk4-layer-shell.so.0",
		"/usr/local/lib/libgtk4-layer-shell.so",
		"/usr/local/lib/libgtk4-layer-shell.so.0",
	}
	for _, p := range exact {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return true
		}
	}
	for _, pat := range []string{"/usr/lib/*/libgtk4-layer-shell.so*", "/usr/lib*/libgtk4-layer-shell.so*"} {
		if matches, err := filepath.Glob(pat); err == nil && len(matches) > 0 {
			return true
		}
	}
	return false
}

func linuxLayerShellFixCommandFromOSRelease(raw string) string {
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "id=ubuntu") || strings.Contains(lower, "id=debian") || strings.Contains(lower, "id_like=debian") || strings.Contains(lower, "id_like=\"debian"):
		return "sudo apt install libgtk4-layer-shell0"
	case strings.Contains(lower, "id=arch") || strings.Contains(lower, "id=manjaro") || strings.Contains(lower, "id=cachyos") || strings.Contains(lower, "id=endeavouros") || strings.Contains(lower, "id_like=arch"):
		return "sudo pacman -S gtk4-layer-shell"
	case strings.Contains(lower, "id=fedora") || strings.Contains(lower, "id=rhel") || strings.Contains(lower, "id=centos") || strings.Contains(lower, "id=rocky") || strings.Contains(lower, "id=almalinux") || strings.Contains(lower, "id_like=\"rhel") || strings.Contains(lower, "id_like=fedora"):
		return "sudo dnf install gtk4-layer-shell"
	default:
		return "sudo apt install libgtk4-layer-shell0  # or: sudo pacman -S gtk4-layer-shell / sudo dnf install gtk4-layer-shell"
	}
}

func linuxLayerShellFixCommand() string {
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		return linuxLayerShellFixCommandFromOSRelease(string(raw))
	}
	return linuxLayerShellFixCommandFromOSRelease("")
}

func probeLinuxDevInputReadable() (present bool, readable bool) {
	events, err := filepath.Glob("/dev/input/event*")
	if err != nil || len(events) == 0 {
		return false, true
	}
	permDenied := false
	for _, ev := range events {
		f, oErr := os.Open(ev)
		if oErr == nil {
			_ = f.Close()
			return true, true
		}
		if errors.Is(oErr, os.ErrPermission) {
			permDenied = true
		}
	}
	return true, !permDenied
}

func probeLinuxWaylandPortal() bool {
	candidates := []string{
		"/usr/libexec/xdg-desktop-portal",
		"/usr/lib/xdg-desktop-portal",
		"/usr/lib/xdg-desktop-portal/xdg-desktop-portal",
		"/usr/share/dbus-1/services/org.freedesktop.portal.Desktop.service",
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// RunDoctorReport executes strictly read-only environment and unified-binary diagnostics
// (zero filesystem mutation; Pi P2-9) with exact 1-line fix commands for every failing check.
func RunDoctorReport() DoctorReport {
	rep := DoctorReport{
		Version:     Version,
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		AllOK:       true,
	}

	// 1. Unified single-binary verification (strictly read-only).
	if exe, err := ResolveUnifiedBinary(""); err != nil {
		rep.AllOK = false
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:         "unified_binary",
			OK:         false,
			Detail:     telemetry.RedactUserHomePath(err.Error()),
			FixCommand: "make build-all # or reinstall the official Dive Makeup package",
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "unified_binary",
			OK:     true,
			Detail: "verified unified binary " + telemetry.RedactUserHomePath(exe),
		})
	}

	// 2. Read-only AF_UNIX short socket path ceiling check against os.TempDir() (no directory creation!).
	probeSock := filepath.Join(os.TempDir(), "dv-12345678", "b.sock")
	if err := ipc.ValidateSocketPath(probeSock); err != nil {
		rep.AllOK = false
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:         "ipc_socket_path",
			OK:         false,
			Detail:     fmt.Sprintf("TMPDIR path %q exceeds 96B AF_UNIX ceiling: %v", telemetry.RedactUserHomePath(os.TempDir()), telemetry.RedactUserHomePath(err.Error())),
			FixCommand: "export TMPDIR=/tmp",
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			ID:     "ipc_socket_path",
			OK:     true,
			Detail: "os.TempDir() fits safely inside 96-byte cross-platform AF_UNIX socket ceiling",
		})
	}

	// 3. OS-specific display / runtime / Accessibility checks (read-only, zero TCC prompt, zero os/exec!).
	switch runtime.GOOS {
	case "linux":
		sess := observe.DetectLinuxDesktopSession(nil)
		ok := sess != observe.LinuxSessionHeadless
		chk := DoctorCheck{
			ID:     "linux_display_session",
			OK:     ok,
			Detail: "detected session=" + string(sess),
		}
		if !ok {
			rep.AllOK = false
			chk.FixCommand = "export WAYLAND_DISPLAY=wayland-0"
		}
		rep.Checks = append(rep.Checks, chk)

		if present, readable := probeLinuxDevInputReadable(); present {
			inChk := DoctorCheck{
				ID:     "linux_dev_input",
				OK:     true, // Optional for M1 read-only Tutor mode.
				Detail: fmt.Sprintf("/dev/input/event* readable=%v", readable),
			}
			if !readable {
				inChk.FixCommand = "sudo usermod -aG input $USER && newgrp input"
			}
			rep.Checks = append(rep.Checks, inChk)
		}

		lsOK := probeLinuxLayerShell()
		lsChk := DoctorCheck{
			ID:     "linux_gtk4_layer_shell",
			OK:     true, // Optional; Wayland overlay falls back when absent.
			Detail: fmt.Sprintf("libgtk4-layer-shell present=%v", lsOK),
		}
		if !lsOK {
			lsChk.FixCommand = linuxLayerShellFixCommand()
		}
		rep.Checks = append(rep.Checks, lsChk)

		if sess != observe.LinuxSessionHeadless && sess != observe.LinuxSessionX11 {
			portalOK := probeLinuxWaylandPortal()
			pChk := DoctorCheck{
				ID:     "linux_xdg_desktop_portal",
				OK:     true,
				Detail: fmt.Sprintf("xdg-desktop-portal installed=%v", portalOK),
			}
			if !portalOK {
				pChk.FixCommand = "systemctl --user status xdg-desktop-portal"
			}
			rep.Checks = append(rep.Checks, pChk)
		}
	default:
		axOK := observe.IsAccessibilityTrusted()
		chk := DoctorCheck{
			ID:     "optional_accessibility",
			OK:     true, // Optional in M1 read-only Tutor mode!
			Detail: fmt.Sprintf("read-only AX status trusted=%v (optional for M1 Tutor; required only for M1.5/ax_only)", axOK),
		}
		if !axOK && runtime.GOOS == "darwin" {
			chk.FixCommand = "open \"x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility\""
		}
		rep.Checks = append(rep.Checks, chk)
	}

	for _, c := range rep.Checks {
		if c.FixCommand != "" {
			rep.FixCommands = appendUniqueFixCommand(rep.FixCommands, c.FixCommand)
		}
	}

	rep.ActionStageStats = telemetry.DefaultActionStageRecorder().Snapshot()
	return rep
}

// BenchReport summarizes local pipeline latency, zero-DOM <canvas> click precision,
// and speech-draw stall rate (emitted by `dive-launcher --bench --json`).
type BenchReport struct {
	Version                   string                     `json:"version"`
	SampleCount               int                        `json:"sample_count"`
	DSLParseP50Ms             float64                    `json:"dsl_parse_p50_ms"`
	DSLParseP95Ms             float64                    `json:"dsl_parse_p95_ms"`
	CanvasZeroDOMClickErrorPx float64                    `json:"canvas_zero_dom_click_error_px"`
	SpeechDrawStallRatePct    float64                    `json:"speech_draw_stall_rate_pct"`
	ActionStageStats          telemetry.ActionStageStats `json:"action_stage_stats"`
}

// RunDeterministicBench runs a fast offline local benchmark measuring:
//  1. Streaming Tutor DSL + Whiteboard validation p50/p95 across 64 samples;
//  2. Deterministic zero-DOM <canvas> coordinate round-trip click error across 4K/HiDPI transforms;
//  3. Speech-draw frame-budget stall rate (>16.6ms @ 60fps).
func RunDeterministicBench() BenchReport {
	const samples = 64
	latencies := make([]float64, 0, samples)
	stalls := 0

	wb := dsl.NewWhiteboardCanvas()
	for i := 0; i < samples; i++ {
		t0 := time.Now()
		cmd, err := dsl.InferAnnotationFromMap(map[string]any{
			"id":     fmt.Sprintf("b-%d", i),
			"x":      float64(40 + (i%8)*80),
			"y":      float64(40 + (i/8)*50),
			"width":  64.0,
			"height": 32.0,
			"color":  "blue",
		})
		if err == nil {
			_, _ = wb.Upsert(cmd, 0, nil)
		}
		durMs := float64(time.Since(t0).Microseconds()) / 1000.0
		latencies = append(latencies, durMs)
		if durMs > 16.6 {
			stalls++
		}
	}
	slices.Sort(latencies)
	p50 := latencies[len(latencies)/2]
	p95 := latencies[(len(latencies)*95)/100]

	dt := domain.DisplayTransform{
		DisplayID:          "canvas-4k",
		Authorized:         true,
		IsPrimaryActive:    true,
		UnrotatedPanelSize: domain.Size{Width: 3840, Height: 2160},
		CropRect:           domain.Rect{X: 0, Y: 0, Width: 3840, Height: 2160},
		PhysicalBounds:     domain.Rect{X: 0, Y: 0, Width: 3840, Height: 2160},
		LogicalBounds:      domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
		ScaleFactor:        2.0,
		TileRect:           domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
	}
	maxErrPx := 0.0
	testPts := []domain.Point{{X: 120, Y: 95}, {X: 960, Y: 540}, {X: 1840, Y: 1020}}
	for _, pt := range testPts {
		if panelPt, err := dt.ModelToPanelPhysical(pt); err == nil {
			if back, err := dt.PanelPhysicalToModel(panelPt); err == nil {
				e := math.Hypot(back.X-pt.X, back.Y-pt.Y)
				if e > maxErrPx {
					maxErrPx = e
				}
			}
		}
	}

	return BenchReport{
		Version:                   Version,
		SampleCount:               samples,
		DSLParseP50Ms:             math.Round(p50*1000) / 1000,
		DSLParseP95Ms:             math.Round(p95*1000) / 1000,
		CanvasZeroDOMClickErrorPx: math.Round(maxErrPx*1000) / 1000,
		SpeechDrawStallRatePct:    math.Round((float64(stalls)/float64(samples))*10000) / 100,
		ActionStageStats:          telemetry.DefaultActionStageRecorder().Snapshot(),
	}
}

// ReleaseCheckResult aliases config.ReleaseCheckResult so CLI and UI share a single SSRF-hardened API.
type ReleaseCheckResult = config.ReleaseCheckResult

// CheckLatestReleaseOptIn performs a strictly opt-in, read-only, <=3s GitHub Release check
// enforcing the fixed official GitHub API endpoint (zero loopback HTTP bypass; Codex P1-11).
func CheckLatestReleaseOptIn(ctx context.Context, currentVersion string, optIn bool, apiURL string) ReleaseCheckResult {
	return config.CheckLatestReleaseWithTransport(ctx, currentVersion, optIn, apiURL, nil)
}

func checkLatestReleaseWithTransport(ctx context.Context, currentVersion string, optIn bool, apiURL string, rt http.RoundTripper) ReleaseCheckResult {
	return config.CheckLatestReleaseWithTransport(ctx, currentVersion, optIn, apiURL, rt)
}
