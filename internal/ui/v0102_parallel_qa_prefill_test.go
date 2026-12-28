package ui

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/platform/observe"
)

func TestV0102_IsReadOnlyScreenQuestion(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		// Empty / whitespace
		{name: "empty", raw: "", want: false},
		{name: "whitespace", raw: "   \t\n ", want: false},

		// Critical negatives (must never steal execution commands, stops, or revisions)
		{name: "double_click", raw: "double click", want: false},
		{name: "second_task", raw: "second task", want: false},
		{name: "open_terminal", raw: "open terminal", want: false},
		{name: "zh_cancel_and_close", raw: "帮我取消订单并关闭浏览器标签页", want: false},
		{name: "zh_click_save", raw: "点击保存按钮", want: false},
		{name: "zh_stop_short", raw: "停一下", want: false},
		{name: "zh_revision_blue", raw: "不对，改成蓝色", want: false},
		{name: "en_polite_click_save", raw: "Can you click Save?", want: false},
		{name: "zh_polite_delete_file", raw: "你能帮我把文件删了吗？", want: false},
		{name: "en_please_delete", raw: "Please delete this file", want: false},
		{name: "en_could_you_open", raw: "Could you open settings?", want: false},
		{name: "en_could_you_archive", raw: "Could you archive this?", want: false},
		{name: "zh_look_then_delete", raw: "请帮我看看然后删除文件？", want: false},
		{name: "en_what_then_delete_folder", raw: "What is this? Now delete the folder?", want: false},
		{name: "en_ambiguous_question_mark", raw: "hello?", want: false},
		{name: "en_click_question_mark", raw: "click save?", want: false},
		{name: "zh_disposal_question_mark", raw: "把文件删掉？", want: false},
		{name: "en_why_dont_you_click", raw: "Why don't you click Save?", want: false},
		{name: "en_stop_bare", raw: "stop", want: false},
		{name: "en_change_status", raw: "change status to done", want: false},
		{name: "mixed_cjk_ascii_click", raw: "请click save", want: false},
		{name: "en_plain_statement", raw: "hello there", want: false},

		// Critical positives (read-only observational/status questions)
		{name: "zh_error_meaning", raw: "右上角那个报错是什么意思？", want: true},
		{name: "zh_current_step", raw: "现在到哪一步了？", want: true},
		{name: "zh_why_save_no_response", raw: "为什么点保存没反应？", want: true},
		{name: "en_what_warning", raw: "What does this warning say?", want: true},
		{name: "en_what_error_dialog", raw: "What does this error dialog mean?", want: true},
		{name: "en_why_button_disabled", raw: "Why is this button disabled?", want: true},
		{name: "en_why_button_gray", raw: "Why did that button turn gray?", want: true},
		{name: "en_where_settings", raw: "Where is the settings icon?", want: true},
		{name: "zh_explain_popup", raw: "解释一下当前弹出的提示", want: true},
		{name: "en_what_step", raw: "What step are we on?", want: true},
		{name: "zh_read_popup", raw: "帮我读一下这个弹窗的内容", want: true},
		{name: "zh_look_progress", raw: "帮我看看现在进度", want: true},
		{name: "en_can_you_explain", raw: "Can you explain this message?", want: true},
		{name: "en_summarize_screen", raw: "Summarize what is on screen", want: true},
		{name: "en_status_bare", raw: "status", want: true},
		{name: "en_progress_bare", raw: "progress", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isReadOnlyScreenQuestion(tc.raw); got != tc.want {
				t.Fatalf("isReadOnlyScreenQuestion(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParallelQAController_SingleFlightAndCancelDiscardsStale(t *testing.T) {
	var ctrl ParallelQAController

	entered := make(chan struct{})
	releaseFn := make(chan struct{})
	done := make(chan struct{})

	var (
		firstAns     string
		firstStarted bool
		firstErr     error
	)

	go func() {
		defer close(done)
		firstAns, firstStarted, firstErr = ctrl.Run(context.Background(), func(ctx context.Context) (string, error) {
			close(entered)
			<-releaseFn
			// Intentionally return a stale answer even after Cancel() fired.
			return "stale answer", nil
		})
	}()

	<-entered
	if !ctrl.IsBusy() {
		t.Fatal("expected controller to be busy while QA call is running")
	}

	// Single-flight: second concurrent attempt must not start.
	if _, _, _, ok := ctrl.TryStart(context.Background()); ok {
		t.Fatal("expected concurrent TryStart to return ok=false")
	}
	if _, started, err := ctrl.Run(context.Background(), func(context.Context) (string, error) {
		return "should not run", nil
	}); started || err != nil {
		t.Fatalf("expected concurrent Run to return started=false, err=nil; got started=%v err=%v", started, err)
	}

	// Cancel invalidates the active generation immediately.
	ctrl.Cancel()
	close(releaseFn)
	<-done

	if !firstStarted {
		t.Fatal("expected first call to have started")
	}
	if firstAns != "" {
		t.Fatalf("expected stale answer to be discarded, got %q", firstAns)
	}
	if !errors.Is(firstErr, context.Canceled) {
		t.Fatalf("expected context.Canceled after Cancel(), got %v", firstErr)
	}
	if ctrl.IsBusy() {
		t.Fatal("expected controller to release busy state after cancelled call returned")
	}

	// Subsequent call succeeds cleanly via RunWithGen.
	genAns, gen, genStarted, genErr := ctrl.RunWithGen(context.Background(), func(ctx context.Context) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "fresh qa answer", nil
	})
	if !genStarted || genErr != nil || gen == 0 || genAns != "fresh qa answer" {
		t.Fatalf("unexpected RunWithGen result: ans=%q gen=%d started=%v err=%v", genAns, gen, genStarted, genErr)
	}
	if !ctrl.IsCurrent(gen) {
		t.Fatal("expected latest RunWithGen generation to remain current before Cancel")
	}
	ctrl.Cancel()
	if ctrl.IsCurrent(gen) {
		t.Fatal("expected RunWithGen generation to be invalidated after Cancel")
	}

	// Subsequent TryStart succeeds cleanly.
	ctx, gen2, release, ok := ctrl.TryStart(context.Background())
	if !ok {
		t.Fatal("expected TryStart to succeed after previous call finished")
	}
	if !ctrl.IsCurrent(gen2) || ctx.Err() != nil {
		t.Fatal("expected new generation to be current and uncancelled")
	}
	release()
	release() // idempotent double release
	if ctrl.IsBusy() {
		t.Fatal("expected controller to be idle after release")
	}
}

func TestParallelQAController_RaceStress(t *testing.T) {
	var ctrl ParallelQAController
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, _ = ctrl.Run(context.Background(), func(ctx context.Context) (string, error) {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(2 * time.Millisecond):
					return "ok", nil
				}
			})
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Millisecond)
			ctrl.Cancel()
		}()
	}
	wg.Wait()
	if ctrl.IsBusy() {
		t.Fatal("expected controller idle after stress test")
	}
}

