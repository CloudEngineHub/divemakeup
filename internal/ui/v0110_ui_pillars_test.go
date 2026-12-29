package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	mygoui "github.com/egoist/mygo/ui"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

type recordingSystemAudioMic struct {
	mu     sync.Mutex
	values []bool
}

func (m *recordingSystemAudioMic) Start(string, uint64) error                 { return nil }
func (m *recordingSystemAudioMic) StopAndCommit() ([]tutor.AudioFrame, error) { return nil, nil }
func (m *recordingSystemAudioMic) Abort()                                     {}
func (m *recordingSystemAudioMic) Close() error                               { return nil }
func (m *recordingSystemAudioMic) SetIncludeSystemAudio(enabled bool) {
	m.mu.Lock()
	m.values = append(m.values, enabled)
	m.mu.Unlock()
}
func (m *recordingSystemAudioMic) snapshot() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]bool(nil), m.values...)
}

func TestV0110_YieldingStageCopyAll8Locales(t *testing.T) {
	wants := map[Language]string{
		LangEN:   "Yielding to your input…",
		LangZH:   "礼让等待中…",
		LangZHTW: "禮讓等待中…",
		LangJA:   "操作を譲って待機中…",
		LangDE:   "Pausiert für Ihre Eingabe…",
		LangKO:   "입력 대기 중…",
		LangES:   "Esperando tu entrada…",
		LangFR:   "En pause pour votre saisie…",
	}
	for lang, want := range wants {
		got := formatExecTaskStage(lang, uiclient.ExecTaskStatus{State: "running", Stage: "yielding"})
		if got != want {
			t.Errorf("formatExecTaskStage(%s, yielding) = %q, want %q", lang, got, want)
		}
	}
}

func TestV0110_SystemAudioToggleUIAndPersistence(t *testing.T) {
	wants := map[Language]string{
		LangEN:   "Listen to computer audio",
		LangZH:   "同时听电脑声音",
		LangZHTW: "同時聽電腦聲音",
		LangJA:   "PCの音声も聴く",
		LangDE:   "Systemaudio mithören",
		LangKO:   "컴퓨터 소리도 듣기",
		LangES:   "Escuchar audio del equipo",
		LangFR:   "Écouter l’audio système",
	}
	for lang, want := range wants {
		if got := v092Label(lang, "system_audio_label"); got != want {
			t.Errorf("system_audio_label[%s] = %q, want %q", lang, got, want)
		}
	}

	mygoui.TakeTurn(t)
	// QuickSettings Voice page height & toggle visibility.
	qs := NewQuickSettingsState(LangZH)
	qs.Page.Set(QSVoice)
	qsT := mygoui.NewTester(func() { renderQSVoice(qs, RadiusSpec{Card: 12, Button: 8, Input: 8}) }, float32(QuickSettingsDrawerWidth), 400)
	qsT.Frame()
	hasQS := qsT.HasText("同时听电脑声音")
	qsT.Close()
	if buildflags.IsStoreBuild() {
		if hasQS {
			t.Fatal("Store build MUST hide system audio toggle in QuickSettings")
		}
		if got := QuickSettingsDesiredHeightWithConfirm(QSVoice, true, false, false, false); got != 310 {
			t.Fatalf("Store QSVoice height = %d, want 310", got)
		}
	} else {
		if !hasQS {
			t.Fatal("Direct build MUST render system audio toggle in QuickSettings")
		}
		if got := QuickSettingsDesiredHeightWithConfirm(QSVoice, false, false, false, false); got != 344 {
			t.Fatalf("Direct QSVoice height = %d, want 344", got)
		}
	}

	// Control Center Voice tab visibility & ApplyToConfig persistence.
	cfg := config.DefaultConfig()
	cfg.Audio.SystemAudioEnabled = true
	st := NewSettingsState(mygoui.NewSignal(LangZH), cfg, false, nil)
	st.ActiveTab.Set(TabVoice)
	stT := mygoui.NewTester(func() { RenderSettings(st) }, 960, 680)
	stT.Frame()
	hasCC := stT.HasText("同时听电脑声音")
	stT.Close()
	if buildflags.IsStoreBuild() && hasCC {
		t.Fatal("Store build MUST hide system audio toggle in Control Center")
	}
	if !buildflags.IsStoreBuild() && !hasCC {
		t.Fatal("Direct build MUST render system audio toggle in Control Center")
	}

	st.SystemAudioEnabled.Set(true)
	applied, err := st.BuildConfig()
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	if buildflags.IsStoreBuild() {
		if applied.Audio.SystemAudioEnabled {
			t.Fatal("Store build BuildConfig must force SystemAudioEnabled=false")
		}
	} else if !applied.Audio.SystemAudioEnabled {
		t.Fatal("Direct build BuildConfig must persist SystemAudioEnabled=true")
	}

	// SessionCore wires SetIncludeSystemAudio on init, ApplyEphemeralConfig, SaveConfig, and SaveConfigPatch.
	dir := t.TempDir()
	store, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	recMic := &recordingSystemAudioMic{}
	core := NewSessionCore(SessionCoreOptions{ConfigStore: store, Mic: recMic})
	defer core.Close()

	if _, err := core.SaveConfigPatch(func(c *config.Config) {
		c.Audio.SystemAudioEnabled = true
	}); err != nil {
		t.Fatalf("SaveConfigPatch: %v", err)
	}
	eph := core.Config()
	eph.Audio.SystemAudioEnabled = false
	if err := core.ApplyEphemeralConfig(eph); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}
	vals := recMic.snapshot()
	if len(vals) < 3 {
		t.Fatalf("expected >= 3 SetIncludeSystemAudio calls (init, patch, ephemeral), got %v", vals)
	}
	if buildflags.IsStoreBuild() {
		for _, v := range vals {
			if v {
				t.Fatalf("Store build must never pass true to SetIncludeSystemAudio, got %v", vals)
			}
		}
	} else if vals[0] != false || vals[1] != true || vals[2] != false {
		t.Fatalf("unexpected SetIncludeSystemAudio sequence: %v, want [false true false]", vals)
	}
}

