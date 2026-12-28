package ui

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
)

func TestCircleAskPointerDragNormalizeAndCap(t *testing.T) {
	st := NewCircleAskState(mygoui.NewSignal(LangZH))
	st.BeginDisplay("disp-1", 1000, 500)

	var got *domain.RedInkAnnotation
	var canceled int
	st.OnComplete = func(ann domain.RedInkAnnotation) {
		cp := ann.Clone()
		got = &cp
	}
	st.OnCancel = func() {
		canceled++
	}

	// Drag from (100,100) to (400,250) with duplicate & NaN noise points.
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 0, X: 100, Y: 100})
	if !st.Drawing.Get() || !st.Active.Get() {
		t.Fatal("expected Drawing=true and Active=true after left press")
	}
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerMove, Button: 0, X: 100.5, Y: 100.5}) // throttled duplicate
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerMove, Button: 0, X: float32(math.NaN()), Y: 120})
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerMove, Button: 0, X: 250, Y: 175})
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerRelease, Button: 0, X: 400, Y: 250})

	if st.Drawing.Get() || st.Active.Get() || len(st.Strokes.Get()) != 0 {
		t.Fatalf("expected cleared state after release: drawing=%v active=%v strokes=%d", st.Drawing.Get(), st.Active.Get(), len(st.Strokes.Get()))
	}
	if got == nil {
		t.Fatal("expected valid RedInkAnnotation passed to OnComplete")
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("returned annotation invalid: %v", err)
	}
	if got.DisplayID != "disp-1" {
		t.Fatalf("DisplayID = %q, want disp-1", got.DisplayID)
	}
	if len(got.Strokes) != 1 || len(got.Strokes[0]) != 3 {
		t.Fatalf("expected throttled 3-point stroke, got %+v", got.Strokes)
	}
	if got.Strokes[0][0].X != 100 || got.Strokes[0][0].Y != 200 {
		t.Fatalf("unexpected normalized start point: %+v", got.Strokes[0][0])
	}
	if got.Strokes[0][2].X != 400 || got.Strokes[0][2].Y != 500 {
		t.Fatalf("unexpected normalized end point: %+v", got.Strokes[0][2])
	}
	if canceled != 0 {
		t.Fatalf("unexpected cancel count: %d", canceled)
	}

	// Point cap test: > MaxRedInkTotalPoints moves stay strictly capped at 256.
	got = nil
	st.BeginDisplay("disp-1", 1000, 1000)
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 0, X: 0, Y: 0})
	for i := 1; i <= domain.MaxRedInkTotalPoints+100; i++ {
		st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerMove, Button: 0, X: float32((i * 7) % 1000), Y: float32((i * 13) % 1000)})
	}
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerRelease, Button: 0, X: 900, Y: 900})
	if got == nil || len(got.Strokes[0]) != domain.MaxRedInkTotalPoints {
		t.Fatalf("expected capped stroke length %d, got %v", domain.MaxRedInkTotalPoints, got)
	}

	// Right-click cancels cleanly without calling OnComplete.
	got = nil
	st.BeginDisplay("disp-1", 800, 600)
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 0, X: 50, Y: 50})
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 1, X: 60, Y: 60})
	if canceled != 1 || got != nil || st.Active.Get() || st.Drawing.Get() {
		t.Fatalf("expected right-click cancel: canceled=%d got=%v active=%v drawing=%v", canceled, got, st.Active.Get(), st.Drawing.Get())
	}

	// Display offset normalization (e.g. macOS constrains focusable window Y=25 below menu bar).
	got = nil
	st.BeginDisplayWithOffset("disp-mac", 1000, 800, 0, 25)
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerPress, Button: 0, X: 500, Y: 175})
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerMove, Button: 0, X: 500, Y: 375})
	st.HandlePointer(mygoui.PointerEvent{Kind: mygoui.PointerRelease, Button: 0, X: 500, Y: 575})
	if got == nil || len(got.Strokes) != 1 || len(got.Strokes[0]) != 3 {
		t.Fatalf("expected offset-normalized 3-point stroke, got %+v", got)
	}
	wantY := []float64{250, 500, 750}
	for i, wy := range wantY {
		if math.Abs(got.Strokes[0][i].Y-wy) > 0.01 {
			t.Fatalf("offset-normalized Y[%d] = %v, want %v", i, got.Strokes[0][i].Y, wy)
		}
	}
}

