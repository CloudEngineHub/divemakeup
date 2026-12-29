package ui

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	mockprov "github.com/web-casa/divemakeup/internal/adapters/realtime/mock"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
)

func TestDefaultProviderBuilderWiresRealtimeVoice(t *testing.T) {
	cases := []struct {
		name        string
		provider    config.ProviderID
		voice       string
		doubaoVoice string
		wantVoice   string
	}{
		{name: "gemini custom voice", provider: config.ProviderGemini, voice: "Aoede", wantVoice: "Aoede"},
		{name: "gemini trims whitespace", provider: config.ProviderGemini, voice: "  Kore  ", wantVoice: "Kore"},
		{name: "gemini ignores openai default alloy", provider: config.ProviderGemini, voice: config.DefaultTTSVoice, wantVoice: ""},
		{name: "gemini ignores padded alloy", provider: config.ProviderGemini, voice: "  alloy  ", wantVoice: ""},
		{name: "gemini whitespace only keeps default", provider: config.ProviderGemini, voice: "   ", wantVoice: ""},
		{name: "gemini empty keeps provider default", provider: config.ProviderGemini, voice: "", wantVoice: ""},
		{name: "openai keeps default alloy", provider: config.ProviderOpenAI, voice: config.DefaultTTSVoice, wantVoice: config.DefaultTTSVoice},
		{name: "openai custom voice", provider: config.ProviderOpenAI, voice: "shimmer", wantVoice: "shimmer"},
		{name: "openai whitespace only keeps default", provider: config.ProviderOpenAI, voice: "   ", wantVoice: ""},
		{name: "qwen custom voice", provider: config.ProviderQwen, voice: "Cherry", wantVoice: "Cherry"},
		{name: "qwen ignores openai default alloy", provider: config.ProviderQwen, voice: config.DefaultTTSVoice, wantVoice: ""},
		{name: "qwen whitespace only keeps default", provider: config.ProviderQwen, voice: "   ", wantVoice: ""},
		{name: "doubao honors provider doubao_voice", provider: config.ProviderDoubao, voice: config.DefaultTTSVoice, doubaoVoice: "zh_male_vv_jupiter_bigtts", wantVoice: "zh_male_vv_jupiter_bigtts"},
		{name: "doubao provider doubao_voice beats realtime_voice", provider: config.ProviderDoubao, voice: "Aoede", doubaoVoice: "zh_male_vv_jupiter_bigtts", wantVoice: "zh_male_vv_jupiter_bigtts"},
		{name: "doubao falls back to realtime_voice when doubao_voice is default", provider: config.ProviderDoubao, voice: "zh_male_custom", doubaoVoice: config.DefaultDoubaoVoice, wantVoice: "zh_male_custom"},
		{name: "doubao keeps default doubao_voice when realtime_voice is alloy", provider: config.ProviderDoubao, voice: config.DefaultTTSVoice, doubaoVoice: config.DefaultDoubaoVoice, wantVoice: config.DefaultDoubaoVoice},
		{name: "doubao empty doubao_voice and alloy yields empty for adapter default", provider: config.ProviderDoubao, voice: config.DefaultTTSVoice, doubaoVoice: "", wantVoice: ""},
	}

	secrets := config.NewMemorySecretStore()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Provider.Active = tc.provider
			cfg.Speech.RealtimeVoice = tc.voice
			if tc.provider == config.ProviderDoubao {
				cfg.Provider.DoubaoVoice = tc.doubaoVoice
			}
			pol, err := config.BuildSessionPolicy(config.SessionPolicyInput{
				Config:          cfg,
				SessionID:       "sess-voice-test",
				Epoch:           1,
				PinnedDisplayID: "display-1",
			})
			if err != nil {
				t.Fatalf("BuildSessionPolicy(%s): %v", tc.provider, err)
			}
			prov, err := defaultProviderBuilderWithSTTOverrideAndConfig(pol, secrets, nil, "", "", "", nil)
			if err != nil {
				t.Fatalf("builder(%s): %v", tc.provider, err)
			}
			got := reflect.ValueOf(prov).Elem().FieldByName("opts").FieldByName("Voice").String()
			if got != tc.wantVoice {
				t.Fatalf("provider %s opts.Voice = %q, want %q", tc.provider, got, tc.wantVoice)
			}
		})
	}
}

type recordingRateSink struct {
	rate float64
}

func (s *recordingRateSink) BeginTurn(uint64) error         { return nil }
func (s *recordingRateSink) PushPCM16(uint64, []byte) error { return nil }
func (s *recordingRateSink) FinishTurn(uint64)              {}
func (s *recordingRateSink) Interrupt(uint64) error         { return nil }
func (s *recordingRateSink) PlayedDuration() time.Duration  { return 0 }
func (s *recordingRateSink) SetPlaybackRate(r float64)      { s.rate = r }

