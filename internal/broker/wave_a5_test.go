package broker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
)

type waveA5Exec struct {
	mu              sync.Mutex
	actions         []domain.Action
	onExec          func(domain.Action)
	releasedKeys    []string
	releasedButtons []string
}

func (e *waveA5Exec) Execute(_ context.Context, act domain.Action) (domain.Outcome, error) {
	e.mu.Lock()
	e.actions = append(e.actions, act)
	cb := e.onExec
	e.mu.Unlock()
	if cb != nil {
		cb(act)
	}
	return domain.OutcomeSubmitted, nil
}
func (e *waveA5Exec) ReleaseKey(k string) error {
	e.mu.Lock()
	e.releasedKeys = append(e.releasedKeys, k)
	e.mu.Unlock()
	return nil
}
func (e *waveA5Exec) ReleaseButton(b string) error {
	e.mu.Lock()
	e.releasedButtons = append(e.releasedButtons, b)
	e.mu.Unlock()
	return nil
}

type waveA5NotesClearer struct {
	calls atomic.Int32
	count int
	err   error
}

func (n *waveA5NotesClearer) ClearAll() (int, error) {
	n.calls.Add(1)
	if n.err != nil {
		return 0, n.err
	}
	return n.count, nil
}

func waveA5SafeWindow() domain.WindowIdentity {
	return domain.WindowIdentity{
		WindowID:             "win-notes",
		PID:                  4242,
		ProcessStartUnixNano: 123456789,
		AppID:                "com.apple.TextEdit",
		Title:                "Draft.txt",
		Integrity:            domain.IntegrityMedium,
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 1000, Height: 700},
	}
}

