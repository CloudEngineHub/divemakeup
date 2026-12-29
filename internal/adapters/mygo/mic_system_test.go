package mygoadapter

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"

	"github.com/web-casa/divemakeup/internal/media"
)

type fixedSampleStream struct {
	format  audiocapture.Format
	sample  float32
	chunks  int
	sent    int
	delay   time.Duration
	failErr error
	onRead  func()
	closed  atomic.Bool
}

func (s *fixedSampleStream) Format() audiocapture.Format { return s.format }
func (s *fixedSampleStream) Close() error {
	s.closed.Store(true)
	return nil
}
func (s *fixedSampleStream) Read(dst []float32) (int, error) {
	if s.closed.Load() {
		return 0, io.EOF
	}
	if s.failErr != nil {
		return 0, s.failErr
	}
	if s.chunks > 0 && s.sent >= s.chunks {
		return 0, io.EOF
	}
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	n := min(len(dst), 320)
	for i := 0; i < n; i++ {
		dst[i] = s.sample
	}
	s.sent++
	if s.onRead != nil {
		s.onRead()
	}
	return n, nil
}

func TestSaturateAddAndSystemRingBuffer(t *testing.T) {
	if got := saturateAddPCM16(20000, 20000); got != 32767 {
		t.Fatalf("positive clamp got %d, want 32767", got)
	}
	if got := saturateAddPCM16(-20000, -20000); got != -32768 {
		t.Fatalf("negative clamp got %d, want -32768", got)
	}
	if got := saturateAddPCM16(1234, -234); got != 1000 {
		t.Fatalf("normal sum got %d, want 1000", got)
	}

	// Verify bounded ring buffer retains the newest cap samples in FIFO order and mixes with saturation.
	mc := &MicCapturer{
		sysBuf: make([]int16, 4),
	}
	// Push 6 samples -> oldest 2 (0.1, 0.2) dropped, keeping [0.3, 0.7, -0.7, 0.0].
	mc.pushSystemSamples([]float32{0.1, 0.2, 0.3, 0.7, -0.7, 0.0})
	if mc.sysLen != 4 {
		t.Fatalf("sysLen = %d, want 4", mc.sysLen)
	}
	dst := make([]byte, 8)
	micInputs := []int16{1000, 20000, -20000, 500}
	for i, s := range micInputs {
		binary.LittleEndian.PutUint16(dst[i*2:i*2+2], uint16(s))
	}
	mc.mixWithSystemSamples(dst, 4)

	want0 := saturateAddPCM16(1000, float32ToInt16Sample(0.3))
	want1 := int16(32767)  // 20000 + ~22937 saturates
	want2 := int16(-32768) // -20000 + ~-22937 saturates
	want3 := int16(500)    // 500 + 0
	wants := []int16{want0, want1, want2, want3}
	for i, w := range wants {
		got := int16(binary.LittleEndian.Uint16(dst[i*2 : i*2+2]))
		if got != w {
			t.Fatalf("sample[%d] = %d, want %d", i, got, w)
		}
	}
	if mc.sysLen != 0 {
		t.Fatalf("expected sysLen=0 after pop, got %d", mc.sysLen)
	}
}

