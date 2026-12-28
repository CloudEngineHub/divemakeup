package classic

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/web-casa/divemakeup/internal/domain"
)

const maxDynamicAppPlaybookHintChars = 420

type appPlaybookCategory uint8

const (
	appPlaybookNone appPlaybookCategory = iota
	appPlaybookBrowser
	appPlaybookFileManager
	appPlaybookEditorIDE
	appPlaybookSystemSettings
)

// IsBrowserWindow reports whether win belongs to a known desktop web browser.
// Known AppIDs across all categories take precedence over title tokens.
func IsBrowserWindow(win domain.WindowIdentity) bool {
	return classifyAppPlaybookWindow(win) == appPlaybookBrowser
}

func classifyAppPlaybookWindow(win domain.WindowIdentity) appPlaybookCategory {
	// Check AppID across ALL categories before falling back to Title tokens so e.g.
	// VS Code editing "chrome.go" or Finder viewing folder "arc" is not misclassified.
	switch {
	case isEditorIDEAppID(win.AppID):
		return appPlaybookEditorIDE
	case isFileManagerAppID(win.AppID):
		return appPlaybookFileManager
	case isSystemSettingsAppID(win.AppID):
		return appPlaybookSystemSettings
	case isBrowserAppID(win.AppID):
		return appPlaybookBrowser
	}

	switch {
	case isBrowserTitle(win.Title):
		return appPlaybookBrowser
	case isFileManagerTitle(win.Title):
		return appPlaybookFileManager
	case isEditorIDETitle(win.Title):
		return appPlaybookEditorIDE
	case isSystemSettingsTitle(win.Title):
		return appPlaybookSystemSettings
	default:
		return appPlaybookNone
	}
}

var browserAppTokens = []string{
	"chrome", "chromium", "googlechrome", "safari", "firefox",
	"edge", "msedge", "edgemac", "brave", "arc", "opera", "vivaldi",
}

var browserTitlePhrases = []string{
	"google chrome", "mozilla firefox", "microsoft edge", "brave browser", "arc browser",
}

var browserTitleTokens = []string{
	"chrome", "chromium", "safari", "firefox", "brave", "arc", "opera", "vivaldi",
}

var fileManagerAppTokens = []string{
	"finder", "explorer", "nautilus", "dolphin", "thunar", "nemo", "files",
}

var fileManagerTitlePhrases = []string{
	"file explorer", "windows explorer",
}

var fileManagerTitleTokens = []string{
	"finder", "nautilus", "dolphin", "thunar", "nemo",
}

var editorAppTokens = []string{
	"code", "vscode", "cursor", "zed", "xcode", "goland", "intellij",
	"pycharm", "webstorm", "neovim", "nvim", "vim", "sublime", "sublimetext", "notepad++",
}

var editorTitlePhrases = []string{
	"visual studio code", "sublime text",
}

var editorTitleTokens = []string{
	"vscode", "cursor", "zed", "xcode", "goland", "intellij",
	"pycharm", "webstorm", "neovim", "nvim", "vim", "sublime", "notepad++",
}

var systemSettingsAppTokens = []string{
	"systemsettings", "systempreferences", "controlpanel", "immersivecontrolpanel",
}

var systemSettingsAppSubstrings = []string{
	"gnome-control-center", "com.apple.systempreferences", "com.apple.systemsettings", "com.apple.settings",
}

var systemSettingsTitlePhrases = []string{
	"system settings", "system preferences", "control panel", "gnome-control-center",
}