func TestV0110_CLIBridgeAINotConnectedAndReadOnlyQAFallback(t *testing.T) {
	if buildflags.IsStoreBuild() {
		cfg := config.DefaultConfig()
		cfg.Planner.CLIBridge = config.CLIBridgeCodex
		if hasActiveDirectCLIBridge(cfg) {
			t.Fatal("Store build must never enable direct CLI bridge")
		}
		return
	}

	dir := t.TempDir()
	store, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: store,
		Observer:    &fakeDetailedObserver{},
		Permissions: fakeGrantedPerms{},
	})
	defer core.Close()
	disp := NewUIDispatcher()
	defer disp.Close()
	app := &DesktopApp{
		Core:       core,
		LiveBar:    NewLiveBarState(LangEN, 1),
		QuickInput: NewQuickInputState(LangEN),
		Dispatcher: disp,
	}

	// Tier-1 CLI bridge unlocks aiNotConnected() in read-only mode even with ProviderMock.
	cfg := core.Config()
	cfg.Provider.Active = config.ProviderMock
	cfg.Planner.CLIBridge = config.CLIBridgeCodex
	if err := core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}
	app.setExecMode(false, "")
	if app.aiNotConnected() {
		t.Fatal("Direct Tier-1 CLI bridge must return aiNotConnected()==false even with ProviderMock and read-only mode")
	}

	// Tier-2 CLI bridge requires explicit CLIBridgeTier2OptIn (config.Validate enforces this too;
	// also verify aiNotConnected() defense-in-depth on unvalidated in-memory state).
	cfg.Planner.CLIBridge = config.CLIBridgeKimi
	cfg.Planner.CLIBridgeTier2OptIn = false
	core.opMu.Lock()
	core.cfg = cfg.Clone()
	core.opMu.Unlock()
	if !app.aiNotConnected() {
		t.Fatal("Tier-2 CLI bridge without opt-in must still report aiNotConnected()==true")
	}
	cfg.Planner.CLIBridgeTier2OptIn = true
	if err := core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(kimi on): %v", err)
	}
	if app.aiNotConnected() {
		t.Fatal("Tier-2 CLI bridge with opt-in must report aiNotConnected()==false")
	}

	// runReadOnlyVisionQAWithCLIFallback converts clean JPEG to bounded PNG with SHA-256 + PrivacyCertified=true.
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 220, A: 255})
		}
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	var gotReq uiclient.CLIBridgeTurnRequest
	app.cliBridgeTurnOverride = func(_ context.Context, req uiclient.CLIBridgeTurnRequest) (uiclient.CLIBridgeTurnResponse, error) {
		gotReq = req
		return uiclient.CLIBridgeTurnResponse{
			SupportedOnBuild: true,
			ReplyText:        "<think>check</think>That is the Export button.",
		}, nil
	}
	ans, err := app.runReadOnlyVisionQAWithCLIFallback(context.Background(), cfg, core.secrets, jpgBuf.Bytes(), "What is that button?", LangEN)
	if err != nil {
		t.Fatalf("runReadOnlyVisionQAWithCLIFallback: %v", err)
	}
	if ans != "That is the Export button." {
		t.Fatalf("unexpected CLI bridge QA reply: %q", ans)
	}
	if !gotReq.PrivacyCertified || len(gotReq.ImagePNG) == 0 {
		t.Fatalf("expected privacy-certified PNG attachment, got len=%d certified=%v", len(gotReq.ImagePNG), gotReq.PrivacyCertified)
	}
	if _, err := png.Decode(bytes.NewReader(gotReq.ImagePNG)); err != nil {
		t.Fatalf("attached ImagePNG is not valid PNG: %v", err)
	}
	sum := sha256.Sum256(gotReq.ImagePNG)
	if gotReq.ImageSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("ImageSHA256 mismatch: got %q", gotReq.ImageSHA256)
	}

	// Corrupt JPEG falls back cleanly to text-only CLI bridge turn (no invalid attachment).
	gotReq = uiclient.CLIBridgeTurnRequest{}
	ans, err = app.runReadOnlyVisionQAWithCLIFallback(context.Background(), cfg, core.secrets, []byte("not-a-jpeg"), "Explain this", LangEN)
	if err != nil {
		t.Fatalf("text fallback failed: %v", err)
	}
	if ans != "That is the Export button." || len(gotReq.ImagePNG) != 0 || gotReq.PrivacyCertified {
		t.Fatalf("expected text-only fallback without ImagePNG, got ans=%q len=%d certified=%v", ans, len(gotReq.ImagePNG), gotReq.PrivacyCertified)
	}

	// submitActivePromptWithOrigin routes read-only ProviderMock + Direct CLI bridge to CLI bridge turn.
	gotReq = uiclient.CLIBridgeTurnRequest{}
	turnID, err := app.submitActivePromptWithOrigin(context.Background(), "Summarize screen", "Summarize screen")
	if err != nil || turnID != "cli-bridge-ro" {
		t.Fatalf("submitActivePromptWithOrigin CLI bridge = (%q, %v), want (cli-bridge-ro, nil)", turnID, err)
	}
	if !strings.Contains(gotReq.Prompt, "Summarize screen") {
		t.Fatalf("expected prompt forwarded to CLI bridge, got %q", gotReq.Prompt)
	}

	// Verify 8-locale cli_bridge_desc documents both Desktop Operation and Screen Q&A + SafetyBroker.
	for _, lang := range []Language{LangZH, LangZHTW, LangEN, LangJA, LangDE, LangKO, LangES, LangFR} {
		desc := v050Label(lang, "cli_bridge_desc")
		if !strings.Contains(desc, "SafetyBroker") && !strings.Contains(desc, "安全代理") {
			t.Errorf("cli_bridge_desc[%s] missing SafetyBroker reference: %q", lang, desc)
		}
	}
}

