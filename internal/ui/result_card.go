package ui

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	// ResultCardDefaultWidth and ResultCardDefaultHeight define the default DIP footprint.
	ResultCardDefaultWidth  = 360
	ResultCardDefaultHeight = 200
	// ResultCardEdgeMargin keeps the floating card comfortably inset inside the work area.
	ResultCardEdgeMargin = 16
	// ResultCardAutoHideDuration is the idle auto-hide delay (paused while hovered or pinned).
	ResultCardAutoHideDuration = 18 * time.Second

	// DoneToastDefaultWidth and DoneToastDefaultHeight define the default toast footprint.
	DoneToastDefaultWidth  = 320
	DoneToastDefaultHeight = 62
	// DoneToastEdgeMargin keeps the floating toast inset inside the work area.
	DoneToastEdgeMargin = 16
	// DoneToastAutoHideDuration is the auto-hide duration for the click-through DoneToast.
	DoneToastAutoHideDuration = 3500 * time.Millisecond
)

// ResultCardState holds reactive UI signals and thread-safe timer generation state for the
// non-activating top-right ResultCard.
type ResultCardState struct {
	Visible   *ui.Signal[bool]
	Title     *ui.Signal[string]
	Body      *ui.Signal[string]
	Meta      *ui.Signal[string]
	Pinned    *ui.Signal[bool]
	Hovered   *ui.Signal[bool]
	CanInsert *ui.Signal[bool]
	Lang      *ui.Signal[Language]
	CopyHint  *ui.Signal[string]

	OnPin              func(pinned bool)
	OnCopy             func(text string)
	OnInsert           func(text string)
	OnClose            func()
	OnVisibilityChange func(visible bool)

	mu               sync.Mutex
	visibilityGen    atomic.Uint64
	timerGen         atomic.Uint64
	timerCancel      func()
	visible          bool
	pinned           bool
	hovered          bool
	bodyText         string
	autoHideDuration time.Duration
	uiPost           func(func())
}

// NewResultCardState creates a ResultCardState with default 18s auto-hide duration.
func NewResultCardState(lang Language) *ResultCardState {
	if lang == "" {
		lang = LangEN
	}
	return &ResultCardState{
		Visible:          ui.NewSignal(false),
		Title:            ui.NewSignal(""),
		Body:             ui.NewSignal(""),
		Meta:             ui.NewSignal(""),
		Pinned:           ui.NewSignal(false),
		Hovered:          ui.NewSignal(false),
		CanInsert:        ui.NewSignal(false),
		Lang:             ui.NewSignal(lang),
		CopyHint:         ui.NewSignal(""),
		autoHideDuration: ResultCardAutoHideDuration,
	}
}

// SetUIPoster installs a callback that marshals signal mutations onto the owning window's UI thread.
func (st *ResultCardState) SetUIPoster(post func(func())) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.uiPost = post
	st.mu.Unlock()
}

// BindUIContext wires ctx.Post as the UI-thread signal dispatcher for timer callbacks.
func (st *ResultCardState) BindUIContext(ctx *ui.Context) {
	if st == nil || ctx == nil {
		return
	}
	st.SetUIPoster(ctx.Post)
}

// SetAutoHideDuration overrides the idle auto-hide timeout (primarily for deterministic tests).
func (st *ResultCardState) SetAutoHideDuration(d time.Duration) {
	if st == nil || d <= 0 {
		return
	}
	st.mu.Lock()
	st.autoHideDuration = d
	st.mu.Unlock()
}

// Generation returns the current monotonic visibility generation counter.
func (st *ResultCardState) Generation() uint64 {
	if st == nil {
		return 0
	}
	return st.visibilityGen.Load()
}

func (st *ResultCardState) postUI(fn func()) {
	st.mu.Lock()
	post := st.uiPost
	st.mu.Unlock()
	if post != nil {
		post(fn)
		return
	}
	fn()
}

