//go:build !mas && !msstore

package mygoadapter

import (
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
)

func systemAudioAllowedOnBuild() bool { return true }

func openSystemAudioRecorder(
	sampleRate int,
	frameDur time.Duration,
	backend audiocapture.Backend,
	onSamples func([]float32, audiocapture.FrameInfo),
	onError func(error),
) (*audiocapture.Recorder, error) {
	return audiocapture.Open(audiocapture.Options{
		SystemAudio:   true,
		Format:        audiocapture.Format{SampleRate: sampleRate, Channels: 1},
		FrameDuration: frameDur,
		Backend:       backend,
		OnSamples:     onSamples,
		OnError:       onError,
	})
}
