package classic_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/classic"
)

func TestV0110QuietPeriodYieldReobservesAndInjectsOneTurnAdvisory(t *testing.T) {
	var (
		mu             sync.Mutex
		quietLeft      atomic.Int64
		stages         []string
		progressStages []string
		planAdvisories []string
		obsCount       atomic.Int32
	)
	quietLeft.Store(int64(75 * time.Millisecond))

	go func() {
		time.Sleep(45 * time.Millisecond)
		quietLeft.Store(0)
	}()

	obs := &fakeObserver{
		snap: func(call int) domain.ObservationSnapshot {
			obsCount.Add(1)
			// Verify observation only happens AFTER quiet period reached 0.
			if rem := time.Duration(quietLeft.Load()); rem > 0 {
				t.Errorf("observed during active quiet period (rem=%v, call=%d)", rem, call)
			}
			return cleanObs("obs-" + string(rune('0'+call)))
		},
	}

	proposer := &fakeProposer{
		fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
			return domain.ActionResult{
				ActionID: p.ActionID,
				Epoch:    p.Epoch,
				Outcome:  domain.OutcomeVerified,
			}, nil
		},
	}

	var planCall atomic.Int32
	planner := &fakePlanner{
		fn: func(req classic.PlanRequest) (classic.PlanDecision, error) {
			n := planCall.Add(1)
			mu.Lock()
			planAdvisories = append(planAdvisories, req.AdvisoryHint)
			mu.Unlock()
			if n == 1 {
				return classic.PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionMove,
						TargetPoint: domain.Point{X: 120, Y: 140},
						Summary:     "Move cursor toward button",
					},
				}, nil
			}
			return classic.PlanDecision{Done: true, Summary: "done after yield"}, nil
		},
	}

	steps := &fakeStepStore{}
	eng, err := classic.NewEngine(classic.Config{
		SessionID:            "sess-quiet-1",
		PrincipalID:          "rt-1",
		ShareMode:            domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: []string{"disp-1"},
		MaxSteps:             5,
		Observer:             obs,
		Proposer:             proposer,
		Planner:              planner,
		Steps:                steps,
		QuietRemainingFn: func() time.Duration {
			return time.Duration(quietLeft.Load())
		},
		OnStage: func(stage string, _ int, detail string) {
			mu.Lock()
			stages = append(stages, stage+":"+detail)
			mu.Unlock()
		},
		OnProgress: func(stage string, _ int, detail string) {
			mu.Lock()
			progressStages = append(progressStages, stage+":"+detail)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	res, err := eng.Run(context.Background(), "task-quiet", "finish task silently", 1)
	if err != nil {
		t.Fatalf("Run failed: %v (status=%s detail=%s)", err, res.Status, res.Detail)
	}
	if res.Status != classic.RunCompleted {
		t.Fatalf("expected RunCompleted, got %s (detail=%s)", res.Status, res.Detail)
	}

	mu.Lock()
	defer mu.Unlock()
	foundStage := false
	for _, s := range stages {
		if s == "yielding:human_input_yield" {
			foundStage = true
			break
		}
	}
	if !foundStage {
		t.Fatalf("expected OnStage yielding:human_input_yield, got %v", stages)
	}
	foundProg := false
	for _, s := range progressStages {
		if s == "yielding:human_input_yield" {
			foundProg = true
			break
		}
	}
	if !foundProg {
		t.Fatalf("expected OnProgress yielding:human_input_yield, got %v", progressStages)
	}
	if len(planAdvisories) != 2 {
		t.Fatalf("expected 2 planner turns, got %d (%v)", len(planAdvisories), planAdvisories)
	}
	wantAdvisory := "[HUMAN_INPUT_YIELDED: The user briefly interacted with the desktop; screen state may have changed. Re-evaluate from the fresh screenshot and continue toward the goal.]"
	if !strings.Contains(planAdvisories[0], wantAdvisory) {
		t.Fatalf("turn 1 missing human yield advisory: %q", planAdvisories[0])
	}
	if strings.Contains(planAdvisories[1], "HUMAN_INPUT_YIELDED") {
		t.Fatalf("human yield advisory must be one-turn only, leaked into turn 2: %q", planAdvisories[1])
	}
}

func TestV0110QuietPeriodErrorFromProposerYieldsWithoutFailing(t *testing.T) {
	var (
		mu             sync.Mutex
		quietLeft      atomic.Int64
		stages         []string
		planAdvisories []string
		proposeCount   atomic.Int32
	)
	obs := &fakeObserver{
		snap: func(call int) domain.ObservationSnapshot {
			return cleanObs("obs-p-" + string(rune('0'+call)))
		},
	}
	proposer := &fakeProposer{
		fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
			if proposeCount.Add(1) == 1 {
				quietLeft.Store(int64(40 * time.Millisecond))
				go func() {
					time.Sleep(25 * time.Millisecond)
					quietLeft.Store(0)
				}()
				return domain.ActionResult{
					ActionID: p.ActionID,
					Epoch:    p.Epoch,
					Outcome:  domain.OutcomeRejected,
				}, errors.New("broker: human quiet period active")
			}
			return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
		},
	}
	var planCall atomic.Int32
	planner := &fakePlanner{
		fn: func(req classic.PlanRequest) (classic.PlanDecision, error) {
			n := planCall.Add(1)
			mu.Lock()
			planAdvisories = append(planAdvisories, req.AdvisoryHint)
			mu.Unlock()
			switch n {
			case 1, 2:
				return classic.PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionMove,
						TargetPoint: domain.Point{X: 100, Y: 100},
						Summary:     "Move cursor",
					},
				}, nil
			default:
				return classic.PlanDecision{Done: true, Summary: "recovered"}, nil
			}
		},
	}

	eng, err := classic.NewEngine(classic.Config{
		SessionID:            "sess-quiet-prop",
		PrincipalID:          "rt-1",
		ShareMode:            domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: []string{"disp-1"},
		MaxSteps:             6,
		Observer:             obs,
		Proposer:             proposer,
		Planner:              planner,
		QuietRemainingFn:     func() time.Duration { return time.Duration(quietLeft.Load()) },
		OnStage: func(stage string, _ int, detail string) {
			mu.Lock()
			stages = append(stages, stage+":"+detail)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	res, err := eng.Run(context.Background(), "task-quiet-prop", "complete after quiet reject", 1)
	if err != nil || res.Status != classic.RunCompleted {
		t.Fatalf("expected RunCompleted after quiet yield, got status=%s err=%v detail=%s", res.Status, err, res.Detail)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(planAdvisories) < 2 || !strings.Contains(planAdvisories[1], "HUMAN_INPUT_YIELDED") {
		t.Fatalf("expected HUMAN_INPUT_YIELDED on retry turn after quiet rejection, got %v", planAdvisories)
	}
	foundYield := false
	for _, s := range stages {
		if s == "yielding:human_input_yield" {
			foundYield = true
		}
	}
	if !foundYield {
		t.Fatalf("expected yielding stage after quiet rejection, got %v", stages)
	}
}

func TestV0110QuietPeriodCancelAndEpochRevokeStopImmediately(t *testing.T) {
	t.Run("ctx_cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(25 * time.Millisecond)
			cancel()
		}()
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-quiet-cancel",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(int) domain.ObservationSnapshot { t.Error("must not observe after cancel"); return cleanObs("o") }},
			Proposer:             &fakeProposer{},
			Planner:              &fakePlanner{},
			QuietRemainingFn:     func() time.Duration { return 5 * time.Second },
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		start := time.Now()
		res, err := eng.Run(ctx, "task-cancel", "wait", 1)
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("yield wait did not abort promptly on ctx cancel (%v)", time.Since(start))
		}
		if res.Status != classic.RunStoppedEpoch || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected RunStoppedEpoch + context.Canceled, got status=%s err=%v", res.Status, err)
		}
	})

	t.Run("epoch_revoke", func(t *testing.T) {
		epochs := domain.NewEpochController()
		startEpoch := epochs.Current()
		go func() {
			time.Sleep(25 * time.Millisecond)
			epochs.Revoke(domain.RevokeHumanTakeover, "test revoke")
		}()
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-quiet-epoch",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Epochs:               epochs,
			Observer: &fakeObserver{snap: func(int) domain.ObservationSnapshot {
				t.Error("must not observe after epoch revoke")
				return cleanObs("o")
			}},
			Proposer:         &fakeProposer{},
			Planner:          &fakePlanner{},
			QuietRemainingFn: func() time.Duration { return 5 * time.Second },
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		start := time.Now()
		res, err := eng.Run(context.Background(), "task-epoch", "wait", startEpoch)
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("yield wait did not abort promptly on epoch revoke (%v)", time.Since(start))
		}
		if res.Status != classic.RunStoppedEpoch || err == nil {
			t.Fatalf("expected RunStoppedEpoch + non-nil error on epoch revoke during yield, got status=%s err=%v", res.Status, err)
		}
	})
}

