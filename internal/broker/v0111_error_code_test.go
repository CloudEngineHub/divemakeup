package broker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/privacy"
)

func TestClassifyBrokerErrorMatrix(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		quietRem  time.Duration
		wantCode  string
		wantRetry int64
	}{
		{"nil", nil, 0, "", 0},
		{"quiet_exact_ms", ErrQuietPeriodActive, 1450 * time.Millisecond, domain.ErrCodeTakeoverQuietPeriod, 1450},
		{"quiet_sub_ms_clamps_to_1", ErrQuietPeriodActive, 200 * time.Microsecond, domain.ErrCodeTakeoverQuietPeriod, 1},
		{"quiet_zero", ErrQuietPeriodActive, 0, domain.ErrCodeTakeoverQuietPeriod, 0},
		{"obs_unknown", ErrObserveTokenUnknown, 0, domain.ErrCodeObservationStale, 0},
		{"obs_used", ErrObserveTokenUsed, 0, domain.ErrCodeObservationStale, 0},
		{"obs_expired", ErrObserveTokenExpired, 0, domain.ErrCodeObservationStale, 0},
		{"obs_stale", ErrObserveTokenStale, 0, domain.ErrCodeObservationStale, 0},
		{"stale_epoch", ErrStaleEpoch, 0, domain.ErrCodeObservationStale, 0},
		{"deadline_expired", ErrDeadlineExpired, 0, domain.ErrCodeObservationStale, 0},
		{"target_outside", fmt.Errorf("%w: target point outside verified active window bounds", ErrTargetVerification), 0, domain.ErrCodeTargetOutsideBounds, 0},
		{"target_layout_missing", fmt.Errorf("%w: display \"0\" not in authorized layout", ErrTargetVerification), 0, domain.ErrCodeTargetOutsideBounds, 0},
		{"target_patch_drifted", fmt.Errorf("%w: local target patch drifted (12.00%% changed)", ErrTargetVerification), 0, domain.ErrCodeObservationStale, 0},
		{"window_lock_scope", ErrWindowLockActionOutsideScope, 0, domain.ErrCodeTargetOutsideBounds, 0},
		{"window_lock_drift", ErrWindowLockFocusDrifted, 0, domain.ErrCodeTargetOutsideBounds, 0},
		{"lease_conflict", ErrWriteLeaseConflict, 0, domain.ErrCodeWriteLeaseBusy, 0},
		{"approval_sink_missing", ErrApprovalSinkMissing, 0, domain.ErrCodeApprovalChannelUnavail, 0},
		{"approval_unavail", ipc.ErrApprovalUnavailable, 0, domain.ErrCodeApprovalChannelUnavail, 0},
		{"invalid_approval", ErrInvalidApproval, 0, domain.ErrCodeApprovalExpired, 0},
		{"invalid_approval_policy_revision_changed", fmt.Errorf("%w: policy revision changed before approval", ErrInvalidApproval), 0, domain.ErrCodeObservationStale, 0},
		{"invalid_approval_epoch_revoked", fmt.Errorf("%w: epoch revoked", ErrInvalidApproval), 0, domain.ErrCodeObservationStale, 0},
		{"obs_redacted", ErrObserveTokenRedacted, 0, domain.ErrCodeSensitiveSurfaceRedacted, 0},
		{"capture_sensitive", privacy.ErrCaptureBlockedSensitive, 0, domain.ErrCodeSensitiveSurfaceRedacted, 0},
		{"self_polluted", privacy.ErrSelfPollutedCapture, 0, domain.ErrCodeSensitiveSurfaceRedacted, 0},
		{"ledger_degraded", ErrLedgerDegraded, 0, domain.ErrCodeLedgerDegraded, 0},
		{"unsupported_action_uncoded", ErrUnsupportedAction, 0, "", 0},
		{"missing_action_id_uncoded", ErrMissingActionID, 0, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCode, gotRetry := classifyBrokerError(tc.err, tc.quietRem)
			if gotCode != tc.wantCode || gotRetry != tc.wantRetry {
				t.Fatalf("classifyBrokerError(%v, %v) = (%q, %d), want (%q, %d)",
					tc.err, tc.quietRem, gotCode, gotRetry, tc.wantCode, tc.wantRetry)
			}
		})
	}
}

