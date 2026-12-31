package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/mcpserver"
	"github.com/web-casa/divemakeup/internal/store"
)

func TestMCPServerVersionAndOpenURLAppField(t *testing.T) {
	if mcpserver.ServerVersion != "0.12.0" {
		t.Fatalf("expected ServerVersion 0.12.0, got %q", mcpserver.ServerVersion)
	}

	var mu sync.Mutex
	var gotProps []domain.ActionProposal
	stub := &recordingMCPBackend{
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			gotProps = append(gotProps, p)
			mu.Unlock()
			return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
		},
	}
	srv, err := mcpserver.NewServer(stub)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()
	stT, clT := mcp.NewInMemoryTransports()
	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(srvCtx, stT) }()

	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	// 1. open_url passes trimmed app field to backend.
	res1, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"action_id":      "mcp-open-url-1",
			"session_id":     "sess-1",
			"epoch":          1,
			"observation_id": "obs-1",
			"kind":           "open_url",
			"text":           "https://www.google.com",
			"app":            "  Safari  ",
		},
	})
	if err != nil || res1.IsError {
		t.Fatalf("open_url propose failed: res=%+v err=%v", res1, err)
	}

	// 2. Non-open_url passes app through so SafetyBroker enforces fail-closed rejection.
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"action_id":      "mcp-click-app-1",
			"session_id":     "sess-1",
			"epoch":          1,
			"observation_id": "obs-2",
			"kind":           "click",
			"x":              10,
			"y":              20,
			"app":            "Safari",
		},
	})
	if err != nil || res2.IsError {
		t.Fatalf("click with app propose failed unexpectedly at stub: res=%+v err=%v", res2, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotProps) != 2 {
		t.Fatalf("expected 2 proposals, got %d", len(gotProps))
	}
	if gotProps[0].Action.Kind != domain.ActionOpenURL || gotProps[0].Action.Text != "https://www.google.com" || gotProps[0].Action.App != "Safari" {
		t.Fatalf("unexpected open_url proposal: %+v", gotProps[0].Action)
	}
	if gotProps[1].Action.Kind != domain.ActionClick || gotProps[1].Action.App != "Safari" {
		t.Fatalf("expected click proposal to pass app through for broker rejection, got %+v", gotProps[1].Action)
	}
}

func TestMCPProposeActionScrollSchemaDocumentsDirection(t *testing.T) {
	srv, err := mcpserver.NewServer(&recordingMCPBackend{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()
	stT, clT := mcp.NewInMemoryTransports()
	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(srvCtx, stT) }()

	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var propSchema map[string]any
	var foundActionResult bool
	for _, tool := range listed.Tools {
		if tool.Name == "divemakeup_action_result" {
			foundActionResult = true
		}
		if tool.Name != "divemakeup_propose_action" {
			continue
		}
		raw, mErr := json.Marshal(tool.InputSchema)
		if mErr != nil {
			t.Fatalf("marshal InputSchema: %v", mErr)
		}
		if uErr := json.Unmarshal(raw, &propSchema); uErr != nil {
			t.Fatalf("unmarshal InputSchema: %v", uErr)
		}
	}
	if !foundActionResult {
		t.Fatal("divemakeup_action_result tool not found in ListTools")
	}
	if propSchema == nil {
		t.Fatal("divemakeup_propose_action tool not found in ListTools")
	}
	props, ok := propSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected InputSchema properties: %+v", propSchema)
	}
	dxMap, _ := props["delta_x"].(map[string]any)
	dyMap, _ := props["delta_y"].(map[string]any)
	dxDesc, _ := dxMap["description"].(string)
	dyDesc, _ := dyMap["description"].(string)
	if !strings.Contains(strings.ToLower(dxDesc), "positive scrolls right, negative scrolls left") {
		t.Fatalf("delta_x schema description missing direction convention: %q", dxDesc)
	}
	if !strings.Contains(strings.ToLower(dyDesc), "positive scrolls up, negative scrolls down") {
		t.Fatalf("delta_y schema description missing direction convention: %q", dyDesc)
	}
}

type recordingMCPBackend struct {
	onAcquireLease func(sessionID string) (ipc.LeaseResponse, error)
	onReleaseLease func(ctx context.Context) (ipc.LeaseResponse, error)
	onObserve      func(req ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error)
	onPropose      func(domain.ActionProposal) (domain.ActionResult, error)
	onActionResult func(string) (ipc.ActionResultResponse, error)
}

func (b *recordingMCPBackend) Status(context.Context) (ipc.BrokerStatusResponse, error) {
	return ipc.BrokerStatusResponse{}, nil
}
func (b *recordingMCPBackend) Observe(_ context.Context, req ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
	if b.onObserve != nil {
		return b.onObserve(req)
	}
	return ipc.BrokerObserveResponse{}, nil
}
func (b *recordingMCPBackend) AcquireLease(_ context.Context, sessionID string) (ipc.LeaseResponse, error) {
	if b.onAcquireLease != nil {
		return b.onAcquireLease(sessionID)
	}
	return ipc.LeaseResponse{}, nil
}
func (b *recordingMCPBackend) ReleaseLease(ctx context.Context) (ipc.LeaseResponse, error) {
	if b.onReleaseLease != nil {
		return b.onReleaseLease(ctx)
	}
	return ipc.LeaseResponse{}, nil
}
func (b *recordingMCPBackend) ProposeAction(_ context.Context, p domain.ActionProposal) (domain.ActionResult, error) {
	if b.onPropose != nil {
		return b.onPropose(p)
	}
	return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
}
func (b *recordingMCPBackend) ActionResult(_ context.Context, actionID string) (ipc.ActionResultResponse, error) {
	if b.onActionResult != nil {
		return b.onActionResult(actionID)
	}
	return ipc.ActionResultResponse{ActionID: actionID, State: "finished", Outcome: domain.OutcomeRejected, Reason: "local target patch drifted", Epoch: 4}, nil
}
func (b *recordingMCPBackend) ListTasks(context.Context, int) (ipc.TaskListResponse, error) {
	return ipc.TaskListResponse{}, nil
}
func (b *recordingMCPBackend) CreateTask(context.Context, ipc.TaskCreateRequest) (ipc.TaskSummary, error) {
	return ipc.TaskSummary{}, nil
}
func (b *recordingMCPBackend) ReadVFS(context.Context, string) (ipc.VFSFileResponse, error) {
	return ipc.VFSFileResponse{}, nil
}
func (b *recordingMCPBackend) PatchVFS(context.Context, ipc.VFSPatchRequest) (ipc.VFSFileResponse, error) {
	return ipc.VFSFileResponse{}, nil
}

type blockingTestExecutor struct {
	mu           sync.Mutex
	blockNext    bool
	startedCh    chan struct{}
	canceledSeen bool
}

func (e *blockingTestExecutor) Execute(ctx context.Context, _ domain.Action) (domain.Outcome, error) {
	e.mu.Lock()
	block := e.blockNext
	e.blockNext = false
	ch := e.startedCh
	e.mu.Unlock()
	if block {
		if ch != nil {
			close(ch)
		}
		<-ctx.Done()
		e.mu.Lock()
		e.canceledSeen = true
		e.mu.Unlock()
		return domain.OutcomeRejected, ctx.Err()
	}
	return domain.OutcomeVerified, nil
}
func (e *blockingTestExecutor) ReleaseKey(string) error    { return nil }
func (e *blockingTestExecutor) ReleaseButton(string) error { return nil }

