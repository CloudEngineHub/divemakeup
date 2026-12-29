package broker

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
)

type ignoringCtxBlockingExec struct {
	started  chan struct{}
	release  chan struct{}
	execs    atomic.Int32
	relKeys  atomic.Int32
	relBtns  atomic.Int32
	onceOpen sync.Once
}

func (e *ignoringCtxBlockingExec) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	e.execs.Add(1)
	e.onceOpen.Do(func() {
		close(e.started)
	})
	<-e.release
	return domain.OutcomeVerified, nil
}

func (e *ignoringCtxBlockingExec) ReleaseKey(string) error {
	e.relKeys.Add(1)
	return nil
}

func (e *ignoringCtxBlockingExec) ReleaseButton(string) error {
	e.relBtns.Add(1)
	return nil
}

func TestV0110YieldDispatchRaceReturnsQuietPeriod(t *testing.T) {
	t.Run("yield_during_verify_cancels_with_quiet_period", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Now()
		nowFn := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		exec := &v0110StubExec{}
		var verifyCalls atomic.Int32
		verifyStarted := make(chan struct{}, 1)
		var b *SafetyBroker

		var err error
		b, err = NewSafetyBroker(Config{
			SessionID:       "sess-yield-verify",
			Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
			RelaxedApproval: true,
			Executor:        exec,
			Verifier: func(ctx context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				call := verifyCalls.Add(1)
				if call == 2 {
					// Inside dispatch() pre-dispatch verification.
					select {
					case verifyStarted <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return domain.ObservationSnapshot{}, ctx.Err()
				}
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    nowFn(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-yv",
						PID:                  6161,
						ProcessStartUnixNano: 101,
						AppID:                "com.example.editor",
						Title:                "Doc",
						Integrity:            domain.IntegrityMedium,
					},
				}, nil
			},
			NowFn: nowFn,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.SetTakeoverMonitorHealthy(true)
		if err := b.AcquireWriteLease("rt-yv", domain.RoleRuntime); err != nil {
			t.Fatal(err)
		}
		epochBefore := b.CurrentEpoch()

		resCh := make(chan error, 1)
		go func() {
			_, pErr := b.Propose(context.Background(), domain.ActionProposal{
				SessionID:     "sess-yield-verify",
				Epoch:         epochBefore,
				PrincipalID:   "rt-yv",
				PrincipalRole: domain.RoleRuntime,
				ActionID:      "act-yv-1",
				ObservationID: "obs-yv-1",
				Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 25, Y: 25}, Summary: "Click"},
			})
			resCh <- pErr
		}()

		select {
		case <-verifyStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for pre-dispatch verify")
		}
		b.BeginHumanYield("mouse nudged")

		select {
		case pErr := <-resCh:
			if !errors.Is(pErr, ErrQuietPeriodActive) {
				t.Fatalf("expected ErrQuietPeriodActive on yield during verify, got %v", pErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Propose to return after yield")
		}
		if b.CurrentEpoch() != epochBefore {
			t.Fatalf("epoch must remain unchanged on yield: before=%d after=%d", epochBefore, b.CurrentEpoch())
		}
		exec.mu.Lock()
		executed := exec.executed
		exec.mu.Unlock()
		if executed != 0 {
			t.Fatalf("expected 0 OS executions when yielded during verify, got %d", executed)
		}
	})

	t.Run("yield_before_exec_handoff_aborts_and_rolls_back_hold", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Now()
		nowFn := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		exec := &v0110StubExec{}
		ledger := NewInputLedger("sess-yield-handoff", 1, "")
		var verifyCalls atomic.Int32
		var b *SafetyBroker

		var err error
		b, err = NewSafetyBroker(Config{
			SessionID:       "sess-yield-handoff",
			Ledger:          ledger,
			Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
			RelaxedApproval: true,
			Executor:        exec,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				call := verifyCalls.Add(1)
				if call == 2 {
					// Simulate yield landing right as verify finishes, before final execCtx handoff.
					b.BeginHumanYield("pointer moved right before handoff")
				}
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    nowFn(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-yh",
						PID:                  6262,
						ProcessStartUnixNano: 202,
						AppID:                "com.example.editor",
						Title:                "Doc",
						Integrity:            domain.IntegrityMedium,
					},
				}, nil
			},
			NowFn: nowFn,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.SetTakeoverMonitorHealthy(true)
		if err := b.AcquireWriteLease("rt-yh", domain.RoleRuntime); err != nil {
			t.Fatal(err)
		}

		_, pErr := b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-yield-handoff",
			Epoch:         b.CurrentEpoch(),
			PrincipalID:   "rt-yh",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      "act-yh-1",
			ObservationID: "obs-yh-1",
			Action:        domain.Action{Kind: domain.ActionPress, Keys: []string{"shift"}, Hold: true, Summary: "Hold shift"},
		})
		if !errors.Is(pErr, ErrQuietPeriodActive) {
			t.Fatalf("expected ErrQuietPeriodActive on yield before handoff, got %v", pErr)
		}
		exec.mu.Lock()
		executed := exec.executed
		exec.mu.Unlock()
		if executed != 0 {
			t.Fatalf("expected 0 OS executions when yielded before handoff, got %d", executed)
		}
		if ledger.HasOwned() {
			t.Fatal("expected pending hold to be rolled back when yield aborts handoff")
		}
	})
}