// Show displays the ResultCard with new content, cancels any stale timer, and starts a fresh
// auto-hide countdown (unless immediately pinned or hovered).
func (st *ResultCardState) Show(title, body, meta string, canInsert bool) {
	if st == nil {
		return
	}
	visGen := st.visibilityGen.Add(1)
	tGen := st.timerGen.Add(1)
	st.mu.Lock()
	if st.timerCancel != nil {
		st.timerCancel()
		st.timerCancel = nil
	}
	st.visible = true
	st.pinned = false
	st.hovered = false
	st.bodyText = body
	delay := st.autoHideDuration
	if delay <= 0 {
		delay = ResultCardAutoHideDuration
	}
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.visibilityGen.Load() != visGen {
			return
		}
		st.Title.Set(title)
		st.Body.Set(body)
		st.Meta.Set(meta)
		st.CanInsert.Set(canInsert)
		st.Pinned.Set(false)
		st.Hovered.Set(false)
		st.CopyHint.Set("")
		st.Visible.Set(true)
		if onVis != nil {
			onVis(true)
		}
	})

	st.scheduleAutoHideLockedCheck(visGen, tGen, delay)
}

// Hide immediately hides the ResultCard and cancels any pending auto-hide timer.
func (st *ResultCardState) Hide() {
	if st == nil {
		return
	}
	visGen := st.visibilityGen.Add(1)
	st.timerGen.Add(1)
	st.mu.Lock()
	if st.timerCancel != nil {
		st.timerCancel()
		st.timerCancel = nil
	}
	st.visible = false
	st.hovered = false
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.visibilityGen.Load() != visGen {
			return
		}
		st.Visible.Set(false)
		st.Hovered.Set(false)
		st.CopyHint.Set("")
		if onVis != nil {
			onVis(false)
		}
	})
}

// SetPinned toggles pinned state; pinning cancels auto-hide, unpinning restarts it when idle.
// Only timerGen advances so pending Show/Hide visibility updates are never dropped.
func (st *ResultCardState) SetPinned(pinned bool) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.pinned = pinned
	if st.timerCancel != nil {
		st.timerCancel()
		st.timerCancel = nil
	}
	tGen := st.timerGen.Add(1)
	shouldSchedule := st.visible && !st.pinned && !st.hovered
	delay := st.autoHideDuration
	if delay <= 0 {
		delay = ResultCardAutoHideDuration
	}
	visGen := st.visibilityGen.Load()
	onPin := st.OnPin
	st.mu.Unlock()

	st.postUI(func() {
		if st.visibilityGen.Load() != visGen {
			return
		}
		st.Pinned.Set(pinned)
	})
	if shouldSchedule {
		st.scheduleAutoHideLockedCheck(visGen, tGen, delay)
	}
	if onPin != nil {
		onPin(pinned)
	}
}

// SetHovered updates hover state; hovering pauses auto-hide, leaving restarts it if unpinned.
// Only timerGen advances so pending Show/Hide visibility updates are never dropped.
func (st *ResultCardState) SetHovered(hovered bool) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.hovered = hovered
	if st.timerCancel != nil {
		st.timerCancel()
		st.timerCancel = nil
	}
	tGen := st.timerGen.Add(1)
	shouldSchedule := st.visible && !st.pinned && !st.hovered
	delay := st.autoHideDuration
	if delay <= 0 {
		delay = ResultCardAutoHideDuration
	}
	visGen := st.visibilityGen.Load()
	st.mu.Unlock()

	st.postUI(func() {
		if st.visibilityGen.Load() != visGen {
			return
		}
		st.Hovered.Set(hovered)
	})
	if shouldSchedule {
		st.scheduleAutoHideLockedCheck(visGen, tGen, delay)
	}
}

// BodyText returns the latest body snapshot safely from any goroutine.
func (st *ResultCardState) BodyText() string {
	if st == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.bodyText
}

// IsVisible returns the authoritative lock-protected visibility state from any goroutine.
func (st *ResultCardState) IsVisible() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.visible
}