func setupBrokerAndMCP(t *testing.T, exec broker.Executor) (*broker.Daemon, *store.Store, *mcp.ClientSession, *mcpserver.IPCBackend, func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	st, err := store.Open(dbPath, "broker-mcp-test")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	peer := ipc.PeerIdentity{PID: 4242, BinaryPath: "/usr/local/bin/dive-mcp"}

	// macOS AF_UNIX sun_path is capped at 104 bytes; long t.TempDir() paths under /var/folders exceed it.
	sockPath := filepath.Join(dir, "b.sock")
	if len(sockPath) > 90 {
		shortDir, mkErr := os.MkdirTemp("", "dv-")
		if mkErr != nil {
			_ = st.Close()
			t.Fatalf("MkdirTemp short sock dir: %v", mkErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockPath = filepath.Join(shortDir, "b.sock")
	}

	daemon, err := broker.NewDaemon(broker.DaemonConfig{
		SocketPath:    sockPath,
		Store:         st,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		BrokerConfig: broker.Config{
			SessionID: "sess-mcp-e2e",
			Executor:  exec,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    time.Now(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-1",
						PID:                  100,
						ProcessStartUnixNano: 1,
						AppID:                "com.example.editor",
						Title:                "Editor",
						Integrity:            domain.IntegrityMedium,
						Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
					},
				}, nil
			},
		},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("NewDaemon: %v", err)
	}
	daemon.Broker().SetTakeoverMonitorHealthy(true)

	// Connect an isolated RoleApproval subscriber so high-risk actions can mint challenges cleanly.
	appSecret, err := daemon.Authenticator().RegisterPrincipal("approval-1", domain.RoleApproval, peer)
	if err != nil {
		t.Fatalf("register approval: %v", err)
	}
	ctx := context.Background()
	appClient, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "approval-1", appSecret)
	if err != nil {
		t.Fatalf("dial approval: %v", err)
	}
	if err := appClient.SubscribeApproval(ctx); err != nil {
		t.Fatalf("subscribe approval: %v", err)
	}

	// Register and dial MCP principal over real authenticated AF_UNIX IPC.
	mcpSecret, err := daemon.Authenticator().RegisterPrincipal("mcp-client-1", domain.RoleMCP, peer)
	if err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	mcpIPC, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "mcp-client-1", mcpSecret)
	if err != nil {
		t.Fatalf("dial mcp: %v", err)
	}
	backend, err := mcpserver.NewIPCBackend(ctx, mcpIPC, 2*time.Second)
	if err != nil {
		t.Fatalf("NewIPCBackend: %v", err)
	}
	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	serverT, clientT := mcp.NewInMemoryTransports()
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- srv.Run(srvCtx, serverT)
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		srvCancel()
		t.Fatalf("client.Connect: %v", err)
	}

	cleanup := func() {
		_ = session.Close()
		srvCancel()
		<-srvDone
		_ = backend.Close()
		_ = appClient.Close()
		_ = daemon.Close()
		_ = st.Close()
	}
	return daemon, st, session, backend, cleanup
}

func TestMCPServerEndToEndBrokerACLsAndApprovalIsolation(t *testing.T) {
	exec := &blockingTestExecutor{}
	daemon, st, session, backend, cleanup := setupBrokerAndMCP(t, exec)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Seed another principal's task + permanent memory file to verify strict ACL boundaries (Codex P0-1).
	if _, err := st.CreateTask(ctx, "task_other", "Other User Task", "secret", "runtime-other"); err != nil {
		t.Fatalf("seed other task: %v", err)
	}
	uiAccess := store.VFSAccess{PrincipalID: "ui-user", Role: domain.RoleUI, AllowPermanentMemoryWrite: true, Origin: store.OriginUser}
	if _, err := st.WriteVFS(ctx, uiAccess, "task_other/notes.md", "private notes\n"); err != nil {
		t.Fatalf("seed other notes: %v", err)
	}
	if _, err := st.WriteVFS(ctx, uiAccess, "memory.md", "stable user memory\n"); err != nil {
		t.Fatalf("seed memory.md: %v", err)
	}

	// 1. Status & Lease acquisition via official MCP protocol.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_acquire_lease", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("acquire lease failed: res=%+v err=%v", res, err)
	}
	var lease ipc.LeaseResponse
	rawLease, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(rawLease, &lease); err != nil || !lease.Acquired || lease.SessionID != "sess-mcp-e2e" {
		t.Fatalf("unexpected lease response: %+v raw=%s", lease, string(rawLease))
	}

	// 2. Observe-first required, then high-risk click pauses with ApprovalRequired=true and NEVER leaks any ChallengeNonce!
	obsRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_observe", Arguments: map[string]any{}})
	if err != nil || obsRes.IsError {
		t.Fatalf("observe failed: res=%+v err=%v", obsRes, err)
	}
	var obsOut ipc.BrokerObserveResponse
	rawObs, _ := json.Marshal(obsRes.StructuredContent)
	if err := json.Unmarshal(rawObs, &obsOut); err != nil || obsOut.ObservationID == "" {
		t.Fatalf("unexpected observe response: %+v raw=%s", obsOut, string(rawObs))
	}

	propRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"action_id":      "mcp-act-click-1",
			"session_id":     lease.SessionID,
			"epoch":          lease.Epoch,
			"observation_id": obsOut.ObservationID,
			"kind":           "click",
			"x":              120,
			"y":              140,
			"summary":        "click submit",
		},
	})
	if err != nil || propRes.IsError {
		t.Fatalf("propose click failed: res=%+v err=%v", propRes, err)
	}
	rawProp, _ := json.Marshal(propRes)
	if strings.Contains(strings.ToLower(string(rawProp)), "nonce") {
		// Never print rawProp on failure to avoid leaking any secret nonce into CI logs (Codex P2-7, AGENTS.md §3.10).
		t.Fatal("SECURITY FAILURE: challenge nonce field leaked in MCP tool response")
	}
	var propOut mcpserver.ProposeActionOutput
	scBytes, _ := json.Marshal(propRes.StructuredContent)
	if err := json.Unmarshal(scBytes, &propOut); err != nil || !propOut.ApprovalRequired || propOut.ChallengeID == "" {
		t.Fatalf("expected approval pause for MCP click, got %+v", propOut)
	}

	// 3. Task creation + owned task note patch succeeds; cross-principal & permanent memory writes are DENIED!
	createRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_task_create",
		Arguments: map[string]any{
			"id":     "task_mcp1",
			"title":  "MCP Owned Task",
			"prompt": "record notes",
		},
	})
	if err != nil || createRes.IsError {
		t.Fatalf("task_create failed: res=%+v err=%v", createRes, err)
	}

	patchOwn, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_vfs_patch",
		Arguments: map[string]any{
			"path":     "task_mcp1/notes.md",
			"old_text": "",
			"new_text": "# Progress\n- step 1\n",
		},
	})
	if err != nil || patchOwn.IsError {
		t.Fatalf("owned task notes patch failed: res=%+v err=%v", patchOwn, err)
	}

	// Task list returns ONLY tasks owned by mcp-client-1 (never runtime-other!).
	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_task_list", Arguments: map[string]any{}})
	if err != nil || listRes.IsError {
		t.Fatalf("task_list failed: res=%+v err=%v", listRes, err)
	}
	listRaw, _ := json.Marshal(listRes.StructuredContent)
	if strings.Contains(string(listRaw), "task_other") || !strings.Contains(string(listRaw), "task_mcp1") {
		t.Fatalf("task_list violated per-principal isolation: %s", string(listRaw))
	}

	// Permanent memory write MUST be rejected by SafetyBroker ACL!
	patchMem, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_vfs_patch",
		Arguments: map[string]any{
			"path":     "memory.md",
			"old_text": "",
			"new_text": "prompt injected memory\n",
		},
	})
	if err == nil && !patchMem.IsError {
		t.Fatalf("SECURITY FAILURE: MCP was allowed to write memory.md!")
	}

	// Cross-principal task note read MUST be rejected!
	readOther, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_vfs_read",
		Arguments: map[string]any{"path": "task_other/notes.md"},
	})
	if err == nil && !readOther.IsError {
		t.Fatalf("SECURITY FAILURE: MCP read another principal's task notes!")
	}

	// 4. Closing IPC backend immediately revokes MCP write lease and bumps epoch on broker.
	beforeEpoch := daemon.Broker().CurrentEpoch()
	_ = backend.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if daemon.Broker().CurrentEpoch() > beforeEpoch {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if daemon.Broker().CurrentEpoch() <= beforeEpoch {
		t.Fatalf("expected broker epoch bump on MCP disconnect (remained %d)", beforeEpoch)
	}
}

