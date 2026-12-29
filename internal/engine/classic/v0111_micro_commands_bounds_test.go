package classic

import (
	"strings"
	"testing"
	"time"
)

func TestV0111MicroCommandsOversizedBounds(t *testing.T) {
	// 513 runes (<= 4096 bytes for ASCII, > maxMicroCommandRunes).
	overRunesASCII := "open " + strings.Repeat("a", maxMicroCommandRunes)
	// 513 CJK runes (1539 bytes, > maxMicroCommandRunes).
	overRunesCJK := "打开" + strings.Repeat("啊", maxMicroCommandRunes)
	// 4097 bytes with spaces padding around a valid command.
	overBytesSpaces := strings.Repeat(" ", maxMicroCommandBytes+1) + "scroll down"
	// Pathological huge input (200KB) designed to trigger regex backtracking if unguarded.
	hugeBrowserOpen := "open " + strings.Repeat("example.com/", 16000) + " in Safari"
	hugeFastClick := `[DIVE_FAST_CLICK x=10 y=20 mode=single label="` + strings.Repeat("x", 6000) + `"]`
	hugeSettings := `@open_settings "` + strings.Repeat("proxy", 1000) + `"`
	hugeNamedClick := "click " + strings.Repeat("button ", 1000)
	hugeHover := "hover over " + strings.Repeat("menu ", 1000)
	hugeQuestion := strings.Repeat("ok ", 2000) + "?"
	hugeUndo := "undo " + strings.Repeat("please ", 1000)
	hugeToggle := "turn on " + strings.Repeat("dark mode ", 1000)
	hugeHybridKey := strings.Repeat("notion ", 60)

	start := time.Now()

	for _, s := range []string{overRunesASCII, overRunesCJK, overBytesSpaces, hugeBrowserOpen, hugeFastClick, hugeSettings} {
		if act, sum, ok := MatchDesktopMicroCommand(s, "darwin"); ok {
			t.Fatalf("MatchDesktopMicroCommand(len=%d) matched unexpectedly: act=%+v sum=%q", len(s), act, sum)
		}
		if act, sum, ok := matchBrowserTargetedOpenURL(s, "darwin"); ok {
			t.Fatalf("matchBrowserTargetedOpenURL(len=%d) matched unexpectedly: act=%+v sum=%q", len(s), act, sum)
		}
		if act, sum, ok := parseFastClickToken(s); ok {
			t.Fatalf("parseFastClickToken(len=%d) matched unexpectedly: act=%+v sum=%q", len(s), act, sum)
		}
		if act, sum, ok := parseOpenSettingsToken(s); ok {
			t.Fatalf("parseOpenSettingsToken(len=%d) matched unexpectedly: act=%+v sum=%q", len(s), act, sum)
		}
	}

	if u, ok := LookupHybridWebFallbackURL(hugeHybridKey); ok {
		t.Fatalf("LookupHybridWebFallbackURL(oversized) matched unexpectedly: %q", u)
	}
	if IsUndoMicroCommand(hugeUndo) {
		t.Fatal("IsUndoMicroCommand(oversized) must return false")
	}
	if IsInterrogativeUtterance(hugeQuestion) {
		t.Fatal("IsInterrogativeUtterance(oversized) must return false")
	}
	if tgt, hint, ok := MatchHoverTargetCommand(hugeHover); ok {
		t.Fatalf("MatchHoverTargetCommand(oversized) matched unexpectedly: %q %v", tgt, hint)
	}
	if mode, ok := MatchDeferredClickItCommand(strings.Repeat("click it ", 200)); ok {
		t.Fatalf("MatchDeferredClickItCommand(oversized) matched unexpectedly: %q", mode)
	}
	if lbl, kind, ok := MatchNamedControlClickCommand(hugeNamedClick); ok {
		t.Fatalf("MatchNamedControlClickCommand(oversized) matched unexpectedly: %q %s", lbl, kind)
	}
	if want, tgt, ok := desiredToggleIntentFromPrompt(hugeToggle); ok {
		t.Fatalf("desiredToggleIntentFromPrompt(oversized) matched unexpectedly: %v %q", want, tgt)
	}

	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("oversized micro-command rejection took too long: %v", elapsed)
	}

	// Exact boundary check: 512 runes (<= 4096 bytes) passes bound guard; 513 fails.
	atLimit := "https://example.com/" + strings.Repeat("a", maxMicroCommandRunes-len("open https://example.com/"))
	cmdAtLimit := "open " + atLimit
	if exceedsMicroCommandBounds(cmdAtLimit) {
		t.Fatalf("expected %d-rune command to pass exceedsMicroCommandBounds", maxMicroCommandRunes)
	}
	if _, _, ok := MatchDesktopMicroCommand(cmdAtLimit, "darwin"); !ok {
		t.Fatalf("expected valid %d-rune open_url command to match", maxMicroCommandRunes)
	}
	if !exceedsMicroCommandBounds(cmdAtLimit + "a") {
		t.Fatalf("expected %d-rune command to exceed bounds", maxMicroCommandRunes+1)
	}
	if _, _, ok := MatchDesktopMicroCommand(cmdAtLimit+"a", "darwin"); ok {
		t.Fatalf("expected %d-rune open_url command to be rejected", maxMicroCommandRunes+1)
	}
}
