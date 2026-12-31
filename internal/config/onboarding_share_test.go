package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
)

func TestShareSelectionTransitionsAndNilRoundTrip(t *testing.T) {
	visible := []string{"disp-1", "disp-2", "disp-3"}

	// 1. Single-select stays SharePinnedDisplay with non-nil []string{"disp-1"}.
	sh, hasAuth := ApplyDisplaySelection(ShareConfig{DefaultShareMode: domain.ShareDisabled, AuthorizedDisplayIDs: []string{}}, visible, "disp-1", true)
	if !hasAuth || sh.DefaultShareMode != domain.SharePinnedDisplay || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-1"}) {
		t.Fatalf("single display selection unexpected: %+v hasAuth=%v", sh, hasAuth)
	}

	// 2. Selecting 2nd display migrates SharePinnedDisplay -> ShareExplicitDisplays automatically (ZCode P1-1).
	sh, hasAuth = ApplyDisplaySelection(sh, visible, "disp-2", true)
	if !hasAuth || sh.DefaultShareMode != domain.ShareExplicitDisplays || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-1", "disp-2"}) || !sh.IncludeSecondaryTile {
		t.Fatalf("multi display migration unexpected: %+v hasAuth=%v", sh, hasAuth)
	}

	// 3. Unchecking one display under ShareFollowActive(nil) MUST materialize remaining displays (NEVER remain nil; Pi P0-2 & ZCode P1-1).
	unrestrictedFollow := ShareConfig{DefaultShareMode: domain.ShareFollowActive, AuthorizedDisplayIDs: nil}
	sh, hasAuth = ApplyDisplaySelection(unrestrictedFollow, visible, "disp-2", false)
	if !hasAuth || sh.DefaultShareMode != domain.ShareExplicitDisplays || sh.AuthorizedDisplayIDs == nil || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-1", "disp-3"}) {
		t.Fatalf("ShareFollowActive(nil) untoggle failed to materialize non-nil subset: %+v", sh)
	}

	// 4. Unchecking the last remaining display produces ShareDisabled + non-nil []string{} (never JSON null).
	sh, hasAuth = ApplyDisplaySelection(ShareConfig{DefaultShareMode: domain.SharePinnedDisplay, AuthorizedDisplayIDs: []string{"disp-1"}}, visible, "disp-1", false)
	if hasAuth || sh.DefaultShareMode != domain.ShareDisabled || sh.AuthorizedDisplayIDs == nil || len(sh.AuthorizedDisplayIDs) != 0 {
		t.Fatalf("deselecting last display must yield ShareDisabled + []string{}, got %#v hasAuth=%v", sh, hasAuth)
	}

	// 5. Save -> Load JSON round-trip preserves non-nil []string{} (not JSON null) AND output_route.
	dir := t.TempDir()
	st, err := NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := DefaultConfig()
	cfg.Share = sh
	cfg.Audio.OutputRoute = AudioRouteHeadphones
	if err := st.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	rawBytes, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(rawBytes), `"authorized_display_ids": []`) {
		t.Fatalf("expected non-null empty JSON array in config.json, got:\n%s", string(rawBytes))
	}
	loaded, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Config.Share.AuthorizedDisplayIDs == nil || len(loaded.Config.Share.AuthorizedDisplayIDs) != 0 {
		t.Fatalf("reloaded AuthorizedDisplayIDs must remain non-nil empty slice, got %#v", loaded.Config.Share.AuthorizedDisplayIDs)
	}
	if loaded.Config.Audio.OutputRoute != AudioRouteHeadphones {
		t.Fatalf("reloaded OutputRoute = %q want headphones", loaded.Config.Audio.OutputRoute)
	}

	// 6. Topology validation detects vanished pinned display fail-closed (Pi P1-7).
	pinnedCfg := NormalizeShareSelection([]string{"disp-stale"})
	valid, missing, ok := ValidateAuthorizedDisplaysAgainstTopology(pinnedCfg, visible)
	if ok || len(valid) != 0 || !slices.Equal(missing, []string{"disp-stale"}) {
		t.Fatalf("expected vanished pinned display fail-closed, got valid=%v missing=%v ok=%v", valid, missing, ok)
	}
}