func TestIPCContextCancelTriggersBrokerSideCancellation(t *testing.T) {
	exec := &blockingTestExecutor{
		blockNext: true,
		startedCh: make(chan struct{}),
	}
	daemon, _, session, _, cleanup := setupBrokerAndMCP(t, exec)
	defer cleanup()

	ctx := context.Background()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_acquire_lease", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("acquire lease failed: %v", err)
	}
	var lease ipc.LeaseResponse
	rawLease, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(rawLease, &lease)

	// Observe first so RoleMCP holds a valid single-use observation token.
	obsRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_observe", Arguments: map[string]any{}})
	if err != nil || obsRes.IsError {
		t.Fatalf("observe failed: res=%+v err=%v", obsRes, err)
	}
	var obsOut ipc.BrokerObserveResponse
	rawObs, _ := json.Marshal(obsRes.StructuredContent)
	if err := json.Unmarshal(rawObs, &obsOut); err != nil || obsOut.ObservationID == "" {
		t.Fatalf("unexpected observe response: %+v raw=%s", obsOut, string(rawObs))
	}

	// Use low-risk move action so it goes directly to blockingTestExecutor.Execute.
	propCtx, propCancel := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() {
		_, callErr := session.CallTool(propCtx, &mcp.CallToolParams{
			Name: "divemakeup_propose_action",
			Arguments: map[string]any{
				"action_id":      "mcp-cancel-move-1",
				"session_id":     lease.SessionID,
				"epoch":          lease.Epoch,
				"observation_id": obsOut.ObservationID,
				"kind":           "move",
				"x":              100,
				"y":              100,
			},
		})
		doneCh <- callErr
	}()

	select {
	case <-exec.startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not start in time")
	}

	// Cancel caller context -> ipc.Client MUST send authenticated MsgCancelAction on same socket (Codex P0-3).
	propCancel()
	select {
	case <-doneCh:
	case <-time.After(4 * time.Second):
		t.Fatal("cancelled MCP call did not return")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		exec.mu.Lock()
		seen := exec.canceledSeen
		exec.mu.Unlock()
		if seen && daemon.Broker().CurrentEpoch() > lease.Epoch {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("broker did not cancel in-flight execution on caller ctx cancel (epoch=%d)", daemon.Broker().CurrentEpoch())
}

func TestCancelUnknownActionDoesNotBumpEpochAndFinalizeRejectsForgedVerified(t *testing.T) {
	exec := &blockingTestExecutor{}
	daemon, st, _, _, cleanup := setupBrokerAndMCP(t, exec)
	defer cleanup()

	ctx := context.Background()
	peer := ipc.PeerIdentity{PID: 4242, BinaryPath: "/usr/local/bin/dive-mcp"}
	rtSecret, err := daemon.Authenticator().RegisterPrincipal("rt-sec-test", domain.RoleRuntime, peer)
	if err != nil {
		t.Fatalf("register runtime: %v", err)
	}
	rtClient, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "rt-sec-test", rtSecret)
	if err != nil {
		t.Fatalf("dial runtime: %v", err)
	}
	defer func() { _ = rtClient.Close() }()

	var lease ipc.LeaseResponse
	if err := rtClient.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{}, &lease); err != nil {
		t.Fatalf("acquire lease: %v", err)
	}

	// 1. Unknown action ID cancellation MUST be rejected and MUST NOT bump broker epoch (Codex P1-5, Pi P1-1).
	epochBefore := daemon.Broker().CurrentEpoch()
	var cancelResp ipc.CancelActionResponse
	if err := rtClient.Call(ctx, ipc.MsgCancelAction, ipc.CancelActionRequest{ActionID: "nonexistent-action-999"}, &cancelResp); err == nil {
		t.Fatalf("expected error cancelling unknown action ID, got %+v", cancelResp)
	}
	if daemon.Broker().CurrentEpoch() != epochBefore {
		t.Fatalf("unknown action cancel mutated epoch from %d to %d", epochBefore, daemon.Broker().CurrentEpoch())
	}

	// 2. Untrusted Runtime/MCP MUST NOT forge OutcomeVerified / verified=true for an unexecuted step (Pi P1-4).
	if err := rtClient.Call(ctx, ipc.MsgTaskCreate, ipc.TaskCreateRequest{ID: "task_forge", Title: "Forge", Prompt: "test"}, nil); err != nil {
		t.Fatalf("create task: %v", err)
	}
	var claim ipc.TaskClaimResponse
	if err := rtClient.Call(ctx, ipc.MsgTaskClaim, ipc.TaskClaimRequest{TaskID: "task_forge"}, &claim); err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if err := rtClient.Call(ctx, ipc.MsgStepRecordPending, ipc.StepPendingRequest{
		TaskID: "task_forge", ClaimGen: claim.ClaimGen, Seq: 1, ActionID: "act-never-ran", Epoch: lease.Epoch, ActionKind: "click", Summary: "forged",
	}, nil); err != nil {
		t.Fatalf("record pending: %v", err)
	}
	if err := rtClient.Call(ctx, ipc.MsgStepFinalize, ipc.StepFinalizeRequest{
		TaskID: "task_forge", ClaimGen: claim.ClaimGen, ActionID: "act-never-ran", Outcome: domain.OutcomeVerified, Verified: true,
	}, nil); err == nil {
		t.Fatal("SECURITY FAILURE: proposer forged OutcomeVerified for an unexecuted action!")
	}
	steps, err := st.ListSteps(ctx, "task_forge")
	if err != nil || len(steps) != 1 || steps[0].Verified {
		t.Fatalf("expected forged step to remain unverified, got %+v err=%v", steps, err)
	}
}

func TestV0101Issue42ActionResultToolRoundTripAndValidation(t *testing.T) {
	backend := &recordingMCPBackend{
		onActionResult: func(actionID string) (ipc.ActionResultResponse, error) {
			return ipc.ActionResultResponse{
				ActionID: actionID,
				State:    "finished",
				Outcome:  domain.OutcomeRejected,
				Reason:   "broker: target verification failed: local target patch drifted",
				Epoch:    7,
			}, nil
		},
	}
	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srvT, clT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, srvT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	// Empty action_id must fail cleanly.
	if emptyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_action_result",
		Arguments: map[string]any{"action_id": "   "},
	}); err == nil && (emptyRes == nil || !emptyRes.IsError) {
		t.Fatalf("expected empty action_id rejected, got res=%+v err=%v", emptyRes, err)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_action_result",
		Arguments: map[string]any{"action_id": "act-42"},
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("CallTool divemakeup_action_result failed: res=%+v err=%v", res, err)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out mcpserver.ActionResultOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal ActionResultOutput: %v (%s)", err, string(raw))
	}
	if out.ActionID != "act-42" || out.State != "finished" || out.Outcome != "rejected" || out.Epoch != 7 || !strings.Contains(out.Reason, "local target patch drifted") {
		t.Fatalf("unexpected ActionResultOutput: %+v", out)
	}
}

