//go:build !mas && !msstore

package runtimehost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/classic"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestS17MinimalChildEnvStripsAllSecretsAndFrameDeduper(t *testing.T) {
	rawEnv := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/alice",
		"LANG=en_US.UTF-8",
		"OPENAI_API_KEY=sk-proj-secret123",
		"ANTHROPIC_API_KEY=sk-ant-secret456",
		"GEMINI_API_KEY=AIzaSecret789",
		"QWENAI_DIVE_KEY=sk-qwen-secret",
		"CF_API_TOKEN=cf-secret",
		"GITHUB_TOKEN=ghp_secret",
		"CUSTOM_SECRET=topsecret",
	}
	clean := MinimalChildEnv(rawEnv)
	joined := strings.Join(clean, "\n")
	for _, forbidden := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "QWENAI_DIVE_KEY", "CF_API_TOKEN", "GITHUB_TOKEN", "CUSTOM_SECRET", "sk-proj-", "sk-ant-", "AIza"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("S17 FAIL: secret env leaked into MinimalChildEnv: %q", forbidden)
		}
	}
	if !strings.Contains(joined, "PATH=/usr/bin:/bin") || !strings.Contains(joined, "HOME=/home/alice") {
		t.Fatalf("expected baseline PATH/HOME preserved, got %q", joined)
	}

	// Verify Codex read-only flags explicitly lock sandbox + disable shell/web/apps.
	args := strings.Join(CodexReadOnlyArgs(), " ")
	for _, must := range []string{`sandbox_mode="read-only"`, `web_search="disabled"`, `features.shell_tool=false`, `features.apps=false`} {
		if !strings.Contains(args, must) {
			t.Fatalf("S17 FAIL: CodexReadOnlyArgs missing mandatory safety flag %q", must)
		}
	}

	// Verify SHA-256 frame deduplication.
	ded := &FrameDeduper{}
	h1, dup1 := ded.CheckAndMark([]byte("frame-A"))
	h2, dup2 := ded.CheckAndMark([]byte("frame-A"))
	h3, dup3 := ded.CheckAndMark([]byte("frame-B"))
	if dup1 || !dup2 || dup3 || h1 != h2 || h2 == h3 {
		t.Fatalf("unexpected deduper behavior: dup=(%v,%v,%v)", dup1, dup2, dup3)
	}
}

func TestS18ClaudeCLIBridgeFailsClosedWithoutToolLockAndRunsReadOnlyWhenSupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on Unix/Linux/macOS")
	}
	dir := t.TempDir()

	// 1. Unsafe CLI lacking --tools flag MUST fail closed!
	unsafeBin := filepath.Join(dir, "fake-claude-unsafe")
	if err := os.WriteFile(unsafeBin, []byte("#!/bin/sh\necho 'usage: claude --print'\n"), 0o755); err != nil {
		t.Fatalf("write unsafe stub: %v", err)
	}
	unsafeBridge := &ClaudeCLIBridge{BinaryPath: unsafeBin}
	if _, err := unsafeBridge.PlanOnce(context.Background(), "hello"); !errors.Is(err, ErrCLIToolLockUnsupported) {
		t.Fatalf("S18 FAIL: expected ErrCLIToolLockUnsupported for CLI without --tools, got %v", err)
	}

	// 2. Safe CLI supporting all mandatory read-only lock flags MUST succeed with stripped env & 0500 cwd!
	safeBin := filepath.Join(dir, "fake-claude-safe")
	script := `#!/bin/sh
if [ "$1" = "--help" ]; then
  echo "usage: claude --print --tools <list> --permission-mode <mode> --strict-mcp-config --mcp-config <file> --disable-slash-commands --output-format json"
  exit 0
fi
if [ -n "$OPENAI_API_KEY" ]; then
  echo "LEAKED_ENV" >&2
  exit 9
fi
# Ensure --tools "", --strict-mcp-config, --mcp-config, and --disable-slash-commands were passed
found_empty_tools=0
found_strict=0
found_noslash=0
mcp_file=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--tools" ] && [ -z "$arg" ]; then
    found_empty_tools=1
  fi
  if [ "$prev" = "--mcp-config" ]; then
    mcp_file="$arg"
  fi
  if [ "$arg" = "--strict-mcp-config" ]; then
    found_strict=1
  fi
  if [ "$arg" = "--disable-slash-commands" ]; then
    found_noslash=1
  fi
  prev="$arg"
done
if [ "$found_empty_tools" -ne 1 ] || [ "$found_strict" -ne 1 ] || [ "$found_noslash" -ne 1 ] || [ -z "$mcp_file" ]; then
  echo "MISSING_MANDATORY_FLAGS" >&2
  exit 8
fi
# Ensure prompt arrived strictly via stdin (never argv; Pi P1-4)
STDIN_DATA="$(cat)"
if [ "$STDIN_DATA" != "--dangerous-flag summarize window" ]; then
  echo "MISSING_STDIN_PROMPT: $STDIN_DATA" >&2
  exit 7
fi
echo '{"result":"readonly plan ok"}'
`
	if err := os.WriteFile(safeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write safe stub: %v", err)
	}
	t.Setenv("OPENAI_API_KEY", "sk-proj-must-not-leak")
	safeBridge := &ClaudeCLIBridge{BinaryPath: safeBin}
	out, err := safeBridge.PlanOnce(context.Background(), "--dangerous-flag summarize window")
	if err != nil || out != "readonly plan ok" {
		t.Fatalf("S18 FAIL: expected clean read-only plan result, got out=%q err=%v", out, err)
	}
}