func TestSyncAudioSinkPlaybackRate(t *testing.T) {
	inner := &recordingRateSink{}
	duck := newDuckingAudioSink(inner)

	syncAudioSinkPlaybackRate(duck, config.ProviderGemini, 1.5)
	if inner.rate != 1.5 {
		t.Fatalf("Gemini 1.5x rate = %v, want 1.5", inner.rate)
	}
	syncAudioSinkPlaybackRate(duck, config.ProviderCustom, 1.5)
	if inner.rate != 1.0 {
		t.Fatalf("Custom provider must stay 1.0x (avoid double-scaling HTTP TTS), got %v", inner.rate)
	}
	syncAudioSinkPlaybackRate(duck, config.ProviderOpenAI, 0)
	if inner.rate != 1.0 {
		t.Fatalf("unset speed (0) must fall back to 1.0, got %v", inner.rate)
	}
}

func TestSettingsV030VoiceAndSpeedRoundTrip(t *testing.T) {
	// Clean SettingsState preserves both DefaultConfig() (1.0) and legacy TTSSpeed == 0 without spurious dirty diffs.
	seed, err := NewSettingsState(mygoui.NewSignal(LangEN), config.DefaultConfig(), false, nil).BuildConfig()
	if err != nil {
		t.Fatalf("seed BuildConfig: %v", err)
	}
	for _, initSpeed := range []float64{1.0, 0} {
		cfgDef := seed.Clone()
		cfgDef.Provider.Active = config.ProviderGemini
		cfgDef.Speech.TTSSpeed = initSpeed
		st := NewSettingsState(mygoui.NewSignal(LangEN), cfgDef, false, nil)
		if st.hasUnsavedPrimaryDraftChanges() {
			cand, bErr := st.BuildConfig()
			t.Fatalf("clean SettingsState with TTSSpeed=%v reported unsaved changes (err=%v speechEqual=%v)", initSpeed, bErr, cand.Speech == cfgDef.Speech)
		}
		if got := st.V030.RealtimeVoice.Peek(); got != config.DefaultTTSVoice {
			t.Fatalf("clean DefaultConfig RealtimeVoice UI signal = %q, want %q", got, config.DefaultTTSVoice)
		}
		if got := st.V030.TTSSpeed.Peek(); got != initSpeed {
			t.Fatalf("TTSSpeed UI signal = %v, want %v", got, initSpeed)
		}
		roundTrip := cfgDef.Clone()
		st.V030.ApplyToConfig(&roundTrip)
		if roundTrip.Speech != cfgDef.Speech {
			t.Fatalf("clean ApplyToConfig (speed=%v) mutated Speech: got %+v, want %+v", initSpeed, roundTrip.Speech, cfgDef.Speech)
		}
	}

	// Editing signals persists cleanly into Config and syncs back symmetrically.
	cfgDef := config.DefaultConfig()
	cfgDef.Provider.Active = config.ProviderGemini
	sec := NewV030ModelSection(cfgDef)
	sec.RealtimeVoice.Set("Zephyr")
	sec.TTSSpeed.Set(1.5)
	out := cfgDef.Clone()
	sec.ApplyToConfig(&out)
	if out.Speech.RealtimeVoice != "Zephyr" {
		t.Fatalf("ApplyToConfig RealtimeVoice = %q, want Zephyr", out.Speech.RealtimeVoice)
	}
	if out.Speech.TTSSpeed != 1.5 {
		t.Fatalf("ApplyToConfig TTSSpeed = %v, want 1.5", out.Speech.TTSSpeed)
	}
	if err := out.Validate(); err != nil {
		t.Fatalf("Validate after ApplyToConfig: %v", err)
	}

	sec.SyncFromConfig(out)
	if got := sec.RealtimeVoice.Peek(); got != "Zephyr" {
		t.Fatalf("SyncFromConfig RealtimeVoice = %q, want Zephyr", got)
	}
	if got := sec.TTSSpeed.Peek(); got != 1.5 {
		t.Fatalf("SyncFromConfig TTSSpeed = %v, want 1.5", got)
	}
}