func (st *ResultCardState) scheduleAutoHideLockedCheck(visGen, tGen uint64, delay time.Duration) {
	stopCh := make(chan struct{})
	var once sync.Once
	cancel := func() {
		once.Do(func() { close(stopCh) })
	}

	st.mu.Lock()
	if st.visibilityGen.Load() != visGen || st.timerGen.Load() != tGen || !st.visible || st.pinned || st.hovered {
		st.mu.Unlock()
		return
	}
	if st.timerCancel != nil {
		st.timerCancel()
	}
	st.timerCancel = cancel
	st.mu.Unlock()

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-stopCh:
			return
		case <-timer.C:
			st.expireIfTimerCurrent(visGen, tGen)
		}
	}()
}

// expireIfCurrent hides the card only if visGen still matches the live card and it is neither pinned nor hovered.
func (st *ResultCardState) expireIfCurrent(visGen uint64) {
	st.expireIfTimerCurrent(visGen, st.timerGen.Load())
}

func (st *ResultCardState) expireIfTimerCurrent(visGen, tGen uint64) {
	st.mu.Lock()
	if st.visibilityGen.Load() != visGen || st.timerGen.Load() != tGen || !st.visible || st.pinned || st.hovered {
		st.mu.Unlock()
		return
	}
	st.timerCancel = nil
	st.visible = false
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.visibilityGen.Load() != visGen {
			return
		}
		st.Visible.Set(false)
		st.CopyHint.Set("")
		if onVis != nil {
			onVis(false)
		}
	})
}

// DoneToastState holds reactive signals and generation-guarded 3.5s auto-hide state for DoneToast.
type DoneToastState struct {
	Visible  *ui.Signal[bool]
	Message  *ui.Signal[string]
	UndoHint *ui.Signal[string]
	Lang     *ui.Signal[Language]

	OnVisibilityChange func(visible bool)

	mu               sync.Mutex
	toastGen         atomic.Uint64
	timerCancel      func()
	visible          bool
	autoHideDuration time.Duration
	uiPost           func(func())
}

// NewDoneToastState creates a DoneToastState with default 3500ms auto-hide timeout.
func NewDoneToastState(lang Language) *DoneToastState {
	if lang == "" {
		lang = LangEN
	}
	return &DoneToastState{
		Visible:          ui.NewSignal(false),
		Message:          ui.NewSignal(""),
		UndoHint:         ui.NewSignal(""),
		Lang:             ui.NewSignal(lang),
		autoHideDuration: DoneToastAutoHideDuration,
	}
}

// SetUIPoster installs a UI-thread dispatcher for timer callbacks.
func (st *DoneToastState) SetUIPoster(post func(func())) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.uiPost = post
	st.mu.Unlock()
}

// BindUIContext wires ctx.Post as the UI-thread dispatcher.
func (st *DoneToastState) BindUIContext(ctx *ui.Context) {
	if st == nil || ctx == nil {
		return
	}
	st.SetUIPoster(ctx.Post)
}

// SetAutoHideDuration overrides the toast timeout (primarily for deterministic tests).
func (st *DoneToastState) SetAutoHideDuration(d time.Duration) {
	if st == nil || d <= 0 {
		return
	}
	st.mu.Lock()
	st.autoHideDuration = d
	st.mu.Unlock()
}

// Generation returns the current monotonic toast generation counter.
func (st *DoneToastState) Generation() uint64 {
	if st == nil {
		return 0
	}
	return st.toastGen.Load()
}

// IsVisible returns the authoritative lock-protected visibility state from any goroutine.
func (st *DoneToastState) IsVisible() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.visible
}

func (st *DoneToastState) postUI(fn func()) {
	st.mu.Lock()
	post := st.uiPost
	st.mu.Unlock()
	if post != nil {
		post(fn)
		return
	}
	fn()
}