type v0111NoopExecutor struct{}

func (v0111NoopExecutor) Execute(context.Context, domain.Action) (domain.Outcome, error) {
	return domain.OutcomeVerified, nil
}
func (v0111NoopExecutor) ReleaseKey(string) error    { return nil }
func (v0111NoopExecutor) ReleaseButton(string) error { return nil }

func TestDaemonErrorCodesOverAuthenticatedIPC(t *testing.T) {
	dir, err := os.MkdirTemp("", "dv-b-err-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(dir, "b.sock")) != nil {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "dv-b-err-")
		if err != nil {
			t.Fatalf("MkdirTemp /tmp: %v", err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	now := time.Now()
	nowFn := func() time.Time { return now }
	quiet := NewQuietPeriodGuardWithClock(QuietPeriodConfig{
		Pointer:  2500 * time.Millisecond,
		Keyboard: 2500 * time.Millisecond,
		Click:    2500 * time.Millisecond,
	}, nowFn)

	var sensitive atomic.Bool
	peer := ipc.PeerIdentity{PID: 7777, BinaryPath: "/usr/local/bin/dive-mcp"}
	promptCh := make(chan ApprovalPrompt, 4)

	daemon, err := NewDaemon(DaemonConfig{
		SocketPath:    filepath.Join(dir, "b.sock"),
		PeerInspector: func(net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		ApprovalSink:  func(p ApprovalPrompt) { promptCh <- p },
		BrokerConfig: Config{
			SessionID: "sess-b-err",
			Quiet:     quiet,
			Executor:  v0111NoopExecutor{},
			NowFn:     nowFn,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID:   p.ObservationID,
					SessionID:       "sess-b-err",
					Epoch:           p.Epoch,
					DisplayRevision: 1,
					TargetRevision:  1,
					CapturedAt:      nowFn(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-1",
						PID:                  100,
						ProcessStartUnixNano: 1,
						AppID:                "com.example.App",
						Title:                "App",
						SensitiveApp:         sensitive.Load(),
						Integrity:            domain.IntegrityMedium,
						Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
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

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s1, err := daemon.Authenticator().RegisterPrincipal("mcp-1", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := daemon.Authenticator().RegisterPrincipal("mcp-2", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "mcp-1", s1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c1.Close() }()
	c2, err := ipc.Dial(ctx, daemon.Server().SocketPath(), "mcp-2", s2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()

	// 1. Lease acquire succeeds for mcp-1, returns WRITE_LEASE_BUSY for mcp-2.
	var lease ipc.LeaseResponse
	if err := c1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{}, &lease); err != nil {
		t.Fatalf("mcp-1 lease acquire: %v", err)
	}
	busyErr := c2.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{}, &ipc.LeaseResponse{})
	if code, _, ok := ipc.ErrorCodeOf(busyErr); !ok || code != domain.ErrCodeWriteLeaseBusy {
		t.Fatalf("expected WRITE_LEASE_BUSY for mcp-2, got err=%v code=%q ok=%v", busyErr, code, ok)
	}

	// 2. SENSITIVE_SURFACE_REDACTED on MsgBrokerObserve and ErrObserveTokenRedacted on proposal.
	sensitive.Store(true)
	var sensObs ipc.BrokerObserveResponse
	if err := c1.Call(ctx, ipc.MsgBrokerObserve, ipc.BrokerObserveRequest{}, &sensObs); err != nil {
		t.Fatalf("observe on sensitive window should return redacted response, got err=%v", err)
	}
	if !sensObs.Redacted || sensObs.ErrorCode != domain.ErrCodeSensitiveSurfaceRedacted {
		t.Fatalf("expected SENSITIVE_SURFACE_REDACTED on observe, got %+v", sensObs)
	}
	redPropErr := c1.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:     lease.SessionID,
			Epoch:         lease.Epoch,
			ActionID:      "act-red-1",
			ObservationID: sensObs.ObservationID,
			Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}},
		},
	}, nil)
	if code, _, ok := ipc.ErrorCodeOf(redPropErr); !ok || code != domain.ErrCodeSensitiveSurfaceRedacted {
		t.Fatalf("expected SENSITIVE_SURFACE_REDACTED on redacted obs proposal, got err=%v code=%q ok=%v", redPropErr, code, ok)
	}
	sensitive.Store(false)

	// 3. OBSERVATION_STALE on unknown observation token and recorded in QueryActionResult.
	staleErr := c1.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:     lease.SessionID,
			Epoch:         lease.Epoch,
			ActionID:      "act-stale-1",
			ObservationID: "obs-does-not-exist",
			Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}},
		},
	}, nil)
	if code, _, ok := ipc.ErrorCodeOf(staleErr); !ok || code != domain.ErrCodeObservationStale {
		t.Fatalf("expected OBSERVATION_STALE, got err=%v code=%q ok=%v", staleErr, code, ok)
	}
	var qRes ipc.ActionResultResponse
	if err := c1.Call(ctx, ipc.MsgActionResult, ipc.ActionResultRequest{ActionID: "act-stale-1"}, &qRes); err != nil {
		t.Fatalf("QueryActionResult: %v", err)
	}
	if qRes.ErrorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected QueryActionResult ErrorCode=OBSERVATION_STALE, got %+v", qRes)
	}

	// 4. APPROVAL_DENIED persisted in ActionResult and QueryActionResult on user rejection.
	var normObs ipc.BrokerObserveResponse
	if err := c1.Call(ctx, ipc.MsgBrokerObserve, ipc.BrokerObserveRequest{}, &normObs); err != nil {
		t.Fatalf("normal observe: %v", err)
	}
	var propResp ipc.ProposalResponse
	if err := c1.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:     lease.SessionID,
			Epoch:         lease.Epoch,
			ActionID:      "act-deny-1",
			ObservationID: normObs.ObservationID,
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 50, Y: 50}},
		},
	}, &propResp); err != nil || !propResp.Result.ApprovalRequired {
		t.Fatalf("expected approval prompt for click, got resp=%+v err=%v", propResp, err)
	}
	prompt := <-promptCh
	approver := ipc.VerifiedPrincipal{PrincipalID: "app-1", Role: domain.RoleApproval, InstanceGen: 1}
	denyRes, err := daemon.Broker().SubmitApproval(ctx, approver, ApprovalSubmission{
		ChallengeID: prompt.ChallengeID, ChallengeNonce: prompt.ChallengeNonce, Epoch: prompt.Epoch, Approved: false,
	})
	if err != nil {
		t.Fatalf("SubmitApproval deny: %v", err)
	}
	if denyRes.ErrorCode != domain.ErrCodeApprovalDenied {
		t.Fatalf("expected ActionResult ErrorCode=APPROVAL_DENIED, got %+v", denyRes)
	}
	var denyQuery ipc.ActionResultResponse
	if err := c1.Call(ctx, ipc.MsgActionResult, ipc.ActionResultRequest{ActionID: "act-deny-1"}, &denyQuery); err != nil {
		t.Fatalf("QueryActionResult deny: %v", err)
	}
	if denyQuery.ErrorCode != domain.ErrCodeApprovalDenied {
		t.Fatalf("expected QueryActionResult ErrorCode=APPROVAL_DENIED, got %+v", denyQuery)
	}

	// 5. TAKEOVER_QUIET_PERIOD carries exact RetryAfterMs from QuietRemaining().
	quiet.RecordPointer()
	quietErr := c1.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:     lease.SessionID,
			Epoch:         lease.Epoch,
			ActionID:      "act-quiet-1",
			ObservationID: normObs.ObservationID,
			Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 20, Y: 20}},
		},
	}, nil)
	qCode, qRetryMs, qOK := ipc.ErrorCodeOf(quietErr)
	if !qOK || qCode != domain.ErrCodeTakeoverQuietPeriod || qRetryMs != 2500 {
		t.Fatalf("expected TAKEOVER_QUIET_PERIOD with retryAfterMs=2500, got code=%q retryMs=%d ok=%v err=%v",
			qCode, qRetryMs, qOK, quietErr)
	}
	var re *ipc.RemoteError
	if !errors.As(quietErr, &re) || re.RetryAfterMs != 2500 {
		t.Fatalf("expected *ipc.RemoteError with RetryAfterMs=2500, got %+v", re)
	}
}

