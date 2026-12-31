package ui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func newV0102TestApp(t *testing.T, stub execTaskClient, prov realtime.Provider) (*DesktopApp, *UIDispatcher) {
	t.Helper()
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderMock
	cfg.Planner.Enabled = true
	cfg.Planner.BaseURL = "http://127.0.0.1:11434/v1"
	cfg.Planner.Model = "qwen2.5-vl"
	cfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	cfg.Share.AuthorizedDisplayIDs = []string{"disp-main"}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("cfgStore.Save: %v", err)
	}
	epochs := domain.NewEpochController()
	ovMgr := NewOverlayManager(1, false)
	t.Cleanup(ovMgr.Close)
	ovStore, err := ovMgr.BindDisplay("disp-main", domain.Size{Width: 1280, Height: 720}, domain.Point{}, 1)
	if err != nil {
		t.Fatalf("BindDisplay: %v", err)
	}
	var pb ProviderBuilder
	if prov != nil {
		pb = func(config.SessionPolicy, config.SecretReader, *control.SessionBudget) (realtime.Provider, error) {
			return prov, nil
		}
	}
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore:     cfgStore,
		Secrets:         newFakeSecretStore(),
		Observer:        &fakeDetailedObserver{exclusion: privacy.ExclusionVerified, dispRev: 1},
		Epochs:          epochs,
		OverlayManager:  ovMgr,
		Permissions:     fakePermInspector{snap: control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}},
		ProviderBuilder: pb,
	})
	core.HandleDisplaysChanged([]tutor.OverlayGeometry{
		{DisplayID: "disp-main", LogicalSize: domain.Size{Width: 1280, Height: 720}},
	})
	disp := NewUIDispatcher()
	langSig := mygoui.NewSignal(LangZH)
	lb := NewCompactLiveBarStateWithLang(langSig, 1)
	qi := NewQuickInputStateWithLang(langSig)
	st := NewSettingsState(langSig, cfg, false, nil)
	specObs := &SpeculativeObsCache{}
	core.SetSpeculativeObsCache(specObs)
	app := &DesktopApp{
		Core:                   core,
		Dispatcher:             disp,
		LiveBar:                lb,
		QuickInput:             qi,
		Settings:               st,
		CircleAsk:              NewCircleAskState(langSig),
		OverlayManager:         ovMgr,
		Overlay:                ovStore,
		Logger:                 slog.New(&capturingLogHandler{}),
		Epochs:                 epochs,
		parallelQA:             &ParallelQAController{},
		specObsCache:           specObs,
		specModelCache:         &SpeculativeModelCache{},
		primaryDisplayID:       "disp-main",
		execTaskClientOverride: stub,
		execVoiceSettleDelay:   35 * time.Millisecond,
		done:                   make(chan struct{}),
		closeDone:              make(chan struct{}),
	}
	close(app.closeDone)
	app.lastLang.Store(LangZH)
	t.Cleanup(app.Close)
	return app, disp
}

func makeV0102TestJPEG(t *testing.T, w, h int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeV0102SampleRedInk() domain.RedInkAnnotation {
	strokes := [][]domain.Point{
		{
			{X: 200, Y: 200},
			{X: 400, Y: 200},
			{X: 400, Y: 400},
			{X: 200, Y: 400},
			{X: 200, Y: 200},
		},
	}
	return domain.RedInkAnnotation{
		DisplayID:     "disp-main",
		NormalizedROI: domain.ComputeRedInkROI(strokes, 16),
		Strokes:       strokes,
	}
}

type v0102CaptureTurnProvider struct {
	mu      sync.Mutex
	events  chan realtime.Event
	closed  bool
	lastIn  realtime.TurnInput
	submits int
}

func (p *v0102CaptureTurnProvider) Name() string { return "custom" }
func (p *v0102CaptureTurnProvider) Capabilities() realtime.ProviderCapabilities {
	return realtime.ProviderCapabilities{
		SupportsTextTurn:          true,
		SupportsOnDemandTurnImage: true,
		UserTranscriptCap:         realtime.UserTranscriptStreamingPartial,
	}
}
func (p *v0102CaptureTurnProvider) Connect(context.Context, config.SessionPolicy) error {
	p.mu.Lock()
	p.events = make(chan realtime.Event, 16)
	p.closed = false
	p.mu.Unlock()
	return nil
}
func (p *v0102CaptureTurnProvider) SubmitTurn(_ context.Context, in realtime.TurnInput) error {
	p.mu.Lock()
	cp := in
	if in.Observation != nil {
		obs := cloneObservationSnapshot(*in.Observation)
		cp.Observation = &obs
	}
	p.lastIn = cp
	p.submits++
	ch := p.events
	closed := p.closed
	p.mu.Unlock()
	if ch != nil && !closed {
		ch <- realtime.Event{Kind: realtime.EventTranscriptDone, SessionID: in.SessionID, Epoch: in.Epoch, TurnID: in.TurnID, Text: "ok"}
		ch <- realtime.Event{Kind: realtime.EventTurnComplete, SessionID: in.SessionID, Epoch: in.Epoch, TurnID: in.TurnID}
	}
	return nil
}
func (p *v0102CaptureTurnProvider) CancelTurn(context.Context, uint64, uint64) error { return nil }
func (p *v0102CaptureTurnProvider) Events() <-chan realtime.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.events
}
func (p *v0102CaptureTurnProvider) Close() error {
	p.mu.Lock()
	if !p.closed && p.events != nil {
		p.closed = true
		close(p.events)
	}
	p.mu.Unlock()
	return nil
}

type v0102RedInkExecClient struct {
	*stubExecTaskClient
	mu          sync.Mutex
	optPrompts  []string
	optList     []uiclient.ExecTaskOptions
	cancelCount atomic.Int32
}

func (c *v0102RedInkExecClient) RunExecTaskWithOptions(ctx context.Context, prompt, shareMode string, displayIDs []string, maxSteps int, opts uiclient.ExecTaskOptions) (uiclient.ExecTaskStatus, error) {
	c.mu.Lock()
	c.optPrompts = append(c.optPrompts, prompt)
	cp := opts
	if opts.RedInk != nil {
		r := opts.RedInk.Clone()
		cp.RedInk = &r
	}
	c.optList = append(c.optList, cp)
	c.mu.Unlock()
	return c.stubExecTaskClient.RunExecTask(ctx, prompt, shareMode, displayIDs, maxSteps)
}