// Show displays the DoneToast and schedules automatic dismissal after 3.5 seconds.
func (st *DoneToastState) Show(message, undoHint string) {
	if st == nil {
		return
	}
	gen := st.toastGen.Add(1)
	stopCh := make(chan struct{})
	var once sync.Once
	cancel := func() { once.Do(func() { close(stopCh) }) }

	st.mu.Lock()
	if st.timerCancel != nil {
		st.timerCancel()
	}
	st.timerCancel = cancel
	st.visible = true
	delay := st.autoHideDuration
	if delay <= 0 {
		delay = DoneToastAutoHideDuration
	}
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.toastGen.Load() != gen {
			return
		}
		st.Message.Set(message)
		st.UndoHint.Set(undoHint)
		st.Visible.Set(true)
		if onVis != nil {
			onVis(true)
		}
	})

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-stopCh:
			return
		case <-timer.C:
			st.expireIfCurrent(gen)
		}
	}()
}

// Hide immediately hides the DoneToast and cancels any pending timer.
func (st *DoneToastState) Hide() {
	if st == nil {
		return
	}
	gen := st.toastGen.Add(1)
	st.mu.Lock()
	if st.timerCancel != nil {
		st.timerCancel()
		st.timerCancel = nil
	}
	st.visible = false
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.toastGen.Load() != gen {
			return
		}
		st.Visible.Set(false)
		if onVis != nil {
			onVis(false)
		}
	})
}

func (st *DoneToastState) expireIfCurrent(gen uint64) {
	st.mu.Lock()
	if st.toastGen.Load() != gen || !st.visible {
		st.mu.Unlock()
		return
	}
	st.timerCancel = nil
	st.visible = false
	onVis := st.OnVisibilityChange
	st.mu.Unlock()

	st.postUI(func() {
		if st.toastGen.Load() != gen {
			return
		}
		st.Visible.Set(false)
		if onVis != nil {
			onVis(false)
		}
	})
}

func normalizeWorkArea(workArea domain.Rect) domain.Rect {
	if !workArea.Valid() {
		return domain.Rect{X: 0, Y: 0, Width: 1280, Height: 720}
	}
	return workArea
}

func clampPositiveInt(v, fallback int) float64 {
	if v <= 0 {
		return float64(fallback)
	}
	return float64(v)
}

func clampRectIntoWorkArea(area domain.Rect, w, h, x, y float64) domain.Rect {
	if !isFiniteFloat64(w) || w <= 0 {
		w = 1
	}
	if !isFiniteFloat64(h) || h <= 0 {
		h = 1
	}
	if w > area.Width {
		w = area.Width
	}
	if h > area.Height {
		h = area.Height
	}
	maxX := area.X + area.Width - w
	maxY := area.Y + area.Height - h
	if !isFiniteFloat64(x) {
		x = area.X
	}
	if !isFiniteFloat64(y) {
		y = area.Y
	}
	if x < area.X {
		x = area.X
	}
	if x > maxX {
		x = maxX
	}
	if y < area.Y {
		y = area.Y
	}
	if y > maxY {
		y = maxY
	}
	out := domain.Rect{
		X:      math.Round(x),
		Y:      math.Round(y),
		Width:  math.Round(w),
		Height: math.Round(h),
	}
	if out.Width <= 0 {
		out.Width = 1
	}
	if out.Height <= 0 {
		out.Height = 1
	}
	// Ensure rounding never pushes right/bottom edge outside workArea.
	if out.X+out.Width > area.X+area.Width {
		out.X = math.Floor(area.X + area.Width - out.Width)
	}
	if out.X < area.X {
		out.X = area.X
	}
	if out.Y+out.Height > area.Y+area.Height {
		out.Y = math.Floor(area.Y + area.Height - out.Height)
	}
	if out.Y < area.Y {
		out.Y = area.Y
	}
	return out
}

// ComputeResultCardBounds computes a top-right inset rectangle for ResultCard,
// safely clamped inside workArea across negative multi-monitor coordinates and tiny screens.
func ComputeResultCardBounds(workArea domain.Rect, cardW, cardH int) domain.Rect {
	area := normalizeWorkArea(workArea)
	w := clampPositiveInt(cardW, ResultCardDefaultWidth)
	h := clampPositiveInt(cardH, ResultCardDefaultHeight)
	x := area.X + area.Width - w - ResultCardEdgeMargin
	y := area.Y + ResultCardEdgeMargin
	return clampRectIntoWorkArea(area, w, h, x, y)
}

