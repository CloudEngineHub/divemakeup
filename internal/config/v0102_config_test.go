package config

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestV0102HotkeyTripleDefaultsAndEffective(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.UI.CircleAskHotkeyDisabled {
		t.Fatal("expected CircleAskHotkeyDisabled to default to false")
	}
	if cfg.UI.SpeculativeModelPrefill {
		t.Fatal("expected SpeculativeModelPrefill to default to false")
	}
	if got := cfg.UI.EffectiveCircleAskHotkey(); got != "CmdOrCtrl+Shift+C" || DefaultCircleAskHotkey != "CmdOrCtrl+Shift+C" {
		t.Fatalf("EffectiveCircleAskHotkey() = %q (default=%q), want %q", got, DefaultCircleAskHotkey, "CmdOrCtrl+Shift+C")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() failed: %v", err)
	}

	custom := cfg.UI
	custom.CircleAskHotkey = "  CmdOrCtrl+Alt+C  "
	if got := custom.EffectiveCircleAskHotkey(); got != "CmdOrCtrl+Alt+C" {
		t.Fatalf("trimmed EffectiveCircleAskHotkey() = %q, want %q", got, "CmdOrCtrl+Alt+C")
	}

	custom.CircleAskHotkeyDisabled = true
	if got := custom.EffectiveCircleAskHotkey(); got != "" {
		t.Fatalf("disabled EffectiveCircleAskHotkey() = %q, want empty", got)
	}
}

func TestV0102ValidateHotkeyTriple(t *testing.T) {
	if err := ValidateHotkeyTriple("", "", "", false); err != nil {
		t.Fatalf("default empty triple should be valid: %v", err)
	}
	if err := ValidateHotkeyTriple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, false); err != nil {
		t.Fatalf("explicit default triple should be valid: %v", err)
	}

	// Disabled circle-to-ask allows empty or even conflicting stale values.
	if err := ValidateHotkeyTriple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, "", true); err != nil {
		t.Fatalf("disabled empty circle-to-ask should be valid: %v", err)
	}
	if err := ValidateHotkeyTriple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultTogglePTTHotkey, true); err != nil {
		t.Fatalf("disabled colliding circle-to-ask should be ignored: %v", err)
	}

	// Pairwise collision 1: PTT vs EmergencyStop.
	err := ValidateHotkeyTriple("CmdOrCtrl+Shift+X", "CmdOrCtrl+Shift+X", DefaultCircleAskHotkey, false)
	if !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected ErrHotkeyCollision for PTT vs Stop, got %v", err)
	}

	// Pairwise collision 2: PTT vs CircleAsk.
	err = ValidateHotkeyTriple("CmdOrCtrl+Shift+Space", DefaultEmergencyStopHotkey, "CmdOrCtrl+Shift+Space", false)
	if !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected ErrHotkeyCollision for PTT vs CircleAsk, got %v", err)
	}
	// Alias collision (Ctrl+Shift+Space overlaps CmdOrCtrl+Shift+Space on non-darwin).
	err = ValidateHotkeyTriple("CmdOrCtrl+Shift+Space", DefaultEmergencyStopHotkey, "Ctrl+Shift+Space", false)
	if !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected ErrHotkeyCollision for alias PTT vs CircleAsk, got %v", err)
	}

	// Pairwise collision 3: EmergencyStop vs CircleAsk.
	err = ValidateHotkeyTriple(DefaultTogglePTTHotkey, "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Alt+Shift+E", false)
	if !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected ErrHotkeyCollision for Stop vs CircleAsk, got %v", err)
	}

	// OS-reserved shortcut rejected.
	err = ValidateHotkeyTriple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, "Cmd+Space", false)
	if !errors.Is(err, ErrInvalidHotkeyFormat) {
		t.Fatalf("expected ErrInvalidHotkeyFormat for OS-reserved Cmd+Space, got %v", err)
	}

	// Malformed syntax rejected.
	err = ValidateHotkeyTriple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, "C", false)
	if !errors.Is(err, ErrInvalidHotkeyFormat) {
		t.Fatalf("expected ErrInvalidHotkeyFormat for modifier-less hotkey, got %v", err)
	}

	// Config.Validate integrates ValidateHotkeyTriple.
	cfg := DefaultConfig()
	cfg.UI.CircleAskHotkey = DefaultTogglePTTHotkey
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Config.Validate() to reject colliding circle_ask_hotkey")
	}
	cfg.UI.CircleAskHotkeyDisabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected Config.Validate() to allow disabled circle_ask_hotkey, got %v", err)
	}
	cfg.UI.CircleAskHotkey = "Cmd+Space"
	cfg.UI.CircleAskHotkeyDisabled = false
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Config.Validate() to reject OS-reserved circle_ask_hotkey")
	}
}

