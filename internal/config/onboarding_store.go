package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/control"
)

const (
	onboardingFileName = "onboarding.json"
	maxOnboardingBytes = 32 * 1024 // Bounded fail-closed ceiling for zero-PII onboarding state.
)

// OnboardingStore persists control.OnboardingState atomically in <UserConfigDir>/DiveMakeup/onboarding.json
// with 0o700/0o600 permissions, strict schema validation, and fail-safe corruption reset (Pi P1-4).
type OnboardingStore struct {
	path  string
	nowFn func() time.Time
}

// DefaultOnboardingPath resolves <UserConfigDir>/DiveMakeup/onboarding.json.
func DefaultOnboardingPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return "", fmt.Errorf("config: resolve user config dir for onboarding: %w", err)
	}
	return filepath.Join(base, configDirName, onboardingFileName), nil
}

// OnboardingPathForConfig places onboarding.json beside configPath (or DefaultOnboardingPath when empty).
func OnboardingPathForConfig(configPath string) (string, error) {
	trimmed := strings.TrimSpace(configPath)
	if trimmed == "" {
		return DefaultOnboardingPath()
	}
	return filepath.Join(filepath.Dir(filepath.Clean(trimmed)), onboardingFileName), nil
}

// NewOnboardingStore creates an atomic OnboardingStore targeting path (defaulting to DefaultOnboardingPath).
func NewOnboardingStore(path string) (*OnboardingStore, error) {
	if strings.TrimSpace(path) == "" {
		var err error
		path, err = DefaultOnboardingPath()
		if err != nil {
			return nil, err
		}
	}
	return &OnboardingStore{
		path:  filepath.Clean(path),
		nowFn: time.Now,
	}, nil
}

// Path returns the resolved onboarding.json file path.
func (s *OnboardingStore) Path() string { return s.path }

// Load reads and strictly validates onboarding.json. Missing files return defaults.
// Legacy v1 files are losslessly migrated to v2 and persisted atomically best-effort.
// Forward schema versions (> control.OnboardingSchemaVersion) return ErrUnsupportedSchemaVersion
// without quarantining or modifying the file. Oversized, secret-leaking, or malformed files
// quarantine safely and reset to control.DefaultOnboardingState().
func (s *OnboardingStore) Load() (control.OnboardingState, bool, error) {
	mu := lockForPath(s.path)
	mu.Lock()
	defer mu.Unlock()

	raw, origInfo, err := readBoundedFileWithInfo(s.path, maxOnboardingBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return control.DefaultOnboardingState(), false, nil
		}
		if errors.Is(err, errConfigTooLarge) {
			s.quarantineCorruptOnboardingLocked(origInfo)
			return control.DefaultOnboardingState(), true, nil
		}
		return control.DefaultOnboardingState(), false, fmt.Errorf("config: read onboarding state: %w", err)
	}

	st, migrated, parseErr := parseOnboardingJSON(raw)
	if parseErr != nil {
		if errors.Is(parseErr, ErrUnsupportedSchemaVersion) {
			// Non-destructive forward-version read-only fallback.
			return control.DefaultOnboardingState(), false, ErrUnsupportedSchemaVersion
		}
		s.quarantineCorruptOnboardingLocked(origInfo)
		return control.DefaultOnboardingState(), true, nil
	}
	if migrated && s.sameFileLocked(origInfo) {
		_ = s.saveLocked(st)
	}
	return st, false, nil
}

// Save atomically persists st to onboarding.json with 0o600 permissions + fsync + rename.
func (s *OnboardingStore) Save(st control.OnboardingState) error {
	clean := st.Clone()
	if clean.SchemaVersion != control.OnboardingSchemaVersion {
		clean.SchemaVersion = control.OnboardingSchemaVersion
	}
	if !control.ValidOnboardingStep(clean.Step) {
		return fmt.Errorf("%w: invalid onboarding step %q", ErrInvalidConfig, clean.Step)
	}
	if clean.TCCRestartCount < 0 {
		clean.TCCRestartCount = 0
	}
	if len(clean.CompletedSandboxes) > 16 {
		return fmt.Errorf("%w: too many completed_sandboxes entries", ErrInvalidConfig)
	}

	mu := lockForPath(s.path)
	mu.Lock()
	defer mu.Unlock()
	return s.saveLocked(clean)
}