type fakeUILiveStream struct {
	closed *atomic.Bool
}

func (f *fakeUILiveStream) Format() audiocapture.Format { return audiocapture.PresetSpeech }
func (f *fakeUILiveStream) Read(dst []float32) (int, error) {
	if f.closed.Load() {
		return 0, io.EOF
	}
	time.Sleep(5 * time.Millisecond)
	n := min(len(dst), 160)
	for i := 0; i < n; i++ {
		dst[i] = 0.2
	}
	return n, nil
}
func (f *fakeUILiveStream) Close() error {
	f.closed.Store(true)
	return nil
}

func TestV0110_Shard2_UIFixes(t *testing.T) {
	// [P2-5] Version badge matches AppVersion.
	if defaultQuickSettingsVer != "v0.11.1" {
		t.Fatalf("defaultQuickSettingsVer = %q, want v0.11.1", defaultQuickSettingsVer)
	}

	// [P2-6] CloudConsentActive / summary derives from RequiredThirdPartyAIProviders(cfg),
	// not empty Privacy.ConsentedAIProviders, and static copy is accurate across 8 locales.
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderOpenAI
	cfg.Privacy.ConsentedAIProviders = nil
	req := RequiredThirdPartyAIProviders(cfg)
	if len(req) == 0 {
		t.Fatal("expected RequiredThirdPartyAIProviders to report OpenAI with empty ConsentedAIProviders")
	}
	if sum := formatQuickSettingsCloudSummary(LangEN, req); !strings.Contains(sum, "OpenAI") {
		t.Fatalf("formatQuickSettingsCloudSummary = %q, want OpenAI disclosure", sum)
	}
	mockCfg := config.DefaultConfig()
	mockCfg.Provider.Active = config.ProviderMock
	mockCfg.Privacy.ConsentedAIProviders = nil
	if got := RequiredThirdPartyAIProviders(mockCfg); len(got) != 0 {
		t.Fatalf("expected offline ProviderMock to require 0 third-party providers, got %+v", got)
	}
	for _, lang := range []Language{LangZH, LangZHTW, LangEN, LangJA, LangDE, LangKO, LangES, LangFR} {
		v := v070For(lang)
		if strings.TrimSpace(v.QSSafetyConsentOff) == "" {
			t.Errorf("empty QSSafetyConsentOff for %s", lang)
		}
		if deg := v092Label(lang, "system_audio_degraded"); deg == "" || deg == "system_audio_degraded" {
			t.Errorf("missing system_audio_degraded label for %s", lang)
		}
	}

	// [P1-3] Live SetIncludeSystemAudio(false) propagates while curSessionID != "" without closing capturer.
	var sysClosed, micClosed atomic.Bool
	backend := audiocapture.NewFakeBackend(
		[]audiocapture.Device{{ID: "mic-1", Name: "Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true}},
		func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.SystemAudio {
				return &fakeUILiveStream{closed: &sysClosed}, nil
			}
			return &fakeUILiveStream{closed: &micClosed}, nil
		},
	)
	mc, err := mygoadapter.NewMicCapturer(mygoadapter.MicOptions{
		SampleRate:         mygoadapter.DefaultMicSampleRate,
		FrameDuration:      20 * time.Millisecond,
		IncludeSystemAudio: true,
		Backend:            backend,
	})
	if err != nil {
		t.Fatalf("NewMicCapturer: %v", err)
	}
	defer mc.Close()
	if err := mc.Start(1); err != nil {
		t.Fatalf("mc.Start: %v", err)
	}
	adapter := newMyGoMicAdapter(nil)
	adapter.capturer = mc
	adapter.curSessionID = "sess-live-1"
	adapter.desiredIncludeSystemAudio = !buildflags.IsStoreBuild()
	adapter.activeIncludeSystemAudio = !buildflags.IsStoreBuild()
	adapter.SetIncludeSystemAudio(false)
	adapter.mu.Lock()
	stillOpen := adapter.capturer == mc
	gotActive := adapter.activeIncludeSystemAudio
	gotDesired := adapter.desiredIncludeSystemAudio
	adapter.mu.Unlock()
	if !stillOpen {
		t.Fatal("live SetIncludeSystemAudio(false) must propagate without closing active capturer")
	}
	if gotActive || gotDesired {
		t.Fatalf("expected active=%v desired=%v to both be false after live disable", gotActive, gotDesired)
	}
	if !buildflags.IsStoreBuild() && !sysClosed.Load() {
		t.Fatal("expected Direct build live SetIncludeSystemAudio(false) to close active system loopback stream")
	}
	if micClosed.Load() {
		t.Fatal("live SetIncludeSystemAudio(false) must not close active microphone stream")
	}

	// [P2-2] runReadOnlyCLIBridgePrompt must NOT swallow ErrExclusionFailed or capture errors.
	dir := t.TempDir()
	store, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	obs := &fakeDetailedObserver{capErr: privacy.ErrExclusionFailed}
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: store,
		Observer:    obs,
		Permissions: fakeGrantedPerms{},
	})
	defer core.Close()
	disp := NewUIDispatcher()
	defer disp.Close()
	app := &DesktopApp{
		Core:       core,
		LiveBar:    NewLiveBarState(LangEN, 1),
		QuickInput: NewQuickInputState(LangEN),
		Dispatcher: disp,
	}
	var bridgeCalled atomic.Bool
	app.cliBridgeTurnOverride = func(_ context.Context, _ uiclient.CLIBridgeTurnRequest) (uiclient.CLIBridgeTurnResponse, error) {
		bridgeCalled.Store(true)
		return uiclient.CLIBridgeTurnResponse{SupportedOnBuild: true, ReplyText: "should not run"}, nil
	}
	cliCfg := config.DefaultConfig()
	cliCfg.Provider.Active = config.ProviderMock
	cliCfg.Planner.CLIBridge = config.CLIBridgeCodex
	if _, err := app.runReadOnlyCLIBridgePrompt(context.Background(), cliCfg, nil, "What is on screen?"); err != nil {
		t.Fatalf("ErrExclusionFailed branch returned unexpected error: %v", err)
	}
	if bridgeCalled.Load() {
		t.Fatal("ErrExclusionFailed must fail closed and never invoke CLI bridge")
	}

	capBoom := errors.New("display capture crashed")
	obs.capErr = capBoom
	if _, err := app.runReadOnlyCLIBridgePrompt(context.Background(), cliCfg, nil, "What is on screen?"); !errors.Is(err, capBoom) {
		t.Fatalf("capture error = %v, want %v", err, capBoom)
	}
	if bridgeCalled.Load() {
		t.Fatal("capture error must not silently fall back to text-only CLI bridge")
	}
}

