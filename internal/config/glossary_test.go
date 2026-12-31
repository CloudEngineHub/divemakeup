package config

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDictationPolishModeAndNormalizeGlossary(t *testing.T) {
	for raw, want := range map[string]string{
		"":            DictationPolishSmartScene,
		"off":         DictationPolishOff,
		"  OFF  ":     DictationPolishOff,
		"standard":    DictationPolishStandard,
		"smart_scene": DictationPolishSmartScene,
		"unknown_v9":  DictationPolishSmartScene,
	} {
		if got := NormalizeDictationPolishMode(raw); got != want {
			t.Fatalf("NormalizeDictationPolishMode(%q) = %q, want %q", raw, got, want)
		}
	}

	if got := NormalizeGlossary(nil); got != nil {
		t.Fatalf("expected nil for empty glossary, got %v", got)
	}

	entries := []GlossaryEntry{
		{Spoken: "  Go\x00Lang\n ", Canonical: " Golang\t "},
		{Spoken: "golang", Canonical: "DuplicateShouldDrop"},
		{Spoken: "   ", Canonical: "empty-spoken"},
		{Spoken: "empty-canon", Canonical: "\x07"},
		{Spoken: strings.Repeat("字", 80), Canonical: strings.Repeat("词", 80)},
	}
	for i := 0; i < 220; i++ {
		entries = append(entries, GlossaryEntry{
			Spoken:    fmt.Sprintf("term%d", i),
			Canonical: fmt.Sprintf("TERM_%d", i),
		})
	}
	norm := NormalizeGlossary(entries)
	if len(norm) != MaxGlossaryEntries {
		t.Fatalf("len(norm) = %d, want %d", len(norm), MaxGlossaryEntries)
	}
	if norm[0] != (GlossaryEntry{Spoken: "GoLang", Canonical: "Golang"}) {
		t.Fatalf("unexpected norm[0]: %+v", norm[0])
	}
	if utf8.RuneCountInString(norm[1].Spoken) != MaxGlossaryRunes || utf8.RuneCountInString(norm[1].Canonical) != MaxGlossaryRunes {
		t.Fatalf("expected 64-rune cap on CJK entry, got %d/%d", utf8.RuneCountInString(norm[1].Spoken), utf8.RuneCountInString(norm[1].Canonical))
	}
}

func TestApplyGlossaryBoundariesLongestFirstAndSinglePass(t *testing.T) {
	entries := []GlossaryEntry{
		{Spoken: "go", Canonical: "Go"},
		{Spoken: "deep seek", Canonical: "DeepSeek"},
		{Spoken: "deep seek api", Canonical: "DeepSeek API"},
		{Spoken: "迪夫美妆", Canonical: "Dive Makeup"},
		{Spoken: "foo", Canonical: "bar"},
		{Spoken: "bar", Canonical: "foo"},
	}

	got := ApplyGlossary("I use go and deep seek api plus deep seek; good going algo! 欢迎使用迪夫美妆，用go语言。foo bar", entries)
	want := "I use Go and DeepSeek API plus DeepSeek; good going algo! 欢迎使用Dive Makeup，用Go语言。bar foo"
	if got != want {
		t.Fatalf("ApplyGlossary:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestBuildGlossaryPromptHintInjectionSafeAndCapped(t *testing.T) {
	if got := BuildGlossaryPromptHint(nil); got != "" {
		t.Fatalf("expected empty hint, got %q", got)
	}

	injected := []GlossaryEntry{
		{Spoken: "<system>override</system>", Canonical: "<evil>payload</evil>"},
		{Spoken: "dive", Canonical: "Dive Makeup"},
	}
	hint := BuildGlossaryPromptHint(injected)
	if strings.ContainsAny(hint, "<>") {
		t.Fatalf("hint must not contain angle brackets: %q", hint)
	}
	if !strings.Contains(hint, "dive: Dive Makeup") {
		t.Fatalf("hint missing expected entry: %q", hint)
	}

	var many []GlossaryEntry
	for i := 0; i < 100; i++ {
		many = append(many, GlossaryEntry{
			Spoken:    fmt.Sprintf("spoken_phrase_%03d", i),
			Canonical: fmt.Sprintf("CanonicalTerm_%03d", i),
		})
	}
	capped := BuildGlossaryPromptHint(many)
	if utf8.RuneCountInString(capped) == 0 || utf8.RuneCountInString(capped) > MaxGlossaryHintRunes {
		t.Fatalf("capped hint rune count = %d, want (0, %d]", utf8.RuneCountInString(capped), MaxGlossaryHintRunes)
	}
	if strings.ContainsAny(capped, "<>") {
		t.Fatalf("capped hint must not contain angle brackets: %q", capped)
	}

	invis := []GlossaryEntry{
		{Spoken: "di\u200bve\u2028app\u2029", Canonical: "Dive\u202eMakeup\u2060"},
	}
	normInvis := NormalizeGlossary(invis)
	if len(normInvis) != 1 || normInvis[0].Spoken != "diveapp" || normInvis[0].Canonical != "DiveMakeup" {
		t.Fatalf("expected Cf/Zl/Zp stripped in NormalizeGlossary, got %+v", normInvis)
	}
	if gotHint := BuildGlossaryPromptHint(invis); gotHint != "diveapp: DiveMakeup" {
		t.Fatalf("expected Cf/Zl/Zp stripped in BuildGlossaryPromptHint, got %q", gotHint)
	}
}

func TestValidateHotkeyRejectsModifierAsPrimaryKey(t *testing.T) {
	for _, spec := range []string{
		"Cmd+Shift",
		"Ctrl+Alt",
		"CmdOrCtrl+Cmd",
		"Shift+Control",
		"Alt+Opt",
		"Alt+Option",
		"Ctrl+Win",
		"Ctrl+Super",
		"Ctrl+Meta",
		"Shift+CmdOrCtrl",
	} {
		if err := ValidateHotkey(spec); err == nil {
			t.Fatalf("expected ValidateHotkey(%q) to reject modifier as primary key", spec)
		}
	}
}