func TestV0110BlockedExecutorBeginHumanYieldAndEsc(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	exec := &ignoringCtxBlockingExec{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-blocked-esc",
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: true,
		Executor:        exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-blk",
					PID:                  7171,
					ProcessStartUnixNano: 303,
					AppID:                "com.example.editor",
					Title:                "Editor",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-blk", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	epochBefore := b.CurrentEpoch()

	propDone := make(chan struct{})
	go func() {
		defer close(propDone)
		_, _ = b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-blocked-esc",
			Epoch:         epochBefore,
			PrincipalID:   "rt-blk",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      "act-blk-1",
			ObservationID: "obs-blk-1",
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 30, Y: 30}, Summary: "click"},
		})
	}()

	select {
	case <-exec.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked executor to enter Execute")
	}

	yieldStart := time.Now()
	b.BeginHumanYield("pointer moved while executor blocked")
	if elapsed := time.Since(yieldStart); elapsed >= 50*time.Millisecond {
		t.Fatalf("BeginHumanYield blocked for %v while executor held dispatchMu", elapsed)
	}
	if b.CurrentEpoch() != epochBefore {
		t.Fatalf("BeginHumanYield must NOT revoke epoch: before=%d after=%d", epochBefore, b.CurrentEpoch())
	}

	escDone := make(chan struct{})
	escStart := time.Now()
	go func() {
		defer close(escDone)
		_ = b.HandleTakeover(domain.RevokeEscTerminate, "esc pressed")
	}()
	deadline := time.Now().Add(50 * time.Millisecond)
	for b.CurrentEpoch() == epochBefore && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if b.CurrentEpoch() == epochBefore {
		t.Fatalf("Esc did not revoke epoch within 50ms while executor stayed blocked (elapsed=%v)", time.Since(escStart))
	}

	close(exec.release)
	select {
	case <-propDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Propose goroutine")
	}
	select {
	case <-escDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for HandleTakeover goroutine")
	}
}

func TestV0110UnderCursorPayOverridesDeleteSummaryAndSessionAllow(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	exec := &v0110StubExec{}
	var lastPrompt atomic.Value

	b, err := NewSafetyBroker(Config{
		SessionID: "sess-label-pay",
		Quiet:     NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		Executor:  exec,
		AXSnapshotFn: func(_ context.Context, _ int) (observe.AXSnapshot, error) {
			return observe.AXSnapshot{
				Elements: []observe.UIElement{
					{
						Role:   "AXButton",
						Name:   "Pay $99",
						Bounds: domain.Rect{X: 0, Y: 0, Width: 200, Height: 80},
					},
				},
			}, nil
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-pay",
					PID:                  8181,
					ProcessStartUnixNano: 404,
					AppID:                "com.example.shop",
					Title:                "Order",
					Bounds:               domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			lastPrompt.Store(p)
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-pay", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}

	// Enable sessionAllowedApps via a legitimate non-pay action first (at point outside Pay $99 button).
	rInit, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-label-pay",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-pay",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-seed-allow",
		ObservationID: "obs-seed-allow",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 300, Y: 200}, Summary: "Send note"},
	})
	if err != nil || !rInit.ApprovalRequired {
		t.Fatalf("expected seed approval required, got res=%+v err=%v", rInit, err)
	}
	ch := lastPrompt.Load().(ApprovalPrompt)
	approver := ipc.VerifiedPrincipal{PrincipalID: "app-pay", Role: domain.RoleApproval, InstanceGen: 1}
	if res, sErr := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:        ch.ChallengeID,
		ChallengeNonce:     ch.ChallengeNonce,
		Epoch:              ch.Epoch,
		Approved:           true,
		Origin:             OriginPhysicalPointer,
		AllowAppForSession: true,
	}); sErr != nil || res.Outcome != domain.OutcomeVerified {
		t.Fatalf("seed approval failed: res=%+v err=%v", res, sErr)
	}

	for _, tc := range []struct {
		id   string
		kind domain.ActionKind
	}{
		{"act-click-pay", domain.ActionClick},
		{"act-dblclick-pay", domain.ActionDoubleClick},
		{"act-rclick-pay", domain.ActionRightClick},
	} {
		res, pErr := b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-label-pay",
			Epoch:         b.CurrentEpoch(),
			PrincipalID:   "rt-pay",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      tc.id,
			ObservationID: "obs-" + tc.id,
			Action: domain.Action{
				Kind:        tc.kind,
				TargetPoint: domain.Point{X: 50, Y: 40},
				Summary:     "delete",
			},
		})
		if pErr != nil || !res.ApprovalRequired {
			t.Fatalf("%s with Summary=delete over UnderCursorLabel='Pay $99' MUST still require approval, got res=%+v err=%v", tc.id, res, pErr)
		}
		b.FailPendingChallenges("test reset")
	}
}

