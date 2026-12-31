package notes

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewRepositoryValidation(t *testing.T) {
	for _, bad := range []string{"", "   ", "foo\x00bar"} {
		if _, err := NewRepository(bad); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("NewRepository(%q) error = %v, want ErrInvalidPath", bad, err)
		}
	}

	dir := t.TempDir()
	repo, err := NewRepository(dir)
	if err != nil {
		t.Fatalf("NewRepository(%q) failed: %v", dir, err)
	}
	wantDir := filepath.Join(dir, "notes")
	if repo.Dir() != wantDir {
		t.Fatalf("Dir() = %q, want %q", repo.Dir(), wantDir)
	}
	fi, err := os.Stat(wantDir)
	if err != nil {
		t.Fatalf("stat notes dir: %v", err)
	}
	if !fi.IsDir() {
		t.Fatalf("notes dir is not a directory")
	}
}

func TestSlugify(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", "note"},
		{"whitespace only", "   \t\n  ", "note"},
		{"cjk only", "会议纪要总结", "note"},
		{"traversal unix", "../../evil", "evil"},
		{"traversal windows", `a\b\..\evil`, "a-b-evil"},
		{"null byte", "foo\x00bar", "foo-bar"},
		{"collapse and trim", "  Hello---World!!!  ", "hello-world"},
		{"mixed ascii and cjk", "Q4 会议 Plan 2026", "q4-plan-2026"},
		{"max length truncated without trailing hyphen", strings.Repeat("abc-", 20), strings.TrimRight(strings.Repeat("abc-", 12), "-")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Slugify(tc.in)
			if got != tc.want {
				t.Fatalf("Slugify(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if len(got) > maxSlugLen {
				t.Fatalf("Slugify(%q) len = %d, exceeds %d", tc.in, len(got), maxSlugLen)
			}
			for _, r := range got {
				if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
					t.Fatalf("Slugify(%q) = %q contains disallowed rune %q", tc.in, got, r)
				}
			}
		})
	}
}

func TestSaveFormatAndSameSecondUniqueness(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}
	fixed := time.Date(2026, 12, 31, 2, 40, 8, 0, time.FixedZone("CST", 8*3600))
	repo.nowFn = func() time.Time { return fixed }

	seen := make(map[string]struct{}, 20)
	var first Entry
	for i := 0; i < 20; i++ {
		e, err := repo.Save(Note{
			Title:       "Weekly Sync",
			Timestamp:   fixed,
			AudioSource: "mic_and_system",
			Summary:     "Reviewed Q4 milestones.",
			ActionItems: []string{"Send recap", "  Book follow-up\nnext week  ", ""},
			Transcript:  "Alice: Let's ship it.",
		})
		if err != nil {
			t.Fatalf("Save #%d failed: %v", i, err)
		}
		if _, dup := seen[e.Filename]; dup {
			t.Fatalf("duplicate filename %q in same second", e.Filename)
		}
		seen[e.Filename] = struct{}{}
		wantPrefix := "2026-12-30-184008-weekly-sync-"
		if !strings.HasPrefix(e.Filename, wantPrefix) || !strings.HasSuffix(e.Filename, ".md") {
			t.Fatalf("unexpected filename %q, want prefix %q and .md suffix", e.Filename, wantPrefix)
		}
		if len(strings.TrimSuffix(strings.TrimPrefix(e.Filename, wantPrefix), ".md")) != 6 {
			t.Fatalf("expected 6 hex chars in filename %q", e.Filename)
		}
		if i == 0 {
			first = e
		}
	}

	body, err := repo.Read(first.Filename)
	if err != nil {
		t.Fatalf("Read(%q): %v", first.Filename, err)
	}
	for _, want := range []string{
		"# Weekly Sync",
		"- **Timestamp:** 2026-12-30T18:40:08Z",
		"- **Audio Source:** mic_and_system",
		"## Summary / Key Points",
		"Reviewed Q4 milestones.",
		"## Action Items",
		"- Send recap",
		"- Book follow-up next week",
		"## Transcript",
		"Alice: Let's ship it.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("note body missing %q:\n%s", want, body)
		}
	}
}

