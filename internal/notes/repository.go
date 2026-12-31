package notes

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	notesSubdir      = "notes"
	clearGenFileName = ".clear_gen"
	lockFileName     = ".notes.lock"
	staleLockAge     = 5 * time.Second
	lockWaitTimeout  = 10 * time.Second
	maxSlugLen       = 48
	maxFilenameLen   = 128
	maxListEntries   = 500
	maxReadBytes     = 2 << 20 // 2 MiB
	maxClearGenBytes = 128
	dirPerm          = 0o700
	filePerm         = 0o600
	maxTitleScanLen  = 512
)

var (
	dirLocksMu sync.Mutex
	dirLocks   = make(map[string]*sync.Mutex)
)

func dirMutexFor(dir string) *sync.Mutex {
	clean := filepath.Clean(dir)
	dirLocksMu.Lock()
	defer dirLocksMu.Unlock()
	m, ok := dirLocks[clean]
	if !ok {
		m = &sync.Mutex{}
		dirLocks[clean] = m
	}
	return m
}

var (
	// ErrCleared indicates that ClearAll ran (in-process or in another process)
	// between BeginWrite and SaveWithTicket commit.
	ErrCleared = errors.New("notes: repository was cleared before commit")
	// ErrInvalidPath indicates an empty or unusable repository data directory path.
	ErrInvalidPath = errors.New("notes: invalid repository path")
	// ErrInvalidFilename indicates a filename failed basename/safety checks or pointed to a non-regular file.
	ErrInvalidFilename = errors.New("notes: invalid note filename")
	// ErrNotFound indicates the requested note file does not exist.
	ErrNotFound = errors.New("notes: note not found")
	// ErrTooLarge indicates the requested note exceeds the maximum readable size (2 MiB).
	ErrTooLarge = errors.New("notes: note exceeds maximum size")
)

// Note represents a meeting note to persist as Markdown.
type Note struct {
	Title       string
	Timestamp   time.Time
	AudioSource string
	Summary     string
	ActionItems []string
	Transcript  string
}

// Entry describes a stored note file in the repository.
type Entry struct {
	Filename string
	Path     string
	Title    string
	Size     int64
	ModTime  time.Time
}

// WriteTicket captures the repository clear generation at the start of an
// asynchronous note preparation workflow.
type WriteTicket struct {
	gen     uint64
	diskGen string
	issued  bool
}

// Repository manages atomic Markdown meeting note files under <dataDir>/notes.
type Repository struct {
	mu       sync.Mutex
	notesDir string
	clearGen atomic.Uint64

	// Unexported test hooks.
	nowFn            func() time.Time
	beforeRenameHook func()
}

// NewRepository initializes a Repository storing notes inside filepath.Join(dataDir, "notes").
func NewRepository(dataDir string) (*Repository, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return nil, ErrInvalidPath
	}
	cleanDataDir := filepath.Clean(trimmed)
	if cleanDataDir == "" || cleanDataDir == "." {
		// Resolve relative "." explicitly if needed; wait: allow cleanable paths via Abs.
		abs, err := filepath.Abs(cleanDataDir)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPath, err)
		}
		cleanDataDir = abs
	} else if !filepath.IsAbs(cleanDataDir) {
		abs, err := filepath.Abs(cleanDataDir)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPath, err)
		}
		cleanDataDir = abs
	}

	notesDir := filepath.Join(cleanDataDir, notesSubdir)
	if err := os.MkdirAll(notesDir, dirPerm); err != nil {
		return nil, fmt.Errorf("notes: create directory: %w", err)
	}
	return &Repository{
		notesDir: notesDir,
		nowFn:    time.Now,
	}, nil
}

// Dir returns the absolute path of the managed notes directory.
func (r *Repository) Dir() string {
	return r.notesDir
}

// Generation returns the current in-memory clear generation without locking.
func (r *Repository) Generation() uint64 {
	return r.clearGen.Load()
}

