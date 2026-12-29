package launcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/store"
)

func TestOrchestratorHardTakeoverCancelsActiveExecJob(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	rtDir, err := os.MkdirTemp("", "dv-ht-t-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()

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

	// Safe no-op when no exec job is active.
	orch.cancelActiveExecJobOnHardTakeover(domain.RevokeEscPause, "idle esc")

	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &activeExecJob{
		jobID:    "job-hard-esc",
		ownerID:  "ui-owner",
		gen:      orch.transitionGen,
		cancelFn: jobCancel,
		cancelCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.activeExecJob = job
	orch.lastExecTask = execTaskSnapshot{
		taskID:  "task-hard-esc",
		jobID:   job.jobID,
		ownerID: "ui-owner",
		state:   "running",
		stage:   "executing",
	}
	orch.mu.Unlock()

	started := make(chan struct{})
	go func() {
		defer func() {
			jobCancel()
			orch.mu.Lock()
			if orch.activeExecJob == job {
				orch.activeExecJob = nil
			}
			orch.mu.Unlock()
			job.markDone()
		}()
		close(started)
		<-jobCtx.Done()
	}()
	<-started

	orch.cancelActiveExecJobOnHardTakeover(domain.RevokeEscPause, "darwin Esc key")

	select {
	case <-job.done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for activeExecJob to exit after hard takeover")
	}

	if !job.cancelFlag.Load() {
		t.Fatal("expected job.cancelFlag to be set")
	}
	if jobCtx.Err() == nil {
		t.Fatal("expected jobCtx to be cancelled")
	}
	orch.mu.Lock()
	active := orch.activeExecJob
	snap := orch.lastExecTask
	orch.mu.Unlock()
	if active != nil {
		t.Fatalf("expected activeExecJob to be cleared, got %+v", active)
	}
	if snap.state != "cancelled" || snap.summary != "Task cancelled by Esc" {
		t.Fatalf("unexpected task snapshot after Esc: state=%q summary=%q", snap.state, snap.summary)
	}
}

func TestOrchestratorRunExecTaskCancelsWhenEpochAdvancesDuringSetup(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	rtDir, err := os.MkdirTemp("", "dv-ep-t-")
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
	orch.afterTaskSetupHook = func() {
		// Simulate Esc advancing the broker epoch during SQLite task setup
		// before RunClassicTask is invoked (even before cancelFlag is set).
		_ = hb.Broker().HandleTakeover(domain.RevokeEscPause, "esc during setup")
	}
	orch.mu.Unlock()

	epochBefore := hb.Broker().CurrentEpoch()
	taskID := "task-epoch-race-1"
	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &activeExecJob{
		jobID:    "job-epoch-race-1",
		ownerID:  "ui-owner",
		gen:      orch.transitionGen,
		cancelFn: jobCancel,
		cancelCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	orch.mu.Lock()
	orch.activeExecJob = job
	orch.lastExecTask = execTaskSnapshot{
		taskID:  taskID,
		jobID:   job.jobID,
		ownerID: "ui-owner",
		state:   "running",
	}
	orch.mu.Unlock()

	orch.runExecTaskAsync(jobCtx, job, execTaskLaunchParams{
		taskID:    taskID,
		prompt:    "epoch race test",
		shareMode: "follow_active",
		maxSteps:  1,
		uiPID:     os.Getpid(),
		appPID:    os.Getpid(),
	})

	select {
	case <-job.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runExecTaskAsync to abort on epoch change")
	}

	if hb.Broker().CurrentEpoch() == epochBefore {
		t.Fatal("expected broker epoch to have advanced during setup")
	}
	orch.mu.Lock()
	active := orch.activeExecJob
	snap := orch.lastExecTask
	orch.mu.Unlock()
	if active != nil {
		t.Fatalf("expected activeExecJob to be cleared, got %+v", active)
	}
	if snap.state != "cancelled" || snap.summary != "Task cancelled by Esc" {
		t.Fatalf("unexpected task snapshot: state=%q summary=%q detail=%q", snap.state, snap.summary, snap.detail)
	}
	row, err := hb.Store().GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask(%s): %v", taskID, err)
	}
	if row.Status != store.TaskCancelled {
		t.Fatalf("durable task status = %q, want %q", row.Status, store.TaskCancelled)
	}
	steps, err := hb.Store().ListSteps(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListSteps(%s): %v", taskID, err)
	}
	if len(steps) != 0 {
		t.Fatalf("expected 0 steps executed when epoch changed during setup, got %d", len(steps))
	}
}
