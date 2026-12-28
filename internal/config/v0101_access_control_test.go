package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestV0101AccessControlNormalizationAndValidation(t *testing.T) {
	// App normalization.
	gotApp, err := NormalizeAppTarget("  Com.Apple.Safari  ")
	if err != nil || gotApp != "com.apple.safari" {
		t.Fatalf("NormalizeAppTarget got (%q, %v), want (%q, nil)", gotApp, err, "com.apple.safari")
	}
	for _, badApp := range []string{"", "   ", "app*", "foo?bar", "bad\napp", "bad\x00app"} {
		if _, err := NormalizeAppTarget(badApp); err == nil {
			t.Fatalf("expected error for invalid app target %q", badApp)
		}
	}

	// Domain normalization.
	cases := []struct {
		in   string
		want string
	}{
		{"Example.COM.", "example.com"},
		{"https://Pay.Example.COM/checkout?foo=1#bar", "pay.example.com"},
		{"http://docs.example.com/guide", "docs.example.com"},
		{"  sub.example.com/path.  ", "sub.example.com"},
		{"localhost", "localhost"},
		{"127.0.0.1", "127.0.0.1"},
	}
	for _, tc := range cases {
		got, err := NormalizeDomainTarget(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeDomainTarget(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	badDomains := []string{
		"",
		"   ",
		"*.example.com",
		"example.*",
		"ftp://example.com",
		"https://user:pass@example.com",
		"127.0.0.1:8080",
		"http://127.0.0.1:8080",
		"example.com:443",
		"https://example.com:443/path",
		"bad..example.com",
		".example.com",
		"-bad.example.com",
		"notadomain",
		"bad domain.com",
	}
	for _, bad := range badDomains {
		if _, err := NormalizeDomainTarget(bad); err == nil {
			t.Fatalf("expected error for invalid domain target %q", bad)
		}
	}
}

func TestV0101AccessControlConfigRoundTripAndFailClosed(t *testing.T) {
	cfg := DefaultConfig()
	if _, err := cfg.AccessControl.UpsertAppRule("Slack", AccessDecisionAllow); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AccessControl.UpsertAppRule("1Password", AccessDecisionDeny); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AccessControl.UpsertDomainRule("https://Example.COM/home", AccessDecisionAllow, true); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AccessControl.UpsertDomainRule("pay.example.com.", AccessDecisionDeny, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseStrictJSON(raw)
	if err != nil {
		t.Fatalf("ParseStrictJSON failed: %v", err)
	}
	if len(parsed.AccessControl.AppRules) != 2 || len(parsed.AccessControl.DomainRules) != 2 {
		t.Fatalf("round-trip mismatch: %+v", parsed.AccessControl)
	}

	// Unknown decision must fail closed.
	bad := DefaultConfig()
	bad.AccessControl.AppRules = []AccessRule{{Target: "slack", Decision: "ask"}}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected unknown access decision to fail validation")
	}

	// include_subdomains on app rule must fail closed.
	badSub := DefaultConfig()
	badSub.AccessControl.AppRules = []AccessRule{{Target: "slack", Decision: AccessDecisionAllow, IncludeSubdomains: true}}
	if err := badSub.Validate(); err == nil {
		t.Fatal("expected include_subdomains=true on app rule to fail validation")
	}

	// Unknown field inside access_control must fail strict parsing.
	badJSON := `{"schema_version":1,"provider":{"active":"mock","qwen_region":"cn","qwen_model":"qwen3.8-omni-flash-realtime","gemini_model":"gemini-4-live"},"share":{"default_share_mode":1,"authorized_display_ids":null,"include_secondary_tile":false},"audio":{"mic_enabled":true,"hands_free_enabled":false,"max_toggle_ptt_duration_sec":45,"chime_enabled":true},"privacy":{"protect_terminals":true,"max_jpeg_bytes":196608},"budget":{"max_session_minutes":60,"soft_cost_warning_usd":1,"hard_cost_limit_usd":5},"ui":{"language":"system"},"access_control":{"bypass_all":true}}`
	if _, _, err := ParseStoreJSON([]byte(badJSON)); err == nil {
		t.Fatal("expected unknown field inside access_control to fail ParseStoreJSON")
	}

	// Clone must deep-copy slices.
	cloned := cfg.Clone()
	cloned.AccessControl.AppRules[0].Target = "mutated"
	if cfg.AccessControl.AppRules[0].Target == "mutated" {
		t.Fatal("Config.Clone did not deep-copy AccessControl.AppRules")
	}
}

func TestV0101StoreUpdateRefusesCorruptAndCreatesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := store.Update(func(cfg *Config) error {
		_, err := cfg.AccessControl.UpsertAppRule("Safari", AccessDecisionAllow)
		return err
	})
	if err != nil {
		t.Fatalf("Store.Update on missing file failed: %v", err)
	}
	if len(updated.AccessControl.AppRules) != 1 || updated.AccessControl.AppRules[0].Target != "safari" {
		t.Fatalf("unexpected updated rules: %+v", updated.AccessControl.AppRules)
	}

	// Corrupt config must NEVER be overwritten by Update.
	corrupt := []byte("{not valid json secret-canary")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(cfg *Config) error {
		_, err := cfg.AccessControl.UpsertAppRule("Slack", AccessDecisionDeny)
		return err
	}); err == nil {
		t.Fatal("expected Store.Update to refuse corrupt config.json")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(corrupt) {
		t.Fatalf("Store.Update overwrote corrupt file: got %q", string(after))
	}
}
