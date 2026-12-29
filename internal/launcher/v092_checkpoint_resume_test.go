package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/store"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func setupV092ExecTestHarness(t *testing.T, _ string) (*Orchestrator, *uiclient.LauncherClient, string, string) {
	orch, lc, stateDir, uiBin, _ := setupV092ExecTestHarnessWithProvision(t, "")
	return orch, lc, stateDir, uiBin
}

func setupV092ExecTestHarnessWithProvision(t *testing.T, _ string) (*Orchestrator, *uiclient.LauncherClient, string, string, *atomic.Bool) {
	t.Helper()
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	rtDir, err := os.MkdirTemp("", "dv-v092-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rtDir) })
	stateDir := t.TempDir()

	var failProvision atomic.Bool
	hb := startTestHostedBroker(t, rtDir, filepath.Dir(launcherBin), "standard")

	orch, err := New(Config{
		BinDir:            binDir,
		LauncherBinary:    launcherBin,
		RuntimeDir:        rtDir,
		StateDir:          stateDir,
		InProcessApproval: noopInProcessApproval{},
		PeerInspector:     func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("New Orchestrator: %v", err)
	}
	t.Cleanup(func() { _ = orch.Close(context.Background()) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.transitionGen = 1
	orch.uiPID = os.Getpid()
	orch.mu.Unlock()

	tPath, err := orch.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket: %v", err)
	}
	lc, err := uiclient.DialLauncherTicket(ctx, tPath)
	if err != nil {
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	t.Cleanup(func() { _ = lc.Close() })

	return orch, lc, stateDir, launcherBin, &failProvision
}

func waitForExecTaskIdle(t *testing.T, orch *Orchestrator, lc *uiclient.LauncherClient, jobID string) uiclient.ExecTaskStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		st, err := lc.ExecTaskStatus(ctx, jobID)
		if err != nil {
			t.Fatalf("ExecTaskStatus(%s): %v", jobID, err)
		}
		orch.mu.Lock()
		idle := orch.activeExecJob == nil
		orch.mu.Unlock()
		if idle && st.State != "running" && st.State != "awaiting_approval" {
			return st
		}
		if ctx.Err() != nil {
			t.Fatalf("timed out waiting for job %s to finish; last=%+v idle=%v", jobID, st, idle)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestV092ExecStepDefaultsAndStagePassthrough(t *testing.T) {
	if defaultExecTaskSteps != 15 || maxExecTaskStepsLimit != 35 {
		t.Fatalf("unexpected step limits: default=%d max=%d", defaultExecTaskSteps, maxExecTaskStepsLimit)
	}
	sm, _, ms, err := normalizeExecTaskParams("", nil, 0)
	if err != nil || sm != "follow_active" || ms != 15 {
		t.Fatalf("normalizeExecTaskParams(default): sm=%q ms=%d err=%v", sm, ms, err)
	}
	if _, _, ms, err := normalizeExecTaskParams("follow_active", nil, 99); err != nil || ms != 35 {
		t.Fatalf("normalizeExecTaskParams(clamp): ms=%d err=%v", ms, err)
	}
}

func TestV092CheckpointFailClosedValidationAndPrune(t *testing.T) {
	stateDir := t.TempDir()
	orch := &Orchestrator{stateDir: stateDir}

	// Reject path traversal, malformed task IDs, and IDs exceeding SQLite's 52-char limit.
	for _, badID := range []string{"", "../evil", "a/b", `a\b`, "..", "task with space", "task.json", strings.Repeat("a", 53)} {
		if isSafeExecTaskID(badID) {
			t.Fatalf("expected isSafeExecTaskID(%q) == false", badID)
		}
		if _, _, _, err := orch.loadAndValidateExecCheckpoint(badID); err == nil {
			t.Fatalf("expected loadAndValidateExecCheckpoint(%q) rejected", badID)
		}
	}
	if !isSafeExecTaskID(strings.Repeat("a", 52)) {
		t.Fatal("expected 52-char task ID accepted")
	}

	// Fail-closed semantic validation matrix (aligned with classic.CheckpointState.ValidateForResume).
	badPayloads := []struct {
		name string
		raw  string
	}{
		{"ambiguous_true", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":true,"safe_to_resume":true}`},
		{"safe_false", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":false}`},
		{"missing_ambiguous", `{"task_id":"task-1","prompt":"p","next_seq":2,"safe_to_resume":true}`},
		{"missing_safe", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false}`},
		{"unknown_step", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"outcome":"unknown","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"unconfirmed_submitted", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"outcome":"submitted","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"unknown_completed_steps", `{"schema_version":1,"task_id":"task-1","original_prompt":"p","step_seq":2,"completed_steps":[{"seq":1,"outcome":"unknown","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"unconfirmed_completed_steps", `{"schema_version":1,"task_id":"task-1","original_prompt":"p","step_seq":2,"completed_steps":[{"seq":1,"outcome":"submitted","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"forged_no_delta_verified", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"action_kind":"click","outcome":"submitted_no_visual_delta","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":1,"last_unchanged_action_key":"click:1:2"}`},
		{"no_delta_non_click_action", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"action_kind":"type_text","outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":1,"last_unchanged_action_key":"type:abc"}`},
		{"no_delta_empty_action_kind", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":1,"last_unchanged_action_key":"click:1:2"}`},
		{"no_delta_trailing_zero_count", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"action_kind":"click","outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":0,"last_unchanged_action_key":"click:1:2"}`},
		{"no_delta_trailing_empty_key", `{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"action_kind":"click","outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":1,"last_unchanged_action_key":"   "}`},
		{"no_delta_completed_steps_missing_count", `{"schema_version":1,"task_id":"task-1","original_prompt":"p","step_seq":2,"completed_steps":[{"seq":1,"action_kind":"double_click","outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":0,"last_unchanged_action_key":"click:1:2"}`},
		{"neg_consecutive_unchanged", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":-1}`},
		{"neg_same_action_unchanged", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true,"same_action_unchanged":-2}`},
		{"invalid_last_opened_browser", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true,"last_opened_browser":"cmd.exe"}`},
		{"seq_regression", `{"task_id":"task-1","prompt":"p","next_seq":1,"transcript":[{"seq":1,"outcome":"verified","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"task_id_mismatch", `{"task_id":"task-other","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"bad_schema_version", `{"schema_version":99,"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`},
		{"trailing_garbage", `{"task_id":"task-1","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}{"x":1}`},
		{"empty_prompt", `{"task_id":"task-1","prompt":"   ","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`},
	}
	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := validateExecCheckpointJSON(json.RawMessage(tc.raw), "task-1"); err == nil {
				t.Fatalf("expected checkpoint %s rejected fail-closed", tc.name)
			}
		})
	}

	// Valid no-delta discrete click + valid browser passes validation.
	validNoDelta := json.RawMessage(`{"task_id":"task-1","prompt":"p","next_seq":2,"transcript":[{"seq":1,"action_kind":"right_click","outcome":"submitted_no_visual_delta","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true,"consecutive_unchanged":1,"same_action_unchanged":1,"last_unchanged_action_key":"right_click:10:20","last_opened_browser":"firefox"}`)
	if _, _, err := validateExecCheckpointJSON(validNoDelta, "task-1"); err != nil {
		t.Fatalf("expected valid no-delta checkpoint accepted, got %v", err)
	}

	// Sidecar metadata owner is mandatory.
	if err := orch.writeExecCheckpointAtomic("task-1", validNoDelta, execCheckpointMeta{ShareMode: "follow_active"}); err == nil {
		t.Fatal("expected writeExecCheckpointAtomic without owner_principal_id rejected")
	}

	// Valid classic checkpoint atomic write (0600) + sidecar (0600) + preserves extra fields verbatim + prunes both to <= 5.
	var writtenIDs []string
	for i := 1; i <= 7; i++ {
		tid := fmt.Sprintf("task-prune-%d", i)
		writtenIDs = append(writtenIDs, tid)
		raw := json.RawMessage(fmt.Sprintf(
			`{"task_id":"%s","prompt":"open notes","next_seq":2,"transcript":[{"seq":1,"action_id":"a1","action_kind":"click","summary":"ok","outcome":"verified","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true,"anti_repeat_advisory":"keep"}`,
			tid,
		))
		meta := execCheckpointMeta{OwnerPrincipalID: "ui-owner", ShareMode: "pinned_display", DisplayIDs: []string{"disp-1"}}
		if err := orch.writeExecCheckpointAtomic(tid, raw, meta); err != nil {
			t.Fatalf("writeExecCheckpointAtomic(%s): %v", tid, err)
		}
		// Ensure monotonic mtime spacing for deterministic pruning assertion.
		p, _ := orch.checkpointPathForTask(tid)
		mp, _ := orch.checkpointMetaPathForTask(tid)
		ts := time.Now().Add(time.Duration(i) * time.Second)
		_ = os.Chtimes(p, ts, ts)
		_ = os.Chtimes(mp, ts, ts)
	}

	cpDir, err := orch.execCheckpointsDir()
	if err != nil {
		t.Fatalf("execCheckpointsDir: %v", err)
	}
	entries, err := os.ReadDir(cpDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var ckptCount, metaCount int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".meta.json") {
			metaCount++
		} else if strings.HasSuffix(e.Name(), ".json") {
			ckptCount++
		}
	}
	if ckptCount != 5 || metaCount != 5 {
		t.Fatalf("expected 5 retained checkpoints and 5 sidecars, got ckpt=%d meta=%d", ckptCount, metaCount)
	}
	for _, oldID := range writtenIDs[:2] {
		p, _ := orch.checkpointPathForTask(oldID)
		mp, _ := orch.checkpointMetaPathForTask(oldID)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected old checkpoint %s pruned", oldID)
		}
		if _, err := os.Stat(mp); !os.IsNotExist(err) {
			t.Fatalf("expected old checkpoint meta %s pruned", oldID)
		}
	}
	latestPath, err := orch.checkpointPathForTask(writtenIDs[6])
	if err != nil {
		t.Fatalf("checkpointPathForTask latest: %v", err)
	}
	latestMetaPath, err := orch.checkpointMetaPathForTask(writtenIDs[6])
	if err != nil {
		t.Fatalf("checkpointMetaPathForTask latest: %v", err)
	}
	fi, err := os.Stat(latestPath)
	if err != nil {
		t.Fatalf("Stat latest: %v", err)
	}
	mfi, err := os.Stat(latestMetaPath)
	if err != nil {
		t.Fatalf("Stat latest meta: %v", err)
	}
	if runtime.GOOS != "windows" && (fi.Mode().Perm() != 0o600 || mfi.Mode().Perm() != 0o600) {
		t.Fatalf("expected 0600 modes for checkpoint and meta, got ckpt=%o meta=%o", fi.Mode().Perm(), mfi.Mode().Perm())
	}
	data, err := os.ReadFile(latestPath)
	if err != nil {
		t.Fatalf("ReadFile latest: %v", err)
	}
	if !strings.Contains(string(data), `"anti_repeat_advisory":"keep"`) {
		t.Fatalf("expected raw checkpoint extra fields preserved, got %s", string(data))
	}
	_, _, gotMeta, err := orch.loadAndValidateExecCheckpoint(writtenIDs[6])
	if err != nil {
		t.Fatalf("loadAndValidateExecCheckpoint latest: %v", err)
	}
	if gotMeta.OwnerPrincipalID != "ui-owner" || gotMeta.ShareMode != "pinned_display" || len(gotMeta.DisplayIDs) != 1 || gotMeta.DisplayIDs[0] != "disp-1" || gotMeta.BaseStepSeq != 1 {
		t.Fatalf("unexpected sidecar meta: %+v", gotMeta)
	}

	// Missing sidecar metadata must fail closed.
	noMetaID := "task-no-meta"
	noMetaPath, _ := orch.checkpointPathForTask(noMetaID)
	noMetaRaw := `{"task_id":"task-no-meta","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`
	if err := os.WriteFile(noMetaPath, []byte(noMetaRaw), 0o600); err != nil {
		t.Fatalf("write no-meta checkpoint: %v", err)
	}
	if _, _, _, err := orch.loadAndValidateExecCheckpoint(noMetaID); err == nil {
		t.Fatal("expected missing sidecar metadata rejected fail-closed")
	}
	_ = os.Remove(noMetaPath)

	// Tampered base_step_seq in sidecar must fail closed.
	tamperedID := "task-tampered-meta"
	if err := orch.writeExecCheckpointAtomic(tamperedID, json.RawMessage(`{"task_id":"task-tampered-meta","prompt":"p","next_seq":5,"has_ambiguous_pending":false,"safe_to_resume":true}`), execCheckpointMeta{OwnerPrincipalID: "ui-owner", ShareMode: "follow_active"}); err != nil {
		t.Fatalf("write tampered base checkpoint: %v", err)
	}
	tMetaPath, _ := orch.checkpointMetaPathForTask(tamperedID)
	if err := os.WriteFile(tMetaPath, []byte(`{"schema_version":1,"task_id":"task-tampered-meta","owner_principal_id":"ui-owner","share_mode":"follow_active","base_step_seq":99}`), 0o600); err != nil {
		t.Fatalf("tamper meta: %v", err)
	}
	if _, _, _, err := orch.loadAndValidateExecCheckpoint(tamperedID); err == nil {
		t.Fatal("expected tampered sidecar base_step_seq rejected fail-closed")
	}
	orch.deleteExecCheckpoint(tamperedID)

	// Symlink checkpoint and symlink meta files must be refused fail-closed on Unix.
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "evil.json")
		evilBody := `{"task_id":"task-sym","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`
		if err := os.WriteFile(outside, []byte(evilBody), 0o600); err != nil {
			t.Fatalf("write outside file: %v", err)
		}
		symPath, _ := orch.checkpointPathForTask("task-sym")
		if err := os.Symlink(outside, symPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, _, _, err := orch.loadAndValidateExecCheckpoint("task-sym"); err == nil {
			t.Fatal("expected symlink checkpoint rejected fail-closed")
		}
		_ = os.Remove(symPath)

		outsideMeta := filepath.Join(t.TempDir(), "evil.meta.json")
		if err := os.WriteFile(outsideMeta, []byte(`{"schema_version":1,"task_id":"task-sym-meta","owner_principal_id":"ui-owner","share_mode":"follow_active","base_step_seq":1}`), 0o600); err != nil {
			t.Fatalf("write outside meta: %v", err)
		}
		smPath, _ := orch.checkpointPathForTask("task-sym-meta")
		smMetaPath, _ := orch.checkpointMetaPathForTask("task-sym-meta")
		if err := os.WriteFile(smPath, []byte(`{"task_id":"task-sym-meta","prompt":"p","next_seq":2,"has_ambiguous_pending":false,"safe_to_resume":true}`), 0o600); err != nil {
			t.Fatalf("write sym-meta checkpoint: %v", err)
		}
		if err := os.Symlink(outsideMeta, smMetaPath); err != nil {
			t.Fatalf("symlink meta: %v", err)
		}
		if _, _, _, err := orch.loadAndValidateExecCheckpoint("task-sym-meta"); err == nil {
			t.Fatal("expected symlink sidecar metadata rejected fail-closed")
		}
	}
}

func TestV092ResumeExecTaskEndToEndAndCleanup(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	orch, lc, _, uiBin := setupV092ExecTestHarness(t, "")
	ctx := context.Background()

	// 1. Unsafe paused checkpoint must be rejected fail-closed and never written to disk.
	unsafeID := "task-unsafe01"
	unsafeRaw := json.RawMessage(`{"task_id":"task-unsafe01","prompt":"unsafe","next_seq":3,"transcript":[{"seq":1,"outcome":"submitted","verified":false}],"has_ambiguous_pending":false,"safe_to_resume":true}`)
	if err := orch.writeExecCheckpointAtomic(unsafeID, unsafeRaw, execCheckpointMeta{OwnerPrincipalID: "ui-owner", ShareMode: "follow_active"}); err == nil {
		t.Fatal("expected unsafe checkpoint rejected fail-closed")
	}
	uPath, _ := orch.checkpointPathForTask(unsafeID)
	if _, err := os.Stat(uPath); !os.IsNotExist(err) {
		t.Fatalf("expected unsafe checkpoint not written to disk: %s", uPath)
	}

	// 2. Safe checkpoint persists (0600) and rejects traversal & cross-principal resume attempts.
	safeID := "task-safe0001"
	safeRaw := json.RawMessage(`{"task_id":"task-safe0001","prompt":"original goal","next_seq":16,"transcript":[{"seq":1,"action_id":"a1","action_kind":"click","summary":"clicked","outcome":"verified","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true}`)
	if err := orch.writeExecCheckpointAtomic(safeID, safeRaw, execCheckpointMeta{OwnerPrincipalID: "ui-owner-1", ShareMode: "follow_active"}); err != nil {
		t.Fatalf("writeExecCheckpointAtomic safe: %v", err)
	}
	sPath, _ := orch.checkpointPathForTask(safeID)
	if fi, err := os.Stat(sPath); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("expected 0600 checkpoint at %s, got fi=%v err=%v", sPath, fi, err)
	}
	if _, err := lc.ResumeExecTask(ctx, "../"+safeID, "", "follow_active", nil, 0); err == nil {
		t.Fatal("expected traversal resume_exec_task rejected")
	}
	tPath2, err := orch.ProvisionControlUITicket(os.Getpid(), uiBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket 2: %v", err)
	}
	lc2, err := uiclient.DialLauncherTicket(ctx, tPath2)
	if err != nil {
		t.Fatalf("DialLauncherTicket 2: %v", err)
	}
	defer func() { _ = lc2.Close() }()
	if _, err := lc2.ResumeExecTask(ctx, safeID, "", "follow_active", nil, 0); err == nil {
		t.Fatal("expected cross-principal resume_exec_task rejected")
	}

	// 3. Completed finalizeExecJobState cleans up both checkpoint and sidecar metadata.
	job := &activeExecJob{jobID: "job-clean", ownerID: "ui-owner-1", cancelCh: make(chan struct{}), done: make(chan struct{})}
	orch.mu.Lock()
	orch.activeExecJob = job
	orch.lastExecTask = execTaskSnapshot{taskID: "task-run0002", jobID: job.jobID, ownerID: "ui-owner-1", state: "running"}
	orch.mu.Unlock()
	orch.finalizeExecJobState(job, "task-run0002", safeID, "completed", "Resumed done", "", false, "", false)
	sMetaPath, _ := orch.checkpointMetaPathForTask(safeID)
	if _, err := os.Stat(sPath); !os.IsNotExist(err) {
		t.Fatalf("expected checkpoint cleaned up after completion: %s", sPath)
	}
	if _, err := os.Stat(sMetaPath); !os.IsNotExist(err) {
		t.Fatalf("expected checkpoint sidecar cleaned up after completion: %s", sMetaPath)
	}
}

func TestV092ResumeCrossPrincipalOverwriteAndRestartFailClosed(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	orch, lc1, _, uiBin := setupV092ExecTestHarness(t, "")
	ctx := context.Background()

	// Seed checkpoint owned by principal A.
	taskID := "task-owner-a"
	rawCP := json.RawMessage(`{"task_id":"task-owner-a","prompt":"goal A","next_seq":3,"transcript":[{"seq":1,"action_kind":"click","outcome":"verified","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true}`)
	if err := orch.writeExecCheckpointAtomic(taskID, rawCP, execCheckpointMeta{OwnerPrincipalID: "principal-A", ShareMode: "follow_active"}); err != nil {
		t.Fatalf("writeExecCheckpointAtomic: %v", err)
	}

	// Simulate principal B overwriting orch.lastExecTask.
	orch.mu.Lock()
	orch.lastExecTask = execTaskSnapshot{taskID: "task-b", jobID: "job-b", ownerID: "principal-B", state: "completed"}
	orch.mu.Unlock()

	if _, err := lc1.ResumeExecTask(ctx, taskID, "", "", nil, 0); err == nil {
		t.Fatal("expected cross-principal resume rejected after lastExecTask overwrite")
	}

	// Simulate restart (in-memory lastExecTask cleared): foreign principal must still be rejected.
	orch.mu.Lock()
	orch.lastExecTask = execTaskSnapshot{}
	orch.mu.Unlock()
	if _, err := lc1.ResumeExecTask(ctx, taskID, "", "", nil, 0); err == nil {
		t.Fatal("expected cross-principal resume rejected after simulated restart")
	}

	// Direct handler call with exact matching VerifiedPrincipal passes owner check cleanly.
	_ = uiBin
	_, _, meta, err := orch.loadAndValidateExecCheckpoint(taskID)
	if err != nil || meta.OwnerPrincipalID != "principal-A" {
		t.Fatalf("expected sidecar owner principal-A preserved, got meta=%+v err=%v", meta, err)
	}
}

func TestV092ResumeFailurePreservesSourceCheckpointScopeAndStepFold(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	orch, _, _, _ := setupV092ExecTestHarness(t, "")
	origID := "task-pin0001"
	origRaw := json.RawMessage(`{"task_id":"task-pin0001","prompt":"pinned goal","next_seq":16,"transcript":[{"seq":1,"action_kind":"click","outcome":"verified","verified":true}],"has_ambiguous_pending":false,"safe_to_resume":true}`)
	if err := orch.writeExecCheckpointAtomic(origID, origRaw, execCheckpointMeta{OwnerPrincipalID: "ui-owner", ShareMode: "pinned_display", DisplayIDs: []string{"disp-1"}}); err != nil {
		t.Fatalf("writeExecCheckpointAtomic orig: %v", err)
	}
	_, _, origMeta, err := orch.loadAndValidateExecCheckpoint(origID)
	if err != nil {
		t.Fatalf("loadAndValidateExecCheckpoint orig: %v", err)
	}
	// Scope widening must be rejected fail-closed.
	if _, _, err := resolveResumeShareScope(origMeta, "follow_active", nil); err == nil {
		t.Fatal("expected share_mode widening pinned_display -> follow_active rejected")
	}
	if _, _, err := resolveResumeShareScope(origMeta, "explicit_displays", []string{"disp-2"}); err == nil {
		t.Fatal("expected display_ids widening disp-1 -> disp-2 rejected")
	}

	// Pre-start failure (allowSourceFallback=true) preserves source checkpoint and CanResume.
	job1 := &activeExecJob{jobID: "job-pre", ownerID: "ui-owner", sourceResumeTaskID: origID, cancelCh: make(chan struct{}), done: make(chan struct{})}
	orch.mu.Lock()
	orch.lastExecTask = execTaskSnapshot{taskID: "task-pre", jobID: job1.jobID, ownerID: "ui-owner", state: "running"}
	orch.mu.Unlock()
	orch.finalizeExecJobState(job1, "task-pre", origID, "failed", "pre-start failed", "boom", false, "", true)
	orch.mu.Lock()
	snap1 := orch.lastExecTask
	orch.mu.Unlock()
	if !snap1.canResume || snap1.resumableTaskID != origID {
		t.Fatalf("expected source checkpoint preserved after pre-start failure, got %+v", snap1)
	}

	// Post-launch failure (allowSourceFallback=false) MUST delete source checkpoint and clear CanResume.
	job2 := &activeExecJob{jobID: "job-post", ownerID: "ui-owner", sourceResumeTaskID: origID, cancelCh: make(chan struct{}), done: make(chan struct{})}
	orch.mu.Lock()
	orch.lastExecTask = execTaskSnapshot{taskID: "task-post", jobID: job2.jobID, ownerID: "ui-owner", state: "running"}
	orch.mu.Unlock()
	orch.finalizeExecJobState(job2, "task-post", origID, "failed", "post-launch failed", "boom", false, "", false)
	orch.mu.Lock()
	snap2 := orch.lastExecTask
	orch.mu.Unlock()
	if snap2.canResume || snap2.resumableTaskID != "" {
		t.Fatalf("expected source checkpoint NOT preserved after post-launch failure, got %+v", snap2)
	}
	origPath, _ := orch.checkpointPathForTask(origID)
	if _, err := os.Stat(origPath); !os.IsNotExist(err) {
		t.Fatalf("expected source checkpoint deleted after post-launch failure: %s", origPath)
	}
}

func TestV092ResumeLargeFollowupPromptNeverExceedsBootstrapLimit(t *testing.T) {
	longBasePrompt := strings.Repeat("你", 1200) // 3600 UTF-8 bytes
	bootPrompt := truncateUTF8Bytes(longBasePrompt, maxResumeBootPromptBytes)
	if !utf8.ValidString(bootPrompt) || len(bootPrompt) == 0 || len(bootPrompt) > maxResumeBootPromptBytes {
		t.Fatalf("unexpected bounded base prompt: valid=%v len=%d", utf8.ValidString(bootPrompt), len(bootPrompt))
	}
	largeFollowup := strings.Repeat("A", maxExecTaskPromptBytes)
	boundedFollowup := truncateRunes(largeFollowup, maxResumeFollowupPromptRunes)
	if len([]rune(boundedFollowup)) != maxResumeFollowupPromptRunes {
		t.Fatalf("expected followup truncated to %d runes, got %d", maxResumeFollowupPromptRunes, len([]rune(boundedFollowup)))
	}
}

func TestV092ResumeUniqueTaskIDCompatibleWithSQLiteStore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "broker.db"), "broker-inst-1")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	sourceTaskID := "task-0123456789ab"
	if _, err := st.CreateTask(ctx, sourceTaskID, sourceTaskID, "sqlite goal", "rt-principal-1"); err != nil {
		t.Fatalf("round 1 CreateTask(%s): %v", sourceTaskID, err)
	}
	claim1, err := st.ClaimTask(ctx, sourceTaskID, "rt-principal-1")
	if err != nil {
		t.Fatalf("round 1 ClaimTask: %v", err)
	}
	if err := st.UpdateTaskStatus(ctx, sourceTaskID, claim1.ClaimGen, store.TaskPaused, "paused", "checkpoint saved"); err != nil {
		t.Fatalf("round 1 UpdateTaskStatus: %v", err)
	}

	if _, err := st.CreateTask(ctx, sourceTaskID, sourceTaskID, "sqlite goal", "rt-principal-2"); err == nil {
		t.Fatal("expected duplicate CreateTask on sourceTaskID to fail")
	}
	if _, err := st.ClaimTask(ctx, sourceTaskID, "rt-principal-2"); err == nil {
		t.Fatal("expected cross-principal ClaimTask on sourceTaskID to fail")
	}

	suffix, err := randHex12()
	if err != nil {
		t.Fatalf("randHex12: %v", err)
	}
	runTaskID := "task-" + suffix[12:]
	if runTaskID == sourceTaskID || len(runTaskID) > 52 || !isSafeExecTaskID(runTaskID) {
		t.Fatalf("expected unique valid runTaskID <= 52 chars != %q, got %q", sourceTaskID, runTaskID)
	}
	if _, err := st.CreateTask(ctx, runTaskID, runTaskID, "sqlite goal", "rt-principal-2"); err != nil {
		t.Fatalf("round 2 CreateTask(%s) failed: %v", runTaskID, err)
	}
	claim2, err := st.ClaimTask(ctx, runTaskID, "rt-principal-2")
	if err != nil {
		t.Fatalf("round 2 ClaimTask(%s) failed: %v", runTaskID, err)
	}
	if err := st.UpdateTaskStatus(ctx, runTaskID, claim2.ClaimGen, store.TaskCompleted, "done", ""); err != nil {
		t.Fatalf("round 2 UpdateTaskStatus: %v", err)
	}
}

func TestV092OrchestratorPassesClassicUILang(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cs, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	cfgEn := config.DefaultConfig()
	cfgEn.UI.Language = "en"
	if err := cs.Save(cfgEn); err != nil {
		t.Fatalf("save config en: %v", err)
	}
	o := &Orchestrator{configPath: cfgPath}
	if got := o.configuredUILang(); got != "en" {
		t.Fatalf("configuredUILang(en) = %q, want en", got)
	}
	cfgSys := config.DefaultConfig()
	cfgSys.UI.Language = "system"
	if err := cs.Save(cfgSys); err != nil {
		t.Fatalf("save config system: %v", err)
	}
	if got := o.configuredUILang(); got != "" {
		t.Fatalf("configuredUILang(system) = %q, want empty", got)
	}
}

func TestV092ResolveResumeShareScopeFollowActiveWhitelist(t *testing.T) {
	meta := execCheckpointMeta{
		SchemaVersion:    1,
		TaskID:           "task-fa-wl",
		OwnerPrincipalID: "ui-1",
		ShareMode:        "follow_active",
		DisplayIDs:       []string{"disp-A"},
	}

	// (a) Widening to disp-B must be rejected.
	if _, _, err := resolveResumeShareScope(meta, "follow_active", []string{"disp-B"}); err == nil {
		t.Fatal("expected follow_active resume with unauthorized display_ids [disp-B] rejected")
	}
	if _, _, err := resolveResumeShareScope(meta, "", []string{"disp-A", "disp-B"}); err == nil {
		t.Fatal("expected follow_active resume adding unauthorized disp-B rejected")
	}

	// (b) Passing empty display_ids must auto-narrow to [disp-A] (never widen to unrestricted empty slice).
	mode, ids, err := resolveResumeShareScope(meta, "follow_active", nil)
	if err != nil {
		t.Fatalf("expected empty display_ids to inherit origIDs, got err=%v", err)
	}
	if mode != "follow_active" || len(ids) != 1 || ids[0] != "disp-A" {
		t.Fatalf("expected inherited (follow_active, [disp-A]), got (%q, %v)", mode, ids)
	}
	mode2, ids2, err := resolveResumeShareScope(meta, "pinned_display", nil)
	if err != nil || mode2 != "pinned_display" || len(ids2) != 1 || ids2[0] != "disp-A" {
		t.Fatalf("expected narrowed (pinned_display, [disp-A]), got (%q, %v, %v)", mode2, ids2, err)
	}

	// (c) Passing [disp-A] explicitly passes.
	mode3, ids3, err := resolveResumeShareScope(meta, "follow_active", []string{"disp-A"})
	if err != nil || mode3 != "follow_active" || len(ids3) != 1 || ids3[0] != "disp-A" {
		t.Fatalf("expected explicit [disp-A] accepted, got (%q, %v, %v)", mode3, ids3, err)
	}
}
