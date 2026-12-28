//go:build !darwin && !windows

package observe

import (
	"context"
	"image"
)

func recognizeTextBlocksPlatform(_ context.Context, _ *image.RGBA, _ OCROptions) ([]OCRBlock, error) {
	return nil, ErrNativeOCRUnavailable
}
