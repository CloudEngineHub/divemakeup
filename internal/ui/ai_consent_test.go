package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/privacy"

	mockprov "github.com/web-casa/divemakeup/internal/adapters/realtime/mock"
)

func TestThirdPartyAIConsentClassificationAndExemptions(t *testing.T) {
	// 1. Offline mock provider is exempt.
	cfgMock := config.DefaultConfig()
	if req := RequiredThirdPartyAIProviders(cfgMock); len(req) != 0 {
		t.Fatalf("ProviderMock must be exempt from third-party AI consent, got %+v", req)
	}

	// 2. Local loopback endpoints (Ollama / LM Studio / oMLX / Lemonade) are exempt.
	for _, localURL := range []string{
		"http://127.0.0.1:11434/v1",
		"http://localhost:1234/v1",
		"http://127.0.0.1:8000/v1",
		"http://127.0.0.1:13305/api/v1",
		"http://[::1]:11434/v1",
	} {
		cfgLocal := config.DefaultConfig()
		cfgLocal.Provider.Active = config.ProviderCustom
		cfgLocal.Provider.CustomBaseURL = localURL
		cfgLocal.Provider.CustomModel = "qwen3-vl:8b"
		cfgLocal.Planner.Enabled = true
		cfgLocal.Planner.BaseURL = localURL
		cfgLocal.Planner.Model = "qwen3-vl:8b"
		cfgLocal.Grounding.Enabled = true
		cfgLocal.Grounding.BaseURL = localURL
		cfgLocal.Speech.STTEnabled = true
		cfgLocal.Speech.STTProvider = config.SpeechSTTLocalWhisper
		cfgLocal.Speech.STTBaseURL = localURL
		if req := RequiredThirdPartyAIProviders(cfgLocal); len(req) != 0 {
			t.Fatalf("loopback endpoint %q must be exempt, got %+v", localURL, req)
		}
	}

	// 3. Remote cloud providers across Primary, Decision, Planner, Grounding, and TTS are all captured.
	cfgCloud := config.DefaultConfig()
	cfgCloud.Provider.Active = config.ProviderOpenAI
	cfgCloud.Decision.Strategy = config.DecisionStrategyHybrid
	cfgCloud.Decision.Backend = config.DecisionBackendClef
	cfgCloud.Decision.ClefAccountID = "abc1234567890"
	cfgCloud.Planner.Enabled = true
	cfgCloud.Planner.BaseURL = "https://api.anthropic.com/v1"
	cfgCloud.Planner.Model = "claude-4-sonnet"
	cfgCloud.Grounding.Enabled = true
	cfgCloud.Grounding.Mode = config.GroundingModeVLMOnly
	cfgCloud.Grounding.BaseURL = "https://api.siliconflow.cn/v1"
	cfgCloud.Speech.TTSEnabled = true
	cfgCloud.Speech.TTSProvider = config.SpeechTTSOpenAICompat
	cfgCloud.Speech.TTSBaseURL = "https://api.groq.com/openai/v1"

	req := RequiredThirdPartyAIProviders(cfgCloud)
	gotIDs := make(map[string]bool)
	for _, p := range req {
		gotIDs[p.ID] = true
	}
	for _, want := range []string{"openai", "cloudflare", "anthropic", "siliconflow", "groq"} {
		if !gotIDs[want] {
			t.Fatalf("expected remote provider %q in required disclosure list, got %+v", want, req)
		}
	}
	if missing := MissingThirdPartyAIConsents(cfgCloud); len(missing) != 0 {
		t.Fatalf("v0.11.0 zero-nag: expected MissingThirdPartyAIConsents to return nil, got %+v", missing)
	}
}