func TestV0110_QuickSettingsTopBarPlaceholderNoClip8Locales(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled in store build")
	}
	for _, lang := range []Language{LangZH, LangZHTW, LangEN, LangJA, LangDE, LangKO, LangES, LangFR} {
		t.Run(string(lang), func(t *testing.T) {
			mygoui.TakeTurn(t)
			qi := NewQuickInputState(lang)
			qi.LauncherConnected.Set(true)
			qi.ExecMode.Set(true)
			qi.ApprovalTier.Set(string(config.ApprovalPolicyFullAuto))
			qi.ShowTaskPanelFooter.Set(true)
			qi.OnCircleAsk = func() {}
			qi.QuickSettings.LauncherConnected.Set(true)
			qi.QuickSettings.ExecMode.Set(true)
			qi.QuickSettings.ApprovalTier.Set(string(config.ApprovalPolicyFullAuto))

			qi.Mode.Set(IslandModePrompt)
			wPrompt, _ := qi.DesiredSize()
			qi.Mode.Set(IslandModeSettings)
			qi.QuickSettings.Page.Set(QSVoice)
			wSettings, hSettings := qi.DesiredSize()
			if wPrompt != 528 || wSettings != 528 {
				t.Fatalf("lang=%s expected steady 528px width across Prompt/Settings, got prompt=%d settings=%d", lang, wPrompt, wSettings)
			}

			ttSet := mygoui.NewTester(func() { RenderQuickInput(qi) }, float32(wSettings), float32(hSettings))
			ttSet.Frame()
			ph := v078For(lang).QuickInputExecPlaceholder
			phRect, ok := ttSet.Find(ph)
			if !ok {
				t.Fatalf("lang=%s missing placeholder %q in QSVoice top bar; access=%+v", lang, ph, ttSet.AccessAll())
			}
			if phRect.W < 240 {
				t.Fatalf("lang=%s QSVoice top-bar input width=%.1f, want >= 240 (placeholder=%q)", lang, phRect.W, ph)
			}
			fullAutoBadge := v078For(lang).ModeBadgeFullAuto
			if ttSet.HasText(fullAutoBadge) {
				t.Fatalf("lang=%s top bar must NOT duplicate safety badge %q in IslandModeSettings", lang, fullAutoBadge)
			}
			ttSet.Close()

			qi.ShowTaskPanelFooter.Set(false)
			qi.Mode.Set(IslandModePrompt)
			wBadge, hBadge := qi.DesiredSize()
			if wBadge != 528 {
				t.Fatalf("lang=%s expected 528px width in IslandModePrompt with top-bar badge, got %d", lang, wBadge)
			}
			ttPrompt := mygoui.NewTester(func() { RenderQuickInput(qi) }, float32(wBadge), float32(hBadge))
			defer ttPrompt.Close()
			ttPrompt.Frame()
			if !ttPrompt.HasText(fullAutoBadge) {
				t.Fatalf("lang=%s expected safety badge %q when ShowTaskPanelFooter=false", lang, fullAutoBadge)
			}
			promptRect, ok := ttPrompt.Find(ph)
			if !ok {
				t.Fatalf("lang=%s missing placeholder %q in IslandModePrompt; access=%+v", lang, ph, ttPrompt.AccessAll())
			}
			if promptRect.W < 180 {
				t.Fatalf("lang=%s IslandModePrompt input width=%.1f, want >= 180 (placeholder=%q)", lang, promptRect.W, ph)
			}
		})
	}
}

