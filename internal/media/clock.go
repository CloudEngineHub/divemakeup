package media

import (
	"math"
	"sync"
	"time"
)

const (
	// DefaultMixerLatency matches MyGo audio.LatencyInteractive (~40ms output pre-mix).
	DefaultMixerLatency = 40 * time.Millisecond

	// DefaultEchoTailSuppression adds a conservative acoustic room-decay window after speaker
	// output finishes so hands-free EchoGate does not trigger false self-barge-in.
	DefaultEchoTailSuppression = 180 * time.Millisecond

	// PositionUnavailable instructs PlaybackClock.OnStop to fall back to monotonic wall-clock
	// elapsed time when a mixer position cannot be queried. A zero duration (0) is treated as
	// an authoritative "nothing heard yet" reading rather than falling back to wall time.
	PositionUnavailable time.Duration = -1
)

// PlaybackClockSnapshot is a PII-free monotonic snapshot of audible speaker state.
type PlaybackClockSnapshot struct {
	Epoch                 uint64
	Speaking              bool
	Audible               bool
	EchoSuppressed        bool
	QueuedDuration        time.Duration
	LastPlayedBeforeStop  time.Duration
	EstimatedAudibleUntil time.Time
	TailSuppressionUntil  time.Time
}

// PlaybackClock maintains independent audible timelines for streaming speech and UI cue chimes
// (Codex P0-09 & M1 §3.2), combining them via max() so interrupting speech never truncates a
// still-playing chime's suppression window and overlapping chimes do not stack serially onto speech.
type PlaybackClock struct {
	mu              sync.RWMutex
	nowFn           func() time.Time
	mixerLatency    time.Duration
	tailSuppression time.Duration

	epoch                uint64
	speaking             bool
	turnStartedAt        time.Time
	queuedDur            time.Duration
	effectiveRate        float64
	speechAudibleUntil   time.Time
	speechTailUntil      time.Time
	chimeAudibleUntil    time.Time
	chimeTailUntil       time.Time
	lastPlayedBeforeStop time.Duration
}

// normalizePlaybackRate clamps playback rate to [0.25, 4.0], mapping <=0/NaN/Inf to 1.0.
func normalizePlaybackRate(rate float64) float64 {
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 1.0
	}
	if rate < 0.25 {
		return 0.25
	}
	if rate > 4.0 {
		return 4.0
	}
	return rate
}

func wallDurationForRate(sourceDur time.Duration, eff float64) time.Duration {
	if sourceDur <= 0 {
		return 0
	}
	return time.Duration(math.Round(float64(sourceDur) / eff))
}

// NewPlaybackClock creates a monotonic audible output clock starting at initialEpoch.
func NewPlaybackClock(initialEpoch uint64, mixerLatency, tailSuppression time.Duration, nowFn func() time.Time) *PlaybackClock {
	if mixerLatency <= 0 {
		mixerLatency = DefaultMixerLatency
	}
	if tailSuppression <= 0 {
		tailSuppression = DefaultEchoTailSuppression
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PlaybackClock{
		nowFn:           nowFn,
		mixerLatency:    mixerLatency,
		tailSuppression: tailSuppression,
		epoch:           initialEpoch,
		effectiveRate:   1.0,
	}
}

// OnAudioQueued advances the speech audible deadline at 1.0x rate when frames for epoch are queued.
// Stale-epoch calls (epoch == 0 || epoch != current) are ignored cleanly.
func (c *PlaybackClock) OnAudioQueued(epoch uint64, frames int, sampleRate int) {
	c.OnAudioQueuedWithRate(epoch, frames, sampleRate, 1.0)
}

// OnAudioQueuedWithRate keeps queuedDur strictly in source-frame duration (matching MyGo's
// WSOLA st.tags source Position()) while scaling the wall-clock audible and echo-tail deadlines
// by sourceDur / effectiveRate so rates < 1.0 elongate and rates > 1.0 shorten wall time.
func (c *PlaybackClock) OnAudioQueuedWithRate(epoch uint64, frames, sampleRate int, effectiveRate float64) {
	if epoch == 0 || frames <= 0 || sampleRate <= 0 {
		return
	}
	sourceDur := time.Duration(int64(frames) * int64(time.Second) / int64(sampleRate))
	if sourceDur <= 0 {
		return
	}
	eff := normalizePlaybackRate(effectiveRate)
	wallDur := wallDurationForRate(sourceDur, eff)

	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return
	}
	now := c.nowFn()
	if !c.speaking {
		c.speaking = true
		c.turnStartedAt = now
	}
	c.queuedDur += sourceDur
	c.effectiveRate = eff

	base := now.Add(c.mixerLatency)
	if c.speechAudibleUntil.After(base) {
		base = c.speechAudibleUntil
	}
	c.speechAudibleUntil = base.Add(wallDur)
	c.speechTailUntil = c.speechAudibleUntil.Add(c.tailSuppression)
}

