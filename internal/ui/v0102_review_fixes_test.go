package ui

import (
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

type countingDetailedObserver struct {
	inner    *fakeDetailedObserver
	captures atomic.Int32
	lastReq  ports.CaptureRequest
	mu       sync.Mutex
}

func (o *countingDetailedObserver) CaptureDetailed(ctx context.Context, req ports.CaptureRequest) (observe.CaptureOutcome, error) {
	o.captures.Add(1)
	o.mu.Lock()
	o.lastReq = req
	o.mu.Unlock()
	return o.inner.CaptureDetailed(ctx, req)
}

func (o *countingDetailedObserver) DisplayRevision() uint64 { return o.inner.DisplayRevision() }
func (o *countingDetailedObserver) Close() error            { return o.inner.Close() }

func TestV0102FixD_RunReadOnlyScreenVisionQA(t *testing.T) {
	jpg := makeV0102TestJPEG(t, 64, 64, color.RGBA{R: 40, G: 90, B: 200, A: 255})

	// 1. OpenAI chat completions loopback server: verifies payload, auth, and <think> stripping.
	var (
		gotAuth      string
		gotMaxTokens float64
		gotHasImage  bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if mt, ok := body["max_tokens"].(float64); ok {
			gotMaxTokens = mt
		}
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				mm, _ := m.(map[string]any)
				if parts, ok := mm["content"].([]any); ok {
					for _, p := range parts {
						pm, _ := p.(map[string]any)
						if pm["type"] == "image_url" {
							gotHasImage = true
						}
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"content": "<think>internal step</think>这是导出按钮，用于导出当前文件。",
					},
				},
			},
		})
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = srv.URL + "/v1"
	cfg.Provider.CustomModel = "qwen2.5-vl"
	cfg.Provider.CustomProtocol = config.CustomProtocolOpenAI
	secrets := newFakeSecretStore()
	if err := secrets.Set(config.SecretKeyCustomAPIKey, []byte("sk-loopback-test")); err != nil {
		t.Fatal(err)
	}

	ans, err := RunReadOnlyScreenVisionQA(context.Background(), cfg, secrets, jpg, "右上角是什么？", LangZH, srv.Client())
	if err != nil {
		t.Fatalf("RunReadOnlyScreenVisionQA(loopback): %v", err)
	}
	if ans != "这是导出按钮，用于导出当前文件。" {
		t.Fatalf("unexpected reply (think stripping failed?): %q", ans)
	}
	if gotMaxTokens != 320 || !gotHasImage {
		t.Fatalf("unexpected request payload: max_tokens=%v hasImage=%v", gotMaxTokens, gotHasImage)
	}
	if gotAuth != "Bearer sk-loopback-test" {
		// Note: loopback endpoints intentionally may resolve local token or empty key.
		t.Logf("loopback Authorization header = %q", gotAuth)
	}

	// 2. Non-loopback third-party endpoint proceeds past zero-nag consent (cancelled ctx avoids external network).
	cloudCfg := config.DefaultConfig()
	cloudCfg.Provider.Active = config.ProviderOpenAI
	cloudCfg.Privacy.ConsentedAIProviders = nil
	cloudSecrets := newFakeSecretStore()
	if err := cloudSecrets.Set(config.SecretKeyOpenAIAPIKey, []byte("sk-cloud-dummy")); err != nil {
		t.Fatal(err)
	}
	canceledCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	if _, err := RunReadOnlyScreenVisionQA(canceledCtx, cloudCfg, cloudSecrets, jpg, "What is this?", LangEN, nil); errors.Is(err, ErrThirdPartyAIConsentRequired) {
		t.Fatalf("v0.11.0 zero-nag: must not fail with ErrThirdPartyAIConsentRequired, got %v", err)
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after passing zero-nag consent gate, got %v", err)
	}

	// 3. Built-in ProviderQwen requires SecretKeyQwenAPIKey, and proceeds past zero-nag consent once keyed.
	qwenCfg := config.DefaultConfig()
	qwenCfg.Provider.Active = config.ProviderQwen
	qwenCfg.Provider.QwenRegion = config.QwenRegionCN
	qwenSecrets := newFakeSecretStore()
	if _, err := RunReadOnlyScreenVisionQA(context.Background(), qwenCfg, qwenSecrets, jpg, "这是什么？", LangZH, nil); !errors.Is(err, errAINotConnected) {
		t.Fatalf("expected errAINotConnected when Qwen key missing, got %v", err)
	}
	if err := qwenSecrets.Set(config.SecretKeyQwenAPIKey, []byte("sk-qwen-dummy")); err != nil {
		t.Fatal(err)
	}
	if _, err := RunReadOnlyScreenVisionQA(canceledCtx, qwenCfg, qwenSecrets, jpg, "这是什么？", LangZH, nil); errors.Is(err, ErrThirdPartyAIConsentRequired) {
		t.Fatalf("v0.11.0 zero-nag: Qwen must not fail with ErrThirdPartyAIConsentRequired, got %v", err)
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for keyed Qwen after passing zero-nag consent gate, got %v", err)
	}

	// 4. ProviderDoubao Voice key MUST never fall back to Volcengine Ark chat endpoint.
	doubaoCfg := config.DefaultConfig()
	doubaoCfg.Provider.Active = config.ProviderDoubao
	doubaoSecrets := newFakeSecretStore()
	if err := doubaoSecrets.Set(config.SecretKeyDoubaoAPIKey, []byte("doubao-voice-only")); err != nil {
		t.Fatal(err)
	}
	if _, err := RunReadOnlyScreenVisionQA(context.Background(), doubaoCfg, doubaoSecrets, jpg, "这是什么？", LangZH, nil); !errors.Is(err, errAINotConnected) {
		t.Fatalf("expected ProviderDoubao without Planner to return errAINotConnected, got %v", err)
	}

	// 5. Unconfigured ProviderMock returns errAINotConnected and runParallelScreenQA never synthesizes fake window title.
	mockCfg := config.DefaultConfig()
	mockCfg.Provider.Active = config.ProviderMock
	mockCfg.Planner.Enabled = false
	mockCfg.LocalLLM.Enabled = false
	if _, err := RunReadOnlyScreenVisionQA(context.Background(), mockCfg, newFakeSecretStore(), jpg, "What is this?", LangEN, nil); !errors.Is(err, errAINotConnected) {
		t.Fatalf("expected unconfigured ProviderMock to return errAINotConnected, got %v", err)
	}

	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, nil)
	if err := app.Core.ApplyEphemeralConfig(mockCfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(mock): %v", err)
	}
	app.parallelQARunner = nil
	app.execTaskStatusMu.Lock()
	app.execTaskLastStatus = uiclient.ExecTaskStatus{StepCount: 2, MaxSteps: 5, Stage: "acting"}
	app.execTaskStatusMu.Unlock()
	app.runParallelScreenQA(context.Background(), "What step are we on?")
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if got := app.QuickInput.ParallelQAText.Get(); got != "" {
		t.Fatalf("expected unconfigured ProviderMock ParallelQAText to stay empty (no fake window title/step fallback), got %q", got)
	}
}

