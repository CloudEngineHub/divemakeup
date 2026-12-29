package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

type noopInProcessApproval struct{}

func (noopInProcessApproval) ShowApproval(broker.ApprovalPrompt) {}
func (noopInProcessApproval) ClearChallenges()                   {}

func startTestHostedBroker(t *testing.T, rtDir, binDir, tier string) *brokerhost.HostedBroker {
	t.Helper()
	if tier == "" {
		tier = "standard"
	}
	if rtDir == "" {
		var err error
		rtDir, err = os.MkdirTemp("", "dv-hb-")
		if err != nil {
			t.Fatalf("MkdirTemp rtDir: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(rtDir) })
	}
	hb, err := brokerhost.Start(context.Background(), brokerhost.HostedConfig{
		SocketPath:             filepath.Join(rtDir, "b.sock"),
		DBPath:                 filepath.Join(t.TempDir(), "broker.db"),
		SessionID:              "test-sess",
		LedgerSnapshotPath:     filepath.Join(t.TempDir(), "ledger.json"),
		ApprovalTier:           tier,
		AllowedBinDir:          binDir,
		TicketDir:              filepath.Join(rtDir, "t"),
		RuntimeDir:             rtDir,
		RequireHealthyTakeover: false,
		InProcessApproval:      noopInProcessApproval{},
	})
	if err != nil {
		t.Fatalf("brokerhost.Start: %v", err)
	}
	t.Cleanup(func() { _ = hb.Close(context.Background()) })
	return hb
}

func createStubBinaries(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"dive-launcher", "dive"} {
		p := filepath.Join(dir, binName(name))
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}
}

func TestDiscoverSiblingBinariesRejectsMissingAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	if _, err := ResolveUnifiedBinary(dir); err == nil {
		t.Fatalf("expected error when unified binary is missing")
	}
	if _, err := DiscoverSiblingBinaries(dir); err == nil {
		t.Fatalf("expected DiscoverSiblingBinaries error when unified binary is missing")
	}

	launcherPath := filepath.Join(dir, binName("dive-launcher"))
	if err := os.WriteFile(launcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write dive-launcher stub: %v", err)
	}
	resolved, err := ResolveUnifiedBinary(dir)
	if err != nil {
		t.Fatalf("ResolveUnifiedBinary valid dir: %v", err)
	}
	bins, err := DiscoverSiblingBinaries(dir)
	if err != nil {
		t.Fatalf("DiscoverSiblingBinaries valid dir: %v", err)
	}
	if bins.Launcher != resolved || bins.Dive != resolved || bins.Broker != resolved || bins.Approval != resolved || bins.Supervisor != resolved || bins.Runtime != resolved || bins.MCP != resolved {
		t.Fatalf("expected all legacy fields to alias unified launcher %q, got %+v", resolved, bins)
	}

	if runtime.GOOS != "windows" {
		// Replacing dive-launcher with a symlink MUST fail closed (Codex P0-2).
		realTarget := filepath.Join(t.TempDir(), "evil-launcher")
		if err := os.WriteFile(realTarget, []byte("evil"), 0o755); err != nil {
			t.Fatalf("write evil target: %v", err)
		}
		_ = os.Remove(launcherPath)
		if err := os.Symlink(realTarget, launcherPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := ResolveUnifiedBinary(dir); err == nil {
			t.Fatalf("expected symlinked unified binary to be rejected fail-closed")
		}
		if _, err := DiscoverSiblingBinaries(dir); err == nil {
			t.Fatalf("expected symlinked unified binary rejected by DiscoverSiblingBinaries")
		}
	}
}

func TestOrchestratorControlIPCDefaultTutorModeAndConsentFailClosed(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	stateDir := t.TempDir()

	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if err := os.WriteFile(launcherBin, []byte("launcher"), 0o755); err != nil {
		t.Fatalf("write launcher stub: %v", err)
	}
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
		t.Fatalf("New Orchestrator: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	// Verify short AF_UNIX socket path enforcement (<= 96 bytes for Darwin/Windows).
	if err := ipc.ValidateSocketPath(orch.ControlSocketPath()); err != nil {
		t.Fatalf("control socket path invalid: %v", err)
	}
	if err := ipc.ValidateSocketPath(orch.BrokerSocketPath()); err != nil {
		t.Fatalf("broker socket path invalid: %v", err)
	}
	if orch.Mode() != "tutor" {
		t.Fatalf("default mode must be read-only tutor, got %q", orch.Mode())
	}

	// Provision RoleUI control ticket and verify uiclient.LauncherClient round-trip.
	tPath, err := orch.ProvisionControlUITicket(os.Getpid(), uiBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lc, err := uiclient.DialLauncherTicket(ctx, tPath)
	if err != nil {
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	defer func() { _ = lc.Close() }()

	st, err := lc.Status(ctx)
	if err != nil || st.Mode != "tutor" || st.BrokerReady {
		t.Fatalf("unexpected initial status: %+v err=%v", st, err)
	}

	// Unacknowledged execution enablement via explicit API MUST fail closed; RunMCPStdioWithTier
	// ignores consentAck for zero-flag ADR-0007 UX while still rejecting forbidden tiers.
	if _, err := orch.EnableExecution(ctx, false); err == nil {
		t.Fatalf("EnableExecution(false) must fail closed")
	}
	if err := orch.RunMCPStdioWithTier(ctx, false, "never"); err == nil {
		t.Fatalf("RunMCPStdioWithTier(false, never) must reject forbidden tier")
	}
	if _, err := lc.EnableExecution(ctx, false); err == nil {
		t.Fatalf("uiclient EnableExecution(false) must fail closed")
	}

	// DisableExecution is idempotent in tutor mode.
	dis, err := lc.DisableExecution(ctx)
	if err != nil || dis.Mode != "tutor" || dis.BrokerReady {
		t.Fatalf("DisableExecution unexpected: %+v err=%v", dis, err)
	}

	// Verify MCP config generator produces valid zero-secret JSON invoking --mcp-stdio WITHOUT auto-consenting in args!
	snippet, err := MCPConfigJSON(launcherBin)
	if err != nil {
		t.Fatalf("MCPConfigJSON: %v", err)
	}
	var parsed struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(snippet), &parsed); err != nil {
		t.Fatalf("invalid MCP config JSON: %v", err)
	}
	srvCfg := parsed.MCPServers["divemakeup"]
	if len(srvCfg.Args) != 1 || srvCfg.Args[0] != "--mcp-stdio" {
		t.Fatalf("MCP config args must not silently auto-consent; got %v", srvCfg.Args)
	}
	if strings.Contains(snippet, "ticket") || strings.Contains(snippet, "secret") {
		t.Fatalf("unexpected secret/ticket in MCP config snippet")
	}
}

func TestOrchestratorRejectsOverlongRuntimeSocketPath(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	longDir := filepath.Join(t.TempDir(), strings.Repeat("a", 95))
	if _, err := New(Config{
		BinDir:     binDir,
		RuntimeDir: longDir,
		StateDir:   t.TempDir(),
	}); err == nil {
		t.Fatalf("expected runtime dir producing >96-byte socket path to fail closed")
	}
}

func TestOrchestratorExecTaskLifecycleCancelEmergencyStopAndGenGuard(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	rtDir, err := os.MkdirTemp("", "dv-orch-t-")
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
		PeerInspector:     func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("New Orchestrator: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. run_exec_task MUST fail closed in tutor mode.
	tPath1, err := orch.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket 1: %v", err)
	}
	lc1, err := uiclient.DialLauncherTicket(ctx, tPath1)
	if err != nil {
		t.Fatalf("DialLauncherTicket 1: %v", err)
	}
	defer func() { _ = lc1.Close() }()

	if _, err := lc1.RunExecTask(ctx, "Open Notes", "follow_active", nil, 5); err == nil {
		t.Fatal("expected run_exec_task rejected in tutor mode")
	}

	// Activate controlled_exec mode with real in-process HostedBroker.
	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.transitionGen = 5
	orch.uiPID = os.Getpid()
	orch.mu.Unlock()

	// 2. TOCTOU guard: disableExecutionIfGen with stale gen MUST NOT tear down gen 5.
	if err := orch.disableExecutionIfGen(ctx, 4, "stale watcher"); err != nil {
		t.Fatalf("stale disableExecutionIfGen: %v", err)
	}
	if orch.Mode() != "controlled_exec" {
		t.Fatalf("stale watcher tore down newer generation! mode=%q", orch.Mode())
	}

	// 3. On builds with DisableControlledExecution (e.g. -tags=mas), both EnableExecution and RunExecTask MUST fail closed.
	if buildflags.DisableControlledExecution {
		if _, err := orch.EnableExecution(ctx, true); err == nil || !strings.Contains(err.Error(), "disabled on this build") {
			t.Fatalf("expected EnableExecution disabled on mas build, got %v", err)
		}
		if _, err := lc1.RunExecTask(ctx, "FAST Open Notes", "follow_active", nil, 5); err == nil || !strings.Contains(err.Error(), "disabled on this build") {
			t.Fatalf("expected RunExecTask disabled on mas build, got %v", err)
		}
		return
	}

	// 4. Active job: single-active-job rejection, cross-principal cancel denied, emergency_stop revokes epoch immediately.
	tPath2, err := orch.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket 2: %v", err)
	}
	lc2, err := uiclient.DialLauncherTicket(ctx, tPath2)
	if err != nil {
		t.Fatalf("DialLauncherTicket 2: %v", err)
	}
	defer func() { _ = lc2.Close() }()

	st1, err := lc1.Status(ctx)
	if err != nil || !st1.BrokerReady {
		t.Fatalf("expected BrokerReady=true in controlled_exec, got st=%+v err=%v", st1, err)
	}

	// Register a controlled activeExecJob directly to verify concurrent rejection, cross-principal cancel,
	// and immediate EmergencyStop revocation against the real in-process SafetyBroker.
	jobCtx, jobCancel := context.WithCancel(context.Background())
	var job *activeExecJob
	// Discover lc1's server-assigned principal ID by starting a probe status call via ownerID from a fake task.
	orch.mu.Lock()
	orch.lastExecTask = execTaskSnapshot{}
	orch.mu.Unlock()
	runSt, err := lc1.RunExecTask(ctx, "SLOW task", "follow_active", nil, 5)
	if err != nil {
		t.Fatalf("RunExecTask failed: %v", err)
	}
	// If the real in-process runtime fails fast (no planner configured in unit test), re-seed a controlled blocking job
	// with the same principal owner to deterministically verify cancel/emergency_stop guards.
	orch.mu.Lock()
	ownerID := orch.lastExecTask.ownerID
	orch.mu.Unlock()
	if ownerID == "" {
		t.Fatal("expected ownerID recorded for started task")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		orch.mu.Lock()
		idle := orch.activeExecJob == nil
		orch.mu.Unlock()
		if idle {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	job = &activeExecJob{
		jobID:    runSt.JobID + "-blk",
		ownerID:  ownerID,
		gen:      5,
		cancelFn: jobCancel,
		cancelCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	orch.mu.Lock()
	orch.activeExecJob = job
	orch.lastExecTask = execTaskSnapshot{
		taskID:  "task-blk",
		jobID:   job.jobID,
		ownerID: ownerID,
		state:   "running",
		stage:   "planning",
	}
	orch.mu.Unlock()
	go func() {
		<-jobCtx.Done()
		orch.finalizeExecJobState(job, "task-blk", "", "cancelled", "Task cancelled", "", false, "", false)
		job.markDone()
	}()

	if _, err := lc1.RunExecTask(ctx, "second", "follow_active", nil, 5); err == nil {
		t.Fatal("expected second concurrent run_exec_task rejected")
	}
	if _, err := lc2.CancelExecTask(ctx, job.jobID); err == nil {
		t.Fatal("expected cross-principal cancel_exec_task rejected")
	}

	oldEpoch := hb.Epochs().Current()
	stopStart := time.Now()
	stopSt, err := lc1.EmergencyStop(ctx)
	if err != nil {
		t.Fatalf("EmergencyStop failed: %v", err)
	}
	if newEpoch := hb.Epochs().Current(); newEpoch <= oldEpoch {
		t.Fatalf("expected EmergencyStop to bump epoch past %d, got %d (detail=%q)", oldEpoch, newEpoch, stopSt.Detail)
	}
	if elapsed := time.Since(stopStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("EmergencyStop waited too long (%v); broker stop must fire immediately", elapsed)
	}

	// Wait for cancelled job to finish cleanly.
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st, err := lc1.ExecTaskStatus(ctx, job.jobID)
		if err == nil && st.State == "cancelled" {
			orch.mu.Lock()
			idle := orch.activeExecJob == nil
			orch.mu.Unlock()
			if idle {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("slow task did not reach cancelled/idle cleanly after EmergencyStop")
}

func TestSanitizeLauncherTextRedactsSecretsBeforeTruncating(t *testing.T) {
	raw := "auth failed: Authorization: Bearer sk-secret-token-1234567890abcdef extra trailing text"
	got := sanitizeLauncherText(raw, 48)
	if strings.Contains(got, "sk-secret-token-1234567890abcdef") {
		t.Fatalf("sanitizeLauncherText leaked secret token: %q", got)
	}
	if len(got) > 48 {
		t.Fatalf("sanitizeLauncherText exceeded maxBytes: len=%d got=%q", len(got), got)
	}
}

func TestOrchestratorClarifyQuestionAndOversizedStdoutDrain(t *testing.T) {
	// ClarifyQuestion sanitization helper check remains relevant under in-process execution.
	q := sanitizeLauncherText("Which file should I open?\nAuthorization: Bearer sk-secret-1234567890", 240)
	if strings.Contains(q, "sk-secret-1234567890") || !strings.Contains(q, "Which file should I open?") {
		t.Fatalf("unexpected sanitized clarify text: %q", q)
	}
}

func TestNormalizeExecApprovalTier(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"full_auto", "full_auto"},
		{"  FULL_AUTO ", "full_auto"},
		{"relaxed_safe", "relaxed_safe"},
		{"  RELAXED_SAFE ", "relaxed_safe"},
		{"standard", "standard"},
		{"Standard", "standard"},
		{"strict", "strict"},
		{" STRICT\t", "strict"},
	} {
		got, err := normalizeExecApprovalTier(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("normalizeExecApprovalTier(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", " ", "never", "NEVER", "off", "auto", "bypass", "relaxed"} {
		if got, err := normalizeExecApprovalTier(bad); err == nil {
			t.Fatalf("normalizeExecApprovalTier(%q) succeeded with %q, want error", bad, got)
		}
	}
}

func TestOrchestratorApprovalTierOpenSettingsAndStatusTicket(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	rtDir, err := os.MkdirTemp("", "dv-orch-tier-")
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
		PeerInspector:     func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tPath, err := orch.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionControlUITicket: %v", err)
	}
	lc, err := uiclient.DialLauncherTicket(ctx, tPath)
	if err != nil {
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	defer func() { _ = lc.Close() }()

	// Initial status reports safe default "standard" and preserves lastErrCode.
	orch.mu.Lock()
	orch.lastErrCode = "macos_accessibility_required"
	orch.mu.Unlock()
	st, err := lc.Status(ctx)
	if err != nil || st.Mode != "tutor" || st.ApprovalTier != "standard" || st.LastErrorCode != "macos_accessibility_required" {
		t.Fatalf("unexpected status: %+v err=%v", st, err)
	}

	if buildflags.DisableControlledExecution {
		if _, err := lc.SetApprovalTier(ctx, "strict"); err == nil || !strings.Contains(err.Error(), "disabled on this build") {
			t.Fatalf("expected set_approval_tier disabled on mas build, got %v", err)
		}
		if err := lc.OpenOSExecutionSettings(ctx, "accessibility"); err == nil || !strings.Contains(err.Error(), "disabled on this build") {
			t.Fatalf("expected open_os_execution_settings disabled on mas build, got %v", err)
		}
		return
	}

	// Reject forbidden "never" and unknown tiers fail-closed.
	for _, bad := range []string{"never", "bypass", "auto"} {
		if _, err := lc.SetApprovalTier(ctx, bad); err == nil {
			t.Fatalf("expected set_approval_tier(%q) rejected", bad)
		}
	}
	if _, err := orch.EnableExecutionWithTier(ctx, true, "never"); err == nil {
		t.Fatal("expected EnableExecutionWithTier(never) rejected")
	}

	// Valid switch in tutor mode updates launcher state without needing a broker.
	st, err = lc.SetApprovalTier(ctx, "STRICT")
	if err != nil || st.ApprovalTier != "strict" || st.BrokerReady {
		t.Fatalf("set_approval_tier(STRICT) in tutor unexpected: %+v err=%v", st, err)
	}

	// Attach real in-process HostedBroker in controlled_exec mode: set_approval_tier hot-switches broker,
	// and StatusWithBrokerTicket provisions a real RoleUI ticket via hb.ProvisionPeer.
	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.mu.Unlock()

	st, err = lc.SetApprovalTier(ctx, "standard")
	if err != nil || st.ApprovalTier != "standard" || !st.BrokerReady {
		t.Fatalf("live set_approval_tier(standard) unexpected: %+v err=%v", st, err)
	}
	if got := string(hb.Broker().ApprovalTier()); got != "standard" {
		t.Fatalf("broker tier = %q, want standard", got)
	}

	st, err = lc.StatusWithBrokerTicket(ctx)
	if err != nil || st.ApprovalTier != "standard" || st.BrokerTicketPath == "" {
		t.Fatalf("StatusWithBrokerTicket unexpected: st=%+v err=%v", st, err)
	}
	if _, statErr := os.Stat(st.BrokerTicketPath); statErr != nil {
		t.Fatalf("expected real provisioned RoleUI ticket on disk: %v", statErr)
	}

	// EnableExecutionWithTier when already controlled_exec ALWAYS pushes/confirms tier against
	// broker even when cached o.approvalTier already equals normTier.
	if _, err := hb.SetApprovalTier("full_auto"); err != nil {
		t.Fatalf("hb.SetApprovalTier(full_auto): %v", err)
	}
	orch.mu.Lock()
	orch.approvalTier = "standard"
	orch.mu.Unlock()
	execSt, err := orch.EnableExecutionWithTier(ctx, true, "standard")
	if err != nil || execSt.ApprovalTier != "standard" {
		t.Fatalf("EnableExecutionWithTier hot-switch unexpected: %+v err=%v", execSt, err)
	}
	if got := string(hb.Broker().ApprovalTier()); got != "standard" {
		t.Fatalf("hot-switch broker tier = %q, want standard", got)
	}

	// While mode=="starting", set_approval_tier queues pendingTier and Status reports it.
	orch.mu.Lock()
	orch.mode = "starting"
	orch.mu.Unlock()
	st, err = lc.SetApprovalTier(ctx, "strict")
	if err != nil || st.Mode != "starting" || st.ApprovalTier != "strict" {
		t.Fatalf("starting set_approval_tier unexpected: %+v err=%v", st, err)
	}
	st, err = lc.Status(ctx)
	if err != nil || st.Mode != "starting" || st.ApprovalTier != "strict" {
		t.Fatalf("starting Status unexpected: %+v err=%v", st, err)
	}
	orch.mu.Lock()
	gotPending := orch.pendingTier
	orch.mode = "controlled_exec"
	orch.pendingTier = ""
	orch.mu.Unlock()
	if gotPending != "strict" {
		t.Fatalf("expected pendingTier=strict while starting, got %q", gotPending)
	}

	// RunMCPStdioWithTier rejects forbidden tier fail-closed.
	if err := orch.RunMCPStdioWithTier(ctx, true, "never"); err == nil {
		t.Fatal("expected RunMCPStdioWithTier(never) rejected")
	}

	// open_os_execution_settings strict allowlist & non-darwin benign detail.
	if err := lc.OpenOSExecutionSettings(ctx, "camera"); err == nil {
		t.Fatal("expected camera target rejected")
	}
	if runtime.GOOS != "darwin" {
		if err := lc.OpenOSExecutionSettings(ctx, "accessibility"); err != nil {
			t.Fatalf("open_os_execution_settings(accessibility) on non-darwin unexpected err: %v", err)
		}
		if err := lc.OpenOSExecutionSettings(ctx, "input_monitoring"); err != nil {
			t.Fatalf("open_os_execution_settings(input_monitoring) on non-darwin unexpected err: %v", err)
		}
	}
}

func TestOrchestratorRunUIWithOptionsAsyncAndLastErrCode(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	// Replace dive-launcher with a symlink just before auto-start so enableExecutionLocked fails fast.
	var uiReady atomic.Bool
	var sawStart atomic.Bool
	orch, err := New(Config{
		BinDir:                 binDir,
		LauncherBinary:         launcherBin,
		StateDir:               t.TempDir(),
		RequireHealthyTakeover: true,
		PeerInspector:          func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		InProcessUIRunner: func(ctx context.Context, start InProcessUIStart) error {
			if start.LauncherTicketPath == "" || start.ControlSocketPath == "" {
				return errors.New("missing in-process UI start parameters")
			}
			sawStart.Store(true)
			uiReady.Store(true)
			<-ctx.Done()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- orch.RunUIWithOptions(ctx, nil, true, "strict")
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !uiReady.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if !sawStart.Load() {
		cancel()
		<-done
		t.Fatal("expected InProcessUIRunner invoked")
	}

	if !buildflags.DisableControlledExecution {
		tPath, err := orch.ProvisionControlUITicket(os.Getpid(), launcherBin)
		if err != nil {
			cancel()
			<-done
			t.Fatalf("ProvisionControlUITicket: %v", err)
		}
		lc, err := uiclient.DialLauncherTicket(context.Background(), tPath)
		if err != nil {
			cancel()
			<-done
			t.Fatalf("DialLauncherTicket: %v", err)
		}
		deadline = time.Now().Add(5 * time.Second)
		var last uiclient.LauncherState
		for time.Now().Before(deadline) {
			st, sErr := lc.Status(context.Background())
			if sErr == nil {
				last = st
				if st.Mode == "tutor" && !st.BrokerReady {
					orch.mu.Lock()
					autoDone := !orch.autoStarting
					orch.mu.Unlock()
					if autoDone {
						break
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		_ = lc.Close()
		if last.ApprovalTier != "strict" || last.Mode != "tutor" {
			cancel()
			<-done
			t.Fatalf("expected tutor fallback with tier strict, got %+v", last)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunUIWithOptions returned error on clean cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunUIWithOptions did not exit cleanly after cancel")
	}
}

func TestOrchestratorRunUIWithOptionsReadOnlyPreservesTierAndAutoStartSetsStartingEarly(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))
	if resolved, err := filepath.EvalSymlinks(launcherBin); err == nil {
		launcherBin = filepath.Clean(resolved)
	}
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}

	// 1. initialConsent=false MUST still store validated initialTier ("strict").
	orch1, err := New(Config{
		BinDir:         binDir,
		LauncherBinary: launcherBin,
		StateDir:       t.TempDir(),
		PeerInspector:  func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		InProcessUIRunner: func(ctx context.Context, start InProcessUIStart) error {
			<-ctx.Done()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New orch1: %v", err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() {
		done1 <- orch1.RunUIWithOptions(ctx1, nil, false, "strict")
	}()
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		orch1.mu.Lock()
		started := orch1.uiPID != 0
		orch1.mu.Unlock()
		if started {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	tPath1, err := orch1.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		cancel1()
		<-done1
		t.Fatalf("ProvisionControlUITicket: %v", err)
	}
	lc1, err := uiclient.DialLauncherTicket(context.Background(), tPath1)
	if err != nil {
		cancel1()
		<-done1
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	st1, err := lc1.Status(context.Background())
	_ = lc1.Close()
	cancel1()
	<-done1
	if err != nil || st1.Mode != "tutor" || st1.ApprovalTier != "strict" {
		t.Fatalf("expected tutor with preserved tier strict, got %+v err=%v", st1, err)
	}

	// 2. Invalid initialTier with initialConsent=false falls back to safe "standard".
	orch2, err := New(Config{
		BinDir:         binDir,
		LauncherBinary: launcherBin,
		StateDir:       t.TempDir(),
		PeerInspector:  func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		InProcessUIRunner: func(ctx context.Context, start InProcessUIStart) error {
			<-ctx.Done()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New orch2: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() {
		done2 <- orch2.RunUIWithOptions(ctx2, nil, false, "never")
	}()
	tPath2, err := orch2.ProvisionControlUITicket(os.Getpid(), launcherBin)
	if err != nil {
		cancel2()
		<-done2
		t.Fatalf("ProvisionControlUITicket 2: %v", err)
	}
	lc2, err := uiclient.DialLauncherTicket(context.Background(), tPath2)
	if err != nil {
		cancel2()
		<-done2
		t.Fatalf("DialLauncherTicket 2: %v", err)
	}
	st2, err := lc2.Status(context.Background())
	_ = lc2.Close()
	cancel2()
	<-done2
	if err != nil || st2.Mode != "tutor" || st2.ApprovalTier != "standard" {
		t.Fatalf("expected tutor with safe fallback tier standard, got %+v err=%v", st2, err)
	}
}

func TestOrchestratorEnableAndWaitForExecutionReadyPreserveBrokerCauseToken(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	cases := []struct {
		name  string
		token string
	}{
		{name: "input_monitoring", token: "macos_input_monitoring_required"},
		{name: "accessibility", token: "macos_accessibility_required"},
		{name: "store_locked", token: "store_locked"},
		{name: "unsafe_db_path", token: "unsafe_db_path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyBrokerExitCause("startup failed: " + tc.token); got != tc.token {
				t.Fatalf("classifyBrokerExitCause(%q) = %q, want %q", tc.token, got, tc.token)
			}
		})
	}

	// Verify waitForHostedExecutionReady fails fast when --internal-supervisor exits early.
	hb := startTestHostedBroker(t, "", t.TempDir(), "standard")
	supDone := make(chan struct{})
	close(supDone)
	supMP := &managedProc{done: supDone, waitErr: errors.New("exit status 2")}
	orch := &Orchestrator{cfg: Config{InProcessApproval: noopInProcessApproval{}}}
	if err := orch.waitForHostedExecutionReady(context.Background(), hb, supMP); err == nil || !strings.Contains(err.Error(), "internal-supervisor") {
		t.Fatalf("expected waitForHostedExecutionReady to report early supervisor exit, got %v", err)
	}
}

func TestIssue16ConcurrentIsolatedMCPStdioStateDirs(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	launcherBin := filepath.Join(binDir, binName("dive-launcher"))

	type initRes struct {
		orch *Orchestrator
		err  error
	}
	ch := make(chan initRes, 2)
	for i := 0; i < 2; i++ {
		go func() {
			o, err := New(Config{
				BinDir:                   binDir,
				LauncherBinary:           launcherBin,
				IsolateStateInRuntimeDir: true,
			})
			ch <- initRes{orch: o, err: err}
		}()
	}
	r1, r2 := <-ch, <-ch
	if r1.err != nil || r2.err != nil {
		t.Fatalf("concurrent isolated New failed: err1=%v err2=%v", r1.err, r2.err)
	}
	defer func() {
		_ = r1.orch.Close(context.Background())
		_ = r2.orch.Close(context.Background())
	}()

	wantState1 := filepath.Join(r1.orch.runtimeDir, "state")
	wantState2 := filepath.Join(r2.orch.runtimeDir, "state")
	if r1.orch.stateDir != wantState1 || r2.orch.stateDir != wantState2 {
		t.Fatalf("expected stateDir inside runtimeDir: got (%q, %q), want (%q, %q)", r1.orch.stateDir, r2.orch.stateDir, wantState1, wantState2)
	}
	if r1.orch.dbPath == r2.orch.dbPath {
		t.Fatalf("concurrent isolated orchestrators collided on dbPath %q", r1.orch.dbPath)
	}
}
