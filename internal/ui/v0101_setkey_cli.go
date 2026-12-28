package ui

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/config"
)

// setKeyStoreFactory allows unit tests to substitute an in-memory SecretStore without
// touching the host OS keyring. Production builds always use the OS-backed MyGo store.
var setKeyStoreFactory = func() config.SecretStore {
	return mygoadapter.NewSecretStore(config.DefaultServiceID)
}

// RunSetKeyFromStdin reads a single credential strictly from stdin (never argv or env),
// stores it in the allowlisted OS credential slot for provider, and—when provID maps
// directly to a built-in Provider.Active value—activates it if config is currently unset or mock.
// Zero raw secret bytes are ever written to stdout, stderr, or errors.
func RunSetKeyFromStdin(provider, configPath string, stdin io.Reader, stdout, stderr io.Writer) int {
	if config.IsUnsafeProviderArg(provider) || strings.TrimSpace(provider) == "" {
		_, _ = io.WriteString(stderr, "dive: refusing unsafe -set-key argument; pass the key strictly via stdin: printf '%s' \"$API_KEY\" | dive-launcher --set-key <provider>\n")
		return 2
	}
	slot, provID, err := config.ResolveProviderSecretSlot(provider)
	if err != nil {
		fmt.Fprintf(stderr, "dive: %v\n", err)
		return 2
	}
	if stdin == nil {
		fmt.Fprintln(stderr, "dive: stdin is required for -set-key")
		return 1
	}

	buf, err := io.ReadAll(io.LimitReader(stdin, config.MaxSecretSize+64))
	defer config.ZeroBytes(buf)
	if err != nil {
		fmt.Fprintln(stderr, "dive: failed to read credential from stdin")
		return 1
	}
	trimmed := bytes.TrimRight(buf, "\r\n")
	if len(trimmed) == 0 || len(bytes.TrimSpace(trimmed)) == 0 {
		fmt.Fprintln(stderr, "dive: credential on stdin is empty")
		return 2
	}
	if len(trimmed) > config.MaxSecretSize {
		fmt.Fprintf(stderr, "dive: credential exceeds maximum allowed length (%d bytes)\n", config.MaxSecretSize)
		return 2
	}

	store := setKeyStoreFactory()
	if store == nil {
		fmt.Fprintln(stderr, "dive: credential store unavailable")
		return 1
	}
	if err := store.Set(slot, trimmed); err != nil {
		fmt.Fprintf(stderr, "dive: failed to store credential for slot=%s: %v\n", slot, err)
		return 1
	}

	if provID != "" {
		if cs, sErr := config.NewStore(configPath); sErr == nil {
			if loadRes, lErr := cs.Load(); lErr == nil && !loadRes.RecoveredFromCorrupt && !loadRes.ReadError {
				if loadRes.Config.Provider.Active == "" || loadRes.Config.Provider.Active == config.ProviderMock {
					loadRes.Config.Provider.Active = provID
					if vErr := loadRes.Config.Validate(); vErr == nil {
						if saveErr := cs.Save(loadRes.Config); saveErr != nil {
							fmt.Fprintf(stderr, "dive: warning: credential stored, but failed to update active provider in config: %v\n", saveErr)
						}
					}
				}
			}
		}
	}

	normalized := strings.ToLower(strings.TrimSpace(provider))
	fmt.Fprintf(stdout, "stored credential slot=%s (provider=%s)\n", slot, normalized)
	return 0
}