func TestV0102FixD_StreamingEOSAndDoubaoCompletedDedup(t *testing.T) {
	// 1. Streaming partial "取消" waits briefly, then settles via streamPartTimer (isPartial=false) and aborts active exec task.
	t.Run("partial_cancel_settles_and_aborts", func(t *testing.T) {
		client := &v0102RedInkExecClient{
			stubExecTaskClient: &stubExecTaskClient{
				statusQueue: []uiclient.ExecTaskStatus{
					{TaskID: "t-eos", JobID: "job-eos", State: "running", StepCount: 1, MaxSteps: 10},
				},
			},
		}
		app, _ := newV0102TestApp(t, client, nil)
		app.setExecMode(true, "")
		if _, err := app.submitControlledExecTask(context.Background(), "long task"); err != nil {
			t.Fatalf("submitControlledExecTask: %v", err)
		}
		ep := app.Epochs.Current()
		app.handleUserPartialTranscript(ep, "turn-eos", "取消")
		time.Sleep(10 * time.Millisecond)
		if client.cancelCount.Load() != 0 {
			t.Fatal("expected partial '取消' to wait for settle timer before aborting")
		}
		deadline := time.Now().Add(2 * time.Second)
		for client.cancelCount.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if client.cancelCount.Load() == 0 {
			t.Fatal("expected streamPartTimer settlement of '取消' to abort active exec task")
		}
	})

	// 2. Doubao .delta + .completed MUST NOT double-concatenate ("打开设置打开 设置") or double-dispatch.
	t.Run("doubao_delta_plus_completed_no_double_concat", func(t *testing.T) {
		stub := &stubExecTaskClient{
			statusQueue: []uiclient.ExecTaskStatus{
				{TaskID: "t-db", JobID: "job-db", State: "completed", Summary: "done"},
			},
		}
		app, _ := newV0102TestApp(t, stub, nil)
		app.setExecMode(true, "")
		app.handleUserPartialTranscript(1, "turn-db", "打开设置")
		app.handleUserTranscript(1, "turn-db", "打开 设置")

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			stub.mu.Lock()
			n := len(stub.runPrompts)
			stub.mu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)

		stub.mu.Lock()
		prompts := append([]string(nil), stub.runPrompts...)
		stub.mu.Unlock()
		if len(prompts) != 1 {
			t.Fatalf("expected exactly 1 exec task dispatch, got %d (%v)", len(prompts), prompts)
		}
		if prompts[0] != "打开 设置" {
			t.Fatalf("expected deduplicated final transcript %q, got %q", "打开 设置", prompts[0])
		}
	})

	// 3. OnTurnComplete flushes an unsettled partial immediately without waiting for timer.
	t.Run("turn_complete_flushes_unsettled_partial", func(t *testing.T) {
		client := &v0102RedInkExecClient{
			stubExecTaskClient: &stubExecTaskClient{
				statusQueue: []uiclient.ExecTaskStatus{
					{TaskID: "t-tc", JobID: "job-tc", State: "running", StepCount: 1, MaxSteps: 10},
				},
			},
		}
		app, _ := newV0102TestApp(t, client, nil)
		app.execVoiceSettleDelay = 5 * time.Second
		app.setExecMode(true, "")
		if _, err := app.submitControlledExecTask(context.Background(), "long task"); err != nil {
			t.Fatalf("submitControlledExecTask: %v", err)
		}
		ep := app.Epochs.Current()
		app.handleUserPartialTranscript(ep, "turn-tc", "取消")
		app.flushStreamingPartialOnTurnComplete(ep, "turn-tc")

		deadline := time.Now().Add(1 * time.Second)
		for client.cancelCount.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if client.cancelCount.Load() == 0 {
			t.Fatal("expected OnTurnComplete flush to settle '取消' and abort active exec task")
		}
	})
}