func TestSaveWithTicketAbortsOnInProcessClear(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}
	startGen := repo.Generation()

	// Stale ticket obtained before ClearAll.
	stale := repo.BeginWrite()
	if _, err := repo.ClearAll(); err != nil {
		t.Fatalf("ClearAll: %v", err)
	}
	if repo.Generation() <= startGen {
		t.Fatalf("Generation() did not advance after ClearAll: before=%d after=%d", startGen, repo.Generation())
	}
	if _, err := repo.SaveWithTicket(stale, Note{Title: "Stale Note"}); !errors.Is(err, ErrCleared) {
		t.Fatalf("SaveWithTicket(stale) error = %v, want ErrCleared", err)
	}

	// Zero-value ticket must fail closed.
	if _, err := repo.SaveWithTicket(WriteTicket{}, Note{Title: "Zero Ticket"}); !errors.Is(err, ErrCleared) {
		t.Fatalf("SaveWithTicket(zero) error = %v, want ErrCleared", err)
	}

	// ClearAll occurring after temp file fsync but right before os.Rename.
	ticket := repo.BeginWrite()
	repo.beforeRenameHook = func() {
		if _, err := repo.ClearAll(); err != nil {
			t.Errorf("ClearAll in hook: %v", err)
		}
	}
	if _, err := repo.SaveWithTicket(ticket, Note{Title: "Raced Note"}); !errors.Is(err, ErrCleared) {
		t.Fatalf("SaveWithTicket(raced) error = %v, want ErrCleared", err)
	}
	repo.beforeRenameHook = nil

	entries, err := repo.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 notes after aborted commits, got %d: %+v", len(entries), entries)
	}

	// Ensure no stray .tmp files were left behind.
	des, err := os.ReadDir(repo.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, de := range des {
		if strings.HasSuffix(de.Name(), ".tmp") {
			t.Fatalf("leftover temp file %q", de.Name())
		}
	}
}

func TestSaveWithTicketAbortsOnCrossProcessClear(t *testing.T) {
	dataDir := t.TempDir()
	repoA, err := NewRepository(dataDir)
	if err != nil {
		t.Fatalf("NewRepository A: %v", err)
	}
	repoB, err := NewRepository(dataDir)
	if err != nil {
		t.Fatalf("NewRepository B: %v", err)
	}

	ticketA := repoA.BeginWrite()
	// repoB simulates another process clearing the same notes directory.
	if _, err := repoB.ClearAll(); err != nil {
		t.Fatalf("repoB.ClearAll: %v", err)
	}
	if _, err := repoA.SaveWithTicket(ticketA, Note{Title: "Resurrected"}); !errors.Is(err, ErrCleared) {
		t.Fatalf("repoA.SaveWithTicket error = %v, want ErrCleared", err)
	}
	entries, err := repoA.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 notes, got %d", len(entries))
	}
}

func TestConcurrentSaveWithTicketAndClearAll(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				ticket := repo.BeginWrite()
				_, err := repo.SaveWithTicket(ticket, Note{
					Title:       fmt.Sprintf("Note %d-%d", id, j),
					AudioSource: "mic_only",
					Summary:     "concurrent test",
				})
				if err != nil && !errors.Is(err, ErrCleared) {
					errs <- err
				}
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := repo.ClearAll(); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected concurrent error: %v", err)
	}

	// Final ClearAll followed by stale ticket must leave zero .md files.
	stale := repo.BeginWrite()
	if _, err := repo.ClearAll(); err != nil {
		t.Fatalf("final ClearAll: %v", err)
	}
	if _, err := repo.SaveWithTicket(stale, Note{Title: "Late"}); !errors.Is(err, ErrCleared) {
		t.Fatalf("late SaveWithTicket error = %v, want ErrCleared", err)
	}
	entries, err := repo.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 notes after final clear, got %d", len(entries))
	}
}

func TestListSkipsSymlinksAndSortsNewestFirst(t *testing.T) {
	dataDir := t.TempDir()
	repo, err := NewRepository(dataDir)
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}

	oldEntry, err := repo.Save(Note{Title: "Old Note"})
	if err != nil {
		t.Fatalf("Save old: %v", err)
	}
	newEntry, err := repo.Save(Note{Title: "New Note"})
	if err != nil {
		t.Fatalf("Save new: %v", err)
	}

	oldTime := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	newTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(oldEntry.Path, oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes old: %v", err)
	}
	if err := os.Chtimes(newEntry.Path, newTime, newTime); err != nil {
		t.Fatalf("Chtimes new: %v", err)
	}

	// Create an outside target and a symlink inside notesDir.
	secret := filepath.Join(dataDir, "secret.md")
	if err := os.WriteFile(secret, []byte("# Secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	linkPath := filepath.Join(repo.Dir(), "linked.md")
	if err := os.Symlink(secret, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Non-md temp file should also be skipped.
	if err := os.WriteFile(filepath.Join(repo.Dir(), "draft.tmp"), []byte("tmp"), 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}

	entries, err := repo.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("List len = %d, want 2: %+v", len(entries), entries)
	}
	if entries[0].Filename != newEntry.Filename || entries[1].Filename != oldEntry.Filename {
		t.Fatalf("List order = [%s, %s], want [%s, %s]",
			entries[0].Filename, entries[1].Filename, newEntry.Filename, oldEntry.Filename)
	}
	if entries[0].Title != "New Note" || entries[1].Title != "Old Note" {
		t.Fatalf("List titles = [%q, %q], want [New Note, Old Note]", entries[0].Title, entries[1].Title)
	}

	// Read must reject the symlink.
	if _, err := repo.Read("linked.md"); !errors.Is(err, ErrInvalidFilename) {
		t.Fatalf("Read(symlink) error = %v, want ErrInvalidFilename", err)
	}
}

func TestReadRejectsTraversalHiddenAndOversized(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}

	for _, bad := range []string{
		"",
		"../secret.md",
		"../../etc/passwd",
		"sub/note.md",
		`sub\note.md`,
		"note.md\x00.txt",
		".clear_gen",
		".hidden.md",
		"foo..bar.md",
		"note.txt",
		"-leading.md",
	} {
		if _, err := repo.Read(bad); !errors.Is(err, ErrInvalidFilename) {
			t.Fatalf("Read(%q) error = %v, want ErrInvalidFilename", bad, err)
		}
	}

	if _, err := repo.Read("missing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read(missing.md) error = %v, want ErrNotFound", err)
	}

	hugePath := filepath.Join(repo.Dir(), "huge.md")
	huge := make([]byte, maxReadBytes+1)
	if err := os.WriteFile(hugePath, huge, 0o600); err != nil {
		t.Fatalf("write huge: %v", err)
	}
	if _, err := repo.Read("huge.md"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Read(huge.md) error = %v, want ErrTooLarge", err)
	}
}

