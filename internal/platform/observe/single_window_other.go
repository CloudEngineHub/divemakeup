//go:build !darwin && !windows

package observe

import (
	"context"
	"image"

	"github.com/web-casa/divemakeup/internal/domain"
)

// CaptureLockedWindow is unsupported on non-macOS/non-Windows platforms; callers fall back
// cleanly to display capture with masking.
func (o *Observer) CaptureLockedWindow(ctx context.Context, _ string) (*image.RGBA, domain.Rect, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.Rect{}, err
	}
	return nil, domain.Rect{}, ErrSingleWindowCaptureUnsupported
}