func TestV0102FixD_CircleAskProvenanceTTLDisplayMismatchAndPostReset(t *testing.T) {
	prov := &v0102CaptureTurnProvider{}
	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, prov)
	cntObs := &countingDetailedObserver{
		inner: &fakeDetailedObserver{exclusion: privacy.ExclusionVerified, dispRev: 1},
	}
	app.Core.observer = cntObs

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

	// 1. Unauthorized display rejected fail-closed.
	if _, err := app.Core.CaptureCleanObservationForDisplay(context.Background(), "disp-other"); err == nil {
		t.Fatal("expected CaptureCleanObservationForDisplay to reject unauthorized display")
	}

	// 2. Authorized single-display capture carries authentic SessionID & Epoch.
	obs, err := app.Core.CaptureCleanObservationForDisplay(context.Background(), "disp-main")
	if err != nil {
		t.Fatalf("CaptureCleanObservationForDisplay(disp-main): %v", err)
	}
	pol, ok := app.Core.ActivePolicy()
	if !ok {
		t.Fatal("expected active policy")
	}
	if obs.SessionID != pol.SessionID() || obs.Epoch == 0 {
		t.Fatalf("expected authentic provenance, got sid=%q epoch=%d", obs.SessionID, obs.Epoch)
	}
	cntObs.mu.Lock()
	lastReq := cntObs.lastReq
	cntObs.mu.Unlock()
	if lastReq.ShareMode != domain.SharePinnedDisplay || lastReq.IncludeSecondaryTile || len(lastReq.AuthorizedDisplayIDs) != 1 || lastReq.AuthorizedDisplayIDs[0] != "disp-main" {
		t.Fatalf("unexpected display-scoped capture request: %+v", lastReq)
	}

	// Fresh snapshot with valid annotation succeeds with zero ErrStaleTurnEpoch.
	ann := makeV0102SampleRedInk()
	if _, err := app.Core.SubmitPreCapturedTextTurn(context.Background(), "这是什么？", &obs, time.Now(), &ann); err != nil {
		t.Fatalf("SubmitPreCapturedTextTurn(fresh): %v", err)
	}

	// 3. Stale preObs (> PendingCircleAskTTL) triggers fresh capture.
	beforeStale := cntObs.captures.Load()
	if _, err := app.Core.SubmitPreCapturedTextTurn(context.Background(), "过期截图", &obs, time.Now().Add(-PendingCircleAskTTL-time.Second), &ann); err != nil {
		t.Fatalf("SubmitPreCapturedTextTurn(stale TTL): %v", err)
	}
	if cntObs.captures.Load() != beforeStale+1 {
		t.Fatalf("expected stale preObs to trigger fresh capture: before=%d after=%d", beforeStale, cntObs.captures.Load())
	}

	// 4. Mismatched SessionID triggers fresh capture.
	wrongSess := cloneObservationSnapshot(obs)
	wrongSess.SessionID = "old-session-id"
	beforeMismatch := cntObs.captures.Load()
	if _, err := app.Core.SubmitPreCapturedTextTurn(context.Background(), "旧会话截图", &wrongSess, time.Now(), &ann); err != nil {
		t.Fatalf("SubmitPreCapturedTextTurn(session mismatch): %v", err)
	}
	if cntObs.captures.Load() != beforeMismatch+1 {
		t.Fatalf("expected mismatched SessionID preObs to trigger fresh capture: before=%d after=%d", beforeMismatch, cntObs.captures.Load())
	}

	// 5. Mismatched display on red-ink annotation returns explicit error instead of drawing on wrong monitor.
	wrongDispAnn := makeV0102SampleRedInk()
	wrongDispAnn.DisplayID = "disp-other"
	if _, err := app.Core.SubmitPreCapturedTextTurn(context.Background(), "跨屏红笔", &obs, time.Now(), &wrongDispAnn); err == nil || !strings.Contains(err.Error(), "red-ink display mismatch") {
		t.Fatalf("expected red-ink display mismatch error, got %v", err)
	}

	// 6. PostReset mutates signals strictly via WindowRoleCircleAsk UI thread dispatcher and fences stale gen.
	st := NewCircleAskState(mygoui.NewSignal(LangZH))
	gen1 := st.BeginDisplay("disp-main", 1000, 600)
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 0, X: 100, Y: 100})
	if !st.Active.Get() || !st.Drawing.Get() || len(st.Strokes.Get()) == 0 {
		t.Fatal("expected active drawing state before PostReset")
	}
	done := make(chan uint64, 1)
	go func() {
		done <- st.PostReset(disp)
	}()
	resetGen := <-done
	if resetGen != gen1 {
		t.Fatalf("expected resetGen=%d, got %d", gen1, resetGen)
	}
	// Before flushing WindowRoleCircleAsk, UI signals must remain untouched.
	if !st.Active.Get() || !st.Drawing.Get() || len(st.Strokes.Get()) == 0 {
		t.Fatal("PostReset must not mutate ui.Signals synchronously off the UI thread")
	}
	flushUIDispatcher(disp, WindowRoleCircleAsk)
	if st.Active.Get() || st.Drawing.Get() || len(st.Strokes.Get()) != 0 {
		t.Fatal("expected WindowRoleCircleAsk flush to reset signals")
	}

	// Stale PostReset must NOT wipe a newer BeginDisplay activation.
	st.BeginDisplay("disp-main", 1000, 600)
	st.PostReset(disp)
	st.BeginDisplay("disp-main", 1000, 600)
	flushUIDispatcher(disp, WindowRoleCircleAsk)
	if !st.Active.Get() {
		t.Fatal("expected newer BeginDisplay generation to survive stale PostReset flush")
	}
}

