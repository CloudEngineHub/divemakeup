//go:build mas || msstore

package mygoadapter

import (
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
)

func systemAudioAllowedOnBuild() bool { return false }

func openSystemAudioRecorder(
	sampleRate int,
	frameDur time.Duration,
	backend audiocapture.Backend,
	onSamples func([]float32, audiocapture.FrameInfo),
	onError func(error),
) (*audiocapture.Recorder, error) {
	return nil, ErrDisallowedAudioDevice
}