func (c *v0102RedInkExecClient) CancelExecTask(ctx context.Context, jobID string) (uiclient.ExecTaskStatus, error) {
	c.cancelCount.Add(1)
	return c.stubExecTaskClient.CancelExecTask(ctx, jobID)
}

func TestV0102_StreamingVoiceStopDeferAndUrgent(t *testing.T) {
	startAndTest := func(t *testing.T, label string, phrase string, isPartial bool, wantAbort bool) {
		t.Helper()
		t.Run(label, func(t *testing.T) {
			client := &v0102RedInkExecClient{
				stubExecTaskClient: &stubExecTaskClient{
					statusQueue: []uiclient.ExecTaskStatus{
						{TaskID: "t-v0102", JobID: "job-v0102", State: "running", StepCount: 1, MaxSteps: 10},
					},
				},
			}
			app, _ := newV0102TestApp(t, client, nil)
			app.setExecMode(true, "")
			if _, err := app.submitControlledExecTask(context.Background(), "long running task"); err != nil {
				t.Fatalf("submitControlledExecTask: %v", err)
			}
			ep := app.Epochs.Current()
			app.handleUserTranscriptWithPhase(ep, "turn-1", phrase, isPartial)

			if wantAbort {
				deadline := time.Now().Add(2 * time.Second)
				for client.cancelCount.Load() == 0 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if client.cancelCount.Load() == 0 {
					t.Fatalf("expected %q (isPartial=%v) to abort active task immediately", phrase, isPartial)
				}
			} else {
				time.Sleep(60 * time.Millisecond)
				if client.cancelCount.Load() != 0 {
					t.Fatalf("expected %q (isPartial=%v) to be deferred without aborting active task", phrase, isPartial)
				}
				if !app.isExecTaskActiveOrSubmitting() {
					t.Fatalf("expected active execution task to keep running after deferred partial %q", phrase)
				}
			}
		})
	}

	startAndTest(t, "partial_zh_cancel_deferred", "取消", true, false)
	startAndTest(t, "partial_en_stop_deferred", "stop", true, false)
	startAndTest(t, "partial_zh_urgent_aborts", "停一下", true, true)
	startAndTest(t, "partial_en_urgent_aborts", "stop now", true, true)
	startAndTest(t, "eos_zh_cancel_aborts", "取消", false, true)
}

func TestV0102_CircleAskTutorInMemoryCompositeAndCleanObsIntact(t *testing.T) {
	prov := &v0102CaptureTurnProvider{}
	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, prov)
	cfg := app.Core.Config()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "http://127.0.0.1:11434/v1"
	cfg.Provider.CustomModel = "qwen3-vl:8b"
	cfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	cfg.Share.AuthorizedDisplayIDs = []string{"disp-main"}
	if err := app.Core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}
	if err := app.Core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	t.Cleanup(func() { app.Core.StopSession(control.StopSourceLiveBarButton, "cleanup") })

	ann := makeV0102SampleRedInk()

	obs, err := app.Core.CaptureCleanObservation(context.Background())
	if err != nil {
		t.Fatalf("CaptureCleanObservation: %v", err)
	}
	w := int(obs.Layout.EncodedSize.Width)
	h := int(obs.Layout.EncodedSize.Height)
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
		obs.Layout.EncodedSize = domain.Size{Width: float64(w), Height: float64(h)}
	}
	cleanJPEG := makeV0102TestJPEG(t, w, h, color.RGBA{R: 30, G: 60, B: 180, A: 255})
	cleanCopy := bytes.Clone(cleanJPEG)
	obs.EncodedJPEG = cleanJPEG

	app.setPendingCircleAsk(&PendingCircleAsk{
		Annotation: ann,
		CleanObs:   &obs,
		DisplayID:  "disp-main",
		CapturedAt: time.Now(),
	})
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if !app.QuickInput.HasCircleAsk.Get() {
		t.Fatal("expected QuickInput.HasCircleAsk true after setPendingCircleAsk")
	}

	if _, err := app.SubmitActivePrompt(context.Background(), ""); err != nil {
		t.Fatalf("SubmitActivePrompt with empty draft and circle ask: %v", err)
	}
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if app.QuickInput.HasCircleAsk.Get() || app.peekPendingCircleAsk() != nil {
		t.Fatal("expected pending Circle-to-Ask cleared after Tutor submit")
	}

	prov.mu.Lock()
	submits := prov.submits
	gotText := prov.lastIn.Text
	var gotJPEG []byte
	if prov.lastIn.Observation != nil {
		gotJPEG = bytes.Clone(prov.lastIn.Observation.EncodedJPEG)
	}
	prov.mu.Unlock()

	if submits != 1 {
		t.Fatalf("expected 1 SubmitTurn, got %d", submits)
	}
	if !strings.Contains(gotText, circleAskLabel(LangZH, "default_prompt")) {
		t.Fatalf("expected default localized prompt in SubmitTurn, got %q", gotText)
	}
	if !strings.Contains(gotText, "[USER_RED_INK_ROI:") {
		t.Fatalf("expected USER_RED_INK_ROI hint in SubmitTurn, got %q", gotText)
	}
	if len(gotJPEG) == 0 || bytes.Equal(gotJPEG, cleanCopy) {
		t.Fatal("expected composited JPEG bytes to differ from original clean JPEG")
	}
	if !bytes.Equal(cleanJPEG, cleanCopy) {
		t.Fatal("original cleanJPEG buffer must never be mutated in place")
	}
}