func TestDictationSafeInsertNonDowngradableFloor(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	var curWin domain.WindowIdentity
	var curModal *domain.WindowIdentity
	var curRev uint64 = 1
	var curAX []observe.UIElement
	var curAXErr error
	var lastProbe domain.ActionProposal
	var mu sync.Mutex
	exec := &waveA5Exec{}

	b, err := NewSafetyBroker(Config{
		SessionID: "sess-a5-dict",
		Executor:  exec,
		NowFn:     nowFn,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			mu.Lock()
			lastProbe = p
			win := curWin
			modal := curModal
			rev := curRev
			mu.Unlock()
			return domain.ObservationSnapshot{
				ObservationID:   p.ObservationID,
				SessionID:       "sess-a5-dict",
				Epoch:           p.Epoch,
				DisplayRevision: 1,
				TargetRevision:  rev,
				CapturedAt:      nowFn(),
				ActiveWindow:    win,
				TopModalWindow:  modal,
			}, nil
		},
		AXSnapshotFn: func(_ context.Context, _ int) (observe.AXSnapshot, error) {
			mu.Lock()
			els := append([]observe.UIElement(nil), curAX...)
			axErr := curAXErr
			mu.Unlock()
			if axErr != nil {
				return observe.AXSnapshot{}, axErr
			}
			return observe.AXSnapshot{Elements: els}, nil
		},
		ApprovalSink: func(ApprovalPrompt) {},
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.SetApprovalTier(ApprovalTierFullAuto); err != nil {
		t.Fatalf("SetApprovalTier(FullAuto): %v", err)
	}
	p := ipc.VerifiedPrincipal{PrincipalID: "rt-1", Role: domain.RoleRuntime, InstanceGen: 1}
	if err := b.AcquireWriteLeaseForPrincipal(p); err != nil {
		t.Fatalf("AcquireWriteLeaseForPrincipal: %v", err)
	}

	// Allow everything we can via AppDomainPolicy and sessionAllowedApps to prove they NEVER bypass DictationSafeInsert.
	pol, err := NewAppDomainPolicy(config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "1password", Decision: config.AccessDecisionAllow},
			{Target: "terminal", Decision: config.AccessDecisionAllow},
		},
	})
	if err != nil {
		t.Fatalf("NewAppDomainPolicy: %v", err)
	}
	b.SetAccessPolicy(pol)
	b.mu.Lock()
	b.sessionAllowedApps = map[string]bool{
		"1password":          true,
		"terminal":           true,
		"com.apple.textedit": true,
	}
	b.mu.Unlock()

	blockedCases := []struct {
		name   string
		win    domain.WindowIdentity
		modal  *domain.WindowIdentity
		ax     []observe.UIElement
		action domain.Action
		text   string
	}{
		{
			name: "secure_input",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.IsSecureInput = true
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "sensitive_app",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.SensitiveApp = true
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "password_manager",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.AppID = "1Password"
				w.Title = "Vault"
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "terminal_protected",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.AppID = "Terminal"
				w.Title = "zsh"
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "ls"},
		},
		{
			name: "empty_window_id",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.WindowID = ""
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "wayland_desktop_pseudo",
			win: domain.WindowIdentity{
				WindowID:             "wayland-desktop",
				PID:                  0,
				ProcessStartUnixNano: 0,
				AppID:                "wayland-compositor",
				Integrity:            domain.IntegrityMedium,
				Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 720},
			},
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "zero_pid",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.PID = 0
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "unknown_integrity",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.Integrity = domain.IntegrityUnknown
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name: "elevated_integrity",
			win: func() domain.WindowIdentity {
				w := waveA5SafeWindow()
				w.Integrity = domain.IntegrityHigh
				return w
			}(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name:   "focused_sensitive_ax_control",
			win:    waveA5SafeWindow(),
			ax:     []observe.UIElement{{ID: "pw1", Role: "AXSecureTextField", Name: "Password", Focused: true, Sensitive: true}},
			action: domain.Action{Kind: domain.ActionText, Text: "secret"},
		},
		{
			name:   "ax_probe_error",
			win:    waveA5SafeWindow(),
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name:   "ax_empty_snapshot",
			win:    waveA5SafeWindow(),
			ax:     nil,
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name:   "ax_unknown_focus",
			win:    waveA5SafeWindow(),
			ax:     []observe.UIElement{{ID: "ed-unfocused", Role: "AXTextArea", Name: "Body", Focused: false}},
			action: domain.Action{Kind: domain.ActionText, Text: "hello"},
		},
		{
			name:   "non_text_action",
			win:    waveA5SafeWindow(),
			action: domain.Action{Kind: domain.ActionHotkey, Keys: []string{"enter"}},
		},
		{
			name:   "empty_after_control_strip",
			win:    waveA5SafeWindow(),
			action: domain.Action{Kind: domain.ActionText, Text: "\x00\x07\x1b\u0085\u009b\r\n\t"},
		},
	}

	b.SetAllowWaylandDesktopPseudoWindow(true)
	for i, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			curWin = tc.win
			curModal = tc.modal
			curAX = tc.ax
			curAXErr = nil
			if tc.name == "ax_probe_error" {
				curAXErr = errors.New("ax daemon unavailable")
			}
			mu.Unlock()
			res, err := b.ProposeVerified(context.Background(), p, domain.ActionProposal{
				ActionID:            "dict-blk-" + tc.name,
				SessionID:           "sess-a5-dict",
				Epoch:               b.CurrentEpoch(),
				ObservationID:       "obs-blk-" + string(rune('a'+i)),
				DictationSafeInsert: true,
				Action:              tc.action,
			})
			if err == nil || res.Outcome != domain.OutcomeRejected || res.ErrorCode != domain.ErrCodeDictationFallbackCard {
				t.Fatalf("expected OutcomeRejected/%s, got res=%+v err=%v", domain.ErrCodeDictationFallbackCard, res, err)
			}
		})
	}

	// Restore nil AX error before positive test.
	mu.Lock()
	curAXErr = nil
	mu.Unlock()

	// Sanitization: C0/C1 stripped and \r\n / \n / \r flattened to single spaces; never emits Enter.
	mu.Lock()
	curWin = waveA5SafeWindow()
	curModal = nil
	curAX = []observe.UIElement{{ID: "ed1", Role: "AXTextArea", Name: "Body", ParentTitle: "DraftCard", Focused: true}}
	curRev = 10
	mu.Unlock()
	exec.onExec = func(domain.Action) {
		mu.Lock()
		curRev = 11 // simulate target revision advancing on the insert itself
		mu.Unlock()
	}
	res, err := b.ProposeVerified(context.Background(), p, domain.ActionProposal{
		ActionID:            "dict-ok-1",
		SessionID:           "sess-a5-dict",
		Epoch:               b.CurrentEpoch(),
		ObservationID:       "obs-ok-1",
		DictationSafeInsert: true,
		TargetRole:          "AXTextArea",
		TargetName:          "Body",
		NeighborFingerprint: "DraftCard",
		Action:              domain.Action{Kind: domain.ActionText, Text: "hello\x00\x07\u0085\u009b\r\nworld\nfoo\rbar"},
	})
	if err != nil || res.Outcome != domain.OutcomeSubmitted {
		t.Fatalf("expected sanitized dictation submit, got res=%+v err=%v", res, err)
	}
	exec.mu.Lock()
	gotText := exec.actions[len(exec.actions)-1].Text
	exec.mu.Unlock()
	if gotText != "hello world foo bar" {
		t.Fatalf("sanitized text = %q, want %q", gotText, "hello world foo bar")
	}
	mu.Lock()
	gotProbe := lastProbe
	mu.Unlock()
	if gotProbe.TargetRole != "AXTextArea" || gotProbe.TargetName != "Body" || gotProbe.NeighborFingerprint != "DraftCard" {
		t.Fatalf("expected AX probe metadata preserved, got %+v", gotProbe)
	}

	// Undo fails closed when user edits further (TargetRevision drifted 11 -> 12).
	mu.Lock()
	curRev = 12
	mu.Unlock()
	undoDrifted := b.UndoLastAction(context.Background())
	if undoDrifted.Status != "irreversible" {
		t.Fatalf("expected irreversible on revision drift, got %+v", undoDrifted)
	}

	// Undo fails closed in FullAuto if target turned sensitive even when revision matches.
	mu.Lock()
	curRev = 11
	sensWin := waveA5SafeWindow()
	sensWin.IsSecureInput = true
	curWin = sensWin
	mu.Unlock()
	undoSens := b.UndoLastAction(context.Background())
	if undoSens.Status != "irreversible" {
		t.Fatalf("expected irreversible on secure input in FullAuto, got %+v", undoSens)
	}

	// Undo succeeds when revision matches post-insert rev (11) and window stays safe.
	mu.Lock()
	curWin = waveA5SafeWindow()
	curRev = 11
	mu.Unlock()
	undoOK := b.UndoLastAction(context.Background())
	if undoOK.Status != "undone" {
		t.Fatalf("expected undone when revision matches, got %+v", undoOK)
	}

	// Multiple identical (Role, Name) AX elements fail closed with OBSERVATION_STALE.
	mu.Lock()
	curAX = []observe.UIElement{
		{ID: "e1", Role: "AXTextArea", Name: "Body", ParentTitle: "A"},
		{ID: "e2", Role: "AXTextArea", Name: "Body", ParentTitle: "B"},
	}
	mu.Unlock()
	resDup, err := b.ProposeVerified(context.Background(), p, domain.ActionProposal{
		ActionID:      "ax-dup",
		SessionID:     "sess-a5-dict",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-dup",
		TargetRole:    "AXTextArea",
		TargetName:    "Body",
		Action:        domain.Action{Kind: domain.ActionText, Text: "x"},
	})
	if err == nil || resDup.ErrorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected OBSERVATION_STALE on duplicate AX Role/Name, got res=%+v err=%v", resDup, err)
	}

	// Single matching (Role, Name) with wrong NeighborFingerprint fails closed with OBSERVATION_STALE.
	mu.Lock()
	curAX = []observe.UIElement{
		{ID: "e1", Role: "AXTextArea", Name: "Body", ParentTitle: "ActualParent"},
	}
	mu.Unlock()
	resFP, err := b.ProposeVerified(context.Background(), p, domain.ActionProposal{
		ActionID:            "ax-fp",
		SessionID:           "sess-a5-dict",
		Epoch:               b.CurrentEpoch(),
		ObservationID:       "obs-fp",
		TargetRole:          "AXTextArea",
		TargetName:          "Body",
		NeighborFingerprint: "ExpectedParent",
		Action:              domain.Action{Kind: domain.ActionText, Text: "x"},
	})
	if err == nil || resFP.ErrorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected OBSERVATION_STALE on mismatched NeighborFingerprint, got res=%+v err=%v", resFP, err)
	}
}

