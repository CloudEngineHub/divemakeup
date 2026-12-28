package takeover

import (
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0101WindowsFourEventDoubleClickNonInterference(t *testing.T) {
	const expectedTag uint64 = 0x51A7BEEF12345678
	pt := domain.Point{X: 640, Y: 360}

	makeClock := func() (func() time.Time, func(time.Duration)) {
		var mu sync.Mutex
		now := time.Now()
		return func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}, func(d time.Duration) {
				mu.Lock()
				now = now.Add(d)
				mu.Unlock()
			}
	}

	makeDoubleClickSequence := func(sourceTag uint64, extraZero bool, lowerIL bool) []rawInputEvent {
		flags := uint32(0x01) // LLMHF_INJECTED
		if lowerIL {
			flags |= 0x02 // LLMHF_LOWER_IL_INJECTED
		}
		return []rawInputEvent{
			{kind: rawMouseClick, sourceTag: sourceTag, injected: true, lowerILInjected: lowerIL, winFlags: flags, extraZero: extraZero, hasPoint: true, point: pt, detail: "windows physical mouse click"},
			{kind: rawMouseButtonUp, sourceTag: sourceTag, injected: true, lowerILInjected: lowerIL, winFlags: flags, extraZero: extraZero},
			{kind: rawMouseClick, sourceTag: sourceTag, injected: true, lowerILInjected: lowerIL, winFlags: flags, extraZero: extraZero, hasPoint: true, point: pt, detail: "windows physical mouse click"},
			{kind: rawMouseButtonUp, sourceTag: sourceTag, injected: true, lowerILInjected: lowerIL, winFlags: flags, extraZero: extraZero},
		}
	}

	// 1. Intact sourceTag 4-event double-click inside active injection window passes cleanly.
	t.Run("intact_source_tag_in_window", func(t *testing.T) {
		nowFn, _ := makeClock()
		w := newWithRunner(&fakeRunner{}, Options{ExpectedSourceTag: expectedTag, NowFn: nowFn})
		w.SetAutomationActive(true)
		for i, ev := range makeDoubleClickSequence(expectedTag, false, false) {
			if sig, fired := w.processRawEvent(ev); fired {
				t.Fatalf("event %d triggered unexpected takeover: %+v", i, sig)
			}
		}
		if w.IsMouseButtonHeld() {
			t.Fatal("exempted double-click must not leave mouse button held")
		}
	})

	// 2. OS-stripped extraZero=true (ExtraInfo==0) 4-event double-click inside active injection window passes cleanly.
	t.Run("stripped_extra_zero_in_window", func(t *testing.T) {
		nowFn, _ := makeClock()
		w := newWithRunner(&fakeRunner{}, Options{ExpectedSourceTag: expectedTag, NowFn: nowFn})
		w.SetAutomationActive(true)
		for i, ev := range makeDoubleClickSequence(0, true, false) {
			if sig, fired := w.processRawEvent(ev); fired {
				t.Fatalf("event %d triggered unexpected takeover: %+v", i, sig)
			}
		}
		if w.IsMouseButtonHeld() {
			t.Fatal("exempted stripped double-click must not leave mouse button held")
		}
	})

	// 3. Mixed 4-event double-click (one pair intact tag, one pair OS-stripped) inside active injection window + trailing grace passes cleanly.
	t.Run("mixed_intact_and_stripped_in_window_and_grace", func(t *testing.T) {
		nowFn, advance := makeClock()
		w := newWithRunner(&fakeRunner{}, Options{ExpectedSourceTag: expectedTag, NowFn: nowFn})
		w.SetAutomationActive(true)
		firstPair := makeDoubleClickSequence(expectedTag, false, false)[:2]
		for i, ev := range firstPair {
			if sig, fired := w.processRawEvent(ev); fired {
				t.Fatalf("first pair event %d triggered unexpected takeover: %+v", i, sig)
			}
		}
		w.SetAutomationActive(false)
		advance(100 * time.Millisecond)
		secondPair := makeDoubleClickSequence(0, true, false)[2:]
		for i, ev := range secondPair {
			if sig, fired := w.processRawEvent(ev); fired {
				t.Fatalf("second pair event %d during grace triggered unexpected takeover: %+v", i, sig)
			}
		}
		if w.IsMouseButtonHeld() {
			t.Fatal("mixed exempted double-click must not leave mouse button held")
		}
	})

	// 4. lowerILInjected=true MUST trigger immediate human takeover even with extraZero=true OR matching sourceTag.
	t.Run("lower_il_injected_triggers_takeover", func(t *testing.T) {
		cases := []struct {
			name      string
			sourceTag uint64
			extraZero bool
		}{
			{"stripped_extra_zero", 0, true},
			{"matching_source_tag", expectedTag, false},
			{"truncated_source_tag", expectedTag & 0xFFFFFFFF, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				nowFn, _ := makeClock()
				w := newWithRunner(&fakeRunner{}, Options{ExpectedSourceTag: expectedTag, NowFn: nowFn})
				w.SetAutomationActive(true)
				ev := makeDoubleClickSequence(tc.sourceTag, tc.extraZero, true)[0]
				sig, fired := w.processRawEvent(ev)
				if !fired || sig.Reason != domain.RevokeHumanTakeover {
					t.Fatalf("lowerILInjected=true (%s) must trigger immediate RevokeHumanTakeover, got fired=%v sig=%+v", tc.name, fired, sig)
				}
			})
		}
	})

	// 5. Out-of-window extraZero=true click MUST trigger immediate human takeover.
	t.Run("out_of_window_extra_zero_triggers_takeover", func(t *testing.T) {
		nowFn, advance := makeClock()
		w := newWithRunner(&fakeRunner{}, Options{ExpectedSourceTag: expectedTag, NowFn: nowFn})
		w.SetAutomationActive(true)
		w.SetAutomationActive(false)
		advance(postAutomationTapDrainGrace + 100*time.Millisecond)
		ev := makeDoubleClickSequence(0, true, false)[0]
		sig, fired := w.processRawEvent(ev)
		if !fired || sig.Reason != domain.RevokeHumanTakeover {
			t.Fatalf("out-of-window extraZero=true click must trigger immediate RevokeHumanTakeover, got fired=%v sig=%+v", fired, sig)
		}
	})
}
