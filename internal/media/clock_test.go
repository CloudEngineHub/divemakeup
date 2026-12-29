package media

import (
	"testing"
	"time"
)

func TestIsSpeechEchoSuppressedWithExtraTail(t *testing.T) {
	var nilClk *PlaybackClock
	if nilClk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("nil PlaybackClock must return false")
	}

	now := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	clk := NewPlaybackClock(1, 40*time.Millisecond, 180*time.Millisecond, func() time.Time { return now })

	if clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("fresh clock with zero speechTailUntil must return false")
	}

	// UI chime alone must NOT suppress speech-axis gating.
	clk.OnChimePlayed(250 * time.Millisecond)
	if !clk.IsEchoSuppressed() {
		t.Fatal("chime should still engage combined IsEchoSuppressed()")
	}
	if clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("chime alone must NOT engage IsSpeechEchoSuppressedWithExtraTail")
	}

	// Queue 400ms of speech on epoch 1 -> speaking=true.
	clk.OnAudioQueued(1, 9600, 24000)
	if !clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("active speech must engage IsSpeechEchoSuppressedWithExtraTail")
	}

	// Stop speech at +100ms: mixer tail=40ms, echo tail=180ms -> speechTailUntil = now + 220ms.
	// With extra=120ms, speech-axis suppression lasts until now + 340ms.
	now = now.Add(100 * time.Millisecond)
	clk.OnStop(2, 100*time.Millisecond)

	// Negative extra clamps to 0 -> lasts until now + 220ms.
	now = now.Add(219 * time.Millisecond) // +219ms post-stop
	if !clk.IsSpeechEchoSuppressedWithExtraTail(-50 * time.Millisecond) {
		t.Fatal("negative extra must clamp to 0 and stay true before speechTailUntil")
	}
	now = now.Add(2 * time.Millisecond) // +221ms post-stop
	if clk.IsSpeechEchoSuppressedWithExtraTail(-50 * time.Millisecond) {
		t.Fatal("negative extra clamped to 0 must return false after speechTailUntil")
	}

	// Play a long chime now: it must NOT extend the speech-axis deadline past speechTailUntil+120ms.
	clk.OnChimePlayed(600 * time.Millisecond)

	// At +339ms post-stop: still inside speechTailUntil + 120ms.
	now = now.Add(118 * time.Millisecond) // +339ms post-stop
	if !clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("expected true at +339ms (before speechTailUntil + 120ms)")
	}

	// At +341ms post-stop: outside speechTailUntil + 120ms, even though chime is still audible.
	now = now.Add(2 * time.Millisecond) // +341ms post-stop
	if !clk.IsEchoSuppressed() {
		t.Fatal("expected combined IsEchoSuppressed() to remain true for active chime")
	}
	if clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("expected speech-axis suppression false after speechTailUntil + 120ms even while chime is playing")
	}
}