func TestV0102LegacyHotkeyUpgradeMigration(t *testing.T) {
	marshalWithoutCircleAsk := func(t *testing.T, modify func(*Config)) []byte {
		t.Helper()
		cfg := DefaultConfig()
		modify(&cfg)
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("json.Marshal(cfg): %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("json.Unmarshal(raw): %v", err)
		}
		uiMap := doc["ui"].(map[string]any)
		delete(uiMap, "circle_ask_hotkey")
		delete(uiMap, "circle_ask_hotkey_disabled")
		out, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("json.Marshal(doc): %v", err)
		}
		return out
	}

	// Legacy v0.10.1 config where toggle_ptt_hotkey collided with new DefaultCircleAskHotkey.
	rawPTT := marshalWithoutCircleAsk(t, func(cfg *Config) {
		cfg.UI.TogglePTTHotkey = DefaultCircleAskHotkey
	})
	loadedPTT, _, err := ParseStoreJSON(rawPTT)
	if err != nil {
		t.Fatalf("ParseStoreJSON with legacy toggle_ptt_hotkey=%q failed: %v", DefaultCircleAskHotkey, err)
	}
	if got := loadedPTT.UI.EffectiveCircleAskHotkey(); got != "" {
		t.Fatalf("EffectiveCircleAskHotkey() = %q, want auto-disabled empty string", got)
	}

	// Legacy v0.10.1 config where emergency_stop_hotkey collided with new DefaultCircleAskHotkey.
	rawStop := marshalWithoutCircleAsk(t, func(cfg *Config) {
		cfg.UI.EmergencyStopHotkey = DefaultCircleAskHotkey
	})
	loadedStop, _, err := ParseStoreJSON(rawStop)
	if err != nil {
		t.Fatalf("ParseStoreJSON with legacy emergency_stop_hotkey=%q failed: %v", DefaultCircleAskHotkey, err)
	}
	if got := loadedStop.UI.EffectiveCircleAskHotkey(); got != "" {
		t.Fatalf("EffectiveCircleAskHotkey() = %q, want auto-disabled empty string", got)
	}

	// Explicit user-set circle_ask_hotkey colliding with toggle_ptt_hotkey MUST still fail closed.
	explicit := DefaultConfig()
	explicit.UI.TogglePTTHotkey = DefaultCircleAskHotkey
	explicit.UI.CircleAskHotkey = DefaultCircleAskHotkey
	rawExplicit, err := json.Marshal(explicit)
	if err != nil {
		t.Fatalf("json.Marshal(explicit): %v", err)
	}
	if _, _, err := ParseStoreJSON(rawExplicit); !errors.Is(err, ErrHotkeyCollision) || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ParseStoreJSON with explicit colliding circle_ask_hotkey = %v, want ErrInvalidConfig wrapping ErrHotkeyCollision", err)
	}
}

func TestWaveA3HotkeyQuadrupleAndDictationDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if DefaultDictationHotkey != "CmdOrCtrl+Alt+Space" {
		t.Fatalf("DefaultDictationHotkey = %q, want CmdOrCtrl+Alt+Space", DefaultDictationHotkey)
	}
	if got := cfg.UI.EffectiveDictationHotkey(); got != DefaultDictationHotkey {
		t.Fatalf("EffectiveDictationHotkey() = %q, want %q", got, DefaultDictationHotkey)
	}
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, DefaultDictationHotkey); err != nil {
		t.Fatalf("default quadruple should be valid: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() failed: %v", err)
	}

	// Windows Window Menu reserved shortcut is detected and rejected.
	if conflict, owner := DetectHotkeyConflict("Alt+Space"); !conflict || owner == "" {
		t.Fatalf("expected Alt+Space conflict, got conflict=%v owner=%q", conflict, owner)
	}
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, "Alt+Space"); !errors.Is(err, ErrInvalidHotkeyFormat) {
		t.Fatalf("expected ErrInvalidHotkeyFormat for Alt+Space, got %v", err)
	}

	// All new dictation pairwise collisions rejected.
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, DefaultTogglePTTHotkey); !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected PTT/Dictation collision, got %v", err)
	}
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, DefaultEmergencyStopHotkey); !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected Stop/Dictation collision, got %v", err)
	}
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, DefaultCircleAskHotkey); !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected Circle/Dictation collision, got %v", err)
	}
	if err := ValidateHotkeyQuadruple(DefaultTogglePTTHotkey, DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, "Ctrl+Alt+Space"); err != nil {
		t.Fatalf("unexpected error for non-colliding Ctrl+Alt+Space: %v", err)
	}
	if err := ValidateHotkeyQuadruple("CmdOrCtrl+Alt+Space", DefaultEmergencyStopHotkey, DefaultCircleAskHotkey, "Ctrl+Alt+Space"); !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("expected alias PTT/Dictation collision, got %v", err)
	}

	// Disabled & unset collision auto-disable behavior.
	ui := cfg.UI
	ui.DictationHotkey = "  CmdOrCtrl+Alt+D  "
	if got := ui.EffectiveDictationHotkey(); got != "CmdOrCtrl+Alt+D" {
		t.Fatalf("trimmed EffectiveDictationHotkey() = %q", got)
	}
	ui.DictationHotkeyDisabled = true
	if got := ui.EffectiveDictationHotkey(); got != "" {
		t.Fatalf("disabled EffectiveDictationHotkey() = %q, want empty", got)
	}
	legacy := DefaultConfig()
	legacy.UI.TogglePTTHotkey = DefaultDictationHotkey
	if got := legacy.UI.EffectiveDictationHotkey(); got != "" {
		t.Fatalf("expected unset colliding dictation hotkey auto-disabled, got %q", got)
	}
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy config colliding with new default dictation hotkey should validate: %v", err)
	}
	legacy.UI.DictationHotkey = DefaultDictationHotkey
	if err := legacy.Validate(); !errors.Is(err, ErrHotkeyCollision) {
		t.Fatalf("explicit colliding dictation hotkey must fail, got %v", err)
	}

	// Clone deep-copies UI.Glossary and unknown DictationPolishMode does not fail Validate.
	cfg.UI.DictationPolishMode = "future_unknown_mode"
	cfg.UI.Glossary = []GlossaryEntry{{Spoken: "go lang", Canonical: "Golang"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unknown DictationPolishMode must not break Validate: %v", err)
	}
	if got := cfg.UI.EffectiveDictationPolishMode(); got != DictationPolishSmartScene {
		t.Fatalf("EffectiveDictationPolishMode() = %q, want %q", got, DictationPolishSmartScene)
	}
	cloned := cfg.Clone()
	cloned.UI.Glossary[0].Canonical = "Mutated"
	if cfg.UI.Glossary[0].Canonical != "Golang" {
		t.Fatal("Config.Clone() did not deep-copy UI.Glossary")
	}
}
