package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/buildflags"
)

func TestAudioSystemAudioEnabledRoundTripAndStoreEnforcement(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Audio.SystemAudioEnabled {
		t.Fatal("Audio.SystemAudioEnabled must default to false")
	}
	if cfg.Audio.EffectiveSystemAudioEnabled() {
		t.Fatal("default EffectiveSystemAudioEnabled() must be false")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() failed: %v", err)
	}

	rawOmitted := []byte(`{"schema_version":1,"audio":{"mic_enabled":true,"max_toggle_ptt_duration_sec":45}}`)
	parsedOmitted, err := ParseStrictJSON(rawOmitted)
	if err != nil {
		t.Fatalf("ParseStrictJSON omitted failed: %v", err)
	}
	if parsedOmitted.Audio.SystemAudioEnabled {
		t.Fatal("omitted system_audio_enabled must default to false")
	}

	rawEnabled := []byte(`{"schema_version":1,"audio":{"mic_enabled":true,"system_audio_enabled":true,"max_toggle_ptt_duration_sec":45}}`)
	parsed, err := ParseStrictJSON(rawEnabled)
	if err != nil {
		t.Fatalf("ParseStrictJSON enabled failed: %v", err)
	}

	want := !buildflags.IsStoreBuild()
	if parsed.Audio.SystemAudioEnabled != want {
		t.Fatalf("ParseStrictJSON SystemAudioEnabled = %v, want %v (IsStoreBuild=%v)", parsed.Audio.SystemAudioEnabled, want, buildflags.IsStoreBuild())
	}
	if parsed.Audio.EffectiveSystemAudioEnabled() != want {
		t.Fatalf("EffectiveSystemAudioEnabled() = %v, want %v", parsed.Audio.EffectiveSystemAudioEnabled(), want)
	}

	// Verify Store.Save + Store.Load round-trip & Store build coercion.
	store, err := NewStore(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	toSave := DefaultConfig()
	toSave.Audio.SystemAudioEnabled = true
	if err := store.Save(toSave); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil || loaded.RecoveredFromCorrupt {
		t.Fatalf("Load: res=%+v err=%v", loaded, err)
	}
	if loaded.Config.Audio.SystemAudioEnabled != want {
		t.Fatalf("round-trip SystemAudioEnabled = %v, want %v (IsStoreBuild=%v)", loaded.Config.Audio.SystemAudioEnabled, want, buildflags.IsStoreBuild())
	}

	// Verify Store.Update also enforces false on Store builds.
	updated, err := store.Update(func(c *Config) error {
		c.Audio.SystemAudioEnabled = true
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Audio.SystemAudioEnabled != want {
		t.Fatalf("Update SystemAudioEnabled = %v, want %v (IsStoreBuild=%v)", updated.Audio.SystemAudioEnabled, want, buildflags.IsStoreBuild())
	}

	// Verify omitempty when false.
	defBytes, err := json.Marshal(DefaultConfig().Audio)
	if err != nil {
		t.Fatalf("marshal default audio: %v", err)
	}
	if strings.Contains(string(defBytes), "system_audio_enabled") {
		t.Fatalf("expected system_audio_enabled to be omitted when false, got %s", string(defBytes))
	}

	// Verify Clone independence.
	orig := DefaultConfig()
	orig.Audio.SystemAudioEnabled = true
	cloned := orig.Clone()
	cloned.Audio.SystemAudioEnabled = false
	if !orig.Audio.SystemAudioEnabled {
		t.Fatal("Clone() must copy Audio.SystemAudioEnabled independently")
	}
}