func TestWave3BrokerErrorCodeConsistency(t *testing.T) {
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-w3-codes",
		Executor:  v0111NoopExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID:   p.ObservationID,
				SessionID:       "sess-w3-codes",
				Epoch:           p.Epoch,
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      time.Now(),
				ActiveWindow: domain.WindowIdentity{
					WindowID: "win-1", PID: 100, ProcessStartUnixNano: 1,
					AppID: "com.example.App", Title: "App", Integrity: domain.IntegrityMedium,
					Bounds: domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)

	// 1. "policy revision changed before approval" with ErrInvalidApproval -> OBSERVATION_STALE (not APPROVAL_EXPIRED).
	prop := domain.ActionProposal{ActionID: "act-pol-rev", SessionID: "sess-w3-codes", Epoch: b.CurrentEpoch()}
	res := b.rejectedWithError(prop, "policy revision changed before approval", ErrInvalidApproval)
	if res.ErrorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected OBSERVATION_STALE for policy revision changed + ErrInvalidApproval, got %+v", res)
	}
	b.mu.Lock()
	b.actions["act-pol-rev"] = actionRecord{state: actionPending, epoch: b.CurrentEpoch()}
	b.finishPendingActionWithCodeLocked("act-pol-rev", domain.OutcomeRejected, "policy revision changed before approval", domain.ErrCodeApprovalExpired, 0)
	rec := b.actions["act-pol-rev"]
	b.mu.Unlock()
	if rec.errorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected finishPendingActionWithCodeLocked to classify policy revision changed as OBSERVATION_STALE, got %q", rec.errorCode)
	}
	resEpoch := b.rejectedWithError(prop, "epoch revoked during approval", ErrInvalidApproval)
	if resEpoch.ErrorCode != domain.ErrCodeObservationStale {
		t.Fatalf("expected OBSERVATION_STALE for epoch revoked + ErrInvalidApproval, got %+v", resEpoch)
	}

	// 2. readOnlyLocked ErrNoWriteLease rejection via ProposeVerified -> READ_ONLY_MODE.
	b.SetReadOnlyLocked(true)
	validCaller := ipc.VerifiedPrincipal{PrincipalID: "mcp-ro", Role: domain.RoleMCP, InstanceGen: 1}
	roRes, roErr := b.ProposeVerified(context.Background(), validCaller, domain.ActionProposal{
		ActionID:      "act-ro-valid",
		SessionID:     "sess-w3-codes",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-ro",
		Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}},
	})
	if !errors.Is(roErr, ErrNoWriteLease) || roRes.ErrorCode != domain.ErrCodeReadOnlyMode {
		t.Fatalf("expected ErrNoWriteLease + READ_ONLY_MODE for valid caller in read-only mode, got res=%+v err=%v", roRes, roErr)
	}
	roInvalidRes, roInvalidErr := b.ProposeVerified(context.Background(), ipc.VerifiedPrincipal{}, domain.ActionProposal{
		ActionID:  "act-ro-invalid",
		SessionID: "sess-w3-codes",
		Epoch:     b.CurrentEpoch(),
		Action:    domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}},
	})
	if !errors.Is(roInvalidErr, ErrNoWriteLease) || roInvalidRes.ErrorCode != domain.ErrCodeReadOnlyMode {
		t.Fatalf("expected ErrNoWriteLease + READ_ONLY_MODE for invalid caller in read-only mode, got res=%+v err=%v", roInvalidRes, roInvalidErr)
	}
}