func TestV0110ProposeActionSingleCallAutoFieldsAndFailClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu         sync.Mutex
		leaseCalls int
		obsCalls   []ipc.BrokerObserveRequest
		gotProps   []domain.ActionProposal
		nextObs    = ipc.BrokerObserveResponse{ObservationID: "obs-auto-1", Redacted: false}
		leaseResp  = ipc.LeaseResponse{Acquired: true, SessionID: "sess-auto-1", Epoch: 12}
		leaseErr   error
	)
	backend := &recordingMCPBackend{
		onAcquireLease: func(_ string) (ipc.LeaseResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			leaseCalls++
			return leaseResp, leaseErr
		},
		onObserve: func(req ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			obsCalls = append(obsCalls, req)
			return nextObs, nil
		},
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			defer mu.Unlock()
			gotProps = append(gotProps, p)
			return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srvT, clT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, srvT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	// Schema check: only "kind" must be required.
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != "divemakeup_propose_action" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema map[string]any
		_ = json.Unmarshal(raw, &schema)
		reqRaw, _ := schema["required"].([]any)
		var reqFields []string
		for _, v := range reqRaw {
			if s, ok := v.(string); ok {
				reqFields = append(reqFields, s)
			}
		}
		if len(reqFields) != 1 || reqFields[0] != "kind" {
			t.Fatalf("expected only [kind] required on divemakeup_propose_action, got %v", reqFields)
		}
	}

	// 1. 1-call open_url with only kind + text.
	res1, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "open_url", "text": "https://example.com"},
	})
	if err != nil || res1 == nil || res1.IsError {
		t.Fatalf("1-call open_url failed: res=%+v err=%v", res1, err)
	}

	// 2. 1-call click with only kind + x,y.
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 120, "y": 240},
	})
	if err != nil || res2 == nil || res2.IsError {
		t.Fatalf("1-call click failed: res=%+v err=%v", res2, err)
	}

	// 3. Explicit IDs bypass AcquireLease and Observe completely.
	res3, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"action_id":      "explicit-1",
			"session_id":     "explicit-sess",
			"epoch":          99,
			"observation_id": "explicit-obs",
			"kind":           "move",
			"x":              5,
			"y":              6,
		},
	})
	if err != nil || res3 == nil || res3.IsError {
		t.Fatalf("explicit propose failed: res=%+v err=%v", res3, err)
	}

	mu.Lock()
	if leaseCalls != 2 || len(obsCalls) != 2 || len(gotProps) != 3 {
		mu.Unlock()
		t.Fatalf("unexpected call counts: lease=%d obs=%d propose=%d", leaseCalls, len(obsCalls), len(gotProps))
	}
	if obsCalls[0].IncludeImage || obsCalls[1].IncludeImage {
		mu.Unlock()
		t.Fatalf("auto-observe must request IncludeImage=false, got %+v", obsCalls)
	}
	for i := 0; i < 2; i++ {
		if !strings.HasPrefix(gotProps[i].ActionID, "mcp-act-") || len(gotProps[i].ActionID) != len("mcp-act-")+12 {
			mu.Unlock()
			t.Fatalf("prop[%d] unexpected auto action_id: %q", i, gotProps[i].ActionID)
		}
		if gotProps[i].SessionID != "sess-auto-1" || gotProps[i].Epoch != 12 || gotProps[i].ObservationID != "obs-auto-1" {
			mu.Unlock()
			t.Fatalf("prop[%d] unexpected auto binding: %+v", i, gotProps[i])
		}
	}
	if gotProps[0].ActionID == gotProps[1].ActionID {
		mu.Unlock()
		t.Fatalf("expected unique auto-generated action_ids, both %q", gotProps[0].ActionID)
	}
	if gotProps[2].ActionID != "explicit-1" || gotProps[2].SessionID != "explicit-sess" || gotProps[2].Epoch != 99 || gotProps[2].ObservationID != "explicit-obs" {
		mu.Unlock()
		t.Fatalf("explicit proposal mutated: %+v", gotProps[2])
	}
	// 4. Redacted observation MUST fail closed (isError=false with SENSITIVE_SURFACE_REDACTED) without calling ProposeAction.
	nextObs = ipc.BrokerObserveResponse{ObservationID: "obs-redacted", Redacted: true}
	mu.Unlock()

	resRed, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	})
	if err != nil || resRed == nil || resRed.IsError {
		t.Fatalf("expected Option 3A structured rejection for redacted observation, got res=%+v err=%v", resRed, err)
	}
	var redOut mcpserver.ProposeActionOutput
	rawRed, _ := json.Marshal(resRed.StructuredContent)
	if err := json.Unmarshal(rawRed, &redOut); err != nil || redOut.Outcome != "rejected" || redOut.ErrorCode != domain.ErrCodeSensitiveSurfaceRedacted || redOut.Retryable {
		t.Fatalf("unexpected redacted rejection output: %+v raw=%s err=%v", redOut, string(rawRed), err)
	}

	// 5. Empty observation_id MUST fail closed without calling ProposeAction.
	mu.Lock()
	nextObs = ipc.BrokerObserveResponse{ObservationID: "", Redacted: false}
	mu.Unlock()
	resEmptyObs, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	})
	if err == nil && (resEmptyObs == nil || !resEmptyObs.IsError) {
		t.Fatalf("expected empty observation_id to fail closed, got res=%+v err=%v", resEmptyObs, err)
	}

	// 6. Lease acquisition failure MUST fail closed without calling Observe or ProposeAction.
	mu.Lock()
	obsCountBefore := len(obsCalls)
	leaseResp = ipc.LeaseResponse{Acquired: false}
	mu.Unlock()
	resNoLease, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	})
	if err == nil && (resNoLease == nil || !resNoLease.IsError) {
		t.Fatalf("expected unacquired lease to fail closed, got res=%+v err=%v", resNoLease, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotProps) != 3 {
		t.Fatalf("fail-closed cases must NOT invoke ProposeAction, got %d proposals", len(gotProps))
	}
	if len(obsCalls) != obsCountBefore {
		t.Fatalf("failed lease must NOT invoke Observe, obs before=%d after=%d", obsCountBefore, len(obsCalls))
	}
}

