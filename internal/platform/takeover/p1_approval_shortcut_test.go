package takeover

import (
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestP1ApprovalWindowFocusedExemptsOnlyApprovalKeys(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }

	for _, mode := range []MouseMode{MouseModeStrict, MouseModeCoexist} {
		w := newWithRunner(&fakeRunner{}, Options{
			NowFn:           clock,
			DoubleEscWindow: 800 * time.Millisecond,
		})
		w.SetMouseMode(mode)

		// Focusing when approval window is inactive must be ignored (fail-closed).
		w.SetApprovalWindowFocused(true)
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: approval key while approval inactive must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}

		// Start approval window without focus: approval key must still trigger takeover.
		w.SetApprovalInProgress(5 * time.Second)
		w.SetApprovalWindowRect(domain.Rect{X: 100, Y: 100, Width: 240, Height: 160})
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: unfocused approval key must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}

		// Focus active approval window: Return/Ctrl/Cmd/Shift (isApprovalKey=true) must be exempted.
		w.SetApprovalWindowFocused(true)
		for _, label := range []string{"Return", "KeypadEnter", "Ctrl", "Cmd", "Shift"} {
			if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: label}); fired {
				t.Fatalf("mode=%v: focused approval key %s must be exempted, got sig=%+v", mode, label, sig)
			}
		}

		// Non-approval keys ('a', Space) must ALWAYS emit takeover even while focused.
		for _, label := range []string{"a", "Space"} {
			if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: false, detail: label}); !fired || sig.Reason != domain.RevokeHumanTakeover {
				t.Fatalf("mode=%v: focused non-approval key %s must trigger takeover, got fired=%v sig=%+v", mode, label, fired, sig)
			}
		}

		// Click/drag/wheel outside approval window must remain 100% armed while focused.
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawMouseWheel, detail: "wheel"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: wheel while approval focused must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawMouseClick, hasPoint: true, point: domain.Point{X: 500, Y: 500}, detail: "outside click"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: outside click while approval focused must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}
		_, _ = w.processRawEvent(rawInputEvent{kind: rawMouseButtonUp})

		// Escape must ALWAYS trigger RevokeEscPause / RevokeEscTerminate while focused.
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawEscapeDown, detail: "Esc"}); !fired || sig.Reason != domain.RevokeEscPause {
			t.Fatalf("mode=%v: Esc while approval focused must trigger RevokeEscPause, got fired=%v sig=%+v", mode, fired, sig)
		}
		_, _ = w.processRawEvent(rawInputEvent{kind: rawEscapeUp})
		now = now.Add(200 * time.Millisecond)
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawEscapeDown, detail: "Esc2"}); !fired || sig.Reason != domain.RevokeEscTerminate {
			t.Fatalf("mode=%v: double Esc while approval focused must trigger RevokeEscTerminate, got fired=%v sig=%+v", mode, fired, sig)
		}
		_, _ = w.processRawEvent(rawInputEvent{kind: rawEscapeUp})

		// Blur clears focus immediately.
		w.SetApprovalWindowFocused(false)
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: blurred approval key must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}

		// ClearApprovalInProgress clears focus even without explicit SetApprovalWindowFocused(false).
		w.SetApprovalWindowFocused(true)
		w.ClearApprovalInProgress()
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: approval key after ClearApprovalInProgress must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}

		// SetApprovalInProgress(0) clears focus.
		w.SetApprovalInProgress(5 * time.Second)
		w.SetApprovalWindowFocused(true)
		w.SetApprovalInProgress(0)
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: approval key after SetApprovalInProgress(0) must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}

		// Expired approvalUntil clears focus.
		w.SetApprovalInProgress(2 * time.Second)
		w.SetApprovalWindowFocused(true)
		now = now.Add(3 * time.Second)
		if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("mode=%v: approval key after approvalUntil expiry must trigger takeover, got fired=%v sig=%+v", mode, fired, sig)
		}
	}
}

func TestP1ApprovalWindowFocusChallengeOwnership(t *testing.T) {
	now := time.Now()
	w := newWithRunner(&fakeRunner{}, Options{
		NowFn:           func() time.Time { return now },
		DoubleEscWindow: 800 * time.Millisecond,
	})
	w.SetApprovalInProgress(5 * time.Second)

	// Focus owned by (ch-a, 2).
	w.SetApprovalWindowFocusedForChallenge("ch-a", 2, true)
	if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); fired {
		t.Fatalf("owner focus should exempt approval key, got sig=%+v", sig)
	}

	// Stale blur from different challenge ID or epoch MUST NOT clear (ch-a, 2).
	w.SetApprovalWindowFocusedForChallenge("ch-old", 2, false)
	w.SetApprovalWindowFocusedForChallenge("ch-a", 1, false)
	if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); fired {
		t.Fatalf("stale blur must not clear newer challenge focus, got sig=%+v", sig)
	}

	// Matching blur clears focus immediately.
	w.SetApprovalWindowFocusedForChallenge("ch-a", 2, false)
	if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
		t.Fatalf("matching blur must revoke approval key exemption, got fired=%v sig=%+v", fired, sig)
	}

	// Empty challengeID clears unconditionally for backward compatibility.
	w.SetApprovalWindowFocusedForChallenge("ch-b", 3, true)
	w.SetApprovalWindowFocused(false)
	if sig, fired := w.processRawEvent(rawInputEvent{kind: rawKeyDown, isApprovalKey: true, detail: "Return"}); !fired || sig.Reason != domain.RevokeHumanTakeover {
		t.Fatalf("unscoped blur must clear focus, got fired=%v sig=%+v", fired, sig)
	}

	// Resetting approval window clears owner ID/epoch so a subsequent blur for old challenge has no effect on a new owner.
	w.SetApprovalWindowFocusedForChallenge("ch-c", 4, true)
	w.SetApprovalInProgress(5 * time.Second)
	w.approvalMu.RLock()
	ownerID, ownerEp, focused := w.approvalFocusChallengeID, w.approvalFocusEpoch, w.approvalFocused
	w.approvalMu.RUnlock()
	if ownerID != "" || ownerEp != 0 || focused {
		t.Fatalf("SetApprovalInProgress must clear focus owner, got id=%q ep=%d focused=%v", ownerID, ownerEp, focused)
	}

	w.SetApprovalWindowFocusedForChallenge("ch-d", 5, true)
	w.ClearApprovalInProgress()
	w.approvalMu.RLock()
	ownerID, ownerEp, focused = w.approvalFocusChallengeID, w.approvalFocusEpoch, w.approvalFocused
	w.approvalMu.RUnlock()
	if ownerID != "" || ownerEp != 0 || focused {
		t.Fatalf("ClearApprovalInProgress must clear focus owner, got id=%q ep=%d focused=%v", ownerID, ownerEp, focused)
	}
}
