package classic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
)

func d3MakeJPEG(t *testing.T, w, h int, fill color.RGBA, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

type d3SeqObserver struct {
	snaps []domain.ObservationSnapshot
	idx   int
}

func (o *d3SeqObserver) Displays(_ context.Context) ([]domain.DisplayInfo, error) {
	return nil, nil
}

func (o *d3SeqObserver) ActiveWindow(_ context.Context, _ int) (domain.WindowIdentity, error) {
	if len(o.snaps) == 0 {
		return domain.WindowIdentity{}, nil
	}
	i := o.idx
	if i >= len(o.snaps) {
		i = len(o.snaps) - 1
	}
	return o.snaps[i].ActiveWindow, nil
}

func (o *d3SeqObserver) Capture(_ context.Context, _ ports.CaptureRequest) (domain.ObservationSnapshot, error) {
	if len(o.snaps) == 0 {
		return domain.ObservationSnapshot{}, errors.New("no snaps")
	}
	i := o.idx
	if i >= len(o.snaps) {
		i = len(o.snaps) - 1
	} else {
		o.idx++
	}
	return o.snaps[i], nil
}

type d3RecordingProposer struct {
	dispatched []domain.ActionProposal
	outcomes   []domain.Outcome
}

func (p *d3RecordingProposer) Propose(_ context.Context, prop domain.ActionProposal) (domain.ActionResult, error) {
	p.dispatched = append(p.dispatched, prop)
	out := domain.OutcomeSubmitted
	if idx := len(p.dispatched) - 1; idx < len(p.outcomes) {
		out = p.outcomes[idx]
	}
	return domain.ActionResult{
		ActionID: prop.ActionID,
		Epoch:    prop.Epoch,
		Outcome:  out,
	}, nil
}

type d3PlanFunc struct {
	fn func(req PlanRequest) (PlanDecision, error)
}

func (p *d3PlanFunc) Name() string { return "d3_plan_func" }
func (p *d3PlanFunc) Plan(_ context.Context, req PlanRequest) (PlanDecision, error) {
	return p.fn(req)
}

func d3Obs(id, winID string, targetRev uint64, jpegBytes []byte) domain.ObservationSnapshot {
	return domain.ObservationSnapshot{
		ObservationID:  id,
		EncodedJPEG:    jpegBytes,
		TargetRevision: targetRev,
		ActiveWindow: domain.WindowIdentity{
			WindowID:             winID,
			PID:                  42,
			ProcessStartUnixNano: 1000,
			AppID:                "com.example.Editor",
			Title:                "Editor",
			Integrity:            domain.IntegrityMedium,
			Bounds:               domain.Rect{X: 0, Y: 0, Width: 320, Height: 240},
		},
	}
}

func TestV0111D3ActionTextAntiRepeatBlocksRetryAndAllowsRevisionOrWindowAdvance(t *testing.T) {
	frameA := d3MakeJPEG(t, 120, 80, color.RGBA{R: 220, G: 220, B: 230, A: 255}, 85)
	frameB := d3MakeJPEG(t, 120, 80, color.RGBA{R: 30, G: 110, B: 220, A: 255}, 85)
	const secretTypedText = "super-sensitive-typed-token-98765"

	// 1. Identical ActionText retry in same window + same TargetRevision is blocked before Proposer dispatch,
	// raw typed text is NOT leaked into Checkpoint/Detail/Advisory, and checkpoint passes ValidateForResume.
	var seenAdvisories []string
	obs1 := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("o1", "win-1", 10, frameA),
		d3Obs("o2", "win-1", 10, frameA),
		d3Obs("o3", "win-1", 10, frameA),
		d3Obs("o4", "win-1", 10, frameA),
	}}
	prop1 := &d3RecordingProposer{}
	plan1 := &d3PlanFunc{fn: func(req PlanRequest) (PlanDecision, error) {
		seenAdvisories = append(seenAdvisories, req.AdvisoryHint)
		act := domain.Action{
			Kind:        domain.ActionText,
			TargetPoint: domain.Point{X: 80, Y: 40},
			Text:        secretTypedText,
			BaseRisk:    domain.RiskL1LowImpact,
		}
		return PlanDecision{Action: &act, Summary: "type input"}, nil
	}}
	eng1, err := NewEngine(Config{
		SessionID:            "s-d3-block",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             6,
		UnchangedScreenLimit: 3,
		Observer:             obs1,
		Proposer:             prop1,
		Planner:              plan1,
		PostVerifierEx: func(_ context.Context, _, after domain.ObservationSnapshot, act domain.Action) PostVerifyResult {
			return PostVerifyResult{
				OK:             true,
				SoftUnchanged:  true,
				Detail:         "text input produced no confirmed focus, value, or local pixel change",
				LatestSnapshot: &after,
			}
		},
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	res1, err := eng1.Run(context.Background(), "t-d3-1", "enter text", 1)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res1.Status != RunPausedUnchangedScreen {
		t.Fatalf("expected RunPausedUnchangedScreen, got status=%s detail=%q", res1.Status, res1.Detail)
	}
	if len(prop1.dispatched) != 1 {
		t.Fatalf("repeated identical ActionText in same window+TargetRevision MUST be blocked before dispatch, got %d dispatches", len(prop1.dispatched))
	}
	if len(seenAdvisories) < 2 || !strings.Contains(seenAdvisories[1], "click/focus") || !strings.Contains(seenAdvisories[1], "progress_unconfirmed") {
		t.Fatalf("expected re-observe advisory instructing click/focus and progress_unconfirmed, got %#v", seenAdvisories)
	}
	if strings.Contains(res1.Detail, secretTypedText) ||
		strings.Contains(res1.Checkpoint.LastUnchangedActionKey, secretTypedText) ||
		strings.Contains(res1.Checkpoint.AntiRepeatAdvisory, secretTypedText) {
		t.Fatalf("raw typed text MUST NEVER leak into Detail or Checkpoint: detail=%q key=%q adv=%q",
			res1.Detail, res1.Checkpoint.LastUnchangedActionKey, res1.Checkpoint.AntiRepeatAdvisory)
	}
	if len(res1.Transcript) != 1 || res1.Transcript[0].Outcome != outcomeSubmittedSoftUnchanged || res1.Transcript[0].Verified {
		t.Fatalf("unexpected transcript: %+v", res1.Transcript)
	}
	if !strings.Contains(res1.Transcript[0].Summary, "progress_unconfirmed") {
		t.Fatalf("expected progress_unconfirmed surfaced in transcript summary, got %q", res1.Transcript[0].Summary)
	}
	if err := res1.Checkpoint.ValidateForResume(); err != nil {
		t.Fatalf("soft-unchanged ActionText checkpoint must pass ValidateForResume, got %v", err)
	}

	// ValidateForResume still fails closed on forged text/click checkpoints.
	forgedTextSubmitted := res1.Checkpoint
	forgedTextSubmitted.Transcript = []StepTranscript{{Seq: 1, ActionID: "t1-s001", ActionKind: "text", Outcome: "submitted", Verified: false}}
	if !errors.Is(forgedTextSubmitted.ValidateForResume(), ErrCheckpointAmbiguousPending) {
		t.Fatal("unverified Outcome=submitted ActionText MUST fail closed")
	}
	forgedTextVerified := res1.Checkpoint
	forgedTextVerified.Transcript = []StepTranscript{{Seq: 1, ActionID: "t1-s001", ActionKind: "text", Outcome: outcomeSubmittedSoftUnchanged, Verified: true}}
	if !errors.Is(forgedTextVerified.ValidateForResume(), ErrCheckpointAmbiguousPending) {
		t.Fatal("submitted_soft_unchanged ActionText with Verified=true MUST fail closed")
	}
	forgedClickSoft := res1.Checkpoint
	forgedClickSoft.Transcript = []StepTranscript{{Seq: 1, ActionID: "t1-s001", ActionKind: "click", Outcome: outcomeSubmittedSoftUnchanged, Verified: false}}
	if !errors.Is(forgedClickSoft.ValidateForResume(), ErrCheckpointAmbiguousPending) {
		t.Fatal("submitted_soft_unchanged ActionClick MUST fail closed")
	}

	// 2. Advancing TargetRevision allows dispatching the same ActionText again.
	obsRev := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("r1", "win-1", 10, frameA),
		d3Obs("r2", "win-1", 10, frameA),
		d3Obs("r3", "win-1", 11, frameA),
		d3Obs("r4", "win-1", 11, frameB),
	}}
	propRev := &d3RecordingProposer{}
	turnRev := 0
	planRev := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
		turnRev++
		if turnRev <= 2 {
			act := domain.Action{Kind: domain.ActionText, TargetPoint: domain.Point{X: 80, Y: 40}, Text: "hello", BaseRisk: domain.RiskL1LowImpact}
			return PlanDecision{Action: &act, Summary: "type"}, nil
		}
		return PlanDecision{Done: true, Summary: "done"}, nil
	}}
	engRev, err := NewEngine(Config{
		SessionID:            "s-d3-rev",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             6,
		UnchangedScreenLimit: 3,
		Observer:             obsRev,
		Proposer:             propRev,
		Planner:              planRev,
		PostVerifierEx: func(_ context.Context, before, after domain.ObservationSnapshot, _ domain.Action) PostVerifyResult {
			if len(propRev.dispatched) == 1 {
				return PostVerifyResult{OK: true, SoftUnchanged: true, Detail: "text input produced no confirmed focus, value, or local pixel change", LatestSnapshot: &after}
			}
			return PostVerifyResult{OK: true, SoftUnchanged: false, Detail: "confirmed", LatestSnapshot: &after}
		},
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine rev: %v", err)
	}
	resRev, err := engRev.Run(context.Background(), "t-d3-rev", "enter hello", 1)
	if err != nil {
		t.Fatalf("Run rev: %v", err)
	}
	if len(propRev.dispatched) != 2 || propRev.dispatched[0].ActionID == propRev.dispatched[1].ActionID {
		t.Fatalf("expected advancing TargetRevision to allow 2nd ActionText dispatch with new action_id, got %+v (status=%s detail=%q)", propRev.dispatched, resRev.Status, resRev.Detail)
	}

	// 3. Changing WindowID allows dispatching the same ActionText again.
	obsWin := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("w1", "win-1", 10, frameA),
		d3Obs("w2", "win-1", 10, frameA),
		d3Obs("w3", "win-2", 10, frameA),
		d3Obs("w4", "win-2", 10, frameB),
	}}
	propWin := &d3RecordingProposer{}
	turnWin := 0
	planWin := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
		turnWin++
		if turnWin <= 2 {
			act := domain.Action{Kind: domain.ActionText, TargetPoint: domain.Point{X: 80, Y: 40}, Text: "hello", BaseRisk: domain.RiskL1LowImpact}
			return PlanDecision{Action: &act, Summary: "type"}, nil
		}
		return PlanDecision{Done: true, Summary: "done"}, nil
	}}
	engWin, err := NewEngine(Config{
		SessionID:            "s-d3-win",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             6,
		UnchangedScreenLimit: 3,
		Observer:             obsWin,
		Proposer:             propWin,
		Planner:              planWin,
		PostVerifierEx: func(_ context.Context, _, after domain.ObservationSnapshot, _ domain.Action) PostVerifyResult {
			if len(propWin.dispatched) == 1 {
				return PostVerifyResult{OK: true, SoftUnchanged: true, Detail: "text input produced no confirmed focus, value, or local pixel change", LatestSnapshot: &after}
			}
			return PostVerifyResult{OK: true, SoftUnchanged: false, Detail: "confirmed", LatestSnapshot: &after}
		},
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine win: %v", err)
	}
	resWin, err := engWin.Run(context.Background(), "t-d3-win", "enter hello", 1)
	if err != nil {
		t.Fatalf("Run win: %v", err)
	}
	if len(propWin.dispatched) != 2 || propWin.dispatched[0].ActionID == propWin.dispatched[1].ActionID {
		t.Fatalf("expected changing WindowID to allow 2nd ActionText dispatch with new action_id, got %+v (status=%s detail=%q)", propWin.dispatched, resWin.Status, resWin.Detail)
	}

	// 4. Verified progress (click changing screen) clears guard even in same WindowID and TargetRevision.
	obsClick := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("c1", "win-1", 10, frameA),
		d3Obs("c2", "win-1", 10, frameA),
		d3Obs("c3", "win-1", 10, frameA),
		d3Obs("c4", "win-1", 10, frameB),
		d3Obs("c5", "win-1", 10, frameB),
		d3Obs("c6", "win-1", 10, frameA),
	}}
	propClick := &d3RecordingProposer{}
	turnClick := 0
	planClick := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
		turnClick++
		switch turnClick {
		case 1:
			act := domain.Action{Kind: domain.ActionText, TargetPoint: domain.Point{X: 80, Y: 40}, Text: "hello", BaseRisk: domain.RiskL1LowImpact}
			return PlanDecision{Action: &act, Summary: "type 1"}, nil
		case 2:
			act := domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 80, Y: 40}, BaseRisk: domain.RiskL1LowImpact}
			return PlanDecision{Action: &act, Summary: "focus input"}, nil
		case 3:
			act := domain.Action{Kind: domain.ActionText, TargetPoint: domain.Point{X: 80, Y: 40}, Text: "hello", BaseRisk: domain.RiskL1LowImpact}
			return PlanDecision{Action: &act, Summary: "type 2"}, nil
		default:
			return PlanDecision{Done: true, Summary: "done"}, nil
		}
	}}
	engClick, err := NewEngine(Config{
		SessionID:            "s-d3-click-clear",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             6,
		UnchangedScreenLimit: 3,
		Observer:             obsClick,
		Proposer:             propClick,
		Planner:              planClick,
		PostVerifierEx: func(_ context.Context, _, after domain.ObservationSnapshot, act domain.Action) PostVerifyResult {
			if len(propClick.dispatched) == 1 && act.Kind == domain.ActionText {
				return PostVerifyResult{OK: true, SoftUnchanged: true, Detail: "text input produced no confirmed focus, value, or local pixel change", LatestSnapshot: &after}
			}
			return PostVerifyResult{OK: true, SoftUnchanged: false, Detail: "confirmed", LatestSnapshot: &after}
		},
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine click-clear: %v", err)
	}
	resClick, err := engClick.Run(context.Background(), "t-d3-click", "focus and type", 1)
	if err != nil {
		t.Fatalf("Run click-clear: %v", err)
	}
	if len(propClick.dispatched) != 3 || propClick.dispatched[2].Action.Kind != domain.ActionText {
		t.Fatalf("expected verified click progress to clear text guard and allow retry, got %+v (status=%s detail=%q)", propClick.dispatched, resClick.Status, resClick.Detail)
	}
}

