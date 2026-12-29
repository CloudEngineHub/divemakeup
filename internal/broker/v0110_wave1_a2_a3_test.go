package broker

import (
	"context"
	"errors"
	"image"
	"image/color"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func solidTestFrame(c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func makeWave1TestObs(sessionID string, epoch uint64, obsID string, now time.Time) domain.ObservationSnapshot {
	return domain.ObservationSnapshot{
		ObservationID:   obsID,
		SessionID:       sessionID,
		Epoch:           epoch,
		CapturedAt:      now,
		DisplayRevision: 1,
		TargetRevision:  1,
		ActiveWindow: domain.WindowIdentity{
			WindowID:             "win-w1",
			PID:                  1001,
			ProcessStartUnixNano: 1001,
			AppID:                "com.example.wave1",
			Title:                "Wave1",
			Integrity:            domain.IntegrityMedium,
			Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
		},
	}
}

func TestWave1A2AutoScopedLeaseLifecycleAndEscalation(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Now()
	)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var (
		promptMu sync.Mutex
		prompts  []ApprovalPrompt
	)
	exec := &fakeExecutor{}
	b, err := NewSafetyBroker(Config{
		SessionID:   "sess-a2",
		Executor:    exec,
		ApprovalTTL: 500 * time.Millisecond,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			promptMu.Lock()
			prompts = append(prompts, p)
			promptMu.Unlock()
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	defer b.StopLedgerRetry()

	mcp1 := ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP, InstanceGen: 1}
	mcp2 := ipc.VerifiedPrincipal{PrincipalID: "mcp-2", Role: domain.RoleMCP, InstanceGen: 2}
	lastPrompt := func() ApprovalPrompt {
		promptMu.Lock()
		defer promptMu.Unlock()
		if len(prompts) == 0 {
			t.Fatal("expected at least one approval prompt")
		}
		return prompts[len(prompts)-1]
	}
	promptCount := func() int {
		promptMu.Lock()
		defer promptMu.Unlock()
		return len(prompts)
	}
	obsFor := func(p ipc.VerifiedPrincipal) string {
		obs, oErr := b.Observe(context.Background(), p, ipc.BrokerObserveRequest{})
		if oErr != nil {
			t.Fatalf("Observe(%s): %v", p.PrincipalID, oErr)
		}
		return obs.ObservationID
	}

	// 1. Auto-scoped acquire -> approve -> released without bumping epoch; mcp2 can acquire immediately.
	epoch0 := b.CurrentEpoch()
	l1, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true)
	if err != nil || l1.Preexisting || l1.LeaseGen == 0 {
		t.Fatalf("unexpected auto-scoped lease l1=%+v err=%v", l1, err)
	}
	res1, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "a2-approve-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, Summary: "click 1"},
	})
	if err != nil || !res1.ApprovalRequired {
		t.Fatalf("expected approval required, res=%+v err=%v", res1, err)
	}
	p1 := lastPrompt()
	if _, err := b.SubmitApproval(context.Background(), approverPrincipal(), ApprovalSubmission{
		ChallengeID:    p1.ChallengeID,
		ChallengeNonce: p1.ChallengeNonce,
		Epoch:          p1.Epoch,
		Approved:       true,
	}); err != nil {
		t.Fatalf("SubmitApproval approve: %v", err)
	}
	if b.CurrentEpoch() != epoch0 {
		t.Fatalf("auto-scoped terminal release must not bump epoch: got %d want %d", b.CurrentEpoch(), epoch0)
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released after approve, still held by %q", owner)
	}
	l2, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, true)
	if err != nil || l2.Preexisting || l2.LeaseGen <= l1.LeaseGen {
		t.Fatalf("expected mcp2 to acquire cleanly after approve, l2=%+v err=%v", l2, err)
	}

	// 2. Deny releases auto-scoped lease without bumping epoch.
	res2, err := b.ProposeVerified(context.Background(), mcp2, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp2),
		ActionID:      "a2-deny-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 200, Y: 200}, Summary: "click deny"},
	})
	if err != nil || !res2.ApprovalRequired {
		t.Fatalf("expected approval required, res=%+v err=%v", res2, err)
	}
	p2 := lastPrompt()
	if _, err := b.SubmitApproval(context.Background(), approverPrincipal(), ApprovalSubmission{
		ChallengeID:    p2.ChallengeID,
		ChallengeNonce: p2.ChallengeNonce,
		Epoch:          p2.Epoch,
		Approved:       false,
	}); err != nil {
		t.Fatalf("SubmitApproval deny: %v", err)
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released after deny, still held by %q", owner)
	}
	if b.CurrentEpoch() != epoch0 {
		t.Fatalf("auto-scoped deny must not bump epoch: got %d want %d", b.CurrentEpoch(), epoch0)
	}

	// 3. Expire releases auto-scoped lease when next client calls AcquireWriteLease (no polling by original client).
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("re-acquire mcp1: %v", err)
	}
	res3, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "a2-expire-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 300, Y: 300}, Summary: "click expire"},
	})
	if err != nil || !res3.ApprovalRequired {
		t.Fatalf("expected approval required, res=%+v err=%v", res3, err)
	}
	advance(time.Second)
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, true); err != nil {
		t.Fatalf("expected mcp2 to acquire after mcp1 challenge expired, got err=%v", err)
	}
	if b.CurrentEpoch() != epoch0 {
		t.Fatalf("auto-scoped expiry must not bump epoch: got %d want %d", b.CurrentEpoch(), epoch0)
	}

	// 4. FailPendingChallenges, BumpPolicyRevision, and CancelPrincipalAction release auto-scoped lease.
	res4, err := b.ProposeVerified(context.Background(), mcp2, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp2),
		ActionID:      "a2-failpending-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 350, Y: 350}, Summary: "click fail"},
	})
	if err != nil || !res4.ApprovalRequired {
		t.Fatalf("expected approval required: res=%+v err=%v", res4, err)
	}
	if b.FailPendingChallenges("approval ui dropped") != 1 {
		t.Fatal("expected 1 failed challenge")
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected lease released on FailPendingChallenges, got %q", owner)
	}

	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, true); err != nil {
		t.Fatalf("acquire mcp2 for policy bump: %v", err)
	}
	res5, err := b.ProposeVerified(context.Background(), mcp2, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp2),
		ActionID:      "a2-bump-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 400, Y: 400}, Summary: "click bump"},
	})
	if err != nil || !res5.ApprovalRequired {
		t.Fatalf("expected approval required: res=%+v err=%v", res5, err)
	}
	b.BumpPolicyRevision()
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected lease released on BumpPolicyRevision, got %q", owner)
	}

	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, true); err != nil {
		t.Fatalf("acquire mcp2 for cancel: %v", err)
	}
	res6, err := b.ProposeVerified(context.Background(), mcp2, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp2),
		ActionID:      "a2-cancel-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 450, Y: 450}, Summary: "click cancel"},
	})
	if err != nil || !res6.ApprovalRequired {
		t.Fatalf("expected approval required: res=%+v err=%v", res6, err)
	}
	if confirmed, _, err := b.CancelPrincipalAction(mcp2, "a2-cancel-1"); err != nil || !confirmed {
		t.Fatalf("CancelPrincipalAction failed: confirmed=%v err=%v", confirmed, err)
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected lease released on pending CancelPrincipalAction, got %q", owner)
	}

	// 5. Explicit lease followed by auto-scoped request MUST stay explicit (never downgraded)
	// and remain held after approve/deny/expire.
	expRes, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, false)
	if err != nil || expRes.Preexisting {
		t.Fatalf("expected fresh explicit lease, got %+v err=%v", expRes, err)
	}
	autoOverExp, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true)
	if err != nil || !autoOverExp.Preexisting || autoOverExp.LeaseGen != expRes.LeaseGen {
		t.Fatalf("auto-scoped over explicit must return Preexisting=true same LeaseGen, got %+v err=%v", autoOverExp, err)
	}
	resExp, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "a2-explicit-approve",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 500, Y: 500}, Summary: "click exp"},
	})
	if err != nil || !resExp.ApprovalRequired {
		t.Fatalf("expected approval required: res=%+v err=%v", resExp, err)
	}
	pe := lastPrompt()
	if _, err := b.SubmitApproval(context.Background(), approverPrincipal(), ApprovalSubmission{
		ChallengeID:    pe.ChallengeID,
		ChallengeNonce: pe.ChallengeNonce,
		Epoch:          pe.Epoch,
		Approved:       true,
	}); err != nil {
		t.Fatalf("SubmitApproval explicit: %v", err)
	}
	if owner := b.SnapshotWriteOwner(); owner != mcp1.PrincipalID {
		t.Fatalf("explicit lease MUST remain held after approval, got %q", owner)
	}
	// Release explicitly before next scenario.
	b.OnPrincipalInstanceDisconnect(mcp1.PrincipalID, mcp1.InstanceGen)

	// 6. Auto-scoped lease promoted to explicit while challenge is pending MUST stay held.
	autoFirst, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true)
	if err != nil || autoFirst.Preexisting {
		t.Fatalf("auto-scoped acquire: %+v err=%v", autoFirst, err)
	}
	if _, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "a2-promote-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 520, Y: 520}, Summary: "click promote"},
	}); err != nil {
		t.Fatalf("ProposeVerified promote: %v", err)
	}
	promoted, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, false)
	if err != nil || !promoted.Preexisting || promoted.LeaseGen != autoFirst.LeaseGen {
		t.Fatalf("expected promotion Preexisting=true same LeaseGen, got %+v err=%v", promoted, err)
	}
	b.FailPendingChallenges("deny after promote")
	if owner := b.SnapshotWriteOwner(); owner != mcp1.PrincipalID {
		t.Fatalf("promoted explicit lease must remain held, got %q", owner)
	}
	b.OnPrincipalInstanceDisconnect(mcp1.PrincipalID, mcp1.InstanceGen)

	// 7. Double-challenge repeatClickEscalation preserves auto-scoped lease across the first
	// approval and releases it strictly after the second (escalated) challenge completes.
	beforeEscPrompts := promptCount()
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("acquire mcp1 for escalation: %v", err)
	}
	escExec := &fakeExecutor{}
	frameA := solidTestFrame(color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var escNow atomic.Int64
	escNow.Store(time.Now().UnixNano())
	escNowFn := func() time.Time { return time.Unix(0, escNow.Load()) }
	var escPromptsMu sync.Mutex
	var escPrompts []ApprovalPrompt
	var escCall atomic.Int32
	escBroker, err := NewSafetyBroker(Config{
		SessionID:       "sess-a2-esc",
		RelaxedApproval: true,
		Executor:        escExec,
		PatchSampler: func(_ context.Context, _ domain.ActionProposal) (*image.RGBA, error) {
			return frameA, nil
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			obs := makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, escNowFn())
			obs.TargetRegionDigest = "sha256:digest-1"
			if escCall.Add(1) >= 4 {
				// Return a changed digest right inside dispatch of the approved first challenge
				// to trigger escalateRepeatClickChallenge!
				obs.TargetRegionDigest = "sha256:digest-changed"
			}
			return obs, nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			escPromptsMu.Lock()
			escPrompts = append(escPrompts, p)
			escPromptsMu.Unlock()
		},
		NowFn: escNowFn,
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker esc: %v", err)
	}
	escBroker.SetTakeoverMonitorHealthy(true)
	defer escBroker.StopLedgerRetry()

	// Seed recent click at (100,100) with sha256:digest-1 in the active epoch, then propose
	// a click on the same coordinates in standard mode (L2 approval). When SubmitApproval dispatches,
	// the verifier returns a changed TargetRegionDigest, triggering escalateRepeatClickChallenge!
	escMCP := ipc.VerifiedPrincipal{PrincipalID: "mcp-esc", Role: domain.RoleMCP, InstanceGen: 11}
	escLease, err := escBroker.AcquireWriteLeaseForPrincipalAutoScoped(escMCP, true)
	if err != nil || escLease.Preexisting {
		t.Fatalf("esc auto lease: %+v err=%v", escLease, err)
	}
	if err := escBroker.SetApprovalTier(ApprovalTierStandard); err != nil {
		t.Fatalf("SetApprovalTier: %v", err)
	}
	escBroker.mu.Lock()
	escBroker.recentClicks = append(escBroker.recentClicks, lastClickRecord{
		SessionID:      "sess-a2-esc",
		Epoch:          escBroker.CurrentEpoch(),
		TargetWindowID: "win-w1",
		X:              100,
		Y:              100,
		RegionDigest:   "sha256:digest-1",
		DispatchedAt:   escNowFn(),
		Outcome:        domain.OutcomeVerified,
	})
	escBroker.mu.Unlock()
	escCall.Store(0)
	// First call (proposeInternal) returns digest-1; second call (dispatch inside SubmitApproval) returns digest-changed.
	escBroker.verifier = func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
		obs := makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, escNowFn())
		obs.TargetRegionDigest = "sha256:digest-1"
		if escCall.Add(1) >= 2 {
			obs.TargetRegionDigest = "sha256:digest-changed"
		}
		return obs, nil
	}
	escObs, err := escBroker.Observe(context.Background(), escMCP, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("esc Observe: %v", err)
	}
	escCall.Store(0)
	escRes1, err := escBroker.ProposeVerified(context.Background(), escMCP, domain.ActionProposal{
		SessionID:     "sess-a2-esc",
		Epoch:         escBroker.CurrentEpoch(),
		ObservationID: escObs.ObservationID,
		ActionID:      "esc-double-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, Summary: "double click"},
	})
	if err != nil || !escRes1.ApprovalRequired {
		t.Fatalf("expected initial approval challenge, res=%+v err=%v", escRes1, err)
	}
	escPromptsMu.Lock()
	firstEscPrompt := escPrompts[0]
	escPromptsMu.Unlock()

	escSub1, err := escBroker.SubmitApproval(context.Background(), approverPrincipal(), ApprovalSubmission{
		ChallengeID:    firstEscPrompt.ChallengeID,
		ChallengeNonce: firstEscPrompt.ChallengeNonce,
		Epoch:          firstEscPrompt.Epoch,
		Approved:       true,
	})
	if err != nil || !escSub1.ApprovalRequired || escSub1.Reason != repeatClickEscalateReason {
		t.Fatalf("expected repeatClickEscalation double challenge, res=%+v err=%v", escSub1, err)
	}
	if owner := escBroker.SnapshotWriteOwner(); owner != escMCP.PrincipalID {
		t.Fatalf("auto-scoped lease MUST stay held across escalated second challenge, got %q", owner)
	}
	escPromptsMu.Lock()
	if len(escPrompts) != 2 {
		escPromptsMu.Unlock()
		t.Fatalf("expected 2 approval prompts during escalation, got %d", len(escPrompts))
	}
	secondEscPrompt := escPrompts[1]
	escPromptsMu.Unlock()

	if _, err := escBroker.SubmitApproval(context.Background(), approverPrincipal(), ApprovalSubmission{
		ChallengeID:    secondEscPrompt.ChallengeID,
		ChallengeNonce: secondEscPrompt.ChallengeNonce,
		Epoch:          secondEscPrompt.Epoch,
		Approved:       false,
	}); err != nil {
		t.Fatalf("deny escalated challenge: %v", err)
	}
	if owner := escBroker.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("auto-scoped lease MUST release after escalated challenge terminates, got %q", owner)
	}
	_ = beforeEscPrompts
}

