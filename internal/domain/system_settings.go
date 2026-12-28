package domain

import "strings"

// SystemSettingsSpec defines a closed, compile-time allowlisted system settings destination.
// HighRisk topics map to security, network-exposure, account, or update surfaces so
// SafetyBroker enforces hard-floor L3 physical-pointer approval in Standard, Strict, and
// RelaxedSafe modes (while Full Auto unattended VM mode remains popup-free for valid
// allowlisted targets and still rejects unknown settings.* topics fail-closed).
type SystemSettingsSpec struct {
	Topic           string
	HighRisk        bool
	DarwinURI       string
	WindowsURI      string
	LinuxCandidates [][]string
}

var systemSettingsCatalog = map[string]SystemSettingsSpec{
	// Standard (non-high-risk) settings topics.
	"settings.home": {
		Topic:      "settings.home",
		HighRisk:   false,
		DarwinURI:  "",
		WindowsURI: "ms-settings:",
		LinuxCandidates: [][]string{
			{"gnome-control-center"},
			{"systemsettings"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.wifi": {
		Topic:      "settings.wifi",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.wifi-settings-extension",
		WindowsURI: "ms-settings:network-wifi",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "wifi"},
			{"systemsettings", "kcm_networkmanagement"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.bluetooth": {
		Topic:      "settings.bluetooth",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.BluetoothSettings",
		WindowsURI: "ms-settings:bluetooth",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "bluetooth"},
			{"systemsettings", "kcm_bluetooth"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.display": {
		Topic:      "settings.display",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Displays-Settings.extension",
		WindowsURI: "ms-settings:display",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "display"},
			{"systemsettings", "kcm_kscreen"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.sound": {
		Topic:      "settings.sound",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Sound-Settings.extension",
		WindowsURI: "ms-settings:sound",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "sound"},
			{"systemsettings", "kcm_pulseaudio"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.notifications": {
		Topic:      "settings.notifications",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Notifications-Settings.extension",
		WindowsURI: "ms-settings:notifications",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "notifications"},
			{"systemsettings", "kcm_notifications"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.battery": {
		Topic:      "settings.battery",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Battery-Settings.extension",
		WindowsURI: "ms-settings:batterysaver",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "power"},
			{"systemsettings", "kcm_powerdevilprofilesconfig"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.accessibility": {
		Topic:      "settings.accessibility",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Accessibility-Settings.extension",
		WindowsURI: "ms-settings:easeofaccess-display",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "universal-access"},
			{"systemsettings", "kcm_access"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.datetime": {
		Topic:      "settings.datetime",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Date-Time-Settings.extension",
		WindowsURI: "ms-settings:dateandtime",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "datetime"},
			{"systemsettings", "kcm_clock"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.language": {
		Topic:      "settings.language",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Localization-Settings.extension",
		WindowsURI: "ms-settings:regionlanguage",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "region"},
			{"systemsettings", "kcm_regionandlang"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.storage": {
		Topic:      "settings.storage",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.settings.Storage",
		WindowsURI: "ms-settings:storagesense",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "disk"},
			{"systemsettings", "kcm_disks"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.personalization": {
		Topic:      "settings.personalization",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.Wallpaper-Settings.extension",
		WindowsURI: "ms-settings:personalization",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "background"},
			{"systemsettings", "kcm_wallpaper"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.apps": {
		Topic:      "settings.apps",
		HighRisk:   false,
		DarwinURI:  "x-apple.systempreferences:com.apple.LoginItems-Settings.extension",
		WindowsURI: "ms-settings:appsfeatures",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "applications"},
			{"systemsettings", "kcm_autostart"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},

	// Security hard-floor (always high-risk) settings topics.
	"settings.firewall": {
		Topic:      "settings.firewall",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.preference.security?Firewall",
		WindowsURI: "ms-settings:windowsdefender",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "network"},
			{"systemsettings", "kcm_firewall"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.proxy": {
		Topic:      "settings.proxy",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.Network-Settings.extension",
		WindowsURI: "ms-settings:network-proxy",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "network"},
			{"systemsettings", "kcm_proxy"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.vpn": {
		Topic:      "settings.vpn",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.Network-Settings.extension",
		WindowsURI: "ms-settings:network-vpn",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "network"},
			{"systemsettings", "kcm_networkmanagement"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.privacy": {
		Topic:      "settings.privacy",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension",
		WindowsURI: "ms-settings:privacy",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "privacy"},
			{"systemsettings", "kcm_permissions"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.security": {
		Topic:      "settings.security",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension",
		WindowsURI: "ms-settings:windowsdefender",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "privacy"},
			{"systemsettings", "kcm_firewall"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.accounts": {
		Topic:      "settings.accounts",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.Users-Groups-Settings.extension",
		WindowsURI: "ms-settings:yourinfo",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "users"},
			{"systemsettings", "kcm_users"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
	"settings.update": {
		Topic:      "settings.update",
		HighRisk:   true,
		DarwinURI:  "x-apple.systempreferences:com.apple.Software-Update-Settings.extension",
		WindowsURI: "ms-settings:windowsupdate",
		LinuxCandidates: [][]string{
			{"gnome-control-center", "info-overview"},
			{"systemsettings", "kcm_updates"},
			{"gtk-launch", "gnome-control-center.desktop"},
			{"gtk-launch", "systemsettings.desktop"},
		},
	},
}

// systemSettingsAliases maps unambiguous localized phrases to canonical settings.* topics.
// Bare "system settings" is intentionally excluded so ValidateOpenAppTarget("System Settings")
// preserves its existing plain app name contract.
var systemSettingsAliases = map[string]string{
	// English
	"wi-fi settings":           "settings.wifi",
	"wifi settings":            "settings.wifi",
	"bluetooth settings":       "settings.bluetooth",
	"display settings":         "settings.display",
	"sound settings":           "settings.sound",
	"notification settings":    "settings.notifications",
	"notifications settings":   "settings.notifications",
	"battery settings":         "settings.battery",
	"accessibility settings":   "settings.accessibility",
	"date and time settings":   "settings.datetime",
	"language settings":        "settings.language",
	"storage settings":         "settings.storage",
	"personalization settings": "settings.personalization",
	"apps settings":            "settings.apps",
	"firewall settings":        "settings.firewall",
	"proxy settings":           "settings.proxy",
	"vpn settings":             "settings.vpn",
	"privacy settings":         "settings.privacy",
	"security settings":        "settings.security",
	"account settings":         "settings.accounts",
	"accounts settings":        "settings.accounts",
	"update settings":          "settings.update",
	"windows update":           "settings.update",
	"software update":          "settings.update",

	// Chinese (Simplified)
	"系统设置":    "settings.home",
	"无线网络设置":  "settings.wifi",
	"wifi设置":  "settings.wifi",
	"wi-fi设置": "settings.wifi",
	"蓝牙设置":    "settings.bluetooth",
	"显示设置":    "settings.display",
	"屏幕设置":    "settings.display",
	"声音设置":    "settings.sound",
	"音量设置":    "settings.sound",
	"通知设置":    "settings.notifications",
	"电池设置":    "settings.battery",
	"电源设置":    "settings.battery",
	"辅助功能设置":  "settings.accessibility",
	"无障碍设置":   "settings.accessibility",
	"日期时间设置":  "settings.datetime",
	"时间设置":    "settings.datetime",
	"语言设置":    "settings.language",
	"存储设置":    "settings.storage",
	"个性化设置":   "settings.personalization",
	"应用设置":    "settings.apps",
	"防火墙设置":   "settings.firewall",
	"代理设置":    "settings.proxy",
	"vpn设置":   "settings.vpn",
	"隐私设置":    "settings.privacy",
	"安全设置":    "settings.security",
	"账户设置":    "settings.accounts",
	"账号设置":    "settings.accounts",
	"系统更新":    "settings.update",
	"更新设置":    "settings.update",
}

func cloneSystemSettingsSpec(spec SystemSettingsSpec) SystemSettingsSpec {
	if len(spec.LinuxCandidates) == 0 {
		spec.LinuxCandidates = nil
		return spec
	}
	cands := make([][]string, len(spec.LinuxCandidates))
	for i, c := range spec.LinuxCandidates {
		if len(c) > 0 {
			cp := make([]string, len(c))
			copy(cp, c)
			cands[i] = cp
		}
	}
	spec.LinuxCandidates = cands
	return spec
}

// LookupSystemSettingsTopic returns a defensive copy of the allowlisted spec for an exact
// canonical lowercase topic key (e.g. "settings.wifi").
func LookupSystemSettingsTopic(topic string) (SystemSettingsSpec, bool) {
	spec, ok := systemSettingsCatalog[topic]
	if !ok {
		return SystemSettingsSpec{}, false
	}
	return cloneSystemSettingsSpec(spec), true
}

// CanonicalizeSystemSettingsTopic normalizes raw input (trim, collapse whitespace, lowercase)
// and resolves either canonical "settings.<topic>" keys or unambiguous localized aliases.
// When normalized input starts with "settings.", isSettingsPrefix is true and unknown topics
// return ok=false so callers fail closed.
func CanonicalizeSystemSettingsTopic(raw string) (topic string, spec SystemSettingsSpec, isSettingsPrefix bool, ok bool) {
	norm := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
	if norm == "" {
		return "", SystemSettingsSpec{}, false, false
	}
	if strings.HasPrefix(norm, "settings.") {
		s, found := LookupSystemSettingsTopic(norm)
		if !found {
			return "", SystemSettingsSpec{}, true, false
		}
		return s.Topic, s, true, true
	}
	if canonical, found := systemSettingsAliases[norm]; found {
		s, exists := LookupSystemSettingsTopic(canonical)
		if !exists {
			return "", SystemSettingsSpec{}, false, false
		}
		return s.Topic, s, false, true
	}
	return "", SystemSettingsSpec{}, false, false
}