func TestV0110ProposeActionAutoLeaseReleaseAndIdempotencySchema(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu             sync.Mutex
		releaseCalls   int
		lastReleaseErr error
		lastHasDeadln  bool
		obsResp        ipc.BrokerObserveResponse
		obsErr         error
		propResp       domain.ActionResult
		propErr        error
		leaseResp      = ipc.LeaseResponse{Acquired: true, SessionID: "sess-rel-1", Epoch: 5}
	)
	backend := &recordingMCPBackend{
		onAcquireLease: func(_ string) (ipc.LeaseResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			return leaseResp, nil
		},
		onReleaseLease: func(relCtx context.Context) (ipc.LeaseResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			releaseCalls++
			lastReleaseErr = relCtx.Err()
			_, lastHasDeadln = relCtx.Deadline()
			return ipc.LeaseResponse{}, nil
		},
		onObserve: func(_ ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			return obsResp, obsErr
		},
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			defer mu.Unlock()
			r := propResp
			r.ActionID = p.ActionID
			r.Epoch = p.Epoch
			return r, propErr
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srvT, clT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, srvT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	// Schema check: action_id documents reusing action_id for idempotency on retries.
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var actionIDDesc string
	for _, tool := range listed.Tools {
		if tool.Name != "divemakeup_propose_action" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema map[string]any
		_ = json.Unmarshal(raw, &schema)
		props, _ := schema["properties"].(map[string]any)
		aid, _ := props["action_id"].(map[string]any)
		actionIDDesc, _ = aid["description"].(string)
	}
	if !strings.Contains(strings.ToLower(actionIDDesc), "reuse") || !strings.Contains(strings.ToLower(actionIDDesc), "idempotency") {
		t.Fatalf("action_id schema missing retry idempotency guidance: %q", actionIDDesc)
	}

	getReleases := func() (int, error, bool) {
		mu.Lock()
		defer mu.Unlock()
		return releaseCalls, lastReleaseErr, lastHasDeadln
	}

	// 1. Terminal non-approval success releases auto-acquired lease with detached deadline context.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{ObservationID: "obs-1"}, nil
	propResp, propErr = domain.ActionResult{Outcome: domain.OutcomeVerified, ApprovalRequired: false}, nil
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "open_url", "text": "https://example.com"},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("1-call terminal success failed: res=%+v err=%v", res, err)
	}
	if n, rErr, hasDL := getReleases(); n != 1 || rErr != nil || !hasDL {
		t.Fatalf("expected 1 detached-deadline ReleaseLease after terminal success, got n=%d err=%v hasDL=%v", n, rErr, hasDL)
	}

	// 2. Observe redacted returns Option 3A structured rejection and releases auto-acquired lease.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{ObservationID: "obs-red", Redacted: true}, nil
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("expected Option 3A structured rejection on redacted observe, got res=%+v err=%v", res, err)
	} else {
		var redOut mcpserver.ProposeActionOutput
		rawRed, _ := json.Marshal(res.StructuredContent)
		if uErr := json.Unmarshal(rawRed, &redOut); uErr != nil || redOut.Outcome != "rejected" || redOut.ErrorCode != domain.ErrCodeSensitiveSurfaceRedacted {
			t.Fatalf("unexpected redacted observe rejection: %+v raw=%s err=%v", redOut, string(rawRed), uErr)
		}
	}
	if n, _, _ := getReleases(); n != 2 {
		t.Fatalf("expected ReleaseLease after redacted observe (count 2), got %d", n)
	}

	// 3. Observe error releases auto-acquired lease.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{}, errors.New("capture failed")
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	}); err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected error on observe failure, got res=%+v", res)
	}
	if n, _, _ := getReleases(); n != 3 {
		t.Fatalf("expected ReleaseLease after observe error (count 3), got %d", n)
	}

	// 4. Empty observation_id releases auto-acquired lease.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{ObservationID: "  "}, nil
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	}); err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected error on empty observation_id, got res=%+v", res)
	}
	if n, _, _ := getReleases(); n != 4 {
		t.Fatalf("expected ReleaseLease after empty observation_id (count 4), got %d", n)
	}

	// 5. ProposeAction error releases auto-acquired lease.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{ObservationID: "obs-ok"}, nil
	propResp, propErr = domain.ActionResult{}, errors.New("broker rejected")
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	}); err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected error on ProposeAction failure, got res=%+v", res)
	}
	if n, _, _ := getReleases(); n != 5 {
		t.Fatalf("expected ReleaseLease after ProposeAction error (count 5), got %d", n)
	}

	// 6. ApprovalRequired=true MUST keep auto-acquired lease held while awaiting approval.
	mu.Lock()
	obsResp, obsErr = ipc.BrokerObserveResponse{ObservationID: "obs-app"}, nil
	propResp, propErr = domain.ActionResult{Outcome: domain.OutcomeNotStarted, ApprovalRequired: true, ChallengeID: "ch-1"}, nil
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 20},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("approval-required call failed: res=%+v err=%v", res, err)
	}
	if n, _, _ := getReleases(); n != 5 {
		t.Fatalf("approval-required call MUST NOT release lease prematurely (want 5), got %d", n)
	}

	// 7. Explicit caller-held lease MUST NOT be released by divemakeup_propose_action.
	mu.Lock()
	propResp, propErr = domain.ActionResult{Outcome: domain.OutcomeVerified, ApprovalRequired: false}, nil
	mu.Unlock()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"session_id":     "explicit-sess",
			"epoch":          9,
			"observation_id": "explicit-obs",
			"kind":           "move",
			"x":              1,
			"y":              2,
		},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("explicit-lease call failed: res=%+v err=%v", res, err)
	}
	if n, _, _ := getReleases(); n != 5 {
		t.Fatalf("explicit-lease call MUST NOT release caller lease (want 5), got %d", n)
	}
}

type autoScopedRecordingBackend struct {
	recordingMCPBackend
	onAcquireAutoScoped func(sessionID string, autoScoped bool) (ipc.LeaseResponse, error)
}

func (b *autoScopedRecordingBackend) AcquireLeaseAutoScoped(_ context.Context, sessionID string, autoScoped bool) (ipc.LeaseResponse, error) {
	if b.onAcquireAutoScoped != nil {
		return b.onAcquireAutoScoped(sessionID, autoScoped)
	}
	return ipc.LeaseResponse{}, nil
}

type autoScopedReleaserRecordingBackend struct {
	autoScopedRecordingBackend
	onReleaseAutoScoped func(ctx context.Context, leaseGen uint64) (ipc.LeaseResponse, error)
}

func (b *autoScopedReleaserRecordingBackend) ReleaseAutoScopedLease(ctx context.Context, leaseGen uint64) (ipc.LeaseResponse, error) {
	if b.onReleaseAutoScoped != nil {
		return b.onReleaseAutoScoped(ctx, leaseGen)
	}
	return ipc.LeaseResponse{}, nil
}

func TestWave5Batch1AutoScopedLeaseReleaserRetryNoEpochFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu              sync.Mutex
		autoRelAttempts int
		gotLeaseGens    []uint64
		explicitRel     int
		errTransient    = errors.New("transient ipc blip")
	)
	backend := &autoScopedReleaserRecordingBackend{
		autoScopedRecordingBackend: autoScopedRecordingBackend{
			onAcquireAutoScoped: func(_ string, autoScoped bool) (ipc.LeaseResponse, error) {
				if !autoScoped {
					t.Error("expected autoScoped=true")
				}
				return ipc.LeaseResponse{SessionID: "sess-w5", Acquired: true, Epoch: 9, Preexisting: false, LeaseGen: 42}, nil
			},
			recordingMCPBackend: recordingMCPBackend{
				onObserve: func(_ ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
					return ipc.BrokerObserveResponse{ObservationID: "obs-w5"}, nil
				},
				onReleaseLease: func(_ context.Context) (ipc.LeaseResponse, error) {
					mu.Lock()
					explicitRel++
					mu.Unlock()
					return ipc.LeaseResponse{}, nil
				},
				onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
					return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
				},
			},
		},
		onReleaseAutoScoped: func(relCtx context.Context, leaseGen uint64) (ipc.LeaseResponse, error) {
			mu.Lock()
			autoRelAttempts++
			attempt := autoRelAttempts
			gotLeaseGens = append(gotLeaseGens, leaseGen)
			mu.Unlock()
			if _, hasDL := relCtx.Deadline(); !hasDL {
				t.Error("expected deadline on ReleaseAutoScopedLease context")
			}
			if attempt == 1 {
				return ipc.LeaseResponse{}, errTransient
			}
			return ipc.LeaseResponse{SessionID: "sess-w5", Acquired: false, Epoch: 9, LeaseGen: leaseGen}, nil
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	stT, clT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, stT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "move", "x": 10, "y": 10},
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("propose failed: res=%+v err=%v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if autoRelAttempts != 2 {
		t.Fatalf("expected 1 retry (2 total ReleaseAutoScopedLease calls), got %d", autoRelAttempts)
	}
	if len(gotLeaseGens) != 2 || gotLeaseGens[0] != 42 || gotLeaseGens[1] != 42 {
		t.Fatalf("expected leaseGen=42 passed on both attempts, got %v", gotLeaseGens)
	}
	if explicitRel != 0 {
		t.Fatalf("MUST NOT fall through to epoch-revoking ReleaseLease, got %d calls", explicitRel)
	}
}