func TestV0102_CircleAskExecOptionsAndClearOnCancelAndStop(t *testing.T) {
	client := &v0102RedInkExecClient{
		stubExecTaskClient: &stubExecTaskClient{
			statusQueue: []uiclient.ExecTaskStatus{
				{TaskID: "t-red", JobID: "job-red", State: "completed", Summary: "done"},
			},
		},
	}
	app, disp := newV0102TestApp(t, client, nil)
	app.setExecMode(true, "")

	ann := makeV0102SampleRedInk()
	app.setPendingCircleAsk(&PendingCircleAsk{
		Annotation: ann,
		DisplayID:  "disp-main",
		CapturedAt: time.Now(),
	})
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if !app.QuickInput.HasCircleAsk.Get() {
		t.Fatal("expected HasCircleAsk true")
	}

	if _, err := app.SubmitActivePrompt(context.Background(), ""); err != nil {
		t.Fatalf("SubmitActivePrompt(exec+circle): %v", err)
	}
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if app.QuickInput.HasCircleAsk.Get() || app.peekPendingCircleAsk() != nil {
		t.Fatal("expected pending circle ask consumed on exec submission")
	}

	client.mu.Lock()
	if len(client.optPrompts) != 1 || len(client.optList) != 1 {
		client.mu.Unlock()
		t.Fatalf("expected 1 RunExecTaskWithOptions call, got prompts=%d opts=%d", len(client.optPrompts), len(client.optList))
	}
	gotPrompt := client.optPrompts[0]
	gotRedInk := client.optList[0].RedInk
	client.mu.Unlock()

	if gotPrompt != circleAskLabel(LangZH, "default_prompt") {
		t.Fatalf("got exec prompt %q, want default localized prompt", gotPrompt)
	}
	if gotRedInk == nil || gotRedInk.DisplayID != "disp-main" || len(gotRedInk.Strokes) != 1 {
		t.Fatalf("unexpected RedInk option: %+v", gotRedInk)
	}

	// Cancel clears pendingCircleAsk and HasCircleAsk.
	app.setPendingCircleAsk(&PendingCircleAsk{Annotation: ann, DisplayID: "disp-main"})
	flushUIDispatcher(disp, WindowRoleQuickInput)
	app.clearPendingCircleAsk()
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if app.peekPendingCircleAsk() != nil || app.QuickInput.HasCircleAsk.Get() {
		t.Fatal("expected clearPendingCircleAsk to clear state and signal")
	}

	// Emergency Stop clears pendingCircleAsk and HasCircleAsk.
	app.setPendingCircleAsk(&PendingCircleAsk{Annotation: ann, DisplayID: "disp-main"})
	app.QuickInput.ParallelQAText.Set("stale qa")
	flushUIDispatcher(disp, WindowRoleQuickInput)
	app.propagateEmergencyStop("test_stop")
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if app.peekPendingCircleAsk() != nil || app.QuickInput.HasCircleAsk.Get() || app.QuickInput.ParallelQAText.Get() != "" {
		t.Fatal("expected propagateEmergencyStop to clear pendingCircleAsk, HasCircleAsk, and ParallelQAText")
	}
}

