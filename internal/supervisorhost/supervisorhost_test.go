package supervisorhost

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/domain"
)

type fakeReleaser struct {
	releasedKeys    []string
	releasedButtons []string
	keyErr          error
	buttonErr       error
}

func (f *fakeReleaser) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	return domain.OutcomeNotStarted, errors.New("unexpected Execute call in release-only recovery")
}

func (f *fakeReleaser) ReleaseKey(key string) error {
	f.releasedKeys = append(f.releasedKeys, key)
	return f.keyErr
}

func (f *fakeReleaser) ReleaseButton(button string) error {
	f.releasedButtons = append(f.releasedButtons, button)
	return f.buttonErr
}

func writeTestSnapshot(t *testing.T, sessionID string, keys, buttons []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger.json")
	ledger := broker.NewInputLedger(sessionID, 1, path)
	for _, k := range keys {
		gen, err := ledger.BeginKeyHold(1, k)
		if err != nil {
			t.Fatalf("BeginKeyHold(%q): %v", k, err)
		}
		if err := ledger.ConfirmKeyHold(1, k, gen); err != nil {
			t.Fatalf("ConfirmKeyHold(%q): %v", k, err)
		}
	}
	for _, b := range buttons {
		gen, err := ledger.BeginButtonHold(1, b)
		if err != nil {
			t.Fatalf("BeginButtonHold(%q): %v", b, err)
		}
		if err := ledger.ConfirmButtonHold(1, b, gen); err != nil {
			t.Fatalf("ConfirmButtonHold(%q): %v", b, err)
		}
	}
	return path
}

func TestRecoverOwnedInputs(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("missing snapshot is clean no-op", func(t *testing.T) {
		rel := &fakeReleaser{}
		if err := RecoverOwnedInputs(logger, filepath.Join(t.TempDir(), "missing.json"), "sess-1", rel); err != nil {
			t.Fatalf("expected nil error for missing snapshot, got %v", err)
		}
		if len(rel.releasedKeys) != 0 || len(rel.releasedButtons) != 0 {
			t.Fatalf("expected no releases, got keys=%v buttons=%v", rel.releasedKeys, rel.releasedButtons)
		}
	})

	t.Run("mismatched session leaves snapshot untouched", func(t *testing.T) {
		snapPath := writeTestSnapshot(t, "sess-other", []string{"shift"}, []string{"left"})
		rel := &fakeReleaser{}
		if err := RecoverOwnedInputs(logger, snapPath, "sess-expected", rel); err != nil {
			t.Fatalf("expected nil error on session mismatch, got %v", err)
		}
		if len(rel.releasedKeys) != 0 || len(rel.releasedButtons) != 0 {
			t.Fatalf("expected no releases on mismatch, got keys=%v buttons=%v", rel.releasedKeys, rel.releasedButtons)
		}
		if _, err := os.Stat(snapPath); err != nil {
			t.Fatalf("expected mismatched snapshot to remain, stat err=%v", err)
		}
	})

	t.Run("matching session releases owned inputs and removes snapshot", func(t *testing.T) {
		snapPath := writeTestSnapshot(t, "sess-1", []string{"shift"}, []string{"left"})
		rel := &fakeReleaser{}
		if err := RecoverOwnedInputs(logger, snapPath, "sess-1", rel); err != nil {
			t.Fatalf("RecoverOwnedInputs failed: %v", err)
		}
		if !slices.Equal(rel.releasedKeys, []string{"shift"}) || !slices.Equal(rel.releasedButtons, []string{"left"}) {
			t.Fatalf("unexpected releases: keys=%v buttons=%v", rel.releasedKeys, rel.releasedButtons)
		}
		if _, err := os.Stat(snapPath); !os.IsNotExist(err) {
			t.Fatalf("expected snapshot removal after full release, got err=%v", err)
		}
	})

	t.Run("release error fails closed and keeps snapshot", func(t *testing.T) {
		snapPath := writeTestSnapshot(t, "sess-1", []string{"shift"}, []string{"left"})
		rel := &fakeReleaser{keyErr: errors.New("boom")}
		if err := RecoverOwnedInputs(logger, snapPath, "sess-1", rel); err == nil {
			t.Fatal("expected error when release fails")
		}
		if _, err := os.Stat(snapPath); err != nil {
			t.Fatalf("expected snapshot to remain after release error, stat err=%v", err)
		}
	})
}

func TestRunCLI(t *testing.T) {
	if code := RunCLI(nil); code != 0 {
		t.Fatalf("expected exit 0 with no snapshot path, got %d", code)
	}
	if code := RunCLI([]string{"-nonexistent-flag"}); code != 2 {
		t.Fatalf("expected exit 2 on invalid flag, got %d", code)
	}
	if code := RunCLI([]string{"-ledger-snapshot", filepath.Join(t.TempDir(), "missing.json")}); code != 0 {
		t.Fatalf("expected exit 0 for missing snapshot inspect, got %d", code)
	}
	snapPath := writeTestSnapshot(t, "sess-inspect", []string{"shift"}, nil)
	if code := RunCLI([]string{"-ledger-snapshot", snapPath}); code != 0 {
		t.Fatalf("expected exit 0 for existing snapshot inspect, got %d", code)
	}
}
