package executor

import "github.com/web-casa/divemakeup/internal/domain"

var winKeyMap = map[string]struct {
	vk  uint16
	ext bool
}{
	"backspace": {0x08, false}, "tab": {0x09, false}, "enter": {0x0D, false}, "return": {0x0D, false},
	"shift": {0x10, false}, "lshift": {0xA0, false}, "rshift": {0xA1, true}, "shiftleft": {0xA0, false}, "shiftright": {0xA1, true},
	"ctrl": {0x11, false}, "control": {0x11, false}, "lctrl": {0xA2, false}, "rctrl": {0xA3, true}, "controlleft": {0xA2, false}, "controlright": {0xA3, true},
	"alt": {0x12, false}, "option": {0x12, false}, "lalt": {0xA4, false}, "ralt": {0xA5, true}, "altleft": {0xA4, false}, "altright": {0xA5, true},
	"capslock": {0x14, false}, "pause": {0x13, false}, "escape": {0x1B, false}, "esc": {0x1B, false}, "space": {0x20, false},
	"pageup": {0x21, true}, "pagedown": {0x22, true}, "end": {0x23, true}, "home": {0x24, true},
	"left": {0x25, true}, "up": {0x26, true}, "right": {0x27, true}, "down": {0x28, true},
	"printscreen": {0x2C, true}, "insert": {0x2D, true}, "delete": {0x2E, true}, "del": {0x2E, true},
	"cmd": {0x5B, true}, "command": {0x5B, true}, "meta": {0x5B, true}, "super": {0x5B, true}, "win": {0x5B, true},
	"lcmd": {0x5B, true}, "rcmd": {0x5C, true}, "metaleft": {0x5B, true}, "metaright": {0x5C, true}, "menu": {0x5D, true},
	"numlock": {0x90, true}, "scrolllock": {0x91, false},
	"f1": {0x70, false}, "f2": {0x71, false}, "f3": {0x72, false}, "f4": {0x73, false},
	"f5": {0x74, false}, "f6": {0x75, false}, "f7": {0x76, false}, "f8": {0x77, false},
	"f9": {0x78, false}, "f10": {0x79, false}, "f11": {0x7A, false}, "f12": {0x7B, false},
	// Named ANSI OEM punctuation tokens used by hotkey canonicalization and YCUKEN fallback.
	"semicolon": {0xBA, false}, "equal": {0xBB, false},
	"comma": {0xBC, false}, "minus": {0xBD, false}, "period": {0xBE, false},
	"slash": {0xBF, false}, "backtick": {0xC0, false},
	"bracketleft": {0xDB, false}, "backslash": {0xDC, false}, "bracketright": {0xDD, false},
	"quote": {0xDE, false},
}

// winStaticVirtualKey resolves canonical ASCII tokens, named OEM punctuation, and deterministic
// physical ANSI US equivalents for non-Latin single-rune keys (e.g. Cyrillic "в" -> VK_D / 0x44)
// so tests run cross-platform and hotkeys work regardless of active input language (Issue #44).
func winStaticVirtualKey(token string) (uint16, bool, bool) {
	t := domain.CanonicalKeyToken(token)
	if entry, ok := winKeyMap[t]; ok {
		return entry.vk, entry.ext, true
	}
	if len(t) == 1 {
		ch := t[0]
		if ch >= 'a' && ch <= 'z' {
			return uint16('A' + (ch - 'a')), false, true
		}
		if ch >= '0' && ch <= '9' {
			return uint16(ch), false, true
		}
	}
	if lat, ok := domain.PhysicalLatinEquivalentKey(t); ok {
		if entry, ok := winKeyMap[lat]; ok {
			return entry.vk, entry.ext, true
		}
		if len(lat) == 1 {
			ch := lat[0]
			if ch >= 'a' && ch <= 'z' {
				return uint16('A' + (ch - 'a')), false, true
			}
			if ch >= '0' && ch <= '9' {
				return uint16(ch), false, true
			}
		}
	}
	return 0, false, false
}

// acceptVkKeyScanResult validates a Win32 VkKeyScanExW return value, rejecting unmapped (-1),
// zero VK, or keys requiring ANY implicit modifier injection (Shift/Ctrl/Alt/AltGr in high byte)
// so chord semantics are never silently altered.
func acceptVkKeyScanResult(raw uint16) (uint16, bool) {
	if raw == 0xFFFF {
		return 0, false
	}
	vk := raw & 0x00FF
	shiftState := (raw >> 8) & 0x00FF
	if vk == 0 || shiftState != 0 {
		return 0, false
	}
	return vk, true
}
