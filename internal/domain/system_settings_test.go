package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestSystemSettingsCatalogAndLookup(t *testing.T) {
	standardTopics := []string{
		"settings.home",
		"settings.wifi",
		"settings.bluetooth",
		"settings.display",
		"settings.sound",
		"settings.notifications",
		"settings.battery",
		"settings.accessibility",
		"settings.datetime",
		"settings.language",
		"settings.storage",
		"settings.personalization",
		"settings.apps",
	}
	highRiskTopics := []string{
		"settings.firewall",
		"settings.proxy",
		"settings.vpn",
		"settings.privacy",
		"settings.security",
		"settings.accounts",
		"settings.update",
	}

	if got, want := len(systemSettingsCatalog), len(standardTopics)+len(highRiskTopics); got != want {
		t.Fatalf("catalog size = %d, want %d", got, want)
	}

	for _, topic := range standardTopics {
		spec, ok := LookupSystemSettingsTopic(topic)
		if !ok {
			t.Fatalf("LookupSystemSettingsTopic(%q) missing", topic)
		}
		if spec.Topic != topic || spec.HighRisk {
			t.Fatalf("LookupSystemSettingsTopic(%q) = %+v, want HighRisk=false", topic, spec)
		}
		if !strings.HasPrefix(spec.WindowsURI, "ms-settings:") {
			t.Fatalf("topic %q invalid WindowsURI %q", topic, spec.WindowsURI)
		}
		if topic != "settings.home" && !strings.HasPrefix(spec.DarwinURI, "x-apple.systempreferences:") {
			t.Fatalf("topic %q invalid DarwinURI %q", topic, spec.DarwinURI)
		}
		if len(spec.LinuxCandidates) == 0 {
			t.Fatalf("topic %q missing LinuxCandidates", topic)
		}
	}

	for _, topic := range highRiskTopics {
		spec, ok := LookupSystemSettingsTopic(topic)
		if !ok {
			t.Fatalf("LookupSystemSettingsTopic(%q) missing", topic)
		}
		if spec.Topic != topic || !spec.HighRisk {
			t.Fatalf("LookupSystemSettingsTopic(%q) = %+v, want HighRisk=true", topic, spec)
		}
		if !strings.HasPrefix(spec.WindowsURI, "ms-settings:") {
			t.Fatalf("topic %q invalid WindowsURI %q", topic, spec.WindowsURI)
		}
		if !strings.HasPrefix(spec.DarwinURI, "x-apple.systempreferences:") {
			t.Fatalf("topic %q invalid DarwinURI %q", topic, spec.DarwinURI)
		}
		if len(spec.LinuxCandidates) == 0 {
			t.Fatalf("topic %q missing LinuxCandidates", topic)
		}
	}

	// LookupSystemSettingsTopic requires exact canonical lowercase match.
	for _, bad := range []string{"settings.WiFi", " settings.wifi ", "settings.evil", "wifi settings", ""} {
		if _, ok := LookupSystemSettingsTopic(bad); ok {
			t.Fatalf("LookupSystemSettingsTopic(%q) unexpectedly matched", bad)
		}
	}

	// Defensive copy check: mutating returned LinuxCandidates must not corrupt catalog.
	spec, ok := LookupSystemSettingsTopic("settings.wifi")
	if !ok {
		t.Fatal("missing settings.wifi")
	}
	spec.LinuxCandidates[0][0] = "evil-shell"
	fresh, ok := LookupSystemSettingsTopic("settings.wifi")
	if !ok || fresh.LinuxCandidates[0][0] == "evil-shell" {
		t.Fatalf("catalog mutated through returned slice: %+v", fresh.LinuxCandidates)
	}
}