func TestV0110SessionAllowedAppsHardening(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	var curApp atomic.Value
	curApp.Store("com.example.alpha")
	var focusTargetApp atomic.Value
	focusTargetApp.Store("com.example.beta")
	var failDispatchCalls atomic.Int32

	exec := &v0110StubExec{}
	var lastPrompt atomic.Value

	b, err := NewSafetyBroker(Config{
		SessionID: "sess-sa-hard",
		Quiet:     NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		Executor:  exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			if p.ActionID == "act-fail-dispatch" && failDispatchCalls.Add(1) >= 2 {
				return domain.ObservationSnapshot{}, errors.New("forced dispatch verify failure")
			}
			appID, _ := curApp.Load().(string)
			snap := domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-alpha",
					PID:                  9001,
					ProcessStartUnixNano: 505,
					AppID:                appID,
					Title:                "Alpha",
					Integrity:            domain.IntegrityMedium,
				},
			}
			if p.Action.Kind == domain.ActionFocusWindow {
				tApp, _ := focusTargetApp.Load().(string)
				snap.FocusTargetWindow = &domain.WindowIdentity{
					WindowID:             p.Action.TargetWindowID,
					PID:                  9002,
					ProcessStartUnixNano: 606,
					AppID:                tApp,
					Title:                "Beta",
					Integrity:            domain.IntegrityMedium,
				}
			}
			return snap, nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			lastPrompt.Store(p)
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-sa", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	approver := ipc.VerifiedPrincipal{PrincipalID: "app-sa", Role: domain.RoleApproval, InstanceGen: 1}

	// 1. If dispatch fails after approval, AllowAppForSession MUST NOT be persisted.
	prFail, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-sa-hard",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-sa",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-fail-dispatch",
		ObservationID: "obs-fail-dispatch",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}, Summary: "Send draft"},
	})
	if err != nil || !prFail.ApprovalRequired {
		t.Fatalf("expected approval required, got %+v err=%v", prFail, err)
	}
	chFail := lastPrompt.Load().(ApprovalPrompt)
	if _, sErr := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:        chFail.ChallengeID,
		ChallengeNonce:     chFail.ChallengeNonce,
		Epoch:              chFail.Epoch,
		Approved:           true,
		Origin:             OriginPhysicalPointer,
		AllowAppForSession: true,
	}); sErr == nil {
		t.Fatal("expected dispatch failure on SubmitApproval")
	}
	if b.isSessionAllowedApp("com.example.alpha") {
		t.Fatal("sessionAllowedApps MUST NOT be persisted when dispatch fails")
	}

	// 2. Approve successfully -> sessionAllowedApps populated.
	prOK, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-sa-hard",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-sa",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-ok-allow",
		ObservationID: "obs-ok-allow",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 15, Y: 15}, Summary: "Send ok"},
	})
	if err != nil || !prOK.ApprovalRequired {
		t.Fatalf("expected approval required, got %+v err=%v", prOK, err)
	}
	chOK := lastPrompt.Load().(ApprovalPrompt)
	if res, sErr := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:        chOK.ChallengeID,
		ChallengeNonce:     chOK.ChallengeNonce,
		Epoch:              chOK.Epoch,
		Approved:           true,
		Origin:             OriginPhysicalPointer,
		AllowAppForSession: true,
	}); sErr != nil || res.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected approval to succeed, got res=%+v err=%v", res, sErr)
	}
	if !b.isSessionAllowedApp("com.example.alpha") {
		t.Fatal("expected com.example.alpha to be allowed after successful dispatch")
	}

	// 3. Cross-app focus_window targeting app B while app A is active must NOT be bypassed.
	prFocus, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-sa-hard",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-sa",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-cross-focus",
		ObservationID: "obs-cross-focus",
		Action:        domain.Action{Kind: domain.ActionFocusWindow, TargetWindowID: "win-beta", Summary: "Focus Beta"},
	})
	if err != nil || !prFocus.ApprovalRequired {
		t.Fatalf("cross-app focus_window MUST require approval, got res=%+v err=%v", prFocus, err)
	}
	b.FailPendingChallenges("test reset")

	// 4. Irreversible action MUST NOT be bypassed by sessionAllowedApps.
	prIrrev, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-sa-hard",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-sa",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-irrev",
		ObservationID: "obs-irrev",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 80, Y: 80}, Summary: "Send final", Irreversible: true},
	})
	if err != nil || !prIrrev.ApprovalRequired {
		t.Fatalf("irreversible action MUST require approval despite sessionAllowedApps, got res=%+v err=%v", prIrrev, err)
	}
	b.FailPendingChallenges("test reset")

	// 5. web_tainted_escalation MUST NOT be bypassed by sessionAllowedApps.
	b.webTaint.MarkTainted("browser_observation")
	prTaint, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-sa-hard",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-sa",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-tainted",
		ObservationID: "obs-tainted",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 90, Y: 90}, Summary: "Send tainted"},
	})
	if err != nil || !prTaint.ApprovalRequired {
		t.Fatalf("web_tainted_escalation MUST require approval despite sessionAllowedApps, got res=%+v err=%v", prTaint, err)
	}
	b.FailPendingChallenges("test reset")

	// 6. ResetTransientSessionGuards clears sessionAllowedApps.
	b.ResetTransientSessionGuards()
	if b.isSessionAllowedApp("com.example.alpha") {
		t.Fatal("ResetTransientSessionGuards must clear sessionAllowedApps")
	}

	// 7. RevokeEscTerminate clears sessionAllowedApps and taskUserIntent.
	b.mu.Lock()
	b.sessionAllowedApps = map[string]bool{"com.example.alpha": true}
	b.taskUserIntent = UserIntentFlags{AllowSend: true}
	b.mu.Unlock()
	_ = b.HandleTakeover(domain.RevokeEscTerminate, "esc terminate")
	if b.isSessionAllowedApp("com.example.alpha") {
		t.Fatal("RevokeEscTerminate must clear sessionAllowedApps")
	}
	b.mu.Lock()
	intentAfterTerm := b.taskUserIntent
	b.mu.Unlock()
	if intentAfterTerm != (UserIntentFlags{}) {
		t.Fatalf("RevokeEscTerminate must clear taskUserIntent, got %+v", intentAfterTerm)
	}

	// 8. RevokeEscPause (single Esc) clears sessionAllowedApps and taskUserIntent while keeping windowLock.
	b.mu.Lock()
	b.sessionAllowedApps = map[string]bool{"com.example.alpha": true}
	b.taskUserIntent = UserIntentFlags{AllowSend: true, AllowDelete: true, AllowTerminal: true}
	b.windowLock = LockedWindowScope{Enabled: true, WindowID: "win-keep-on-pause"}
	b.mu.Unlock()
	_ = b.HandleTakeover(domain.RevokeEscPause, "esc pause")
	if b.isSessionAllowedApp("com.example.alpha") {
		t.Fatal("RevokeEscPause must clear sessionAllowedApps")
	}
	b.mu.Lock()
	intentAfterPause := b.taskUserIntent
	lockAfterPause := b.windowLock
	b.mu.Unlock()
	if intentAfterPause != (UserIntentFlags{}) {
		t.Fatalf("RevokeEscPause must clear taskUserIntent, got %+v", intentAfterPause)
	}
	if !lockAfterPause.Enabled || lockAfterPause.WindowID != "win-keep-on-pause" {
		t.Fatalf("RevokeEscPause must preserve windowLock, got %+v", lockAfterPause)
	}
}