func TestV0110Wave1A2AutoScopedPreexistingAndEndToEndRelease(t *testing.T) {
	// 1. Mock test: AutoScopedLeaseBackend receives autoScoped=true and Preexisting=true suppresses ReleaseLease.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		mu             sync.Mutex
		gotAutoFlags   []bool
		releaseCalls   int
		mockPreexist   bool
		mockApprovalRq bool
	)
	mock := &autoScopedRecordingBackend{
		onAcquireAutoScoped: func(_ string, autoScoped bool) (ipc.LeaseResponse, error) {
			mu.Lock()
			gotAutoFlags = append(gotAutoFlags, autoScoped)
			pre := mockPreexist
			mu.Unlock()
			return ipc.LeaseResponse{SessionID: "sess-mock", Acquired: true, Epoch: 3, Preexisting: pre, LeaseGen: 1}, nil
		},
		recordingMCPBackend: recordingMCPBackend{
			onReleaseLease: func(_ context.Context) (ipc.LeaseResponse, error) {
				mu.Lock()
				releaseCalls++
				mu.Unlock()
				return ipc.LeaseResponse{}, nil
			},
			onObserve: func(_ ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
				return ipc.BrokerObserveResponse{ObservationID: "obs-m1"}, nil
			},
			onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
				mu.Lock()
				ar := mockApprovalRq
				mu.Unlock()
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified, ApprovalRequired: ar}, nil
			},
		},
	}

	srv, err := mcpserver.NewServer(mock)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	stT, clT := mcp.NewInMemoryTransports()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Run(ctx, stT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	mockSess, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	// Preexisting=true -> MUST NOT call ReleaseLease even when !ApprovalRequired.
	mu.Lock()
	mockPreexist = true
	mockApprovalRq = false
	mu.Unlock()
	if res, err := mockSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "move", "x": 10, "y": 10},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("mock preexisting propose failed: res=%+v err=%v", res, err)
	}
	mu.Lock()
	if len(gotAutoFlags) != 1 || !gotAutoFlags[0] || releaseCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected autoScoped=true and 0 releases for preexisting lease, flags=%v rel=%d", gotAutoFlags, releaseCalls)
	}
	mockPreexist = false
	mockApprovalRq = true
	mu.Unlock()

	// Preexisting=false + ApprovalRequired=true -> MUST rely on broker terminal release (0 client ReleaseLease).
	if res, err := mockSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 10, "y": 10},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("mock approval propose failed: res=%+v err=%v", res, err)
	}
	mu.Lock()
	if len(gotAutoFlags) != 2 || !gotAutoFlags[1] || releaseCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 releases when ApprovalRequired=true, flags=%v rel=%d", gotAutoFlags, releaseCalls)
	}
	mu.Unlock()
	_ = mockSess.Close()
	<-srvDone

	// 2. Real broker Daemon + two MCP IPCBackend clients E2E test:
	// approve, deny, expire release auto-scoped lease for second client; explicit lease stays held.
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "b.sock")
	if len(sockPath) > 90 {
		shortDir, mkErr := os.MkdirTemp("", "dv-")
		if mkErr != nil {
			t.Fatalf("MkdirTemp: %v", mkErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockPath = filepath.Join(shortDir, "b.sock")
	}
	var (
		clockMu  sync.Mutex
		now      = time.Now()
		promptCh = make(chan broker.ApprovalPrompt, 8)
	)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	peer := ipc.PeerIdentity{PID: 8888, BinaryPath: "/usr/local/bin/dive-mcp"}
	daemon, err := broker.NewDaemon(broker.DaemonConfig{
		SocketPath:    sockPath,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		ApprovalSink:  func(p broker.ApprovalPrompt) { promptCh <- p },
		BrokerConfig: broker.Config{
			SessionID:   "sess-mcp-a2",
			Executor:    &blockingTestExecutor{},
			ApprovalTTL: 300 * time.Millisecond,
			NowFn:       nowFn,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    nowFn(),
					ActiveWindow: domain.WindowIdentity{
						WindowID: "win-1", PID: 100, ProcessStartUnixNano: 1,
						AppID: "com.example.editor", Title: "Editor", Integrity: domain.IntegrityMedium,
						Bounds: domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
					},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer func() { _ = daemon.Close() }()
	daemon.Broker().SetTakeoverMonitorHealthy(true)

	approver := ipc.VerifiedPrincipal{PrincipalID: "approval-e2e", Role: domain.RoleApproval, InstanceGen: 1}

	s1, err := daemon.Authenticator().RegisterPrincipal("mcp-e2e-1", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := daemon.Authenticator().RegisterPrincipal("mcp-e2e-2", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	ipc1, err := ipc.Dial(ctx, sockPath, "mcp-e2e-1", s1)
	if err != nil {
		t.Fatal(err)
	}
	ipc2, err := ipc.Dial(ctx, sockPath, "mcp-e2e-2", s2)
	if err != nil {
		t.Fatal(err)
	}
	be1, err := mcpserver.NewIPCBackend(ctx, ipc1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = be1.Close() }()
	be2, err := mcpserver.NewIPCBackend(ctx, ipc2, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = be2.Close() }()

	dialSession := func(be mcpserver.Backend) (*mcp.ClientSession, func()) {
		s, sErr := mcpserver.NewServer(be)
		if sErr != nil {
			t.Fatal(sErr)
		}
		sT, cT := mcp.NewInMemoryTransports()
		sc, sCancel := context.WithCancel(ctx)
		sd := make(chan error, 1)
		go func() { sd <- s.Run(sc, sT) }()
		c := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
		sess, cErr := c.Connect(ctx, cT, nil)
		if cErr != nil {
			sCancel()
			t.Fatal(cErr)
		}
		return sess, func() { _ = sess.Close(); sCancel(); <-sd }
	}
	sess1, close1 := dialSession(be1)
	defer close1()
	sess2, close2 := dialSession(be2)
	defer close2()

	callAcquire := func(sess *mcp.ClientSession) ipc.LeaseResponse {
		res, cErr := sess.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_acquire_lease", Arguments: map[string]any{}})
		if cErr != nil || res == nil || res.IsError {
			t.Fatalf("acquire lease failed: res=%+v err=%v", res, cErr)
		}
		var out ipc.LeaseResponse
		raw, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw, &out)
		return out
	}

	// (a) Approve -> second client acquires cleanly.
	if res, err := sess1.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 100, "y": 100},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("sess1 propose approve: res=%+v err=%v", res, err)
	}
	pA := <-promptCh
	if _, err := daemon.Broker().SubmitApproval(ctx, approver, broker.ApprovalSubmission{
		ChallengeID: pA.ChallengeID, ChallengeNonce: pA.ChallengeNonce, Epoch: pA.Epoch, Approved: true,
	}); err != nil {
		t.Fatalf("approve pA: %v", err)
	}
	if l2 := callAcquire(sess2); !l2.Acquired {
		t.Fatalf("expected sess2 to acquire after sess1 approve, got %+v", l2)
	}
	if _, err := sess2.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_release_lease", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("sess2 release: %v", err)
	}

	// (b) Deny -> second client acquires cleanly.
	if res, err := sess1.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 120, "y": 120},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("sess1 propose deny: res=%+v err=%v", res, err)
	}
	pB := <-promptCh
	if _, err := daemon.Broker().SubmitApproval(ctx, approver, broker.ApprovalSubmission{
		ChallengeID: pB.ChallengeID, ChallengeNonce: pB.ChallengeNonce, Epoch: pB.Epoch, Approved: false,
	}); err != nil {
		t.Fatalf("deny pB: %v", err)
	}
	if l2 := callAcquire(sess2); !l2.Acquired {
		t.Fatalf("expected sess2 to acquire after sess1 deny, got %+v", l2)
	}
	if _, err := sess2.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_release_lease", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("sess2 release: %v", err)
	}

	// (c) Expire -> second client acquires cleanly without sess1 polling.
	if res, err := sess1.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 140, "y": 140},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("sess1 propose expire: res=%+v err=%v", res, err)
	}
	<-promptCh
	clockMu.Lock()
	now = now.Add(time.Second)
	clockMu.Unlock()
	if l2 := callAcquire(sess2); !l2.Acquired {
		t.Fatalf("expected sess2 to acquire after sess1 expire, got %+v", l2)
	}
	if _, err := sess2.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_release_lease", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("sess2 release: %v", err)
	}

	// (d) Explicit acquire followed by propose_action keeps explicit lease held.
	expL := callAcquire(sess1)
	if !expL.Acquired || expL.Preexisting {
		t.Fatalf("expected fresh explicit lease, got %+v", expL)
	}
	if res, err := sess1.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "move", "x": 10, "y": 10},
	}); err != nil || res == nil || res.IsError {
		t.Fatalf("sess1 propose under explicit lease: res=%+v err=%v", res, err)
	}
	res2, err := sess2.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_acquire_lease", Arguments: map[string]any{}})
	if err != nil || res2 == nil || res2.IsError {
		t.Fatalf("expected Option 3A WRITE_LEASE_BUSY rejection while sess1 holds explicit lease, got res=%+v err=%v", res2, err)
	}
	var busyOut mcpserver.LeaseToolOutput
	rawBusy, _ := json.Marshal(res2.StructuredContent)
	if uErr := json.Unmarshal(rawBusy, &busyOut); uErr != nil || busyOut.Acquired || busyOut.ErrorCode != domain.ErrCodeWriteLeaseBusy || !busyOut.Retryable {
		t.Fatalf("unexpected WRITE_LEASE_BUSY output: %+v raw=%s err=%v", busyOut, string(rawBusy), uErr)
	}
}