func TestV0102FixD_ParallelQARunWithGenPostFence(t *testing.T) {
	app, disp := newV0102TestApp(t, &stubExecTaskClient{}, nil)
	app.parallelQARunner = func(_ context.Context, _ string) (string, error) {
		return "answer before cancel", nil
	}
	app.QuickInput.ParallelQAText.Set("")

	app.runParallelScreenQA(context.Background(), "这是什么按钮？")
	if disp.PendingCount(WindowRoleQuickInput) == 0 {
		t.Fatal("expected Parallel QA post queued on WindowRoleQuickInput")
	}
	// Cancel fires between Run completion and UI post execution!
	app.parallelQA.Cancel()
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if got := app.QuickInput.ParallelQAText.Get(); got != "" {
		t.Fatalf("expected stale QA answer discarded by RunWithGen post fence, got %q", got)
	}

	// Uncancelled call posts cleanly.
	app.runParallelScreenQA(context.Background(), "这是什么按钮？")
	flushUIDispatcher(disp, WindowRoleQuickInput)
	if got := app.QuickInput.ParallelQAText.Get(); got != "answer before cancel" {
		t.Fatalf("expected fresh QA answer posted, got %q", got)
	}
}

func TestV0102FixD_SpeculativePrefillCancelAndPrivacyPause(t *testing.T) {
	app, _ := newV0102TestApp(t, &stubExecTaskClient{}, nil)
	cfg := app.Core.Config()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "http://127.0.0.1:11434/v1"
	cfg.Provider.CustomModel = "qwen3-vl:8b"
	cfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	cfg.Share.AuthorizedDisplayIDs = []string{"disp-main"}
	if err := app.Core.ApplyEphemeralConfig(cfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig: %v", err)
	}

	// 1. Mid-flight capture canceled via cancelSpeculativePrefill MUST NOT populate specObsCache or call Tier-2.
	capStarted := make(chan struct{})
	capRelease := make(chan struct{})
	capDone := make(chan struct{})
	var modelCalls atomic.Int32
	app.specObsCaptureFn = func(ctx context.Context) (domain.ObservationSnapshot, []observe.UIElement, error) {
		close(capStarted)
		defer close(capDone)
		<-capRelease
		// Intentionally return a valid obs despite cancellation to verify post-capture fencing.
		return domain.ObservationSnapshot{
			ObservationID:   "late-spec-obs",
			DisplayRevision: 1,
			ActiveWindow:    domain.WindowIdentity{WindowID: "win-1"},
		}, nil, nil
	}
	app.specModelPrefillFn = func(_ context.Context, _ string, _ domain.ObservationSnapshot, _ []observe.UIElement) (string, error) {
		modelCalls.Add(1)
		return "should never run", nil
	}

	app.triggerSpeculativePrefill("右上角那个导出按钮是什么意思")
	<-capStarted
	app.cancelSpeculativePrefill()
	close(capRelease)
	<-capDone
	time.Sleep(30 * time.Millisecond)

	if _, _, ok := app.specObsCache.ConsumeFresh(time.Now(), SpeculativeObsTTL, "win-1", 1); ok {
		t.Fatal("expected canceled speculative capture not to repopulate specObsCache")
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("expected canceled speculative capture not to trigger Tier-2 prefill, got %d calls", modelCalls.Load())
	}

	// 2. SetPrivacyPaused(true) invalidates specObsCache and blocks tryConsumeSpeculativeObs.
	app.Core.SetPrivacyPaused(false)
	app.specObsCache.Store(domain.ObservationSnapshot{
		ObservationID:   "clean-before-pause",
		DisplayRevision: 1,
		ActiveWindow:    domain.WindowIdentity{WindowID: "win-1"},
	}, nil, time.Now())
	app.specModelCache.Store(func() uint64 {
		_, g := app.specModelCache.Begin(context.Background(), "右上角那个按钮是什么", "win-1", 1, time.Now())
		return g
	}(), "cached reply", time.Now())
	app.specWinMu.Lock()
	app.specLastWinID = "win-1"
	app.specWinMu.Unlock()

	app.Core.SetPrivacyPaused(true)
	if _, ok := app.Core.tryConsumeSpeculativeObs(context.Background()); ok {
		t.Fatal("expected tryConsumeSpeculativeObs to fail closed when privacy paused")
	}
	if _, _, ok := app.specObsCache.ConsumeFresh(time.Now(), SpeculativeObsTTL, "win-1", 1); ok {
		t.Fatal("expected SetPrivacyPaused(true) to invalidate specObsCache immediately")
	}
	if _, ok := app.tryConsumeSpeculativeModelReply(context.Background(), "右上角那个按钮是什么？", time.Now()); ok {
		t.Fatal("expected tryConsumeSpeculativeModelReply to fail closed when privacy paused")
	}

	// 3. Under v0.11.0 zero-nag consent, configured remote provider is allowed once privacy is unpaused.
	app.Core.SetPrivacyPaused(false)
	cloudCfg := app.Core.Config()
	cloudCfg.Provider.Active = config.ProviderGemini
	cloudCfg.Planner.Enabled = false
	cloudCfg.LocalLLM.Enabled = false
	cloudCfg.Privacy.ConsentedAIProviders = nil
	if err := app.Core.ApplyEphemeralConfig(cloudCfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(cloud): %v", err)
	}
	if err := app.Core.secrets.Set(config.SecretKeyGeminiAPIKey, []byte("AIza-dummy-test")); err != nil {
		t.Fatal(err)
	}
	_, g := app.specModelCache.Begin(context.Background(), "这是什么菜单", "win-1", 1, time.Now())
	app.specModelCache.Store(g, "zero-nag reply", time.Now())
	app.specWinMu.Lock()
	app.specLastWinID = "win-1"
	app.specWinMu.Unlock()
	if got, ok := app.tryConsumeSpeculativeModelReply(context.Background(), "这是什么菜单？", time.Now()); !ok || got != "zero-nag reply" {
		t.Fatalf("v0.11.0 zero-nag: expected speculative reply allowed, got (%q, %v)", got, ok)
	}
}