// RescaleRemaining re-anchors the remaining wall-clock audible and echo-tail deadlines when
// effective playback speed changes mid-turn, using heardSourcePos on the source-frame axis.
func (c *PlaybackClock) RescaleRemaining(epoch uint64, heardSourcePos time.Duration, newEffectiveRate float64) {
	if epoch == 0 {
		return
	}
	eff := normalizePlaybackRate(newEffectiveRate)

	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return
	}
	c.effectiveRate = eff
	if !c.speaking {
		return
	}
	if heardSourcePos < 0 {
		heardSourcePos = 0
	}
	remSrc := c.queuedDur - heardSourcePos
	if remSrc < 0 {
		remSrc = 0
	}
	now := c.nowFn()
	// heardSourcePos (MyGo player.Position) is already the heard output position, so avoid
	// double-adding mixerLatency onto remaining wall duration; keep mixerLatency only as a floor.
	minAudible := now.Add(c.mixerLatency)
	targetAudible := now.Add(wallDurationForRate(remSrc, eff))
	if targetAudible.Before(minAudible) {
		targetAudible = minAudible
	}
	c.speechAudibleUntil = targetAudible
	c.speechTailUntil = c.speechAudibleUntil.Add(c.tailSuppression)
}

// EffectiveRate returns the current normalized playback rate (1.0 when idle/unset).
func (c *PlaybackClock) EffectiveRate() float64 {
	if c == nil {
		return 1.0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.effectiveRate <= 0 {
		return 1.0
	}
	return c.effectiveRate
}

// IsStretched reports whether pitch-preserving non-1.0x time stretching is active during the
// current speech utterance or its acoustic decay tail.
func (c *PlaybackClock) IsStretched() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if math.Abs(c.effectiveRate-1.0) < 0.01 {
		return false
	}
	if c.speaking {
		return true
	}
	return !c.speechTailUntil.IsZero() && c.nowFn().Before(c.speechTailUntil)
}

// OnChimePlayed updates the independent chime audible/echo-suppression timeline so UI cues
// overlap speech cleanly via max() without inflating speech duration or being cut by speech Stop().
func (c *PlaybackClock) OnChimePlayed(dur time.Duration) {
	if dur <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.nowFn()
	chimeEnd := now.Add(c.mixerLatency + dur)
	if chimeEnd.After(c.chimeAudibleUntil) {
		c.chimeAudibleUntil = chimeEnd
	}
	tail := chimeEnd.Add(c.tailSuppression)
	if tail.After(c.chimeTailUntil) {
		c.chimeTailUntil = tail
	}
}

