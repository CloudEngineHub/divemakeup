package launcher

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestManagedProcBroadcastExitErrToConcurrentWaiters(t *testing.T) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", "ping -n 1 127.0.0.1 >NUL & exit /B 7")
	} else {
		cmd = exec.Command("/bin/sh", "-c", "sleep 0.05; exit 7")
	}
	mp, err := startManaged(cmd)
	if err != nil {
		t.Fatalf("startManaged: %v", err)
	}

	var (
		wg         sync.WaitGroup
		watcherErr error
		waiterOk   bool
		waiterErr  error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-mp.done
		watcherErr = mp.waitErr
	}()
	go func() {
		defer wg.Done()
		waiterOk, waiterErr = mp.waitTimeout(3 * time.Second)
	}()
	wg.Wait()

	if !waiterOk {
		t.Fatal("waitTimeout timed out waiting for subprocess exit")
	}
	if watcherErr == nil || waiterErr == nil {
		t.Fatalf("expected non-nil exit error for both waiters, got watcher=%v waiter=%v", watcherErr, waiterErr)
	}
	var ee1, ee2 *exec.ExitError
	if !errors.As(watcherErr, &ee1) || ee1.ExitCode() != 7 {
		t.Fatalf("expected watcher ExitError code 7, got %v", watcherErr)
	}
	if !errors.As(waiterErr, &ee2) || ee2.ExitCode() != 7 {
		t.Fatalf("expected waiter ExitError code 7, got %v", waiterErr)
	}
	if watcherErr.Error() != waiterErr.Error() {
		t.Fatalf("waiters observed mismatched errors: watcher=%q waiter=%q", watcherErr.Error(), waiterErr.Error())
	}

	// Subsequent waitTimeout calls after exit must still return the cached error (never nil).
	againOk, againErr := mp.waitTimeout(50 * time.Millisecond)
	if !againOk || againErr == nil || againErr.Error() != watcherErr.Error() {
		t.Fatalf("expected cached exit error %q on repeat waitTimeout, got ok=%v err=%v", watcherErr.Error(), againOk, againErr)
	}
}

func TestOrchestratorMonotonicRuntimeInstanceGen(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	rtDir, err := os.MkdirTemp("", "dv-gen-t-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()

	hb := startTestHostedBroker(t, rtDir, filepath.Dir(launcherBin), "standard")
	orch, err := New(Config{
		BinDir:            binDir,
		LauncherBinary:    launcherBin,
		RuntimeDir:        rtDir,
		StateDir:          t.TempDir(),
		InProcessApproval: noopInProcessApproval{},
	})
	if err != nil {
		t.Fatalf("New Orchestrator: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.activeSession = "test-sess"
	orch.mu.Unlock()

	if got := orch.runtimeInstSeq.Load(); got != 0 {
		t.Fatalf("expected initial runtimeInstSeq=0, got %d", got)
	}

	seen := make([]uint64, 0, 2)
	for i, taskID := range []string{"task-gen-1", "task-gen-2"} {
		// Pre-create taskID so runExecTaskAsync acquires the write lease with a fresh InstanceGen
		// and exits cleanly at CreateTask without invoking the planner or network.
		if _, err := hb.Store().CreateTask(context.Background(), taskID, taskID, "seed", "seed-owner"); err != nil {
			t.Fatalf("seed CreateTask(%s): %v", taskID, err)
		}
		jobCtx, jobCancel := context.WithCancel(context.Background())
		job := &activeExecJob{
			jobID:    "job-gen-" + taskID,
			ownerID:  "ui-owner",
			gen:      orch.transitionGen,
			cancelFn: jobCancel,
			cancelCh: make(chan struct{}),
			done:     make(chan struct{}),
		}
		orch.mu.Lock()
		orch.activeExecJob = job
		orch.lastExecTask = execTaskSnapshot{taskID: taskID, jobID: job.jobID, ownerID: "ui-owner", state: "running"}
		orch.mu.Unlock()

		orch.runExecTaskAsync(jobCtx, job, execTaskLaunchParams{
			taskID:    taskID,
			prompt:    "test monotonic instance gen",
			shareMode: "follow_active",
			maxSteps:  1,
			uiPID:     os.Getpid(),
			appPID:    os.Getpid(),
		})
		<-job.done

		orch.mu.Lock()
		summary := orch.lastExecTask.summary
		orch.mu.Unlock()
		if summary != "Failed to create durable task" {
			t.Fatalf("run %d expected task to stop at durable CreateTask after acquiring lease, got summary=%q", i+1, summary)
		}
		seen = append(seen, orch.runtimeInstSeq.Load())
	}

	if seen[0] != 1 || seen[1] != 2 {
		t.Fatalf("expected strictly monotonic InstanceGen [1, 2], got %v", seen)
	}
}

func TestOrchestratorHandleControlIPCDrainingGuard(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	rtDir, err := os.MkdirTemp("", "dv-drain-t-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()

	hb := startTestHostedBroker(t, rtDir, filepath.Dir(launcherBin), "standard")
	orch, err := New(Config{
		BinDir:            binDir,
		LauncherBinary:    launcherBin,
		RuntimeDir:        rtDir,
		StateDir:          t.TempDir(),
		InProcessApproval: noopInProcessApproval{},
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) {
			return ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}, nil
		},
	})
	if err != nil {
		t.Fatalf("New Orchestrator: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.activeSession = "test-sess"
	orch.mu.Unlock()

	hb.Broker().BeginDrainAndShutdown(domain.RevokeEscTerminate, "test drain")

	vp := ipc.VerifiedPrincipal{
		PrincipalID: "ui-drain-test",
		Role:        domain.RoleUI,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin},
	}

	// status without WantBrokerTicket reports BrokerReady=false without failing or querying WindowLock.
	raw, err := orch.handleControlIPC(context.Background(), vp, ipc.MsgUserIntent, []byte(`{"action":"status"}`))
	if err != nil {
		t.Fatalf("status without ticket failed while draining: %v", err)
	}
	stResp, ok := raw.(ipc.UserIntentResponse)
	if !ok || stResp.BrokerReady {
		t.Fatalf("expected BrokerReady=false while draining, got %#v", raw)
	}

	// status with WantBrokerTicket must refuse ProvisionPeer while draining.
	if _, err := orch.handleControlIPC(context.Background(), vp, ipc.MsgUserIntent, []byte(`{"action":"status","want_broker_ticket":true}`)); err == nil || !strings.Contains(err.Error(), "draining") {
		t.Fatalf("expected draining error for status with want_broker_ticket, got %v", err)
	}

	// emergency_stop must refuse HandleTakeover while draining.
	if _, err := orch.handleControlIPC(context.Background(), vp, ipc.MsgUserIntent, []byte(`{"action":"emergency_stop"}`)); err == nil || !strings.Contains(err.Error(), "draining") {
		t.Fatalf("expected draining error for emergency_stop, got %v", err)
	}

	// enable_execution must refuse ProvisionPeer while broker is draining.
	if _, err := orch.handleControlIPC(context.Background(), vp, ipc.MsgUserIntent, []byte(`{"action":"enable_execution","consent_acknowledged":true}`)); err == nil {
		t.Fatal("expected error for enable_execution while draining")
	}
}