func TestCircleAskRenderEscapeAndAll8Locales(t *testing.T) {
	keys := []string{
		"canvas_hint", "trigger_btn", "pill_badge", "pill_clear",
		"default_prompt", "privacy_blocked", "capture_unavailable", "hotkey_title",
		"hotkey_disable", "hotkey_enable", "hotkey_disabled_hint",
		"spec_prefill_title", "spec_prefill_desc",
	}
	langs := AllConcreteLanguages()
	if len(langs) != 8 {
		t.Fatalf("expected 8 concrete languages, got %d", len(langs))
	}
	for _, lang := range langs {
		for _, k := range keys {
			val := strings.TrimSpace(circleAskLabel(lang, k))
			if val == "" || val == k {
				t.Fatalf("missing circleAskLabel for lang=%s key=%s (got %q)", lang, k, val)
			}
		}
	}

	st := NewCircleAskState(mygoui.NewSignal(LangEN))
	st.BeginDisplay("d1", 640, 480)
	var canceled int
	st.OnCancel = func() { canceled++ }

	tt := mygoui.NewTester(func() { RenderCircleAsk(st) }, 640, 480)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText(circleAskLabel(LangEN, "canvas_hint")) {
		t.Fatalf("expected canvas hint rendered; texts=%v", tt.Texts())
	}
	img := tt.Image()
	if gotA := img.RGBAAt(100, 200).A; gotA >= 40 {
		t.Fatalf("expected translucent CircleAsk root backdrop alpha < 40, got %d", gotA)
	}
	tt.KeyPress(0, mygoui.KeyEscape)
	tt.Frame()
	if canceled != 1 || st.Active.Get() {
		t.Fatalf("expected Escape to cancel CircleAskState, canceled=%d active=%v", canceled, st.Active.Get())
	}
	_ = mygo.Rectangle{}
}

func TestCircleAskLiveBarAndQuickInputIntegration(t *testing.T) {
	// LiveBar Circle button only appears when OnCircleAsk is wired.
	lb := NewCompactLiveBarState(LangZH, 1)
	var lbTriggered int
	lb.OnCircleAsk = func() { lbTriggered++ }
	ttLB := mygoui.NewTester(func() { RenderLiveBar(lb) }, liveBarCompactWidth, liveBarCompactHeight)
	defer ttLB.Close()
	ttLB.Frame()
	if err := ttLB.Click(circleAskLabel(LangZH, "trigger_btn")); err != nil {
		t.Fatalf("click LiveBar Circle button: %v", err)
	}
	if lbTriggered != 1 {
		t.Fatalf("expected LiveBar OnCircleAsk called once, got %d", lbTriggered)
	}

	// QuickInput Circle button, removable circled badge, and Parallel QA callout.
	qi := NewQuickInputState(LangZH)
	var qiTriggered, qiCleared int
	qi.OnCircleAsk = func() { qiTriggered++ }
	qi.OnClearCircleAsk = func() {
		qiCleared++
		qi.HasCircleAsk.Set(false)
	}
	ttQI := mygoui.NewTester(func() { RenderQuickInput(qi) }, islandSheetCompactWidth, 260)
	defer ttQI.Close()
	ttQI.Frame()
	if err := ttQI.Click(circleAskLabel(LangZH, "trigger_btn")); err != nil {
		t.Fatalf("click QuickInput Circle button: %v", err)
	}
	if qiTriggered != 1 {
		t.Fatalf("expected QuickInput OnCircleAsk called once, got %d", qiTriggered)
	}

	baseW, baseH := qi.DesiredSizePeek()
	qi.HasCircleAsk.Set(true)
	qi.ParallelQAText.Set("这是图层混合模式菜单，可点击切换。")
	ttQI.Frame()
	if !ttQI.HasText(circleAskLabel(LangZH, "pill_badge")) {
		t.Fatalf("expected circled pill badge rendered; texts=%v", ttQI.Texts())
	}
	if !ttQI.HasText("这是图层混合模式菜单，可点击切换。") {
		t.Fatalf("expected ParallelQAText callout rendered; texts=%v", ttQI.Texts())
	}
	if _, newH := qi.DesiredSizePeek(); newH <= baseH || baseW <= 0 {
		t.Fatalf("expected DesiredSize height to grow for pill + QA callout: baseH=%d newH=%d", baseH, newH)
	}
	if err := ttQI.Click(circleAskLabel(LangZH, "pill_clear")); err != nil {
		t.Fatalf("click pill_clear: %v", err)
	}
	if qiCleared != 1 || qi.HasCircleAsk.Get() {
		t.Fatalf("expected pill cleared: cleared=%d hasCircle=%v", qiCleared, qi.HasCircleAsk.Get())
	}
}