// OnStop records heard playback duration, advances epoch monotonically, truncates ONLY the
// speech audible deadline to the hardware mixer tail, and leaves any active chime timeline intact.
// A mixerPosition >= 0 is authoritative (including 0 = unheard); pass PositionUnavailable (-1)
// to fall back to monotonic elapsed time clamped by queuedDur.
func (c *PlaybackClock) OnStop(newEpoch uint64, mixerPosition time.Duration) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.nowFn()
	var played time.Duration
	if mixerPosition >= 0 {
		played = mixerPosition
	} else if c.speaking && !c.turnStartedAt.IsZero() {
		elapsed := now.Sub(c.turnStartedAt)
		if elapsed > 0 {
			played = min(elapsed, c.queuedDur)
		}
	}
	if played < 0 {
		played = 0
	}
	if c.queuedDur > 0 && played > c.queuedDur {
		played = c.queuedDur
	}

	if newEpoch > c.epoch {
		c.epoch = newEpoch
	}
	c.lastPlayedBeforeStop = played
	wasSpeechAudible := c.speaking || now.Before(c.speechAudibleUntil)
	c.speaking = false
	c.turnStartedAt = time.Time{}
	c.queuedDur = 0

	if wasSpeechAudible {
		// Hardware mixer holds at most mixerLatency of already-mixed speech samples after Stop().
		stopAudible := now.Add(c.mixerLatency)
		if c.speechAudibleUntil.IsZero() || stopAudible.Before(c.speechAudibleUntil) {
			c.speechAudibleUntil = stopAudible
		}
		c.speechTailUntil = c.speechAudibleUntil.Add(c.tailSuppression)
	}
	return played
}

// OnNaturalEnd marks natural speech playback completion for epoch without truncating acoustic decay tail.
func (c *PlaybackClock) OnNaturalEnd(epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return
	}
	now := c.nowFn()
	c.speaking = false
	c.turnStartedAt = time.Time{}
	c.queuedDur = 0
	if c.speechAudibleUntil.After(now.Add(c.mixerLatency)) {
		c.speechAudibleUntil = now.Add(c.mixerLatency)
	}
	c.speechTailUntil = c.speechAudibleUntil.Add(c.tailSuppression)
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (c *PlaybackClock) combinedDeadlinesLocked() (audibleUntil, tailUntil time.Time) {
	return maxTime(c.speechAudibleUntil, c.chimeAudibleUntil), maxTime(c.speechTailUntil, c.chimeTailUntil)
}

// IsAudible reports whether Dive Makeup audio (TTS or chime) is currently estimated to be audible.
func (c *PlaybackClock) IsAudible() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	audibleUntil, _ := c.combinedDeadlinesLocked()
	return !audibleUntil.IsZero() && c.nowFn().Before(audibleUntil)
}

// IsEchoSuppressed reports whether hands-free EchoGate should suppress mic energy as speaker tail.
func (c *PlaybackClock) IsEchoSuppressed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, tailUntil := c.combinedDeadlinesLocked()
	return !tailUntil.IsZero() && c.nowFn().Before(tailUntil)
}

// IsSpeechEchoSuppressedWithExtraTail reports whether the speech output timeline (ignoring
// short UI chimes) is currently speaking or within its speech echo-decay tail extended by extra.
// Negative extra clamps to 0.
func (c *PlaybackClock) IsSpeechEchoSuppressedWithExtraTail(extra time.Duration) bool {
	if c == nil {
		return false
	}
	if extra < 0 {
		extra = 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.speaking {
		return true
	}
	if c.speechTailUntil.IsZero() {
		return false
	}
	return c.nowFn().Before(c.speechTailUntil.Add(extra))
}

// LastPlayedBeforeStop returns the recorded heard duration from the most recent OnStop call.
func (c *PlaybackClock) LastPlayedBeforeStop() time.Duration {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastPlayedBeforeStop
}

// Snapshot returns a point-in-time non-PII view of the audible clock state.
func (c *PlaybackClock) Snapshot() PlaybackClockSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	now := c.nowFn()
	audibleUntil, tailUntil := c.combinedDeadlinesLocked()
	return PlaybackClockSnapshot{
		Epoch:                 c.epoch,
		Speaking:              c.speaking,
		Audible:               !audibleUntil.IsZero() && now.Before(audibleUntil),
		EchoSuppressed:        !tailUntil.IsZero() && now.Before(tailUntil),
		QueuedDuration:        c.queuedDur,
		LastPlayedBeforeStop:  c.lastPlayedBeforeStop,
		EstimatedAudibleUntil: audibleUntil,
		TailSuppressionUntil:  tailUntil,
	}
}