func TestClearAllReturnsDeletedMDCountAndCleansTmp(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}

	for i := 0; i < 3; i++ {
		if _, err := repo.Save(Note{Title: fmt.Sprintf("Note %d", i)}); err != nil {
			t.Fatalf("Save #%d: %v", i, err)
		}
	}
	staleTmp := filepath.Join(repo.Dir(), ".stale-1234.tmp")
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write stale tmp: %v", err)
	}

	count, err := repo.ClearAll()
	if err != nil {
		t.Fatalf("ClearAll: %v", err)
	}
	if count != 3 {
		t.Fatalf("ClearAll count = %d, want 3", count)
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale tmp removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo.Dir(), clearGenFileName)); err != nil {
		t.Fatalf("expected %s to remain after ClearAll: %v", clearGenFileName, err)
	}
	entries, err := repo.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries after ClearAll, got %d", len(entries))
	}

	// Clearing again returns 0.
	count2, err := repo.ClearAll()
	if err != nil {
		t.Fatalf("second ClearAll: %v", err)
	}
	if count2 != 0 {
		t.Fatalf("second ClearAll count = %d, want 0", count2)
	}
}

func TestTwoInstanceInterleavedSaveCannotResurrectAfterClearAll(t *testing.T) {
	dataDir := t.TempDir()
	repoA, err := NewRepository(dataDir)
	if err != nil {
		t.Fatalf("NewRepository A: %v", err)
	}
	repoB, err := NewRepository(dataDir)
	if err != nil {
		t.Fatalf("NewRepository B: %v", err)
	}

	hookEntered := make(chan struct{})
	releaseHook := make(chan struct{})
	repoA.beforeRenameHook = func() {
		close(hookEntered)
		<-releaseHook
	}

	ticketA := repoA.BeginWrite()
	saveErrCh := make(chan error, 1)
	go func() {
		_, sErr := repoA.SaveWithTicket(ticketA, Note{Title: "Paused Save"})
		saveErrCh <- sErr
	}()

	<-hookEntered
	if _, err := repoB.ClearAll(); err != nil {
		close(releaseHook)
		t.Fatalf("repoB.ClearAll: %v", err)
	}
	close(releaseHook)

	if err := <-saveErrCh; !errors.Is(err, ErrCleared) {
		t.Fatalf("repoA.SaveWithTicket after repoB.ClearAll = %v, want ErrCleared", err)
	}
	entries, err := repoB.List()
	if err != nil {
		t.Fatalf("repoB.List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 notes after interleaved clear, got %d: %+v", len(entries), entries)
	}
}

func TestStaleNotesLockRecovery(t *testing.T) {
	repo, err := NewRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewRepository: %v", err)
	}
	lockPath := filepath.Join(repo.Dir(), lockFileName)
	if err := os.WriteFile(lockPath, []byte("999999 0\n"), 0o600); err != nil {
		t.Fatalf("write stale lock: %v", err)
	}
	old := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatalf("chtimes stale lock: %v", err)
	}
	entry, err := repo.Save(Note{Title: "Recovered"})
	if err != nil {
		t.Fatalf("Save with stale lock failed: %v", err)
	}
	if entry.Filename == "" {
		t.Fatal("expected saved note after stale lock recovery")
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected lock file cleaned up after Save, stat err=%v", err)
	}
}