func TestSettingsProviderSwitchSanitizesRealtimeVoice(t *testing.T) {
	cases := []struct {
		name string
		next config.ProviderID
		want string
	}{
		{name: "gemini to qwen clears Aoede", next: config.ProviderQwen, want: ""},
		{name: "gemini to openai resets Aoede to alloy", next: config.ProviderOpenAI, want: config.DefaultTTSVoice},
		{name: "gemini to doubao clears Aoede", next: config.ProviderDoubao, want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Mounted Settings UI via ui.Watch (covers chip clicks / selectNonLocal).
			cfg := config.DefaultConfig()
			cfg.Provider.Active = config.ProviderGemini
			cfg.Speech.RealtimeVoice = "Aoede"
			st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, true, nil)
			tt := mygoui.NewTester(func() { RenderSettings(st) }, 780, 560)
			tt.Frame()

			st.Provider.Set(string(tc.next))
			tt.Frame()

			if got := st.V030.RealtimeVoice.Peek(); got != tc.want {
				t.Fatalf("ui.Watch after Gemini(Aoede)->%s: RealtimeVoice = %q, want %q", tc.next, got, tc.want)
			}
			built, err := st.BuildConfig()
			if err != nil {
				t.Fatalf("BuildConfig after Gemini(Aoede)->%s: %v", tc.next, err)
			}
			if built.Speech.RealtimeVoice != tc.want {
				t.Fatalf("BuildConfig after Gemini(Aoede)->%s: RealtimeVoice = %q, want %q", tc.next, built.Speech.RealtimeVoice, tc.want)
			}

			// 2. Headless SettingsState without ui.Watch still sanitizes inside BuildConfig().
			stNoUI := NewSettingsState(mygoui.NewSignal(LangEN), cfg, true, nil)
			stNoUI.Provider.Set(string(tc.next))
			builtNoUI, err := stNoUI.BuildConfig()
			if err != nil {
				t.Fatalf("headless BuildConfig after Gemini(Aoede)->%s: %v", tc.next, err)
			}
			if builtNoUI.Speech.RealtimeVoice != tc.want {
				t.Fatalf("headless BuildConfig after Gemini(Aoede)->%s: RealtimeVoice = %q, want %q", tc.next, builtNoUI.Speech.RealtimeVoice, tc.want)
			}
		})
	}

	// SyncFromConfig updates lastProvider symmetrically without clobbering the incoming provider's voice.
	cfgGemini := config.DefaultConfig()
	cfgGemini.Provider.Active = config.ProviderGemini
	cfgGemini.Speech.RealtimeVoice = "Aoede"
	st := NewSettingsState(mygoui.NewSignal(LangEN), cfgGemini, true, nil)
	tt := mygoui.NewTester(func() { RenderSettings(st) }, 780, 560)
	tt.Frame()

	cfgQwen := config.DefaultConfig()
	cfgQwen.Provider.Active = config.ProviderQwen
	cfgQwen.Speech.RealtimeVoice = "Cherry"
	st.SyncFromConfig(cfgQwen, true)
	tt.Frame()
	if got := st.V030.RealtimeVoice.Peek(); got != "Cherry" {
		t.Fatalf("SyncFromConfig(Qwen, Cherry) clobbered RealtimeVoice to %q", got)
	}
	if st.lastProvider != config.ProviderQwen {
		t.Fatalf("SyncFromConfig did not update lastProvider: got %q, want %q", st.lastProvider, config.ProviderQwen)
	}
}

func TestCommitSettingsTransactionHotUpdatesRealtimeTTSSpeed(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	secrets := config.NewMemorySecretStore()
	if err := secrets.Set(config.SecretKeyGeminiAPIKey, []byte("AIzaSyTestKey1234567890")); err != nil {
		t.Fatalf("secrets.Set: %v", err)
	}

	initCfg := config.DefaultConfig()
	initCfg.Provider.Active = config.ProviderGemini
	initCfg.Share = config.ShareConfig{
		DefaultShareMode:     domain.ShareDisabled,
		AuthorizedDisplayIDs: []string{},
	}
	initCfg.Audio.MicEnabled = false
	initCfg.Speech.TTSSpeed = 1.0
	if err := store.Save(initCfg); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	innerSink := &recordingRateSink{}
	duckSink := newDuckingAudioSink(innerSink)
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: store,
		Secrets:     secrets,
		Audio:       duckSink,
		Permissions: fakeGrantedPerms{},
		ProviderBuilder: func(pol config.SessionPolicy, _ config.SecretReader, _ *control.SessionBudget) (realtime.Provider, error) {
			return &namedMockProvider{
				Provider: mockprov.NewProvider(mockprov.Options{Language: pol.ResponseLanguage()}),
				name:     string(pol.Provider()),
			}, nil
		},
	})
	defer core.Close()

	// Start live session (no screen sharing needed).
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	if innerSink.rate != 1.0 {
		t.Fatalf("initial rate = %v, want 1.0", innerSink.rate)
	}

	// Update TTSSpeed via CommitSettingsTransaction -> hot-updates audio sink WITHOUT reauth!
	nextCfg := initCfg.Clone()
	nextCfg.Speech.TTSSpeed = 1.5
	res := core.CommitSettingsTransaction(SettingsCommitRequest{Config: nextCfg})
	if res.Err != nil {
		t.Fatalf("CommitSettingsTransaction(1.5): %v", res.Err)
	}
	if res.ReauthTriggered {
		t.Fatalf("live Realtime TTSSpeed update must NOT trigger reauth (diffs=%v)", res.Diffs)
	}
	if innerSink.rate != 1.5 {
		t.Fatalf("audio sink rate after live CommitSettingsTransaction = %v, want 1.5", innerSink.rate)
	}

	// Switching to ProviderCustom resets sink back to 1.0x so HTTP TTS is never double-scaled.
	customCfg := nextCfg.Clone()
	customCfg.Provider.Active = config.ProviderCustom
	customCfg.Provider.CustomBaseURL = "https://api.example.com/v1"
	customCfg.Provider.CustomModel = "gpt-4o-mini"
	customCfg.Speech.TTSEnabled = true
	customCfg.Speech.TTSProvider = config.SpeechTTSOpenAICompat
	customCfg.Speech.TTSBaseURL = "https://api.example.com/v1"
	customCfg.Speech.TTSSpeed = 1.5
	resCustom := core.CommitSettingsTransaction(SettingsCommitRequest{Config: customCfg})
	if resCustom.Err != nil {
		t.Fatalf("CommitSettingsTransaction(Custom): %v", resCustom.Err)
	}
	if innerSink.rate != 1.0 {
		t.Fatalf("ProviderCustom must reset local audio sink to 1.0x, got %v", innerSink.rate)
	}
}

