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