func TestMicCapturerIncludeSystemAudioMixingAndDegradation(t *testing.T) {
	// 1. DeviceID smuggling MUST remain rejected even with IncludeSystemAudio=true.
	smuggleBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.1, chunks: 1}, nil
		},
	)
	if _, err := NewMicCapturer(MicOptions{
		DeviceID:           "system",
		IncludeSystemAudio: true,
		Backend:            smuggleBackend,
	}); !errors.Is(err, ErrDisallowedAudioDevice) {
		t.Fatalf("expected ErrDisallowedAudioDevice for DeviceID=system even with IncludeSystemAudio=true, got %v", err)
	}

	if !systemAudioAllowedOnBuild() {
		// Store builds MUST ignore IncludeSystemAudio and keep SystemAudio=false.
		var sawSys atomic.Bool
		storeBackend := audiocapture.NewFakeBackend(
			[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if req.SystemAudio {
					sawSys.Store(true)
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.25, chunks: 2}, nil
			},
		)
		mc, err := NewMicCapturer(MicOptions{
			SampleRate:         16000,
			FrameDuration:      20 * time.Millisecond,
			IncludeSystemAudio: true,
			Backend:            storeBackend,
		})
		if err != nil {
			t.Fatalf("store NewMicCapturer failed: %v", err)
		}
		defer mc.Close()
		if err := mc.Start(1); err != nil {
			t.Fatalf("store Start failed: %v", err)
		}
		select {
		case <-mc.Frames():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for store mic frame")
		}
		if sawSys.Load() {
			t.Fatal("store build must NEVER open SystemAudio stream")
		}
		return
	}

	// 2. Direct build: mic (+0.6) + system (+0.6) saturates to 32767.
	var micOpens, sysOpens atomic.Int32
	var sysClosed, micClosed atomic.Bool
	sysStream := &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.6, chunks: 20, delay: 2 * time.Millisecond}
	micStream := &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.6, chunks: 10, delay: 10 * time.Millisecond}
	mixBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				sysOpens.Add(1)
				return sysStream, nil
			}
			micOpens.Add(1)
			return micStream, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            mixBackend,
	})
	if err != nil {
		t.Fatalf("NewMicCapturer mix failed: %v", err)
	}
	if err := mc.Start(2); err != nil {
		t.Fatalf("Start(2): %v", err)
	}
	if micOpens.Load() != 1 || sysOpens.Load() != 1 {
		t.Fatalf("expected 1 mic open and 1 sys open after Start, got mic=%d sys=%d", micOpens.Load(), sysOpens.Load())
	}

	var sawSaturated bool
	deadline := time.After(2 * time.Second)
	for i := 0; i < 6 && !sawSaturated; i++ {
		select {
		case fr := <-mc.Frames():
			if fr.Epoch != 2 || len(fr.PCM16) != 640 {
				t.Fatalf("unexpected frame: epoch=%d len=%d", fr.Epoch, len(fr.PCM16))
			}
			for j := 0; j < len(fr.PCM16); j += 2 {
				v := int16(binary.LittleEndian.Uint16(fr.PCM16[j : j+2]))
				if v >= 32760 {
					sawSaturated = true
					break
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for mixed frame")
		}
	}
	if !sawSaturated {
		t.Fatal("expected mixed mic(+0.6)+system(+0.6) PCM16 frame to saturate near 32767")
	}
	if _, err := mc.StopAndCommit(); err != nil {
		t.Fatalf("StopAndCommit: %v", err)
	}
	if err := mc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	sysClosed.Store(sysStream.closed.Load())
	micClosed.Store(micStream.closed.Load())
	if !sysClosed.Load() || !micClosed.Load() {
		t.Fatalf("expected both streams closed, got micClosed=%v sysClosed=%v", micClosed.Load(), sysClosed.Load())
	}

	// 3. Direct build: graceful degradation when system loopback fails to open on Start.
	noticeCh := make(chan error, 1)
	degradeBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return nil, errors.New("system audio permission denied")
			}
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.25, chunks: 3}, nil
		},
	)
	dmc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            degradeBackend,
		OnSystemAudioNotice: func(err error) {
			select {
			case noticeCh <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("expected graceful degrade when system loopback open fails, got %v", err)
	}
	defer dmc.Close()
	if err := dmc.Start(3); err != nil {
		t.Fatalf("degraded Start(3): %v", err)
	}
	select {
	case <-noticeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected OnSystemAudioNotice to fire on loopback open failure")
	}
	dmc.WaitCallbacks()
	select {
	case fr := <-dmc.Frames():
		if fr.Epoch != 3 || len(fr.PCM16) != 640 || media.PCM16RMSLevel(fr.PCM16) < 0.20 {
			t.Fatalf("unexpected degraded mic frame: epoch=%d len=%d rms=%.4f", fr.Epoch, len(fr.PCM16), media.PCM16RMSLevel(fr.PCM16))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for degraded mic-only frame")
	}

	// 4. Direct build: mic-less fallback (system-audio-only mode when mic open fails on Start).
	sysOnlyBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if !req.SystemAudio {
				return nil, errors.New("no microphone device available")
			}
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.3, chunks: 3}, nil
		},
	)
	smc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            sysOnlyBackend,
	})
	if err != nil {
		t.Fatalf("expected system-audio-only fallback when mic open fails, got %v", err)
	}
	defer smc.Close()
	if err := smc.Start(4); err != nil {
		t.Fatalf("sysOnly Start(4): %v", err)
	}
	if !smc.sysOnly.Load() {
		t.Fatal("expected sysOnly=true in mic-less fallback after Start")
	}
	select {
	case fr := <-smc.Frames():
		if fr.Epoch != 4 || len(fr.PCM16) != 640 || media.PCM16RMSLevel(fr.PCM16) < 0.25 {
			t.Fatalf("unexpected sysOnly frame: epoch=%d len=%d rms=%.4f", fr.Epoch, len(fr.PCM16), media.PCM16RMSLevel(fr.PCM16))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sysOnly frame")
	}
	if _, err := smc.StopAndCommit(); err != nil {
		t.Fatalf("sysOnly StopAndCommit: %v", err)
	}

	// 5. Direct build: runtime system-audio error degrades cleanly without stopping mic.
	runtimeNotice := make(chan error, 1)
	runtimeBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return &fixedSampleStream{format: audiocapture.PresetSpeech, failErr: errors.New("tap revoked")}, nil
			}
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.25, chunks: 5, delay: 5 * time.Millisecond}, nil
		},
	)
	rmc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            runtimeBackend,
		OnSystemAudioNotice: func(err error) {
			select {
			case runtimeNotice <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("runtime degrade NewMicCapturer: %v", err)
	}
	defer rmc.Close()
	if err := rmc.Start(5); err != nil {
		t.Fatalf("runtime degrade Start(5): %v", err)
	}
	select {
	case <-runtimeNotice:
	case <-time.After(2 * time.Second):
		t.Fatal("expected runtime OnSystemAudioNotice")
	}
	select {
	case fr := <-rmc.Frames():
		if fr.Epoch != 5 || len(fr.PCM16) != 640 {
			t.Fatalf("unexpected post-degrade mic frame: epoch=%d len=%d", fr.Epoch, len(fr.PCM16))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected mic frames to continue after runtime system-audio error")
	}
	rmc.WaitCallbacks()
}

func TestMicCapturerLiveSetIncludeSystemAudioAndJitterCap(t *testing.T) {
	if got := systemJitterBufferCap(16000, 20*time.Millisecond); got != 3200 {
		t.Fatalf("systemJitterBufferCap(16000, 20ms) = %d, want 3200 (200ms)", got)
	}
	if !systemAudioAllowedOnBuild() {
		mc, err := NewMicCapturer(MicOptions{
			SampleRate:         16000,
			FrameDuration:      20 * time.Millisecond,
			IncludeSystemAudio: false,
			Backend: audiocapture.NewFakeBackend(
				[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
				func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
					if req.SystemAudio {
						t.Fatal("store build must never open system audio stream")
					}
					return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.1, chunks: 5}, nil
				},
			),
		})
		if err != nil {
			t.Fatalf("store NewMicCapturer: %v", err)
		}
		defer mc.Close()
		mc.SetIncludeSystemAudio(true)
		if mc.includeSystemAudio.Load() {
			t.Fatal("store build SetIncludeSystemAudio(true) must stay false")
		}
		return
	}

	var sysClosed atomic.Bool
	var sysOpens atomic.Int32
	backend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				sysOpens.Add(1)
				return &closeTrackStream{
					inner:  &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.6, chunks: 1000, delay: 2 * time.Millisecond},
					closed: &sysClosed,
				}, nil
			}
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.1, chunks: 1000, delay: 4 * time.Millisecond}, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            backend,
	})
	if err != nil {
		t.Fatalf("NewMicCapturer: %v", err)
	}
	defer mc.Close()

	mc.sysMu.Lock()
	bufCap := len(mc.sysBuf)
	mc.sysMu.Unlock()
	if bufCap > 16000/5 {
		t.Fatalf("sysBuf capacity = %d, want <= %d (200ms)", bufCap, 16000/5)
	}

	if err := mc.Start(1); err != nil {
		t.Fatalf("Start(1): %v", err)
	}
	// Confirm at least one mixed frame contains elevated RMS from system audio (+0.6) over mic (+0.1).
	var sawMixed bool
	deadline := time.After(2 * time.Second)
	for i := 0; i < 10 && !sawMixed; i++ {
		select {
		case fr := <-mc.Frames():
			if fr.RMS > 0.35 {
				sawMixed = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for mixed frame")
		}
	}
	if !sawMixed {
		t.Fatal("expected mixed mic(+0.1)+system(+0.6) frame with RMS > 0.35")
	}

	// Pre-seed residual buffer and toggle OFF live while running.
	mc.pushSystemSamples([]float32{0.8, 0.8, 0.8})
	mc.SetIncludeSystemAudio(false)

	mc.sysMu.Lock()
	remLen := mc.sysLen
	mc.sysMu.Unlock()
	if remLen != 0 {
		t.Fatalf("sysLen after live SetIncludeSystemAudio(false) = %d, want 0", remLen)
	}
	if !sysClosed.Load() {
		t.Fatal("expected system audio stream to be closed on live SetIncludeSystemAudio(false)")
	}
	// Drain any frames already queued before SetIncludeSystemAudio(false), then verify subsequent frames are mic-only (~0.1).
	mc.drainQueue()
	select {
	case fr := <-mc.Frames():
		if fr.RMS > 0.2 {
			t.Fatalf("expected mic-only frame after live disable (RMS <= 0.2), got RMS=%.4f", fr.RMS)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-disable mic-only frame")
	}

	// Toggle back ON live while running -> opens a second system stream and resumes mixing.
	sysClosed.Store(false)
	mc.SetIncludeSystemAudio(true)
	if sysOpens.Load() < 2 {
		t.Fatalf("expected live SetIncludeSystemAudio(true) to reopen system stream, opens=%d", sysOpens.Load())
	}
	var sawResumed bool
	deadline = time.After(2 * time.Second)
	for i := 0; i < 15 && !sawResumed; i++ {
		select {
		case fr := <-mc.Frames():
			if fr.RMS > 0.35 {
				sawResumed = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for resumed mixed frame")
		}
	}
	if !sawResumed {
		t.Fatal("expected resumed mixed frame (RMS > 0.35) after live SetIncludeSystemAudio(true)")
	}
}

type closeTrackStream struct {
	inner  *fixedSampleStream
	closed *atomic.Bool
}

func (c *closeTrackStream) Format() audiocapture.Format { return c.inner.Format() }
func (c *closeTrackStream) Read(dst []float32) (int, error) {
	return c.inner.Read(dst)
}
func (c *closeTrackStream) Close() error {
	c.closed.Store(true)
	return c.inner.Close()
}

func TestMicCapturerRecoverTransientResetsSysBuf(t *testing.T) {
	var opens atomic.Int32
	backend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.0, chunks: 100, delay: 10 * time.Millisecond}, nil
			}
			opens.Add(1)
			return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.05, chunks: 100, delay: 10 * time.Millisecond}, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:       16000,
		FrameDuration:    20 * time.Millisecond,
		RecoveryBackoffs: []time.Duration{1 * time.Millisecond},
		Backend:          backend,
	})
	if err != nil {
		t.Fatalf("NewMicCapturer: %v", err)
	}
	defer mc.Close()
	if err := mc.Start(7); err != nil {
		t.Fatalf("Start(7): %v", err)
	}
	mc.sysMu.Lock()
	mc.sysBuf = make([]int16, 3200)
	mc.sysMu.Unlock()
	mc.pushSystemSamples([]float32{0.5, 0.5, 0.5, 0.5})
	mc.sysMu.Lock()
	before := mc.sysLen
	mc.sysMu.Unlock()
	if before != 4 {
		t.Fatalf("expected seeded sysLen=4, got %d", before)
	}

	mc.onRecorderError(errors.New("AUDCLNT_E_DEVICE_INVALIDATED"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mc.Stats().RecoveredCount >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if mc.Stats().RecoveredCount < 1 {
		t.Fatalf("expected transient recovery to succeed, stats=%+v opens=%d", mc.Stats(), opens.Load())
	}
	mc.sysMu.Lock()
	after := mc.sysLen
	mc.sysMu.Unlock()
	if after != 0 {
		t.Fatalf("expected sysBuf reset on transient recovery (sysLen=0), got %d", after)
	}
}

func TestMicCapturerIsSysOnly(t *testing.T) {
	normalMC, err := NewMicCapturer(MicOptions{
		SampleRate:    16000,
		FrameDuration: 20 * time.Millisecond,
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.1, chunks: 2}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("normal NewMicCapturer: %v", err)
	}
	defer normalMC.Close()
	if normalMC.IsSysOnly() {
		t.Fatal("normal mic capturer must report IsSysOnly() == false")
	}
	if !systemAudioAllowedOnBuild() {
		return
	}
	sysOnlyMC, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if !req.SystemAudio {
					return nil, errors.New("no microphone device")
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.2, chunks: 2}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("sysOnly NewMicCapturer: %v", err)
	}
	defer sysOnlyMC.Close()
	if err := sysOnlyMC.Start(1); err != nil {
		t.Fatalf("sysOnly Start(1): %v", err)
	}
	if !sysOnlyMC.IsSysOnly() {
		t.Fatal("mic-less fallback capturer must report IsSysOnly() == true after Start")
	}
}