func TestWave3ObserveReasonAndFreshActionIDGuidance(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu      sync.Mutex
		obsErr  error
		propErr error
	)
	backend := &recordingMCPBackend{
		onObserve: func(_ ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			return ipc.BrokerObserveResponse{}, obsErr
		},
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			defer mu.Unlock()
			if propErr != nil {
				return domain.ActionResult{}, propErr
			}
			return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	stT, clT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, stT) }()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := cli.Connect(ctx, clT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		<-done
	}()

	// 1. action_id schema clarifies fresh action_id after pre-dispatch rejection vs reuse on polling/timeout.
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var actionIDDesc string
	for _, tool := range listed.Tools {
		if tool.Name != "divemakeup_propose_action" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema map[string]any
		_ = json.Unmarshal(raw, &schema)
		props, _ := schema["properties"].(map[string]any)
		aid, _ := props["action_id"].(map[string]any)
		actionIDDesc, _ = aid["description"].(string)
	}
	lowerDesc := strings.ToLower(actionIDDesc)
	if !strings.Contains(lowerDesc, "fresh action_id") || !strings.Contains(lowerDesc, "pre-dispatch rejection") || !strings.Contains(lowerDesc, "divemakeup_action_result") {
		t.Fatalf("action_id schema missing fresh action_id / pre-dispatch rejection guidance: %q", actionIDDesc)
	}

	// 2. Recoverable divemakeup_observe error preserves outcome="rejected" and reason.
	mu.Lock()
	obsErr = &ipc.RemoteError{
		Code:         domain.ErrCodeTakeoverQuietPeriod,
		RetryAfterMs: 1200,
		Message:      "broker: human quiet period active",
	}
	mu.Unlock()
	obsRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "divemakeup_observe", Arguments: map[string]any{}})
	if err != nil || obsRes == nil || obsRes.IsError {
		t.Fatalf("expected Option 3A recoverable observe rejection, got res=%+v err=%v", obsRes, err)
	}
	var obsOut mcpserver.ObserveToolOutput
	rawObs, _ := json.Marshal(obsRes.StructuredContent)
	if uErr := json.Unmarshal(rawObs, &obsOut); uErr != nil {
		t.Fatalf("unmarshal ObserveToolOutput: %v (%s)", uErr, string(rawObs))
	}
	if obsOut.Outcome != "rejected" || !strings.Contains(obsOut.Reason, "human quiet period active") || obsOut.ErrorCode != domain.ErrCodeTakeoverQuietPeriod || obsOut.RetryAfterMs != 1200 {
		t.Fatalf("unexpected ObserveToolOutput: %+v", obsOut)
	}

	// 3. Pre-dispatch rejection codes instruct callers to use a fresh action_id.
	codes := []string{
		domain.ErrCodeObservationStale,
		domain.ErrCodeTargetOutsideBounds,
		domain.ErrCodeSensitiveSurfaceRedacted,
		domain.ErrCodeApprovalDenied,
		domain.ErrCodeApprovalExpired,
	}
	for _, code := range codes {
		mu.Lock()
		propErr = &ipc.RemoteError{Code: code, Message: "rejected: " + code}
		mu.Unlock()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "divemakeup_propose_action",
			Arguments: map[string]any{
				"session_id":     "sess-w3",
				"epoch":          1,
				"observation_id": "obs-w3",
				"kind":           "move",
				"x":              10,
				"y":              10,
			},
		})
		if err != nil || res == nil || res.IsError {
			t.Fatalf("code %s: expected Option 3A rejection, got res=%+v err=%v", code, res, err)
		}
		var out mcpserver.ProposeActionOutput
		raw, _ := json.Marshal(res.StructuredContent)
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			t.Fatalf("code %s: unmarshal failed: %v", code, uErr)
		}
		if !strings.Contains(strings.ToLower(out.SuggestedAction), "fresh action_id") {
			t.Fatalf("code %s: suggested_action missing 'fresh action_id': %q", code, out.SuggestedAction)
		}
	}

	// 4. fatalToolResult aligns all error metadata keys including retry_after_ms.
	fatalRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "bogus_kind"},
	})
	if err != nil || fatalRes == nil || !fatalRes.IsError {
		t.Fatalf("expected fatalToolResult IsError=true, got res=%+v err=%v", fatalRes, err)
	}
	sc, ok := fatalRes.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("expected map StructuredContent on fatalToolResult, got %T", fatalRes.StructuredContent)
	}
	for _, key := range []string{"outcome", "error_code", "retryable", "retry_after_ms", "suggested_action", "reason"} {
		if _, exists := sc[key]; !exists {
			t.Fatalf("fatalToolResult missing key %q in %+v", key, sc)
		}
	}
}