func TestV0110_LiveBarGuidanceBannerYieldsToControlCenterAndOnboarding(t *testing.T) {
	app := NewDesktopAppWithOptions(DesktopAppOptions{
		Lang:      LangZH,
		SmokeExit: true,
	})
	defer app.Close()

	var lbCtx *mygoui.Context
	ttLB := mygoui.NewTester(func() {
		lbCtx = mygoui.Current()
		RenderLiveBar(app.LiveBar)
	}, 360, 120)
	defer ttLB.Close()
	ttLB.Frame()
	app.Dispatcher.RegisterContext(WindowRoleLiveBar, lbCtx)
	defer app.Dispatcher.UnregisterContext(WindowRoleLiveBar)

	pump := func() {
		ttLB.Frame()
	}

	// 1. Guidance issue clears on dismissLiveBarGuidanceIssue.
	customIss := control.NewLocalizedIssue(control.IssueCustomHTTPTextOnly, time.Now())
	app.LiveBar.SetIssue(&customIss)
	app.dismissLiveBarGuidanceIssue()
	pump()
	if got := app.LiveBar.ActiveIssue.Get(); got != nil {
		t.Fatalf("expected IssueCustomHTTPTextOnly cleared, got %+v", got)
	}

	// 2. Safety/privacy/budget/display-disconnect issues MUST remain visible.
	for _, code := range []control.IssueCode{
		control.IssueSensitiveWindowPaused,
		control.IssueSelfPollutionDetected,
		control.IssueExclusionDegraded,
		control.IssueBudgetHardLimitReached,
		control.IssueNoAuthorizedDisplay,
	} {
		iss := control.NewIssue(code)
		app.LiveBar.SetIssue(&iss)
		app.dismissLiveBarGuidanceIssue()
		pump()
		if got := app.LiveBar.ActiveIssue.Get(); got == nil || got.Code != code {
			t.Fatalf("safety/privacy issue %s must NOT be dismissed, got %+v", code, got)
		}
	}
	app.LiveBar.SetIssue(nil)

	// 3. Emitting guidance issues while Control Center or Onboarding is visible suppresses LiveBar popup,
	//    while safety/exclusion/display-disconnect alerts still surface immediately.
	for _, flag := range []*atomic.Bool{&app.settingsVisible, &app.onboardingVisible} {
		flag.Store(true)
		app.Core.emitIssue(control.NewLocalizedIssue(control.IssueCustomHTTPTextOnly, time.Now()))
		pump()
		if got := app.LiveBar.ActiveIssue.Get(); got != nil {
			t.Fatalf("expected IssueCustomHTTPTextOnly suppressed while secondary window open, got %+v", got)
		}
		for _, mustShow := range []control.IssueCode{
			control.IssueExclusionDegraded,
			control.IssueNoAuthorizedDisplay,
		} {
			app.Core.emitIssue(control.NewIssue(mustShow))
			pump()
			if got := app.LiveBar.ActiveIssue.Get(); got == nil || got.Code != mustShow {
				t.Fatalf("expected %s to remain visible while secondary window open, got %+v", mustShow, got)
			}
			app.LiveBar.SetIssue(nil)
		}
		flag.Store(false)
	}
}

