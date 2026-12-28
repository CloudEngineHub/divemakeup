package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/launcher"
)

const setKeyUsageHint = "printf '%s' \"$API_KEY\" | dive-launcher --set-key <provider>"

// runSetKeyCLI validates --set-key arguments fail-closed, reads the secret exclusively from stdin,
// zeroes the transient buffer before return, and delegates storage to the verified sibling dive
// binary via stdin pipe (never argv or environment variables).
func runSetKeyCLI(provider string, extraArgCount int, configPath string, stdin io.Reader, stderr io.Writer, runDive func(args []string, secret []byte) int) int {
	if extraArgCount > 0 || config.IsUnsafeProviderArg(provider) || strings.TrimSpace(provider) == "" {
		fmt.Fprintf(stderr, "dive-launcher: refusing unsafe --set-key invocation; pass the secret strictly via stdin: %s\n", setKeyUsageHint)
		return 2
	}
	if _, _, err := config.ResolveProviderSecretSlot(provider); err != nil {
		fmt.Fprintf(stderr, "dive-launcher: %v\nUsage: %s\n", err, setKeyUsageHint)
		return 2
	}
	if stdin == nil {
		fmt.Fprintf(stderr, "dive-launcher: stdin is required\nUsage: %s\n", setKeyUsageHint)
		return 1
	}

	buf, err := io.ReadAll(io.LimitReader(stdin, config.MaxSecretSize+64))
	defer config.ZeroBytes(buf)
	if err != nil {
		fmt.Fprintln(stderr, "dive-launcher: failed to read credential from stdin")
		return 1
	}
	trimmed := bytes.TrimRight(buf, "\r\n")
	if len(trimmed) == 0 || len(bytes.TrimSpace(trimmed)) == 0 {
		fmt.Fprintf(stderr, "dive-launcher: credential on stdin is empty\nUsage: %s\n", setKeyUsageHint)
		return 2
	}
	if len(trimmed) > config.MaxSecretSize {
		fmt.Fprintf(stderr, "dive-launcher: credential exceeds maximum allowed length (%d bytes)\n", config.MaxSecretSize)
		return 2
	}

	args := []string{"-set-key", strings.ToLower(strings.TrimSpace(provider))}
	if strings.TrimSpace(configPath) != "" {
		args = append(args, "-config", configPath)
	}
	return runDive(args, trimmed)
}

func execSiblingDiveSetKey(args []string, secret []byte) int {
	bins, err := launcher.DiscoverSiblingBinaries("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "dive-launcher: sibling binary verification failed: %v\n", err)
		return 1
	}
	cmd := exec.Command(bins.Dive, args...)
	cmd.Stdin = bytes.NewReader(secret)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "dive-launcher: delegate failed: %v\n", err)
		return 1
	}
	return 0
}