func TestSpeculativeObsCache_ThrottleThresholdsAndPrivacy(t *testing.T) {
	var cache SpeculativeObsCache
	t0 := time.Now()

	// Below thresholds.
	if cache.ShouldTriggerPartial("", t0) {
		t.Fatal("empty partial should not trigger")
	}
	if cache.ShouldTriggerPartial("你好呀", t0) {
		t.Fatal("3 CJK runes should not trigger")
	}
	if cache.ShouldTriggerPartial("hello world", t0) {
		t.Fatal("2 Latin words should not trigger")
	}
	if cache.ShouldTriggerPartial("! ? .", t0) {
		t.Fatal("punctuation-only tokens should not trigger")
	}

	// Meets CJK threshold (>= 6).
	if !cache.ShouldTriggerPartial("右上角那个报", t0) {
		t.Fatal("6 CJK runes should trigger")
	}
	// Throttled inside 900ms.
	if cache.ShouldTriggerPartial("what is this error message", t0.Add(SpeculativeMinThrottle-time.Millisecond)) {
		t.Fatal("expected trigger within throttle window to be rejected")
	}
	// Allowed at >= 900ms for Latin (>= 3 words).
	if !cache.ShouldTriggerPartial("what is this", t0.Add(SpeculativeMinThrottle)) {
		t.Fatal("expected trigger at throttle boundary with 3 words to succeed")
	}

	baseObs := domain.ObservationSnapshot{
		ObservationID:   "obs-1",
		DisplayRevision: 7,
		ActiveWindow:    domain.WindowIdentity{WindowID: "win-a"},
		EncodedJPEG:     []byte{1, 2, 3, 4},
	}
	checked := true
	baseEls := []observe.UIElement{
		{ID: "el-1", Role: "button", Name: "OK", Checked: &checked},
	}

	// Reject self-polluted / sensitive snapshots.
	polluted := baseObs
	polluted.SelfPolluted = true
	if cache.Store(polluted, baseEls, t0) {
		t.Fatal("expected self-polluted snapshot to be rejected")
	}
	sensRect := baseObs
	sensRect.SensitiveRects = []domain.Rect{{X: 1, Y: 1, Width: 10, Height: 10}}
	if cache.Store(sensRect, baseEls, t0) {
		t.Fatal("expected snapshot with SensitiveRects to be rejected")
	}
	sensWin := baseObs
	sensWin.ActiveWindow.SensitiveApp = true
	if cache.Store(sensWin, baseEls, t0) {
		t.Fatal("expected snapshot with SensitiveApp to be rejected")
	}
	if cache.Store(baseObs, []observe.UIElement{{ID: "pw", Sensitive: true}}, t0) {
		t.Fatal("expected snapshot with sensitive UIElement to be rejected")
	}

	// Store clean snapshot and mutate caller buffers to verify deep copy.
	if !cache.Store(baseObs, baseEls, t0) {
		t.Fatal("expected clean snapshot to be stored")
	}
	baseObs.EncodedJPEG[0] = 99
	checked = false
	baseEls[0].Name = "MUTATED"

	// Window mismatch invalidates slot.
	if _, _, ok := cache.ConsumeFresh(t0.Add(500*time.Millisecond), SpeculativeObsTTL, "win-b", 7); ok {
		t.Fatal("expected window mismatch to fail")
	}
	if _, _, ok := cache.ConsumeFresh(t0.Add(500*time.Millisecond), SpeculativeObsTTL, "win-a", 7); ok {
		t.Fatal("expected mismatching consume to clear slot")
	}

	// Display revision mismatch invalidates slot.
	if !cache.Store(domain.ObservationSnapshot{
		ObservationID:   "obs-2",
		DisplayRevision: 7,
		ActiveWindow:    domain.WindowIdentity{WindowID: "win-a"},
		EncodedJPEG:     []byte{5, 6, 7},
	}, baseEls, t0) {
		t.Fatal("expected store obs-2 to succeed")
	}
	if _, _, ok := cache.ConsumeFresh(t0.Add(100*time.Millisecond), SpeculativeObsTTL, "win-a", 8); ok {
		t.Fatal("expected displayRev mismatch to fail")
	}

	// TTL expiry.
	if !cache.Store(domain.ObservationSnapshot{
		ObservationID:   "obs-3",
		DisplayRevision: 7,
		ActiveWindow:    domain.WindowIdentity{WindowID: "win-a"},
	}, nil, t0) {
		t.Fatal("expected store obs-3 to succeed")
	}
	if _, _, ok := cache.ConsumeFresh(t0.Add(SpeculativeObsTTL+time.Millisecond), SpeculativeObsTTL, "win-a", 7); ok {
		t.Fatal("expected expired observation to be rejected")
	}

	// Fresh single-use consume + deep-copy verification.
	cleanObs := domain.ObservationSnapshot{
		ObservationID:   "obs-4",
		DisplayRevision: 7,
		ActiveWindow:    domain.WindowIdentity{WindowID: "win-a"},
		EncodedJPEG:     []byte{10, 20, 30},
	}
	c2 := true
	cleanEls := []observe.UIElement{{ID: "el-4", Name: "Settings", Checked: &c2}}
	if !cache.Store(cleanObs, cleanEls, t0) {
		t.Fatal("expected store obs-4 to succeed")
	}
	cleanObs.EncodedJPEG[0] = 0xFF
	c2 = false
	cleanEls[0].Name = "CORRUPT"

	gotObs, gotEls, ok := cache.ConsumeFresh(t0.Add(SpeculativeObsTTL), SpeculativeObsTTL, "win-a", 7)
	if !ok {
		t.Fatal("expected fresh observation at TTL boundary to succeed")
	}
	if gotObs.EncodedJPEG[0] != 10 || gotEls[0].Name != "Settings" || gotEls[0].Checked == nil || !*gotEls[0].Checked {
		t.Fatalf("deep copy failed: obs[0]=%d el=%+v", gotObs.EncodedJPEG[0], gotEls[0])
	}
	if _, _, ok := cache.ConsumeFresh(t0.Add(SpeculativeObsTTL), SpeculativeObsTTL, "win-a", 7); ok {
		t.Fatal("expected single-use consume to clear slot")
	}

	// Explicit Invalidate.
	if !cache.Store(cleanObs, nil, t0) {
		t.Fatal("expected store before invalidate to succeed")
	}
	cache.Invalidate()
	if _, _, ok := cache.ConsumeFresh(t0, SpeculativeObsTTL, "win-a", 7); ok {
		t.Fatal("expected invalidated cache to be empty")
	}
}