func TestSettingsVoiceTabSmallViewport780x560Reachable(t *testing.T) {
	const winW, winH = 780, 560
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderGemini
	cfg.Speech.RealtimeVoice = "Aoede"
	cfg.Speech.TTSSpeed = 1.0
	st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, true, nil)
	st.ActiveTab.Set(TabVoice)

	tt := mygoui.NewTester(func() { RenderSettings(st) }, winW, winH)
	tt.Frame()

	title := v092Label(LangEN, "voice_tutor_card_title")
	speedHint := v092Label(LangEN, "voice_speed_hint")
	reachedTitle := false
	reached175 := false
	reachedHint := false
	for step := 0; step < 12; step++ {
		if tt.HasText(title) {
			if r, ok := tt.Find(title); ok && r.X >= 0 && r.X+r.W <= winW+1 && r.Y+r.H <= winH {
				reachedTitle = true
			}
		}
		if tt.HasText("1.75x") {
			if r, ok := tt.Find("1.75x"); ok && r.X >= 0 && r.X+r.W <= winW+1 && r.Y+r.H <= winH {
				reached175 = true
			}
		}
		if tt.HasText(speedHint) {
			if r, ok := tt.Find(speedHint); ok && r.X >= 0 && r.X+r.W <= winW+1 && r.Y+r.H <= winH {
				reachedHint = true
			}
		}
		if reachedTitle && reached175 && reachedHint {
			break
		}
		tt.Scroll(mygoui.Point{X: 520, Y: 320}, 0, 140)
		tt.Frame()
	}
	if !reachedTitle || !reached175 || !reachedHint {
		t.Fatalf("Voice card not fully reachable at %dx%d (title=%v, 1.75x=%v, hint=%v, texts=%v)",
			winW, winH, reachedTitle, reached175, reachedHint, tt.Texts())
	}

	// Clicking 1.5x updates TTSSpeed; clicking 1.0x resets back to 1.0.
	if err := tt.Click("1.5x"); err != nil {
		t.Fatalf("Click(1.5x): %v", err)
	}
	tt.Frame()
	if got := st.V030.TTSSpeed.Peek(); got != 1.5 {
		t.Fatalf("TTSSpeed after clicking 1.5x = %v, want 1.5", got)
	}
	if err := tt.Click("1.0x"); err != nil {
		t.Fatalf("Click(1.0x): %v", err)
	}
	tt.Frame()
	if got := st.V030.TTSSpeed.Peek(); got != 1.0 {
		t.Fatalf("TTSSpeed after clicking 1.0x = %v, want 1.0", got)
	}
}

func TestV092TutorVoiceI18nAll8LocalesNonEmpty(t *testing.T) {
	keys := []string{
		"voice_tutor_card_title",
		"voice_preset_label",
		"voice_preset_hint",
		"voice_speed_label",
		"voice_speed_hint",
	}
	langs := []Language{LangZH, LangZHTW, LangEN, LangJA, LangDE, LangKO, LangES, LangFR}
	for _, k := range keys {
		if _, ok := v092I18nDict[k]; !ok {
			t.Fatalf("missing v092I18nDict key %q", k)
		}
		for _, lang := range langs {
			val := strings.TrimSpace(v092Label(lang, k))
			if val == "" || val == k {
				t.Fatalf("v092Label(%s, %q) = %q, want non-empty localized string", lang, k, val)
			}
		}
	}
}
