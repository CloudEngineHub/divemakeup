package ui

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
)

type recordingSecretStore struct {
	mu          sync.Mutex
	inner       *config.MemorySecretStore
	deleteCalls []config.SecretKey
	setCalls    []config.SecretKey
	failDelete  map[config.SecretKey]error
	failSet     map[config.SecretKey]error
	lastGetBufs [][]byte
}

func newRecordingSecretStore() *recordingSecretStore {
	return &recordingSecretStore{
		inner:      config.NewMemorySecretStore(),
		failDelete: make(map[config.SecretKey]error),
		failSet:    make(map[config.SecretKey]error),
	}
}

func (r *recordingSecretStore) Get(key config.SecretKey) ([]byte, error) {
	b, err := r.inner.Get(key)
	if err == nil {
		r.mu.Lock()
		r.lastGetBufs = append(r.lastGetBufs, b)
		r.mu.Unlock()
	}
	return b, err
}

func (r *recordingSecretStore) Set(key config.SecretKey, value []byte) error {
	r.mu.Lock()
	r.setCalls = append(r.setCalls, key)
	err := r.failSet[key]
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.inner.Set(key, value)
}

func (r *recordingSecretStore) Delete(key config.SecretKey) error {
	r.mu.Lock()
	r.deleteCalls = append(r.deleteCalls, key)
	err := r.failDelete[key]
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.inner.Delete(key)
}

func (r *recordingSecretStore) Has(key config.SecretKey) (bool, error) {
	return r.inner.Has(key)
}

func (r *recordingSecretStore) counts() (sets, deletes int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.setCalls), len(r.deleteCalls)
}

func (r *recordingSecretStore) resetCalls() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setCalls = nil
	r.deleteCalls = nil
}

func (r *recordingSecretStore) mustRaw(t *testing.T, key config.SecretKey) string {
	t.Helper()
	b, err := r.inner.Get(key)
	if err != nil {
		t.Fatalf("expected secret %s to exist, got err=%v", key, err)
	}
	defer config.ZeroBytes(b)
	return string(b)
}

func (r *recordingSecretStore) mustMissing(t *testing.T, key config.SecretKey) {
	t.Helper()
	has, err := r.inner.Has(key)
	if err != nil {
		t.Fatalf("Has(%s) error: %v", key, err)
	}
	if has {
		t.Fatalf("expected secret %s to be deleted, but it still exists", key)
	}
}

func (r *recordingSecretStore) assertAllGetBufsZeroed(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, buf := range r.lastGetBufs {
		for j, b := range buf {
			if b != 0 {
				t.Fatalf("backup buffer %d byte %d was not zeroed (got %d)", i, j, b)
			}
		}
	}
}

func newTestSettingsTxCore(t *testing.T, cfg config.Config, secrets config.SecretStore) (*SessionCore, *config.Store, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfgStore, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("seed config.json: %v", err)
	}
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: cfgStore,
		Secrets:     secrets,
	})
	t.Cleanup(func() { core.Close() })
	return core, cfgStore, cfgPath
}