func TestSpeculativeModelPrefill_AllowOverlapAndReuse(t *testing.T) {
	// ShouldAllowModelPrefill gating.
	if !ShouldAllowModelPrefill(config.ProviderMock, false) {
		t.Fatal("ProviderMock should allow prefill without cloud opt-in")
	}
	if ShouldAllowModelPrefill(config.ProviderOpenAI, false) {
		t.Fatal("metered cloud provider should default to false without opt-in")
	}
	if !ShouldAllowModelPrefill(config.ProviderOpenAI, true) {
		t.Fatal("metered cloud provider should allow prefill when opted in")
	}
	if ShouldAllowModelPrefill(config.ProviderCustom, false) {
		t.Fatal("unverified custom provider should require opt-in")
	}

	// ShouldAllowModelPrefillForConfig recognizes loopback local backends.
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomBaseURL = "http://127.0.0.1:11434/v1"
	cfg.UI.SpeculativeModelPrefill = false
	if !ShouldAllowModelPrefillForConfig(cfg) {
		t.Fatal("loopback local endpoint should allow speculative model prefill")
	}
	cfg.Provider.CustomBaseURL = "https://api.openai.com/v1"
	if ShouldAllowModelPrefillForConfig(cfg) {
		t.Fatal("remote custom endpoint should deny speculative model prefill by default")
	}
	cfg.UI.SpeculativeModelPrefill = true
	if !ShouldAllowModelPrefillForConfig(cfg) {
		t.Fatal("remote custom endpoint should allow speculative model prefill when opted in")
	}

	// RunePrefixOverlap.
	if got := RunePrefixOverlap("", "hello"); got != 0 {
		t.Fatalf("empty partial overlap = %v, want 0", got)
	}
	if got := RunePrefixOverlap("What is this?", "  what   is   this! "); got != 1.0 {
		t.Fatalf("normalized identical overlap = %v, want 1.0", got)
	}
	if got := RunePrefixOverlap("abcdefgh", "abcdefghij"); math.Abs(got-0.80) > 1e-9 {
		t.Fatalf("8/10 overlap = %v, want 0.80", got)
	}
	if got := RunePrefixOverlap("abcdefg", "abcdefghij"); got >= SpeculativeMinOverlap {
		t.Fatalf("7/10 overlap = %v, want < %v", got, SpeculativeMinOverlap)
	}

	t0 := time.Now()
	// Exact 0.80 boundary allowed.
	if !ShouldReuseSpeculativeReply("abcdefgh", "abcdefghij", "win-1", "win-1", 2, 2, t0, t0.Add(SpeculativeModelTTL)) {
		t.Fatal("expected exact 0.80 overlap at TTL boundary to be reusable")
	}
	// Just below 0.80 rejected.
	if ShouldReuseSpeculativeReply("abcdefg", "abcdefghij", "win-1", "win-1", 2, 2, t0, t0.Add(time.Second)) {
		t.Fatal("expected 0.70 overlap to be rejected")
	}
	// Expired TTL (> 3.5s) rejected.
	if ShouldReuseSpeculativeReply("abcdefgh", "abcdefgh", "win-1", "win-1", 2, 2, t0, t0.Add(SpeculativeModelTTL+time.Millisecond)) {
		t.Fatal("expected reply older than SpeculativeModelTTL to be rejected")
	}
	// Empty/mismatched WindowID or DisplayRevision rejected.
	if ShouldReuseSpeculativeReply("abcdefgh", "abcdefgh", "", "", 2, 2, t0, t0) {
		t.Fatal("expected empty windowID to be rejected")
	}
	if ShouldReuseSpeculativeReply("abcdefgh", "abcdefgh", "win-1", "win-2", 2, 2, t0, t0) {
		t.Fatal("expected mismatched windowID to be rejected")
	}
	if ShouldReuseSpeculativeReply("abcdefgh", "abcdefgh", "win-1", "win-1", 2, 3, t0, t0) {
		t.Fatal("expected mismatched displayRevision to be rejected")
	}
	// Revision cue invalidation even with high overlap.
	if ShouldReuseSpeculativeReply("右上角那个报错是什么意思", "右上角那个报错是什么意思，不对", "win-1", "win-1", 2, 2, t0, t0) {
		t.Fatal("expected Chinese revision cue to invalidate speculative reuse")
	}
	if ShouldReuseSpeculativeReply("What is the color of this button right now", "What is the color of this button right now, wait", "win-1", "win-1", 2, 2, t0, t0) {
		t.Fatal("expected English revision cue to invalidate speculative reuse")
	}
	// Standalone stop invalidation.
	if ShouldReuseSpeculativeReply("stop", "stop", "win-1", "win-1", 2, 2, t0, t0) {
		t.Fatal("expected standalone stop to invalidate speculative reuse")
	}
}