func TestWave5Batch1FirstLedgerDegradedReturnsErrorCode(t *testing.T) {
	if got := classifyBrokerReason("ledger persistence failed: permission denied"); got != domain.ErrCodeLedgerDegraded {
		t.Fatalf("classifyBrokerReason('ledger persistence failed: ...') = %q, want %q", got, domain.ErrCodeLedgerDegraded)
	}

	now := time.Now()
	nowFn := func() time.Time { return now }

	// 1. First ActionRelease failure returns LEDGER_DEGRADED and wraps ErrLedgerDegraded + release err.
	errRelFail := errors.New("os release boom")
	relLedger := NewInputLedger("sess-w5-err-rel", 1, "")
	if err := relLedger.MarkKeyDown(1, "ShiftLeft"); err != nil {
		t.Fatal(err)
	}
	bRel, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-err-rel",
		Ledger:          relLedger,
		RelaxedApproval: true,
		Executor: &fakeExecutor{
			releaseKeyFn: func(string) error { return errRelFail },
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	bRel.ledgerSustainedRetryInterval = time.Second
	bRel.SetTakeoverMonitorHealthy(true)
	defer bRel.StopLedgerRetry()

	if err := bRel.AcquireWriteLease("rt-1", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	relRes, relErr := bRel.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-w5-err-rel",
		Epoch:         bRel.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-first-rel-fail",
		ObservationID: "obs-rel",
		Action:        domain.Action{Kind: domain.ActionRelease},
	})
	if !errors.Is(relErr, ErrLedgerDegraded) || !errors.Is(relErr, errRelFail) {
		t.Fatalf("expected wrapped ErrLedgerDegraded + errRelFail, got %v", relErr)
	}
	if relRes.ErrorCode != domain.ErrCodeLedgerDegraded {
		t.Fatalf("expected first ActionRelease failure ErrorCode=%s, got %+v", domain.ErrCodeLedgerDegraded, relRes)
	}

	// 2. First BeginKeyHold persistence failure returns LEDGER_DEGRADED.
	dir := t.TempDir()
	blockedPath := filepath.Join(dir, "ledger.json")
	if err := os.Mkdir(blockedPath, 0o700); err != nil {
		t.Fatal(err)
	}
	holdLedger := NewInputLedger("sess-w5-err-hold", 1, blockedPath)
	bHold, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-err-hold",
		Ledger:          holdLedger,
		RelaxedApproval: true,
		Executor:        v0111NoopExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	bHold.ledgerSustainedRetryInterval = time.Second
	bHold.SetTakeoverMonitorHealthy(true)
	defer bHold.StopLedgerRetry()

	if err := bHold.AcquireWriteLease("rt-2", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	holdRes, holdErr := bHold.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-w5-err-hold",
		Epoch:         bHold.CurrentEpoch(),
		PrincipalID:   "rt-2",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-first-hold-fail",
		ObservationID: "obs-hold",
		Action:        domain.Action{Kind: domain.ActionPress, Keys: []string{"shift"}, Hold: true},
	})
	if !errors.Is(holdErr, ErrLedgerDegraded) {
		t.Fatalf("expected wrapped ErrLedgerDegraded on first BeginKeyHold failure, got %v", holdErr)
	}
	if holdRes.ErrorCode != domain.ErrCodeLedgerDegraded {
		t.Fatalf("expected first BeginKeyHold failure ErrorCode=%s, got %+v", domain.ErrCodeLedgerDegraded, holdRes)
	}
}
