package ui

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/platform/observe"
)

func TestV0101RunSetKeyFromStdinWithMemoryStore(t *testing.T) {
	mem := config.NewMemorySecretStore()
	origFactory := setKeyStoreFactory
	setKeyStoreFactory = func() config.SecretStore { return mem }
	t.Cleanup(func() { setKeyStoreFactory = origFactory })

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cs, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	baseCfg := config.DefaultConfig()
	baseCfg.Provider.Active = config.ProviderMock
	if err := cs.Save(baseCfg); err != nil {
		t.Fatalf("cs.Save: %v", err)
	}

	// 1. Valid openai key activates ProviderMock -> ProviderOpenAI with zero secret leakage.
	const secretOpenAI = "sk-unit-secret-openai-123456"
	var stdout, stderr bytes.Buffer
	code := RunSetKeyFromStdin("openai", cfgPath, strings.NewReader(secretOpenAI+"\n"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	if strings.Contains(stdout.String(), secretOpenAI) || strings.Contains(stderr.String(), secretOpenAI) {
		t.Fatalf("secret leaked in output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "stored credential slot=provider.openai.api_key (provider=openai)") {
		t.Fatalf("unexpected confirmation message: %q", stdout.String())
	}
	got, err := mem.Get(config.SecretKeyOpenAIAPIKey)
	if err != nil || string(got) != secretOpenAI {
		t.Fatalf("stored secret mismatch: err=%v len=%d", err, len(got))
	}
	res, err := cs.Load()
	if err != nil || res.Config.Provider.Active != config.ProviderOpenAI {
		t.Fatalf("expected ProviderMock -> ProviderOpenAI, got active=%q err=%v", res.Config.Provider.Active, err)
	}

	// 2. Setting a non-active provider does NOT clobber explicit ProviderOpenAI.
	stdout.Reset()
	stderr.Reset()
	const secretGemini = "AIzaSyUnitTestGeminiKey999"
	code = RunSetKeyFromStdin("google", cfgPath, strings.NewReader(secretGemini+"\r\n"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0 for google alias, got %d (stderr=%s)", code, stderr.String())
	}
	if strings.Contains(stdout.String(), secretGemini) || strings.Contains(stderr.String(), secretGemini) {
		t.Fatalf("secret leaked in output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	res, err = cs.Load()
	if err != nil || res.Config.Provider.Active != config.ProviderOpenAI {
		t.Fatalf("expected existing ProviderOpenAI preserved, got %q", res.Config.Provider.Active)
	}

	// 3. Local slot lemonade keeps ProviderMock unchanged on a fresh config.
	localCfgPath := filepath.Join(t.TempDir(), "local.json")
	lcs, _ := config.NewStore(localCfgPath)
	_ = lcs.Save(config.DefaultConfig())
	stdout.Reset()
	stderr.Reset()
	code = RunSetKeyFromStdin("lemonade", localCfgPath, strings.NewReader("local-token-abc\n"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0 for lemonade, got %d (stderr=%s)", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "local-token-abc") {
		t.Fatalf("local token leaked to stdout")
	}
	lres, _ := lcs.Load()
	if lres.Config.Provider.Active != config.ProviderMock {
		t.Fatalf("local slot must not overwrite ProviderMock, got %q", lres.Config.Provider.Active)
	}

	// 4. Empty, whitespace, oversize, and unsafe arg fail closed.
	for _, tc := range []struct {
		name     string
		provider string
		in       string
	}{
		{"empty", "openai", ""},
		{"whitespace", "openai", "   \r\n"},
		{"oversize", "openai", strings.Repeat("x", config.MaxSecretSize+1)},
		{"unsafe_arg", "sk-leaked-in-ui-arg", "secret"},
		{"unknown", "unknown-vendor", "secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			c := RunSetKeyFromStdin(tc.provider, cfgPath, strings.NewReader(tc.in), &stdout, &stderr)
			if c != 2 {
				t.Fatalf("%s: expected exit 2, got %d (stderr=%s)", tc.name, c, stderr.String())
			}
			if tc.name == "unsafe_arg" && strings.Contains(stderr.String(), tc.provider) {
				t.Fatalf("stderr leaked unsafe provider arg: %s", stderr.String())
			}
		})
	}
}

func TestV0101CollectDoctorFixCommands(t *testing.T) {
	linuxCmds := collectDoctorFixCommands(doctorFixInput{
		goos:            "linux",
		configValid:     true,
		linuxSession:    observe.LinuxSessionWaylandGNOME,
		devInputPresent: true,
		devInputOK:      false,
		layerShellOK:    false,
		waylandPortalOK: false,
	})
	for _, want := range []string{
		"sudo usermod -aG input $USER && newgrp input",
		"systemctl --user status xdg-desktop-portal",
	} {
		if !slices.Contains(linuxCmds, want) {
			t.Fatalf("linux fix_commands missing %q: %v", want, linuxCmds)
		}
	}
	foundLayerShell := false
	for _, c := range linuxCmds {
		if strings.Contains(c, "gtk4-layer-shell") {
			foundLayerShell = true
		}
	}
	if !foundLayerShell {
		t.Fatalf("linux fix_commands missing gtk4-layer-shell hint: %v", linuxCmds)
	}

	headlessCmds := collectDoctorFixCommands(doctorFixInput{
		goos:         "linux",
		configValid:  true,
		linuxSession: observe.LinuxSessionHeadless,
		layerShellOK: true,
	})
	if !slices.Contains(headlessCmds, "export WAYLAND_DISPLAY=wayland-0") {
		t.Fatalf("headless linux fix_commands missing WAYLAND_DISPLAY hint: %v", headlessCmds)
	}

	darwinCmds := collectDoctorFixCommands(doctorFixInput{
		goos:            "darwin",
		configValid:     true,
		screenRecording: string(mygoadapter.PermissionDenied),
		microphone:      string(mygoadapter.PermissionDenied),
		axTrusted:       false,
	})
	for _, want := range []string{
		`tccutil reset ScreenCapture com.webcasa.divemakeup && open "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"`,
		`open "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"`,
		`open "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone"`,
	} {
		if !slices.Contains(darwinCmds, want) {
			t.Fatalf("darwin fix_commands missing %q: %v", want, darwinCmds)
		}
	}

	winCmds := collectDoctorFixCommands(doctorFixInput{
		goos:        "windows",
		configValid: false,
		microphone:  string(mygoadapter.PermissionDenied),
	})
	if !slices.Contains(winCmds, "start ms-settings:privacy-microphone") {
		t.Fatalf("windows fix_commands missing microphone hint: %v", winCmds)
	}
	foundWinCfg := false
	for _, c := range winCmds {
		if strings.Contains(c, "config.json.bak") {
			foundWinCfg = true
		}
	}
	if !foundWinCfg {
		t.Fatalf("windows fix_commands missing corrupt config backup hint: %v", winCmds)
	}
}
