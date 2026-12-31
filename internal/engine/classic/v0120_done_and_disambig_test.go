package classic

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0120UnresolvedSideEffectFailureAndDoneGate(t *testing.T) {
	t.Run("done_true_with_reflect_off_rejected_after_side_effect_failure_and_text_is_side_effect", func(t *testing.T) {
		if !isSideEffectActionKind(domain.ActionText) || !isSideEffectActionKind(domain.ActionRelease) {
			t.Fatal("ActionText and ActionRelease must be side-effect actions")
		}
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{{Outcome: domain.OutcomeRejected, Reason: "drift"}},
			errs:    []error{errors.New("local target patch drifted")},
		}
		call := 0
		planner := funcPlanner{fn: func(context.Context, PlanRequest) (PlanDecision, error) {
			call++
			if call == 1 {
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionText, Text: "secret-note", Summary: "type note"}}, nil
			}
			return PlanDecision{Done: true, Summary: "premature done"}, nil
		}}
		eng, err := NewEngine(Config{
			SessionID:            "s-v0120-off",
			ShareMode:            domain.ShareFollowActive,
			ConversationMode:     config.PlannerConversationSingleTurn,
			ReflectMode:          config.PlannerReflectOff,
			Observer:             &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}}},
			Proposer:             prop,
			Planner:              planner,
			MaxSteps:             6,
			UnchangedScreenLimit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), "t-off-fail", "type note", 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != RunPausedClarification {
			t.Fatalf("expected RunPausedClarification after exhausting done rejections with ReflectOff, got %s", res.Status)
		}
		if res.Checkpoint.UnresolvedSideEffectFailure == nil ||
			res.Checkpoint.UnresolvedSideEffectFailure.ActionKind != string(domain.ActionText) ||
			res.Checkpoint.UnresolvedSideEffectFailure.FailedAtStep != 1 {
			t.Fatalf("expected UnresolvedSideEffectFailure persisted in checkpoint, got %+v", res.Checkpoint.UnresolvedSideEffectFailure)
		}
		if strings.Contains(res.Checkpoint.UnresolvedSideEffectFailure.TargetFingerprint, "secret-note") {
			t.Fatalf("TargetFingerprint must not contain raw ActionText payload: %q", res.Checkpoint.UnresolvedSideEffectFailure.TargetFingerprint)
		}
	})

	t.Run("done_true_mixed_with_actions_is_rejected_before_dispatch", func(t *testing.T) {
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{{Outcome: domain.OutcomeRejected, Reason: "drift"}},
			errs:    []error{errors.New("local target patch drifted")},
		}
		call := 0
		planner := funcPlanner{fn: func(context.Context, PlanRequest) (PlanDecision, error) {
			call++
			if call == 1 {
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, Summary: "click save"}}, nil
			}
			return PlanDecision{
				Done:    true,
				Summary: "done plus action",
				Actions: []domain.Action{{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, Summary: "extra"}},
			}, nil
		}}
		eng, err := NewEngine(Config{
			SessionID:            "s-v0120-mixed",
			ShareMode:            domain.ShareFollowActive,
			ConversationMode:     config.PlannerConversationSingleTurn,
			ReflectMode:          config.PlannerReflectOff,
			Observer:             &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}}},
			Proposer:             prop,
			Planner:              planner,
			MaxSteps:             6,
			UnchangedScreenLimit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), "t-mixed", "save doc", 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != RunPausedClarification {
			t.Fatalf("expected RunPausedClarification when done:true is mixed with actions, got %s", res.Status)
		}
		if len(prop.actions) != 1 {
			t.Fatalf("mixed done:true actions must not bypass failure gate (dispatched=%d)", len(prop.actions))
		}
	})

	t.Run("unrelated_verified_scroll_does_not_clear_failure_but_same_target_retry_does", func(t *testing.T) {
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{
				{Outcome: domain.OutcomeRejected, Reason: "drift"},
				{Outcome: domain.OutcomeVerified}, // unrelated scroll
				{Outcome: domain.OutcomeVerified}, // unrelated far click
				{Outcome: domain.OutcomeVerified}, // same-target retry
			},
			errs: []error{
				errors.New("local target patch drifted"),
				nil,
				nil,
				nil,
			},
		}
		call := 0
		planner := funcPlanner{fn: func(context.Context, PlanRequest) (PlanDecision, error) {
			call++
			switch call {
			case 1:
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, Summary: "click save"}}, nil
			case 2:
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionScroll, DeltaY: -200, CoordinateLess: true, Summary: "scroll"}}, nil
			case 3:
				return PlanDecision{Done: true, Summary: "done after scroll"}, nil
			case 4:
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 500, Y: 500}, Summary: "click unrelated"}}, nil
			case 5:
				return PlanDecision{Done: true, Summary: "done after unrelated click"}, nil
			case 6:
				return PlanDecision{Action: &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 108, Y: 104}, Summary: "retry save"}}, nil
			default:
				return PlanDecision{Done: true, Summary: "completed after retry"}, nil
			}
		}}
		eng, err := NewEngine(Config{
			SessionID:            "s-v0120-fp",
			ShareMode:            domain.ShareFollowActive,
			ConversationMode:     config.PlannerConversationSingleTurn,
			ReflectMode:          config.PlannerReflectOff,
			Observer:             &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}}},
			Proposer:             prop,
			Planner:              planner,
			MaxSteps:             10,
			UnchangedScreenLimit: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), "t-fp", "save document", 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != RunCompleted || res.Summary != "completed after retry" {
			t.Fatalf("expected completion only after same-target retry, got status=%s summary=%q detail=%q", res.Status, res.Summary, res.Detail)
		}
		if res.Checkpoint.DoneRejections != 2 {
			t.Fatalf("expected 2 done rejections (after scroll and unrelated click), got %d", res.Checkpoint.DoneRejections)
		}
		if res.Checkpoint.UnresolvedSideEffectFailure != nil {
			t.Fatalf("expected UnresolvedSideEffectFailure cleared after verified retry, got %+v", res.Checkpoint.UnresolvedSideEffectFailure)
		}
	})

	t.Run("reflect_degraded_with_unresolved_failure_from_checkpoint_pauses_clarification_never_completed", func(t *testing.T) {
		// Verify legacy checkpoint without unresolved_side_effect_failure still loads cleanly.
		var legacy CheckpointState
		if err := json.Unmarshal([]byte(`{"task_id":"t-leg","prompt":"p","next_seq":1,"transcript":[],"safe_to_resume":true}`), &legacy); err != nil {
			t.Fatalf("legacy checkpoint unmarshal failed: %v", err)
		}
		if err := legacy.ValidateForResume(); err != nil {
			t.Fatalf("legacy checkpoint ValidateForResume failed: %v", err)
		}

		// Checkpoint WITH unresolved failure round-trips and blocks done even when reflector degrades.
		origCP := CheckpointState{
			SchemaVersion: CheckpointSchemaVersion,
			TaskID:        "t-res-fail",
			Prompt:        "delete draft",
			NextSeq:       2,
			SafeToResume:  true,
			Transcript: []StepTranscript{
				{Seq: 1, ActionID: "t-res-fail-s001", ActionKind: "click", Summary: "click delete", Outcome: "rejected", Verified: false},
			},
			UnresolvedSideEffectFailure: &UnresolvedSideEffectFailure{
				ActionKind:        "click",
				TargetFingerprint: "pt:win-1|100,100",
				Reason:            "visual drift",
				FailedAtStep:      1,
			},
		}
		rawCP, err := json.Marshal(origCP)
		if err != nil {
			t.Fatal(err)
		}
		var loadedCP CheckpointState
		if err := json.Unmarshal(rawCP, &loadedCP); err != nil {
			t.Fatal(err)
		}
		mp := &mockPrefixPlanner{}
		mp.onPlan = func(int, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
			return PlanDecision{Done: true, Summary: "done"}, PrefixCallMeta{Target: mp.TargetKey()}, nil
		}
		mp.onReflect = func(int, PrefixReflectRequest) (ReflectDecision, PrefixCallMeta, error) {
			return ReflectDecision{}, PrefixCallMeta{}, ErrReflectTimeout
		}
		eng, err := NewEngine(Config{
			SessionID:   "s-res-fail",
			ShareMode:   domain.ShareFollowActive,
			Observer:    &fakePrefixObserver{},
			Proposer:    &fakePrefixProposer{},
			Planner:     mp,
			ReflectMode: config.PlannerReflectSmart,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.ResumeFromCheckpoint(context.Background(), loadedCP, 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != RunPausedClarification {
			t.Fatalf("expected RunPausedClarification (NEVER RunCompleted) when unresolved failure + degraded reflect, got %s (%s)", res.Status, res.Detail)
		}
	})
}

func TestV0120NeighborFingerprintDisambiguationAndProposalMetadata(t *testing.T) {
	t.Run("duplicate_preview_rows_refuse_blind_match_and_track_shifted_row_by_fingerprint", func(t *testing.T) {
		beforeElems := []grounding.Element{
			{Role: "AXStaticText", Name: "Invoice A", Bounds: domain.Rect{X: 10, Y: 100, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 100, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 100, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXStaticText", Name: "Invoice B", Bounds: domain.Rect{X: 10, Y: 130, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 130, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 130, Width: 80, Height: 24}, Enabled: true},
		}
		origPreviewA := beforeElems[1]
		fpA := computeNeighborFingerprint(beforeElems, 1)
		fpB := computeNeighborFingerprint(beforeElems, 4)
		if fpA == "" || fpB == "" || fpA == fpB {
			t.Fatalf("expected distinct non-empty fingerprints for duplicate Preview buttons, fpA=%q fpB=%q", fpA, fpB)
		}

		// Insert a brand-new Invoice 0 row above Invoice A, shifting Invoice A down by 16px (within 20px drift).
		afterInsert := []grounding.Element{
			{Role: "AXStaticText", Name: "Invoice 0", Bounds: domain.Rect{X: 10, Y: 84, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 84, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 84, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXStaticText", Name: "Invoice A", Bounds: domain.Rect{X: 10, Y: 116, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 116, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 116, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXStaticText", Name: "Invoice B", Bounds: domain.Rect{X: 10, Y: 146, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 146, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 146, Width: 80, Height: 24}, Enabled: true},
		}

		// Missing NeighborFingerprint MUST refuse blind click.
		if _, _, ok := findFreshMatchingAXElement(afterInsert, origPreviewA, "", maxBatchAXDriftPx); ok {
			t.Fatal("duplicate (Role, Name) without NeighborFingerprint MUST refuse match")
		}
		// Unknown NeighborFingerprint (0 matches) MUST refuse click.
		if _, _, ok := findFreshMatchingAXElement(afterInsert, origPreviewA, "0000000000000000", maxBatchAXDriftPx); ok {
			t.Fatal("unmatched NeighborFingerprint MUST refuse match")
		}
		// Duplicate NeighborFingerprint (>1 matches) MUST refuse click.
		dupFPList := append(append([]grounding.Element(nil), afterInsert...), afterInsert[3:6]...)
		if _, _, ok := findFreshMatchingAXElement(dupFPList, origPreviewA, fpA, maxBatchAXDriftPx); ok {
			t.Fatal("multiple matching NeighborFingerprints MUST refuse match")
		}
		// Matching NeighborFingerprint resolves strictly to shifted Invoice A Preview!
		matched, idx, ok := findFreshMatchingAXElement(afterInsert, origPreviewA, fpA, maxBatchAXDriftPx)
		if !ok || idx != 4 || matched.Bounds.Y != 116 {
			t.Fatalf("expected shifted Invoice A Preview (idx=4, Y=116), got ok=%v idx=%d el=%+v", ok, idx, matched)
		}
		// Unique ID separates identical labels cleanly even without NeighborFingerprint.
		withIDs := []grounding.Element{
			{ID: "row-0", Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 98, Width: 80, Height: 24}, Enabled: true},
			{ID: "row-a", Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 112, Width: 80, Height: 24}, Enabled: true},
		}
		origWithID := origPreviewA
		origWithID.ID = "row-a"
		matchedID, idIdx, ok := findFreshMatchingAXElement(withIDs, origWithID, "", maxBatchAXDriftPx)
		if !ok || idIdx != 1 || matchedID.ID != "row-a" {
			t.Fatalf("expected unique ID match row-a, got ok=%v idx=%d el=%+v", ok, idIdx, matchedID)
		}
	})

	t.Run("pure_coordinate_click_inside_duplicate_ax_label_populates_proposal_metadata", func(t *testing.T) {
		axElems := []grounding.Element{
			{Role: "AXStaticText", Name: "Invoice A", Bounds: domain.Rect{X: 10, Y: 100, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 100, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 100, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXStaticText", Name: "Invoice B", Bounds: domain.Rect{X: 10, Y: 130, Width: 100, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Preview", Bounds: domain.Rect{X: 120, Y: 130, Width: 80, Height: 24}, Enabled: true},
			{Role: "AXButton", Name: "Delete", Bounds: domain.Rect{X: 210, Y: 130, Width: 80, Height: 24}, Enabled: true},
		}
		wantFP := computeNeighborFingerprint(axElems, 4)

		var captured domain.ActionProposal
		prop := captureProposalProposer{onPropose: func(p domain.ActionProposal) domain.ActionResult {
			captured = p
			return domain.ActionResult{Outcome: domain.OutcomeVerified}
		}}
		call := 0
		planner := funcPlanner{fn: func(context.Context, PlanRequest) (PlanDecision, error) {
			call++
			if call == 1 {
				return PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 150, Y: 140}, // Inside Invoice B Preview (no element_id!)
						Summary:     "click",
					},
				}, nil
			}
			return PlanDecision{Done: true, Summary: "done"}, nil
		}}
		eng, err := NewEngine(Config{
			SessionID:        "s-v0120-prop-meta",
			ShareMode:        domain.ShareFollowActive,
			ConversationMode: config.PlannerConversationSingleTurn,
			ReflectMode:      config.PlannerReflectOff,
			Observer:         &v078Obs{frames: [][]byte{{1}, {2}, {3}}},
			Proposer:         prop,
			Planner:          planner,
			AXSnapshotFn: func(context.Context, int) ([]grounding.Element, bool) {
				return axElems, false
			},
			MaxSteps: 4,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), "t-meta", "click invoice b preview", 1)
		if err != nil || res.Status != RunCompleted {
			t.Fatalf("unexpected run result: %+v err=%v", res, err)
		}
		if captured.TargetRole != "AXButton" || captured.TargetName != "Preview" || captured.NeighborFingerprint != wantFP {
			t.Fatalf("expected proposal metadata populated for duplicate pure-coord click (want fp=%q), got role=%q name=%q fp=%q",
				wantFP, captured.TargetRole, captured.TargetName, captured.NeighborFingerprint)
		}
	})
}

type captureProposalProposer struct {
	onPropose func(domain.ActionProposal) domain.ActionResult
}

func (c captureProposalProposer) Propose(_ context.Context, p domain.ActionProposal) (domain.ActionResult, error) {
	return c.onPropose(p), nil
}