func TestWave1A2DaemonIPCExpiryAndConcurrentRaceStress(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "b.sock")
	if len(sockPath) > 90 {
		shortDir, err := os.MkdirTemp("", "dv-")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockPath = filepath.Join(shortDir, "b.sock")
	}

	var clockMu sync.Mutex
	now := time.Now()
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	peer := ipc.PeerIdentity{PID: 7777, BinaryPath: "/usr/local/bin/dive-mcp"}
	daemon, err := NewDaemon(DaemonConfig{
		SocketPath:    sockPath,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		ApprovalSink:  func(ApprovalPrompt) {},
		BrokerConfig: Config{
			SessionID:   "sess-a2-ipc",
			Executor:    &fakeExecutor{},
			ApprovalTTL: 200 * time.Millisecond,
			NowFn:       nowFn,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer func() { _ = daemon.Close() }()
	daemon.Broker().SetTakeoverMonitorHealthy(true)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s1, err := daemon.Authenticator().RegisterPrincipal("mcp-a", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := daemon.Authenticator().RegisterPrincipal("mcp-b", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := ipc.Dial(ctx, sockPath, "mcp-a", s1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c1.Close() }()
	c2, err := ipc.Dial(ctx, sockPath, "mcp-b", s2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()

	// Explicit acquire returns Preexisting=false, then auto-scoped returns Preexisting=true.
	var expLease, autoLease, relLease ipc.LeaseResponse
	if err := c1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: "sess-a2-ipc", AutoScoped: false}, &expLease); err != nil {
		t.Fatalf("explicit acquire: %v", err)
	}
	if !expLease.Acquired || expLease.Preexisting || expLease.LeaseGen == 0 {
		t.Fatalf("unexpected explicit lease: %+v", expLease)
	}
	if err := c1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: "sess-a2-ipc", AutoScoped: true}, &autoLease); err != nil {
		t.Fatalf("auto acquire over explicit: %v", err)
	}
	if !autoLease.Acquired || !autoLease.Preexisting || autoLease.LeaseGen != expLease.LeaseGen {
		t.Fatalf("unexpected auto-over-explicit lease: %+v", autoLease)
	}
	if err := c1.Call(ctx, ipc.MsgLeaseRelease, nil, &relLease); err != nil {
		t.Fatalf("release lease: %v", err)
	}
	if relLease.Acquired || relLease.Preexisting || relLease.LeaseGen == 0 {
		t.Fatalf("unexpected release lease response: %+v", relLease)
	}

	// Auto-scoped challenge expires; status check releases it promptly without deadlock!
	var a1 ipc.LeaseResponse
	if err := c1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{AutoScoped: true}, &a1); err != nil {
		t.Fatalf("auto acquire c1: %v", err)
	}
	var obs ipc.BrokerObserveResponse
	if err := c1.Call(ctx, ipc.MsgBrokerObserve, ipc.BrokerObserveRequest{}, &obs); err != nil {
		t.Fatalf("observe c1: %v", err)
	}
	var propResp ipc.ProposalResponse
	if err := c1.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{
		Proposal: domain.ActionProposal{
			SessionID:     "sess-a2-ipc",
			Epoch:         a1.Epoch,
			ObservationID: obs.ObservationID,
			ActionID:      "ipc-exp-1",
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 50, Y: 50}},
		},
	}, &propResp); err != nil || !propResp.Result.ApprovalRequired {
		t.Fatalf("expected approval required over IPC: resp=%+v err=%v", propResp, err)
	}
	advance(time.Second)
	var status ipc.BrokerStatusResponse
	if err := c2.Call(ctx, ipc.MsgBrokerStatus, nil, &status); err != nil {
		t.Fatalf("status c2: %v", err)
	}
	if status.WriteOwnerID != "" {
		t.Fatalf("expected expired auto-scoped lease released on MsgBrokerStatus, got owner %q", status.WriteOwnerID)
	}

	// Concurrent -race expiry/acquire/release/status stress test (zero deadlock).
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			cli := c1
			if id%2 == 1 {
				cli = c2
			}
			for j := 0; j < 20; j++ {
				var lr ipc.LeaseResponse
				_ = cli.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{AutoScoped: j%3 != 0}, &lr)
				var sr ipc.BrokerStatusResponse
				_ = cli.Call(ctx, ipc.MsgBrokerStatus, nil, &sr)
				if j%2 == 0 {
					advance(150 * time.Millisecond)
				}
				_ = cli.Call(ctx, ipc.MsgLeaseRelease, nil, &lr)
			}
		}(i)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("deadlock detected during concurrent lease/status/expiry stress test")
	}
}