func TestV071CLIBridgeModelValidationAndUnsupportedFlagFailClosed(t *testing.T) {
	// 1. Unified validateModelID matches config.ValidateCLIBridgeModelID.
	for _, ok := range []string{"", "   ", "gpt-5-codex", "anthropic/claude-sonnet-4-5", strings.Repeat("m", 128)} {
		if err := validateModelID(ok); err != nil {
			t.Errorf("validateModelID(%q) unexpected error: %v", ok, err)
		}
	}
	badModels := []struct {
		name string
		val  string
	}{
		{"leading_dash", "-flag"},
		{"double_dash", "--model=x"},
		{"space", "gpt 5"},
		{"tab", "gpt\t5"},
		{"cr", "gpt\r5"},
		{"lf", "gpt\n5"},
		{"nbsp", "gpt\u00a05"},
		{"comma", "gpt-5,opus"},
		{"nul", "gpt\x005"},
		{"del", "gpt\x7f5"},
		{"too_long", strings.Repeat("m", 129)},
	}
	mgr := NewBridgeManager()
	for _, tc := range badModels {
		err := validateModelID(tc.val)
		if !errors.Is(err, config.ErrInvalidConfig) {
			t.Errorf("%s: validateModelID expected wrapped config.ErrInvalidConfig, got %v", tc.name, err)
		}
		resp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
			Action:  "turn",
			AgentID: "claude",
			ModelID: tc.val,
			Prompt:  "hello",
		})
		if resp.ErrorText == "" || resp.ModelUsed != "" {
			t.Errorf("%s: BridgeManager.Handle expected rejection with empty ModelUsed, got %+v", tc.name, resp)
		}
	}
	// Tier-2 without opt-in must still fail closed.
	t2Resp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
		Action:          "turn",
		AgentID:         "agy",
		ModelID:         "gemini-2.5-pro",
		Prompt:          "hello",
		AllowTier2OptIn: false,
	})
	if !strings.Contains(t2Resp.ErrorText, "opt-in") {
		t.Fatalf("expected tier-2 opt-in error, got %+v", t2Resp)
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on Unix/Linux/macOS")
	}

	// 2. Claude and Pi stubs WITHOUT --model flag MUST fail closed when ModelID is non-empty,
	// instead of silently dropping the requested model and returning ModelUsed.
	dir := t.TempDir()
	claudeNoModel := filepath.Join(dir, "fake-claude-nomodel")
	claudeScript := `#!/bin/sh
if [ "$1" = "--help" ]; then
  echo "usage: claude --print --tools <list> --permission-mode <mode> --strict-mcp-config --mcp-config <file> --disable-slash-commands --output-format json"
  exit 0
fi
cat >/dev/null
echo '{"result":"default claude ok"}'
`
	if err := os.WriteFile(claudeNoModel, []byte(claudeScript), 0o755); err != nil {
		t.Fatalf("write claude nomodel stub: %v", err)
	}
	piNoModel := filepath.Join(dir, "fake-pi-nomodel")
	piScript := `#!/bin/sh
if [ "$1" = "--help" ]; then
  echo "usage: pi --mode rpc --no-tools --no-extensions --no-mcp --no-session"
  exit 0
fi
read -r _line
echo '{"type":"response","id":"1","success":true}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"default pi ok"}}'
echo '{"type":"agent_end"}'
`
	if err := os.WriteFile(piNoModel, []byte(piScript), 0o755); err != nil {
		t.Fatalf("write pi nomodel stub: %v", err)
	}

	cb := &ClaudeCLIBridge{BinaryPath: claudeNoModel}
	if _, err := cb.Turn(context.Background(), "hello", "opus"); !errors.Is(err, ErrCLIModelUnsupported) {
		t.Fatalf("ClaudeCLIBridge.Turn with unsupported --model expected ErrCLIModelUnsupported, got %v", err)
	}
	pb := &PiRPCBridge{BinaryPath: piNoModel}
	if _, err := pb.Turn(context.Background(), "custom-model", "hello"); !errors.Is(err, ErrCLIModelUnsupported) {
		t.Fatalf("PiRPCBridge.Turn with unsupported --model expected ErrCLIModelUnsupported, got %v", err)
	}
	mgr.BinaryOverrides = map[string]string{
		"claude": claudeNoModel,
		"pi":     piNoModel,
	}
	for _, tc := range []struct {
		agent string
		want  string
	}{
		{"claude", "default claude ok"},
		{"pi", "default pi ok"},
	} {
		badResp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
			Action:  "turn",
			AgentID: tc.agent,
			ModelID: "custom-model",
			Prompt:  "hello",
		})
		if !strings.Contains(badResp.ErrorText, "--model") || badResp.ModelUsed != "" || badResp.ReplyText != "" {
			t.Fatalf("%s without --model should fail closed when ModelID is set, got %+v", tc.agent, badResp)
		}
		okResp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
			Action:  "turn",
			AgentID: tc.agent,
			ModelID: "",
			Prompt:  "hello",
		})
		if okResp.ErrorText != "" || okResp.ReplyText != tc.want {
			t.Fatalf("%s with empty ModelID should succeed using CLI default, got %+v", tc.agent, okResp)
		}
	}
}