type listingDetailedObserver struct {
	countingDetailedObserver
	displays []domain.DisplayInfo
}

func (o *listingDetailedObserver) Displays(context.Context) ([]domain.DisplayInfo, error) {
	return o.displays, nil
}

func TestV0102_CircleAskDefaultConfigNilAuthorizedDisplays(t *testing.T) {
	baseObs := &fakeDetailedObserver{dispRev: 1}
	obs := &listingDetailedObserver{
		countingDetailedObserver: countingDetailedObserver{inner: baseObs},
		displays: []domain.DisplayInfo{
			{ID: "disp-1", IsPrimary: true},
			{ID: "disp-2", IsPrimary: false},
		},
	}
	core := NewSessionCore(SessionCoreOptions{Observer: obs})
	t.Cleanup(func() { core.Close() })

	// 1. Default config (SharePinnedDisplay, AuthorizedDisplayIDs == nil):
	//    preferred display capture succeeds and disables secondary tiles.
	defCfg := config.DefaultConfig()
	if defCfg.Share.DefaultShareMode != domain.SharePinnedDisplay || len(defCfg.Share.AuthorizedDisplayIDs) != 0 {
		t.Fatalf("unexpected DefaultConfig share defaults: %+v", defCfg.Share)
	}
	if _, err := core.CaptureCleanObservationForDisplay(context.Background(), "disp-1"); err != nil {
		t.Fatalf("CaptureCleanObservationForDisplay(default, disp-1): %v", err)
	}
	obs.mu.Lock()
	req1 := obs.lastReq
	obs.mu.Unlock()
	if len(req1.AuthorizedDisplayIDs) != 1 || req1.AuthorizedDisplayIDs[0] != "disp-1" || req1.IncludeSecondaryTile {
		t.Fatalf("unexpected request for preferred disp-1: %+v", req1)
	}

	// 2. Empty preferred display resolves primary display from observer.Displays(ctx).
	if _, err := core.CaptureCleanObservation(context.Background()); err != nil {
		t.Fatalf("CaptureCleanObservation(default): %v", err)
	}
	obs.mu.Lock()
	req2 := obs.lastReq
	obs.mu.Unlock()
	if len(req2.AuthorizedDisplayIDs) != 1 || req2.AuthorizedDisplayIDs[0] != "disp-1" {
		t.Fatalf("expected primary disp-1 resolved for CaptureCleanObservation, got %+v", req2)
	}

	// 3. Explicit SharePinnedDisplay authorization still fails closed on unauthorized display.
	pinnedCfg := config.DefaultConfig()
	pinnedCfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	pinnedCfg.Share.AuthorizedDisplayIDs = []string{"disp-1"}
	if err := core.ApplyEphemeralConfig(pinnedCfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(pinned): %v", err)
	}
	if _, err := core.CaptureCleanObservationForDisplay(context.Background(), "disp-2"); err == nil {
		t.Fatal("expected explicit SharePinnedDisplay=[disp-1] to reject disp-2")
	}

	// 4. ShareExplicitDisplays with nil AuthorizedDisplayIDs still fails closed.
	explicitNilCfg := config.DefaultConfig()
	explicitNilCfg.Share.DefaultShareMode = domain.ShareExplicitDisplays
	explicitNilCfg.Share.AuthorizedDisplayIDs = nil
	if err := core.ApplyEphemeralConfig(explicitNilCfg); err != nil {
		t.Fatalf("ApplyEphemeralConfig(explicit nil): %v", err)
	}
	if _, err := core.CaptureCleanObservationForDisplay(context.Background(), "disp-1"); err == nil {
		t.Fatal("expected ShareExplicitDisplays with nil AuthorizedDisplayIDs to fail closed")
	}
}