func TestV0111SettingsTxValidationFailureLeavesSecretsAndDraftsUntouched(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://old-custom.example/v1"
	cfg.Provider.CustomModel = "m1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-old-custom-secret"))
	core, cfgStore, _ := newTestSettingsTxCore(t, cfg, secrets)

	// (a1) Invalid config fails Validate() with zero secret Delete/Set calls.
	badCfg := cfg.Clone()
	badCfg.Provider.CustomBaseURL = "ftp://not-http.example/v1"
	rawNew := []byte("sk-new-secret-key")
	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     badCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
		StagedKeys: []StagedKeyEntry{{Key: config.SecretKeyCustomAPIKey, Raw: bytes.Clone(rawNew), Digest: sha256.Sum256(rawNew)}},
	})
	if res.Err == nil || res.ConfigCommitted {
		t.Fatalf("expected validation error without commit, got %+v", res)
	}
	if sets, deletes := secrets.counts(); sets != 0 || deletes != 0 {
		t.Fatalf("expected zero secret mutations on validation failure, got sets=%d deletes=%d", sets, deletes)
	}
	if got := secrets.mustRaw(t, config.SecretKeyCustomAPIKey); got != "sk-old-custom-secret" {
		t.Fatalf("old secret mutated: %q", got)
	}

	// (a2) Custom Validate callback (e.g. hotkey conflict) fails with zero secret/disk mutations.
	hotkeyErr := errors.New("hotkey conflict")
	nextCfg := cfg.Clone()
	nextCfg.Provider.CustomBaseURL = "https://new-custom.example/v1"
	stagedRaw := []byte("sk-staged-hotkey-fail")
	res2 := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     nextCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
		StagedKeys: []StagedKeyEntry{{Key: config.SecretKeyCustomAPIKey, Raw: stagedRaw, Digest: sha256.Sum256(stagedRaw)}},
		Validate:   func(_, _ config.Config) error { return hotkeyErr },
	})
	if !errors.Is(res2.Err, hotkeyErr) || res2.ConfigCommitted {
		t.Fatalf("expected hotkey conflict error without commit, got %+v", res2)
	}
	for i, b := range stagedRaw {
		if b != 0 {
			t.Fatalf("staged raw byte %d was not zeroed", i)
		}
	}
	if sets, deletes := secrets.counts(); sets != 0 || deletes != 0 {
		t.Fatalf("expected zero secret mutations on Validate callback failure, got sets=%d deletes=%d", sets, deletes)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if loaded.Config.Provider.CustomBaseURL != "https://old-custom.example/v1" {
		t.Fatalf("config.json should be unchanged, got %q", loaded.Config.Provider.CustomBaseURL)
	}
}

func TestV0111SettingsTxStaleDeleteFailureRestoresDeletedSlotsAndAbortsConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://old-custom.example/v1"
	cfg.Provider.CustomModel = "m1"
	cfg.Planner.Enabled = true
	cfg.Planner.BaseURL = "https://old-planner.example/v1"
	cfg.Planner.Model = "p1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-old-custom"))
	_ = secrets.inner.Set(config.SecretKeyPlannerAPIKey, []byte("sk-old-planner"))
	// Fail deleting the SECOND stale slot (hostBoundSecretSlotOrder puts Custom before Planner).
	secrets.failDelete[config.SecretKeyPlannerAPIKey] = errors.New("keychain delete failed")

	core, cfgStore, _ := newTestSettingsTxCore(t, cfg, secrets)

	nextCfg := cfg.Clone()
	nextCfg.Provider.CustomBaseURL = "https://new-custom.example/v1"
	nextCfg.Planner.BaseURL = "https://new-planner.example/v1"

	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config: nextCfg,
		StaleHosts: map[config.SecretKey]string{
			config.SecretKeyCustomAPIKey:  "https://new-custom.example",
			config.SecretKeyPlannerAPIKey: "https://new-planner.example",
		},
	})
	if res.Err == nil || res.ConfigCommitted {
		t.Fatalf("expected delete failure without config commit, got %+v", res)
	}
	if len(res.ClearedHosts) != 0 {
		t.Fatalf("expected empty ClearedHosts on rolled-back delete failure, got %v", res.ClearedHosts)
	}
	// First deleted slot MUST be restored, second untouched, backups zeroed.
	if got := secrets.mustRaw(t, config.SecretKeyCustomAPIKey); got != "sk-old-custom" {
		t.Fatalf("first stale slot not restored: got %q", got)
	}
	if got := secrets.mustRaw(t, config.SecretKeyPlannerAPIKey); got != "sk-old-planner" {
		t.Fatalf("second stale slot corrupted: got %q", got)
	}
	secrets.assertAllGetBufsZeroed(t)

	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if loaded.Config.Provider.CustomBaseURL != "https://old-custom.example/v1" {
		t.Fatalf("config.json must NOT be saved when stale Delete fails, got %q", loaded.Config.Provider.CustomBaseURL)
	}
}