func TestBrokerLeaseLegacyHardening(t *testing.T) {
	now := time.Now()
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-a5-lease",
		Executor:  &waveA5Exec{},
		NowFn:     func() time.Time { return now },
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID, SessionID: "sess-a5-lease", Epoch: p.Epoch,
				DisplayRevision: 1, TargetRevision: 1, CapturedAt: now, ActiveWindow: waveA5SafeWindow(),
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)

	// 1. OnPrincipalInstanceDisconnect with instGen > 0 must NOT match ch.principalInstGen == 0.
	b.mu.Lock()
	b.challenges["ch-legacy-0"] = &pendingChallenge{
		challengeID:      "ch-legacy-0",
		principalID:      "mcp-legacy",
		principalInstGen: 0,
		epoch:            b.CurrentEpoch(),
		actionID:         "act-legacy-0",
		expiresAt:        now.Add(30 * time.Second),
	}
	b.actions["act-legacy-0"] = actionRecord{
		state:         actionPending,
		outcome:       domain.OutcomeNotStarted,
		principalID:   "mcp-legacy",
		principalRole: domain.RoleMCP,
		challengeID:   "ch-legacy-0",
	}
	b.mu.Unlock()

	b.OnPrincipalInstanceDisconnect("mcp-legacy", 42)
	b.mu.Lock()
	_, stillPresent := b.challenges["ch-legacy-0"]
	b.mu.Unlock()
	if !stillPresent {
		t.Fatal("OnPrincipalInstanceDisconnect(instGen=42) must NOT clear challenge with principalInstGen==0")
	}

	// Legacy full-principal OnPrincipalDisconnect MUST still clear it.
	b.OnPrincipalDisconnect("mcp-legacy")
	b.mu.Lock()
	_, stillPresentAfterFull := b.challenges["ch-legacy-0"]
	b.mu.Unlock()
	if stillPresentAfterFull {
		t.Fatal("OnPrincipalDisconnect must clear legacy challenge with principalInstGen==0")
	}

	// 2. ActionStatusForPrincipal rejects empty rec.principalID and non-writer roles.
	b.mu.Lock()
	b.actions["act-empty-principal"] = actionRecord{
		state:         actionFinished,
		outcome:       domain.OutcomeVerified,
		principalID:   "",
		principalRole: domain.RoleMCP,
	}
	b.actions["act-bad-role"] = actionRecord{
		state:         actionFinished,
		outcome:       domain.OutcomeVerified,
		principalID:   "ui-1",
		principalRole: domain.RoleUI,
	}
	b.actions["act-valid"] = actionRecord{
		state:         actionFinished,
		outcome:       domain.OutcomeVerified,
		principalID:   "mcp-1",
		principalRole: domain.RoleMCP,
	}
	b.mu.Unlock()

	if _, ok := b.ActionStatusForPrincipal("mcp-1", "act-empty-principal"); ok {
		t.Fatal("ActionStatusForPrincipal must reject empty rec.principalID")
	}
	if _, ok := b.ActionStatusForPrincipal("ui-1", "act-bad-role"); ok {
		t.Fatal("ActionStatusForPrincipal must reject non-writer role")
	}
	if out, ok := b.ActionStatusForPrincipal("mcp-1", "act-valid"); !ok || out != domain.OutcomeVerified {
		t.Fatalf("expected valid OutcomeVerified, got (%v, %v)", out, ok)
	}
}