func TestWave1A3LedgerReleaseTargetsIfGenerationAndBrokerFullWriteGate(t *testing.T) {
	// 1. Direct InputLedger.ReleaseTargetsIfGeneration skips bumped generation entries.
	ledger := NewInputLedger("sess-a3-unit", 1, "")
	gen1, err := ledger.BeginKeyHold(1, "ShiftLeft")
	if err != nil {
		t.Fatalf("BeginKeyHold gen1: %v", err)
	}
	if err := ledger.ConfirmKeyHold(1, "ShiftLeft", gen1); err != nil {
		t.Fatalf("ConfirmKeyHold gen1: %v", err)
	}
	btnGen1, err := ledger.BeginButtonHold(1, "left")
	if err != nil {
		t.Fatalf("BeginButtonHold btnGen1: %v", err)
	}
	if err := ledger.ConfirmButtonHold(1, "left", btnGen1); err != nil {
		t.Fatalf("ConfirmButtonHold btnGen1: %v", err)
	}
	// Capture snapshot before bumping ShiftLeft to gen2.
	snapKeys, snapBtns := ledger.PendingTargets()
	gen2, err := ledger.BeginKeyHold(1, "ShiftLeft")
	if err != nil || gen2 == gen1 {
		t.Fatalf("re-hold ShiftLeft: gen2=%d err=%v", gen2, err)
	}
	if err := ledger.ConfirmKeyHold(1, "ShiftLeft", gen2); err != nil {
		t.Fatalf("ConfirmKeyHold gen2: %v", err)
	}

	var releasedKeys, releasedBtns []string
	if err := ledger.ReleaseTargetsIfGeneration(
		2,
		snapKeys,
		snapBtns,
		func(k string) error { releasedKeys = append(releasedKeys, k); return nil },
		func(btn string) error { releasedBtns = append(releasedBtns, btn); return nil },
	); err != nil {
		t.Fatalf("ReleaseTargetsIfGeneration: %v", err)
	}
	if len(releasedKeys) != 0 {
		t.Fatalf("bumped-generation key MUST NOT be released by stale snapshot, released=%v", releasedKeys)
	}
	if len(releasedBtns) != 1 || releasedBtns[0] != "left" {
		t.Fatalf("matching button generation MUST be released, released=%v", releasedBtns)
	}
	if !ledger.HasOwned() {
		t.Fatal("expected ShiftLeft gen2 to remain owned after stale retry")
	}

	// 2. Transient ErrReleaseFailed gates ALL non-hold writes (click, text, hotkey, Undo)
	// and bounded exponential backoff retry clears ledgerDegraded after recovery.
	errReleaseFailed := errors.New("transient os release failure")
	var failRemaining atomic.Int32
	failRemaining.Store(2) // initial ReleaseOwned fails + first retry fails; second retry succeeds.
	var relCalls atomic.Int32
	exec := &fakeExecutor{
		releaseKeyFn: func(string) error {
			relCalls.Add(1)
			if failRemaining.Add(-1) >= 0 {
				return errReleaseFailed
			}
			return nil
		},
	}
	brokerLedger := NewInputLedger("sess-a3-retry", 1, "")
	if err := brokerLedger.MarkKeyDown(1, "ControlLeft"); err != nil {
		t.Fatalf("MarkKeyDown: %v", err)
	}
	var nowMu sync.Mutex
	now := time.Now()
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-a3-retry",
		Ledger:          brokerLedger,
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: true,
		Executor:        exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		ApprovalSink: func(ApprovalPrompt) {},
		NowFn:        nowFn,
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	defer b.StopLedgerRetry()

	if err := b.AcquireWriteLease("rt-a3", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	timing := b.HandleTakeover(domain.RevokeHumanTakeover, "inject transient release failure")
	if !errors.Is(timing.CleanupErr, errReleaseFailed) {
		t.Fatalf("expected CleanupErr=errReleaseFailed, got %v", timing.CleanupErr)
	}
	if !b.ledgerDegraded.Load() {
		t.Fatal("expected ledgerDegraded=true after release failure")
	}

	// Non-hold click, text, hotkey, and UndoLastAction MUST ALL fail closed while degraded.
	if undoResp := b.UndoLastAction(context.Background()); undoResp.Status != "failed" {
		t.Fatalf("expected UndoLastAction to fail closed while degraded, got %+v", undoResp)
	}
	for _, tc := range []struct {
		id  string
		act domain.Action
	}{
		{"deg-click", domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}}},
		{"deg-text", domain.Action{Kind: domain.ActionText, Text: "hello"}},
		{"deg-hotkey", domain.Action{Kind: domain.ActionHotkey, Keys: []string{"ctrl", "c"}}},
	} {
		_, pErr := b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-a3-retry",
			Epoch:         b.CurrentEpoch(),
			PrincipalID:   "rt-a3",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      tc.id,
			ObservationID: "obs-" + tc.id,
			Action:        tc.act,
		})
		if !errors.Is(pErr, ErrLedgerDegraded) {
			t.Fatalf("expected ErrLedgerDegraded for %s, got %v", tc.id, pErr)
		}
	}

	// Wait for backoff retry (50ms -> 200ms) to recover and clear ledgerDegraded.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && b.ledgerDegraded.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if b.ledgerDegraded.Load() {
		t.Fatalf("expected backoff retry to clear ledgerDegraded (relCalls=%d)", relCalls.Load())
	}
	if brokerLedger.HasOwned() {
		t.Fatal("expected ledger cleared after retry recovery")
	}
	advanceNow(10 * time.Second)
	if _, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-a3-retry",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-a3",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "post-recover-click",
		ObservationID: "obs-post-recover",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 20, Y: 20}},
	}); err != nil {
		t.Fatalf("expected click to succeed after recovery, got %v", err)
	}

	// 3. Bumped generation during backoff sleep MUST NOT be released by stale retry snapshot,
	// and ledgerDegraded MUST stay true while the unconfirmed entry remains.
	var staleRelCalls atomic.Int32
	execStale := &fakeExecutor{
		releaseKeyFn: func(string) error {
			if staleRelCalls.Add(1) == 1 {
				return errReleaseFailed
			}
			return nil
		},
	}
	staleLedger := NewInputLedger("sess-a3-stale", 1, "")
	if err := staleLedger.MarkKeyDown(1, "AltLeft"); err != nil {
		t.Fatal(err)
	}
	bStale, err := NewSafetyBroker(Config{
		SessionID:       "sess-a3-stale",
		Ledger:          staleLedger,
		RelaxedApproval: true,
		Executor:        execStale,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, now), nil
		},
		NowFn: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	bStale.ledgerRetryBackoff = []time.Duration{40 * time.Millisecond, 60 * time.Millisecond}
	bStale.SetTakeoverMonitorHealthy(true)
	defer bStale.StopLedgerRetry()

	_ = bStale.HandleTakeover(domain.RevokeHumanTakeover, "fail release altleft gen1")
	if !bStale.ledgerDegraded.Load() {
		t.Fatal("expected bStale degraded")
	}
	// Bump AltLeft to gen2 during backoff sleep.
	g2, err := staleLedger.BeginKeyHold(bStale.CurrentEpoch(), "AltLeft")
	if err != nil {
		t.Fatal(err)
	}
	if err := staleLedger.ConfirmKeyHold(bStale.CurrentEpoch(), "AltLeft", g2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if staleRelCalls.Load() != 1 {
		t.Fatalf("stale retry must NOT physically release bumped-generation AltLeft (calls=%d want 1)", staleRelCalls.Load())
	}
	if !bStale.ledgerDegraded.Load() {
		t.Fatal("ledgerDegraded must remain true while AltLeft gen2 is still owned")
	}
}