func TestV0111SettingsTxConfigSaveFailureRestoresOldHostKeyAndZeroesBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod read-only dir test is POSIX-only")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses POSIX directory write permissions")
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://old-custom.example/v1"
	cfg.Provider.CustomModel = "m1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-old-host-key"))
	core, cfgStore, cfgPath := newTestSettingsTxCore(t, cfg, secrets)
	dir := filepath.Dir(cfgPath)

	// Make config directory read-only so atomic temp-file save fails cleanly.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod ro: %v", err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()

	nextCfg := cfg.Clone()
	nextCfg.Provider.CustomBaseURL = "https://new-custom.example/v1"
	stagedRaw := []byte("sk-new-host-key")
	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     nextCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
		StagedKeys: []StagedKeyEntry{{Key: config.SecretKeyCustomAPIKey, Raw: stagedRaw, Digest: sha256.Sum256(stagedRaw)}},
	})
	if res.Err == nil || res.ConfigCommitted {
		t.Fatalf("expected cfgStore.Save failure, got %+v", res)
	}
	if got := secrets.mustRaw(t, config.SecretKeyCustomAPIKey); got != "sk-old-host-key" {
		t.Fatalf("expected old-host key restored on config save failure, got %q", got)
	}
	secrets.assertAllGetBufsZeroed(t)

	_ = os.Chmod(dir, 0o700)
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if loaded.Config.Provider.CustomBaseURL != "https://old-custom.example/v1" {
		t.Fatalf("disk config should still point to old host, got %q", loaded.Config.Provider.CustomBaseURL)
	}
}

func TestV0111SettingsTxConfigSaveAndRollbackRestoreFailureJoined(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod read-only dir test is POSIX-only")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses POSIX directory write permissions")
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://old-custom.example/v1"
	cfg.Provider.CustomModel = "m1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-old-host-key"))
	restoreErr := errors.New("keychain locked during rollback")
	secrets.failSet[config.SecretKeyCustomAPIKey] = restoreErr

	core, _, cfgPath := newTestSettingsTxCore(t, cfg, secrets)
	dir := filepath.Dir(cfgPath)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod ro: %v", err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()

	nextCfg := cfg.Clone()
	nextCfg.Provider.CustomBaseURL = "https://new-custom.example/v1"
	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     nextCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
	})
	if res.Err == nil || res.ConfigCommitted {
		t.Fatalf("expected save+rollback error without commit, got %+v", res)
	}
	if !errors.Is(res.Err, restoreErr) {
		t.Fatalf("expected res.Err to wrap rollback restore error %v, got %v", restoreErr, res.Err)
	}
	if !bytes.Contains([]byte(res.Err.Error()), []byte("rollback secret restore failed")) {
		t.Fatalf("expected res.Err to mention rollback secret restore failed, got %v", res.Err)
	}
	if !bytes.Contains([]byte(res.Err.Error()), []byte("permission denied")) {
		t.Fatalf("expected res.Err to retain cfgStore.Save failure, got %v", res.Err)
	}
	secrets.assertAllGetBufsZeroed(t)
}