func TestV0102_ParallelQALaneDoesNotStealExecLeaseOrBlock(t *testing.T) {
	client := &v0102RedInkExecClient{
		stubExecTaskClient: &stubExecTaskClient{
			statusQueue: []uiclient.ExecTaskStatus{
				{TaskID: "t-qa", JobID: "job-qa", State: "running", StepCount: 1, MaxSteps: 10},
			},
		},
	}
	app, disp := newV0102TestApp(t, client, nil)
	app.setExecMode(true, "")
	if _, err := app.submitControlledExecTask(context.Background(), "long task"); err != nil {
		t.Fatalf("submitControlledExecTask: %v", err)
	}

	qaDone := make(chan struct{})
	app.parallelQARunner = func(_ context.Context, q string) (string, error) {
		defer close(qaDone)
		return "右上角是网络超时错误：" + q, nil
	}

	if _, err := app.SubmitActivePrompt(context.Background(), "右上角那个报错是什么意思？"); err != nil {
		t.Fatalf("expected read-only screen question to route to Parallel QA without error, got %v", err)
	}
	select {
	case <-qaDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for parallel QA runner")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		flushUIDispatcher(disp, WindowRoleQuickInput)
		if strings.Contains(app.QuickInput.ParallelQAText.Get(), "右上角是网络超时错误") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(app.QuickInput.ParallelQAText.Get(), "右上角是网络超时错误") {
		t.Fatalf("expected ParallelQAText populated, got %q", app.QuickInput.ParallelQAText.Get())
	}
	if client.cancelCount.Load() != 0 {
		t.Fatal("Parallel QA must never cancel active execution task")
	}
	if !app.isExecTaskActiveOrSubmitting() {
		t.Fatal("active execution task must remain running during Parallel QA")
	}

	// Imperative commands still fail closed with errExecTaskBusy.
	for _, cmd := range []string{"double click", "second task"} {
		if _, err := app.SubmitActivePrompt(context.Background(), cmd); !errors.Is(err, errExecTaskBusy) {
			t.Fatalf("expected errExecTaskBusy for imperative %q, got %v", cmd, err)
		}
	}

	// Emergency Stop cancels in-flight Parallel QA and discards late response.
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	app.parallelQARunner = func(ctx context.Context, _ string) (string, error) {
		close(startedCh)
		<-releaseCh
		return "late stale answer", nil
	}
	app.QuickInput.ParallelQAText.Set("")
	go app.runParallelScreenQA(context.Background(), "这是什么按钮？")
	<-startedCh
	app.propagateEmergencyStop("cancel_qa")
	close(releaseCh)
	time.Sleep(40 * time.Millisecond)
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if app.QuickInput.ParallelQAText.Get() != "" {
		t.Fatalf("expected late QA result discarded after emergency stop, got %q", app.QuickInput.ParallelQAText.Get())
	}
}

func TestV0102_SpeculativePrefillTier1Tier2ReuseAndInvalidation(t *testing.T) {
	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, &v0102CaptureTurnProvider{})
	cfg := app.Core.Config()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "http://127.0.0.1:11434/v1"
	cfg.Provider.CustomModel = "qwen3-vl:8b"
	cfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	cfg.Share.AuthorizedDisplayIDs = []string{"disp-main"}
	if err := app.Core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}
	if err := app.Core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	t.Cleanup(func() { app.Core.StopSession(control.StopSourceLiveBarButton, "cleanup") })
	var modelCalls atomic.Int32
	obsWin := "win-1"
	var obsMu sync.Mutex
	dispRev, _ := app.Core.overlays.CurrentRevisions()
	app.specObsCaptureFn = func(context.Context) (domain.ObservationSnapshot, []observe.UIElement, error) {
		obsMu.Lock()
		w := obsWin
		obsMu.Unlock()
		return domain.ObservationSnapshot{
			ObservationID:   "spec-obs-1",
			DisplayRevision: dispRev,
			ActiveWindow:    domain.WindowIdentity{WindowID: w, Title: "Design Tool"},
		}, nil, nil
	}
	app.specModelPrefillFn = func(_ context.Context, _ string, _ domain.ObservationSnapshot, _ []observe.UIElement) (string, error) {
		modelCalls.Add(1)
		return "这是导出菜单，点击可导出 PNG。", nil
	}

	// Local/Mock provider automatically permits Tier-1 + Tier-2 prefill.
	app.handleUserTranscriptWithPhase(1, "t-spec", "右上角那个导出按钮是什么意思", true)
	deadline := time.Now().Add(2 * time.Second)
	for modelCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("expected Tier-2 model prefill called once on mock provider, got %d", modelCalls.Load())
	}
	// Wait briefly for Store to commit after modelCalls.Add(1).
	time.Sleep(30 * time.Millisecond)

	turnID, err := app.SubmitActivePrompt(context.Background(), "右上角那个导出按钮是什么意思？")
	if err != nil {
		t.Fatalf("SubmitActivePrompt speculative hit: %v", err)
	}
	if turnID != "speculative-hit" {
		t.Fatalf("expected turnID=%q, got %q", "speculative-hit", turnID)
	}
	flushUIDispatcher(disp, WindowRoleQuickInput)
	flushUIDispatcher(disp, WindowRoleLiveBar)
	if !strings.Contains(app.LiveBar.TranscriptText.Get(), "这是导出菜单") {
		t.Fatalf("expected cached speculative reply posted to LiveBar, got %q", app.LiveBar.TranscriptText.Get())
	}

	// Window switch invalidates prior Tier-2 speculative reply.
	app.specObsCache = &SpeculativeObsCache{}
	app.handleUserTranscriptWithPhase(1, "t-spec-2", "左侧这个面板是干什么的", true)
	deadline = time.Now().Add(2 * time.Second)
	for modelCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	obsMu.Lock()
	obsWin = "win-2"
	obsMu.Unlock()
	app.specObsCache = &SpeculativeObsCache{}
	app.handleUserTranscriptWithPhase(1, "t-spec-3", "换了一个窗口的新问题", true)
	deadline = time.Now().Add(2 * time.Second)
	for modelCalls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if _, ok := app.specModelCache.ConsumeIfReusable("左侧这个面板是干什么的", "win-1", 1, time.Now()); ok {
		t.Fatal("expected old win-1 speculative entry invalidated after window switch to win-2")
	}

	// Emergency Stop cancels and clears both caches.
	app.propagateEmergencyStop("spec_stop")
	if _, _, ok := app.specObsCache.ConsumeFresh(time.Now(), SpeculativeObsTTL, "win-2", 1); ok {
		t.Fatal("expected specObsCache invalidated after emergency stop")
	}
	if _, ok := app.specModelCache.ConsumeIfReusable("换了一个窗口的新问题", "win-2", 1, time.Now()); ok {
		t.Fatal("expected specModelCache invalidated after emergency stop")
	}

	// Metered cloud provider without opt-in blocks Tier-2 while Tier-1 still triggers.
	cloudCfg := app.Core.Config()
	cloudCfg.Provider.Active = config.ProviderGemini
	cloudCfg.UI.SpeculativeModelPrefill = false
	if err := app.Core.ApplyEphemeralConfig(cloudCfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(cloud): %v", err)
	}
	app.specObsCache = &SpeculativeObsCache{}
	beforeCloud := modelCalls.Load()
	app.handleUserTranscriptWithPhase(1, "t-cloud", "请看看这个对话框写了什么", true)
	time.Sleep(60 * time.Millisecond)
	if modelCalls.Load() != beforeCloud {
		t.Fatalf("expected cloud provider with SpeculativeModelPrefill=false to skip Tier-2, calls %d->%d", beforeCloud, modelCalls.Load())
	}
	if _, _, ok := app.specObsCache.ConsumeFresh(time.Now(), SpeculativeObsTTL, "win-2", dispRev); !ok {
		t.Fatal("expected Tier-1 specObsCache populated even when Tier-2 cloud opt-in is false")
	}
}

