package domain

import (
	"slices"
	"testing"
)

func TestV0101Issue44CyrillicHotkeyCanonicalizationAndPolicyParts(t *testing.T) {
	if !IsSupportedSingleKeyToken("в") || !IsSupportedSingleKeyToken("В") || !IsSupportedSingleKeyToken("й") || !IsSupportedSingleKeyToken("1") {
		t.Fatal("expected single Cyrillic letters and digits to be valid supported single-rune key tokens")
	}
	if IsSupportedSingleKeyToken("привет") || IsSupportedSingleKeyToken("password") || IsSupportedSingleKeyToken("") {
		t.Fatal("multi-char words and empty strings must not be accepted as single-rune key tokens")
	}
	// Unmapped non-Latin runes (Greek, Hebrew, Arabic) MUST fail closed so policy and executor stay 1:1.
	for _, unmapped := range []string{"ω", "Ω", "א", "ع"} {
		if IsSupportedSingleKeyToken(unmapped) || IsKnownActionKeyToken(unmapped) {
			t.Fatalf("unmapped non-Latin rune %q MUST be rejected to prevent layout-based S29 bypass", unmapped)
		}
	}
	if !IsKnownActionKeyToken("в") || !IsKnownActionKeyToken("В") || !IsKnownActionKeyToken("с") {
		t.Fatal("single Cyrillic letter tokens should pass IsKnownActionKeyToken")
	}
	if IsKnownActionKeyToken("секрет") || IsKnownActionKeyToken("hunter2") {
		t.Fatal("multi-char Cyrillic/ASCII words must be rejected by IsKnownActionKeyToken")
	}

	got := CanonicalizeActionKeys([]string{"win", "В"}, "windows")
	if !slices.Equal(got, []string{"win", "в"}) {
		t.Fatalf("CanonicalizeActionKeys([win В]) = %v, want [win в]", got)
	}

	cases := []struct {
		keys     []string
		goos     string
		wantMod  string
		wantPrim string
	}{
		{[]string{"cmd", "й"}, "darwin", "cmd", "q"},
		{[]string{"ctrl", "ц"}, "windows", "ctrl", "w"},
		{[]string{"ctrl", "м"}, "windows", "ctrl", "v"},
		{[]string{"ctrl", "с"}, "windows", "ctrl", "c"},
		{[]string{"win", "В"}, "windows", "win", "d"},
		{[]string{"ctrl", "х"}, "windows", "ctrl", "bracketleft"},
	}
	for _, tc := range cases {
		mods, prims := PolicyKeyParts(tc.keys, tc.goos)
		if !mods[tc.wantMod] {
			t.Fatalf("PolicyKeyParts(%v, %s) missing mod %q: mods=%v", tc.keys, tc.goos, tc.wantMod, mods)
		}
		if !slices.Contains(prims, tc.wantPrim) {
			t.Fatalf("PolicyKeyParts(%v, %s) missing physical latin equivalent %q: prims=%v", tc.keys, tc.goos, tc.wantPrim, prims)
		}
	}
}