func TestV0111SettingsTxNewKeySetFailureKeepsCommittedConfigAndNeverRestoresOldKey(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://old-custom.example/v1"
	cfg.Provider.CustomModel = "m1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-old-host-key"))
	// Fail writing the second staged key AFTER config.json has already committed.
	secrets.failSet[config.SecretKeyOpenAIAPIKey] = errors.New("keychain locked on write")

	core, cfgStore, _ := newTestSettingsTxCore(t, cfg, secrets)

	nextCfg := cfg.Clone()
	nextCfg.Provider.CustomBaseURL = "https://new-custom.example/v1"
	customRaw := []byte("sk-new-custom-ok")
	openaiRaw := []byte("sk-openai-fail")
	wantCustomDigest := sha256.Sum256(customRaw)

	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     nextCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
		StagedKeys: []StagedKeyEntry{
			{Key: config.SecretKeyCustomAPIKey, Raw: customRaw, Digest: wantCustomDigest},
			{Key: config.SecretKeyOpenAIAPIKey, Raw: openaiRaw, Digest: sha256.Sum256(openaiRaw)},
		},
	})
	if res.Err == nil {
		t.Fatal("expected error when second key Set fails")
	}
	if !res.ConfigCommitted {
		t.Fatal("config.json must stay committed when Set fails in step 4")
	}
	if res.FailedKeySlot != config.SecretKeyOpenAIAPIKey {
		t.Fatalf("FailedKeySlot=%q, want %q", res.FailedKeySlot, config.SecretKeyOpenAIAPIKey)
	}
	if len(res.SavedKeys) != 1 || res.SavedKeys[0].Key != config.SecretKeyCustomAPIKey || res.SavedKeys[0].Digest != wantCustomDigest {
		t.Fatalf("unexpected SavedKeys: %+v", res.SavedKeys)
	}
	if got := secrets.mustRaw(t, config.SecretKeyCustomAPIKey); got != "sk-new-custom-ok" {
		t.Fatalf("succeeded key must remain stored, got %q", got)
	}
	secrets.mustMissing(t, config.SecretKeyOpenAIAPIKey)
	secrets.assertAllGetBufsZeroed(t)

	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if loaded.Config.Provider.CustomBaseURL != "https://new-custom.example/v1" {
		t.Fatalf("disk config should remain on new host, got %q", loaded.Config.Provider.CustomBaseURL)
	}

	// Also verify when NO new key is written for the cleared stale slot and a different key Set fails,
	// the OLD key is NEVER restored onto the new host!
	secrets2 := newRecordingSecretStore()
	_ = secrets2.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-never-leak-to-new-host"))
	secrets2.failSet[config.SecretKeyGeminiAPIKey] = errors.New("keychain write denied")
	core2, _, _ := newTestSettingsTxCore(t, cfg, secrets2)

	geminiRaw := []byte("AIzaSyFailWriteKey")
	res2 := core2.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     nextCfg,
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://new-custom.example"},
		StagedKeys: []StagedKeyEntry{
			{Key: config.SecretKeyGeminiAPIKey, Raw: geminiRaw, Digest: sha256.Sum256(geminiRaw)},
		},
	})
	if res2.Err == nil || !res2.ConfigCommitted {
		t.Fatalf("expected committed config with keyErr, got %+v", res2)
	}
	secrets2.mustMissing(t, config.SecretKeyCustomAPIKey)
	secrets2.assertAllGetBufsZeroed(t)
}

