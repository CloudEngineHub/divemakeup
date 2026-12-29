//go:build !windows

package launcher

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func TestStopBoundedForceKillsChildIgnoringSIGTERM(t *testing.T) {
	// Child traps and ignores SIGTERM, spinning until SIGKILL.
	cmd := exec.Command("/bin/sh", "-c", "trap '' TERM; while true; do sleep 1; done")
	mp, err := startManaged(cmd)
	if err != nil {
		t.Fatalf("startManaged: %v", err)
	}
	pid := mp.pid()
	if pid <= 0 {
		t.Fatal("expected positive child PID")
	}
	// Give /bin/sh a moment to install the TERM trap.
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	mp.stopBounded(250 * time.Millisecond)
	elapsed := time.Since(start)
	if elapsed < 200*time.Millisecond {
		t.Fatalf("expected stopBounded to wait grace period before SIGKILL, elapsed=%v", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected stopBounded to force-kill promptly after grace period, elapsed=%v", elapsed)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("expected child pid %d to be dead (ESRCH), got %v", pid, err)
	}
}

func TestControlUIDisconnectCleansUpActiveExecChild(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	stateDir := t.TempDir()
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	_ = os.WriteFile(launcherBin, []byte("launcher"), 0o755)
	uiBin := filepath.Join(binDir, binName("dive"))
	if resolved, err := filepath.EvalSymlinks(uiBin); err == nil {
		uiBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: uiBin}

	orch, err := New(Config{
		BinDir:         binDir,
		LauncherBinary: launcherBin,
		StateDir:       stateDir,
		PeerInspector:  func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	tPath, err := orch.ProvisionControlUITicket(os.Getpid(), uiBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket: %v", err)
	}
	rawTicket, err := os.ReadFile(tPath)
	if err != nil {
		t.Fatalf("read ticket: %v", err)
	}
	var tk ipc.Ticket
	if err := json.Unmarshal(rawTicket, &tk); err != nil {
		t.Fatalf("unmarshal ticket: %v", err)
	}

	lc, err := uiclient.DialLauncherTicket(context.Background(), tPath)
	if err != nil {
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	// Send one authenticated request so the IPC server binds the connection principal before disconnect.
	if _, err := lc.Status(context.Background()); err != nil {
		_ = lc.Close()
		t.Fatalf("Status: %v", err)
	}

	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &activeExecJob{
		jobID:    "job-disc",
		ownerID:  tk.PrincipalID,
		cancelFn: jobCancel,
		cancelCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	go func() {
		<-jobCtx.Done()
		job.markDone()
	}()
	orch.mu.Lock()
	orch.activeExecJob = job
	orch.lastExecTask = execTaskSnapshot{
		taskID:  "task-disc",
		jobID:   "job-disc",
		ownerID: tk.PrincipalID,
		state:   "running",
	}
	orch.mu.Unlock()

	// Closing the RoleUI control client triggers OnDisconnect -> cancellation of active in-process job.
	_ = lc.Close()

	select {
	case <-job.done:
	case <-time.After(3 * time.Second):
		jobCancel()
		t.Fatal("expected active exec job to be cancelled after RoleUI disconnect")
	}
	if !job.cancelFlag.Load() {
		t.Fatal("expected activeExecJob cancelFlag to be set on RoleUI disconnect")
	}
}

func TestEnableExecutionFailureRollsBackBrokerWithoutOrphans(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	rtDir, err := os.MkdirTemp("", "dv-rb-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()

	orch, err := New(Config{
		BinDir:                 binDir,
		LauncherBinary:         launcherBin,
		RuntimeDir:             rtDir,
		StateDir:               t.TempDir(),
		RequireHealthyTakeover: true,
		PeerInspector:          func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	// Fail startup mid-flight via short context deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := orch.EnableExecutionWithTier(ctx, true, "standard"); err == nil {
		t.Fatal("expected EnableExecutionWithTier to fail when startup fails")
	}
	if orch.Mode() != "tutor" {
		t.Fatalf("expected launcher mode restored to tutor after failed startup, got %q", orch.Mode())
	}
	if orch.HostedBroker() != nil {
		t.Fatal("expected hostedBroker nil after startup rollback")
	}
	if _, err := os.Lstat(orch.BrokerSocketPath()); !os.IsNotExist(err) {
		t.Fatalf("expected stale broker socket removed after rollback, err=%v", err)
	}
}