func TestCLIBridgePlannerRetriesTextOnlyOnVisionUnsupported(t *testing.T) {
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 120, G: 180, B: 220, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	req := classic.PlanRequest{
		TaskID:  "t-vision-retry",
		Prompt:  "finish step",
		StepSeq: 1,
		Observation: domain.ObservationSnapshot{
			ObservationID: "obs-1",
			EncodedJPEG:   pngBuf.Bytes(),
		},
	}

	var calls []struct {
		prompt    string
		imgLen    int
		sha       string
		certified bool
	}
	planner := &cliBridgeClassicPlanner{
		agentID:   "mock-acp",
		modelID:   "default",
		sendImage: true,
		executeWithImageFunc: func(_ context.Context, _, _, prompt string, imagePNG []byte, imageSHA256 string, privacyCertified, _ bool) (string, error) {
			calls = append(calls, struct {
				prompt    string
				imgLen    int
				sha       string
				certified bool
			}{prompt: prompt, imgLen: len(imagePNG), sha: imageSHA256, certified: privacyCertified})
			if len(calls) == 1 {
				return "", fmt.Errorf("%w: mock-acp", ErrCLIVisionUnsupported)
			}
			return `{"done":true,"summary":"text-only fallback ok"}`, nil
		},
	}

	dec, err := planner.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan expected text-only retry success, got %v", err)
	}
	if !dec.Done || dec.Summary != "text-only fallback ok" {
		t.Fatalf("unexpected plan decision: %+v", dec)
	}
	if len(calls) != 2 {
		t.Fatalf("expected exactly 2 calls (image then text-only retry), got %d", len(calls))
	}
	if calls[0].imgLen == 0 || calls[0].sha == "" || !calls[0].certified {
		t.Fatalf("first call must attach verified image, got %+v", calls[0])
	}
	if calls[1].imgLen != 0 || calls[1].sha != "" || calls[1].certified {
		t.Fatalf("retry call must strip image/sha/certified, got %+v", calls[1])
	}
	if !strings.Contains(calls[1].prompt, "Screenshot omitted: configured CLI bridge does not support image attachments.") {
		t.Fatalf("retry prompt missing omission notice: %q", calls[1].prompt)
	}

	// Non-vision errors must NOT trigger retry.
	var nonVisionCalls int
	plannerNoRetry := &cliBridgeClassicPlanner{
		agentID:   "mock-acp",
		sendImage: true,
		executeWithImageFunc: func(_ context.Context, _, _, _ string, _ []byte, _ string, _, _ bool) (string, error) {
			nonVisionCalls++
			return "", errors.New("boom: unrelated failure")
		},
	}
	if _, err := plannerNoRetry.Plan(context.Background(), req); err == nil || nonVisionCalls != 1 {
		t.Fatalf("expected single failed call on non-vision error, calls=%d err=%v", nonVisionCalls, err)
	}
}

func TestRunBoundedProbeCommandUsesReadOnlyWorkdirAndEmptyStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on Unix/Linux/macOS")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "fake-probe")
	script := `#!/bin/sh
pwd
stdin_bytes="$(wc -c | tr -d ' ')"
echo "stdin=$stdin_bytes"
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write probe stub: %v", err)
	}
	out, err := runBoundedProbeCommand(context.Background(), stub, []string{"--help"}, nil, 3*time.Second)
	if err != nil {
		t.Fatalf("runBoundedProbeCommand failed: %v (out=%q)", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 output lines, got %q", out)
	}
	if !strings.Contains(lines[0], "dive-cli-ro-") {
		t.Fatalf("expected isolated dive-cli-ro-* working directory, got %q", lines[0])
	}
	if _, statErr := os.Stat(lines[0]); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected probe workdir cleaned up, stat err=%v", statErr)
	}
	if lines[1] != "stdin=0" {
		t.Fatalf("expected empty stdin (stdin=0), got %q", lines[1])
	}
}
