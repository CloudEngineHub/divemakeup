package approvalui

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestInProcessControllerRejectsExpiredChallengeWithoutWindow(t *testing.T) {
	gotCh := make(chan InProcessDecision, 1)
	ctrl := NewInProcessController(InProcessCallbacks{
		SubmitDecision: func(_ context.Context, dec InProcessDecision) error {
			gotCh <- dec
			return nil
		},
	}, nil)
	t.Cleanup(ctrl.Shutdown)

	ctrl.ShowChallenge(ipc.ApprovalChallengePayload{
		ChallengeID:    "ch-expired",
		ChallengeNonce: "nonce-expired",
		Epoch:          5,
		ExpiresAtUnix:  time.Now().Add(-2 * time.Second).UnixMilli(),
	})

	select {
	case dec := <-gotCh:
		if dec.ChallengeID != "ch-expired" || dec.ChallengeNonce != "nonce-expired" || dec.Epoch != 5 || dec.Approved {
			t.Fatalf("unexpected expired decision: %+v", dec)
		}
		if dec.SubmittedAt.IsZero() {
			t.Fatal("expected SubmittedAt to be populated")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for immediate fail-closed reject of expired challenge")
	}
}

func TestInProcessControllerClearAndShutdownBeforeInit(t *testing.T) {
	var mu sync.Mutex
	var calls int
	var focusEvents []bool
	ctrl := NewInProcessController(InProcessCallbacks{
		SubmitDecision: func(_ context.Context, _ InProcessDecision) error {
			mu.Lock()
			calls++
			mu.Unlock()
			return nil
		},
		ReportWindowFocused: func(focused bool) {
			mu.Lock()
			focusEvents = append(focusEvents, focused)
			mu.Unlock()
		},
	}, nil)

	ctrl.ShowChallenge(ipc.ApprovalChallengePayload{
		ChallengeID:   "ch-pending",
		Epoch:         1,
		ExpiresAtUnix: time.Now().Add(30 * time.Second).UnixMilli(),
	})

	ctrl.ClearChallenges()
	ctrl.mu.Lock()
	pendingAfterClear := ctrl.pendingChallenge
	ctrl.mu.Unlock()
	if pendingAfterClear != nil {
		t.Fatal("ClearChallenges must clear queued pendingChallenge")
	}

	ctrl.Shutdown()
	ctrl.Shutdown() // idempotent

	mu.Lock()
	gotFocus := append([]bool(nil), focusEvents...)
	mu.Unlock()
	if len(gotFocus) < 2 {
		t.Fatalf("expected ReportWindowFocused(false) on ClearChallenges and Shutdown, got %v", gotFocus)
	}
	for i, f := range gotFocus {
		if f {
			t.Fatalf("focusEvents[%d] = true, want false", i)
		}
	}

	ctrl.ShowChallenge(ipc.ApprovalChallengePayload{
		ChallengeID:   "ch-after-shutdown",
		Epoch:         2,
		ExpiresAtUnix: time.Now().Add(30 * time.Second).UnixMilli(),
	})
	ctrl.mu.Lock()
	pendingAfterShutdown := ctrl.pendingChallenge
	ctrl.mu.Unlock()
	if pendingAfterShutdown != nil {
		t.Fatal("ShowChallenge after Shutdown must be ignored")
	}

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 0 {
		t.Fatalf("expected 0 decision callbacks, got %d", gotCalls)
	}
}

func TestInProcessControllerSubmitDecisionNilCallbackFailsClosed(t *testing.T) {
	ctrl := NewInProcessController(InProcessCallbacks{}, nil)
	err := ctrl.submitDecisionCallback(context.Background(), ipc.ApprovalDecisionPayload{
		ChallengeID: "ch-nil",
		Epoch:       1,
		Approved:    true,
	})
	if err == nil {
		t.Fatal("expected error when SubmitDecision callback is nil")
	}
}

func TestRunStandaloneCLIFlagErrors(t *testing.T) {
	if code := RunStandaloneCLI([]string{"-does-not-exist"}); code != 2 {
		t.Fatalf("unknown flag exit code = %d, want 2", code)
	}
	if code := RunStandaloneCLI([]string{"-h"}); code != 0 {
		t.Fatalf("help flag exit code = %d, want 0", code)
	}
	if code := RunStandaloneCLI([]string{"-ticket-file", "/nonexistent/dive-approval-ticket-path"}); code != 1 {
		t.Fatalf("missing ticket file exit code = %d, want 1", code)
	}
}

func TestCoordinatorNotifyChallengeShownSyncsAuthoritativeExpiry(t *testing.T) {
	base := time.Now().Truncate(time.Millisecond)
	authExp := base.Add(12 * time.Second)
	var (
		mu         sync.Mutex
		markCalls  int
		updatedExp time.Time
	)
	m := NewApprovalModel(Prompt{
		ChallengeID:   "ch-ms-1",
		ActionSummary: "Click continue",
		ArmDelay:      120 * time.Millisecond,
		ExpiresAt:     base.Add(5 * time.Second),
	}, func() time.Time { return base })

	done := make(chan struct{}, 1)
	coord := &persistentApprovalCoordinator{
		model: m,
		markShown: func(_ context.Context, req ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error) {
			mu.Lock()
			markCalls++
			mu.Unlock()
			if req.ChallengeID != "ch-ms-1" || req.ChallengeNonce != "nonce-ms-1" || req.Epoch != 7 {
				t.Errorf("unexpected MarkShown request: %+v", req)
			}
			return ipc.ApprovalMarkShownResponse{
				ChallengeID:     req.ChallengeID,
				ExpiresAtUnixMs: authExp.UnixMilli(),
				Extended:        true,
			}, nil
		},
		onExpiryUpdated: func(cid string, epoch uint64, expiresAt time.Time) {
			if cid == "ch-ms-1" && epoch == 7 {
				mu.Lock()
				updatedExp = expiresAt
				mu.Unlock()
				select {
				case done <- struct{}{}:
				default:
				}
			}
		},
	}

	coord.setActive(ipc.ApprovalChallengePayload{
		ChallengeID:    "ch-ms-1",
		ChallengeNonce: "nonce-ms-1",
		Epoch:          7,
		ExpiresAtUnix:  base.Add(5 * time.Second).UnixMilli(),
	})
	coord.notifyChallengeShown(context.Background())
	// Duplicate call for same challenge must be deduplicated.
	coord.notifyChallengeShown(context.Background())

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for authoritative expiry update")
	}

	mu.Lock()
	gotCalls := markCalls
	gotExp := updatedExp
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("markCalls = %d, want 1", gotCalls)
	}
	if !gotExp.Equal(authExp) || !m.Prompt.ExpiresAt.Equal(authExp) {
		t.Fatalf("expected authoritative expiry %v, got callback=%v model=%v", authExp, gotExp, m.Prompt.ExpiresAt)
	}

	// Ensure broker error never alters local expiry.
	origExp := base.Add(4 * time.Second)
	m.Prompt.ExpiresAt = origExp
	coord.markShown = func(_ context.Context, _ ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error) {
		return ipc.ApprovalMarkShownResponse{}, context.DeadlineExceeded
	}
	coord.setActive(ipc.ApprovalChallengePayload{
		ChallengeID:    "ch-ms-2",
		ChallengeNonce: "nonce-ms-2",
		Epoch:          8,
		ExpiresAtUnix:  origExp.UnixMilli(),
	})
	coord.notifyChallengeShownSync(context.Background(), ipc.ApprovalChallengePayload{
		ChallengeID:    "ch-ms-2",
		ChallengeNonce: "nonce-ms-2",
		Epoch:          8,
		ExpiresAtUnix:  origExp.UnixMilli(),
	})
	if !m.Prompt.ExpiresAt.Equal(origExp) {
		t.Fatalf("local expiry mutated on mark_shown error: got %v want %v", m.Prompt.ExpiresAt, origExp)
	}
}