// ComputeDoneToastBounds computes a bottom-center inset rectangle for DoneToast,
// avoiding collisions with top-right ResultCard and top-center LiveBar while staying inside workArea.
func ComputeDoneToastBounds(workArea domain.Rect, toastW, toastH int) domain.Rect {
	area := normalizeWorkArea(workArea)
	w := clampPositiveInt(toastW, DoneToastDefaultWidth)
	h := clampPositiveInt(toastH, DoneToastDefaultHeight)
	x := area.X + (area.Width-w)/2
	y := area.Y + area.Height - h - DoneToastEdgeMargin
	return clampRectIntoWorkArea(area, w, h, x, y)
}

func safeWindowDims(bounds domain.Rect, defaultW, defaultH int) (int, int, *mygo.Point) {
	b := clampRectIntoWorkArea(
		normalizeWorkArea(bounds),
		bounds.Width,
		bounds.Height,
		bounds.X,
		bounds.Y,
	)
	w := int(b.Width)
	h := int(b.Height)
	if !bounds.Valid() {
		w, h = defaultW, defaultH
	}
	return w, h, &mygo.Point{X: int(b.X), Y: int(b.Y)}
}

// ResultCardWindowOptions returns cross-platform safe options for the non-activating top-right ResultCard.
func ResultCardWindowOptions(bounds domain.Rect) mygo.WindowOptions {
	w, h, pos := safeWindowDims(bounds, ResultCardDefaultWidth, ResultCardDefaultHeight)
	return mygo.WindowOptions{
		Title:           "Dive Makeup Result",
		Width:           w,
		Height:          h,
		Position:        pos,
		UseContentSize:  true,
		Frameless:       true,
		Transparent:     true,
		DisableShadow:   true,
		AlwaysOnTop:     true,
		SkipTaskbar:     true,
		DisableResize:   true,
		DisableFocus:    true,
		Panel:           true,
		AutoHideMenuBar: true,
		Vibrancy:        mygo.VibrancyNone,
		CornerRadius:    0,
	}
}

// DoneToastWindowOptions returns cross-platform safe options for the 3.5s click-through DoneToast.
func DoneToastWindowOptions(bounds domain.Rect) mygo.WindowOptions {
	w, h, pos := safeWindowDims(bounds, DoneToastDefaultWidth, DoneToastDefaultHeight)
	return mygo.WindowOptions{
		Title:             "Dive Makeup Done",
		Width:             w,
		Height:            h,
		Position:          pos,
		UseContentSize:    true,
		Frameless:         true,
		Transparent:       true,
		DisableShadow:     true,
		AlwaysOnTop:       true,
		SkipTaskbar:       true,
		DisableResize:     true,
		DisableFocus:      true,
		IgnoreMouseEvents: true,
		Panel:             true,
		AutoHideMenuBar:   true,
		Vibrancy:          mygo.VibrancyNone,
		CornerRadius:      0,
	}
}

type resultCardCopy struct {
	Pin        string
	Unpin      string
	Copy       string
	Copied     string
	CopyFailed string
	Insert     string
	Close      string
}