func TestMicCapturerDisableSystemAudioDrainsFramesAndHandlesNoAudioSource(t *testing.T) {
	// Empty capturer with neither mic nor system recorder must fail closed with ErrNoAudioSource.
	framer, err := media.NewPCMFramer(16000, 1, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("NewPCMFramer: %v", err)
	}
	emptyMC := &MicCapturer{
		opts:    MicOptions{SampleRate: 16000, FrameDuration: 20 * time.Millisecond},
		framer:  framer,
		frameCh: make(chan MicFrame, 4),
	}
	if err := emptyMC.Start(1); !errors.Is(err, ErrNoAudioSource) {
		t.Fatalf("expected ErrNoAudioSource when no audio source is available, got %v", err)
	}
	if emptyMC.Stats().ActiveEpoch != 0 || emptyMC.IsSysOnly() {
		t.Fatalf("expected reset epoch/sysOnly after ErrNoAudioSource, stats=%+v sysOnly=%v", emptyMC.Stats(), emptyMC.IsSysOnly())
	}

	if !systemAudioAllowedOnBuild() {
		return
	}

	// 1. Disabling system audio while running in mic+system mode ([A6]) resets ONLY sysBuf,
	// preserving queued mic frames in frameCh and in-flight partial samples in framer.
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if req.SystemAudio {
					return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.7, chunks: 1000, delay: 4 * time.Millisecond}, nil
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.05, chunks: 1000, delay: 4 * time.Millisecond}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("NewMicCapturer mix: %v", err)
	}
	defer mc.Close()
	if err := mc.Start(1); err != nil {
		t.Fatalf("Start(1): %v", err)
	}
	// Seed a queued mic frame, partial framer samples, and buffered system samples.
	mc.drainQueue()
	mc.frameCh <- MicFrame{Epoch: 1, PCM16: make([]byte, 640), RMS: 0.15}
	mc.framerMu.Lock()
	mc.framer.Reset()
	mc.framer.PushFloat32([]float32{0.2, 0.2, 0.2}, func([]byte) {})
	pendingBefore := mc.framer.PendingBytes()
	mc.framerMu.Unlock()
	mc.pushSystemSamples([]float32{0.8, 0.8, 0.8})
	mc.SetIncludeSystemAudio(false)

	if len(mc.frameCh) < 1 {
		t.Fatalf("expected queued mic frame preserved on mixed-mode SetIncludeSystemAudio(false), got len=%d", len(mc.frameCh))
	}
	mc.framerMu.Lock()
	pendingAfter := mc.framer.PendingBytes()
	mc.framerMu.Unlock()
	if pendingAfter < pendingBefore {
		t.Fatalf("expected in-flight framer samples preserved on mixed-mode SetIncludeSystemAudio(false): before=%d after=%d", pendingBefore, pendingAfter)
	}
	mc.sysMu.Lock()
	sysLen := mc.sysLen
	mc.sysMu.Unlock()
	if sysLen != 0 || mc.sysRecPtr.Load() != nil || mc.IsSysOnly() {
		t.Fatalf("expected sys buffer/recorder/sysOnly cleared, sysLen=%d sysRec=%v sysOnly=%v", sysLen, mc.sysRecPtr.Load(), mc.IsSysOnly())
	}

	// 2. Idle sysOnly with no mic -> SetIncludeSystemAudio(false) clears sysOnly and subsequent Start fails closed.
	idleSysOnly, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if !req.SystemAudio {
					return nil, errors.New("no microphone device")
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.3, chunks: 10}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("idle sysOnly NewMicCapturer: %v", err)
	}
	defer idleSysOnly.Close()
	if err := idleSysOnly.Start(2); err != nil {
		t.Fatalf("idle sysOnly Start(2): %v", err)
	}
	if !idleSysOnly.IsSysOnly() {
		t.Fatal("expected sysOnly=true after Start(2)")
	}
	if _, err := idleSysOnly.StopAndCommit(); err != nil {
		t.Fatalf("idle sysOnly StopAndCommit: %v", err)
	}
	idleSysOnly.SetIncludeSystemAudio(false)
	if idleSysOnly.IsSysOnly() || idleSysOnly.sysRecPtr.Load() != nil {
		t.Fatalf("expected sysOnly cleared after disable, sysOnly=%v sysRec=%v", idleSysOnly.IsSysOnly(), idleSysOnly.sysRecPtr.Load())
	}
	if err := idleSysOnly.Start(2); err == nil {
		t.Fatal("expected Start error after disabling sysOnly with no mic")
	}
	if idleSysOnly.Stats().ActiveEpoch != 0 || idleSysOnly.IsSysOnly() {
		t.Fatalf("expected stopped state after failed restart, stats=%+v sysOnly=%v", idleSysOnly.Stats(), idleSysOnly.IsSysOnly())
	}

	// 3. Running sysOnly with no mic -> SetIncludeSystemAudio(false) triggers terminal error and clears state.
	errCh := make(chan error, 1)
	runSysOnly, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		OnError: func(err error) {
			select {
			case errCh <- err:
			default:
			}
		},
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if !req.SystemAudio {
					return nil, errors.New("no microphone device")
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.3, chunks: 100, delay: 4 * time.Millisecond}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("running sysOnly NewMicCapturer: %v", err)
	}
	defer runSysOnly.Close()
	if err := runSysOnly.Start(3); err != nil {
		t.Fatalf("running sysOnly Start(3): %v", err)
	}
	runSysOnly.SetIncludeSystemAudio(false)
	select {
	case gotErr := <-errCh:
		if gotErr == nil {
			t.Fatal("expected non-nil terminal error via OnError")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnError when disabling sysOnly with no mic")
	}
	if runSysOnly.Stats().ActiveEpoch != 0 || runSysOnly.IsSysOnly() || runSysOnly.sysRecPtr.Load() != nil {
		t.Fatalf("expected stopped state after terminal error, stats=%+v sysOnly=%v sysRec=%v", runSysOnly.Stats(), runSysOnly.IsSysOnly(), runSysOnly.sysRecPtr.Load())
	}
	runSysOnly.WaitCallbacks()

	// 4. Running sysOnly where a microphone becomes available on disable -> starts mic seamlessly.
	var allowMic atomic.Bool
	var micErrCh = make(chan error, 1)
	handoffMC, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		OnError: func(err error) {
			select {
			case micErrCh <- err:
			default:
			}
		},
		Backend: audiocapture.NewFakeBackend(
			[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
			func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
				if req.SystemAudio {
					return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.6, chunks: 100, delay: 4 * time.Millisecond}, nil
				}
				if !allowMic.Load() {
					return nil, errors.New("mic temporarily absent")
				}
				return &fixedSampleStream{format: audiocapture.PresetSpeech, sample: 0.12, chunks: 100, delay: 4 * time.Millisecond}, nil
			},
		),
	})
	if err != nil {
		t.Fatalf("handoff NewMicCapturer: %v", err)
	}
	defer handoffMC.Close()
	if err := handoffMC.Start(4); err != nil {
		t.Fatalf("handoff Start(4): %v", err)
	}
	if !handoffMC.IsSysOnly() {
		t.Fatal("expected initial sysOnly=true")
	}
	allowMic.Store(true)
	handoffMC.SetIncludeSystemAudio(false)
	if handoffMC.IsSysOnly() {
		t.Fatal("expected sysOnly=false after mic handoff")
	}
	select {
	case fr := <-handoffMC.Frames():
		if fr.Epoch != 4 || fr.RMS > 0.25 {
			t.Fatalf("expected mic-only frame after handoff (epoch=4, RMS<=0.25), got epoch=%d RMS=%.4f", fr.Epoch, fr.RMS)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mic frame after sysOnly->mic handoff")
	}
	select {
	case e := <-micErrCh:
		t.Fatalf("unexpected terminal error during sysOnly->mic handoff: %v", e)
	default:
	}
}