type recordingStepStore struct {
	mu        sync.Mutex
	pending   []string
	finalized []recordedFinalizedStep
}

type recordedFinalizedStep struct {
	actionID string
	outcome  domain.Outcome
	verified bool
}

func (s *recordingStepStore) RecordPendingStep(_ context.Context, intent classic.PendingStepIntent) error {
	s.mu.Lock()
	s.pending = append(s.pending, intent.ActionID)
	s.mu.Unlock()
	return nil
}

func (s *recordingStepStore) FinalizeStep(_ context.Context, _, actionID string, outcome domain.Outcome, verified bool, _ float64) error {
	s.mu.Lock()
	s.finalized = append(s.finalized, recordedFinalizedStep{actionID: actionID, outcome: outcome, verified: verified})
	s.mu.Unlock()
	return nil
}

func TestV0110PostApprovalQuietPeriodYieldsAndCompletes(t *testing.T) {
	var (
		mu             sync.Mutex
		quietLeft      atomic.Int64
		stages         []string
		progressStages []string
		planAdvisories []string
		proposedIDs    []string
		obsCount       atomic.Int32
	)
	obs := &fakeObserver{
		snap: func(call int) domain.ObservationSnapshot {
			n := obsCount.Add(1)
			if n >= 2 {
				if rem := time.Duration(quietLeft.Load()); rem > 0 {
					t.Errorf("re-observed during active quiet period after post-approval yield (rem=%v, call=%d)", rem, call)
				}
			}
			return cleanObs("obs-pa-" + string(rune('0'+call)))
		},
	}
	proposer := &fakeProposer{
		fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
			mu.Lock()
			proposedIDs = append(proposedIDs, p.ActionID)
			n := len(proposedIDs)
			mu.Unlock()
			if n == 1 {
				return domain.ActionResult{
					ActionID:         p.ActionID,
					Epoch:            p.Epoch,
					Outcome:          domain.OutcomeNotStarted,
					ApprovalRequired: true,
					ChallengeID:      "ch-quiet-1",
					Reason:           "needs approval",
				}, nil
			}
			return domain.ActionResult{
				ActionID: p.ActionID,
				Epoch:    p.Epoch,
				Outcome:  domain.OutcomeVerified,
			}, nil
		},
	}
	var planCall atomic.Int32
	planner := &fakePlanner{
		fn: func(req classic.PlanRequest) (classic.PlanDecision, error) {
			n := planCall.Add(1)
			mu.Lock()
			planAdvisories = append(planAdvisories, req.AdvisoryHint)
			mu.Unlock()
			switch n {
			case 1, 2:
				return classic.PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionMove,
						TargetPoint: domain.Point{X: 120, Y: 140},
						Summary:     "Move cursor after approval",
					},
				}, nil
			default:
				return classic.PlanDecision{Done: true, Summary: "completed after post-approval yield"}, nil
			}
		},
	}
	steps := &recordingStepStore{}
	eng, err := classic.NewEngine(classic.Config{
		SessionID:            "sess-quiet-pa",
		PrincipalID:          "rt-1",
		ShareMode:            domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: []string{"disp-1"},
		MaxSteps:             6,
		Observer:             obs,
		Proposer:             proposer,
		Planner:              planner,
		Steps:                steps,
		QuietRemainingFn:     func() time.Duration { return time.Duration(quietLeft.Load()) },
		WaitApproval: func(_ context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
			quietLeft.Store(int64(45 * time.Millisecond))
			go func() {
				time.Sleep(25 * time.Millisecond)
				quietLeft.Store(0)
			}()
			return domain.ActionResult{
				ActionID: actionID,
				Epoch:    expectedEpoch,
				Outcome:  domain.OutcomeRejected,
				Reason:   "broker: human quiet period active",
			}, nil
		},
		OnStage: func(stage string, _ int, detail string) {
			mu.Lock()
			stages = append(stages, stage+":"+detail)
			mu.Unlock()
		},
		OnProgress: func(stage string, _ int, detail string) {
			mu.Lock()
			progressStages = append(progressStages, stage+":"+detail)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	res, err := eng.Run(context.Background(), "task-quiet-pa", "complete after post-approval quiet reject", 1)
	if err != nil || res.Status != classic.RunCompleted {
		t.Fatalf("expected RunCompleted after post-approval quiet yield, got status=%s err=%v detail=%s", res.Status, err, res.Detail)
	}

	steps.mu.Lock()
	finalized := append([]recordedFinalizedStep(nil), steps.finalized...)
	steps.mu.Unlock()
	if len(finalized) != 2 {
		t.Fatalf("expected 2 finalized steps, got %+v", finalized)
	}
	if finalized[0].outcome != domain.OutcomeRejected || finalized[0].verified {
		t.Fatalf("post-approval quiet rejection must finalize as OutcomeRejected (never OutcomeUnknown), got %+v", finalized[0])
	}
	if finalized[1].outcome != domain.OutcomeVerified || !finalized[1].verified {
		t.Fatalf("expected second step verified, got %+v", finalized[1])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(proposedIDs) != 2 || proposedIDs[0] == proposedIDs[1] {
		t.Fatalf("expected 2 distinct actionIDs, got %v", proposedIDs)
	}
	if len(planAdvisories) != 3 {
		t.Fatalf("expected 3 planner turns, got %d (%v)", len(planAdvisories), planAdvisories)
	}
	if !strings.Contains(planAdvisories[1], "HUMAN_INPUT_YIELDED") {
		t.Fatalf("turn 2 missing HUMAN_INPUT_YIELDED advisory: %q", planAdvisories[1])
	}
	if strings.Contains(planAdvisories[2], "HUMAN_INPUT_YIELDED") {
		t.Fatalf("HUMAN_INPUT_YIELDED advisory must be one-turn only, leaked into turn 3: %q", planAdvisories[2])
	}
	foundStage := false
	for _, s := range stages {
		if s == "yielding:human_input_yield" {
			foundStage = true
			break
		}
	}
	if !foundStage {
		t.Fatalf("expected OnStage yielding:human_input_yield, got %v", stages)
	}
	foundProg := false
	for _, s := range progressStages {
		if s == "yielding:human_input_yield" {
			foundProg = true
			break
		}
	}
	if !foundProg {
		t.Fatalf("expected OnProgress yielding:human_input_yield, got %v", progressStages)
	}
}

func TestV0110PostApprovalQuietPeriodCancelAndEpochRevoke(t *testing.T) {
	t.Run("ctx_cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var quietLeft atomic.Int64
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-quiet-pa-cancel",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-c") }},
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, ApprovalRequired: true, ChallengeID: "ch-c"}, nil
			}},
			Planner: &fakePlanner{fn: func(classic.PlanRequest) (classic.PlanDecision, error) {
				return classic.PlanDecision{Action: &domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}}}, nil
			}},
			QuietRemainingFn: func() time.Duration { return time.Duration(quietLeft.Load()) },
			WaitApproval: func(_ context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
				quietLeft.Store(int64(5 * time.Second))
				go func() {
					time.Sleep(25 * time.Millisecond)
					cancel()
				}()
				return domain.ActionResult{ActionID: actionID, Epoch: expectedEpoch, Outcome: domain.OutcomeRejected, Reason: "broker: human quiet period active"}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		start := time.Now()
		res, err := eng.Run(ctx, "t-pa-cancel", "wait", 1)
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("post-approval quiet yield did not abort promptly on ctx cancel (%v)", time.Since(start))
		}
		if res.Status != classic.RunStoppedEpoch || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected RunStoppedEpoch + context.Canceled, got status=%s err=%v", res.Status, err)
		}
	})

	t.Run("epoch_revoke", func(t *testing.T) {
		epochs := domain.NewEpochController()
		startEpoch := epochs.Current()
		var quietLeft atomic.Int64
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-quiet-pa-epoch",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Epochs:               epochs,
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-e") }},
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, ApprovalRequired: true, ChallengeID: "ch-e"}, nil
			}},
			Planner: &fakePlanner{fn: func(classic.PlanRequest) (classic.PlanDecision, error) {
				return classic.PlanDecision{Action: &domain.Action{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 10, Y: 10}}}, nil
			}},
			QuietRemainingFn: func() time.Duration { return time.Duration(quietLeft.Load()) },
			WaitApproval: func(_ context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
				quietLeft.Store(int64(5 * time.Second))
				go func() {
					time.Sleep(25 * time.Millisecond)
					epochs.Revoke(domain.RevokeHumanTakeover, "test revoke")
				}()
				return domain.ActionResult{ActionID: actionID, Epoch: expectedEpoch, Outcome: domain.OutcomeRejected, Reason: "broker: human quiet period active"}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		start := time.Now()
		res, err := eng.Run(context.Background(), "t-pa-epoch", "wait", startEpoch)
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("post-approval quiet yield did not abort promptly on epoch revoke (%v)", time.Since(start))
		}
		if res.Status != classic.RunStoppedEpoch || err == nil {
			t.Fatalf("expected RunStoppedEpoch + non-nil error on epoch revoke, got status=%s err=%v", res.Status, err)
		}
	})
}