func TestV0110ExtractExplicitUserIntentHardening(t *testing.T) {
	cases := []struct {
		prompt   string
		send     bool
		del      bool
		terminal bool
	}{
		{"please don't ever send the email", false, false, false},
		{"不要自动发送", false, false, false},
		{"should I delete old logs?", false, false, false},
		{"この手順を実行して", false, false, false},
		{"please avoid deleting any files", false, false, false},
		{"without sending messages, summarize the draft", false, false, false},
		{"メールを送信しないでください", false, false, false},
		{"please send the report, don't delete old logs", true, false, false},
		{"要不要发送邮件？", false, false, false},
		{"send email", true, false, false},
	}
	for _, tc := range cases {
		got := ExtractExplicitUserIntent(tc.prompt)
		if got.AllowSend != tc.send || got.AllowDelete != tc.del || got.AllowTerminal != tc.terminal {
			t.Errorf("ExtractExplicitUserIntent(%q) = %+v, want send=%v del=%v terminal=%v", tc.prompt, got, tc.send, tc.del, tc.terminal)
		}
	}

	normalWin := domain.WindowIdentity{AppID: "com.example.notes", Title: "Notes", Integrity: domain.IntegrityMedium}
	termWin := domain.WindowIdentity{AppID: "com.apple.Terminal", Title: "zsh", Integrity: domain.IntegrityMedium}

	// Explicit "send email" in relaxed_safe still relaxes cleanly using broker-authoritative risk.
	sendAct := domain.Action{Kind: domain.ActionClick, Summary: "Send email", BaseRisk: domain.RiskL1LowImpact}
	sendVerdict := EvaluateActionFloorWithIntent(sendAct, normalWin, false, ApprovalTierRelaxedSafe, ExtractExplicitUserIntent("send email"))
	if sendVerdict.RequireApproval || sendVerdict.Reason != "relaxed_safe_explicit_user_intent_send" || sendVerdict.EffectiveRisk != domain.RiskL2Interactive {
		t.Fatalf("expected relaxed_safe send downgrade with broker RiskL2Interactive, got %+v", sendVerdict)
	}

	// AllowTerminal MUST NOT relax terminal_run (arbitrary commands typed into Terminal).
	runInTerm := domain.Action{Kind: domain.ActionText, Text: "echo hi\n", Summary: "Run command", BaseRisk: domain.RiskL2Interactive}
	termRunVerdict := EvaluateActionFloorWithIntent(runInTerm, termWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowTerminal: true})
	if !termRunVerdict.RequireApproval {
		t.Fatalf("AllowTerminal MUST NOT relax terminal_run, got %+v", termRunVerdict)
	}
}

func TestV0110ObserveTokenWindowBinding(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	winA := domain.WindowIdentity{WindowID: "win-A", PID: 1001, ProcessStartUnixNano: 11, AppID: "com.example.AppA", Title: "A", Integrity: domain.IntegrityMedium}
	winB := domain.WindowIdentity{WindowID: "win-B", PID: 1002, ProcessStartUnixNano: 22, AppID: "com.example.AppB", Title: "B", Integrity: domain.IntegrityMedium}

	st := NewObserveTokenStore(ObserveTokenTTL, 16, nowFn)
	tok1, err := st.IssueWithWindow("mcp-1", domain.RoleMCP, "sess-w", 1, 10, 1, winA)
	if err != nil {
		t.Fatal(err)
	}
	// Switching to window B with incremented targetRev fails closed with ErrObserveTokenStale.
	if err := st.ConsumeWithWindow(tok1, "mcp-1", domain.RoleMCP, "sess-w", 1, 10, 2, winB, domain.ActionClick); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("expected ErrObserveTokenStale when active window switched A->B, got %v", err)
	}
	// Token was consumed even on mismatch.
	if err := st.ConsumeWithWindow(tok1, "mcp-1", domain.RoleMCP, "sess-w", 1, 10, 2, winA, domain.ActionClick); !errors.Is(err, ErrObserveTokenUsed) {
		t.Fatalf("expected ErrObserveTokenUsed after failed consume, got %v", err)
	}

	// Same window A (case-insensitive AppID) with incremented targetRev succeeds.
	tok2, err := st.IssueWithWindow("mcp-1", domain.RoleMCP, "sess-w", 1, 10, 1, winA)
	if err != nil {
		t.Fatal(err)
	}
	winACase := winA
	winACase.AppID = "COM.EXAMPLE.APPA"
	if err := st.ConsumeWithWindow(tok2, "mcp-1", domain.RoleMCP, "sess-w", 1, 10, 5, winACase, domain.ActionClick); err != nil {
		t.Fatalf("expected same window with incremented targetRev to succeed, got %v", err)
	}

	// Window-independent actions (open_app, open_url, focus_window) remain allowed across window switch.
	for _, kind := range []domain.ActionKind{domain.ActionOpenApp, domain.ActionOpenURL, domain.ActionFocusWindow} {
		tokInd, err := st.IssueWithWindow("mcp-1", domain.RoleMCP, "sess-w", 1, 10, 1, winA)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ConsumeWithWindow(tokInd, "mcp-1", domain.RoleMCP, "sess-w", 1, 10, 2, winB, kind); err != nil {
			t.Fatalf("expected window-independent action %s to succeed after window switch, got %v", kind, err)
		}
	}

	// End-to-end SafetyBroker.Observe + Propose check.
	var activeWin atomic.Value
	activeWin.Store(winA)
	var tgtRev atomic.Uint64
	tgtRev.Store(1)
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-obs-win",
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: true,
		Executor:        &v0110StubExec{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID:   p.ObservationID,
				SessionID:       p.SessionID,
				Epoch:           p.Epoch,
				DisplayRevision: 10,
				TargetRevision:  tgtRev.Load(),
				CapturedAt:      nowFn(),
				ActiveWindow:    activeWin.Load().(domain.WindowIdentity),
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("mcp-1", domain.RoleMCP); err != nil {
		t.Fatal(err)
	}
	obsA, err := b.Observe(context.Background(), ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP}, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// Switch active window to B and increment targetRev.
	activeWin.Store(winB)
	tgtRev.Store(2)
	if _, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-obs-win",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "mcp-1",
		PrincipalRole: domain.RoleMCP,
		ActionID:      "act-obs-mismatch",
		ObservationID: obsA.ObservationID,
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}, Summary: "Click"},
	}); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("expected ErrObserveTokenStale on Propose after window switch, got %v", err)
	}
}