func TestV0111Wave1AutoScopedLeaseReleasedOnTakeover(t *testing.T) {
	var nowUnix atomic.Int64
	nowUnix.Store(time.Now().UnixNano())
	nowFn := func() time.Time { return time.Unix(0, nowUnix.Load()) }

	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-a2-takeover",
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: false,
		Executor:        &fakeExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		ApprovalSink: func(ApprovalPrompt) {},
		NowFn:        nowFn,
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	defer b.StopLedgerRetry()

	mcp1 := ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP, InstanceGen: 1}
	mcp2 := ipc.VerifiedPrincipal{PrincipalID: "mcp-2", Role: domain.RoleMCP, InstanceGen: 2}

	obsFor := func(p ipc.VerifiedPrincipal) string {
		obs, oErr := b.Observe(context.Background(), p, ipc.BrokerObserveRequest{})
		if oErr != nil {
			t.Fatalf("Observe(%s): %v", p.PrincipalID, oErr)
		}
		return obs.ObservationID
	}

	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("auto acquire mcp1: %v", err)
	}
	res, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2-takeover",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "act-tk-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 300, Y: 300}, Summary: "needs approval"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected approval required, got res=%+v err=%v", res, err)
	}
	if owner := b.SnapshotWriteOwner(); owner != mcp1.PrincipalID {
		t.Fatalf("expected mcp1 holding lease during pending challenge, got %q", owner)
	}

	// Simulate physical human takeover clearing the pending challenge.
	_ = b.HandleTakeover(domain.RevokeHumanTakeover, "user grabbed mouse")
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released on HandleTakeover, got %q", owner)
	}

	// Advance past human quiet period; a second principal must acquire cleanly.
	nowUnix.Add(int64(10 * time.Second))
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, false); err != nil {
		t.Fatalf("expected mcp2 to acquire write lease after takeover release, got %v", err)
	}

	// Also verify disconnecting an unrelated instanceGen does NOT cancel the active instance's challenge.
	b.OnPrincipalInstanceDisconnect(mcp2.PrincipalID, mcp2.InstanceGen)
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("auto acquire mcp1 again: %v", err)
	}
	res2, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-a2-takeover",
		Epoch:         b.CurrentEpoch(),
		ObservationID: obsFor(mcp1),
		ActionID:      "act-tk-2",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 320, Y: 320}, Summary: "needs approval 2"},
	})
	if err != nil || !res2.ApprovalRequired {
		t.Fatalf("expected second approval required, got res=%+v err=%v", res2, err)
	}
	b.OnPrincipalInstanceDisconnect(mcp1.PrincipalID, mcp1.InstanceGen+99)
	if b.PendingChallengeCount() != 1 || b.SnapshotWriteOwner() != mcp1.PrincipalID {
		t.Fatalf("mismatched instanceGen disconnect must not clear active challenge/lease (pending=%d owner=%q)",
			b.PendingChallengeCount(), b.SnapshotWriteOwner())
	}
}