func TestV0102_TripleHotkeySaveAndRollback(t *testing.T) {
	prevCfg := config.DefaultConfig()
	nextCfg := prevCfg.Clone()
	nextCfg.UI.CircleAskHotkey = "CmdOrCtrl+Shift+K"

	reg := &fakeShortcutRegistrar{}
	activePTT := config.DefaultTogglePTTHotkey
	activeStop := config.DefaultEmergencyStopHotkey
	activeCircle := config.DefaultCircleAskHotkey
	if err := reg.Register(activePTT, func() {}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(activeStop, func() {}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(activeCircle, func() {}); err != nil {
		t.Fatal(err)
	}
	reg.ops = nil

	applyFn := func(wantPTT, wantStop, wantCircle string) error {
		p, s, c, err := rebindGlobalShortcutTripleRespectingIslandOnly(
			reg, false, false, activePTT, activeStop, activeCircle, wantPTT, wantStop, wantCircle, func() {}, func() {}, func() {},
		)
		if err != nil {
			return err
		}
		activePTT, activeStop, activeCircle = p, s, c
		return nil
	}
	rollbackFn := func(prevPTT, prevStop, prevCircle string) {
		p, s, c, err := RebindGlobalShortcutTripleAtomically(
			reg, activePTT, activeStop, activeCircle, prevPTT, prevStop, prevCircle, func() {}, func() {}, func() {},
		)
		if err == nil {
			activePTT, activeStop, activeCircle = p, s, c
		}
	}
	readFn := func() (string, string, string) { return activePTT, activeStop, activeCircle }

	// 1. Persistence failure rolls back all 3 bindings.
	diskErr := errors.New("disk full")
	err := saveConfigWithGlobalShortcutTriple(prevCfg, nextCfg, false, readFn, applyFn, rollbackFn, func(config.Config) error {
		return diskErr
	})
	if !errors.Is(err, diskErr) {
		t.Fatalf("expected diskErr, got %v", err)
	}
	if activePTT != config.DefaultTogglePTTHotkey || activeStop != config.DefaultEmergencyStopHotkey || activeCircle != config.DefaultCircleAskHotkey {
		t.Fatalf("expected rollback to defaults, got ptt=%q stop=%q circle=%q", activePTT, activeStop, activeCircle)
	}

	// 2. Successful change to disabled CircleAskHotkey ("") unregisters circle hotkey while keeping PTT + Stop.
	disabledCfg := prevCfg.Clone()
	disabledCfg.UI.CircleAskHotkeyDisabled = true
	var saved config.Config
	reg.ops = nil
	if err := saveConfigWithGlobalShortcutTriple(prevCfg, disabledCfg, false, readFn, applyFn, rollbackFn, func(c config.Config) error {
		saved = c
		return nil
	}); err != nil {
		t.Fatalf("save disable circle hotkey: %v", err)
	}
	if !saved.UI.CircleAskHotkeyDisabled || activeCircle != "" {
		t.Fatalf("expected circle disabled & unregistered, got disabled=%v activeCircle=%q", saved.UI.CircleAskHotkeyDisabled, activeCircle)
	}
	if activePTT != config.DefaultTogglePTTHotkey || activeStop != config.DefaultEmergencyStopHotkey {
		t.Fatalf("expected PTT & Stop retained, got ptt=%q stop=%q", activePTT, activeStop)
	}
	if !slices.Contains(reg.ops, "unreg:"+config.DefaultCircleAskHotkey) {
		t.Fatalf("expected old circle hotkey unregistered, ops=%v", reg.ops)
	}

	// 3. Non-fatal Wayland portal denial does not block config save.
	portalCfg := disabledCfg.Clone()
	portalCfg.UI.CircleAskHotkeyDisabled = false
	portalCfg.UI.CircleAskHotkey = "CmdOrCtrl+Alt+C"
	portalSaved := false
	if err := saveConfigWithGlobalShortcutTriple(disabledCfg, portalCfg, false, readFn, func(string, string, string) error {
		return errors.New("wayland portal rejected global shortcut")
	}, rollbackFn, func(config.Config) error {
		portalSaved = true
		return nil
	}); err != nil {
		t.Fatalf("expected non-fatal Wayland portal error to allow save, got %v", err)
	}
	if !portalSaved {
		t.Fatal("expected config persisted even when Wayland portal refused shortcut")
	}

	// 4. Island-only mode unregisters PTT while rebinding Stop and Circle transactionally.
	reg2 := &fakeShortcutRegistrar{}
	p, s, c, err := rebindGlobalShortcutTripleRespectingIslandOnly(
		reg2, true, false,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Shift+C", "CmdOrCtrl+Alt+Shift+E",
		func() {}, func() {}, func() {},
	)
	if err != nil {
		t.Fatalf("island-only cross-swap failed: %v", err)
	}
	if p != "" || s != "CmdOrCtrl+Shift+C" || c != "CmdOrCtrl+Alt+Shift+E" {
		t.Fatalf("unexpected island-only cross-swap result: p=%q s=%q c=%q", p, s, c)
	}
}

type selectiveFailShortcutRegistrar struct {
	fakeShortcutRegistrar
	failAcc string
	failErr error
}

func (r *selectiveFailShortcutRegistrar) Register(acc string, fn func()) error {
	if r.failAcc != "" && config.SameHostHotkey(acc, r.failAcc) {
		r.ops = append(r.ops, "fail:"+acc)
		return r.failErr
	}
	return r.fakeShortcutRegistrar.Register(acc, fn)
}

func TestV0120_QuadrupleHotkeySaveDisableFallbackAndRollback(t *testing.T) {
	prevCfg := config.DefaultConfig()
	nextCfg := prevCfg.Clone()
	nextCfg.UI.DictationHotkey = "CmdOrCtrl+Alt+D"

	reg := &selectiveFailShortcutRegistrar{}
	activePTT := config.DefaultTogglePTTHotkey
	activeStop := config.DefaultEmergencyStopHotkey
	activeCircle := config.DefaultCircleAskHotkey
	activeDict := config.DefaultDictationHotkey
	for _, acc := range []string{activePTT, activeStop, activeCircle, activeDict} {
		if err := reg.Register(acc, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	reg.ops = nil

	applyFn := func(wantPTT, wantStop, wantCircle, wantDict string) error {
		p, s, c, d, err := rebindGlobalShortcutQuadrupleRespectingIslandOnly(
			reg, false, false,
			activePTT, activeStop, activeCircle, activeDict,
			wantPTT, wantStop, wantCircle, wantDict,
			func() {}, func() {}, func() {}, func() {},
		)
		if err != nil {
			return err
		}
		activePTT, activeStop, activeCircle, activeDict = p, s, c, d
		return nil
	}
	rollbackFn := func(prevPTT, prevStop, prevCircle, prevDict string) {
		p, s, c, d, err := RebindGlobalShortcutQuadrupleAtomically(
			reg,
			activePTT, activeStop, activeCircle, activeDict,
			prevPTT, prevStop, prevCircle, prevDict,
			func() {}, func() {}, func() {}, func() {},
		)
		if err == nil {
			activePTT, activeStop, activeCircle, activeDict = p, s, c, d
		}
	}
	readFn := func() (string, string, string, string) {
		return activePTT, activeStop, activeCircle, activeDict
	}

	// 1. Persistence failure rolls back all 4 bindings.
	diskErr := errors.New("disk full")
	err := saveConfigWithGlobalShortcutQuadruple(prevCfg, nextCfg, false, readFn, applyFn, rollbackFn, func(config.Config) error {
		return diskErr
	})
	if !errors.Is(err, diskErr) {
		t.Fatalf("expected diskErr, got %v", err)
	}
	if activePTT != config.DefaultTogglePTTHotkey || activeStop != config.DefaultEmergencyStopHotkey ||
		activeCircle != config.DefaultCircleAskHotkey || activeDict != config.DefaultDictationHotkey {
		t.Fatalf("expected rollback to 4 defaults, got ptt=%q stop=%q circle=%q dict=%q", activePTT, activeStop, activeCircle, activeDict)
	}

	// 2. Disabling DictationHotkey unregisters dictation while retaining PTT, Stop, and Circle.
	disabledCfg := prevCfg.Clone()
	disabledCfg.UI.DictationHotkeyDisabled = true
	reg.ops = nil
	if err := saveConfigWithGlobalShortcutQuadruple(prevCfg, disabledCfg, false, readFn, applyFn, rollbackFn, func(config.Config) error {
		return nil
	}); err != nil {
		t.Fatalf("disable dictation hotkey failed: %v", err)
	}
	if activeDict != "" || activePTT != config.DefaultTogglePTTHotkey || activeStop != config.DefaultEmergencyStopHotkey || activeCircle != config.DefaultCircleAskHotkey {
		t.Fatalf("unexpected active state after disabling dictation: ptt=%q stop=%q circle=%q dict=%q", activePTT, activeStop, activeCircle, activeDict)
	}
	if !slices.Contains(reg.ops, "unreg:"+config.DefaultDictationHotkey) {
		t.Fatalf("expected old dictation hotkey unregistered, ops=%v", reg.ops)
	}

	// 3. Non-fatal OS conflict fallback (e.g., Finder holding CmdOrCtrl+Alt+Space) keeps PTT/Stop/Circle bound.
	conflictReg := &selectiveFailShortcutRegistrar{
		failAcc: config.DefaultDictationHotkey,
		failErr: errors.New("hotkey already registered by Finder"),
	}
	p, s, c, d, dictConflict, fbErr := applyQuadrupleHotkeysWithDictationFallback(
		conflictReg, false, false,
		"", "", "", "",
		config.DefaultTogglePTTHotkey, config.DefaultEmergencyStopHotkey, config.DefaultCircleAskHotkey, config.DefaultDictationHotkey,
		func() {}, func() {}, func() {}, func() {},
	)
	if fbErr != nil {
		t.Fatalf("expected non-fatal fallback on dictation OS conflict, got err=%v", fbErr)
	}
	if !dictConflict {
		t.Fatal("expected dictConflict=true on OS conflict fallback")
	}
	if d != "" || p != config.DefaultTogglePTTHotkey || s != config.DefaultEmergencyStopHotkey || c != config.DefaultCircleAskHotkey {
		t.Fatalf("unexpected fallback bindings: p=%q s=%q c=%q d=%q", p, s, c, d)
	}

	// 4. Non-fatal Wayland portal denial allows saving config.
	portalCfg := disabledCfg.Clone()
	portalCfg.UI.DictationHotkeyDisabled = false
	portalCfg.UI.DictationHotkey = "CmdOrCtrl+Alt+D"
	portalSaved := false
	if err := saveConfigWithGlobalShortcutQuadruple(disabledCfg, portalCfg, false, readFn, func(string, string, string, string) error {
		return errors.New("wayland portal rejected global shortcut")
	}, rollbackFn, func(config.Config) error {
		portalSaved = true
		return nil
	}); err != nil {
		t.Fatalf("expected non-fatal Wayland portal error to allow save, got %v", err)
	}
	if !portalSaved {
		t.Fatal("expected config saved despite Wayland portal error")
	}

	// 5. Island-only mode unregisters PTT and cross-swaps Stop/Circle/Dictation atomically.
	reg2 := &fakeShortcutRegistrar{}
	p, s, c, d, err = rebindGlobalShortcutQuadrupleRespectingIslandOnly(
		reg2, true, false,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C", "CmdOrCtrl+Alt+Space",
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		func() {}, func() {}, func() {}, func() {},
	)
	if err != nil {
		t.Fatalf("island-only 4-hotkey cross-swap failed: %v", err)
	}
	if p != "" || s != "CmdOrCtrl+Alt+Space" || c != "CmdOrCtrl+Alt+Shift+E" || d != "CmdOrCtrl+Shift+C" {
		t.Fatalf("unexpected island-only cross-swap bindings: p=%q s=%q c=%q d=%q", p, s, c, d)
	}
}

func TestV0120_DictationApprovalSuppressionAndFallbackCard(t *testing.T) {
	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, nil)
	app.ResultCard = NewResultCardState(LangZH)
	app.DoneToast = NewDoneToastState(LangZH)
	t.Cleanup(func() {
		app.ResultCard.Hide()
		app.DoneToast.Hide()
	})
	cfg := app.Core.Config()
	cfg.Audio.MicEnabled = true
	cfg.UI.DictationPolishMode = config.DictationPolishOff
	cfg.UI.Glossary = []config.GlossaryEntry{{Spoken: "dive makeup", Canonical: "Dive Makeup"}}
	if err := app.Core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}

	// 1. Direct approvalWindowOpen suppresses dictation trigger.
	app.approvalWindowOpen.Store(true)
	openedPrompt := false
	app.handleDictationHotkey(func() { openedPrompt = true })
	flushUIDispatcher(disp, WindowRoleLiveBar)
	if openedPrompt || app.dictationOpening || app.dictationToken != 0 {
		t.Fatal("expected dictation suppressed when approvalWindowOpen=true")
	}
	if got := app.LiveBar.TranscriptText.Get(); got != v092Label(LangZH, "dictation_suppressed_approval") {
		t.Fatalf("unexpected suppression hint: %q", got)
	}
	app.approvalWindowOpen.Store(false)

	// 2. Active exec task awaiting_approval also suppresses dictation trigger.
	app.execTaskStatusMu.Lock()
	app.execTaskRunning = true
	app.execTaskLastStatus = uiclient.ExecTaskStatus{State: "awaiting_approval"}
	app.execTaskStatusMu.Unlock()
	if !app.isApprovalChallengeOpen() {
		t.Fatal("expected isApprovalChallengeOpen=true during awaiting_approval")
	}
	app.handleDictationHotkey(func() { openedPrompt = true })
	if openedPrompt || app.dictationOpening || app.dictationToken != 0 {
		t.Fatal("expected dictation suppressed while awaiting_approval")
	}
	app.execTaskStatusMu.Lock()
	app.execTaskRunning = false
	app.execTaskLastStatus = uiclient.ExecTaskStatus{}
	app.execTaskStatusMu.Unlock()

	// 3. Finalized dictation text applies glossary and routes nil LauncherClient to ResultCard (CanInsert=true).
	app.dictationMu.Lock()
	app.dictationAwaiting = true
	app.dictationMu.Unlock()
	if !app.tryConsumeDictationTranscript("hello dive makeup") {
		t.Fatal("expected tryConsumeDictationTranscript to consume dictation speech")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !app.ResultCard.IsVisible() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !app.ResultCard.IsVisible() {
		t.Fatal("expected ResultCard visible for fallback dictation routing")
	}
	if got := app.ResultCard.BodyText(); got != "hello Dive Makeup" {
		t.Fatalf("ResultCard body=%q, want %q", got, "hello Dive Makeup")
	}
	if !app.ResultCard.CanInsert.Peek() {
		t.Fatal("expected ResultCard.CanInsert=true for dictation fallback card")
	}
}

func TestV0120_VoiceSettingsDictationAndGlossaryPersistence(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.UI.DictationHotkey = "CmdOrCtrl+Alt+D"
	cfg.UI.DictationHotkeyDisabled = true
	cfg.UI.DictationPolishMode = config.DictationPolishStandard
	cfg.UI.Glossary = []config.GlossaryEntry{
		{Spoken: "dive makeup", Canonical: "Dive Makeup"},
		{Spoken: "golang", Canonical: "Go"},
	}

	st := NewSettingsState(mygoui.NewSignal(LangEN), cfg, false, nil)
	if !st.DictationHotkeyDisabled.Get() {
		t.Fatal("expected DictationHotkeyDisabled=true from initial config")
	}
	if st.DictationPolishMode.Get() != config.DictationPolishStandard {
		t.Fatalf("expected standard polish mode, got %q", st.DictationPolishMode.Get())
	}
	if !strings.Contains(st.GlossaryText.Get(), "dive makeup -> Dive Makeup") {
		t.Fatalf("unexpected serialized glossary: %q", st.GlossaryText.Get())
	}

	st.DictationHotkeyDisabled.Set(false)
	st.DictationPolishMode.Set(config.DictationPolishOff)
	st.GlossaryText.Set("# comment\nk8s = Kubernetes\nmy go → Go\n\nbadline\ndive makeup -> Dive Makeup\n")
	built, err := st.BuildConfig()
	if err != nil {
		t.Fatalf("BuildConfig failed: %v", err)
	}
	if built.UI.DictationHotkeyDisabled {
		t.Fatal("expected DictationHotkeyDisabled=false in built config")
	}
	if built.UI.DictationPolishMode != config.DictationPolishOff {
		t.Fatalf("expected off polish mode, got %q", built.UI.DictationPolishMode)
	}
	if len(built.UI.Glossary) != 3 {
		t.Fatalf("expected 3 normalized glossary entries, got %+v", built.UI.Glossary)
	}
	if built.UI.Glossary[0].Spoken != "k8s" || built.UI.Glossary[0].Canonical != "Kubernetes" {
		t.Fatalf("unexpected glossary[0]: %+v", built.UI.Glossary[0])
	}
	if built.UI.Glossary[1].Spoken != "my go" || built.UI.Glossary[1].Canonical != "Go" {
		t.Fatalf("unexpected glossary[1]: %+v", built.UI.Glossary[1])
	}

	// SyncFromConfig resets edited fields cleanly from persisted config.
	st.SyncFromConfig(cfg, false)
	if !st.DictationHotkeyDisabled.Get() || st.DictationPolishMode.Get() != config.DictationPolishStandard {
		t.Fatal("SyncFromConfig failed to restore dictation fields")
	}
}

func TestV0120_QuickInputFileDropChipsBlockUnconfirmedSensitive(t *testing.T) {
	qi := NewQuickInputState(LangEN)
	qi.Draft.Set("summarize this")
	qi.SetDroppedAttachments([]DroppedAttachment{
		{ID: "s1", Basename: ".env", Kind: "text", TextContent: "SECRET=1", SizeBytes: 8, Sensitive: true, RiskConfirmed: false},
	})

	submitted := ""
	qi.OnSubmit = func(text string) {
		submitted = text
	}

	tt := mygoui.NewTester(func() { RenderQuickInput(qi) }, 560, 260)
	defer tt.Close()
	tt.Frame()

	// Unconfirmed sensitive chip blocks submit without clearing Draft.
	if err := tt.Click("Send"); err != nil {
		// Fall back to Enter key shortcut when button label differs.
		tt.Key(0, mygoui.KeyEnter)
	}
	tt.Frame()
	if submitted != "" {
		t.Fatalf("expected submit blocked by unconfirmed sensitive chip, got %q", submitted)
	}
	if qi.Draft.Get() != "summarize this" {
		t.Fatalf("expected Draft preserved when blocked, got %q", qi.Draft.Get())
	}
	if qi.ErrorText.Get() != v092Label(LangEN, "file_drop_sensitive_block") {
		t.Fatalf("expected sensitive block error, got %q", qi.ErrorText.Get())
	}

	// Confirming risk clears block and allows submit while keeping chip staged until host clears on success.
	if err := tt.Click("Confirm send .env"); err != nil {
		t.Fatalf("click Confirm send .env: %v", err)
	}
	tt.Frame()
	if qi.ErrorText.Get() != "" {
		t.Fatalf("expected error cleared after risk confirmation, got %q", qi.ErrorText.Get())
	}
	tt.Key(0, mygoui.KeyEnter)
	tt.Frame()
	if submitted != "summarize this" {
		t.Fatalf("expected submit after risk confirmation, got %q", submitted)
	}
	if len(qi.DroppedAttachmentsSnapshot()) != 1 {
		t.Fatal("expected staged chip retained until host explicitly clears on dispatch success")
	}
}

func TestV0120_IslandOnlyInvalidEditPreservesOldPTT(t *testing.T) {
	// Triple rebind: invalid emergency stop in island-only mode must NOT unregister or return "".
	reg3 := &fakeShortcutRegistrar{}
	oldPTT := "CmdOrCtrl+Shift+Space"
	oldStop := "CmdOrCtrl+Alt+Shift+E"
	oldCircle := "CmdOrCtrl+Shift+C"
	for _, acc := range []string{oldPTT, oldStop, oldCircle} {
		if err := reg3.Register(acc, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	reg3.ops = nil

	p, s, c, err := rebindGlobalShortcutTripleRespectingIslandOnly(
		reg3, true, false,
		oldPTT, oldStop, oldCircle,
		oldPTT, "Enter", oldCircle,
		func() {}, func() {}, func() {},
	)
	if err == nil {
		t.Fatal("expected validation error for invalid emergency stop hotkey")
	}
	if p != oldPTT || s != oldStop || c != oldCircle {
		t.Fatalf("expected original triple preserved on validation error, got p=%q s=%q c=%q", p, s, c)
	}
	if slices.Contains(reg3.ops, "unreg:"+oldPTT) {
		t.Fatalf("must NOT unregister oldPTT on validation failure, ops=%v", reg3.ops)
	}

	// Quadruple rebind: invalid emergency stop in island-only mode must NOT unregister or return "".
	reg4 := &fakeShortcutRegistrar{}
	oldDict := "CmdOrCtrl+Alt+Space"
	for _, acc := range []string{oldPTT, oldStop, oldCircle, oldDict} {
		if err := reg4.Register(acc, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	reg4.ops = nil

	p4, s4, c4, d4, err4 := rebindGlobalShortcutQuadrupleRespectingIslandOnly(
		reg4, true, false,
		oldPTT, oldStop, oldCircle, oldDict,
		oldPTT, "Enter", oldCircle, oldDict,
		func() {}, func() {}, func() {}, func() {},
	)
	if err4 == nil {
		t.Fatal("expected validation error for invalid emergency stop hotkey in quadruple rebind")
	}
	if p4 != oldPTT || s4 != oldStop || c4 != oldCircle || d4 != oldDict {
		t.Fatalf("expected original quadruple preserved on validation error, got p=%q s=%q c=%q d=%q", p4, s4, c4, d4)
	}
	if slices.Contains(reg4.ops, "unreg:"+oldPTT) {
		t.Fatalf("must NOT unregister oldPTT on quadruple validation failure, ops=%v", reg4.ops)
	}

	// Cross-swap failure when new stop equals oldPTT restores oldPTT and returns oldPTT.
	failReg := &selectiveFailShortcutRegistrar{
		failErr: errors.New("os register failed"),
	}
	for _, acc := range []string{oldPTT, oldStop, oldCircle, oldDict} {
		if err := failReg.Register(acc, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	failReg.failAcc = oldPTT
	failReg.ops = nil
	p4, s4, c4, d4, err4 = rebindGlobalShortcutQuadrupleRespectingIslandOnly(
		failReg, true, false,
		oldPTT, oldStop, oldCircle, oldDict,
		oldPTT, oldPTT, oldCircle, oldDict,
		func() {}, func() {}, func() {}, func() {},
	)
	if err4 == nil {
		t.Fatal("expected registration error on cross-swap failure")
	}
	if p4 != oldPTT || s4 != oldStop || c4 != oldCircle || d4 != oldDict {
		t.Fatalf("expected rollback to original quadruple on cross-swap failure, got p=%q s=%q c=%q d=%q", p4, s4, c4, d4)
	}
}

func TestV0120_DictationAndPTTPrivacyPauseGates(t *testing.T) {
	app, _ := newV0102TestApp(t, &stubExecTaskClient{}, nil)
	app.ResultCard = NewResultCardState(LangEN)
	app.DoneToast = NewDoneToastState(LangEN)
	t.Cleanup(func() {
		app.ResultCard.Hide()
		app.DoneToast.Hide()
	})
	cfg := app.Core.Config()
	cfg.Audio.MicEnabled = true
	cfg.UI.DictationPolishMode = config.DictationPolishStandard
	cfg.UI.Glossary = []config.GlossaryEntry{{Spoken: "dive makeup", Canonical: "Dive Makeup"}}
	if err := app.Core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}

	// 1. PrecheckPTT, BeginPTT, and CommitPTT all fail closed on privacy pause.
	if err := app.Core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	app.Core.SetPrivacyPaused(true)
	if err := app.Core.PrecheckPTT(); !errors.Is(err, ErrPTTBlockedSafety) {
		t.Fatalf("PrecheckPTT while privacy paused = %v, want ErrPTTBlockedSafety", err)
	}
	if _, err := app.Core.BeginPTT(PTTSourceGlobalToggle); !errors.Is(err, ErrPTTBlockedSafety) {
		t.Fatalf("BeginPTT while privacy paused = %v, want ErrPTTBlockedSafety", err)
	}
	app.Core.SetPrivacyPaused(false)
	tok, err := app.Core.BeginPTT(PTTSourceGlobalToggle)
	if err != nil {
		t.Fatalf("BeginPTT after unpause: %v", err)
	}
	app.Core.SetPrivacyPaused(true)
	if _, submitted, cErr := app.Core.CommitPTT(context.Background(), PTTSourceGlobalToggle, tok); submitted || !errors.Is(cErr, ErrPTTBlockedSafety) {
		t.Fatalf("CommitPTT while privacy paused = (submitted=%v err=%v), want (false, ErrPTTBlockedSafety)", submitted, cErr)
	}

	// 2. finishDictationAsync skips LLM polish while privacy paused and returns glossary-corrected raw text.
	var polishCalled atomic.Bool
	app.finishDictationAsync("hello dive makeup", "Mail", "Inbox", func(context.Context, string) (string, error) {
		polishCalled.Store(true)
		return "POLISHED SHOULD NOT RUN", nil
	})
	if polishCalled.Load() {
		t.Fatal("finishDictationAsync must skip polishFn when privacy paused")
	}
	if got := app.ResultCard.BodyText(); got != "hello Dive Makeup" {
		t.Fatalf("expected glossary-corrected raw text, got %q", got)
	}

	// 3. Engaging privacy pause cancels an in-flight dictation polish context.
	app.bindPrivacyPauseCallback()
	app.Core.SetPrivacyPaused(false)
	started := make(chan struct{})
	canceled := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.finishDictationAsync("ping dive makeup", "Mail", "Inbox", func(ctx context.Context, _ string) (string, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return "", ctx.Err()
		})
	}()
	<-started
	app.Core.SetPrivacyPaused(true)
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected SetPrivacyPaused(true) to cancel in-flight dictation polish context")
	}
	<-done
	if got := app.ResultCard.BodyText(); got != "ping Dive Makeup" {
		t.Fatalf("expected raw glossary fallback after polish cancel, got %q", got)
	}
}