func TestV0110MicroCommandQuietPeriodYieldAndBoundedRetry(t *testing.T) {
	t.Run("proposer_quiet_error", func(t *testing.T) {
		var (
			mu          sync.Mutex
			quietLeft   atomic.Int64
			stages      []string
			proposedIDs []string
		)
		steps := &recordingStepStore{}
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-micro-quiet-prop",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-mp") }},
			Planner: &fakePlanner{fn: func(classic.PlanRequest) (classic.PlanDecision, error) {
				t.Fatal("micro-command should not fall back to planner")
				return classic.PlanDecision{}, nil
			}},
			Steps:            steps,
			QuietRemainingFn: func() time.Duration { return time.Duration(quietLeft.Load()) },
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				mu.Lock()
				proposedIDs = append(proposedIDs, p.ActionID)
				n := len(proposedIDs)
				mu.Unlock()
				if n == 1 {
					quietLeft.Store(int64(40 * time.Millisecond))
					go func() {
						time.Sleep(20 * time.Millisecond)
						quietLeft.Store(0)
					}()
					return domain.ActionResult{
						ActionID: p.ActionID,
						Epoch:    p.Epoch,
						Outcome:  domain.OutcomeRejected,
					}, errors.New("broker: human quiet period active")
				}
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
			}},
			OnStage: func(stage string, _ int, detail string) {
				mu.Lock()
				stages = append(stages, stage+":"+detail)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-micro-prop", "open https://example.com", 1)
		if err != nil || res.Status != classic.RunCompleted {
			t.Fatalf("expected RunCompleted after micro-command quiet yield, got status=%s err=%v detail=%s", res.Status, err, res.Detail)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(proposedIDs) != 2 || proposedIDs[0] == proposedIDs[1] {
			t.Fatalf("expected 2 distinct action IDs, got %v", proposedIDs)
		}
		steps.mu.Lock()
		finalized := append([]recordedFinalizedStep(nil), steps.finalized...)
		steps.mu.Unlock()
		if len(finalized) != 2 || finalized[0].outcome != domain.OutcomeRejected || finalized[1].outcome != domain.OutcomeVerified {
			t.Fatalf("unexpected finalized steps: %+v", finalized)
		}
		foundYield := false
		for _, s := range stages {
			if s == "yielding:human_input_yield" {
				foundYield = true
			}
		}
		if !foundYield {
			t.Fatalf("expected yielding:human_input_yield stage, got %v", stages)
		}
	})

	t.Run("post_approval_quiet_reason", func(t *testing.T) {
		var (
			mu          sync.Mutex
			quietLeft   atomic.Int64
			stages      []string
			proposedIDs []string
		)
		steps := &recordingStepStore{}
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-micro-quiet-pa",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-mpa") }},
			Planner: &fakePlanner{fn: func(classic.PlanRequest) (classic.PlanDecision, error) {
				t.Fatal("micro-command should not fall back to planner")
				return classic.PlanDecision{}, nil
			}},
			Steps:            steps,
			QuietRemainingFn: func() time.Duration { return time.Duration(quietLeft.Load()) },
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				mu.Lock()
				proposedIDs = append(proposedIDs, p.ActionID)
				n := len(proposedIDs)
				mu.Unlock()
				if n == 1 {
					return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, ApprovalRequired: true, ChallengeID: "ch-micro-1"}, nil
				}
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeVerified}, nil
			}},
			WaitApproval: func(_ context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
				quietLeft.Store(int64(40 * time.Millisecond))
				go func() {
					time.Sleep(20 * time.Millisecond)
					quietLeft.Store(0)
				}()
				return domain.ActionResult{
					ActionID: actionID,
					Epoch:    expectedEpoch,
					Outcome:  domain.OutcomeRejected,
					Reason:   "broker: human quiet period active",
				}, nil
			},
			OnStage: func(stage string, _ int, detail string) {
				mu.Lock()
				stages = append(stages, stage+":"+detail)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-micro-pa", "open https://example.com", 1)
		if err != nil || res.Status != classic.RunCompleted {
			t.Fatalf("expected RunCompleted after post-approval micro-command yield, got status=%s err=%v detail=%s", res.Status, err, res.Detail)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(proposedIDs) != 2 || proposedIDs[0] == proposedIDs[1] {
			t.Fatalf("expected 2 distinct action IDs, got %v", proposedIDs)
		}
		steps.mu.Lock()
		finalized := append([]recordedFinalizedStep(nil), steps.finalized...)
		steps.mu.Unlock()
		if len(finalized) != 2 || finalized[0].outcome != domain.OutcomeRejected || finalized[1].outcome != domain.OutcomeVerified {
			t.Fatalf("unexpected finalized steps: %+v", finalized)
		}
		foundYield := false
		for _, s := range stages {
			if s == "yielding:human_input_yield" {
				foundYield = true
			}
		}
		if !foundYield {
			t.Fatalf("expected yielding:human_input_yield stage, got %v", stages)
		}
	})

	t.Run("bounded_retry_limit", func(t *testing.T) {
		var attempts atomic.Int32
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-micro-quiet-cap",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-cap") }},
			Planner:              &fakePlanner{},
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				attempts.Add(1)
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeRejected}, errors.New("broker: human quiet period active")
			}},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-micro-cap", "open https://example.com", 1)
		if res.Status != classic.RunPausedRejected || err == nil {
			t.Fatalf("expected RunPausedRejected after bounded retries, got status=%s err=%v", res.Status, err)
		}
		if got := attempts.Load(); got != 4 {
			t.Fatalf("expected bounded 4 attempts (seq 1..4), got %d", got)
		}
	})

	t.Run("quiet_wait_cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var quietLeft atomic.Int64
		eng, err := classic.NewEngine(classic.Config{
			SessionID:            "sess-micro-quiet-cancel",
			PrincipalID:          "rt-1",
			ShareMode:            domain.SharePinnedDisplay,
			AuthorizedDisplayIDs: []string{"disp-1"},
			Observer:             &fakeObserver{snap: func(call int) domain.ObservationSnapshot { return cleanObs("obs-mc") }},
			Planner:              &fakePlanner{},
			QuietRemainingFn:     func() time.Duration { return time.Duration(quietLeft.Load()) },
			Proposer: &fakeProposer{fn: func(p domain.ActionProposal) (domain.ActionResult, error) {
				quietLeft.Store(int64(5 * time.Second))
				go func() {
					time.Sleep(25 * time.Millisecond)
					cancel()
				}()
				return domain.ActionResult{ActionID: p.ActionID, Epoch: p.Epoch, Outcome: domain.OutcomeRejected}, errors.New("broker: human quiet period active")
			}},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		start := time.Now()
		res, err := eng.Run(ctx, "t-micro-cancel", "open https://example.com", 1)
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("micro-command quiet yield did not abort promptly on ctx cancel (%v)", time.Since(start))
		}
		if res.Status != classic.RunStoppedEpoch || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected RunStoppedEpoch + context.Canceled, got status=%s err=%v", res.Status, err)
		}
	})
}