func TestProlongChallengeAndMeetingNotesClearIPC(t *testing.T) {
	dir, err := os.MkdirTemp("", "dv-a5-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(dir, "b.sock")) != nil {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "dv-a5-")
		if err != nil {
			t.Fatalf("MkdirTemp /tmp: %v", err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	now := time.Now()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	promptCh := make(chan ApprovalPrompt, 4)
	peer := ipc.PeerIdentity{PID: 9999, BinaryPath: "/usr/local/bin/dive-launcher"}
	daemon, err := NewDaemon(DaemonConfig{
		SocketPath:    filepath.Join(dir, "b.sock"),
		PeerInspector: func(net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		ApprovalSink:  func(p ApprovalPrompt) { promptCh <- p },
		BrokerConfig: Config{
			SessionID: "sess-a5-ipc",
			Executor:  &waveA5Exec{},
			NowFn:     nowFn,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID, SessionID: "sess-a5-ipc", Epoch: p.Epoch,
					DisplayRevision: 1, TargetRevision: 1, CapturedAt: nowFn(), ActiveWindow: waveA5SafeWindow(),
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer func() { _ = daemon.Close() }()
	daemon.Broker().SetTakeoverMonitorHealthy(true)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Verify defaultApprovalTTL stays 45s.
	if defaultApprovalTTL != 45*time.Second {
		t.Fatalf("defaultApprovalTTL = %v, want 45s", defaultApprovalTTL)
	}

	uiSecret, err := daemon.Authenticator().RegisterPrincipal("ui-1", domain.RoleUI, peer)
	if err != nil {
		t.Fatal(err)
	}
	apprSecret, err := daemon.Authenticator().RegisterPrincipal("appr-1", domain.RoleApproval, peer)
	if err != nil {
		t.Fatal(err)
	}
	rtSecret, err := daemon.Authenticator().RegisterPrincipal("rt-1", domain.RoleRuntime, peer)
	if err != nil {
		t.Fatal(err)
	}
	uiClient, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "ui-1", uiSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uiClient.Close() }()
	apprClient, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "appr-1", apprSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = apprClient.Close() }()
	rtClient, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "rt-1", rtSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rtClient.Close() }()

	// 1. MsgDataClear("meeting_notes") fails cleanly when notesClearer is nil.
	var clearResp ipc.DataClearResponse
	if err := uiClient.Call(ctx, ipc.MsgDataClear, ipc.DataClearRequest{Scope: "meeting_notes", UserConfirmed: true}, &clearResp); err == nil {
		t.Fatal("expected error when notesClearer is nil")
	}

	// Wire notesClearer even though daemon.store == nil!
	nc := &waveA5NotesClearer{count: 7}
	daemon.SetNotesClearer(nc)
	if err := uiClient.Call(ctx, ipc.MsgDataClear, ipc.DataClearRequest{Scope: "meeting_notes", UserConfirmed: false}, &clearResp); err == nil {
		t.Fatal("expected error when UserConfirmed=false")
	}
	if err := rtClient.Call(ctx, ipc.MsgDataClear, ipc.DataClearRequest{Scope: "meeting_notes", UserConfirmed: true}, &clearResp); err == nil {
		t.Fatal("expected RoleRuntime rejected on MsgDataClear")
	}
	if err := uiClient.Call(ctx, ipc.MsgDataClear, ipc.DataClearRequest{Scope: "meeting_notes", UserConfirmed: true}, &clearResp); err != nil {
		t.Fatalf("MsgDataClear meeting_notes failed with store==nil: %v", err)
	}
	if clearResp.Scope != "meeting_notes" || clearResp.DeletedCount != 7 || nc.calls.Load() != 1 {
		t.Fatalf("unexpected clearResp=%+v calls=%d", clearResp, nc.calls.Load())
	}

	// 2. ProlongChallengeForApproval over IPC (MsgApprovalMarkShown).
	if err := rtClient.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: "sess-a5-ipc"}, nil); err != nil {
		t.Fatalf("lease acquire: %v", err)
	}
	var propResp ipc.ProposalResponse
	propDeadline := nowFn().Add(45 * time.Second)
	if err := rtClient.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			ActionID:      "act-prolong-1",
			SessionID:     "sess-a5-ipc",
			Epoch:         daemon.Broker().CurrentEpoch(),
			ObservationID: "obs-p1",
			Deadline:      propDeadline,
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
		},
	}, &propResp); err != nil || !propResp.Result.ApprovalRequired {
		t.Fatalf("expected approval required: resp=%+v err=%v", propResp, err)
	}
	prompt := <-promptCh

	// Advance near expiry (40s elapsed -> 5s left), then RoleApproval marks shown -> floor extends to +10s capped by Deadline (45s).
	advance(40 * time.Second)
	// First check non-approval role is rejected.
	var markResp ipc.ApprovalMarkShownResponse
	if err := uiClient.Call(ctx, ipc.MsgApprovalMarkShown, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
	}, &markResp); err == nil {
		t.Fatal("expected RoleUI forbidden for MsgApprovalMarkShown")
	}
	// Wrong nonce rejected.
	if err := apprClient.Call(ctx, ipc.MsgApprovalMarkShown, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: "wrong-nonce",
		Epoch:          prompt.Epoch,
	}, &markResp); err == nil {
		t.Fatal("expected wrong nonce rejected")
	}
	// Cap at proposalDeadline (45s from creation -> 5s from now, so NOT extended past Deadline).
	if err := apprClient.Call(ctx, ipc.MsgApprovalMarkShown, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
	}, &markResp); err != nil {
		t.Fatalf("MsgApprovalMarkShown failed: %v", err)
	}
	if markResp.Extended || markResp.ExpiresAtUnixMs != propDeadline.UTC().UnixMilli() {
		t.Fatalf("expected capped at proposalDeadline (extended=false, exp=%d), got %+v", propDeadline.UTC().UnixMilli(), markResp)
	}
	daemon.Broker().FailPendingChallenges("reset")

	// Now test uncapped deadline (proposal.Deadline = 0): 40s elapsed -> 5s left -> extends to now+10s (50s from creation)!
	var propResp2 ipc.ProposalResponse
	if err := rtClient.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			ActionID:      "act-prolong-2",
			SessionID:     "sess-a5-ipc",
			Epoch:         daemon.Broker().CurrentEpoch(),
			ObservationID: "obs-p2",
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 120, Y: 120}},
		},
	}, &propResp2); err != nil || !propResp2.Result.ApprovalRequired {
		t.Fatalf("expected approval required #2: resp=%+v err=%v", propResp2, err)
	}
	prompt2 := <-promptCh
	advance(40 * time.Second)
	wantExt := nowFn().Add(10 * time.Second).UTC().UnixMilli()
	if err := apprClient.Call(ctx, ipc.MsgApprovalMarkShown, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt2.ChallengeID,
		ChallengeNonce: prompt2.ChallengeNonce,
		Epoch:          prompt2.Epoch,
	}, &markResp); err != nil {
		t.Fatalf("MsgApprovalMarkShown #2 failed: %v", err)
	}
	if !markResp.Extended || markResp.ExpiresAtUnixMs != wantExt {
		t.Fatalf("expected extended=true exp=%d, got %+v", wantExt, markResp)
	}
	// Second call must NOT extend again.
	advance(8 * time.Second)
	var markResp2 ipc.ApprovalMarkShownResponse
	if err := apprClient.Call(ctx, ipc.MsgApprovalMarkShown, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt2.ChallengeID,
		ChallengeNonce: prompt2.ChallengeNonce,
		Epoch:          prompt2.Epoch,
	}, &markResp2); err != nil {
		t.Fatalf("second MsgApprovalMarkShown failed: %v", err)
	}
	if markResp2.Extended || markResp2.ExpiresAtUnixMs != wantExt {
		t.Fatalf("expected single extension only (extended=false, exp=%d), got %+v", wantExt, markResp2)
	}
}

