package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/store"
)

func TestV0111MCPErrorsOption3ABlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping --mcp-stdio black-box error taxonomy test in -short mode")
	}

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	resolvedSelfExe := v0710CanonicalPath(t, selfExe)
	resolvedBinDir := filepath.Dir(resolvedSelfExe)
	sampleJPEG := makeV0710TestJPEG(t, 160, 120)

	rtDir, err := os.MkdirTemp("", "dv-mcp-e3a-")
	if err != nil {
		t.Fatalf("mktemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()
	if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(rtDir, "b.sock")) != nil {
		_ = os.RemoveAll(rtDir)
		rtDir, err = os.MkdirTemp("/tmp", "dv-mcp-e3a-")
		if err != nil {
			t.Fatalf("fallback mktemp: %v", err)
		}
		defer func() { _ = os.RemoveAll(rtDir) }()
	}

	st, err := store.Open(filepath.Join(rtDir, "state", "divemakeup.db"), "")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	var sensitive atomic.Bool
	sessionID := "v0111-e3a-sess"
	epochs := domain.NewEpochController()
	quietGuard := broker.NewQuietPeriodGuard(broker.QuietPeriodConfig{
		Pointer:  3 * time.Second,
		Keyboard: 3 * time.Second,
		Click:    3 * time.Second,
	})
	sockPath := filepath.Join(rtDir, "b.sock")
	daemon, err := broker.NewDaemon(broker.DaemonConfig{
		SocketPath:    sockPath,
		Store:         st,
		AllowedBinDir: resolvedBinDir,
		TicketDir:     filepath.Join(rtDir, "t"),
		BrokerConfig: broker.Config{
			SessionID: sessionID,
			Epochs:    epochs,
			Quiet:     quietGuard,
			Ledger:    broker.NewInputLedger(sessionID, epochs.Current(), filepath.Join(rtDir, "state", "ledger.json")),
			Executor:  noopBrokerExecutor{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID:   p.ObservationID,
					SessionID:       sessionID,
					Epoch:           epochs.Current(),
					DisplayRevision: 1,
					TargetRevision:  1,
					CapturedAt:      time.Now(),
					EncodedJPEG:     sampleJPEG,
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-e3a",
						PID:                  5100,
						ProcessStartUnixNano: 99887766,
						AppID:                "com.example.App",
						Title:                "Workspace",
						SensitiveApp:         sensitive.Load(),
						Integrity:            domain.IntegrityMedium,
						Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
					},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("broker.NewDaemon: %v", err)
	}
	defer func() { _ = daemon.Close() }()
	daemon.Broker().SetTakeoverMonitorHealthy(true)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	// Spawn real mcphost stdio subprocess #1.
	mcp1, closeMCP1 := spawnV0111MCPSubprocess(t, ctx, daemon, sockPath, rtDir, resolvedSelfExe, "mcp-e3a-1")
	defer closeMCP1()

	mcp1.initAndList(t)

	// (d) Invalid action kind parameter MUST return isError=true AND non-nil structuredContent!
	invalidRes := mcp1.callTool(t, "divemakeup_propose_action", map[string]any{
		"kind": "teleport",
	})
	if isErr, _ := invalidRes["isError"].(bool); !isErr {
		t.Fatalf("(d) expected isError=true for invalid action kind, got %+v", invalidRes)
	}
	invalidSC, ok := invalidRes["structuredContent"].(map[string]any)
	if !ok || invalidSC == nil {
		t.Fatalf("(d) expected non-nil structuredContent even when isError=true, got %+v", invalidRes)
	}
	if invalidSC["error_code"] != "INVALID_ARGUMENT" {
		t.Fatalf("(d) expected error_code=INVALID_ARGUMENT, got %+v", invalidSC)
	}
	if retryable, _ := invalidSC["retryable"].(bool); retryable {
		t.Fatalf("(d) expected retryable=false for INVALID_ARGUMENT, got %+v", invalidSC)
	}
	if sa, _ := invalidSC["suggested_action"].(string); sa == "" {
		t.Fatalf("(d) expected non-empty suggested_action, got %+v", invalidSC)
	}

	// (b) OBSERVATION_STALE (isError=false, retryable=true, structuredContent + text JSON).
	leaseRes := mcp1.callTool(t, "divemakeup_acquire_lease", map[string]any{})
	if isErr, _ := leaseRes["isError"].(bool); isErr {
		t.Fatalf("acquire lease failed: %+v", leaseRes)
	}
	leaseSC, _ := leaseRes["structuredContent"].(map[string]any)
	if acquired, _ := leaseSC["acquired"].(bool); !acquired {
		t.Fatalf("expected acquired=true, got %+v", leaseSC)
	}
	staleRes := mcp1.callTool(t, "divemakeup_propose_action", map[string]any{
		"action_id":      "e3a-stale-2",
		"session_id":     sessionID,
		"epoch":          daemon.Broker().CurrentEpoch(),
		"observation_id": "obs-nonexistent-e3a",
		"kind":           "move",
		"x":              100,
		"y":              100,
	})
	assertOption3ARecoverable(t, "(b) OBSERVATION_STALE", staleRes, domain.ErrCodeObservationStale, true, false)

	// (c) WRITE_LEASE_BUSY: while mcp1 holds explicit lease, mcp2 gets isError=false + WRITE_LEASE_BUSY.
	mcp2, closeMCP2 := spawnV0111MCPSubprocess(t, ctx, daemon, sockPath, rtDir, resolvedSelfExe, "mcp-e3a-2")
	defer closeMCP2()
	mcp2.initAndList(t)

	busyLeaseRes := mcp2.callTool(t, "divemakeup_acquire_lease", map[string]any{})
	busySC := assertOption3ARecoverable(t, "(c) WRITE_LEASE_BUSY acquire", busyLeaseRes, domain.ErrCodeWriteLeaseBusy, true, false)
	if acquired, _ := busySC["acquired"].(bool); acquired {
		t.Fatalf("(c) expected acquired=false on WRITE_LEASE_BUSY, got %+v", busySC)
	}

	busyPropRes := mcp2.callTool(t, "divemakeup_propose_action", map[string]any{
		"kind": "move",
		"x":    100,
		"y":    100,
	})
	assertOption3ARecoverable(t, "(c) WRITE_LEASE_BUSY propose", busyPropRes, domain.ErrCodeWriteLeaseBusy, true, false)

	// (a) TAKEOVER_QUIET_PERIOD: trigger human takeover quiet period, assert isError=false AND retry_after_ms > 0.
	obsRes := mcp1.callTool(t, "divemakeup_observe", map[string]any{})
	obsSC, _ := obsRes["structuredContent"].(map[string]any)
	obsID, _ := obsSC["observation_id"].(string)
	if obsID == "" {
		t.Fatalf("expected observation_id before takeover, got %+v", obsRes)
	}
	timing := daemon.Broker().HandleTakeover(domain.RevokeHumanTakeover, "physical mouse movement")
	if timing.NewEpoch == 0 {
		t.Fatal("HandleTakeover did not advance epoch")
	}
	quietGuard.RecordPointer()
	quietRes := mcp1.callTool(t, "divemakeup_propose_action", map[string]any{
		"action_id":      "e3a-quiet-1",
		"session_id":     sessionID,
		"epoch":          daemon.Broker().CurrentEpoch(),
		"observation_id": obsID,
		"kind":           "move",
		"x":              120,
		"y":              120,
	})
	assertOption3ARecoverable(t, "(a) TAKEOVER_QUIET_PERIOD", quietRes, domain.ErrCodeTakeoverQuietPeriod, true, true)

	// (e) Redacted divemakeup_observe returns outcome="rejected" and non-empty zero-PII reason.
	sensitive.Store(true)
	redObsRes := mcp1.callTool(t, "divemakeup_observe", map[string]any{})
	redObsSC := assertOption3ARecoverable(t, "(e) SENSITIVE_SURFACE_REDACTED observe", redObsRes, domain.ErrCodeSensitiveSurfaceRedacted, false, false)
	if redObsSC["outcome"] != "rejected" {
		t.Fatalf("(e) expected outcome=rejected on redacted observe, got %+v", redObsSC)
	}
	if reason, _ := redObsSC["reason"].(string); reason != "observation redacted (sensitive_window)" {
		t.Fatalf("(e) expected fixed zero-PII reason on redacted observe, got %+v", redObsSC)
	}
	sensitive.Store(false)
}

func assertOption3ARecoverable(t *testing.T, label string, callRes map[string]any, wantCode string, wantRetryable, wantPositiveRetryMs bool) map[string]any {
	t.Helper()
	if isErr, _ := callRes["isError"].(bool); isErr {
		t.Fatalf("%s: expected isError=false under Option 3A, got %+v", label, callRes)
	}
	sc, ok := callRes["structuredContent"].(map[string]any)
	if !ok || sc == nil {
		t.Fatalf("%s: expected non-nil structuredContent, got %+v", label, callRes)
	}
	// Verify BOTH structuredContent AND text JSON carry the same fields.
	content, _ := callRes["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("%s: expected non-empty content text JSON, got %+v", label, callRes)
	}
	firstContent, _ := content[0].(map[string]any)
	txt, _ := firstContent["text"].(string)
	var textObj map[string]any
	if err := json.Unmarshal([]byte(txt), &textObj); err != nil {
		t.Fatalf("%s: content[0].text is not valid JSON (%q): %v", label, txt, err)
	}
	for _, view := range []struct {
		name string
		obj  map[string]any
	}{{"structuredContent", sc}, {"content[0].text", textObj}} {
		if view.obj["error_code"] != wantCode {
			t.Fatalf("%s (%s): expected error_code=%q, got %+v", label, view.name, wantCode, view.obj)
		}
		gotRetryable, _ := view.obj["retryable"].(bool)
		if gotRetryable != wantRetryable {
			t.Fatalf("%s (%s): expected retryable=%v, got %+v", label, view.name, wantRetryable, view.obj)
		}
		if sa, _ := view.obj["suggested_action"].(string); sa == "" {
			t.Fatalf("%s (%s): expected non-empty suggested_action, got %+v", label, view.name, view.obj)
		}
		if wantPositiveRetryMs {
			retryMs, _ := view.obj["retry_after_ms"].(float64)
			if retryMs <= 0 {
				t.Fatalf("%s (%s): expected retry_after_ms > 0, got %+v", label, view.name, view.obj)
			}
		}
	}
	return sc
}

type v0111MCPClient struct {
	stdin  io.WriteCloser
	reader *bufio.Reader
	stderr *syncBuffer
	seq    int
}

func spawnV0111MCPSubprocess(t *testing.T, ctx context.Context, daemon *broker.Daemon, sockPath, rtDir, resolvedSelfExe, principalID string) (*v0111MCPClient, func()) {
	t.Helper()
	ptrPath := filepath.Join(rtDir, principalID+".ptr")
	cmd := exec.CommandContext(ctx, resolvedSelfExe)
	cmd.Env = append(os.Environ(), "DIVEMAKEUP_BB_HELPER=mcp", "DIVEMAKEUP_BB_TICKET_PTR="+ptrPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mcphost helper: %v", err)
	}
	secret, err := daemon.Authenticator().RegisterPrincipalWithTTL(principalID, domain.RoleMCP, ipc.PeerIdentity{
		PID:        cmd.Process.Pid,
		BinaryPath: resolvedSelfExe,
	}, ipc.DefaultTicketTTL)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("register %s: %v", principalID, err)
	}
	ticketPath := filepath.Join(rtDir, principalID+".ticket")
	if err := ipc.WriteTicketFileExclusive(ticketPath, ipc.Ticket{
		PrincipalID:     principalID,
		Role:            domain.RoleMCP,
		SocketPath:      sockPath,
		SecretHex:       hex.EncodeToString(secret),
		ExpiresAtUnixMs: time.Now().Add(ipc.DefaultTicketTTL).UTC().UnixMilli(),
	}); err != nil {
		clear(secret)
		_ = cmd.Process.Kill()
		t.Fatalf("write ticket: %v", err)
	}
	clear(secret)
	if err := ipc.WriteTicketPointerExclusive(ptrPath, ticketPath); err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("write pointer: %v", err)
	}

	cleanup := func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	return &v0111MCPClient{
		stdin:  stdin,
		reader: bufio.NewReaderSize(stdout, 256*1024),
		stderr: &stderr,
	}, cleanup
}