func resultCardCopyFor(lang Language) resultCardCopy {
	switch ResolveEffectiveLanguage(lang) {
	case LangZH:
		return resultCardCopy{Pin: "固定", Unpin: "取消固定", Copy: "复制", Copied: "已复制", CopyFailed: "复制失败", Insert: "插入光标处", Close: "关闭"}
	case LangZHTW:
		return resultCardCopy{Pin: "釘選", Unpin: "取消釘選", Copy: "複製", Copied: "已複製", CopyFailed: "複製失敗", Insert: "插入游標處", Close: "關閉"}
	case LangJA:
		return resultCardCopy{Pin: "固定", Unpin: "固定解除", Copy: "コピー", Copied: "コピー済", CopyFailed: "コピー失敗", Insert: "カーソルに挿入", Close: "閉じる"}
	case LangDE:
		return resultCardCopy{Pin: "Anheften", Unpin: "Lösen", Copy: "Kopieren", Copied: "Kopiert", CopyFailed: "Fehler", Insert: "Einfügen", Close: "Schließen"}
	case LangKO:
		return resultCardCopy{Pin: "고정", Unpin: "고정 해제", Copy: "복사", Copied: "복사됨", CopyFailed: "복사 실패", Insert: "커서에 삽입", Close: "닫기"}
	case LangES:
		return resultCardCopy{Pin: "Fijar", Unpin: "Soltar", Copy: "Copiar", Copied: "Copiado", CopyFailed: "Error", Insert: "Insertar", Close: "Cerrar"}
	case LangFR:
		return resultCardCopy{Pin: "Épingler", Unpin: "Détacher", Copy: "Copier", Copied: "Copié", CopyFailed: "Échec", Insert: "Insérer", Close: "Fermer"}
	default:
		return resultCardCopy{Pin: "Pin", Unpin: "Unpin", Copy: "Copy", Copied: "Copied", CopyFailed: "Copy failed", Insert: "Insert at cursor", Close: "Close"}
	}
}

// renderResultCardView draws the Nordic Ceramic floating ResultCard with Pin, Copy (write-only
// ui.Context clipboard API), optional Insert-at-Cursor, and Close controls.
func renderResultCardView(state *ResultCardState) {
	if state == nil {
		return
	}
	ctx := ui.Current()
	state.BindUIContext(ctx)
	getLang := func() Language {
		if state.Lang == nil {
			return LangEN
		}
		return state.Lang.Get()
	}

	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(s.Pad(6)),
		s.Background(s.Transparent),
	).Children(func() {
		ui.Show(state.Visible, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(s.Pad(14, 16)),
				s.Gap(10),
				s.Radius(16),
				s.Background(tokGlassSurface),
				s.BorderWidth(1),
				s.BorderColor(tokGlassOuterRim),
				s.Shadow(shadowFloating, shadowGlassRim),
			).OnHover(func(in bool) {
				state.SetHovered(in)
			}).Children(func() {
				// Header row: title + pin + close.
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text(state.Title).Style(
						s.FontSize(14),
						s.FontWeight(s.Semibold),
						s.TextColor(tokInkPrimary),
						s.Grow(1),
						s.Ellipsis("..."),
					)
					ui.Row().Style(
						s.Padding(s.Pad(4, 9)),
						s.Radius(999),
						s.Background(func() s.Color {
							if state.Pinned.Get() {
								return tokAccentSoft
							}
							return tokSurfaceSubtle
						}),
						s.BorderWidth(1),
						s.BorderColor(func() s.Color {
							if state.Pinned.Get() {
								return tokAccent
							}
							return tokBorder
						}),
						s.Cursor(s.CursorPointer),
						s.NoShrink(true),
						motionState,
						s.Pressed(s.Scale(0.95)),
					).Label(func() string {
						c := resultCardCopyFor(getLang())
						if state.Pinned.Get() {
							return c.Unpin
						}
						return c.Pin
					}).OnClick(func() {
						state.SetPinned(!state.Pinned.Peek())
					}).Children(func() {
						ui.Text(func() string {
							c := resultCardCopyFor(getLang())
							if state.Pinned.Get() {
								return c.Unpin
							}
							return c.Pin
						}).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(func() s.Color {
								if state.Pinned.Get() {
									return tokAccentInk
								}
								return tokInkSecondary
							}),
							s.NoWrap(true),
						)
					})
					ui.Box().Style(
						s.Width(26),
						s.Height(26),
						s.Radius(999),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
						s.Cursor(s.CursorPointer),
						motionState,
						s.Hover(s.Background(tokSurfaceHover)),
						s.Pressed(s.Scale(0.92)),
					).Label(func() string {
						return resultCardCopyFor(getLang()).Close
					}).OnClick(func() {
						if state.OnClose != nil {
							state.OnClose()
						}
						state.Hide()
					}).Children(func() {
						ui.Icon(iconX).Style(s.Width(13), s.Height(13), s.TextColor(tokInkSecondary))
					})
				})

				// Body content.
				ui.Text(state.Body).Style(
					s.FontSize(13.5),
					s.TextColor(tokInkSecondary),
					s.LineHeight(1.45),
				)

				// Optional meta caption.
				ui.Show(func() bool { return state.Meta.Get() != "" }, func() {
					ui.Text(state.Meta).Style(s.FontSize(12), s.TextColor(tokInkMuted))
				})

				// Action row: Copy + optional Insert-at-Cursor + transient feedback.
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Row().Style(
						stylePrimaryPillBtn,
						s.Padding(s.Pad(6, 14)),
						s.NoShrink(true),
					).Label(func() string {
						return resultCardCopyFor(getLang()).Copy
					}).OnClick(func() {
						body := state.BodyText()
						if state.OnCopy != nil {
							state.OnCopy(body)
							state.CopyHint.Set(resultCardCopyFor(getLang()).Copied)
							return
						}
						if ctx == nil {
							state.CopyHint.Set(resultCardCopyFor(getLang()).CopyFailed)
							return
						}
						// Strictly write-only ui.Context clipboard API (Gate 2d compliant).
						ctx.WriteClipboardThen(body, func(err error) {
							if err != nil {
								state.CopyHint.Set(resultCardCopyFor(getLang()).CopyFailed)
								return
							}
							state.CopyHint.Set(resultCardCopyFor(getLang()).Copied)
						})
					}).Children(func() {
						ui.Text(func() string {
							return resultCardCopyFor(getLang()).Copy
						}).Style(
							s.FontSize(12.5),
							s.FontWeight(s.Semibold),
							s.TextColor(tokOnPrimary),
							s.NoWrap(true),
						)
					})

					ui.Show(state.CanInsert, func() {
						ui.Row().Style(
							styleGhostPillBtn,
							s.Padding(s.Pad(6, 12)),
							s.NoShrink(true),
						).Label(func() string {
							return resultCardCopyFor(getLang()).Insert
						}).OnClick(func() {
							if state.OnInsert != nil {
								state.OnInsert(state.BodyText())
							}
						}).Children(func() {
							ui.Icon(iconCornerEnter).Style(s.Width(12), s.Height(12), s.TextColor(tokInkPrimary))
							ui.Text(func() string {
								return resultCardCopyFor(getLang()).Insert
							}).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(tokInkPrimary),
								s.NoWrap(true),
							)
						})
					})

					ui.Show(func() bool { return state.CopyHint.Get() != "" }, func() {
						ui.Text(state.CopyHint).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(tokStatusOKFg),
							s.NoWrap(true),
						)
					})
				})
			})
		})
	})
}