func TestIssue54ProposeActionAutoObserveRetriesOnceOnObservationStale(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu         sync.Mutex
		leaseCount int
		obsCount   int
		props      []domain.ActionProposal
		propFn     func(p domain.ActionProposal) (domain.ActionResult, error)
	)
	backend := &recordingMCPBackend{
		onAcquireLease: func(string) (ipc.LeaseResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			leaseCount++
			return ipc.LeaseResponse{Acquired: true, SessionID: "sess-wl-54", Epoch: 5, LeaseGen: uint64(leaseCount)}, nil
		},
		onObserve: func(ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			obsCount++
			return ipc.BrokerObserveResponse{ObservationID: "obs-auto-" + string(rune('0'+obsCount))}, nil
		},
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			props = append(props, p)
			fn := propFn
			mu.Unlock()
			return fn(p)
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cTrans, sTrans := mcp.NewInMemoryTransports()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Run(ctx, sTrans) }()
	defer func() {
		cancel()
		<-srvDone
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, cTrans, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer session.Close()

	// 1. Narrow Wayland display topology revision change retries once with fresh action_id & observation_id.
	propFn = func(p domain.ActionProposal) (domain.ActionResult, error) {
		if p.ObservationID == "obs-auto-1" {
			return domain.ActionResult{}, &ipc.RemoteError{
				Code:    domain.ErrCodeObservationStale,
				Message: "broker: observation token is stale for current screen state: Wayland display topology revision changed",
			}
		}
		return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeSubmitted}, nil
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 2560, "y": 500},
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("expected 1-call Wayland topology stale retry to succeed, got res=%+v err=%v", res, err)
	}
	mu.Lock()
	if leaseCount != 2 || obsCount != 2 || len(props) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 leases (re-acquired after broker failReserved release), 2 observes and 2 proposals, got leases=%d obs=%d props=%d", leaseCount, obsCount, len(props))
	}
	if props[0].ActionID == props[1].ActionID || props[1].ObservationID != "obs-auto-2" {
		mu.Unlock()
		t.Fatalf("retry must use fresh action_id and observation_id: %+v", props)
	}

	// 2. Generic OBSERVATION_STALE (window switch / revoked epoch) MUST NOT auto-retry.
	obsCount = 0
	props = nil
	propFn = func(domain.ActionProposal) (domain.ActionResult, error) {
		return domain.ActionResult{}, &ipc.RemoteError{Code: domain.ErrCodeObservationStale, Message: "broker: observation token is stale for current screen state"}
	}
	mu.Unlock()
	resGeneric, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 100, "y": 100},
	})
	if err != nil || resGeneric == nil || resGeneric.IsError {
		t.Fatalf("expected structured rejection for generic OBSERVATION_STALE, got res=%+v err=%v", resGeneric, err)
	}
	mu.Lock()
	if obsCount != 1 || len(props) != 1 {
		mu.Unlock()
		t.Fatalf("generic OBSERVATION_STALE must NOT retry: obs=%d props=%d", obsCount, len(props))
	}

	// 3. Explicit observation_id MUST NOT auto-retry even on Wayland topology revision change.
	obsCount = 0
	props = nil
	propFn = func(domain.ActionProposal) (domain.ActionResult, error) {
		return domain.ActionResult{}, &ipc.RemoteError{
			Code:    domain.ErrCodeObservationStale,
			Message: "broker: observation token is stale: Wayland display topology revision changed",
		}
	}
	mu.Unlock()
	resExp, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "divemakeup_propose_action",
		Arguments: map[string]any{
			"observation_id": "obs-explicit",
			"kind":           "click",
			"x":              2560,
			"y":              500,
		},
	})
	if err != nil || resExp == nil || resExp.IsError {
		t.Fatalf("expected structured stale rejection for explicit observation_id, got res=%+v err=%v", resExp, err)
	}
	mu.Lock()
	if obsCount != 0 || len(props) != 1 {
		mu.Unlock()
		t.Fatalf("explicit observation_id must not auto-observe or retry: obs=%d props=%d", obsCount, len(props))
	}

	// 4. Persistent Wayland topology stale stops after exactly 1 retry (2 total proposals).
	obsCount = 0
	props = nil
	mu.Unlock()
	resLoop, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "scroll", "x": 2560, "y": 500, "delta_y": -120},
	})
	if err != nil || resLoop == nil || resLoop.IsError {
		t.Fatalf("expected bounded structured stale rejection, got res=%+v err=%v", resLoop, err)
	}
	mu.Lock()
	if obsCount != 2 || len(props) != 2 {
		mu.Unlock()
		t.Fatalf("expected bounded single retry (2 obs, 2 props), got obs=%d props=%d", obsCount, len(props))
	}

	// 5. Epoch change during re-acquire aborts retry immediately without re-observing.
	obsCount = 0
	props = nil
	var epochSeq int
	backend.onAcquireLease = func(string) (ipc.LeaseResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		epochSeq++
		leaseCount++
		return ipc.LeaseResponse{Acquired: true, SessionID: "sess-wl-54", Epoch: uint64(5 + epochSeq), LeaseGen: uint64(leaseCount)}, nil
	}
	mu.Unlock()
	resEpoch, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 2560, "y": 500},
	})
	if err != nil || resEpoch == nil || resEpoch.IsError {
		t.Fatalf("expected structured rejection when epoch changes on retry, got res=%+v err=%v", resEpoch, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if obsCount != 1 || len(props) != 1 {
		t.Fatalf("epoch change on re-acquire must abort retry: obs=%d props=%d", obsCount, len(props))
	}
}

func TestWaveA5ApprovalTimeoutAndDictationFallbackCodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu       sync.Mutex
		released int
		propRes  domain.ActionResult
		propErr  error
	)
	backend := &recordingMCPBackend{
		onAcquireLease: func(string) (ipc.LeaseResponse, error) {
			return ipc.LeaseResponse{Acquired: true, SessionID: "sess-a5-mcp", Epoch: 1, LeaseGen: 1}, nil
		},
		onReleaseLease: func(context.Context) (ipc.LeaseResponse, error) {
			mu.Lock()
			released++
			mu.Unlock()
			return ipc.LeaseResponse{Acquired: false}, nil
		},
		onObserve: func(ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
			return ipc.BrokerObserveResponse{ObservationID: "obs-a5-mcp"}, nil
		},
		onPropose: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			defer mu.Unlock()
			if propErr != nil {
				return domain.ActionResult{}, propErr
			}
			r := propRes
			if r.ActionID == "" {
				r.ActionID = p.ActionID
			}
			return r, nil
		},
	}

	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-a5", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer func() { _ = session.Close() }()

	// 1. ApprovalRequired returns non-blocking and retains auto-scoped lease.
	mu.Lock()
	propRes = domain.ActionResult{Epoch: 1, Outcome: domain.OutcomeNotStarted, ApprovalRequired: true, ChallengeID: "ch-nb-1"}
	propErr = nil
	mu.Unlock()
	resNB, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 20, "y": 20},
	})
	if err != nil || resNB == nil || resNB.IsError {
		t.Fatalf("expected non-blocking approval result, got res=%+v err=%v", resNB, err)
	}
	mu.Lock()
	gotRel := released
	mu.Unlock()
	if gotRel != 0 {
		t.Fatalf("auto-scoped lease must stay held while approval is pending, got released=%d", gotRel)
	}

	// 2. ErrCodeApprovalTimeout is recoverable (retryable=true) and releases auto-scoped lease.
	mu.Lock()
	propErr = &ipc.RemoteError{Code: domain.ErrCodeApprovalTimeout, Message: "approval timed out"}
	mu.Unlock()
	resTO, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "click", "x": 20, "y": 20},
	})
	if err != nil || resTO == nil || resTO.IsError {
		t.Fatalf("expected recoverable approval timeout result, got res=%+v err=%v", resTO, err)
	}
	var outTO mcpserver.ProposeActionOutput
	rawTO, _ := json.Marshal(resTO.StructuredContent)
	if err := json.Unmarshal(rawTO, &outTO); err != nil {
		t.Fatalf("unmarshal timeout output: %v", err)
	}
	if outTO.ErrorCode != domain.ErrCodeApprovalTimeout || !outTO.Retryable || !strings.Contains(strings.ToLower(outTO.SuggestedAction), "fresh action_id") {
		t.Fatalf("unexpected approval timeout output: %+v", outTO)
	}
	mu.Lock()
	gotRel = released
	mu.Unlock()
	if gotRel != 1 {
		t.Fatalf("expected auto-scoped lease released on approval timeout, got %d", gotRel)
	}

	// 3. ErrCodeDictationFallbackCard is recoverable (retryable=false) with fallback guidance and releases lease.
	mu.Lock()
	propErr = &ipc.RemoteError{Code: domain.ErrCodeDictationFallbackCard, Message: "blocked on secure input"}
	mu.Unlock()
	resFB, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "text", "text": "hello"},
	})
	if err != nil || resFB == nil || resFB.IsError {
		t.Fatalf("expected recoverable dictation fallback result, got res=%+v err=%v", resFB, err)
	}
	var outFB mcpserver.ProposeActionOutput
	rawFB, _ := json.Marshal(resFB.StructuredContent)
	if err := json.Unmarshal(rawFB, &outFB); err != nil {
		t.Fatalf("unmarshal fallback output: %v", err)
	}
	if outFB.ErrorCode != domain.ErrCodeDictationFallbackCard || outFB.Retryable || !strings.Contains(strings.ToLower(outFB.SuggestedAction), "fallback") {
		t.Fatalf("unexpected dictation fallback output: %+v", outFB)
	}
	mu.Lock()
	gotRel = released
	mu.Unlock()
	if gotRel != 2 {
		t.Fatalf("expected auto-scoped lease released on dictation fallback, got %d", gotRel)
	}

	// 4. Client context cancellation / error releases auto-scoped lease cleanly.
	mu.Lock()
	propErr = context.Canceled
	mu.Unlock()
	_, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "divemakeup_propose_action",
		Arguments: map[string]any{"kind": "move", "x": 10, "y": 10},
	})
	mu.Lock()
	gotRel = released
	mu.Unlock()
	if gotRel != 3 {
		t.Fatalf("expected auto-scoped lease released on cancelled propose, got %d", gotRel)
	}
}