func TestV0111SettingsTxSkipsUnchangedHostAndSupportsUIOnCommitSettings(t *testing.T) {
	mygoui.TakeTurn(t)
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "https://same-custom.example/v1"
	cfg.Provider.CustomModel = "m1"

	secrets := newRecordingSecretStore()
	_ = secrets.inner.Set(config.SecretKeyCustomAPIKey, []byte("sk-keep-unchanged"))
	core, _, _ := newTestSettingsTxCore(t, cfg, secrets)

	// Passing an unchanged slot in StaleHosts must NOT delete its key.
	res := core.CommitSettingsTransaction(SettingsCommitRequest{
		Config:     cfg.Clone(),
		StaleHosts: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://same-custom.example"},
	})
	if res.Err != nil || !res.ConfigCommitted {
		t.Fatalf("unexpected error: %+v", res)
	}
	if _, deletes := secrets.counts(); deletes != 0 {
		t.Fatalf("expected zero deletes for unchanged host, got %d", deletes)
	}
	if got := secrets.mustRaw(t, config.SecretKeyCustomAPIKey); got != "sk-keep-unchanged" {
		t.Fatalf("unchanged key was unexpectedly modified: %q", got)
	}

	// Verify UI Save Changes button routes through OnCommitSettings, clears succeeded draft, keeps failed draft.
	// In config.AllTrackedSecretKeys(), SecretKeyOpenAIAPIKey precedes SecretKeyCustomAPIKey.
	secrets.resetCalls()
	secrets.failSet[config.SecretKeyCustomAPIKey] = errors.New("write denied")
	st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, true, nil)
	st.OnCommitSettings = core.CommitSettingsTransaction
	st.OnCheckKey = core.HasAPIKey
	st.KeyVault.DraftFor(config.SecretKeyOpenAIAPIKey).Set("sk-ui-openai-ok")
	st.KeyVault.DraftFor(config.SecretKeyCustomAPIKey).Set("sk-ui-custom-fail")

	tt := mygoui.NewTester(func() { RenderSettings(st) }, 920, 640)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(copyFor(LangEN).SettingsSaveBtn); err != nil {
		t.Fatalf("click Save Changes: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if !st.Saving.Get() && st.FeedbackText.Get() != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !st.FeedbackError.Get() {
		t.Fatalf("expected error feedback when Custom Set failed, got %q", st.FeedbackText.Get())
	}
	if got := st.KeyVault.DraftFor(config.SecretKeyOpenAIAPIKey).Get(); got != "" {
		t.Fatalf("succeeded key draft must be cleared, got len=%d", len(got))
	}
	if got := st.KeyVault.DraftFor(config.SecretKeyCustomAPIKey).Get(); got != "sk-ui-custom-fail" {
		t.Fatalf("failed key draft must stay intact, got %q", got)
	}

	// Verify SaveSlotKeyFromDraft and clearSlotKeyFromUI route through OnCommitSettings (KeyOnly).
	delete(secrets.failSet, config.SecretKeyCustomAPIKey)
	var keyOnlyCalls []SettingsCommitRequest
	st2 := NewSettingsState(mygoui.NewSignal(LangEN), cfg, true, nil)
	st2.OnCommitSettings = func(req SettingsCommitRequest) SettingsCommitResult {
		keyOnlyCalls = append(keyOnlyCalls, req)
		return core.CommitSettingsTransaction(req)
	}
	st2.KeyVault.DraftFor(config.SecretKeyCustomAPIKey).Set("sk-instant-save")
	if err := st2.SaveSlotKeyFromDraft(config.SecretKeyCustomAPIKey); err != nil {
		t.Fatalf("SaveSlotKeyFromDraft via OnCommitSettings: %v", err)
	}
	if len(keyOnlyCalls) != 1 || !keyOnlyCalls[0].KeyOnly || len(keyOnlyCalls[0].StagedKeys) != 1 {
		t.Fatalf("expected KeyOnly save request, got %+v", keyOnlyCalls)
	}
	st2.clearSlotKeyFromUI(config.SecretKeyCustomAPIKey, true, copyFor(LangEN))
	if len(keyOnlyCalls) != 2 || !keyOnlyCalls[1].KeyOnly || len(keyOnlyCalls[1].DeleteKeys) != 1 {
		t.Fatalf("expected KeyOnly delete request, got %+v", keyOnlyCalls)
	}
	secrets.mustMissing(t, config.SecretKeyCustomAPIKey)

	// Verify KeyOnly rejects ExpectedOrigins mismatch cleanly.
	if err := core.CommitSettingsTransaction(SettingsCommitRequest{
		KeyOnly:         true,
		ExpectedOrigins: map[config.SecretKey]string{config.SecretKeyCustomAPIKey: "https://other-origin.example"},
		StagedKeys: []StagedKeyEntry{
			{Key: config.SecretKeyCustomAPIKey, Raw: []byte("sk-should-reject")},
		},
	}).Err; err == nil {
		t.Fatal("expected ExpectedOrigins mismatch to fail closed")
	}
}