func (c *v0111MCPClient) roundTrip(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	c.seq++
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      c.seq,
		"method":  method,
		"params":  params,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal %s: %v", method, err)
	}
	if _, err := io.WriteString(c.stdin, string(raw)+"\n"); err != nil {
		t.Fatalf("write %s: %v (stderr=%s)", method, err, c.stderr.String())
	}
	for {
		line, rErr := c.reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var obj map[string]any
			if jErr := json.Unmarshal(bytes.TrimSpace(line), &obj); jErr == nil {
				if idVal, ok := obj["id"].(float64); ok && int(idVal) == c.seq {
					return obj
				}
			}
		}
		if rErr != nil {
			t.Fatalf("read response for %s: %v (stderr=%s)", method, rErr, c.stderr.String())
		}
	}
}

func (c *v0111MCPClient) initAndList(t *testing.T) {
	t.Helper()
	initResp := c.roundTrip(t, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "v0111-e3a-test", "version": "1.0.0"},
	})
	if initResp["error"] != nil {
		t.Fatalf("initialize RPC error: %+v", initResp)
	}
	if _, err := io.WriteString(c.stdin, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`+"\n"); err != nil {
		t.Fatalf("write initialized: %v", err)
	}
	toolsResp := c.roundTrip(t, "tools/list", map[string]any{})
	if toolsResp["error"] != nil {
		t.Fatalf("tools/list RPC error: %+v", toolsResp)
	}
}

func (c *v0111MCPClient) callTool(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	resp := c.roundTrip(t, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp["error"] != nil {
		t.Fatalf("tools/call %s returned JSON-RPC error: %+v", name, resp)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok || res == nil {
		t.Fatalf("tools/call %s missing result map: %+v", name, resp)
	}
	return res
}