type d3RecordingSteps struct {
	finalized []struct {
		actionID string
		outcome  domain.Outcome
		verified bool
	}
}

func (s *d3RecordingSteps) RecordPendingStep(_ context.Context, _ PendingStepIntent) error {
	return nil
}

func (s *d3RecordingSteps) FinalizeStep(_ context.Context, _, actionID string, outcome domain.Outcome, verified bool, _ float64) error {
	s.finalized = append(s.finalized, struct {
		actionID string
		outcome  domain.Outcome
		verified bool
	}{actionID: actionID, outcome: outcome, verified: verified})
	return nil
}

func TestV0111D3HighRiskAndIrreversibleActionTextSoftUnchangedFailsClosed(t *testing.T) {
	frameA := d3MakeJPEG(t, 120, 80, color.RGBA{R: 220, G: 220, B: 230, A: 255}, 85)
	const secretTypedText = "high-risk-secret-token-44321"

	cases := []struct {
		name         string
		baseRisk     domain.ActionRisk
		irreversible bool
		afterRev     uint64
		wantGuard    bool
	}{
		{
			name:         "RiskL3HighRisk_same_rev",
			baseRisk:     domain.RiskL3HighRisk,
			irreversible: false,
			afterRev:     10,
			wantGuard:    true,
		},
		{
			name:         "Irreversible_low_risk_same_rev",
			baseRisk:     domain.RiskL1LowImpact,
			irreversible: true,
			afterRev:     10,
			wantGuard:    true,
		},
		{
			name:         "RiskL3HighRisk_advanced_rev_clears_guard",
			baseRisk:     domain.RiskL3HighRisk,
			irreversible: false,
			afterRev:     11,
			wantGuard:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
				d3Obs("o1", "win-1", 10, frameA),
				d3Obs("o2", "win-1", tc.afterRev, frameA),
			}}
			prop := &d3RecordingProposer{}
			steps := &d3RecordingSteps{}
			plan := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
				act := domain.Action{
					Kind:         domain.ActionText,
					TargetPoint:  domain.Point{X: 80, Y: 40},
					Text:         secretTypedText,
					BaseRisk:     tc.baseRisk,
					Irreversible: tc.irreversible,
				}
				return PlanDecision{Action: &act, Summary: "type sensitive text"}, nil
			}}
			eng, err := NewEngine(Config{
				SessionID:            "s-d3-hr-" + tc.name,
				ShareMode:            domain.ShareFollowActive,
				MaxSteps:             4,
				UnchangedScreenLimit: 3,
				Observer:             obs,
				Proposer:             prop,
				Planner:              plan,
				Steps:                steps,
				PostVerifierEx: func(_ context.Context, _, after domain.ObservationSnapshot, _ domain.Action) PostVerifyResult {
					return PostVerifyResult{
						OK:             true,
						SoftUnchanged:  true,
						Detail:         "text input produced no confirmed focus, value, or local pixel change",
						LatestSnapshot: &after,
					}
				},
				InterStepSettleDelay: -1,
			})
			if err != nil {
				t.Fatalf("NewEngine: %v", err)
			}
			res, err := eng.Run(context.Background(), "t-d3-hr", "type sensitive", 1)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Status != RunPausedUnverified {
				t.Fatalf("expected RunPausedUnverified, got status=%s detail=%q", res.Status, res.Detail)
			}
			if len(prop.dispatched) != 1 {
				t.Fatalf("expected 1 dispatch, got %d", len(prop.dispatched))
			}
			if len(res.Transcript) != 1 || res.Transcript[0].Outcome != outcomeSubmittedSoftUnchanged || res.Transcript[0].Verified {
				t.Fatalf("expected single unverified submitted_soft_unchanged step, got %+v", res.Transcript)
			}
			if len(steps.finalized) != 1 || steps.finalized[0].outcome != domain.OutcomeSubmitted || steps.finalized[0].verified {
				t.Fatalf("expected FinalizeStep(OutcomeSubmitted, verified=false), got %+v", steps.finalized)
			}
			if len(eng.completedSteps) != 0 {
				t.Fatalf("recordVerifiedStep MUST NOT be called for high-risk/irreversible SoftUnchanged ActionText, got %+v", eng.completedSteps)
			}
			if res.Checkpoint.VerifiedMutatingSteps != 0 {
				t.Fatalf("expected VerifiedMutatingSteps=0, got %d", res.Checkpoint.VerifiedMutatingSteps)
			}
			if !res.Checkpoint.HasAmbiguousPending || res.Checkpoint.SafeToResume {
				t.Fatalf("expected fail-closed checkpoint (HasAmbiguousPending=true, SafeToResume=false), got %+v", res.Checkpoint)
			}
			if !errors.Is(res.Checkpoint.ValidateForResume(), ErrCheckpointAmbiguousPending) {
				t.Fatalf("expected ValidateForResume to reject ambiguous high-risk unconfirmed checkpoint, got %v", res.Checkpoint.ValidateForResume())
			}
			if !strings.Contains(res.Detail, "progress_unconfirmed") || !strings.Contains(res.Transcript[0].Summary, "progress_unconfirmed") {
				t.Fatalf("expected progress_unconfirmed in Detail and Summary, got detail=%q summary=%q", res.Detail, res.Transcript[0].Summary)
			}
			if tc.wantGuard {
				if !strings.HasPrefix(res.Checkpoint.LastUnconfirmedTextKey, "text-unconfirmed:") ||
					res.Checkpoint.LastUnconfirmedTextWindowID != "win-1" ||
					res.Checkpoint.LastUnconfirmedTextTargetRev != 10 {
					t.Fatalf("expected unconfirmed text guard recorded in checkpoint, got key=%q win=%q rev=%d",
						res.Checkpoint.LastUnconfirmedTextKey, res.Checkpoint.LastUnconfirmedTextWindowID, res.Checkpoint.LastUnconfirmedTextTargetRev)
				}
			} else {
				if res.Checkpoint.LastUnconfirmedTextKey != "" ||
					res.Checkpoint.LastUnconfirmedTextWindowID != "" ||
					res.Checkpoint.LastUnconfirmedTextTargetRev != 0 {
					t.Fatalf("expected unconfirmed text guard cleared when revision advanced, got key=%q win=%q rev=%d",
						res.Checkpoint.LastUnconfirmedTextKey, res.Checkpoint.LastUnconfirmedTextWindowID, res.Checkpoint.LastUnconfirmedTextTargetRev)
				}
			}
			rawJSON, err := json.Marshal(res.Checkpoint)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if strings.Contains(string(rawJSON), secretTypedText) || strings.Contains(res.Detail, secretTypedText) {
				t.Fatalf("raw typed text leaked into checkpoint JSON or detail")
			}
			if res.Checkpoint.ConsecutiveUnchanged != 1 || res.Checkpoint.SameActionUnchanged != 1 {
				t.Fatalf("expected consecutive=1 same=1, got %d/%d", res.Checkpoint.ConsecutiveUnchanged, res.Checkpoint.SameActionUnchanged)
			}
			if res.Checkpoint.NextSeq != 2 {
				t.Fatalf("expected NextSeq=2, got %d", res.Checkpoint.NextSeq)
			}
			// Verify transcript/guard fields stay internally valid if operator inspects & clears ambiguous flag.
			inspected := res.Checkpoint
			inspected.HasAmbiguousPending = false
			inspected.SafeToResume = true
			if err := inspected.ValidateForResume(); err != nil {
				t.Fatalf("inspected checkpoint must satisfy ValidateForResume invariants, got %v", err)
			}
		})
	}
}