func TestV0110_CLIBridgeReadOnlyTurnRetriesTextOnlyOnUnsupportedVision(t *testing.T) {
	if buildflags.IsStoreBuild() {
		t.Skip("CLI bridge disabled in store build")
	}

	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 60, G: 140, B: 220, A: 255})
		}
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderMock
	cfg.Planner.CLIBridge = config.CLIBridgeCodex

	for _, tc := range []struct {
		name      string
		firstResp uiclient.CLIBridgeTurnResponse
		firstErr  error
	}{
		{
			name:     "via_error",
			firstErr: errors.New("cli-bridge: selected CLI bridge does not advertise image/vision support: opencode"),
		},
		{
			name:      "via_error_text",
			firstResp: uiclient.CLIBridgeTurnResponse{ErrorText: "cli-bridge: selected CLI bridge does not advertise image/vision support: gemini"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &DesktopApp{}
			var calls []uiclient.CLIBridgeTurnRequest
			app.cliBridgeTurnOverride = func(_ context.Context, req uiclient.CLIBridgeTurnRequest) (uiclient.CLIBridgeTurnResponse, error) {
				calls = append(calls, req)
				if len(calls) == 1 {
					return tc.firstResp, tc.firstErr
				}
				return uiclient.CLIBridgeTurnResponse{
					SupportedOnBuild: true,
					ReplyText:        "Text-only answer succeeded.",
				}, nil
			}
			ans, err := app.runCLIBridgeReadOnlyTurn(context.Background(), cfg, jpgBuf.Bytes(), "What is on screen?", LangEN)
			if err != nil {
				t.Fatalf("runCLIBridgeReadOnlyTurn: %v", err)
			}
			if ans != "Text-only answer succeeded." {
				t.Fatalf("unexpected reply: %q", ans)
			}
			if len(calls) != 2 {
				t.Fatalf("expected 2 calls (image then text-only retry), got %d", len(calls))
			}
			if len(calls[0].ImagePNG) == 0 || !calls[0].PrivacyCertified || calls[0].ImageSHA256 == "" {
				t.Fatalf("first call must carry certified PNG, got len=%d sha=%q cert=%v", len(calls[0].ImagePNG), calls[0].ImageSHA256, calls[0].PrivacyCertified)
			}
			if len(calls[1].ImagePNG) != 0 || calls[1].ImageSHA256 != "" || calls[1].PrivacyCertified {
				t.Fatalf("retry must strip image attachment, got len=%d sha=%q cert=%v", len(calls[1].ImagePNG), calls[1].ImageSHA256, calls[1].PrivacyCertified)
			}
			const wantNote = "Screenshot omitted: configured CLI bridge does not support image attachments.\n"
			if !strings.Contains(calls[1].Prompt, wantNote) {
				t.Fatalf("retry prompt missing omission notice: %q", calls[1].Prompt)
			}
		})
	}
}