// renderDoneToastView draws the compact click-through Nordic Ceramic DoneToast.
func renderDoneToastView(state *DoneToastState) {
	if state == nil {
		return
	}
	state.BindUIContext(ui.Current())

	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(s.Pad(4)),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Transparent),
	).Children(func() {
		ui.Show(state.Visible, func() {
			ui.Row().Style(
				s.Padding(s.Pad(10, 16)),
				s.Gap(10),
				s.Align(s.Center),
				s.Radius(999),
				s.Background(tokGlassSurface),
				s.BorderWidth(1),
				s.BorderColor(tokGlassOuterRim),
				s.Shadow(shadowFloating, shadowGlassRim),
			).Children(func() {
				ui.Box().Style(
					s.Width(22),
					s.Height(22),
					s.Radius(11),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(tokStatusOKBg),
				).Children(func() {
					ui.Icon(iconCheck).Style(s.Width(12), s.Height(12), s.TextColor(tokStatusOKFg))
				})
				ui.Text(state.Message).Style(
					s.FontSize(13),
					s.FontWeight(s.Medium),
					s.TextColor(tokInkPrimary),
					s.NoWrap(true),
				)
				ui.Show(func() bool { return state.UndoHint.Get() != "" }, func() {
					ui.Text(state.UndoHint).Style(
						s.FontSize(12),
						s.TextColor(tokInkMuted),
						s.NoWrap(true),
					)
				})
			})
		})
	})
}