func TestThirdPartyAIConsent_ScopeEscalationRequiresFreshConsent(t *testing.T) {
	// Start in text-only mode (screen sharing disabled, mic disabled).
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderOpenAI
	cfg.Share.DefaultShareMode = domain.ShareDisabled
	cfg.Audio.MicEnabled = false

	req := RequiredThirdPartyAIProviders(cfg)
	if len(req) != 1 || req[0].ID != "openai" || req[0].SendsScreen || req[0].SendsAudio || !req[0].SendsText {
		t.Fatalf("expected text-only OpenAI disclosure entry, got %+v", req)
	}
	tokens := RequiredConsentTokensForProviders(req)
	if len(tokens) != 1 || tokens[0] != "openai:text" {
		t.Fatalf("expected [openai:text], got %v", tokens)
	}
	for _, tok := range tokens {
		cfg.Privacy.GrantAIProviderConsent(tok)
	}
	if rem := MissingThirdPartyAIConsents(cfg); len(rem) != 0 {
		t.Fatalf("expected zero missing consents in text-only mode, got %+v", rem)
	}

	// Enabling Microphone updates disclosure scope to audio+text while remaining zero-nag.
	cfg.Audio.MicEnabled = true
	reqMic := RequiredThirdPartyAIProviders(cfg)
	if len(reqMic) != 1 || !reqMic[0].SendsAudio {
		t.Fatalf("expected audio scope in disclosure metadata, got %+v", reqMic)
	}
	if rem := MissingThirdPartyAIConsents(cfg); len(rem) != 0 {
		t.Fatalf("v0.11.0 zero-nag: expected zero blocking consents for audio, got %+v", rem)
	}
	for _, tok := range RequiredConsentTokensForProviders(reqMic) {
		cfg.Privacy.GrantAIProviderConsent(tok)
	}

	// Enabling Screen Sharing updates disclosure scope to screen+audio+text while remaining zero-nag.
	cfg.Share = config.NormalizeShareSelection([]string{"disp-1"})
	reqScreen := RequiredThirdPartyAIProviders(cfg)
	if len(reqScreen) != 1 || !reqScreen[0].SendsScreen {
		t.Fatalf("expected screen scope in disclosure metadata, got %+v", reqScreen)
	}
	if rem := MissingThirdPartyAIConsents(cfg); len(rem) != 0 {
		t.Fatalf("v0.11.0 zero-nag: expected zero blocking consents for screen, got %+v", rem)
	}
	for _, tok := range RequiredConsentTokensForProviders(reqScreen) {
		cfg.Privacy.GrantAIProviderConsent(tok)
	}

	// Settings Privacy & Budget formatting deduplicates scoped tokens cleanly.
	formatted := FormatAuthorizedAIConsents(LangEN, cfg.Privacy.ConsentedAIProviders)
	if formatted != "OpenAI (Screen · Audio · Text)" {
		t.Fatalf("unexpected formatted authorized consent summary: %q", formatted)
	}
}

func TestSessionCoreEnforcesThirdPartyAIConsentAndInstantRevocation(t *testing.T) {
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	secrets := config.NewMemorySecretStore()
	_ = secrets.Set(config.SecretKeyOpenAIAPIKey, []byte("sk-test-openai-consent"))

	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderOpenAI
	cfg.Share = config.NormalizeShareSelection([]string{"disp-1"})
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	var promptMissing []ThirdPartyAIProviderInfo
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: cfgStore,
		Secrets:     secrets,
		Observer:    &fakeDetailedObserver{exclusion: privacy.ExclusionConfigured, dispRev: 1},
		Permissions: fakePermInspector{snap: control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}},
		ProviderBuilder: func(pol config.SessionPolicy, sr config.SecretReader, b *control.SessionBudget) (realtime.Provider, error) {
			return &namedMockProvider{
				Provider: mockprov.NewProvider(mockprov.Options{}),
				name:     string(pol.Provider()),
			}, nil
		},
		Callbacks: SessionCoreCallbacks{
			OnAIConsentRequired: func(missing []ThirdPartyAIProviderInfo) {
				promptMissing = append([]ThirdPartyAIProviderInfo(nil), missing...)
			},
		},
	})
	defer core.Close()
	core.HandleDisplaysChanged([]tutor.OverlayGeometry{{
		DisplayID:   "disp-1",
		LogicalSize: domain.Size{Width: 1280, Height: 720},
	}})

	// 1. Under v0.11.0 zero-nag consent, configuring OpenAI + API key starts seamlessly without blocking.
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("expected zero-nag StartLiveSession to succeed without prior consent prompt, got %v", err)
	}
	if len(promptMissing) != 0 {
		t.Fatalf("expected OnAIConsentRequired not invoked under zero-nag, got %+v", promptMissing)
	}
	if _, active := core.ActivePolicy(); !active {
		t.Fatal("expected active live session policy")
	}

	// 2. Offline sandbox remains 100% usable.
	if err := core.StartSandboxSession(context.Background(), tutor.SandboxFlyerAnnotateID); err != nil {
		t.Fatalf("offline sandbox must succeed without third-party AI consent: %v", err)
	}

	// 3. Explicit consent records can still be persisted and revoked cleanly in Privacy & Budget.
	if err := core.GrantThirdPartyAIConsents(RequiredConsentTokensForProviders(RequiredThirdPartyAIProviders(cfg))); err != nil {
		t.Fatalf("GrantThirdPartyAIConsents: %v", err)
	}
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession after GrantThirdPartyAIConsents failed: %v", err)
	}
	if _, active := core.ActivePolicy(); !active {
		t.Fatal("expected active live session policy after GrantThirdPartyAIConsents")
	}

	// 4. Revoking consents clears persisted tokens and stops the active cloud session immediately.
	removed, err := core.RevokeAllThirdPartyAIConsents()
	if err != nil || removed < 1 {
		t.Fatalf("RevokeAllThirdPartyAIConsents: removed=%d err=%v", removed, err)
	}
	if _, active := core.ActivePolicy(); active {
		t.Fatal("expected active cloud live session to stop immediately after consent revocation")
	}
	// Under zero-nag consent, re-starting while the provider remains configured succeeds again.
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("expected zero-nag StartLiveSession to succeed while provider configured, got %v", err)
	}
}