func TestV0110_ControlCenterPrivacyEmptyConsentsSummary(t *testing.T) {
	// 1. Remote provider configured with empty ConsentedAIProviders shows formatted cloud summary.
	t.Run("remote_provider_configured", func(t *testing.T) {
		mygoui.TakeTurn(t)
		cfg := config.DefaultConfig()
		cfg.Provider.Active = config.ProviderOpenAI
		cfg.Privacy.ConsentedAIProviders = nil
		wantSummary := formatQuickSettingsCloudSummary(LangEN, RequiredThirdPartyAIProviders(cfg))
		if wantSummary == "" || !strings.Contains(wantSummary, "OpenAI") {
			t.Fatalf("unexpected expected summary: %q", wantSummary)
		}
		st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, false, nil)
		st.ActiveTab.Set(TabPrivacyBudget)
		tt := mygoui.NewTester(func() { RenderSettings(st) }, 960, 680)
		defer tt.Close()
		tt.Frame()
		if !tt.HasText(wantSummary) {
			t.Fatalf("Privacy tab missing remote provider summary %q; texts=%v", wantSummary, tt.Texts())
		}
		if tt.HasText(storeLabel(LangEN, "privacy_ai_consent_none")) {
			t.Fatalf("Privacy tab must not show privacy_ai_consent_none when remote provider is configured")
		}
	})

	// 2. Offline/no remote providers configured with empty ConsentedAIProviders shows privacy_ai_consent_none.
	t.Run("no_remote_provider", func(t *testing.T) {
		mygoui.TakeTurn(t)
		cfg := config.DefaultConfig()
		cfg.Provider.Active = config.ProviderMock
		cfg.Privacy.ConsentedAIProviders = nil
		st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, false, nil)
		st.ActiveTab.Set(TabPrivacyBudget)
		tt := mygoui.NewTester(func() { RenderSettings(st) }, 960, 680)
		defer tt.Close()
		tt.Frame()
		wantNone := storeLabel(LangEN, "privacy_ai_consent_none")
		if !tt.HasText(wantNone) {
			t.Fatalf("Privacy tab missing %q when no remote providers are configured; texts=%v", wantNone, tt.Texts())
		}
	})
}
