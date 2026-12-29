package brokerhost

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
	"github.com/web-casa/divemakeup/internal/store"
)

func TestHostedBrokerRapidRestartNoStoreLocked(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "rapid.db")
	cfgPath := filepath.Join(tmp, "config.json")
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if err := os.WriteFile(filepath.Join(binDir, "dive-launcher"+ext), []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const iterations = 30
	for i := range iterations {
		obs := observe.New(observe.Options{})
		w := takeover.New(takeover.Options{})

		h, err := Start(context.Background(), HostedConfig{
			DBPath:                 dbPath,
			SessionID:              "sess-rapid",
			ConfigPath:             cfgPath,
			AllowedBinDir:          binDir,
			Logger:                 logger,
			DisableLocalIPC:        false,
			RequireHealthyTakeover: false,
			Observer:               obs,
			Watcher:                w,
			Executor:               smokeNoopExecutor{},
			Verifier:               smokeVerifier,
		})
		if err != nil {
			_ = obs.Close()
			if errors.Is(err, store.ErrStoreLocked) {
				t.Fatalf("iteration %d hit ErrStoreLocked: %v", i, err)
			}
			t.Fatalf("iteration %d Start failed: %v", i, err)
		}

		ownDir := h.ownSocketDir
		if ownDir == "" {
			_ = h.Close(context.Background())
			_ = obs.Close()
			t.Fatalf("iteration %d expected auto-created per-instance ownSocketDir", i)
		}
		if runtime.GOOS != "windows" && len(filepath.Join(ownDir, "b.sock")) >= 96 {
			_ = h.Close(context.Background())
			_ = obs.Close()
			t.Fatalf("iteration %d socket path exceeds 96 bytes: %q", i, filepath.Join(ownDir, "b.sock"))
		}

		// Close concurrently from two goroutines to verify closeOnce ordering & idempotency.
		var wg sync.WaitGroup
		errCh := make(chan error, 2)
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errCh <- h.Close(context.Background())
			}()
		}
		wg.Wait()
		close(errCh)
		for closeErr := range errCh {
			if closeErr != nil {
				_ = obs.Close()
				t.Fatalf("iteration %d concurrent Close failed: %v", i, closeErr)
			}
		}

		select {
		case <-h.CloseDone():
		default:
			_ = obs.Close()
			t.Fatalf("iteration %d CloseDone() must be closed after Close returned", i)
		}
		if _, statErr := os.Stat(ownDir); !os.IsNotExist(statErr) {
			_ = obs.Close()
			t.Fatalf("iteration %d expected ownSocketDir %q removed, stat err=%v", i, ownDir, statErr)
		}
		_ = obs.Close()
	}
}

func TestHostedBrokerCloseTimeoutStillSignalsCloseDone(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "timeout.db")
	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{})

	h, err := Start(context.Background(), HostedConfig{
		DBPath:                 dbPath,
		SessionID:              "sess-timeout",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        true,
		RequireHealthyTakeover: false,
		Observer:               obs,
		Watcher:                w,
		Executor:               smokeNoopExecutor{},
		Verifier:               smokeVerifier,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Hold a background goroutine on bgWG briefly so an already-cancelled Close(ctx) returns
	// context.Canceled while shutdown continues cleanly and eventually closes CloseDone().
	release := make(chan struct{})
	h.bgWG.Add(1)
	go func() {
		defer h.bgWG.Done()
		<-release
	}()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if closeErr := h.Close(canceledCtx); !errors.Is(closeErr, context.Canceled) {
		close(release)
		t.Fatalf("expected context.Canceled from pre-canceled Close, got %v", closeErr)
	}
	select {
	case <-h.CloseDone():
		close(release)
		t.Fatal("CloseDone() must NOT close while bgWG goroutine is still active")
	default:
	}

	close(release)
	select {
	case <-h.CloseDone():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CloseDone() after bgWG drained")
	}

	// Reopening the same DB immediately after CloseDone() must succeed with zero ErrStoreLocked.
	h2, err := Start(context.Background(), HostedConfig{
		DBPath:                 dbPath,
		SessionID:              "sess-timeout-2",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        true,
		RequireHealthyTakeover: false,
		Observer:               obs,
		Watcher:                takeover.New(takeover.Options{}),
		Executor:               smokeNoopExecutor{},
		Verifier:               smokeVerifier,
	})
	if err != nil {
		t.Fatalf("reopen after CloseDone() failed: %v", err)
	}
	if err := h2.Close(context.Background()); err != nil {
		t.Fatalf("h2.Close failed: %v", err)
	}

	// Nil receiver CloseDone() returns an already-closed channel.
	var nilHost *HostedBroker
	select {
	case <-nilHost.CloseDone():
	default:
		t.Fatal("nil HostedBroker.CloseDone() must be already closed")
	}
}
