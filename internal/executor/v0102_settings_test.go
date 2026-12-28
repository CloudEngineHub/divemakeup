//go:build linux

package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestLinuxExecutorSystemSettingsFallbackAndValidation(t *testing.T) {
	tmp := t.TempDir()
	logFile := filepath.Join(tmp, "calls.log")

	// Missing gnome-control-center should fall through cleanly to systemsettings.
	sysSettingsBin := filepath.Join(tmp, "systemsettings")
	script := "#!/bin/sh\necho \"$0 $@\" >> \"" + logFile + "\"\nexit 0\n"
	if err := os.WriteFile(sysSettingsBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake systemsettings: %v", err)
	}
	t.Setenv("PATH", tmp)

	exec := newLinuxExecutorWithBackend(Options{}, nil)
	out, _, err := exec.ExecuteWithProgress(context.Background(), domain.Action{
		Kind: domain.ActionOpenApp,
		Text: "wifi settings",
	})
	if err != nil || out != domain.OutcomeSubmitted {
		t.Fatalf("ExecuteWithProgress(wifi settings) = (%v, %v), want OutcomeSubmitted", out, err)
	}
	var got string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, readErr := os.ReadFile(logFile)
		if readErr == nil && strings.TrimSpace(string(raw)) != "" {
			got = strings.TrimSpace(string(raw))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.HasSuffix(got, "systemsettings kcm_networkmanagement") {
		t.Fatalf("unexpected invoked command: %q", got)
	}

	// Unknown settings.* topic must be rejected before invoking any binary.
	out, _, err = exec.ExecuteWithProgress(context.Background(), domain.Action{
		Kind: domain.ActionOpenApp,
		Text: "settings.evil",
	})
	if err == nil || out != domain.OutcomeRejected {
		t.Fatalf("ExecuteWithProgress(settings.evil) = (%v, %v), want OutcomeRejected", out, err)
	}

	// Empty PATH should fail with [open_app_not_found].
	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	out, _, err = exec.ExecuteWithProgress(context.Background(), domain.Action{
		Kind: domain.ActionOpenApp,
		Text: "settings.wifi",
	})
	if err == nil || out != domain.OutcomeFailed || !strings.Contains(err.Error(), "[open_app_not_found]") {
		t.Fatalf("ExecuteWithProgress(settings.wifi) with empty PATH = (%v, %v), want OutcomeFailed [open_app_not_found]", out, err)
	}
}

func TestLinuxExecutorSystemSettingsAsyncDoesNotBlockOrKill(t *testing.T) {
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatalf("resolve sleep binary: %v", err)
	}
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "settings.pid")
	gccBin := filepath.Join(tmp, "gnome-control-center")
	script := "#!/bin/sh\necho $$ > \"" + pidFile + "\"\nexec \"" + sleepPath + "\" 10\n"
	if err := os.WriteFile(gccBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gnome-control-center: %v", err)
	}
	t.Setenv("PATH", tmp)

	e := newLinuxExecutorWithBackend(Options{}, nil)
	start := time.Now()
	out, _, err := e.ExecuteWithProgress(context.Background(), domain.Action{
		Kind: domain.ActionOpenApp,
		Text: "settings.wifi",
	})
	elapsed := time.Since(start)
	if err != nil || out != domain.OutcomeSubmitted {
		t.Fatalf("ExecuteWithProgress(settings.wifi) = (%v, %v), want OutcomeSubmitted", out, err)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("ExecuteWithProgress(settings.wifi) took %v, want < 500ms", elapsed)
	}

	var pid int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, readErr := os.ReadFile(pidFile)
		if readErr == nil {
			s := strings.TrimSpace(string(raw))
			if parsed, parseErr := strconv.Atoi(s); parseErr == nil && parsed > 0 {
				pid = parsed
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid <= 0 {
		t.Fatalf("timed out waiting for fake gnome-control-center PID in %s", pidFile)
	}
	t.Cleanup(func() {
		if proc, findErr := os.FindProcess(pid); findErr == nil {
			_ = proc.Kill()
		}
	})

	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("expected spawned gnome-control-center (pid %d) to stay alive, signal 0 error: %v", pid, err)
	}
}