func TestApplyDisplaySelectionPrunesGhostIDs(t *testing.T) {
	visible := []string{"disp-retina", "disp-dell-new"}

	// 1. Dual display with ghost old DELL ID: toggling visible displays off & on prunes ghost cleanly.
	withGhost := ShareConfig{
		DefaultShareMode:     domain.ShareExplicitDisplays,
		AuthorizedDisplayIDs: []string{"disp-dell-new", "disp-dell-old", "disp-retina"},
		IncludeSecondaryTile: true,
	}
	sh, hasAuth := ApplyDisplaySelection(withGhost, visible, "disp-dell-new", false)
	if !hasAuth || sh.DefaultShareMode != domain.SharePinnedDisplay || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-retina"}) {
		t.Fatalf("toggle off dell-new must prune ghost and pin retina, got %+v hasAuth=%v", sh, hasAuth)
	}
	sh, hasAuth = ApplyDisplaySelection(sh, visible, "disp-dell-new", true)
	if !hasAuth || sh.DefaultShareMode != domain.ShareExplicitDisplays || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-dell-new", "disp-retina"}) {
		t.Fatalf("re-enabling dell-new must not restore ghost, got %+v hasAuth=%v", sh, hasAuth)
	}

	// 2. Toggle both off -> ShareDisabled + []string{}, then both back on -> only visible IDs.
	sh, hasAuth = ApplyDisplaySelection(withGhost, visible, "disp-retina", false)
	if !hasAuth || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-dell-new"}) {
		t.Fatalf("toggle off retina with ghost must keep only dell-new, got %+v hasAuth=%v", sh, hasAuth)
	}
	sh, hasAuth = ApplyDisplaySelection(sh, visible, "disp-dell-new", false)
	if hasAuth || sh.DefaultShareMode != domain.ShareDisabled || sh.AuthorizedDisplayIDs == nil || len(sh.AuthorizedDisplayIDs) != 0 {
		t.Fatalf("toggle off last visible display must yield ShareDisabled + []string{}, got %#v hasAuth=%v", sh, hasAuth)
	}
	sh, hasAuth = ApplyDisplaySelection(sh, visible, "disp-retina", true)
	if !hasAuth || sh.DefaultShareMode != domain.SharePinnedDisplay || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-retina"}) {
		t.Fatalf("re-enabling retina must yield SharePinnedDisplay without ghost, got %+v hasAuth=%v", sh, hasAuth)
	}
	sh, hasAuth = ApplyDisplaySelection(sh, visible, "disp-dell-new", true)
	if !hasAuth || sh.DefaultShareMode != domain.ShareExplicitDisplays || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-dell-new", "disp-retina"}) {
		t.Fatalf("re-enabling both must contain only visible displays, got %+v hasAuth=%v", sh, hasAuth)
	}

	// 3. Selecting Built-in Retina when only a ghost ID was saved yields SharePinnedDisplay with ONLY Retina.
	ghostOnly := ShareConfig{
		DefaultShareMode:     domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: []string{"disp-dell-old"},
	}
	sh, hasAuth = ApplyDisplaySelection(ghostOnly, visible, "disp-retina", true)
	if !hasAuth || sh.DefaultShareMode != domain.SharePinnedDisplay || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-retina"}) {
		t.Fatalf("selecting retina over ghost-only must yield SharePinnedDisplay([disp-retina]), got %+v hasAuth=%v", sh, hasAuth)
	}

	// 4. Unchecking the only visible authorized display while ghost is present fails closed to ShareDisabled + []string{}.
	retinaPlusGhost := ShareConfig{
		DefaultShareMode:     domain.ShareExplicitDisplays,
		AuthorizedDisplayIDs: []string{"disp-dell-old", "disp-retina"},
		IncludeSecondaryTile: true,
	}
	sh, hasAuth = ApplyDisplaySelection(retinaPlusGhost, visible, "disp-retina", false)
	if hasAuth || sh.DefaultShareMode != domain.ShareDisabled || sh.AuthorizedDisplayIDs == nil || len(sh.AuthorizedDisplayIDs) != 0 {
		t.Fatalf("unchecking last visible display with ghost must fail closed, got %#v hasAuth=%v", sh, hasAuth)
	}

	// 5. Empty visible display list preserves existing behavior (no pruning when topology is unavailable).
	sh, hasAuth = ApplyDisplaySelection(withGhost, nil, "disp-dell-new", false)
	if !hasAuth || !slices.Equal(sh.AuthorizedDisplayIDs, []string{"disp-dell-old", "disp-retina"}) {
		t.Fatalf("empty visible list must preserve existing behavior, got %+v hasAuth=%v", sh, hasAuth)
	}
}

func TestOnboardingStoreAtomicCorruptAndExpiry(t *testing.T) {
	dir := t.TempDir()
	st, err := NewOnboardingStore(filepath.Join(dir, "DiveMakeup", "onboarding.json"))
	if err != nil {
		t.Fatalf("NewOnboardingStore: %v", err)
	}

	// Missing file loads clean defaults without error.
	initState, recovered, err := st.Load()
	if err != nil || recovered || initState.Step != control.OnboardingStepWelcome {
		t.Fatalf("initial Load unexpected: st=%+v recovered=%v err=%v", initState, recovered, err)
	}

	// Atomic save & reload round-trip.
	initState.Step = control.OnboardingStepPractice
	initState.PendingTCCRestart = true
	initState.TCCRestartCount = 1
	initState.CompletedSandboxes = []string{"flyer_annotate", "guide_finder"}
	if err := st.Save(initState); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(st.Path())
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions on onboarding.json, got %o", fi.Mode().Perm())
		}
	}
	loaded, recovered, err := st.Load()
	if err != nil || recovered || loaded.Step != control.OnboardingStepPractice || !loaded.PendingTCCRestart || len(loaded.CompletedSandboxes) != 2 {
		t.Fatalf("reloaded onboarding state mismatch: %+v recovered=%v err=%v", loaded, recovered, err)
	}

	// Corrupt/secret-smuggled file quarantines safely and resets to defaults.
	if err := os.WriteFile(st.Path(), []byte(`{"schema_version":1,"api_key":"sk-leak"}`), 0o600); err != nil {
		t.Fatalf("WriteFile corrupt: %v", err)
	}
	resetSt, recovered, err := st.Load()
	if err != nil || !recovered || resetSt.Step != control.OnboardingStepWelcome {
		t.Fatalf("expected safe corrupt recovery, got st=%+v recovered=%v err=%v", resetSt, recovered, err)
	}
}