func TestCircleAskTripleShortcutRebindAndConfig(t *testing.T) {
	// 1. Two-phase triple commit: registers all new bindings BEFORE unregistering old bindings.
	reg := &fakeShortcutRegistrar{}
	p, s, c, err := RebindGlobalShortcutTripleAtomically(
		reg,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		"CmdOrCtrl+Shift+D", "CmdOrCtrl+Alt+Shift+X", "CmdOrCtrl+Shift+K",
		func() {}, func() {}, func() {},
	)
	if err != nil || p != "CmdOrCtrl+Shift+D" || s != "CmdOrCtrl+Alt+Shift+X" || c != "CmdOrCtrl+Shift+K" {
		t.Fatalf("triple commit failed: p=%q s=%q c=%q err=%v", p, s, c, err)
	}
	wantOps := []string{
		"reg:CmdOrCtrl+Shift+D",
		"reg:CmdOrCtrl+Alt+Shift+X",
		"reg:CmdOrCtrl+Shift+K",
		"unreg:CmdOrCtrl+Shift+Space",
		"unreg:CmdOrCtrl+Alt+Shift+E",
		"unreg:CmdOrCtrl+Shift+C",
	}
	if !slices.Equal(reg.ops, wantOps) {
		t.Fatalf("expected register-all THEN unregister-all, got %v", reg.ops)
	}

	// 2. Partial failure on 3rd shortcut rolls back BOTH new PTT and Stop without unregistering old triple.
	failErr := errors.New("os conflict")
	reg2 := &fakeShortcutRegistrar{regErr: map[string]error{"CmdOrCtrl+Shift+K": failErr}}
	p, s, c, err = RebindGlobalShortcutTripleAtomically(
		reg2,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		"CmdOrCtrl+Shift+D", "CmdOrCtrl+Alt+Shift+X", "CmdOrCtrl+Shift+K",
		func() {}, func() {}, func() {},
	)
	if !errors.Is(err, failErr) || p != "CmdOrCtrl+Shift+Space" || s != "CmdOrCtrl+Alt+Shift+E" || c != "CmdOrCtrl+Shift+C" {
		t.Fatalf("expected full rollback retaining old triple, got p=%q s=%q c=%q err=%v", p, s, c, err)
	}
	wantRollback := []string{
		"reg:CmdOrCtrl+Shift+D",
		"reg:CmdOrCtrl+Alt+Shift+X",
		"reg:CmdOrCtrl+Shift+K",
		"unreg:CmdOrCtrl+Shift+D",
		"unreg:CmdOrCtrl+Alt+Shift+X",
	}
	if !slices.Equal(reg2.ops, wantRollback) {
		t.Fatalf("unexpected rollback ops: %v", reg2.ops)
	}

	// 3. Disabling Circle-to-Ask (newCircle == "") unregisters old circle binding cleanly.
	reg3 := &fakeShortcutRegistrar{}
	p, s, c, err = RebindGlobalShortcutTripleAtomically(
		reg3,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "",
		func() {}, func() {}, func() {},
	)
	if err != nil || c != "" {
		t.Fatalf("expected circle disabled cleanly, got c=%q err=%v", c, err)
	}
	if !slices.Equal(reg3.ops, []string{"unreg:CmdOrCtrl+Shift+C"}) {
		t.Fatalf("expected only old circle unregistered, got %v", reg3.ops)
	}

	// 4. Cross-swap between PTT and Circle succeeds cleanly.
	reg4 := &fakeShortcutRegistrar{}
	p, s, c, err = RebindGlobalShortcutTripleAtomically(
		reg4,
		"CmdOrCtrl+Shift+Space", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+C",
		"CmdOrCtrl+Shift+C", "CmdOrCtrl+Alt+Shift+E", "CmdOrCtrl+Shift+Space",
		func() {}, func() {}, func() {},
	)
	if err != nil || p != "CmdOrCtrl+Shift+C" || c != "CmdOrCtrl+Shift+Space" {
		t.Fatalf("cross-swap failed: p=%q s=%q c=%q err=%v", p, s, c, err)
	}

	// 5. V041ControlSection round-trips CircleAskHotkey, CircleAskHotkeyDisabled, SpeculativeModelPrefill.
	cfg := config.DefaultConfig()
	sec := NewV041ControlSection(cfg)
	out := config.DefaultConfig()
	sec.ApplyToConfig(&out)
	if out.UI.CircleAskHotkey != config.DefaultCircleAskHotkey || out.UI.CircleAskHotkeyDisabled || out.UI.SpeculativeModelPrefill {
		t.Fatalf("unexpected default ApplyToConfig result: %+v", out.UI)
	}
	sec.CircleAskDisabled.Set(true)
	sec.SpeculativeModelPrefill.Set(true)
	sec.ApplyToConfig(&out)
	if !out.UI.CircleAskHotkeyDisabled || !out.UI.SpeculativeModelPrefill {
		t.Fatalf("expected disabled=true and prefill=true persisted, got %+v", out.UI)
	}
	sec.resetDefaultShortcuts(LangEN)
	if sec.CircleAskDisabled.Get() {
		t.Fatal("resetDefaultShortcuts should re-enable CircleAskDisabled=false")
	}
}
