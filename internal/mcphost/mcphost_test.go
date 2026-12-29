//go:build unix

package mcphost

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestHelperMCPHostSubprocess(t *testing.T) {
	if os.Getenv("DIVEMAKEUP_MCPHOST_HELPER") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	os.Exit(RunCLI(args))
}

func TestRunStdioWithNilBackend(t *testing.T) {
	if err := RunStdioWithBackend(context.Background(), nil); err == nil {
		t.Fatal("expected error when backend is nil")
	}
}

func TestDiveMCPResilientWithClosedStderr(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable failed: %v", err)
	}

	// 1. Self-check mode with fd 2 (stderr) genuinely closed must exit 0 and emit valid JSON-RPC ready banner.
	cmd := exec.Command("sh", "-c", `exec "$1" -test.run=^TestHelperMCPHostSubprocess$ 2>&-`, "_", exe)
	cmd.Env = append(os.Environ(), "DIVEMAKEUP_MCPHOST_HELPER=1", "DIVEMAKEUP_MCP_SELFCHECK=1")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("dive-mcp selfcheck with closed stderr failed: %v (stdout=%q)", err, stdout.String())
	}
	var msg struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &msg); err != nil {
		t.Fatalf("invalid JSON-RPC stdout %q: %v", stdout.String(), err)
	}
	if msg.JSONRPC != "2.0" || msg.Method != "divemakeup/ready" {
		t.Fatalf("unexpected selfcheck payload: %+v", msg)
	}

	// 2. Logging error path (missing ticket file) with fd 2 closed must exit cleanly with code 1 (never killed by SIGPIPE).
	cmdErr := exec.Command("sh", "-c", `exec "$1" -test.run=^TestHelperMCPHostSubprocess$ -- -ticket-file "$2" 2>&-`, "_", exe, filepath.Join(t.TempDir(), "missing.ticket"))
	cmdErr.Env = append(os.Environ(), "DIVEMAKEUP_MCPHOST_HELPER=1")
	err = cmdErr.Run()
	if err == nil {
		t.Fatal("expected exit code 1 for missing ticket file, got nil")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v", err, err)
	}
	if exitErr.ExitCode() != 1 {
		t.Fatalf("expected clean exit code 1 with closed stderr (not signal death), got %d (status=%v)", exitErr.ExitCode(), exitErr.ProcessState)
	}
}