func TestOnboardingStoreV1MigrationAndForwardVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "DiveMakeup", "onboarding.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	st, err := NewOnboardingStore(path)
	if err != nil {
		t.Fatalf("NewOnboardingStore: %v", err)
	}

	// 1. Valid v1 JSON migrates losslessly to v2 and persists migrated v2 atomically.
	v1Raw := `{
		"schema_version": 1,
		"step": "provider_setup",
		"completed": false,
		"provider_skipped": true,
		"pending_tcc_restart": true,
		"tcc_restart_count": 1,
		"tcc_restart_requested_at_unix": 1767146400,
		"completed_sandboxes": ["flyer_annotate"],
		"funnel": {"shown_count": 2, "step_transitions": 5}
	}`
	if err := os.WriteFile(path, []byte(v1Raw), 0o600); err != nil {
		t.Fatalf("WriteFile v1: %v", err)
	}
	migrated, recovered, err := st.Load()
	if err != nil || recovered {
		t.Fatalf("expected lossless v1->v2 migration, got recovered=%v err=%v", recovered, err)
	}
	if migrated.SchemaVersion != 2 || migrated.Step != control.OnboardingStepConnectAI ||
		!migrated.ProviderSkipped || !migrated.PendingTCCRestart ||
		migrated.TCCRestartCount != 1 || migrated.TCCRestartRequestedAtUnix != 1767146400 ||
		!slices.Equal(migrated.CompletedSandboxes, []string{"flyer_annotate"}) ||
		migrated.Funnel.ShownCount != 2 || migrated.Funnel.StepTransitions != 5 {
		t.Fatalf("unexpected migrated onboarding state: %+v", migrated)
	}
	persistedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after migration: %v", err)
	}
	persisted := string(persistedBytes)
	if !strings.Contains(persisted, `"schema_version": 2`) || !strings.Contains(persisted, `"step": "connect_ai"`) {
		t.Fatalf("expected persisted v2 onboarding.json, got:\n%s", persisted)
	}

	// 2. Forward schema (>2) with future fields MUST NOT be quarantined or modified.
	futureRaw := `{"schema_version":99,"step":"future_step","future_flag":true}`
	if err := os.WriteFile(path, []byte(futureRaw), 0o600); err != nil {
		t.Fatalf("WriteFile future: %v", err)
	}
	defSt, recovered, err := st.Load()
	if !errors.Is(err, ErrUnsupportedSchemaVersion) || recovered || defSt.Step != control.OnboardingStepWelcome {
		t.Fatalf("expected non-destructive ErrUnsupportedSchemaVersion, got st=%+v recovered=%v err=%v", defSt, recovered, err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("forward schema file must remain intact on disk: %v", err)
	}
	if string(afterBytes) != futureRaw {
		t.Fatalf("forward schema file was modified: got %q want %q", string(afterBytes), futureRaw)
	}

	// 3. Forward schema containing a forbidden secret key still gets quarantined.
	if err := os.WriteFile(path, []byte(`{"schema_version":99,"api_key":"sk-leak"}`), 0o600); err != nil {
		t.Fatalf("WriteFile future secret: %v", err)
	}
	_, recovered, err = st.Load()
	if err != nil || !recovered {
		t.Fatalf("expected forward schema with secret key to quarantine, got recovered=%v err=%v", recovered, err)
	}

	// 4. v2 file using legacy v1 step string quarantines as corrupt.
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"step":"provider_setup"}`), 0o600); err != nil {
		t.Fatalf("WriteFile bad v2: %v", err)
	}
	_, recovered, err = st.Load()
	if err != nil || !recovered {
		t.Fatalf("expected v2 with legacy step string to quarantine, got recovered=%v err=%v", recovered, err)
	}

	// 5. v1 file with unknown field or trailing JSON quarantines as corrupt.
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"step":"practice","unknown":1}`), 0o600); err != nil {
		t.Fatalf("WriteFile bad v1: %v", err)
	}
	_, recovered, err = st.Load()
	if err != nil || !recovered {
		t.Fatalf("expected v1 with unknown field to quarantine, got recovered=%v err=%v", recovered, err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"step":"practice"} {}`), 0o600); err != nil {
		t.Fatalf("WriteFile trailing v1: %v", err)
	}
	_, recovered, err = st.Load()
	if err != nil || !recovered {
		t.Fatalf("expected v1 with trailing json to quarantine, got recovered=%v err=%v", recovered, err)
	}
}