func TestMicCapturerSpeechAxisGatingMixedAndSysOnly(t *testing.T) {
	if !systemAudioAllowedOnBuild() {
		t.Skip("system audio loopback disabled on store builds")
	}

	// (a) Mixed mode with real PlaybackClock:
	// - TTS speech active -> sysBuf cleared, mic-only frames emitted (RMS ~0.1, NOT mic+sys ~0.7).
	// - UI chime active (after speech tail expired) -> system audio NOT muted, mixed frames emitted (RMS ~0.7).
	now := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	clk := media.NewPlaybackClock(1, 40*time.Millisecond, 180*time.Millisecond, func() time.Time { return now })

	noopBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:            16000,
		FrameDuration:         20 * time.Millisecond,
		IncludeSystemAudio:    true,
		Backend:               noopBackend,
		ShouldGateSystemAudio: func() bool { return clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) },
	})
	if err != nil {
		t.Fatalf("NewMicCapturer mixed gate: %v", err)
	}
	defer mc.Close()
	if err := mc.Start(1); err != nil {
		t.Fatalf("Start(1): %v", err)
	}

	// Engage TTS speech on PlaybackClock and seed stale loopback samples.
	clk.OnAudioQueued(1, 12000, 24000) // 500ms speech
	mc.pushSystemSamples([]float32{0.6, 0.6, 0.6, 0.6})
	sysChunk := make([]float32, 320)
	micChunk := make([]float32, 320)
	for i := range sysChunk {
		sysChunk[i] = 0.6
		micChunk[i] = 0.1
	}

	mc.onSystemSamples(sysChunk, audiocapture.FrameInfo{})
	mc.sysMu.Lock()
	if mc.sysLen != 0 {
		mc.sysMu.Unlock()
		t.Fatalf("expected sysBuf cleared while speech-axis gated, got sysLen=%d", mc.sysLen)
	}
	mc.sysMu.Unlock()

	mc.onSamples(micChunk, audiocapture.FrameInfo{})
	select {
	case fr := <-mc.Frames():
		if fr.RMS > 0.15 || fr.RMS < 0.05 {
			t.Fatalf("expected pure mic frame (~0.1) during TTS speech gate, got RMS=%.4f", fr.RMS)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for mic-only frame during TTS speech gate")
	}

	// Stop speech and expire tail + extra 120ms (40 + 180 + 120 = 340ms), then play a UI chime.
	clk.OnStop(2, 100*time.Millisecond)
	now = now.Add(400 * time.Millisecond)
	clk.OnChimePlayed(300 * time.Millisecond)
	if !clk.IsEchoSuppressed() {
		t.Fatal("sanity: chime should keep combined IsEchoSuppressed() true")
	}
	if clk.IsSpeechEchoSuppressedWithExtraTail(120 * time.Millisecond) {
		t.Fatal("sanity: chime must NOT engage speech-axis gate")
	}

	mc.onSystemSamples(sysChunk, audiocapture.FrameInfo{})
	mc.onSamples(micChunk, audiocapture.FrameInfo{})
	select {
	case fr := <-mc.Frames():
		if fr.RMS < 0.55 {
			t.Fatalf("expected mixed mic+system frame (>=0.55) while ONLY chime is active, got RMS=%.4f", fr.RMS)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for mixed frame during UI chime")
	}

	// (b) Pure system-audio mode (sysOnly):
	// Gating drops loopback samples without calling onSamples (no runFrames advance, no OnMaxDuration,
	// no zero frames emitted). Lifting the gate resets stale residual framer bytes cleanly.
	var gated atomic.Bool
	var maxDurFired atomic.Bool
	sysOnlyBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if !req.SystemAudio {
				return nil, errors.New("no microphone device")
			}
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	smc, err := NewMicCapturer(MicOptions{
		SampleRate:            16000,
		FrameDuration:         20 * time.Millisecond,
		IncludeSystemAudio:    true,
		MaxDuration:           40 * time.Millisecond, // 640 samples total
		Backend:               sysOnlyBackend,
		ShouldGateSystemAudio: gated.Load,
		OnMaxDuration:         func(uint64) { maxDurFired.Store(true) },
	})
	if err != nil {
		t.Fatalf("NewMicCapturer sysOnly gate: %v", err)
	}
	defer smc.Close()
	if err := smc.Start(2); err != nil {
		t.Fatalf("sysOnly Start(2): %v", err)
	}

	// Push 100 pre-gate partial samples (0.15) into framer via onSystemSamples.
	prePartial := make([]float32, 100)
	for i := range prePartial {
		prePartial[i] = 0.15
	}
	smc.onSystemSamples(prePartial, audiocapture.FrameInfo{})
	runBefore := smc.runFrames.Load()
	if runBefore != 100 {
		t.Fatalf("expected runFrames=100 after pre-gate partial chunk, got %d", runBefore)
	}

	// Engage gate and send 3 full frames (960 samples > MaxDuration 640 samples).
	gated.Store(true)
	for i := 0; i < 3; i++ {
		smc.onSystemSamples(sysChunk, audiocapture.FrameInfo{})
	}
	smc.WaitCallbacks()
	if got := smc.runFrames.Load(); got != runBefore {
		t.Fatalf("sysOnly gated samples must NOT advance runFrames: before=%d after=%d", runBefore, got)
	}
	if maxDurFired.Load() {
		t.Fatal("sysOnly gated period must NOT trigger OnMaxDuration")
	}
	if len(smc.frameCh) != 0 {
		t.Fatalf("sysOnly gated period must NOT emit zero/silence frames, got len=%d", len(smc.frameCh))
	}

	// Lift gate and push one exact 320-sample post-gate frame (0.5).
	// Stale pre-gate partial samples (0.15) must have been cleared so the emitted frame is purely ~0.5.
	gated.Store(false)
	postChunk := make([]float32, 320)
	for i := range postChunk {
		postChunk[i] = 0.5
	}
	smc.onSystemSamples(postChunk, audiocapture.FrameInfo{})
	select {
	case fr := <-smc.Frames():
		if len(fr.PCM16) != 640 {
			t.Fatalf("expected exact 640B frame after gate lift, got %d", len(fr.PCM16))
		}
		firstSample := int16(binary.LittleEndian.Uint16(fr.PCM16[0:2]))
		wantFirst := float32ToInt16Sample(0.5)
		if firstSample != wantFirst {
			t.Fatalf("expected stale pre-gate partial cleared (first sample=%d), got %d", wantFirst, firstSample)
		}
	case <-time.After(time.Second):
		t.Fatal("expected exact aligned post-gate frame immediately after lifting gate")
	}
	if maxDurFired.Load() {
		t.Fatal("expected OnMaxDuration still false (100+320 < 640 samples)")
	}
}

type blockingIdleStream struct {
	format audiocapture.Format
	stopCh chan struct{}
	once   sync.Once
}

func (s *blockingIdleStream) Format() audiocapture.Format { return s.format }
func (s *blockingIdleStream) Read(dst []float32) (int, error) {
	<-s.stopCh
	return 0, io.EOF
}
func (s *blockingIdleStream) Close() error {
	s.once.Do(func() { close(s.stopCh) })
	return nil
}

func TestMicCapturerDisableMixedModePreservesMicFramesAndFramer(t *testing.T) {
	if !systemAudioAllowedOnBuild() {
		t.Skip("system audio loopback disabled on store builds")
	}
	backend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            backend,
	})
	if err != nil {
		t.Fatalf("NewMicCapturer: %v", err)
	}
	defer mc.Close()
	if err := mc.Start(1); err != nil {
		t.Fatalf("Start(1): %v", err)
	}

	// Push 1 full frame + 120 partial mic samples into framer, and buffer system samples.
	micSamples := make([]float32, 440) // 320 (1 full frame) + 120 (partial)
	for i := range micSamples {
		micSamples[i] = 0.25
	}
	mc.onSamples(micSamples, audiocapture.FrameInfo{})
	mc.pushSystemSamples([]float32{0.9, 0.9, 0.9, 0.9})

	if got := len(mc.frameCh); got != 1 {
		t.Fatalf("expected 1 queued mic frame before disable, got %d", got)
	}
	mc.framerMu.Lock()
	pendingBefore := mc.framer.PendingBytes()
	mc.framerMu.Unlock()
	if pendingBefore != 120*2 {
		t.Fatalf("expected 240 pending bytes before disable, got %d", pendingBefore)
	}

	mc.SetIncludeSystemAudio(false)

	// sysBuf must be cleared, while frameCh and framer retain all spoken mic samples.
	mc.sysMu.Lock()
	sysLen := mc.sysLen
	mc.sysMu.Unlock()
	if sysLen != 0 {
		t.Fatalf("expected sysLen=0 after disable, got %d", sysLen)
	}
	if got := len(mc.frameCh); got != 1 {
		t.Fatalf("expected queued mic frame preserved after disable, got %d", got)
	}
	mc.framerMu.Lock()
	pendingAfter := mc.framer.PendingBytes()
	mc.framerMu.Unlock()
	if pendingAfter != pendingBefore {
		t.Fatalf("expected framer pending bytes preserved (%d), got %d", pendingBefore, pendingAfter)
	}

	// Pushing the remaining 200 mic samples completes the second frame seamlessly.
	rest := make([]float32, 200)
	for i := range rest {
		rest[i] = 0.25
	}
	mc.onSamples(rest, audiocapture.FrameInfo{})
	if got := len(mc.frameCh); got != 2 {
		t.Fatalf("expected 2 frames after completing preserved partial mic frame, got %d", got)
	}
}

