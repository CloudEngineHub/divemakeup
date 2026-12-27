package broker

import (
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0101Issue44CyrillicKeysLedgerAndRiskFloors(t *testing.T) {
	if !ValidKeyToken("в") || !ValidKeyToken("В") || !ValidKeyToken("ё") || !ValidKeyToken("a") {
		t.Fatal("ValidKeyToken must allow single Unicode letter tokens")
	}
	for _, bad := range []string{"", "привет", "cmd+d", "в!", "a b", "ω", "Ω"} {
		if ValidKeyToken(bad) {
			t.Fatalf("ValidKeyToken(%q) should be false", bad)
		}
	}

	// Cyrillic physical equivalents for Q/W/V MUST trip the exact same hard floors as Latin keys.
	quitAct := domain.Action{Kind: domain.ActionHotkey, Keys: []string{"cmd", "й"}}
	if !isWindowCloseAction(quitAct) || !isAppQuitAction(quitAct) {
		t.Fatal("expected cmd+й (physical Q) to match window close and app quit hard floors")
	}
	closeAct := domain.Action{Kind: domain.ActionHotkey, Keys: []string{"ctrl", "ц"}}
	if !isWindowCloseAction(closeAct) {
		t.Fatal("expected ctrl+ц (physical W) to match window close hard floor")
	}
	pasteAct := domain.Action{Kind: domain.ActionHotkey, Keys: []string{"ctrl", "м"}}
	if !isPasteAction(pasteAct) {
		t.Fatal("expected ctrl+м (physical V) to match terminal paste hard floor")
	}

	// Benign Win+в (physical Win+D show desktop) must NOT trip quit/close/paste floors.
	showDesktop := domain.Action{Kind: domain.ActionHotkey, Keys: []string{"win", "в"}}
	if isWindowCloseAction(showDesktop) || isAppQuitAction(showDesktop) || isPasteAction(showDesktop) {
		t.Fatal("expected win+в (physical Win+D) not to trip quit/close/paste hard floors")
	}
}
