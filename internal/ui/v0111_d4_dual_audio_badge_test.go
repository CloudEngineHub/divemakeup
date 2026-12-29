package ui

import (
	"strings"
	"testing"

	mygoui "github.com/egoist/mygo/ui"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/buildflags"
)

func TestV0111D4_DualAudioBadgeI18nAll8Locales(t *testing.T) {
	keys := []string{
		"livebar_audio_mic_sys",
		"livebar_audio_sys_only",
		"livebar_audio_sys_degraded",
	}
	langs := AllConcreteLanguages()
	if len(langs) != 8 {
		t.Fatalf("expected 8 concrete languages, got %d", len(langs))
	}
	for _, key := range keys {
		entry, ok := v092I18nDict[key]
		if !ok {
			t.Fatalf("missing v092I18nDict key %q", key)
		}
		for _, lang := range langs {
			val := strings.TrimSpace(entry.pick(lang))
			if val == "" || val == key {
				t.Fatalf("v092I18nDict[%q][%s] is empty or fallback key: %q", key, lang, val)
			}
			if got := v092Label(lang, key); got != val {
				t.Fatalf("v092Label(%s, %q) = %q, want %q", lang, key, got, val)
			}
		}
	}
}

func TestV0111D4_ResolveAudioBadgeMode(t *testing.T) {
	if buildflags.IsStoreBuild() {
		if got := resolveAudioBadgeMode(true, true, mygoadapter.MicStats{SysActive: true}); got != AudioBadgeModeNone {
			t.Fatalf("store build must always return empty badge mode, got %q", got)
		}
		return
	}
	cases := []struct {
		name       string
		cfgEnabled bool
		listening  bool
		stats      mygoadapter.MicStats
		want       string
	}{
		{"cfg_disabled", false, true, mygoadapter.MicStats{SysActive: true}, AudioBadgeModeNone},
		{"not_listening", true, false, mygoadapter.MicStats{SysActive: true}, AudioBadgeModeNone},
		{"none_active", true, true, mygoadapter.MicStats{}, AudioBadgeModeNone},
		{"mic_sys", true, true, mygoadapter.MicStats{SysActive: true}, AudioBadgeModeMicSys},
		{"sys_only", true, true, mygoadapter.MicStats{SysActive: true, SysOnly: true}, AudioBadgeModeSysOnly},
		{"sys_degraded_wins", true, true, mygoadapter.MicStats{SysActive: true, SysOnly: true, SysDegraded: true}, AudioBadgeModeSysDegraded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAudioBadgeMode(tc.cfgEnabled, tc.listening, tc.stats); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestV0111D4_LiveBarDualAudioBadgeRenderingAndStoreIsolation(t *testing.T) {
	lb := NewCompactLiveBarState(LangZH, 1)
	if w, h := lb.DesiredSize(); w != liveBarCompactWidth || h != liveBarCompactHeight {
		t.Fatalf("default compact size got %dx%d, want %dx%d", w, h, liveBarCompactWidth, liveBarCompactHeight)
	}

	modes := []string{
		AudioBadgeModeMicSys,
		AudioBadgeModeSysOnly,
		AudioBadgeModeSysDegraded,
	}

	if buildflags.IsStoreBuild() {
		for _, mode := range modes {
			lb.AudioBadgeMode.Set(mode)
			if got := lb.audioBadgeModeValue(); got != AudioBadgeModeNone {
				t.Fatalf("store build audioBadgeModeValue(%q) = %q, want empty", mode, got)
			}
			if w, h := lb.DesiredSize(); w != liveBarCompactWidth || h != liveBarCompactHeight {
				t.Fatalf("store build size changed for %q: %dx%d", mode, w, h)
			}
			tt := mygoui.NewTester(func() { RenderLiveBar(lb) }, liveBarCompactWidth, liveBarCompactHeight)
			tt.Frame()
			lbl := audioBadgeLabel(LangZH, mode)
			if tt.HasText(lbl) {
				tt.Close()
				t.Fatalf("store build must hide badge %q", lbl)
			}
			tt.Close()
		}
		return
	}

	// Empty mode must hide all badge labels.
	lb.AudioBadgeMode.Set(AudioBadgeModeNone)
	ttEmpty := mygoui.NewTester(func() { RenderLiveBar(lb) }, liveBarCompactWidth, liveBarCompactHeight)
	ttEmpty.Frame()
	for _, mode := range modes {
		if ttEmpty.HasText(audioBadgeLabel(LangZH, mode)) {
			ttEmpty.Close()
			t.Fatalf("empty AudioBadgeMode must hide badge for %q", mode)
		}
	}
	ttEmpty.Close()

	// Every mode across all 8 locales renders cleanly without clipping inside DesiredSize().
	for _, lang := range AllConcreteLanguages() {
		for _, mode := range modes {
			state := NewCompactLiveBarState(lang, 1)
			state.AudioBadgeMode.Set(mode)
			w, h := state.DesiredSize()
			wf, hf := float32(w), float32(h)
			if w <= liveBarCompactWidth {
				t.Fatalf("[%s/%s] expected widened compact width > %d, got %d", lang, mode, liveBarCompactWidth, w)
			}
			lbl := audioBadgeLabel(lang, mode)
			tt := mygoui.NewTester(func() { RenderLiveBar(state) }, wf, hf)
			tt.Frame()
			if !tt.HasText(lbl) {
				texts := tt.Texts()
				tt.Close()
				t.Fatalf("[%s/%s] expected badge label %q; texts=%v", lang, mode, lbl, texts)
			}
			rect, ok := tt.Find(lbl)
			if !ok {
				tt.Close()
				t.Fatalf("[%s/%s] could not locate badge bounds for %q", lang, mode, lbl)
			}
			if rect.W <= 0 || rect.H <= 0 || rect.X < 0 || rect.Y < 0 || rect.X+rect.W > wf || rect.Y+rect.H > hf {
				tt.Close()
				t.Fatalf("[%s/%s] badge %q clipped or out of bounds: rect=%+v canvas=%dx%d", lang, mode, lbl, rect, w, h)
			}
			tt.Close()
		}
	}

	// Clearing mode restores default compact width and hides badge.
	lb.AudioBadgeMode.Set(AudioBadgeModeMicSys)
	if w, _ := lb.DesiredSize(); w <= liveBarCompactWidth {
		t.Fatalf("expected widened width with mic_sys, got %d", w)
	}
	lb.AudioBadgeMode.Set(AudioBadgeModeNone)
	if w, h := lb.DesiredSize(); w != liveBarCompactWidth || h != liveBarCompactHeight {
		t.Fatalf("expected default width after clearing badge, got %dx%d", w, h)
	}

	// ExecTaskActive compact capsule also displays badge without clipping.
	execLB := NewCompactLiveBarState(LangEN, 1)
	execLB.ExecTaskActive.Set(true)
	execLB.ExecTaskStage.Set("Running")
	execLB.AudioBadgeMode.Set(AudioBadgeModeSysDegraded)
	ew, eh := execLB.DesiredSize()
	ewf, ehf := float32(ew), float32(eh)
	ttExec := mygoui.NewTester(func() { RenderLiveBar(execLB) }, ewf, ehf)
	defer ttExec.Close()
	ttExec.Frame()
	execLbl := audioBadgeLabel(LangEN, AudioBadgeModeSysDegraded)
	if !ttExec.HasText(execLbl) {
		t.Fatalf("expected badge %q on exec compact bar; texts=%v", execLbl, ttExec.Texts())
	}
	if r, ok := ttExec.Find(execLbl); !ok || r.X+r.W > ewf || r.Y+r.H > ehf {
		t.Fatalf("exec bar badge %q out of bounds: ok=%v rect=%+v canvas=%dx%d", execLbl, ok, r, ew, eh)
	}
}

func TestV0111D4_NonCompactDesiredHeightNotInflatedByAudioBadgeWidth(t *testing.T) {
	lb := NewCompactLiveBarState(LangEN, 1)
	lb.CompactIsland.Set(false)
	lb.AudioBadgeMode.Set(AudioBadgeModeSysDegraded)

	baseExtra := lb.extraLayersHeight()
	if gotH := lb.DesiredHeight(); gotH != liveBarCompactH+baseExtra {
		t.Fatalf("non-compact height without extra layers = %d, want %d (badgeExtra=%d)", gotH, liveBarCompactH+baseExtra, lb.audioBadgeExtraWidth())
	}

	lb.TranscriptText.Set("Active subtitle line")
	withExtra := lb.extraLayersHeight()
	if withExtra <= baseExtra {
		t.Fatalf("expected extraLayersHeight() > %d with transcript layer, got %d", baseExtra, withExtra)
	}
	if gotH := lb.DesiredHeight(); gotH != liveBarCompactH+withExtra {
		t.Fatalf("non-compact height with extra layer = %d, want %d (badgeExtra=%d)", gotH, liveBarCompactH+withExtra, lb.audioBadgeExtraWidth())
	}
}