// BuildDynamicAppPlaybookHint returns a compact, deterministic per-turn app guidance hint
// (<= 420 chars) without mutating any global or system prompt. Returns "" for sensitive
// observations or ordinary applications.
func BuildDynamicAppPlaybookHint(obs domain.ObservationSnapshot, topAXCount int, goos string) string {
	if IsSensitiveObservation(obs) {
		return ""
	}
	var hint string
	if topAXCount == 0 {
		hint = "[APP_HINT:VISUAL_ONLY] AX tree empty (canvas/game/elevated/UIPI app). Ground precisely from pixels; use inspect_roi zoom on small text; retry drag/scroll if unchanged."
		return truncateHint(hint)
	}

	isDarwin := strings.EqualFold(strings.TrimSpace(goos), "darwin")
	win := obs.ActiveWindow

	switch classifyAppPlaybookWindow(win) {
	case appPlaybookBrowser:
		navKey := "Ctrl+L"
		if isDarwin {
			navKey = "Cmd+L"
		}
		hint = fmt.Sprintf("[APP_HINT:BROWSER] Prefer [web] page controls over browser chrome/Omnibox for in-page search/forms; use %s or open_url only for navigation.", navKey)
	case appPlaybookFileManager:
		goToKey := "Ctrl+L"
		if isDarwin {
			goToKey = "Cmd+Shift+G"
		}
		hint = fmt.Sprintf("[APP_HINT:FILE_MANAGER] Double-click files/folders to open; use address/Go-To shortcut (%s) for paths; avoid accidental drag-move.", goToKey)
	case appPlaybookEditorIDE:
		cmdKey := "Ctrl+Shift+P / Ctrl+P"
		if isDarwin {
			cmdKey = "Cmd+Shift+P / Cmd+P"
		}
		hint = fmt.Sprintf("[APP_HINT:EDITOR_IDE] Prefer command palette or file-open shortcuts (%s) over menu hunting; confirm exact focused editor pane before typing.", cmdKey)
	case appPlaybookSystemSettings:
		hint = "[APP_HINT:SYSTEM_SETTINGS] Use open_app settings.<topic> for direct panes; security/proxy/firewall/privacy pages require physical approval."
	default:
		return ""
	}
	return truncateHint(hint)
}

func isBrowserAppID(appID string) bool {
	appTokens := splitWindowTokens(appID)
	for _, tok := range browserAppTokens {
		if hasToken(appTokens, tok) {
			return true
		}
	}
	return false
}

func isBrowserTitle(title string) bool {
	titleLower := strings.ToLower(title)
	for _, phrase := range browserTitlePhrases {
		if strings.Contains(titleLower, phrase) {
			return true
		}
	}
	titleTokens := splitWindowTokens(title)
	for _, tok := range browserTitleTokens {
		if hasToken(titleTokens, tok) {
			return true
		}
	}
	return false
}

func isFileManagerAppID(appID string) bool {
	appTokens := splitWindowTokens(appID)
	for _, tok := range fileManagerAppTokens {
		if hasToken(appTokens, tok) {
			return true
		}
	}
	return false
}

func isFileManagerTitle(title string) bool {
	titleLower := strings.ToLower(title)
	for _, phrase := range fileManagerTitlePhrases {
		if strings.Contains(titleLower, phrase) {
			return true
		}
	}
	titleTokens := splitWindowTokens(title)
	for _, tok := range fileManagerTitleTokens {
		if hasToken(titleTokens, tok) {
			return true
		}
	}
	return false
}

func isEditorIDEAppID(appID string) bool {
	appTokens := splitWindowTokens(appID)
	for _, tok := range editorAppTokens {
		if hasToken(appTokens, tok) {
			return true
		}
	}
	return false
}

func isEditorIDETitle(title string) bool {
	titleLower := strings.ToLower(title)
	for _, phrase := range editorTitlePhrases {
		if strings.Contains(titleLower, phrase) {
			return true
		}
	}
	titleTokens := splitWindowTokens(title)
	for _, tok := range editorTitleTokens {
		if hasToken(titleTokens, tok) {
			return true
		}
	}
	return false
}

func isSystemSettingsAppID(appID string) bool {
	appLower := strings.ToLower(strings.TrimSpace(appID))
	for _, sub := range systemSettingsAppSubstrings {
		if strings.Contains(appLower, sub) {
			return true
		}
	}
	appTokens := splitWindowTokens(appLower)
	for _, tok := range systemSettingsAppTokens {
		if hasToken(appTokens, tok) {
			return true
		}
	}
	return hasToken(appTokens, "settings")
}

func isSystemSettingsTitle(title string) bool {
	titleLower := strings.ToLower(strings.TrimSpace(title))
	if titleLower == "settings" {
		return true
	}
	for _, phrase := range systemSettingsTitlePhrases {
		if strings.Contains(titleLower, phrase) {
			return true
		}
	}
	return false
}

func splitWindowTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '+'
	})
}

func hasToken(tokens []string, want string) bool {
	for _, tok := range tokens {
		if tok == want {
			return true
		}
	}
	return false
}

func truncateHint(hint string) string {
	if len(hint) <= maxDynamicAppPlaybookHintChars {
		return hint
	}
	return hint[:maxDynamicAppPlaybookHintChars]
}
