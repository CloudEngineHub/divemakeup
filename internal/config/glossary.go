package config

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DictationPolishOff disables post-dictation text polishing.
	DictationPolishOff = "off"
	// DictationPolishStandard applies light punctuation and filler cleanup.
	DictationPolishStandard = "standard"
	// DictationPolishSmartScene applies scene-aware formatting and terminology polish.
	DictationPolishSmartScene = "smart_scene"

	// MaxGlossaryEntries caps personal dictation glossary size.
	MaxGlossaryEntries = 200
	// MaxGlossaryRunes caps each glossary spoken/canonical term in runes.
	MaxGlossaryRunes = 64
	// MaxGlossaryHintRunes caps the serialized prompt hint string in runes.
	MaxGlossaryHintRunes = 600
)

// GlossaryEntry maps a spoken phrase or common ASR misrecognition to its canonical spelling.
type GlossaryEntry struct {
	Spoken    string `json:"spoken"`
	Canonical string `json:"canonical"`
}

// NormalizeDictationPolishMode normalizes empty or unknown values to DictationPolishSmartScene.
func NormalizeDictationPolishMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DictationPolishOff:
		return DictationPolishOff
	case DictationPolishStandard:
		return DictationPolishStandard
	case "", DictationPolishSmartScene:
		return DictationPolishSmartScene
	default:
		return DictationPolishSmartScene
	}
}

func cleanGlossaryTerm(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			continue
		}
		b.WriteRune(r)
	}
	trimmed := strings.TrimSpace(b.String())
	return truncateRunes(trimmed, MaxGlossaryRunes)
}

// NormalizeGlossary strips control characters, caps each field to MaxGlossaryRunes,
// drops empty entries, deduplicates case-insensitively on Spoken (keeping first entry),
// and caps the slice to MaxGlossaryEntries.
func NormalizeGlossary(entries []GlossaryEntry) []GlossaryEntry {
	if len(entries) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, min(len(entries), MaxGlossaryEntries))
	out := make([]GlossaryEntry, 0, min(len(entries), MaxGlossaryEntries))
	for _, e := range entries {
		if len(out) >= MaxGlossaryEntries {
			break
		}
		spoken := cleanGlossaryTerm(e.Spoken)
		canonical := cleanGlossaryTerm(e.Canonical)
		if spoken == "" || canonical == "" {
			continue
		}
		key := strings.ToLower(spoken)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, GlossaryEntry{Spoken: spoken, Canonical: canonical})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '_'
}

type compiledGlossaryEntry struct {
	spokenRunes    []rune
	canonical      string
	lowerSpoken    string
	rawSpoken      string
	leftWordBound  bool
	rightWordBound bool
}

// ApplyGlossary performs deterministic, single-pass, longest-spoken-first replacement across text.
// Terms starting or ending with ASCII word characters enforce ASCII word boundaries so e.g.
// "go" does not rewrite "good", while CJK phrases match directly as substrings.
func ApplyGlossary(text string, entries []GlossaryEntry) string {
	norm := NormalizeGlossary(entries)
	if text == "" || len(norm) == 0 {
		return text
	}

	compiled := make([]compiledGlossaryEntry, 0, len(norm))
	for _, e := range norm {
		rs := []rune(strings.ToLower(e.Spoken))
		if len(rs) == 0 {
			continue
		}
		compiled = append(compiled, compiledGlossaryEntry{
			spokenRunes:    rs,
			canonical:      e.Canonical,
			lowerSpoken:    strings.ToLower(e.Spoken),
			rawSpoken:      e.Spoken,
			leftWordBound:  isASCIIWordRune(rs[0]),
			rightWordBound: isASCIIWordRune(rs[len(rs)-1]),
		})
	}
	if len(compiled) == 0 {
		return text
	}

	slices.SortFunc(compiled, func(a, b compiledGlossaryEntry) int {
		if len(a.spokenRunes) != len(b.spokenRunes) {
			return len(b.spokenRunes) - len(a.spokenRunes) // longest spoken first
		}
		if c := strings.Compare(a.lowerSpoken, b.lowerSpoken); c != 0 {
			return c
		}
		return strings.Compare(a.rawSpoken, b.rawSpoken)
	})

	textRunes := []rune(text)
	var b strings.Builder
	b.Grow(len(text))

	for i := 0; i < len(textRunes); {
		matched := false
		for _, ce := range compiled {
			m := len(ce.spokenRunes)
			if i+m > len(textRunes) {
				continue
			}
			if ce.leftWordBound && i > 0 && isASCIIWordRune(textRunes[i-1]) {
				continue
			}
			if ce.rightWordBound && i+m < len(textRunes) && isASCIIWordRune(textRunes[i+m]) {
				continue
			}
			ok := true
			for j := 0; j < m; j++ {
				if unicode.ToLower(textRunes[i+j]) != ce.spokenRunes[j] {
					ok = false
					break
				}
			}
			if ok {
				b.WriteString(ce.canonical)
				i += m
				matched = true
				break
			}
		}
		if !matched {
			b.WriteRune(textRunes[i])
			i++
		}
	}
	return b.String()
}

func sanitizeGlossaryHintToken(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '<' || r == '>' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// BuildGlossaryPromptHint formats normalized glossary entries into an injection-safe hint string
// free of XML angle brackets ('<' and '>') and capped at MaxGlossaryHintRunes (600 runes).
func BuildGlossaryPromptHint(entries []GlossaryEntry) string {
	norm := NormalizeGlossary(entries)
	if len(norm) == 0 {
		return ""
	}
	var b strings.Builder
	usedRunes := 0
	for _, e := range norm {
		spoken := sanitizeGlossaryHintToken(e.Spoken)
		canonical := sanitizeGlossaryHintToken(e.Canonical)
		if spoken == "" || canonical == "" {
			continue
		}
		pair := spoken + ": " + canonical
		sep := ""
		if b.Len() > 0 {
			sep = "; "
		}
		addRunes := utf8.RuneCountInString(sep) + utf8.RuneCountInString(pair)
		if usedRunes+addRunes > MaxGlossaryHintRunes {
			if b.Len() == 0 {
				return truncateRunes(pair, MaxGlossaryHintRunes)
			}
			break
		}
		b.WriteString(sep)
		b.WriteString(pair)
		usedRunes += addRunes
	}
	return b.String()
}