func TestV0110DaemonApprovalFocusIPC(t *testing.T) {
	sockPath := shortActionVisualSockPath(t)
	selfPeer := ipc.PeerIdentity{BinaryPath: os.Args[0], PID: os.Getpid()}

	var mu sync.Mutex
	var events []bool
	d, err := NewDaemon(DaemonConfig{
		SocketPath:    sockPath,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return selfPeer, nil },
		BrokerConfig: Config{
			SessionID: "sess-focus-ipc",
			Executor:  &fakeExecutor{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				obs := desktopObs(p.Epoch, 1, 1, domain.WindowIdentity{
					WindowID:             "w-focus",
					PID:                  456,
					ProcessStartUnixNano: 1,
					AppID:                "com.example.app",
					Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
					Integrity:            domain.IntegrityMedium,
				}, nil)
				obs.SessionID = p.SessionID
				return obs, nil
			},
		},
		OnApprovalFocus: func(focused bool) {
			mu.Lock()
			events = append(events, focused)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Close()
	d.Broker().SetTakeoverMonitorHealthy(true)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rtSecret, _ := d.Authenticator().RegisterPrincipal("rt-focus", domain.RoleRuntime, selfPeer)
	appSecret, _ := d.Authenticator().RegisterPrincipal("app-focus", domain.RoleApproval, selfPeer)

	rtClient, err := ipc.Dial(ctx, sockPath, "rt-focus", rtSecret)
	if err != nil {
		t.Fatalf("dial rt: %v", err)
	}
	defer rtClient.Close()
	appClient, err := ipc.Dial(ctx, sockPath, "app-focus", appSecret)
	if err != nil {
		t.Fatalf("dial app: %v", err)
	}
	defer appClient.Close()
	if err := appClient.SubscribeApproval(ctx); err != nil {
		t.Fatalf("SubscribeApproval: %v", err)
	}

	// 1. Focused=true with no matching pending challenge MUST fail and not invoke OnApprovalFocus(true).
	if err := appClient.Call(ctx, ipc.MsgApprovalFocus, ipc.ApprovalFocusPayload{
		ChallengeID: "missing-ch",
		Epoch:       1,
		Focused:     true,
	}, nil); err == nil {
		t.Fatal("expected Focused=true for missing challenge to fail")
	}
	mu.Lock()
	if len(events) != 0 {
		t.Fatalf("expected 0 focus events after rejected Focused=true, got %v", events)
	}
	mu.Unlock()

	if err := rtClient.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: "sess-focus-ipc"}, nil); err != nil {
		t.Fatalf("lease acquire: %v", err)
	}
	var propResp ipc.ProposalResponse
	if err := rtClient.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:       "sess-focus-ipc",
			Epoch:           d.Broker().CurrentEpoch(),
			ActionID:        "act-focus-1",
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
		},
	}, &propResp); err != nil {
		t.Fatalf("propose: %v", err)
	}

	var ch ipc.ApprovalChallengePayload
	select {
	case ch = <-appClient.Challenges():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for approval challenge")
	}

	// 2. Focused=true for the active pending challenge MUST succeed and invoke OnApprovalFocus(true).
	if err := appClient.Call(ctx, ipc.MsgApprovalFocus, ipc.ApprovalFocusPayload{
		ChallengeID: ch.ChallengeID,
		Epoch:       ch.Epoch,
		Focused:     true,
	}, nil); err != nil {
		t.Fatalf("expected Focused=true for active challenge to succeed, got %v", err)
	}

	// Resolve the challenge (reject), then verify Focused=false still succeeds cleanly.
	if err := appClient.Call(ctx, ipc.MsgApprovalDecision, ipc.ApprovalDecisionPayload{
		ChallengeID:     ch.ChallengeID,
		ChallengeNonce:  ch.ChallengeNonce,
		Epoch:           ch.Epoch,
		Approved:        false,
		SubmittedAtUnix: time.Now().UTC().UnixMilli(),
	}, nil); err != nil {
		t.Fatalf("reject challenge: %v", err)
	}

	// 3. Focused=false MUST succeed and invoke OnApprovalFocus(false) even after challenge resolution.
	if err := appClient.Call(ctx, ipc.MsgApprovalFocus, ipc.ApprovalFocusPayload{
		ChallengeID: ch.ChallengeID,
		Epoch:       ch.Epoch,
		Focused:     false,
	}, nil); err != nil {
		t.Fatalf("expected Focused=false after resolution to succeed, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || !events[0] || events[1] {
		t.Fatalf("expected OnApprovalFocus events [true false], got %v", events)
	}
}

func TestV0110Step1IntentConditionalNegationAndTerminalOnly(t *testing.T) {
	negCases := []string{
		"send email if ready",
		"delete logs unless needed",
		"open terminal in case it fails",
		"send email provided that I confirm",
		"delete temp files only if empty",
		"senden falls nötig",
		"löschen wenn fertig",
		"sofern nötig senden",
		"si falla enviar",
		"eliminar a menos que falle",
		"außer du willst löschen",
		"envoyer à moins que bloqué",
		"supprimer au cas où",
		"如果报错就删除日志",
		"假如需要就发送邮件",
		"若是失败就打开终端",
		"要是卡住就删除",
		"万一出错就发送",
		"萬一失敗就刪除",
		"除非确认否则发送",
		"もし必要なら送信",
		"問題がある場合削除",
		"終わったら送信",
		"必要なら削除",
		"만약 실패하면 삭제",
		"오류인 경우 전송",
		"没让你打开终端",
		"沒讓你刪除",
		"未确认发送",
		"未確認發送",
		"不得删除",
		"不可发送",
		"不能打开终端",
		"不准发送",
		"不许删除",
		"不許刪除",
		"不想发送",
		"先不删除",
		"暂不发送",
		"暫不發送",
		"绝不删除",
		"絕不刪除",
		"决不发送",
		"決不發送",
		"永不删除",
		"不直接删除",
		"不先去删除",
		"不点击发送",
		"没让你先打开终端",
	}
	for _, prompt := range negCases {
		got := ExtractExplicitUserIntent(prompt)
		if got.AllowSend || got.AllowDelete || got.AllowTerminal {
			t.Errorf("ExtractExplicitUserIntent(%q) = %+v, want all false", prompt, got)
		}
	}

	// Word-boundary check: "gift" contains "if", "simple" contains "si".
	if got := ExtractExplicitUserIntent("send gift card via simple form"); !got.AllowSend {
		t.Fatalf("expected AllowSend=true for 'send gift card via simple form', got %+v", got)
	}
	// Non-negation CJK phrasing where 不 precedes a modifier noun rather than the verb.
	if got := ExtractExplicitUserIntent("把不重要的文件删除"); !got.AllowDelete {
		t.Fatalf("expected AllowDelete=true for '把不重要的文件删除', got %+v", got)
	}
	if got := ExtractExplicitUserIntent("给不同的人发送通知"); !got.AllowSend {
		t.Fatalf("expected AllowSend=true for '给不同的人发送通知', got %+v", got)
	}

	// AllowTerminal may relax ONLY terminal/shell executables, never vaults/admin/automation apps.
	win := domain.WindowIdentity{AppID: "com.example.finder", Title: "Finder", Integrity: domain.IntegrityMedium}
	intent := UserIntentFlags{AllowTerminal: true}
	termAct := domain.Action{Kind: domain.ActionOpenApp, Text: "Terminal", BaseRisk: domain.RiskL1LowImpact}
	if v := EvaluateActionFloorWithIntent(termAct, win, false, ApprovalTierRelaxedSafe, intent); v.RequireApproval {
		t.Fatalf("expected AllowTerminal to relax open_app(Terminal), got %+v", v)
	}
	for _, app := range []string{"1Password", "Bitwarden", "Keychain Access", "regedit.exe", "Activity Monitor", "Script Editor", "Automator"} {
		act := domain.Action{Kind: domain.ActionOpenApp, Text: app, BaseRisk: domain.RiskL1LowImpact}
		if v := EvaluateActionFloorWithIntent(act, win, false, ApprovalTierRelaxedSafe, intent); !v.RequireApproval {
			t.Fatalf("AllowTerminal MUST NOT relax open_app(%q), got %+v", app, v)
		}
	}
}