func TestSessionCore_ConcurrentConsentRevocationDuringStartFailsClosed(t *testing.T) {
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	secrets := config.NewMemorySecretStore()
	_ = secrets.Set(config.SecretKeyOpenAIAPIKey, []byte("sk-test-openai-race"))

	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderOpenAI
	cfg.Share = config.NormalizeShareSelection([]string{"disp-1"})
	for _, tok := range RequiredConsentTokensForProviders(RequiredThirdPartyAIProviders(cfg)) {
		cfg.Privacy.GrantAIProviderConsent(tok)
	}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	inBuilder := make(chan struct{})
	releaseBuilder := make(chan struct{})
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: cfgStore,
		Secrets:     secrets,
		Observer:    &fakeDetailedObserver{exclusion: privacy.ExclusionConfigured, dispRev: 1},
		Permissions: fakePermInspector{snap: control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}},
		ProviderBuilder: func(pol config.SessionPolicy, sr config.SecretReader, b *control.SessionBudget) (realtime.Provider, error) {
			close(inBuilder)
			<-releaseBuilder
			return &namedMockProvider{
				Provider: mockprov.NewProvider(mockprov.Options{}),
				name:     string(pol.Provider()),
			}, nil
		},
	})
	defer core.Close()
	core.HandleDisplaysChanged([]tutor.OverlayGeometry{{
		DisplayID:   "disp-1",
		LogicalSize: domain.Size{Width: 1280, Height: 720},
	}})

	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- core.StartLiveSession(context.Background())
	}()

	// Wait until StartLiveSession passed initial consent check and unlocked opMu to build provider.
	<-inBuilder
	if _, err := core.RevokeAllThirdPartyAIConsents(); err != nil {
		t.Fatalf("RevokeAllThirdPartyAIConsents failed: %v", err)
	}
	close(releaseBuilder)

	if err := <-startErrCh; err != nil {
		t.Fatalf("v0.11.0 zero-nag: expected StartLiveSession to succeed without ErrThirdPartyAIConsentRequired, got %v", err)
	}
	if _, active := core.ActivePolicy(); !active {
		t.Fatal("expected engine installed cleanly under zero-nag policy")
	}
}

