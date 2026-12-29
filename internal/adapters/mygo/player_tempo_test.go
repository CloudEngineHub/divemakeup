package mygoadapter

import (
	"math"
	"testing"
	"time"
)

func TestEffectiveStreamingRateCurve(t *testing.T) {
	// Rates <= 1.0 always run at exact targetRate regardless of buffer depth.
	for _, r := range []float64{0.5, 0.85, 1.0} {
		if got := effectiveStreamingRate(r, 0, false); got != r {
			t.Fatalf("effectiveStreamingRate(%v, 0, false) = %v, want %v", r, got, r)
		}
	}

	// Once turnEnded is true, always run at full targetRate (no more network arrival risk).
	if got := effectiveStreamingRate(1.75, 50*time.Millisecond, true); got != 1.75 {
		t.Fatalf("turnEnded=true rate = %v, want 1.75", got)
	}

	// Below or at low-water mark during live stream: ease to 1.0x to prevent underrun skips.
	if got := effectiveStreamingRate(1.5, 0, false); got != 1.0 {
		t.Fatalf("empty buffer rate = %v, want 1.0", got)
	}
	if got := effectiveStreamingRate(1.5, tempoLowWater, false); got != 1.0 {
		t.Fatalf("low-water rate = %v, want 1.0", got)
	}

	// Midpoint between low-water and high-water interpolates smoothly to 1.25x.
	mid := (tempoLowWater + tempoHighWater) / 2
	if got := effectiveStreamingRate(1.5, mid, false); math.Abs(got-1.25) > 1e-6 {
		t.Fatalf("midpoint rate = %v, want 1.25", got)
	}

	// Above high-water mark: full target speed.
	if got := effectiveStreamingRate(1.5, tempoHighWater, false); got != 1.5 {
		t.Fatalf("high-water rate = %v, want 1.5", got)
	}
	if got := effectiveStreamingRate(1.75, 2*time.Second, false); got != 1.75 {
		t.Fatalf("high-buffer rate = %v, want 1.75", got)
	}
}

func TestStreamingPlayerSetPlaybackRateAndShortTurnFlush(t *testing.T) {
	sp, err := NewStreamingPlayer(24000, 1, 5*time.Second, 1)
	if err != nil {
		t.Fatalf("NewStreamingPlayer: %v", err)
	}
	defer sp.Close()

	// Seed clean playback reference history so discontinuity flag is observable.
	seed := make([]float32, 4800)
	sp.PlaybackReference().FeedPlayedFloat32(seed, 24000, 1, time.Now())
	if _, disc := sp.PlaybackReference().SnapshotInto(nil, 3200); disc {
		t.Fatal("expected clean PlaybackReference before rate change")
	}

	// Invalid / extreme rates clamp cleanly and default 1.0 disables pitch stretcher.
	sp.SetPlaybackRate(math.NaN())
	if sp.player.PreservesPitch() || sp.player.Speed() != 1.0 {
		t.Fatalf("NaN rate should reset to 1.0 without pitch stretch (pitch=%v speed=%v)", sp.player.PreservesPitch(), sp.player.Speed())
	}
	sp.SetPlaybackRate(1.5)
	if !sp.player.PreservesPitch() {
		t.Fatal("1.5x rate must enable MyGo native PreservesPitch")
	}
	if _, disc := sp.PlaybackReference().SnapshotInto(nil, 3200); !disc {
		t.Fatal("SetPlaybackRate(1.5) must mark discontinuity on PlaybackReference")
	}

	// Push a short 100ms utterance (< tempoPrebuffer 300ms):
	// neither Play() nor PlaybackClock may start until FinishTurn flushes it.
	shortPCM := make([]byte, 2400*2) // 100ms at 24kHz mono PCM16
	if err := sp.PushPCM16(1, shortPCM); err != nil {
		t.Fatalf("PushPCM16 short: %v", err)
	}
	if sp.Playing() {
		t.Fatal("100ms chunk at 1.5x should hold Play() briefly until prebuffer or FinishTurn")
	}
	if snap := sp.Clock().Snapshot(); snap.Speaking || snap.QueuedDuration != 0 || snap.EchoSuppressed {
		t.Fatalf("PlaybackClock must NOT start during prebuffer hold, got %+v", snap)
	}

	// Flush short utterance via FinishTurn: clock starts at 1.5x with 100ms source duration.
	sp.FinishTurn(1)
	if sp.player.Speed() != 1.5 {
		t.Fatalf("after FinishTurn, speed = %v, want 1.5", sp.player.Speed())
	}
	snap := sp.Clock().Snapshot()
	if !snap.Speaking || !snap.EchoSuppressed {
		t.Fatalf("after FinishTurn flush, PlaybackClock must be speaking and echo-suppressed: %+v", snap)
	}
	if snap.QueuedDuration != 100*time.Millisecond {
		t.Fatalf("after FinishTurn flush, QueuedDuration = %v, want 100ms (source axis)", snap.QueuedDuration)
	}
	if sp.Clock().EffectiveRate() != 1.5 || !sp.Clock().IsStretched() {
		t.Fatalf("expected clock rate=1.5 stretched=true, got rate=%v stretched=%v", sp.Clock().EffectiveRate(), sp.Clock().IsStretched())
	}

	posBefore := sp.Position()
	if err := sp.Interrupt(2); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	if got := sp.LastPlayedBeforeStop(); got > 100*time.Millisecond || got < 0 {
		t.Fatalf("LastPlayedBeforeStop = %v, want in [0, 100ms] (posBefore=%v)", got, posBefore)
	}

	// Interrupting during prebuffer hold clears pending frames without starting phantom clock suppression.
	if err := sp.PushPCM16(2, shortPCM); err != nil {
		t.Fatalf("PushPCM16 epoch 2 short: %v", err)
	}
	if sp.Playing() || sp.Clock().Snapshot().Speaking {
		t.Fatal("epoch 2 prebuffer hold must stay paused with idle clock")
	}
	if err := sp.Interrupt(3); err != nil {
		t.Fatalf("Interrupt(3): %v", err)
	}
	if sp.Clock().Snapshot().QueuedDuration != 0 || sp.LastPlayedBeforeStop() != 0 {
		t.Fatalf("Interrupt during prebuffer should leave queued=0 played=0, got queued=%v played=%v", sp.Clock().Snapshot().QueuedDuration, sp.LastPlayedBeforeStop())
	}

	sp.SetPlaybackRate(1.0)
	if sp.player.PreservesPitch() || sp.player.Speed() != 1.0 {
		t.Fatalf("resetting to 1.0 must disable PreservesPitch (pitch=%v speed=%v)", sp.player.PreservesPitch(), sp.player.Speed())
	}
}