func TestWave5Batch1AutoScopedDirectDispatchAndIPCRelease(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }

	// (a) Auto-scoped acquire + low-risk direct ProposeVerified auto-releases without revoking epoch.
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-auto",
		RelaxedApproval: true,
		Executor:        &fakeExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		ApprovalSink: func(ApprovalPrompt) {},
		NowFn:        nowFn,
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	defer b.StopLedgerRetry()

	mcp1 := ipc.VerifiedPrincipal{PrincipalID: "mcp-w5-1", Role: domain.RoleMCP, InstanceGen: 1}
	mcp2 := ipc.VerifiedPrincipal{PrincipalID: "mcp-w5-2", Role: domain.RoleMCP, InstanceGen: 2}
	epoch0 := b.CurrentEpoch()

	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("auto acquire mcp1: %v", err)
	}
	obs1, err := b.Observe(context.Background(), mcp1, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	res, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-w5-auto",
		Epoch:         epoch0,
		ObservationID: obs1.ObservationID,
		ActionID:      "w5-direct-move-1",
		Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 100, Y: 100}},
	})
	if err != nil || res.ApprovalRequired || res.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected direct verified move, res=%+v err=%v", res, err)
	}
	if b.CurrentEpoch() != epoch0 {
		t.Fatalf("auto-scoped direct release must not bump epoch: got %d want %d", b.CurrentEpoch(), epoch0)
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released after direct dispatch, still held by %q", owner)
	}
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp2, true); err != nil {
		t.Fatalf("expected mcp2 to acquire immediately after direct dispatch, got %v", err)
	}
	b.ReleaseAutoScopedLeaseForPrincipal(mcp2, 0)
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected ReleaseAutoScopedLeaseForPrincipal(0) to release lease, got %q", owner)
	}

	// (a2) Early rejection right after lease check (duplicate ActionID) releases auto-scoped lease.
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, true); err != nil {
		t.Fatalf("re-acquire mcp1: %v", err)
	}
	if _, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-w5-auto",
		Epoch:         epoch0,
		ObservationID: obs1.ObservationID,
		ActionID:      "w5-direct-move-1", // duplicate
		Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 100, Y: 100}},
	}); !errors.Is(err, ErrDuplicateActionID) {
		t.Fatalf("expected ErrDuplicateActionID, got %v", err)
	}
	if owner := b.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released on duplicate ActionID rejection, got %q", owner)
	}

	// (b) Explicit lease stays held after direct dispatch.
	if _, err := b.AcquireWriteLeaseForPrincipalAutoScoped(mcp1, false); err != nil {
		t.Fatalf("explicit acquire mcp1: %v", err)
	}
	obs2, err := b.Observe(context.Background(), mcp1, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("Observe 2: %v", err)
	}
	res2, err := b.ProposeVerified(context.Background(), mcp1, domain.ActionProposal{
		SessionID:     "sess-w5-auto",
		Epoch:         epoch0,
		ObservationID: obs2.ObservationID,
		ActionID:      "w5-explicit-move-1",
		Action:        domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 120, Y: 120}},
	})
	if err != nil || res2.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected explicit direct move verified, res=%+v err=%v", res2, err)
	}
	if owner := b.SnapshotWriteOwner(); owner != mcp1.PrincipalID {
		t.Fatalf("explicit lease MUST stay held after direct dispatch, got %q", owner)
	}

	// (c) IPC MsgLeaseRelease{AutoScoped: true} releases auto-scoped lease without bumping epoch
	// and keeps post-action observation epoch valid.
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "w5.sock")
	if len(sockPath) > 90 {
		shortDir, mkErr := os.MkdirTemp("", "dv5-")
		if mkErr != nil {
			t.Fatalf("MkdirTemp: %v", mkErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockPath = filepath.Join(shortDir, "w5.sock")
	}
	peer := ipc.PeerIdentity{PID: 9991, BinaryPath: "/usr/local/bin/dive-mcp"}
	daemon, err := NewDaemon(DaemonConfig{
		SocketPath:    sockPath,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		ApprovalSink:  func(ApprovalPrompt) {},
		BrokerConfig: Config{
			SessionID:       "sess-w5-ipc",
			RelaxedApproval: true,
			Executor:        &fakeExecutor{},
			NowFn:           nowFn,
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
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
	sec1, err := daemon.Authenticator().RegisterPrincipal("w5-mcp-1", domain.RoleMCP, peer)
	if err != nil {
		t.Fatal(err)
	}
	cli1, err := ipc.Dial(ctx, sockPath, "w5-mcp-1", sec1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli1.Close() }()

	ipcEpoch0 := daemon.Broker().CurrentEpoch()
	var acq ipc.LeaseResponse
	if err := cli1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{AutoScoped: true}, &acq); err != nil {
		t.Fatalf("MsgLeaseAcquire auto: %v", err)
	}
	var rel ipc.LeaseResponse
	if err := cli1.Call(ctx, ipc.MsgLeaseRelease, ipc.LeaseReleaseRequest{AutoScoped: true, LeaseGen: acq.LeaseGen}, &rel); err != nil {
		t.Fatalf("MsgLeaseRelease auto: %v", err)
	}
	if rel.Acquired || rel.Epoch != ipcEpoch0 || daemon.Broker().CurrentEpoch() != ipcEpoch0 {
		t.Fatalf("auto MsgLeaseRelease must release without bumping epoch (got resp=%+v epoch=%d want=%d)",
			rel, daemon.Broker().CurrentEpoch(), ipcEpoch0)
	}
	var postObs ipc.BrokerObserveResponse
	if err := cli1.Call(ctx, ipc.MsgBrokerObserve, ipc.BrokerObserveRequest{}, &postObs); err != nil {
		t.Fatalf("post-release observe: %v", err)
	}
	if postObs.Epoch != ipcEpoch0 {
		t.Fatalf("expected post-release observation epoch %d, got %d", ipcEpoch0, postObs.Epoch)
	}
	// Explicit lease stays held if caller sends AutoScoped: true release.
	if err := cli1.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{AutoScoped: false}, &acq); err != nil {
		t.Fatalf("MsgLeaseAcquire explicit: %v", err)
	}
	if err := cli1.Call(ctx, ipc.MsgLeaseRelease, ipc.LeaseReleaseRequest{AutoScoped: true}, &rel); err != nil {
		t.Fatalf("MsgLeaseRelease auto over explicit: %v", err)
	}
	if !rel.Acquired || rel.Epoch != ipcEpoch0 {
		t.Fatalf("auto MsgLeaseRelease must NOT release explicit lease, got %+v", rel)
	}
	// Empty / null payload performs full explicit release and bumps epoch.
	if err := cli1.Call(ctx, ipc.MsgLeaseRelease, nil, &rel); err != nil {
		t.Fatalf("MsgLeaseRelease explicit nil: %v", err)
	}
	if rel.Acquired || daemon.Broker().CurrentEpoch() <= ipcEpoch0 {
		t.Fatalf("explicit MsgLeaseRelease must release and bump epoch, got %+v epoch=%d", rel, daemon.Broker().CurrentEpoch())
	}
}

func TestWave5Batch1LedgerPersistOnEmptySustainedAndConcurrentRetry(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }

	// (a) OS release succeeds, first persistLocked() fails -> next retry rewrites clean snapshot before clearing ledgerDegraded.
	dir := t.TempDir()
	snapDir := filepath.Join(dir, "snapdir")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(snapDir, "ledger.json")
	ledger := NewInputLedger("sess-w5-persist", 1, snapPath)
	if err := ledger.MarkKeyDown(1, "ShiftLeft"); err != nil {
		t.Fatalf("MarkKeyDown: %v", err)
	}
	// Direct ReleaseTargetsIfGeneration with empty targets must persist epoch & snapshot.
	if err := ledger.ReleaseTargetsIfGeneration(2, nil, nil, nil, nil); err != nil {
		t.Fatalf("ReleaseTargetsIfGeneration empty: %v", err)
	}
	snapEpoch, err := ReadSnapshot(snapPath)
	if err != nil || snapEpoch.Epoch != 2 || len(snapEpoch.OwnedKeys) != 1 {
		t.Fatalf("expected persisted epoch=2 snapshot on empty targets, got snap=%+v err=%v", snapEpoch, err)
	}
	// Block persistLocked by replacing snapshotPath with a directory.
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapPath, 0o700); err != nil {
		t.Fatal(err)
	}
	bPersist, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-persist",
		Ledger:          ledger,
		RelaxedApproval: true,
		Executor:        &fakeExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	bPersist.ledgerRetryBackoff = []time.Duration{20 * time.Millisecond}
	bPersist.ledgerSustainedRetryInterval = 25 * time.Millisecond
	bPersist.SetTakeoverMonitorHealthy(true)
	defer bPersist.StopLedgerRetry()

	timing := bPersist.HandleTakeover(domain.RevokeHumanTakeover, "persist fail after os release")
	if timing.CleanupErr == nil {
		t.Fatal("expected CleanupErr when persistLocked fails")
	}
	if ledger.HasOwned() {
		t.Fatal("expected OS release to have succeeded and removed in-memory hold")
	}
	if !bPersist.ledgerDegraded.Load() {
		t.Fatal("expected ledgerDegraded=true while persist is failing")
	}
	// Wait past fast backoff; must remain degraded while snapshotPath is still a directory.
	time.Sleep(80 * time.Millisecond)
	if !bPersist.ledgerDegraded.Load() {
		t.Fatal("ledgerDegraded must remain true while persistLocked continues failing")
	}
	// Restore snapshotPath to allow atomic file rewrite; sustained retry must rewrite clean snapshot and clear degraded.
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && bPersist.ledgerDegraded.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if bPersist.ledgerDegraded.Load() {
		t.Fatal("expected sustained retry to rewrite clean snapshot and clear ledgerDegraded")
	}
	cleanSnap, err := ReadSnapshot(snapPath)
	if err != nil || len(cleanSnap.OwnedKeys) != 0 || len(cleanSnap.OwnedButtons) != 0 {
		t.Fatalf("expected clean persisted empty snapshot, got snap=%+v err=%v", cleanSnap, err)
	}

	// (b) Sustained retry recovers after fast backoffs are exhausted.
	errRel := errors.New("persistent os release error")
	var failCalls atomic.Int32
	failCalls.Store(3) // initial + 2 fast backoffs fail; sustained retry succeeds!
	susLedger := NewInputLedger("sess-w5-sus", 1, "")
	if err := susLedger.MarkKeyDown(1, "ControlLeft"); err != nil {
		t.Fatal(err)
	}
	bSus, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-sus",
		Ledger:          susLedger,
		RelaxedApproval: true,
		Executor: &fakeExecutor{
			releaseKeyFn: func(string) error {
				if failCalls.Add(-1) >= 0 {
					return errRel
				}
				return nil
			},
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	bSus.ledgerRetryBackoff = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
	bSus.ledgerSustainedRetryInterval = 20 * time.Millisecond
	bSus.SetTakeoverMonitorHealthy(true)
	defer bSus.StopLedgerRetry()

	_ = bSus.HandleTakeover(domain.RevokeHumanTakeover, "exhaust fast backoffs")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && bSus.ledgerDegraded.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if bSus.ledgerDegraded.Load() || susLedger.HasOwned() {
		t.Fatalf("expected sustained retry to recover after fast backoffs exhausted (degraded=%v owned=%v)",
			bSus.ledgerDegraded.Load(), susLedger.HasOwned())
	}

	// (c) Concurrent markLedgerDegraded() right as previous retry clears still recovers.
	var retrigger atomic.Bool
	retrigger.Store(true)
	concLedger := NewInputLedger("sess-w5-conc", 1, "")
	if err := concLedger.MarkKeyDown(1, "MetaLeft"); err != nil {
		t.Fatal(err)
	}
	bConc, err := NewSafetyBroker(Config{
		SessionID:       "sess-w5-conc",
		Ledger:          concLedger,
		RelaxedApproval: true,
		Executor: &fakeExecutor{
			releaseKeyFn: func(string) error {
				if retrigger.CompareAndSwap(true, false) {
					return errRel
				}
				return nil
			},
		},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return makeWave1TestObs(p.SessionID, p.Epoch, p.ObservationID, nowFn()), nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	bConc.ledgerRetryBackoff = []time.Duration{10 * time.Millisecond}
	bConc.ledgerSustainedRetryInterval = 15 * time.Millisecond
	bConc.SetTakeoverMonitorHealthy(true)
	defer bConc.StopLedgerRetry()

	bConc.markLedgerDegraded()
	// Simulate concurrent markLedgerDegraded right around clear/exit.
	go func() {
		time.Sleep(12 * time.Millisecond)
		bConc.markLedgerDegraded()
	}()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (bConc.ledgerDegraded.Load() || concLedger.HasOwned()) {
		time.Sleep(10 * time.Millisecond)
	}
	if bConc.ledgerDegraded.Load() || concLedger.HasOwned() {
		t.Fatalf("expected concurrent markLedgerDegraded to recover (degraded=%v owned=%v)",
			bConc.ledgerDegraded.Load(), concLedger.HasOwned())
	}
}