func (s *OnboardingStore) saveLocked(clean control.OnboardingState) error {
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return fmt.Errorf("config: marshal onboarding state: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxOnboardingBytes {
		return fmt.Errorf("%w: onboarding state exceeds %d byte limit", ErrInvalidConfig, maxOnboardingBytes)
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create onboarding dir: %w", err)
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Errorf("config: entropy for onboarding temp file: %w", err)
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%s", filepath.Base(s.path), hex.EncodeToString(rnd[:])))

	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("config: open onboarding temp file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: write onboarding temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: sync onboarding temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("config: close onboarding temp file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("config: atomic rename onboarding state: %w", err)
	}
	cleanup = false
	syncParentDir(dir)
	return nil
}

func parseOnboardingJSON(raw []byte) (st control.OnboardingState, migrated bool, err error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return control.OnboardingState{}, false, errors.New("empty onboarding json")
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return control.OnboardingState{}, false, errors.New("malformed onboarding json")
	}
	if hasForbiddenSecretKey(generic) {
		return control.OnboardingState{}, false, ErrInlineSecretForbidden
	}

	// Probe schema_version without DisallowUnknownFields so forward schemas are preserved untouched.
	var probe struct {
		SchemaVersion *int `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || probe.SchemaVersion == nil {
		return control.OnboardingState{}, false, errors.New("missing onboarding schema_version")
	}
	if *probe.SchemaVersion > control.OnboardingSchemaVersion {
		return control.OnboardingState{}, false, ErrUnsupportedSchemaVersion
	}

	if *probe.SchemaVersion == 1 {
		v1 := control.DefaultOnboardingState()
		v1.SchemaVersion = 0
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v1); err != nil {
			return control.OnboardingState{}, false, errors.New("onboarding v1 schema mismatch")
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			return control.OnboardingState{}, false, errors.New("trailing onboarding json")
		}
		if v1.SchemaVersion != 1 || !control.ValidOnboardingV1Step(v1.Step) || v1.TCCRestartCount < 0 || len(v1.CompletedSandboxes) > 16 {
			return control.OnboardingState{}, false, ErrInvalidConfig
		}
		return control.MigrateOnboardingV1ToV2(v1), true, nil
	}

	if *probe.SchemaVersion != control.OnboardingSchemaVersion {
		return control.OnboardingState{}, false, errors.New("invalid onboarding schema_version")
	}

	st = control.DefaultOnboardingState()
	st.SchemaVersion = 0
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return control.OnboardingState{}, false, errors.New("onboarding schema mismatch")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return control.OnboardingState{}, false, errors.New("trailing onboarding json")
	}
	if st.SchemaVersion != control.OnboardingSchemaVersion || !control.ValidOnboardingStep(st.Step) || st.TCCRestartCount < 0 || len(st.CompletedSandboxes) > 16 {
		return control.OnboardingState{}, false, ErrInvalidConfig
	}
	return st.Clone(), false, nil
}

func (s *OnboardingStore) sameFileLocked(origInfo os.FileInfo) bool {
	if origInfo == nil {
		return true
	}
	curInfo, statErr := os.Stat(s.path)
	return statErr == nil && os.SameFile(origInfo, curInfo)
}

func (s *OnboardingStore) quarantineCorruptOnboardingLocked(origInfo os.FileInfo) {
	if !s.sameFileLocked(origInfo) {
		return
	}
	backup := fmt.Sprintf("%s.corrupt.%d", s.path, s.nowFn().UTC().UnixNano())
	if err := os.Rename(s.path, backup); err == nil {
		syncParentDir(filepath.Dir(s.path))
	}
}
