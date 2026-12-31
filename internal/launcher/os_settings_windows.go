//go:build windows

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func openWindowsSettingsURI(ctx context.Context, uri string) error {
	if !isAllowlistedWindowsSettingsURI(uri) {
		return errors.New("launcher: rejected non-allowlisted Windows settings URI")
	}
	return runWindowsFileProtocolHandler(ctx, uri, "open Windows settings")
}

func openWindowsExternalURL(ctx context.Context, rawURL string) error {
	if _, err := validateOpenRouterAuthURL(rawURL); err != nil {
		return err
	}
	return runWindowsFileProtocolHandler(ctx, rawURL, "open browser URL")
}

func runWindowsFileProtocolHandler(ctx context.Context, target, actionLabel string) error {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	rundll := filepath.Join(sysRoot, "System32", "rundll32.exe")
	cmd := exec.CommandContext(ctx, rundll, "url.dll,FileProtocolHandler", target)
	configureBackgroundCmd(cmd)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("launcher: %s failed: %w", actionLabel, err)
	}
	return nil
}
