package media

import (
	"math"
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

func TestPlaybackClockDualAxesSlowAndFastRates(t *testing.T) {
	// 0.85x: 1000ms source -> ~1176.47ms wall time, queuedDur stays exactly 1000ms source.
	now := time.Date(2026, 12, 29, 6, 30, 0, 0, time.UTC)
	clk := NewPlaybackClock(1, 40*time.Millisecond, 180*time.Millisecond, func() time.Time { return now })

	clk.OnAudioQueuedWithRate(1, 24000, 24000, 0.85)
	snap := clk.Snapshot()
	if snap.QueuedDuration != time.Second {
		t.Fatalf("0.85x QueuedDuration = %v, want 1s (source axis)", snap.QueuedDuration)
	}
	if clk.EffectiveRate() != 0.85 {
		t.Fatalf("EffectiveRate = %v, want 0.85", clk.EffectiveRate())
	}
	if !clk.IsStretched() {
		t.Fatal("expected IsStretched() == true at 0.85x during utterance")
	}
	wantWall := time.Duration(math.Round(float64(time.Second) / 0.85))
	wantAudible := now.Add(40*time.Millisecond + wantWall)
	if snap.EstimatedAudibleUntil != wantAudible {
		t.Fatalf("0.85x audibleUntil = %v, want %v (delta=%v)", snap.EstimatedAudibleUntil, wantAudible, snap.EstimatedAudibleUntil.Sub(wantAudible))
	}

	// Past 1.0x deadline (now + 40ms + 1000ms = +1040ms), 0.85x audio must still be audible!
	now = now.Add(1100 * time.Millisecond)
	if !clk.IsAudible() {
		t.Fatal("expected 0.85x utterance to still be audible at +1100ms")
	}

	// Natural end: IsStretched stays true through the 180ms acoustic decay tail, then false.
	clk.OnNaturalEnd(1)
	if !clk.IsStretched() {
		t.Fatal("expected IsStretched() == true during acoustic tail after OnNaturalEnd")
	}
	now = now.Add(40*time.Millisecond + 180*time.Millisecond + time.Millisecond)
	if clk.IsStretched() {
		t.Fatal("expected IsStretched() == false after acoustic tail expired")
	}

	// 1.5x: 900ms source -> 600ms wall time; OnStop(newEpoch, sourcePos) keeps exact source LastPlayedBeforeStop.
	clk.OnAudioQueuedWithRate(1, 21600, 24000, 1.5)
	snap = clk.Snapshot()
	if snap.QueuedDuration != 900*time.Millisecond {
		t.Fatalf("1.5x QueuedDuration = %v, want 900ms (source axis)", snap.QueuedDuration)
	}
	wantAudibleFast := now.Add(40*time.Millisecond + 600*time.Millisecond)
	if snap.EstimatedAudibleUntil != wantAudibleFast {
		t.Fatalf("1.5x audibleUntil = %v, want %v", snap.EstimatedAudibleUntil, wantAudibleFast)
	}
	// Stop with source position 750ms (> 600ms wall time, <= 900ms source queuedDur) must NOT be clipped to wall time!
	played := clk.OnStop(2, 750*time.Millisecond)
	if played != 750*time.Millisecond || clk.LastPlayedBeforeStop() != 750*time.Millisecond {
		t.Fatalf("1.5x OnStop(750ms) = %v (last=%v), want exact 750ms source duration", played, clk.LastPlayedBeforeStop())
	}
	// Source position beyond queuedDur clamps to queuedDur (900ms).
	clk.OnAudioQueuedWithRate(2, 21600, 24000, 1.5)
	if clamped := clk.OnStop(3, 1500*time.Millisecond); clamped != 900*time.Millisecond {
		t.Fatalf("1.5x OnStop(1500ms) = %v, want clamped 900ms", clamped)
	}

	// Invalid rate normalization clamps cleanly.
	clk.OnAudioQueuedWithRate(3, 24000, 24000, math.NaN())
	if clk.EffectiveRate() != 1.0 || clk.IsStretched() {
		t.Fatalf("NaN rate must normalize to 1.0 unstretched (rate=%v stretched=%v)", clk.EffectiveRate(), clk.IsStretched())
	}
	clk.OnAudioQueuedWithRate(3, 24000, 24000, 10.0)
	if clk.EffectiveRate() != 4.0 {
		t.Fatalf("rate 10.0 must clamp to 4.0, got %v", clk.EffectiveRate())
	}
}

func TestPlaybackClockRescaleRemaining(t *testing.T) {
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	clk := NewPlaybackClock(1, 40*time.Millisecond, 180*time.Millisecond, func() time.Time { return now })

	// Queue 1000ms at 1.0x -> audibleUntil = now + 1040ms.
	clk.OnAudioQueuedWithRate(1, 24000, 24000, 1.0)
	if clk.IsStretched() {
		t.Fatal("1.0x must not report stretched")
	}

	// Advance 400ms wall time with 400ms source heard, then switch mid-turn to 2.0x.
	now = now.Add(400 * time.Millisecond)
	clk.RescaleRemaining(1, 400*time.Millisecond, 2.0)
	// Remaining source = 600ms -> 300ms wall (heardSourcePos already excludes mixer latency).
	snap := clk.Snapshot()
	want := now.Add(300 * time.Millisecond)
	if snap.EstimatedAudibleUntil != want {
		t.Fatalf("rescale to 2.0x audibleUntil = %v, want %v", snap.EstimatedAudibleUntil, want)
	}
	if snap.TailSuppressionUntil != want.Add(180*time.Millisecond) {
		t.Fatalf("rescale to 2.0x tailUntil = %v, want %v", snap.TailSuppressionUntil, want.Add(180*time.Millisecond))
	}
	if !clk.IsStretched() || clk.EffectiveRate() != 2.0 {
		t.Fatalf("expected stretched at 2.0x (rate=%v stretched=%v)", clk.EffectiveRate(), clk.IsStretched())
	}

	// Slow down to 0.5x with 600ms source heard (400ms left -> 800ms wall).
	clk.RescaleRemaining(1, 600*time.Millisecond, 0.5)
	snap = clk.Snapshot()
	want = now.Add(800 * time.Millisecond)
	if snap.EstimatedAudibleUntil != want {
		t.Fatalf("rescale to 0.5x audibleUntil = %v, want %v", snap.EstimatedAudibleUntil, want)
	}

	// remSrc == 0 preserves full mixerLatency + tailSuppression.
	clk.RescaleRemaining(1, 1000*time.Millisecond, 1.5)
	snap = clk.Snapshot()
	wantMin := now.Add(40 * time.Millisecond)
	if snap.EstimatedAudibleUntil != wantMin {
		t.Fatalf("remSrc==0 audibleUntil = %v, want %v", snap.EstimatedAudibleUntil, wantMin)
	}

	// Stale epoch is ignored cleanly.
	clk.OnStop(2, 1000*time.Millisecond)
	clk.RescaleRemaining(1, 0, 0.85)
	if clk.EffectiveRate() != 1.5 {
		t.Fatalf("stale epoch RescaleRemaining mutated rate to %v, want 1.5", clk.EffectiveRate())
	}

	// Idle current epoch updates EffectiveRate without reopening speaking/audible deadlines.
	clk.RescaleRemaining(2, 0, 1.0)
	if clk.EffectiveRate() != 1.0 || clk.Snapshot().Speaking {
		t.Fatalf("idle RescaleRemaining(2) gave rate=%v speaking=%v, want 1.0 false", clk.EffectiveRate(), clk.Snapshot().Speaking)
	}
}