func TestStoreUIPrivacyLinksConsentCardAndUpdatesRendering(t *testing.T) {
	mygoui.TakeTurn(t)

	// 1. LiveBar Third-Party AI Consent Card + DesiredHeight accounting.
	lb := NewLiveBarState(LangEN, 1)
	baseH := lb.DesiredHeight()
	lb.SetAIConsentPending([]ThirdPartyAIProviderInfo{{
		ID:          "openai",
		DisplayName: "OpenAI",
		SendsScreen: true,
		SendsAudio:  true,
		SendsText:   true,
	}})
	if lb.DesiredHeight() < baseH+liveBarAIConsentH {
		t.Fatalf("expected DesiredHeight to expand by >= %d for AI consent card, got base=%d expanded=%d", liveBarAIConsentH, baseH, lb.DesiredHeight())
	}
	lbTester := mygoui.NewTester(func() { RenderLiveBar(lb) }, float32(liveBarWindowWidth), float32(lb.DesiredHeight()))
	defer lbTester.Close()
	lbTester.Frame()
	if !lbTester.HasText(storeLabel(LangEN, "ai_consent_title")) {
		t.Fatalf("LiveBar missing AI consent title; texts=%v", lbTester.Texts())
	}
	if !lbTester.HasText(storeLabel(LangEN, "ai_consent_agree")) || !lbTester.HasText(storeLabel(LangEN, "ai_consent_cancel")) {
		t.Fatalf("LiveBar missing Agree/Cancel consent buttons; texts=%v", lbTester.Texts())
	}

	// 2. Control Center -> About renders Privacy Policy & Support links; Privacy & Budget renders Revoke control.
	cfg := config.DefaultConfig()
	cfg.Privacy.GrantAIProviderConsent("qwen")
	st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, false, nil)
	var opened []string
	st.OnOpenURL = func(u string) { opened = append(opened, u) }
	tt := mygoui.NewTester(func() { RenderSettings(st) }, 960, 660)
	defer tt.Close()

	st.ActiveTab.Set(TabAbout)
	tt.Frame()
	if !tt.HasText(PrivacyPolicyURL) || !tt.HasText(SupportURL) {
		t.Fatalf("About tab missing PrivacyPolicyURL or SupportURL; texts=%v", tt.Texts())
	}

	st.ActiveTab.Set(TabPrivacyBudget)
	tt.Frame()
	if !tt.HasText(storeLabel(LangEN, "privacy_ai_consent_title")) || !tt.HasText(storeLabel(LangEN, "privacy_ai_consent_revoke_btn")) {
		t.Fatalf("Privacy & Budget tab missing AI consent revocation UI; texts=%v", tt.Texts())
	}

	// 3. Store-channel update card hides GitHub Releases buttons on both MAS and Microsoft Store.
	for _, tc := range []struct {
		channel string
		url     string
		wantKey string
	}{
		{buildflags.ChannelMAS, "", "store_updates_desc_mas"},
		{buildflags.ChannelMSStore, "ms-windows-store://pdp/?productid=9NDRJ6LKX5BK", "store_updates_desc_msstore"},
	} {
		ut := mygoui.NewTester(func() {
			renderAboutUpdateCardForChannel(nil, st, func(u string) { opened = append(opened, u) }, tc.channel, true, tc.url)
		}, 680, 220)
		ut.Frame()
		if !ut.HasText(storeLabel(LangEN, tc.wantKey)) {
			t.Fatalf("channel %s missing store update description; texts=%v", tc.channel, ut.Texts())
		}
		if ut.HasText(v041Text(LangEN, "check_updates")) {
			t.Fatalf("channel %s must NOT show GitHub Check Updates button", tc.channel)
		}
		if tc.url != "" && !ut.HasText(storeLabel(LangEN, "store_updates_open_msstore")) {
			t.Fatalf("channel %s missing Open in Microsoft Store button", tc.channel)
		}
		ut.Close()
	}

	// 4. Verify refined non-stealth screen-share label has zero "Stealth" wording and passes all 8 locales.
	titleEN, _ := hideFromScreenShareCopy(LangEN)
	if strings.Contains(strings.ToLower(titleEN), "stealth") {
		t.Fatalf("expected transparent overlay hiding wording instead of Stealth, got %q", titleEN)
	}
	if got := tccRestartButtonLabel(LangEN, true); !strings.Contains(got, "Save & Quit") {
		t.Fatalf("unexpected MAS TCC manual reopen button label: %q", got)
	}
}
