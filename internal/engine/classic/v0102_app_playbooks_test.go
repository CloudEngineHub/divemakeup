package classic

import (
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0102DynamicAppPlaybooks(t *testing.T) {
	obsWith := func(appID, title string) domain.ObservationSnapshot {
		return domain.ObservationSnapshot{
			ActiveWindow: domain.WindowIdentity{
				AppID: appID,
				Title: title,
			},
		}
	}

	// 1. Sensitive observations always return "".
	sensObs := obsWith("com.google.Chrome", "Bank Login")
	sensObs.ActiveWindow.SensitiveApp = true
	if got := BuildDynamicAppPlaybookHint(sensObs, 10, "darwin"); got != "" {
		t.Fatalf("expected empty hint for sensitive observation, got %q", got)
	}
	if got := BuildDynamicAppPlaybookHint(sensObs, 0, "darwin"); got != "" {
		t.Fatalf("expected empty hint for sensitive observation with empty AX, got %q", got)
	}

	// 2. VISUAL_ONLY when topAXCount == 0.
	vis := BuildDynamicAppPlaybookHint(obsWith("com.example.Game", "My Game"), 0, "windows")
	if !strings.HasPrefix(vis, "[APP_HINT:VISUAL_ONLY]") {
		t.Fatalf("expected VISUAL_ONLY hint, got %q", vis)
	}

	// 3. BROWSER across OS shortcuts + IsBrowserWindow helper.
	chromeWin := domain.WindowIdentity{AppID: "com.google.Chrome", Title: "GitHub"}
	if !IsBrowserWindow(chromeWin) {
		t.Fatal("expected Chrome to be detected as browser")
	}
	if IsBrowserWindow(domain.WindowIdentity{AppID: "com.example.Search", Title: "Archive Research"}) {
		t.Fatal("did not expect Search/Archive/Research to false-positive as Arc browser")
	}
	macBrowser := BuildDynamicAppPlaybookHint(obsWith("com.apple.Safari", "Docs"), 12, "darwin")
	if !strings.HasPrefix(macBrowser, "[APP_HINT:BROWSER]") || !strings.Contains(macBrowser, "Cmd+L") {
		t.Fatalf("expected macOS BROWSER hint with Cmd+L, got %q", macBrowser)
	}
	winBrowser := BuildDynamicAppPlaybookHint(obsWith("msedge.exe", "Docs"), 12, "windows")
	if !strings.HasPrefix(winBrowser, "[APP_HINT:BROWSER]") || !strings.Contains(winBrowser, "Ctrl+L") {
		t.Fatalf("expected Windows BROWSER hint with Ctrl+L, got %q", winBrowser)
	}

	// 4. FILE_MANAGER across OS shortcuts.
	macFM := BuildDynamicAppPlaybookHint(obsWith("com.apple.finder", "Downloads"), 8, "darwin")
	if !strings.HasPrefix(macFM, "[APP_HINT:FILE_MANAGER]") || !strings.Contains(macFM, "Cmd+Shift+G") {
		t.Fatalf("expected macOS FILE_MANAGER hint with Cmd+Shift+G, got %q", macFM)
	}
	linuxFM := BuildDynamicAppPlaybookHint(obsWith("org.gnome.Nautilus", "Home"), 8, "linux")
	if !strings.HasPrefix(linuxFM, "[APP_HINT:FILE_MANAGER]") || !strings.Contains(linuxFM, "Ctrl+L") {
		t.Fatalf("expected Linux FILE_MANAGER hint with Ctrl+L, got %q", linuxFM)
	}

	// 5. EDITOR_IDE across OS shortcuts (and beats settings.json / chrome.go title).
	macIDE := BuildDynamicAppPlaybookHint(obsWith("com.microsoft.VSCode", "settings.json — app"), 20, "darwin")
	if !strings.HasPrefix(macIDE, "[APP_HINT:EDITOR_IDE]") || !strings.Contains(macIDE, "Cmd+Shift+P") {
		t.Fatalf("expected macOS EDITOR_IDE hint, got %q", macIDE)
	}
	vscodeChromeWin := domain.WindowIdentity{AppID: "com.microsoft.VSCode", Title: "chrome.go — app"}
	if IsBrowserWindow(vscodeChromeWin) {
		t.Fatal("VS Code editing chrome.go must NOT be classified as browser")
	}
	if got := BuildDynamicAppPlaybookHint(obsWith("com.microsoft.VSCode", "chrome.go — app"), 20, "darwin"); !strings.HasPrefix(got, "[APP_HINT:EDITOR_IDE]") {
		t.Fatalf("expected EDITOR_IDE for VS Code editing chrome.go, got %q", got)
	}
	codeChromeWin := domain.WindowIdentity{AppID: "code", Title: "chrome.go"}
	if IsBrowserWindow(codeChromeWin) {
		t.Fatal("code editing chrome.go must NOT be classified as browser")
	}
	if got := BuildDynamicAppPlaybookHint(obsWith("code", "chrome.go"), 20, "linux"); !strings.HasPrefix(got, "[APP_HINT:EDITOR_IDE]") {
		t.Fatalf("expected EDITOR_IDE for code editing chrome.go, got %q", got)
	}
	finderArcWin := domain.WindowIdentity{AppID: "com.apple.finder", Title: "arc"}
	if IsBrowserWindow(finderArcWin) {
		t.Fatal("Finder viewing folder arc must NOT be classified as browser")
	}
	if got := BuildDynamicAppPlaybookHint(obsWith("com.apple.finder", "arc"), 8, "darwin"); !strings.HasPrefix(got, "[APP_HINT:FILE_MANAGER]") {
		t.Fatalf("expected FILE_MANAGER for Finder viewing folder arc, got %q", got)
	}
	if !IsBrowserWindow(domain.WindowIdentity{AppID: "com.apple.Safari", Title: "Docs"}) {
		t.Fatal("expected Safari to remain detected as browser")
	}
	winIDE := BuildDynamicAppPlaybookHint(obsWith("notepad++.exe", "notes.txt"), 5, "windows")
	if !strings.HasPrefix(winIDE, "[APP_HINT:EDITOR_IDE]") || !strings.Contains(winIDE, "Ctrl+Shift+P") {
		t.Fatalf("expected Windows EDITOR_IDE hint, got %q", winIDE)
	}
	if got := BuildDynamicAppPlaybookHint(obsWith("com.example.barcode", "Barcode Scanner"), 5, "darwin"); got != "" {
		t.Fatalf("did not expect barcode app to match code IDE hint, got %q", got)
	}

	// 6. SYSTEM_SETTINGS.
	settings := BuildDynamicAppPlaybookHint(obsWith("com.apple.systempreferences", "System Settings"), 15, "darwin")
	if !strings.HasPrefix(settings, "[APP_HINT:SYSTEM_SETTINGS]") {
		t.Fatalf("expected SYSTEM_SETTINGS hint, got %q", settings)
	}
	linuxSettings := BuildDynamicAppPlaybookHint(obsWith("gnome-control-center", "Network"), 15, "linux")
	if !strings.HasPrefix(linuxSettings, "[APP_HINT:SYSTEM_SETTINGS]") {
		t.Fatalf("expected Linux SYSTEM_SETTINGS hint, got %q", linuxSettings)
	}

	// 7. Ordinary app returns "".
	if got := BuildDynamicAppPlaybookHint(obsWith("com.apple.Calculator", "Calculator"), 10, "darwin"); got != "" {
		t.Fatalf("expected empty hint for ordinary app, got %q", got)
	}

	// 8. Length bound (<= 420 chars) for every category and OS.
	samples := []struct {
		obs  domain.ObservationSnapshot
		ax   int
		goos string
	}{
		{obsWith("game", "Game"), 0, "darwin"},
		{obsWith("com.google.Chrome", "Page"), 10, "darwin"},
		{obsWith("com.google.Chrome", "Page"), 10, "windows"},
		{obsWith("com.apple.finder", "Home"), 10, "darwin"},
		{obsWith("explorer.exe", "Downloads"), 10, "windows"},
		{obsWith("com.microsoft.VSCode", "main.go"), 10, "darwin"},
		{obsWith("cursor.exe", "main.go"), 10, "windows"},
		{obsWith("com.apple.systempreferences", "System Settings"), 10, "darwin"},
	}
	for _, s := range samples {
		h := BuildDynamicAppPlaybookHint(s.obs, s.ax, s.goos)
		if len(h) == 0 || len(h) > 420 {
			t.Fatalf("hint length out of bounds (1..420) for %+v (%s): len=%d hint=%q", s.obs.ActiveWindow, s.goos, len(h), h)
		}
	}
}
