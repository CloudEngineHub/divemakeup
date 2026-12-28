package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/launcher"
)

func TestV0101DoctorJSONFixCommandsSchema(t *testing.T) {
	rep := launcher.RunDoctorReport()
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal DoctorReport: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal DoctorReport JSON: %v", err)
	}
	for _, req := range []string{"version", "goos", "goarch", "generated_at", "all_ok", "checks"} {
		if _, ok := parsed[req]; !ok {
			t.Fatalf("DoctorReport JSON missing required field %q: %s", req, string(raw))
		}
	}
	if fc, ok := parsed["fix_commands"]; ok {
		if _, isSlice := fc.([]any); !isSlice {
			t.Fatalf("fix_commands must be JSON array, got %T", fc)
		}
	}
	// Verify every non-empty check FixCommand appears in top-level FixCommands.
	topSet := make(map[string]bool, len(rep.FixCommands))
	for _, c := range rep.FixCommands {
		topSet[c] = true
	}
	for _, chk := range rep.Checks {
		if chk.FixCommand != "" && !topSet[chk.FixCommand] {
			t.Fatalf("check %q fix_command %q missing from top-level fix_commands: %+v", chk.ID, chk.FixCommand, rep.FixCommands)
		}
	}
}

func TestV0101RunSetKeyCLIFailClosedAndZeroArgvLeak(t *testing.T) {
	// 1. Extra arg or secret-like provider arg must fail closed without echoing the secret.
	badCases := []struct {
		name     string
		provider string
		extra    int
		secret   string
	}{
		{"extra_arg", "openai", 1, "extra-secret-arg-xyz"},
		{"sk_prefix", "sk-leaked-in-arg-987", 0, "sk-leaked-in-arg-987"},
		{"aiza_prefix", "AIzaSyLeakedSecret123", 0, "AIzaSyLeakedSecret123"},
		{"ghp_prefix", "ghp_leakedToken123456", 0, "ghp_leakedToken123456"},
		{"equals", "openai=sk-inline-123", 0, "sk-inline-123"},
		{"colon", "openai:sk-inline-456", 0, "sk-inline-456"},
		{"whitespace", "openai sk-inline-789", 0, "sk-inline-789"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			called := false
			code := runSetKeyCLI(tc.provider, tc.extra, "", strings.NewReader("ignored\n"), &stderr, func([]string, []byte) int {
				called = true
				return 0
			})
			if code != 2 {
				t.Fatalf("expected exit 2, got %d (stderr=%s)", code, stderr.String())
			}
			if called {
				t.Fatalf("runDive must NOT be called for unsafe invocation")
			}
			if strings.Contains(stderr.String(), tc.secret) {
				t.Fatalf("stderr leaked secret %q: %s", tc.secret, stderr.String())
			}
		})
	}

	// 2. Empty and oversize stdin must fail closed.
	for _, tc := range []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"newlines_only", "\r\n\n"},
		{"oversize", strings.Repeat("a", config.MaxSecretSize+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			called := false
			code := runSetKeyCLI("openai", 0, "", strings.NewReader(tc.in), &stderr, func([]string, []byte) int {
				called = true
				return 0
			})
			if code != 2 || called {
				t.Fatalf("%s: expected exit 2 and no delegation, got code=%d called=%v stderr=%s", tc.name, code, called, stderr.String())
			}
		})
	}

	// 3. Valid stdin passes secret strictly via stdin slice, never argv.
	var gotArgs []string
	var gotSecret string
	var stderr bytes.Buffer
	const secretVal = "sk-test-stdin-only-998877"
	code := runSetKeyCLI("OpenAI", 0, "/tmp/test-config.json", strings.NewReader(secretVal+"\r\n"), &stderr, func(args []string, secret []byte) int {
		gotArgs = append([]string(nil), args...)
		gotSecret = string(secret)
		return 0
	})
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	wantArgs := []string{"-set-key", "openai", "-config", "/tmp/test-config.json"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("delegated args = %v, want %v", gotArgs, wantArgs)
	}
	for _, a := range gotArgs {
		if strings.Contains(a, secretVal) {
			t.Fatalf("secret leaked into argv: %v", gotArgs)
		}
	}
	if gotSecret != secretVal {
		t.Fatalf("stdin secret mismatch: got %d bytes, want %d", len(gotSecret), len(secretVal))
	}
}

func TestV0101DiveLauncherBlackboxDoctorAndSetKeyGuards(t *testing.T) {
	binName := "dive-launcher"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build dive-launcher failed: %v\n%s", err, string(out))
	}

	// --doctor --json emits valid JSON schema.
	var docStdout, docStderr bytes.Buffer
	docCmd := exec.Command(binPath, "--doctor", "--json")
	docCmd.Stdout = &docStdout
	docCmd.Stderr = &docStderr
	docErr := docCmd.Run()
	docOut := docStdout.Bytes()
	var docMap map[string]any
	if err := json.Unmarshal(docOut, &docMap); err != nil {
		t.Fatalf("--doctor --json invalid JSON: %v (runErr=%v)\nstdout=%s\nstderr=%s", err, docErr, string(docOut), docStderr.String())
	}
	if _, ok := docMap["checks"]; !ok {
		t.Fatalf("--doctor --json missing checks: %s", string(docOut))
	}

	// --set-key openai extra-secret-arg must reject without echoing extra-secret-arg.
	const extraSecret = "super-secret-extra-arg-0001"
	extraCmd := exec.Command(binPath, "--set-key", "openai", extraSecret)
	extraOut, err := extraCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit for extra secret arg, got 0 (out=%s)", string(extraOut))
	}
	if strings.Contains(string(extraOut), extraSecret) {
		t.Fatalf("output leaked extra secret arg: %s", string(extraOut))
	}

	// --set-key sk-leaked-in-arg must reject without echoing the key.
	const leakedKey = "sk-blackbox-leaked-key-0002"
	leakCmd := exec.Command(binPath, "--set-key", leakedKey)
	leakOut, err := leakCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit for sk- arg, got 0 (out=%s)", string(leakOut))
	}
	if strings.Contains(string(leakOut), leakedKey) {
		t.Fatalf("output leaked sk- arg: %s", string(leakOut))
	}
}