func TestApprovalReadOnlyReleasesInputsAndEarlyMarkShownDoesNotBurnExtension(t *testing.T) {
	now := time.Now()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	exec := &waveA5Exec{}
	promptCh := make(chan ApprovalPrompt, 4)
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-a5-ro",
		Executor:  exec,
		NowFn:     nowFn,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID, SessionID: "sess-a5-ro", Epoch: p.Epoch,
				DisplayRevision: 1, TargetRevision: 1, CapturedAt: nowFn(), ActiveWindow: waveA5SafeWindow(),
			}, nil
		},
		ApprovalSink: func(p ApprovalPrompt) { promptCh <- p },
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	rt := ipc.VerifiedPrincipal{PrincipalID: "rt-1", Role: domain.RoleRuntime, InstanceGen: 1}
	appr := ipc.VerifiedPrincipal{PrincipalID: "appr-1", Role: domain.RoleApproval, InstanceGen: 1}
	if err := b.AcquireWriteLeaseForPrincipal(rt); err != nil {
		t.Fatalf("AcquireWriteLeaseForPrincipal: %v", err)
	}

	// 1. Early MarkShown (remaining > 10s -> no-op) must NOT burn the one-time extension.
	res, err := b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-early-mark",
		SessionID:     "sess-a5-ro",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-em",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected approval required: res=%+v err=%v", res, err)
	}
	prompt := <-promptCh
	earlyResp, err := b.ProlongChallengeForApproval(appr, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
	})
	if err != nil || earlyResp.Extended {
		t.Fatalf("expected early no-op MarkShown, got resp=%+v err=%v", earlyResp, err)
	}
	advance(40 * time.Second)
	wantExt := nowFn().Add(10 * time.Second).UTC().UnixMilli()
	lateResp, err := b.ProlongChallengeForApproval(appr, ipc.ApprovalMarkShownRequest{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
	})
	if err != nil || !lateResp.Extended || lateResp.ExpiresAtUnixMs != wantExt {
		t.Fatalf("expected late MarkShown to extend to %d, got resp=%+v err=%v", wantExt, lateResp, err)
	}

	// 2. Switching to read_only from approval window bumps PolicyRevision, revokes epoch,
	//    locks read-only, and releases app-owned held keys/buttons via InputLedger.
	if err := b.ledger.MarkKeyDown(b.CurrentEpoch(), "shift"); err != nil {
		t.Fatalf("MarkKeyDown: %v", err)
	}
	if err := b.ledger.MarkButtonDown(b.CurrentEpoch(), "left"); err != nil {
		t.Fatalf("MarkButtonDown: %v", err)
	}
	revBefore := b.PolicyRevision()
	epochBefore := b.CurrentEpoch()

	roRes, roErr := b.SubmitApproval(context.Background(), appr, ApprovalSubmission{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
		Approved:       false,
		SetSafetyMode:  "read_only",
	})
	if roErr != nil || roRes.Outcome != domain.OutcomeRejected || roRes.ErrorCode != domain.ErrCodeReadOnlyMode {
		t.Fatalf("expected read_only rejection, got res=%+v err=%v", roRes, roErr)
	}
	if !b.IsReadOnlyLocked() {
		t.Fatal("expected broker locked read-only")
	}
	if b.PolicyRevision() <= revBefore {
		t.Fatalf("expected PolicyRevision bumped (%d -> %d)", revBefore, b.PolicyRevision())
	}
	if b.CurrentEpoch() <= epochBefore {
		t.Fatalf("expected epoch revoked (%d -> %d)", epochBefore, b.CurrentEpoch())
	}
	exec.mu.Lock()
	gotKeys := append([]string(nil), exec.releasedKeys...)
	gotBtns := append([]string(nil), exec.releasedButtons...)
	exec.mu.Unlock()
	if len(gotKeys) != 1 || gotKeys[0] != "shift" || len(gotBtns) != 1 || gotBtns[0] != "left" {
		t.Fatalf("expected held inputs released on read_only switch, keys=%v btns=%v", gotKeys, gotBtns)
	}
}