func TestSaveLanguageDiskFailureKeepsMemoryConsistent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod read-only dir test is POSIX-only")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses POSIX directory write permissions")
	}
	cfg := config.DefaultConfig()
	cfg.UI.Language = "en"
	core, _, cfgPath := newTestSettingsTxCore(t, cfg, config.NewMemorySecretStore())
	core.SetEffectiveLanguage(LangEN)

	dir := filepath.Dir(cfgPath)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod ro: %v", err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()

	if err := core.SaveLanguage("ja"); err == nil {
		t.Fatal("expected SaveLanguage to fail when config directory is read-only")
	}
	if got := core.EffectiveLanguage(); got != LangEN {
		t.Fatalf("EffectiveLanguage mutated on disk failure: got %q, want %q", got, LangEN)
	}
	if got := core.Config().UI.Language; got != "en" {
		t.Fatalf("c.cfg.UI.Language mutated on disk failure: got %q, want %q", got, "en")
	}

	// Restore permissions and confirm SaveLanguage updates both disk and memory on success.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod rw: %v", err)
	}
	if err := core.SaveLanguage("ja"); err != nil {
		t.Fatalf("SaveLanguage(ja) after restoring dir: %v", err)
	}
	if got := core.EffectiveLanguage(); got != LangJA {
		t.Fatalf("EffectiveLanguage=%q, want %q", got, LangJA)
	}
	if got := core.Config().UI.Language; got != "ja" {
		t.Fatalf("c.cfg.UI.Language=%q, want %q", got, "ja")
	}
}

type blockingPrefObserver struct {
	DetailedObserver
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingPrefObserver) SetPrivacyPreferences(bool, []string) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
}

func (b *blockingPrefObserver) Close() error { return nil }

func TestV0111SettingsTxHoldsTransitioningDuringPostUnlockSideEffects(t *testing.T) {
	cfg := config.DefaultConfig()
	core, _, _ := newTestSettingsTxCore(t, cfg, config.NewMemorySecretStore())
	obs := &blockingPrefObserver{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	core.observer = obs

	// Verify KeyOnly deletion populates DeletedKeys.
	if err := core.secrets.Set(config.SecretKeyOpenAIAPIKey, []byte("sk-del-test")); err != nil {
		t.Fatal(err)
	}
	delRes := core.CommitSettingsTransaction(SettingsCommitRequest{
		KeyOnly:    true,
		DeleteKeys: []config.SecretKey{config.SecretKeyOpenAIAPIKey},
	})
	if delRes.Err != nil || len(delRes.DeletedKeys) != 1 || delRes.DeletedKeys[0] != config.SecretKeyOpenAIAPIKey {
		t.Fatalf("expected DeletedKeys=[%s], got %+v", config.SecretKeyOpenAIAPIKey, delRes)
	}

	next := cfg.Clone()
	next.UI.Language = "en"
	done := make(chan SettingsCommitResult, 1)
	go func() {
		done <- core.CommitSettingsTransaction(SettingsCommitRequest{Config: next})
	}()

	select {
	case <-obs.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-unlock applyRuntimePreferences")
	}

	// While post-unlock side effects are executing, concurrent SaveConfig and CommitSettingsTransaction
	// MUST still see c.transitioning == true and fail closed with ErrReauthInProgress.
	if _, _, err := core.SaveConfig(next); !errors.Is(err, ErrReauthInProgress) {
		close(obs.release)
		t.Fatalf("concurrent SaveConfig during post-unlock side effects: got err=%v, want ErrReauthInProgress", err)
	}
	concRes := core.CommitSettingsTransaction(SettingsCommitRequest{Config: next})
	if !errors.Is(concRes.Err, ErrReauthInProgress) {
		close(obs.release)
		t.Fatalf("concurrent CommitSettingsTransaction during post-unlock side effects: got err=%v, want ErrReauthInProgress", concRes.Err)
	}

	close(obs.release)
	if res := <-done; res.Err != nil || !res.ConfigCommitted {
		t.Fatalf("CommitSettingsTransaction failed: %+v", res)
	}
	// Once returned, transitioning must be released so follow-up saves succeed.
	if _, _, err := core.SaveConfig(next); err != nil {
		t.Fatalf("SaveConfig after transaction completed failed: %v", err)
	}
}
