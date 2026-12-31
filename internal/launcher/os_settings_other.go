//go:build !windows

package launcher

import (
	"context"
	"errors"
)

func openWindowsSettingsURI(_ context.Context, _ string) error {
	return errors.New("launcher: Windows settings launch unavailable on this OS")
}

func openWindowsExternalURL(_ context.Context, _ string) error {
	return errors.New("launcher: Windows browser launch unavailable on this OS")
}
