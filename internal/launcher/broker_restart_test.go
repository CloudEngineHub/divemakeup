package launcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
)

func TestOrchestratorWaitsForPreviousHostedBrokerCloseDone(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled in this build")
	}
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	rtDir := shortLauncherTestDir(t)
	stateDir := t.TempDir()

	orch, err := New(Config{
		BinDir:                   binDir,
		LauncherBinary:           filepath.Join(binDir, binName("dive-launcher")),
		RuntimeDir:               rtDir,
		StateDir:                 stateDir,
		IsolateStateInRuntimeDir: true,
		InProcessApproval:        noopInProcessApproval{},
	})
	if err != nil {
		t.Fatalf("launcher.New: %v", err)
	}
	t.Cleanup(func() { _ = orch.Close(context.Background()) })

	// Start a real HostedBroker directly and store it as lastHostedBroker so
	// enableExecutionLocked must wait for its CloseDone() before reopening the same DB.
	prevHB := startTestHostedBroker(t, "", binDir, "standard")
	orch.mu.Lock()
	orch.lastHostedBroker = prevHB
	orch.mu.Unlock()

	// DisableExecution with prevHB recorded must wait until prevHB.CloseDone() closes, then clear lastHostedBroker.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = prevHB.Close(context.Background())
	}()
	if err := orch.DisableExecution(context.Background(), "restart test"); err != nil {
		t.Fatalf("DisableExecution failed: %v", err)
	}
	select {
	case <-prevHB.CloseDone():
	default:
		t.Fatal("expected prevHB.CloseDone() to be closed after DisableExecution")
	}
	orch.mu.Lock()
	stillSet := orch.lastHostedBroker != nil
	orch.mu.Unlock()
	if stillSet {
		t.Fatal("expected lastHostedBroker cleared after CloseDone()")
	}

	// Verify enableExecutionLocked aborts fail-closed if ctx expires while waiting for prevHB.CloseDone().
	activeHB := startTestHostedBroker(t, "", binDir, "standard")
	orch.mu.Lock()
	orch.lastHostedBroker = activeHB
	orch.mu.Unlock()

	shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, enableErr := orch.EnableExecutionWithTier(shortCtx, true, "standard")
	if enableErr == nil {
		t.Fatal("expected EnableExecutionWithTier to fail when previous broker CloseDone() has not closed")
	}
	orch.mu.Lock()
	mode := orch.mode
	orch.mu.Unlock()
	if mode != "tutor" {
		t.Fatalf("expected mode reset to tutor after wait timeout, got %q", mode)
	}
}

func shortLauncherTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dv-lrt-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