func TestV0111D3ResumeFromCheckpointPreservesUnconfirmedTextGuard(t *testing.T) {
	frameA := d3MakeJPEG(t, 120, 80, color.RGBA{R: 220, G: 220, B: 230, A: 255}, 85)
	const secretTypedText = "resume-guard-secret-55123"

	obs1 := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("o1", "win-1", 10, frameA),
		d3Obs("o2", "win-1", 10, frameA),
	}}
	prop1 := &d3RecordingProposer{}
	plan1 := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
		act := domain.Action{
			Kind:        domain.ActionText,
			TargetPoint: domain.Point{X: 80, Y: 40},
			Text:        secretTypedText,
			BaseRisk:    domain.RiskL1LowImpact,
		}
		return PlanDecision{Action: &act, Summary: "type input"}, nil
	}}
	eng1, err := NewEngine(Config{
		SessionID:            "s-d3-resume-1",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             1,
		UnchangedScreenLimit: 3,
		Observer:             obs1,
		Proposer:             prop1,
		Planner:              plan1,
		PostVerifierEx: func(_ context.Context, _, after domain.ObservationSnapshot, _ domain.Action) PostVerifyResult {
			return PostVerifyResult{
				OK:             true,
				SoftUnchanged:  true,
				Detail:         "text input produced no confirmed focus, value, or local pixel change",
				LatestSnapshot: &after,
			}
		},
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine 1: %v", err)
	}
	res1, err := eng1.Run(context.Background(), "t-d3-resume", "enter text", 1)
	if err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	if res1.Status != RunPausedMaxSteps {
		t.Fatalf("expected RunPausedMaxSteps after MaxSteps=1, got status=%s detail=%q", res1.Status, res1.Detail)
	}
	if len(prop1.dispatched) != 1 {
		t.Fatalf("expected 1 dispatch in run 1, got %d", len(prop1.dispatched))
	}
	if !strings.HasPrefix(res1.Checkpoint.LastUnconfirmedTextKey, "text-unconfirmed:") {
		t.Fatalf("expected SHA-256 guard key in checkpoint, got %q", res1.Checkpoint.LastUnconfirmedTextKey)
	}

	rawJSON, err := json.Marshal(res1.Checkpoint)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(rawJSON), secretTypedText) {
		t.Fatalf("raw typed text MUST NOT appear in serialized checkpoint JSON: %s", string(rawJSON))
	}
	var cp2 CheckpointState
	if err := json.Unmarshal(rawJSON, &cp2); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if err := cp2.ValidateForResume(); err != nil {
		t.Fatalf("round-tripped checkpoint ValidateForResume failed: %v", err)
	}
	if cp2.LastUnconfirmedTextKey != res1.Checkpoint.LastUnconfirmedTextKey ||
		cp2.LastUnconfirmedTextWindowID != "win-1" ||
		cp2.LastUnconfirmedTextTargetRev != 10 {
		t.Fatalf("unconfirmed text guard fields did not round-trip: %+v", cp2)
	}

	// ValidateForResume must reject non-prefixed or non-SHA256 LastUnconfirmedTextKey values.
	for _, badKey := range []string{secretTypedText, "   ", "text-unconfirmed:short", "text-unconfirmed:" + strings.Repeat("z", 64)} {
		badCP := cp2
		badCP.LastUnconfirmedTextKey = badKey
		if err := badCP.ValidateForResume(); err == nil {
			t.Fatalf("expected ValidateForResume to reject invalid LastUnconfirmedTextKey %q", badKey)
		}
	}

	// Resume on same windowID + targetRev: retrying identical ActionText MUST be blocked before dispatch.
	obs2 := &d3SeqObserver{snaps: []domain.ObservationSnapshot{
		d3Obs("o3", "win-1", 10, frameA),
		d3Obs("o4", "win-1", 10, frameA),
		d3Obs("o5", "win-1", 10, frameA),
	}}
	prop2 := &d3RecordingProposer{}
	plan2 := &d3PlanFunc{fn: func(_ PlanRequest) (PlanDecision, error) {
		act := domain.Action{
			Kind:        domain.ActionText,
			TargetPoint: domain.Point{X: 80, Y: 40},
			Text:        secretTypedText,
			BaseRisk:    domain.RiskL1LowImpact,
		}
		return PlanDecision{Action: &act, Summary: "retry identical text"}, nil
	}}
	eng2, err := NewEngine(Config{
		SessionID:            "s-d3-resume-2",
		ShareMode:            domain.ShareFollowActive,
		MaxSteps:             4,
		UnchangedScreenLimit: 3,
		Observer:             obs2,
		Proposer:             prop2,
		Planner:              plan2,
		InterStepSettleDelay: -1,
	})
	if err != nil {
		t.Fatalf("NewEngine 2: %v", err)
	}
	res2, err := eng2.ResumeFromCheckpoint(context.Background(), cp2, 1)
	if err != nil {
		t.Fatalf("ResumeFromCheckpoint: %v", err)
	}
	if len(prop2.dispatched) != 0 {
		t.Fatalf("resumed identical ActionText on same window+TargetRevision MUST be blocked before dispatch, got %d dispatches", len(prop2.dispatched))
	}
	if res2.Status != RunPausedUnchangedScreen {
		t.Fatalf("expected RunPausedUnchangedScreen after blocked retries, got status=%s detail=%q", res2.Status, res2.Detail)
	}
	if res2.Checkpoint.LastUnconfirmedTextKey != cp2.LastUnconfirmedTextKey ||
		res2.Checkpoint.ConsecutiveUnchanged != 3 ||
		res2.Checkpoint.SameActionUnchanged != 3 {
		t.Fatalf("unexpected resumed checkpoint guard state: %+v", res2.Checkpoint)
	}
}
