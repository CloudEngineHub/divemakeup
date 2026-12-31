package brokerhost

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/notes"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
)

func TestHostedBrokerWiresNotesClearer(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "divemakeup.db")

	allowedDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(allowedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	diveBin := filepath.Join(allowedDir, "dive"+ext)
	if err := os.WriteFile(diveBin, []byte("stub"), 0o700); err != nil {
		t.Fatalf("write dive bin: %v", err)
	}

	hb, err := Start(ctx, HostedConfig{
		DBPath:        dbPath,
		SessionID:     "notes-clear-test",
		AllowedBinDir: allowedDir,
		RuntimeDir:    shortBrokerHostRuntimeDir(t),
		Watcher:       takeover.New(takeover.Options{}),
	})
	if err != nil {
		t.Fatalf("brokerhost.Start: %v", err)
	}
	defer func() { _ = hb.Close(ctx) }()

	if hb.Daemon() == nil {
		t.Fatal("expected local IPC daemon initialized when DisableLocalIPC is false")
	}

	repo, err := notes.NewRepository(filepath.Dir(dbPath))
	if err != nil {
		t.Fatalf("notes.NewRepository: %v", err)
	}
	entry, err := repo.Save(notes.Note{
		Title:      "Weekly Sync",
		Timestamp:  time.Now().UTC(),
		Transcript: "Hello team",
	})
	if err != nil {
		t.Fatalf("repo.Save: %v", err)
	}

	deleted, err := hb.ClearMeetingNotes()
	if err != nil {
		t.Fatalf("hb.ClearMeetingNotes: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 deleted meeting note, got %d", deleted)
	}
	if _, err := os.Stat(entry.Path); !os.IsNotExist(err) {
		t.Fatalf("expected note file removed, stat err=%v", err)
	}
	deletedAgain, err := hb.ClearMeetingNotes()
	if err != nil {
		t.Fatalf("second hb.ClearMeetingNotes: %v", err)
	}
	if deletedAgain != 0 {
		t.Fatalf("expected 0 deleted on second clear, got %d", deletedAgain)
	}
}

func TestResolveNotesDataDirMatchesUIConfigDir(t *testing.T) {
	defCfgPath, err := config.DefaultConfigPath()
	if err != nil {
		t.Fatalf("config.DefaultConfigPath: %v", err)
	}
	wantDefaultDir := filepath.Dir(defCfgPath)
	defaultDBPath := filepath.Join(wantDefaultDir, "state", "divemakeup.db")

	if got := resolveNotesDataDir(HostedConfig{}, defaultDBPath); got != wantDefaultDir {
		t.Fatalf("default resolveNotesDataDir = %q, want UI notesDataDir %q", got, wantDefaultDir)
	}
	customCfg := filepath.Join(t.TempDir(), "custom", "config.json")
	if got := resolveNotesDataDir(HostedConfig{ConfigPath: customCfg}, defaultDBPath); got != filepath.Dir(customCfg) {
		t.Fatalf("ConfigPath resolveNotesDataDir = %q, want %q", got, filepath.Dir(customCfg))
	}
	explicit := filepath.Join(t.TempDir(), "explicit-notes")
	if got := resolveNotesDataDir(HostedConfig{NotesDataDir: explicit, ConfigPath: customCfg}, defaultDBPath); got != explicit {
		t.Fatalf("NotesDataDir precedence = %q, want %q", got, explicit)
	}
	testDB := filepath.Join(t.TempDir(), "divemakeup.db")
	if got := resolveNotesDataDir(HostedConfig{}, testDB); got != filepath.Dir(testDB) {
		t.Fatalf("flat test DB resolveNotesDataDir = %q, want %q", got, filepath.Dir(testDB))
	}
}