func TestSpeculativeModelCache_CancelAndGenRaceSafety(t *testing.T) {
	var cache SpeculativeModelCache
	t0 := time.Now()

	ctx1, gen1 := cache.Begin(context.Background(), "What does this warning", "win-1", 3, t0)
	// Superseding Begin cancels gen1 immediately.
	ctx2, gen2 := cache.Begin(context.Background(), "What does this warning mean", "win-1", 3, t0.Add(100*time.Millisecond))
	if ctx1.Err() == nil {
		t.Fatal("expected prior speculative context to be cancelled on superseding Begin")
	}
	if ctx2.Err() != nil {
		t.Fatal("expected new speculative context to remain active")
	}
	if cache.Store(gen1, "stale reply", t0.Add(200*time.Millisecond)) {
		t.Fatal("expected stale generation Store to be rejected")
	}
	if !cache.Store(gen2, "It means the file is read-only.", t0.Add(250*time.Millisecond)) {
		t.Fatal("expected current generation Store to succeed")
	}
	if ans, ok := cache.ConsumeIfReusable("What does this warning mean?", "win-1", 3, t0.Add(500*time.Millisecond)); !ok || ans != "It means the file is read-only." {
		t.Fatalf("ConsumeIfReusable = (%q, %v), want cached reply", ans, ok)
	}
	if _, ok := cache.ConsumeIfReusable("What does this warning mean?", "win-1", 3, t0.Add(600*time.Millisecond)); ok {
		t.Fatal("expected second ConsumeIfReusable to fail (single-use)")
	}

	// Cancel clears in-flight request and blocks late Store.
	ctx3, gen3 := cache.Begin(context.Background(), "Explain this dialog", "win-1", 3, t0.Add(time.Second))
	cache.Cancel()
	if ctx3.Err() == nil {
		t.Fatal("expected Cancel to cancel active context")
	}
	if cache.Store(gen3, "late reply", t0.Add(1100*time.Millisecond)) {
		t.Fatal("expected Store after Cancel to be rejected")
	}

	// Concurrent Begin/Store/Consume/Cancel race stress.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, g := cache.Begin(context.Background(), "What is this error", "win-1", 1, time.Now())
			time.Sleep(time.Millisecond)
			cache.Store(g, "answer", time.Now())
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Millisecond)
			cache.ConsumeIfReusable("What is this error?", "win-1", 1, time.Now())
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Millisecond)
			cache.Cancel()
		}()
	}
	wg.Wait()
}
