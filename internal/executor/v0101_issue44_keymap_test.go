package executor

import "testing"

func TestV0101Issue44CyrillicWinVKAndDarwinLayoutFallback(t *testing.T) {
	cases := []struct {
		tok    string
		wantVK uint16
	}{
		{"в", 0x44}, // physical D
		{"В", 0x44}, // uppercase Cyrillic D
		{"с", 0x43}, // physical C
		{"м", 0x56}, // physical V
		{"й", 0x51}, // physical Q
		{"ц", 0x57}, // physical W
		{"х", 0xDB}, // bracketleft
		{"б", 0xBC}, // comma
		{"ю", 0xBE}, // period
		{"d", 0x44}, // ASCII D
		{"1", 0x31}, // ASCII 1
	}
	for _, tc := range cases {
		vk, ext, ok := winStaticVirtualKey(tc.tok)
		if !ok || ext || vk != tc.wantVK {
			t.Fatalf("winStaticVirtualKey(%q) = (0x%X, %v, %v), want (0x%X, false, true)", tc.tok, vk, ext, ok, tc.wantVK)
		}
	}

	if vk, ok := acceptVkKeyScanResult(0x0044); !ok || vk != 0x44 {
		t.Fatalf("acceptVkKeyScanResult(0x0044) = (0x%X, %v), want (0x44, true)", vk, ok)
	}
	if _, ok := acceptVkKeyScanResult(0x0144); ok {
		t.Fatal("expected implicit Shift bit (0x01) rejected so chord semantics are never altered")
	}
	if _, ok := acceptVkKeyScanResult(0xFFFF); ok {
		t.Fatal("expected unmapped VkKeyScanExW result 0xFFFF rejected")
	}
	if _, ok := acceptVkKeyScanResult(0x0244); ok {
		t.Fatal("expected implicit Ctrl bit (0x02) rejected")
	}
	if _, ok := acceptVkKeyScanResult(0x0444); ok {
		t.Fatal("expected implicit Alt bit (0x04) rejected")
	}
	if _, ok := acceptVkKeyScanResult(0x0644); ok {
		t.Fatal("expected implicit AltGr bits (0x06) rejected")
	}

	// Darwin: Cyrillic token (including OEM punctuation names like ж->semicolon, х->bracketleft)
	// falls back to physical ANSI US keycode when layout table is US English.
	var emptyTable [128]rune
	if kc, ok := matchKeycodeFromTranslatedTable("в", emptyTable); !ok || kc != darwinKeyMap["d"] {
		t.Fatalf("matchKeycodeFromTranslatedTable(в, empty) = (0x%X, %v), want (0x%X, true)", kc, ok, darwinKeyMap["d"])
	}
	for tok, wantKey := range map[string]string{"ж": ";", "э": "'", "х": "[", "ъ": "]", "б": ",", "ю": ".", "ё": "`"} {
		if kc, ok := matchKeycodeFromTranslatedTable(tok, emptyTable); !ok || kc != darwinKeyMap[wantKey] {
			t.Fatalf("matchKeycodeFromTranslatedTable(%q, empty) = (0x%X, %v), want (0x%X, true)", tok, kc, ok, darwinKeyMap[wantKey])
		}
	}
	// Linux: Cyrillic token resolves deterministically to physical ANSI QWERTY keysym.
	if ks, ok := linuxTokenToKeysym("в"); !ok || ks != 'd' {
		t.Fatalf("linuxTokenToKeysym(в) = (0x%X, %v), want ('d', true)", ks, ok)
	}
	if ks, ok := linuxTokenToKeysym("ж"); !ok || ks != ';' {
		t.Fatalf("linuxTokenToKeysym(ж) = (0x%X, %v), want (';', true)", ks, ok)
	}
	// Darwin: When active translated layout table directly carries a Cyrillic rune, use its slot.
	var ruTable [128]rune
	ruTable[12] = 'в'
	if kc, ok := matchKeycodeFromTranslatedTable("В", ruTable); !ok || kc != 12 {
		t.Fatalf("matchKeycodeFromTranslatedTable(В, ruTable) = (%d, %v), want (12, true)", kc, ok)
	}
}