// BeginWrite snapshots both the in-memory and on-disk clear generations.
func (r *Repository) BeginWrite() WriteTicket {
	unlock, err := r.lockNotesDir()
	if err != nil {
		return WriteTicket{}
	}
	defer unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	diskGen, err := r.readDiskClearGenLocked()
	if err != nil {
		// Return an unissued ticket so SaveWithTicket fails closed.
		return WriteTicket{}
	}
	return WriteTicket{
		gen:     r.clearGen.Load(),
		diskGen: diskGen,
		issued:  true,
	}
}

// Save writes note atomically using a fresh write ticket.
func (r *Repository) Save(note Note) (Entry, error) {
	return r.SaveWithTicket(r.BeginWrite(), note)
}

// SaveWithTicket writes note atomically if neither the in-memory nor persisted
// clear generation has changed since ticket was issued.
func (r *Repository) SaveWithTicket(ticket WriteTicket, note Note) (Entry, error) {
	if !ticket.issued {
		return Entry{}, ErrCleared
	}

	now := r.nowUTC()
	ts := note.Timestamp
	if ts.IsZero() {
		ts = now
	} else {
		ts = ts.UTC()
	}

	title := sanitizeSingleLine(note.Title)
	if title == "" {
		title = "Meeting Note"
	}
	slug := Slugify(note.Title)
	content := formatNoteMarkdown(title, ts, note.AudioSource, note.Summary, note.ActionItems, note.Transcript)

	unlockPrep, err := r.lockNotesDir()
	if err != nil {
		return Entry{}, err
	}
	r.mu.Lock()
	if err := r.verifyGenerationLocked(ticket); err != nil {
		r.mu.Unlock()
		unlockPrep()
		return Entry{}, err
	}
	if err := os.MkdirAll(r.notesDir, dirPerm); err != nil {
		r.mu.Unlock()
		unlockPrep()
		return Entry{}, fmt.Errorf("notes: ensure directory: %w", err)
	}

	filename, finalPath, tmpPath, f, err := r.createTempNoteLocked(ts, slug)
	r.mu.Unlock()
	unlockPrep()
	if err != nil {
		return Entry{}, err
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.WriteString(f, content); err != nil {
		_ = f.Close()
		return Entry{}, fmt.Errorf("notes: write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return Entry{}, fmt.Errorf("notes: sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return Entry{}, fmt.Errorf("notes: close temp file: %w", err)
	}

	if r.beforeRenameHook != nil {
		r.beforeRenameHook()
	}

	unlockCommit, err := r.lockNotesDir()
	if err != nil {
		return Entry{}, err
	}
	r.mu.Lock()
	if err := r.verifyGenerationLocked(ticket); err != nil {
		r.mu.Unlock()
		unlockCommit()
		return Entry{}, err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		r.mu.Unlock()
		unlockCommit()
		return Entry{}, fmt.Errorf("notes: rename temp file: %w", err)
	}
	committed = true
	r.mu.Unlock()

	// Best-effort directory fsync while still holding directory lock; never report failure after os.Rename succeeded.
	_ = syncParentDir(r.notesDir)
	unlockCommit()

	modTime := now
	size := int64(len(content))
	if fi, err := os.Lstat(finalPath); err == nil {
		modTime = fi.ModTime().UTC()
		size = fi.Size()
	}

	return Entry{
		Filename: filename,
		Path:     finalPath,
		Title:    title,
		Size:     size,
		ModTime:  modTime,
	}, nil
}

// List returns regular non-symlink *.md notes sorted newest first, capped at 500 entries.
func (r *Repository) List() ([]Entry, error) {
	dirEntries, err := os.ReadDir(r.notesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("notes: read directory: %w", err)
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if !strings.HasSuffix(name, ".md") || !isSafeNoteFilename(name) {
			continue
		}
		// Fast reject directories and symlinks via Dirent type when known.
		if typ := de.Type(); typ != 0 && !typ.IsRegular() {
			continue
		}
		info, err := os.Lstat(filepath.Join(r.notesDir, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		entries = append(entries, Entry{
			Filename: name,
			Path:     filepath.Join(r.notesDir, name),
			Size:     info.Size(),
			ModTime:  info.ModTime().UTC(),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].ModTime.Equal(entries[j].ModTime) {
			return entries[i].ModTime.After(entries[j].ModTime)
		}
		return entries[i].Filename > entries[j].Filename
	})

	if len(entries) > maxListEntries {
		entries = entries[:maxListEntries]
	}

	for i := range entries {
		if title := readNoteTitle(entries[i].Path); title != "" {
			entries[i].Title = title
		}
	}
	return entries, nil
}

// Read returns the contents of a single note file after strict filename, symlink, and size checks.
func (r *Repository) Read(filename string) (string, error) {
	if !isSafeNoteFilename(filename) {
		return "", ErrInvalidFilename
	}
	fullPath := filepath.Join(r.notesDir, filename)
	if filepath.Dir(fullPath) != r.notesDir {
		return "", ErrInvalidFilename
	}

	lfi, err := os.Lstat(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("notes: stat note: %w", err)
	}
	if !lfi.Mode().IsRegular() {
		return "", ErrInvalidFilename
	}
	if lfi.Size() > maxReadBytes {
		return "", ErrTooLarge
	}

	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("notes: open note: %w", err)
	}
	defer f.Close()

	sfi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("notes: fstat note: %w", err)
	}
	if !sfi.Mode().IsRegular() || !os.SameFile(lfi, sfi) {
		return "", ErrInvalidFilename
	}
	if sfi.Size() > maxReadBytes {
		return "", ErrTooLarge
	}

	data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if err != nil {
		return "", fmt.Errorf("notes: read note: %w", err)
	}
	if len(data) > maxReadBytes {
		return "", ErrTooLarge
	}
	return string(data), nil
}

// ClearAll increments both the in-memory and on-disk clear generation marker,
// removes all *.md and stale *.tmp files in the notes directory, and returns
// the count of removed *.md files.
func (r *Repository) ClearAll() (int, error) {
	unlock, err := r.lockNotesDir()
	if err != nil {
		return 0, err
	}
	defer unlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if err := os.MkdirAll(r.notesDir, dirPerm); err != nil {
		return 0, fmt.Errorf("notes: ensure directory: %w", err)
	}

	nextGen := r.clearGen.Add(1)
	nonce, err := randomHex(8)
	if err != nil {
		return 0, err
	}
	marker := fmt.Sprintf("%d-%s", nextGen, nonce)
	if err := r.writeDiskClearGenLocked(marker); err != nil {
		return 0, err
	}

	dirEntries, err := os.ReadDir(r.notesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("notes: read directory: %w", err)
	}

	removed := 0
	var firstErr error
	for _, de := range dirEntries {
		name := de.Name()
		if name == clearGenFileName {
			continue
		}
		isMD := strings.HasSuffix(name, ".md")
		isTmp := strings.HasSuffix(name, ".tmp")
		if !isMD && !isTmp {
			continue
		}
		if typ := de.Type(); typ != 0 && typ.IsDir() {
			continue
		}
		target := filepath.Join(r.notesDir, name)
		lfi, statErr := os.Lstat(target)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			if isMD && firstErr == nil {
				firstErr = statErr
			}
			continue
		}
		if lfi.IsDir() {
			continue
		}
		if rmErr := os.Remove(target); rmErr != nil {
			if errors.Is(rmErr, os.ErrNotExist) {
				continue
			}
			// Stale .tmp cleanup is best-effort (e.g. an in-flight Windows writer
			// may still hold the file open and will delete it upon seeing ErrCleared).
			if isMD && firstErr == nil {
				firstErr = fmt.Errorf("notes: remove %s: %w", name, rmErr)
			}
			continue
		}
		if isMD {
			removed++
		}
	}

	_ = syncParentDir(r.notesDir)
	if firstErr != nil {
		return removed, firstErr
	}
	return removed, nil
}

// Slugify converts raw text into a strictly ASCII [a-z0-9-] slug with max length
// 48, collapsing consecutive hyphens, trimming leading/trailing hyphens, and
// falling back to "note" when empty.
func Slugify(raw string) string {
	var b strings.Builder
	b.Grow(maxSlugLen)
	prevHyphen := false
	for _, r := range raw {
		switch {
		case r >= 'A' && r <= 'Z':
			r += 'a' - 'A'
			if b.Len() < maxSlugLen {
				b.WriteRune(r)
				prevHyphen = false
			}
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			if b.Len() < maxSlugLen {
				b.WriteRune(r)
				prevHyphen = false
			}
		default:
			if b.Len() > 0 && !prevHyphen && b.Len() < maxSlugLen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
		if b.Len() >= maxSlugLen {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "note"
	}
	return slug
}

func (r *Repository) nowUTC() time.Time {
	if r.nowFn != nil {
		return r.nowFn().UTC()
	}
	return time.Now().UTC()
}

// lockNotesDir serializes commit and clear operations across both multiple Repository
// instances in the same process (via dirMutexFor) and multiple OS processes (via an
// atomic O_CREATE|O_EXCL .notes.lock file with bounded stale-lock recovery).
// Pure-Go stdlib only so internal/notes satisfies AST Gate 2c.
func (r *Repository) lockNotesDir() (func(), error) {
	dm := dirMutexFor(r.notesDir)
	dm.Lock()

	lockPath := filepath.Join(r.notesDir, lockFileName)
	deadline := time.Now().Add(lockWaitTimeout)
	backoff := 2 * time.Millisecond

	for {
		if err := os.MkdirAll(r.notesDir, dirPerm); err != nil {
			dm.Unlock()
			return nil, fmt.Errorf("notes: ensure directory for lock: %w", err)
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %d\n", os.Getpid(), time.Now().UTC().UnixNano())
			ourInfo, statErr := f.Stat()
			_ = f.Close()
			return func() {
				defer dm.Unlock()
				if statErr == nil {
					if curInfo, curErr := os.Lstat(lockPath); curErr == nil && os.SameFile(ourInfo, curInfo) {
						_ = os.Remove(lockPath)
					}
					return
				}
				_ = os.Remove(lockPath)
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			dm.Unlock()
			return nil, fmt.Errorf("notes: acquire lock: %w", err)
		}

		if fi, stErr := os.Lstat(lockPath); stErr == nil {
			if !fi.Mode().IsRegular() {
				dm.Unlock()
				return nil, errors.New("notes: lock file is not a regular file")
			}
			if time.Since(fi.ModTime()) >= staleLockAge {
				_ = os.Remove(lockPath)
				continue
			}
		} else if errors.Is(stErr, os.ErrNotExist) {
			continue
		}

		if time.Now().After(deadline) {
			dm.Unlock()
			return nil, errors.New("notes: timed out waiting for directory lock")
		}
		time.Sleep(backoff)
		if backoff < 25*time.Millisecond {
			backoff *= 2
			if backoff > 25*time.Millisecond {
				backoff = 25 * time.Millisecond
			}
		}
	}
}

func (r *Repository) verifyGenerationLocked(ticket WriteTicket) error {
	if r.clearGen.Load() != ticket.gen {
		return ErrCleared
	}
	diskGen, err := r.readDiskClearGenLocked()
	if err != nil {
		return fmt.Errorf("notes: check clear generation: %w", err)
	}
	if diskGen != ticket.diskGen {
		return ErrCleared
	}
	return nil
}

func (r *Repository) readDiskClearGenLocked() (string, error) {
	p := filepath.Join(r.notesDir, clearGenFileName)
	lfi, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if !lfi.Mode().IsRegular() || lfi.Size() > maxClearGenBytes {
		return "", errors.New("notes: invalid clear generation marker")
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !sfi.Mode().IsRegular() || !os.SameFile(lfi, sfi) {
		return "", errors.New("notes: invalid clear generation marker")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClearGenBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxClearGenBytes {
		return "", errors.New("notes: invalid clear generation marker")
	}
	return strings.TrimSpace(string(data)), nil
}

func (r *Repository) writeDiskClearGenLocked(marker string) error {
	nonce, err := randomHex(4)
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(r.notesDir, fmt.Sprintf(".clear_gen-%s.tmp", nonce))
	finalPath := filepath.Join(r.notesDir, clearGenFileName)

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
	if err != nil {
		return fmt.Errorf("notes: create clear marker temp: %w", err)
	}
	if _, err := io.WriteString(f, marker+"\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("notes: write clear marker temp: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("notes: sync clear marker temp: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("notes: close clear marker temp: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("notes: rename clear marker: %w", err)
	}
	return nil
}

func (r *Repository) createTempNoteLocked(ts time.Time, slug string) (filename, finalPath, tmpPath string, f *os.File, err error) {
	stamp := ts.UTC().Format("2006-01-02-150405")
	for attempt := 0; attempt < 8; attempt++ {
		suffix, err := randomHex(3) // 6 hex chars
		if err != nil {
			return "", "", "", nil, err
		}
		filename = fmt.Sprintf("%s-%s-%s.md", stamp, slug, suffix)
		finalPath = filepath.Join(r.notesDir, filename)
		if _, statErr := os.Lstat(finalPath); statErr == nil {
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", "", "", nil, fmt.Errorf("notes: stat target path: %w", statErr)
		}

		tmpNonce, err := randomHex(4)
		if err != nil {
			return "", "", "", nil, err
		}
		tmpPath = filepath.Join(r.notesDir, fmt.Sprintf(".%s-%s.tmp", strings.TrimSuffix(filename, ".md"), tmpNonce))
		f, err = os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", "", "", nil, fmt.Errorf("notes: create temp file: %w", err)
		}
		return filename, finalPath, tmpPath, f, nil
	}
	return "", "", "", nil, errors.New("notes: failed to allocate unique note filename")
}

func isSafeNoteFilename(name string) bool {
	if name == "" || len(name) > maxFilenameLen {
		return false
	}
	if name != filepath.Base(name) {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return false
	}
	if !strings.HasSuffix(name, ".md") {
		return false
	}
	stem := strings.TrimSuffix(name, ".md")
	if stem == "" {
		return false
	}
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha && !isDigit {
				return false
			}
			continue
		}
		if !isAlpha && !isDigit && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func formatNoteMarkdown(title string, ts time.Time, audioSource, summary string, actionItems []string, transcript string) string {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")

	b.WriteString("- **Timestamp:** ")
	b.WriteString(ts.UTC().Format(time.RFC3339))
	b.WriteByte('\n')

	src := sanitizeSingleLine(audioSource)
	if src == "" {
		src = "unknown"
	}
	b.WriteString("- **Audio Source:** ")
	b.WriteString(src)
	b.WriteString("\n\n")

	b.WriteString("## Summary / Key Points\n\n")
	trimmedSummary := strings.TrimSpace(summary)
	if trimmedSummary == "" {
		b.WriteString("_None_")
	} else {
		b.WriteString(trimmedSummary)
	}
	b.WriteString("\n\n")

	b.WriteString("## Action Items\n\n")
	writtenItem := false
	for _, item := range actionItems {
		clean := sanitizeSingleLine(item)
		if clean == "" {
			continue
		}
		b.WriteString("- ")
		b.WriteString(clean)
		b.WriteByte('\n')
		writtenItem = true
	}
	if !writtenItem {
		b.WriteString("- _None_\n")
	}
	b.WriteByte('\n')

	b.WriteString("## Transcript\n\n")
	trimmedTranscript := strings.TrimSpace(transcript)
	if trimmedTranscript == "" {
		b.WriteString("_None_")
	} else {
		b.WriteString(trimmedTranscript)
	}
	b.WriteByte('\n')

	return b.String()
}

func sanitizeSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func readNoteTitle(path string) string {
	lfi, err := os.Lstat(path)
	if err != nil || !lfi.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil || !sfi.Mode().IsRegular() || !os.SameFile(lfi, sfi) {
		return ""
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxTitleScanLen))
	if err != nil || len(buf) == 0 {
		return ""
	}
	line := string(buf)
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "# ") {
		return strings.TrimSpace(strings.TrimPrefix(line, "# "))
	}
	return ""
}

func randomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("notes: random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