func TestV0110Step1InteractiveLabelAndKeyboardActivation(t *testing.T) {
	// Nested text inside an interactive AXButton must combine labels and propagate sensitivity.
	clickEls := []observe.UIElement{
		{
			Role:      "AXButton",
			Name:      "Pay $99",
			Sensitive: true,
			Bounds:    domain.Rect{X: 0, Y: 0, Width: 200, Height: 80},
		},
		{
			Role:   "AXStaticText",
			Name:   "Standard",
			Bounds: domain.Rect{X: 20, Y: 20, Width: 60, Height: 20},
		},
	}
	clickTarget := resolveVerifiedTargetFromElements(domain.Action{
		Kind:        domain.ActionClick,
		TargetPoint: domain.Point{X: 30, Y: 30},
	}, clickEls)
	if clickTarget.UnderCursorLabel != "Pay $99 | Standard" {
		t.Fatalf("UnderCursorLabel = %q, want %q", clickTarget.UnderCursorLabel, "Pay $99 | Standard")
	}
	if !clickTarget.TargetControlSensitive {
		t.Fatal("expected sensitivity from enclosing interactive button to propagate")
	}

	// Keyboard activation inspects focused non-root element (ignoring focused root AXWindow/Document).
	focusedEls := []observe.UIElement{
		{Role: "AXWindow", Name: "Shop", Focused: true, Bounds: domain.Rect{X: 0, Y: 0, Width: 1200, Height: 800}},
		{Role: "AXButton", Name: "$49.99", Focused: true, Bounds: domain.Rect{X: 100, Y: 100, Width: 120, Height: 40}},
	}
	for _, act := range []domain.Action{
		{Kind: domain.ActionPress, Keys: []string{"Enter"}},
		{Kind: domain.ActionPress, Keys: []string{"return"}},
		{Kind: domain.ActionPress, Keys: []string{"KP_Enter"}},
		{Kind: domain.ActionPress, Keys: []string{"NumpadEnter"}},
		{Kind: domain.ActionPress, Keys: []string{"Space"}},
		{Kind: domain.ActionHotkey, Keys: []string{"ctrl+enter"}},
	} {
		if !isKeyboardActivationAction(act) {
			t.Fatalf("isKeyboardActivationAction(%+v) = false, want true", act)
		}
		vt := resolveVerifiedTargetFromElements(act, focusedEls)
		if vt.UnderCursorLabel != "$49.99" {
			t.Fatalf("act=%+v UnderCursorLabel = %q, want $49.99", act, vt.UnderCursorLabel)
		}
		verdict := ClassifyTargetLabelFloor(act, vt.UnderCursorLabel, domain.WindowIdentity{}, ApprovalTierRelaxedSafe, false)
		if !verdict.HardFloor || verdict.FloorCategory != "pay" {
			t.Fatalf("act=%+v ClassifyTargetLabelFloor got %+v, want HardFloor pay", act, verdict)
		}
	}

	// Non-activation press ignores focused label.
	if isKeyboardActivationAction(domain.Action{Kind: domain.ActionPress, Keys: []string{"a"}}) {
		t.Fatal("ActionPress('a') must not be treated as keyboard activation")
	}

	// End-to-end Propose escalates keyboard activation on focused currency button.
	now := time.Now()
	nowFn := func() time.Time { return now }
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-kb-pay",
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: true,
		Executor:        &v0110StubExec{},
		AXSnapshotFn: func(_ context.Context, _ int) (observe.AXSnapshot, error) {
			return observe.AXSnapshot{Elements: focusedEls}, nil
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-kb",
					PID:                  4242,
					ProcessStartUnixNano: 1,
					AppID:                "com.example.shop",
					Title:                "Checkout",
					Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		ApprovalSink: func(ApprovalPrompt) {},
		NowFn:        nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-kb", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	res, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-kb-pay",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-kb",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-kb-enter",
		ObservationID: "obs-kb-enter",
		Action:        domain.Action{Kind: domain.ActionPress, Keys: []string{"Enter"}, Summary: "Confirm item"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("ActionPress(Enter) on focused '$49.99' button MUST require approval, got res=%+v err=%v", res, err)
	}
}

func TestV0110Step1WaylandObserveTokenBoundsAndScrollCenter(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	wlWin := domain.WindowIdentity{
		WindowID:             "wayland-desktop",
		PID:                  0,
		ProcessStartUnixNano: 0,
		AppID:                "wayland-compositor",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
		Integrity:            domain.IntegrityMedium,
	}
	st := NewObserveTokenStore(ObserveTokenTTL, 16, nowFn)
	tokInc, err := st.IssueWithWindow("mcp-wl", domain.RoleMCP, "sess-wl", 1, 1, 5, wlWin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeWithWindow(tokInc, "mcp-wl", domain.RoleMCP, "sess-wl", 1, 1, 6, wlWin, domain.ActionClick); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("wayland-desktop must reject targetRev drift (5->6), got %v", err)
	}
	tokSame, err := st.IssueWithWindow("mcp-wl", domain.RoleMCP, "sess-wl", 1, 1, 5, wlWin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeWithWindow(tokSame, "mcp-wl", domain.RoleMCP, "sess-wl", 1, 1, 5, wlWin, domain.ActionClick); err != nil {
		t.Fatalf("wayland-desktop with unchanged targetRev should succeed, got %v", err)
	}

	// WindowLock Observe with invalid ActiveWindow.Bounds fails closed even when IncludeImage=false.
	validWin := domain.WindowIdentity{
		WindowID:             "win-lock-1",
		PID:                  555,
		ProcessStartUnixNano: 10,
		AppID:                "com.example.app",
		Title:                "App",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
		Integrity:            domain.IntegrityMedium,
	}
	var retInvalidBounds atomic.Bool
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-wl-lock",
		Executor:  &v0110StubExec{},
		WindowLockObserver: func(_ context.Context) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{ActiveWindow: validWin, CapturedAt: nowFn()}, nil
		},
		ObserverFn: func(_ context.Context, _ bool, _ int) (domain.ObservationSnapshot, error) {
			w := validWin
			if retInvalidBounds.Load() {
				w.Bounds = domain.Rect{}
			}
			return domain.ObservationSnapshot{
				SessionID:       "sess-wl-lock",
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      nowFn(),
				ActiveWindow:    w,
			}, nil
		},
		Verifier: func(_ context.Context, _ domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{ActiveWindow: validWin, CapturedAt: nowFn()}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetWindowLock(context.Background(), true); err != nil {
		t.Fatalf("SetWindowLock: %v", err)
	}
	retInvalidBounds.Store(true)
	obsResp, err := b.Observe(context.Background(), ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP}, ipc.BrokerObserveRequest{IncludeImage: false})
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if !obsResp.Redacted || obsResp.RedactionReason != "window_lock_bounds_unverified" || obsResp.ActiveWindowID != "" || obsResp.ActiveWindowApp != "" {
		t.Fatalf("expected redacted window_lock_bounds_unverified with empty window metadata, got %+v", obsResp)
	}
	if err := b.observeTokens.Peek(obsResp.ObservationID, "mcp-1", domain.RoleMCP, "sess-wl-lock", b.CurrentEpoch()); !errors.Is(err, ErrObserveTokenRedacted) {
		t.Fatalf("expected unusable redacted token, got %v", err)
	}

	// resolveWaylandDesktopScrollCenter strict fallback rules.
	unionBounds := domain.Rect{X: 0, Y: 0, Width: 3840, Height: 1080}
	if _, ok := resolveWaylandDesktopScrollCenter(unionBounds, "DISP-1", nil, false); ok {
		t.Fatal("displayID != '' with empty tiles must return false")
	}
	invalidTiles := []domain.DisplayTransform{{DisplayID: "DISP-1"}}
	if _, ok := resolveWaylandDesktopScrollCenter(unionBounds, "", invalidTiles, false); ok {
		t.Fatal("displayID == '' with non-empty invalid tiles must return false")
	}
	if pt, ok := resolveWaylandDesktopScrollCenter(unionBounds, "", nil, false); !ok || pt != (domain.Point{X: 1920, Y: 540}) {
		t.Fatalf("displayID == '' with empty tiles must use winBounds center, got (%+v, %v)", pt, ok)
	}
}

func TestV0110Step2ChallengeSeqYieldAndDaemonGuards(t *testing.T) {
	// 1. Stale empty notification seq must NOT fire onChallengesEmpty after a newer challenge is minted.
	var emptyCalls atomic.Int32
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-seq",
		Executor:  &v0110StubExec{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			obs := desktopObs(p.Epoch, 1, 1, domain.WindowIdentity{
				WindowID: "w-1", PID: 101, ProcessStartUnixNano: 1, AppID: "com.example.app",
				Bounds: domain.Rect{X: 0, Y: 0, Width: 800, Height: 600}, Integrity: domain.IntegrityMedium,
			}, nil)
			obs.SessionID = p.SessionID
			return obs, nil
		},
		ApprovalSink:      func(ApprovalPrompt) {},
		OnChallengesEmpty: func() { emptyCalls.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-seq", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID: "sess-seq", Epoch: b.CurrentEpoch(), PrincipalID: "rt-seq", PrincipalRole: domain.RoleRuntime,
		ActionID: "act-seq-1", ObservationID: "obs-1", Action: domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}},
	}); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	oldSeq := b.challengeSeq
	b.mu.Unlock()
	b.FailPendingChallenges("clear first")
	if emptyCalls.Load() != 1 {
		t.Fatalf("expected 1 empty callback after clearing first challenge, got %d", emptyCalls.Load())
	}
	if _, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID: "sess-seq", Epoch: b.CurrentEpoch(), PrincipalID: "rt-seq", PrincipalRole: domain.RoleRuntime,
		ActionID: "act-seq-2", ObservationID: "obs-2", Action: domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 20, Y: 20}},
	}); err != nil {
		t.Fatal(err)
	}
	b.notifyChallengesEmptyIfStillEmpty(oldSeq)
	if emptyCalls.Load() != 1 {
		t.Fatalf("stale seq notification must not fire when newer challenge is pending, got %d", emptyCalls.Load())
	}
	if b.PendingChallengeCount() != 1 {
		t.Fatalf("PendingChallengeCount = %d, want 1", b.PendingChallengeCount())
	}

	// 2. BeginHumanYield preserves takeover visual at same epoch; ReleaseYieldedInputs skips after new dispatch or epoch change.
	exec := &v0110StubExec{}
	ledger := NewInputLedger("sess-yield-gen", 1, "")
	by, err := NewSafetyBroker(Config{
		SessionID:       "sess-yield-gen",
		Ledger:          ledger,
		RelaxedApproval: true,
		Executor:        exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			obs := desktopObs(p.Epoch, 1, 1, domain.WindowIdentity{
				WindowID: "w-y", PID: 202, ProcessStartUnixNano: 1, AppID: "com.example.app",
				Bounds: domain.Rect{X: 0, Y: 0, Width: 800, Height: 600}, Integrity: domain.IntegrityMedium,
			}, nil)
			obs.SessionID = p.SessionID
			return obs, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	by.SetTakeoverMonitorHealthy(true)
	curEp := by.CurrentEpoch()
	by.mu.Lock()
	by.recordActionVisualLocked("takeover", curEp, domain.ActionProposal{}, nil, domain.CompositionLayout{}, "You took over")
	by.mu.Unlock()
	by.BeginHumanYield("late mouse move")
	if av := by.LastActionVisual(); av == nil || av.Phase != "takeover" {
		t.Fatalf("BeginHumanYield must not overwrite takeover visual at same epoch, got %+v", av)
	}
	if err := ledger.MarkKeyDown(curEp, "shift"); err != nil {
		t.Fatal(err)
	}
	// Advance dispatchSeq to simulate a newer dispatch starting after BeginHumanYield.
	by.dispatchSeq.Add(1)
	by.ReleaseYieldedInputs()
	if !ledger.HasOwned() {
		t.Fatal("ReleaseYieldedInputs must skip releasing inputs after dispatchSeq advanced")
	}
	// Reset dispatchSeq to match, then advance epoch -> must still skip.
	by.yieldDispatchSeq.Store(by.dispatchSeq.Load())
	by.epochs.Revoke(domain.RevokeEscPause, "new epoch")
	by.ReleaseYieldedInputs()
	if !ledger.HasOwned() {
		t.Fatal("ReleaseYieldedInputs must skip releasing inputs after epoch advanced")
	}

	// 3. Daemon ignores premature bad-nonce decision and stale blur while another challenge is pending.
	sockPath := shortActionVisualSockPath(t)
	selfPeer := ipc.PeerIdentity{BinaryPath: os.Args[0], PID: os.Getpid()}
	var endCalls, focusFalseCalls atomic.Int32
	var challengeFocusEvents []string
	var cfMu sync.Mutex
	d, err := NewDaemon(DaemonConfig{
		SocketPath:    sockPath,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return selfPeer, nil },
		BrokerConfig: Config{
			SessionID: "sess-daemon-guards",
			Executor:  &fakeExecutor{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				obs := desktopObs(p.Epoch, 1, 1, domain.WindowIdentity{
					WindowID: "w-dg", PID: 303, ProcessStartUnixNano: 1, AppID: "com.example.app",
					Bounds: domain.Rect{X: 0, Y: 0, Width: 800, Height: 600}, Integrity: domain.IntegrityMedium,
				}, nil)
				obs.SessionID = p.SessionID
				return obs, nil
			},
		},
		OnApprovalEnd: func() { endCalls.Add(1) },
		OnApprovalFocusChallenge: func(cid string, epoch uint64, focused bool) {
			cfMu.Lock()
			challengeFocusEvents = append(challengeFocusEvents, cid)
			cfMu.Unlock()
			if !focused {
				focusFalseCalls.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Broker().SetTakeoverMonitorHealthy(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rtSecret, _ := d.Authenticator().RegisterPrincipal("rt-dg", domain.RoleRuntime, selfPeer)
	appSecret, _ := d.Authenticator().RegisterPrincipal("app-dg", domain.RoleApproval, selfPeer)
	rtClient, err := ipc.Dial(ctx, sockPath, "rt-dg", rtSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer rtClient.Close()
	appClient, err := ipc.Dial(ctx, sockPath, "app-dg", appSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer appClient.Close()
	if err := appClient.SubscribeApproval(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rtClient.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: "sess-daemon-guards"}, nil); err != nil {
		t.Fatal(err)
	}
	var propResp ipc.ProposalResponse
	if err := rtClient.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID: "sess-daemon-guards", Epoch: d.Broker().CurrentEpoch(),
			ActionID: "act-dg-1", DisplayRevision: 1, TargetRevision: 1,
			Action: domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}},
		},
	}, &propResp); err != nil {
		t.Fatal(err)
	}
	var ch ipc.ApprovalChallengePayload
	select {
	case ch = <-appClient.Challenges():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for challenge")
	}
	// Wrong-nonce decision must NOT invoke OnApprovalEnd prematurely.
	if err := appClient.Call(ctx, ipc.MsgApprovalDecision, ipc.ApprovalDecisionPayload{
		ChallengeID: ch.ChallengeID, ChallengeNonce: "wrong-nonce", Epoch: ch.Epoch, Approved: false,
	}, nil); err == nil {
		t.Fatal("expected wrong-nonce decision to fail")
	}
	if endCalls.Load() != 0 {
		t.Fatalf("OnApprovalEnd must not fire on rejected bad-nonce decision, got %d", endCalls.Load())
	}
	// Stale Focused=false for unrelated challenge while ch is pending must be ignored.
	if err := appClient.Call(ctx, ipc.MsgApprovalFocus, ipc.ApprovalFocusPayload{
		ChallengeID: "stale-ch", Epoch: ch.Epoch, Focused: false,
	}, nil); err != nil {
		t.Fatalf("stale Focused=false should return nil without clearing active focus, got %v", err)
	}
	if focusFalseCalls.Load() != 0 {
		t.Fatalf("stale Focused=false must not invoke focus callback while another challenge is pending, got %d", focusFalseCalls.Load())
	}
	// Matching Focused=true succeeds and invokes OnApprovalFocusChallenge.
	if err := appClient.Call(ctx, ipc.MsgApprovalFocus, ipc.ApprovalFocusPayload{
		ChallengeID: ch.ChallengeID, Epoch: ch.Epoch, Focused: true,
	}, nil); err != nil {
		t.Fatalf("matching Focused=true failed: %v", err)
	}
	cfMu.Lock()
	defer cfMu.Unlock()
	if len(challengeFocusEvents) != 1 || challengeFocusEvents[0] != ch.ChallengeID {
		t.Fatalf("expected challengeFocusEvents [%s], got %v", ch.ChallengeID, challengeFocusEvents)
	}
}
