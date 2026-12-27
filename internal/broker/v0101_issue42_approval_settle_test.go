package broker

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func makeTestFrameRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func encodeTestFrameJPEG(t *testing.T, img *image.RGBA) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestV0101Issue42PostApprovalFadeResampleAndTargetChangedBadge(t *testing.T) {
	stableCol := color.RGBA{R: 32, G: 112, B: 204, A: 255}
	fadedCol := color.RGBA{R: 220, G: 220, B: 220, A: 255}
	stableFrame := makeTestFrameRGBA(640, 480, stableCol)
	fadedFrame := makeTestFrameRGBA(640, 480, fadedCol)
	stableJPEG := encodeTestFrameJPEG(t, stableFrame)

	obs := v051ValidObs("sess-42", 0)
	obs.ActiveWindow.Bounds = domain.Rect{X: 0, Y: 0, Width: 640, Height: 480}
	obs.EncodedJPEG = stableJPEG

	var (
		promptMu   sync.Mutex
		lastPrompt ApprovalPrompt
		sampleIdx  atomic.Int32
		alwaysFade atomic.Bool
		onSample   func()
	)
	exec := &hookExecutor{}
	b, err := NewSafetyBroker(Config{
		SessionID:              "sess-42",
		Executor:               exec,
		PreDispatchSettleDelay: 15 * time.Millisecond,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			o := obs
			o.Epoch = p.Epoch
			o.CapturedAt = time.Now()
			return o, nil
		},
		ObserverFn: func(_ context.Context, _ bool, _ int) (domain.ObservationSnapshot, error) {
			o := obs
			o.Epoch = 1
			o.CapturedAt = time.Now()
			return o, nil
		},
		PatchSampler: func(_ context.Context, _ domain.ActionProposal) (*image.RGBA, error) {
			if onSample != nil {
				onSample()
			}
			n := sampleIdx.Add(1)
			if alwaysFade.Load() {
				if n == 1 {
					return stableFrame, nil
				}
				return fadedFrame, nil
			}
			// Sample 1 is the proposal baseline frame; samples 2-3 simulate 2 fading compositor
			// window-close frames, and sample 4 restores the clear stable target frame.
			if n == 2 || n == 3 {
				return fadedFrame, nil
			}
			return stableFrame, nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			promptMu.Lock()
			lastPrompt = p
			promptMu.Unlock()
		},
		Quiet: NewQuietPeriodGuard(QuietPeriodConfig{}),
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	rt := ipc.VerifiedPrincipal{PrincipalID: "mcp-42", Role: domain.RoleMCP, InstanceGen: 1}
	approver := ipc.VerifiedPrincipal{PrincipalID: "approval-42", Role: domain.RoleApproval, InstanceGen: 1}
	if err := b.AcquireWriteLeaseForPrincipal(rt); err != nil {
		t.Fatalf("AcquireWriteLeaseForPrincipal: %v", err)
	}

	// 1. Transient compositor fade (frames 1-2 drifted, frame 3 restored) -> succeeds!
	ob1, err := b.Observe(context.Background(), rt, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("Observe #1: %v", err)
	}
	prop1 := v051Proposal(b.CurrentEpoch(), "act-fade-ok", domain.Action{
		Kind:           domain.ActionClick,
		TargetPoint:    domain.Point{X: 320, Y: 240},
		TargetWindowID: obs.ActiveWindow.WindowID,
		Summary:        "Delete draft", // L3 forces isolated approval
	})
	prop1.SessionID = "sess-42"
	prop1.ObservationID = ob1.ObservationID
	prop1.PrincipalID = rt.PrincipalID
	prop1.PrincipalRole = rt.Role
	res1, err := b.ProposeVerified(context.Background(), rt, prop1)
	if err != nil || !res1.ApprovalRequired {
		t.Fatalf("ProposeVerified #1: res=%+v err=%v", res1, err)
	}
	promptMu.Lock()
	p1 := lastPrompt
	promptMu.Unlock()
	appRes1, err := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:    p1.ChallengeID,
		ChallengeNonce: p1.ChallengeNonce,
		Epoch:          p1.Epoch,
		Approved:       true,
		Origin:         OriginPhysicalPointer,
	})
	if err != nil || appRes1.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected fade resample approval click to succeed, got res=%+v err=%v", appRes1, err)
	}
	if got := sampleIdx.Load(); got != 4 {
		t.Fatalf("expected 4 patch samples (1 baseline + 2 faded + 1 clear), got %d", got)
	}

	// 2. Persistent target drift across all 5 samples -> fail-closed with "Target changed" badge & queryable reason!
	alwaysFade.Store(true)
	sampleIdx.Store(0)
	ob2, err := b.Observe(context.Background(), rt, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("Observe #2: %v", err)
	}
	prop2 := v051Proposal(b.CurrentEpoch(), "act-fade-fail", domain.Action{
		Kind:           domain.ActionClick,
		TargetPoint:    domain.Point{X: 320, Y: 240},
		TargetWindowID: obs.ActiveWindow.WindowID,
		Summary:        "Delete draft",
	})
	prop2.SessionID = "sess-42"
	prop2.ObservationID = ob2.ObservationID
	prop2.PrincipalID = rt.PrincipalID
	prop2.PrincipalRole = rt.Role
	res2, err := b.ProposeVerified(context.Background(), rt, prop2)
	if err != nil || !res2.ApprovalRequired {
		t.Fatalf("ProposeVerified #2: res=%+v err=%v", res2, err)
	}
	promptMu.Lock()
	p2 := lastPrompt
	promptMu.Unlock()
	appRes2, err := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:    p2.ChallengeID,
		ChallengeNonce: p2.ChallengeNonce,
		Epoch:          p2.Epoch,
		Approved:       true,
		Origin:         OriginPhysicalPointer,
	})
	if !errors.Is(err, ErrTargetVerification) || appRes2.Outcome != domain.OutcomeRejected {
		t.Fatalf("expected persistent drift rejected with ErrTargetVerification, got res=%+v err=%v", appRes2, err)
	}
	if got := sampleIdx.Load(); got != postApprovalPatchMaxAttempts+1 {
		t.Fatalf("expected 1 baseline + %d bounded patch attempts, got %d", postApprovalPatchMaxAttempts, got)
	}
	av := b.LastActionVisual()
	if av == nil || av.Phase != "denied" || av.BadgeText != postApprovalVerifyFailedBadge {
		t.Fatalf("expected ActionVisual denied with badge %q, got %+v", postApprovalVerifyFailedBadge, av)
	}
	ar, err := b.QueryActionResult(rt, "act-fade-fail")
	if err != nil {
		t.Fatalf("QueryActionResult: %v", err)
	}
	if ar.State != "finished" || ar.Outcome != domain.OutcomeRejected || !strings.Contains(ar.Reason, "local target patch") {
		t.Fatalf("unexpected QueryActionResult: %+v", ar)
	}

	// 3. Human direct rejection keeps "Not approved" badge.
	ob3, err := b.Observe(context.Background(), rt, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatalf("Observe #3: %v", err)
	}
	prop3 := v051Proposal(b.CurrentEpoch(), "act-user-deny", domain.Action{
		Kind:           domain.ActionClick,
		TargetPoint:    domain.Point{X: 320, Y: 240},
		TargetWindowID: obs.ActiveWindow.WindowID,
		Summary:        "Delete draft",
	})
	prop3.SessionID = "sess-42"
	prop3.ObservationID = ob3.ObservationID
	prop3.PrincipalID = rt.PrincipalID
	prop3.PrincipalRole = rt.Role
	res3, err := b.ProposeVerified(context.Background(), rt, prop3)
	if err != nil || !res3.ApprovalRequired {
		t.Fatalf("ProposeVerified #3: res=%+v err=%v", res3, err)
	}
	promptMu.Lock()
	p3 := lastPrompt
	promptMu.Unlock()
	if _, err := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:    p3.ChallengeID,
		ChallengeNonce: p3.ChallengeNonce,
		Epoch:          p3.Epoch,
		Approved:       false,
		Origin:         OriginPhysicalPointer,
	}); err != nil {
		t.Fatalf("SubmitApproval deny: %v", err)
	}
	av3 := b.LastActionVisual()
	if av3 == nil || av3.Phase != "denied" || av3.BadgeText != "Not approved" {
		t.Fatalf("expected user rejection badge 'Not approved', got %+v", av3)
	}
}