func TestMicStatsDualAudioTransitions(t *testing.T) {
	// 1. Disabled system audio: all 3 flags false.
	plainBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	plain, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: false,
		Backend:            plainBackend,
	})
	if err != nil {
		t.Fatalf("plain NewMicCapturer: %v", err)
	}
	if st := plain.Stats(); st.SysActive || st.SysDegraded || st.SysOnly {
		t.Fatalf("plain stats got active=%v degraded=%v only=%v, want all false", st.SysActive, st.SysDegraded, st.SysOnly)
	}
	_ = plain.Close()

	if !systemAudioAllowedOnBuild() {
		// Store build: even with IncludeSystemAudio=true, all 3 flags MUST remain false.
		smc, err := NewMicCapturer(MicOptions{
			SampleRate:         16000,
			FrameDuration:      20 * time.Millisecond,
			IncludeSystemAudio: true,
			Backend:            plainBackend,
		})
		if err != nil {
			t.Fatalf("store NewMicCapturer: %v", err)
		}
		defer smc.Close()
		if st := smc.Stats(); st.SysActive || st.SysDegraded || st.SysOnly {
			t.Fatalf("store stats got active=%v degraded=%v only=%v, want all false", st.SysActive, st.SysDegraded, st.SysOnly)
		}
		return
	}

	// 2. Direct mixed mode -> live disable (must NOT look degraded) -> live re-enable -> Close.
	mixBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	mc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            mixBackend,
	})
	if err != nil {
		t.Fatalf("mix NewMicCapturer: %v", err)
	}
	if err := mc.Start(1); err != nil {
		t.Fatalf("mix Start(1): %v", err)
	}
	if st := mc.Stats(); !st.SysActive || st.SysDegraded || st.SysOnly {
		t.Fatalf("mixed stats got active=%v degraded=%v only=%v, want active=true degraded=false only=false", st.SysActive, st.SysDegraded, st.SysOnly)
	}
	mc.SetIncludeSystemAudio(false)
	if st := mc.Stats(); st.SysActive || st.SysDegraded || st.SysOnly {
		t.Fatalf("after deliberate disable got active=%v degraded=%v only=%v, want all false", st.SysActive, st.SysDegraded, st.SysOnly)
	}
	mc.SetIncludeSystemAudio(true)
	if st := mc.Stats(); !st.SysActive || st.SysDegraded || st.SysOnly {
		t.Fatalf("after re-enable got active=%v degraded=%v only=%v, want active=true degraded=false only=false", st.SysActive, st.SysDegraded, st.SysOnly)
	}
	_ = mc.Close()
	if st := mc.Stats(); st.SysActive || st.SysDegraded || st.SysOnly || !st.Closed {
		t.Fatalf("after Close got active=%v degraded=%v only=%v closed=%v, want false/false/false/true", st.SysActive, st.SysDegraded, st.SysOnly, st.Closed)
	}

	// 3. Direct loopback open failure -> SysDegraded=true, SysActive=false, SysOnly=false.
	degradeBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return nil, errors.New("loopback denied")
			}
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	dmc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            degradeBackend,
	})
	if err != nil {
		t.Fatalf("degrade NewMicCapturer: %v", err)
	}
	defer dmc.Close()
	if err := dmc.Start(1); err != nil {
		t.Fatalf("degrade Start(1) should fall back to mic-only, got %v", err)
	}
	if st := dmc.Stats(); st.SysActive || !st.SysDegraded || st.SysOnly {
		t.Fatalf("degrade stats got active=%v degraded=%v only=%v, want active=false degraded=true only=false", st.SysActive, st.SysDegraded, st.SysOnly)
	}

	// 4. Direct mic-less fallback -> SysActive=true, SysDegraded=false, SysOnly=true.
	sysOnlyBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if !req.SystemAudio {
				return nil, errors.New("no microphone")
			}
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	omc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            sysOnlyBackend,
	})
	if err != nil {
		t.Fatalf("sysOnly NewMicCapturer: %v", err)
	}
	defer omc.Close()
	if err := omc.Start(2); err != nil {
		t.Fatalf("sysOnly Start(2): %v", err)
	}
	if st := omc.Stats(); !st.SysActive || st.SysDegraded || !st.SysOnly {
		t.Fatalf("sysOnly stats got active=%v degraded=%v only=%v, want active=true degraded=false only=true", st.SysActive, st.SysDegraded, st.SysOnly)
	}

	// 5. Direct runtime loopback error -> SysDegraded=true, SysActive=false, SysOnly=false.
	noticeCh := make(chan error, 1)
	rtBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return &fixedSampleStream{format: audiocapture.PresetSpeech, failErr: errors.New("tap revoked")}, nil
			}
			return &blockingIdleStream{format: audiocapture.PresetSpeech, stopCh: make(chan struct{})}, nil
		},
	)
	rmc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            rtBackend,
		OnSystemAudioNotice: func(err error) {
			select {
			case noticeCh <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("rt NewMicCapturer: %v", err)
	}
	defer rmc.Close()
	if err := rmc.Start(3); err != nil {
		t.Fatalf("rt Start(3): %v", err)
	}
	select {
	case <-noticeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runtime loopback error notice")
	}
	rmc.WaitCallbacks()
	if st := rmc.Stats(); st.SysActive || !st.SysDegraded || st.SysOnly {
		t.Fatalf("runtime degraded stats got active=%v degraded=%v only=%v, want active=false degraded=true only=false", st.SysActive, st.SysDegraded, st.SysOnly)
	}

	// 6. Both mic and system audio fail on Start -> ActiveEpoch=0, SysActive=false, SysDegraded=true, SysOnly=false.
	bothFailBackend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return nil, errors.New("tap start failed")
			}
			return nil, errors.New("mic start failed")
		},
	)
	bmc, err := NewMicCapturer(MicOptions{
		SampleRate:         16000,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            bothFailBackend,
	})
	if err != nil {
		t.Fatalf("both-fail NewMicCapturer: %v", err)
	}
	defer bmc.Close()
	if err := bmc.Start(4); err == nil {
		t.Fatal("expected Start(4) error when both mic and system audio fail")
	}
	if st := bmc.Stats(); st.ActiveEpoch != 0 || st.SysActive || !st.SysDegraded || st.SysOnly {
		t.Fatalf("both-fail stats got epoch=%d active=%v degraded=%v only=%v, want epoch=0 active=false degraded=true only=false", st.ActiveEpoch, st.SysActive, st.SysDegraded, st.SysOnly)
	}
}