func TestCanonicalizeSystemSettingsTopicAndValidateOpenAppTarget(t *testing.T) {
	cases := []struct {
		raw      string
		want     string
		highRisk bool
	}{
		{"  Settings.WiFi  ", "settings.wifi", false},
		{"wi-fi settings", "settings.wifi", false},
		{"WiFi   Settings", "settings.wifi", false},
		{"bluetooth settings", "settings.bluetooth", false},
		{"display settings", "settings.display", false},
		{"sound settings", "settings.sound", false},
		{"notification settings", "settings.notifications", false},
		{"notifications settings", "settings.notifications", false},
		{"battery settings", "settings.battery", false},
		{"accessibility settings", "settings.accessibility", false},
		{"date and time settings", "settings.datetime", false},
		{"language settings", "settings.language", false},
		{"storage settings", "settings.storage", false},
		{"personalization settings", "settings.personalization", false},
		{"apps settings", "settings.apps", false},
		{"无线网络设置", "settings.wifi", false},
		{"wifi设置", "settings.wifi", false},
		{"wi-fi设置", "settings.wifi", false},
		{"蓝牙设置", "settings.bluetooth", false},
		{"显示设置", "settings.display", false},
		{"屏幕设置", "settings.display", false},
		{"声音设置", "settings.sound", false},
		{"音量设置", "settings.sound", false},
		{"通知设置", "settings.notifications", false},
		{"电池设置", "settings.battery", false},
		{"电源设置", "settings.battery", false},
		{"辅助功能设置", "settings.accessibility", false},
		{"无障碍设置", "settings.accessibility", false},
		{"日期时间设置", "settings.datetime", false},
		{"时间设置", "settings.datetime", false},
		{"语言设置", "settings.language", false},
		{"存储设置", "settings.storage", false},
		{"个性化设置", "settings.personalization", false},
		{"应用设置", "settings.apps", false},
		{"系统设置", "settings.home", false},

		// Security hard-floor topics (must always report HighRisk=true).
		{"settings.firewall", "settings.firewall", true},
		{"settings.proxy", "settings.proxy", true},
		{"settings.vpn", "settings.vpn", true},
		{"settings.privacy", "settings.privacy", true},
		{"settings.security", "settings.security", true},
		{"settings.accounts", "settings.accounts", true},
		{"settings.update", "settings.update", true},
		{"Firewall Settings", "settings.firewall", true},
		{"proxy settings", "settings.proxy", true},
		{"VPN settings", "settings.vpn", true},
		{"privacy settings", "settings.privacy", true},
		{"security settings", "settings.security", true},
		{"account settings", "settings.accounts", true},
		{"accounts settings", "settings.accounts", true},
		{"update settings", "settings.update", true},
		{"windows update", "settings.update", true},
		{"software update", "settings.update", true},
		{"防火墙设置", "settings.firewall", true},
		{"代理设置", "settings.proxy", true},
		{"vpn设置", "settings.vpn", true},
		{"隐私设置", "settings.privacy", true},
		{"安全设置", "settings.security", true},
		{"账户设置", "settings.accounts", true},
		{"账号设置", "settings.accounts", true},
		{"系统更新", "settings.update", true},
		{"更新设置", "settings.update", true},
	}

	for _, tc := range cases {
		clean, highRisk, err := ValidateOpenAppTarget(tc.raw)
		if err != nil {
			t.Fatalf("ValidateOpenAppTarget(%q) unexpected error: %v", tc.raw, err)
		}
		if clean != tc.want || highRisk != tc.highRisk {
			t.Fatalf("ValidateOpenAppTarget(%q) = (%q, %v), want (%q, %v)", tc.raw, clean, highRisk, tc.want, tc.highRisk)
		}
	}

	// Bare "System Settings" must stay verbatim so existing contracts remain intact.
	clean, highRisk, err := ValidateOpenAppTarget("System Settings")
	if err != nil || clean != "System Settings" || highRisk {
		t.Fatalf("ValidateOpenAppTarget(System Settings) = (%q, %v, %v), want (System Settings, false, nil)", clean, highRisk, err)
	}

	// Unknown settings.* topics and raw settings URIs must fail closed.
	rejected := []string{
		"settings.",
		"settings.evil",
		"settings.regedit",
		"settings.cmd",
		"settings.unknown",
		"settings.wifi.extra",
		"ms-settings:network-wifi",
		"ms-settings:network-proxy",
		"x-apple.systempreferences:foo",
		"x-apple.systempreferences:com.apple.wifi-settings-extension",
	}
	for _, raw := range rejected {
		if got, _, err := ValidateOpenAppTarget(raw); !errors.Is(err, ErrInvalidOpenApp) {
			t.Fatalf("ValidateOpenAppTarget(%q) = (%q, %v), want ErrInvalidOpenApp", raw, got, err)
		}
	}

	// Raw settings URIs must remain rejected by ValidateOpenURLTarget.
	for _, u := range []string{"ms-settings:network-wifi", "ms-settings:network-proxy", "x-apple.systempreferences:"} {
		if got, err := ValidateOpenURLTarget(u); !errors.Is(err, ErrInvalidOpenURL) {
			t.Fatalf("ValidateOpenURLTarget(%q) = (%q, %v), want ErrInvalidOpenURL", u, got, err)
		}
	}
}
