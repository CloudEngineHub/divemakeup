package ui

import (
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	// PendingCircleAskTTL bounds the lifetime of a pre-captured Circle-to-Ask snapshot before it
	// expires or triggers a fresh privacy-filtered capture.
	PendingCircleAskTTL = 45 * time.Second

	circleAskRedHex          = "#EF4444"
	circleAskStrokeWidth     = float32(3.5)
	circleAskHaloWidth       = float32(7.5)
	circleAskMinPointDistSq  = 4.0 // 2 DIP throttle between consecutive points
	circleAskROIPadNorm      = 16.0
	circleAskEdgeWashAlpha   = float32(0.08)
	circleAskEdgeBorderWidth = float32(3.0)
	circleAskBannerTopMargin = float32(28)
	circleAskNormScale       = 1000.0
)

// PendingCircleAsk carries a validated red-ink annotation paired with its pre-captured
// privacy-filtered frame. CleanObs is strictly in-memory only and MUST NEVER be written to disk.
type PendingCircleAsk struct {
	Annotation domain.RedInkAnnotation
	CleanObs   *domain.ObservationSnapshot
	DisplayID  string
	CapturedAt time.Time
}

// CircleAskState holds reactive Signals and pointer-stroke state for the full-screen transparent
// red-ink Circle-to-Ask canvas.
type CircleAskState struct {
	Lang      *ui.Signal[Language]
	Active    *ui.Signal[bool]
	DisplayID *ui.Signal[string]
	Width     *ui.Signal[float64]
	Height    *ui.Signal[float64]
	Strokes   *ui.Signal[[][]domain.Point]
	Drawing   *ui.Signal[bool]

	OnComplete func(ann domain.RedInkAnnotation)
	OnCancel   func()
	OnContext  func(ctx *ui.Context)

	gen          atomic.Uint64
	mu           sync.Mutex
	offsetX      float64
	offsetY      float64
	pointerDown  bool
	activeStroke []domain.Point
	strokesBuf   [][]domain.Point
	totalPoints  int
}

// NewCircleAskState constructs a fresh CircleAskState bound to langSig.
func NewCircleAskState(langSig *ui.Signal[Language]) *CircleAskState {
	if langSig == nil {
		langSig = ui.NewSignal(LangZH)
	}
	return &CircleAskState{
		Lang:      langSig,
		Active:    ui.NewSignal(false),
		DisplayID: ui.NewSignal(""),
		Width:     ui.NewSignal(0.0),
		Height:    ui.NewSignal(0.0),
		Strokes:   ui.NewSignalFunc[[][]domain.Point](nil, pointSlicesEqual),
		Drawing:   ui.NewSignal(false),
	}
}

func pointSlicesEqual(a, b [][]domain.Point) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func clonePointSlices(src [][]domain.Point) [][]domain.Point {
	if len(src) == 0 {
		return nil
	}
	out := make([][]domain.Point, len(src))
	for i, st := range src {
		if len(st) == 0 {
			continue
		}
		cp := make([]domain.Point, len(st))
		copy(cp, st)
		out[i] = cp
	}
	return out
}

func finitePositive(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return v
}

func clampDIP(v, maxV float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > maxV {
		return maxV
	}
	return v
}

func clampNorm(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > circleAskNormScale {
		return circleAskNormScale
	}
	return v
}

// CurrentGen returns the monotonic activation generation of the Circle-to-Ask canvas.
func (st *CircleAskState) CurrentGen() uint64 {
	if st == nil {
		return 0
	}
	return st.gen.Load()
}

// ResetBuffers clears only mutex-protected stroke buffers without touching any ui.Signal.
// Safe to call from any goroutine.
func (st *CircleAskState) ResetBuffers() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.offsetX = 0
	st.offsetY = 0
	st.pointerDown = false
	st.activeStroke = nil
	st.strokesBuf = nil
	st.totalPoints = 0
	st.mu.Unlock()
}

// ResetSignalsIfGen clears reactive overlay signals strictly on the owning UI thread iff gen
// matches the current canvas activation generation.
func (st *CircleAskState) ResetSignalsIfGen(gen uint64) {
	if st == nil || st.gen.Load() != gen {
		return
	}
	if st.Drawing != nil {
		st.Drawing.Set(false)
	}
	if st.Strokes != nil {
		st.Strokes.Set(nil)
	}
	if st.Active != nil {
		st.Active.Set(false)
	}
}

// PostReset clears stroke buffers immediately and posts signal reset strictly onto
// WindowRoleCircleAsk fenced by the current generation. Safe to call from any goroutine.
func (st *CircleAskState) PostReset(disp *UIDispatcher) uint64 {
	if st == nil {
		return 0
	}
	st.ResetBuffers()
	gen := st.gen.Load()
	if disp != nil {
		disp.Post(WindowRoleCircleAsk, func() {
			st.ResetSignalsIfGen(gen)
		})
	}
	return gen
}

// Reset clears any in-progress strokes and marks the canvas inactive without invoking callbacks.
// Callers on background goroutines must use PostReset instead.
func (st *CircleAskState) Reset() {
	if st == nil {
		return
	}
	st.ResetBuffers()

	if st.Drawing != nil {
		st.Drawing.Set(false)
	}
	if st.Strokes != nil {
		st.Strokes.Set(nil)
	}
	if st.Active != nil {
		st.Active.Set(false)
	}
}

// BeginDisplay activates the Circle-to-Ask canvas for the given display ID and logical DIP size,
// incrementing and returning the activation generation token.
func (st *CircleAskState) BeginDisplay(displayID string, w, h float64) uint64 {
	return st.BeginDisplayWithOffset(displayID, w, h, 0, 0)
}

// BeginDisplayWithOffset activates the Circle-to-Ask canvas with an optional non-negative window
// origin offset relative to the full display bounds (for example when macOS constrains a focusable
// window below the menu bar) so pointer strokes normalize cleanly into full-display [0..1000] space.
func (st *CircleAskState) BeginDisplayWithOffset(displayID string, dispW, dispH, offsetX, offsetY float64) uint64 {
	if st == nil {
		return 0
	}
	gen := st.gen.Add(1)
	st.ResetBuffers()

	dw := finitePositive(dispW)
	dh := finitePositive(dispH)
	ox := 0.0
	if !math.IsNaN(offsetX) && !math.IsInf(offsetX, 0) && offsetX > 0 && dw > 0 && offsetX <= dw*0.25 {
		ox = offsetX
	}
	oy := 0.0
	if !math.IsNaN(offsetY) && !math.IsInf(offsetY, 0) && offsetY > 0 && dh > 0 && offsetY <= dh*0.25 {
		oy = offsetY
	}
	st.mu.Lock()
	st.offsetX = ox
	st.offsetY = oy
	st.mu.Unlock()

	if st.DisplayID != nil {
		st.DisplayID.Set(displayID)
	}
	if st.Width != nil {
		st.Width.Set(dw)
	}
	if st.Height != nil {
		st.Height.Set(dh)
	}
	if st.Strokes != nil {
		st.Strokes.Set(nil)
	}
	if st.Drawing != nil {
		st.Drawing.Set(false)
	}
	if st.Active != nil {
		st.Active.Set(true)
	}
	return gen
}

// Cancel clears drawing state and notifies OnCancel (used for Escape and secondary-button press).
func (st *CircleAskState) Cancel() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.offsetX = 0
	st.offsetY = 0
	st.pointerDown = false
	st.activeStroke = nil
	st.strokesBuf = nil
	st.totalPoints = 0
	onCancel := st.OnCancel
	st.mu.Unlock()

	if st.Drawing != nil {
		st.Drawing.Set(false)
	}
	if st.Strokes != nil {
		st.Strokes.Set(nil)
	}
	if st.Active != nil {
		st.Active.Set(false)
	}
	if onCancel != nil {
		onCancel()
	}
}

// HandlePointer handles press-drag-release stroke capture in logical DIP coordinates,
// secondary-button cancellation, point throttling, normalization to [0..1000], ROI computation,
// and fail-closed validation before calling OnComplete.
func (st *CircleAskState) HandlePointer(ev ui.PointerEvent) {
	if st == nil {
		return
	}
	if ev.Kind == ui.PointerPress && ev.Button == 1 {
		st.Cancel()
		return
	}
	if ev.Button != 0 {
		return
	}

	var w, h float64
	if st.Width != nil {
		w = st.Width.Peek()
	}
	if st.Height != nil {
		h = st.Height.Peek()
	}
	displayID := ""
	if st.DisplayID != nil {
		displayID = st.DisplayID.Peek()
	}

	xRaw, yRaw := float64(ev.X), float64(ev.Y)
	pointFinite := !math.IsNaN(xRaw) && !math.IsInf(xRaw, 0) && !math.IsNaN(yRaw) && !math.IsInf(yRaw, 0)

	switch ev.Kind {
	case ui.PointerPress:
		if w <= 0 || h <= 0 || !pointFinite {
			return
		}
		pt := domain.Point{X: clampDIP(xRaw, w), Y: clampDIP(yRaw, h)}
		st.mu.Lock()
		if len(st.strokesBuf) >= domain.MaxRedInkStrokes || st.totalPoints >= domain.MaxRedInkTotalPoints {
			st.mu.Unlock()
			return
		}
		st.pointerDown = true
		st.activeStroke = []domain.Point{pt}
		st.totalPoints++
		snapshot := make([][]domain.Point, 0, len(st.strokesBuf)+1)
		for _, prev := range st.strokesBuf {
			if len(prev) > 0 {
				cp := make([]domain.Point, len(prev))
				copy(cp, prev)
				snapshot = append(snapshot, cp)
			}
		}
		cur := make([]domain.Point, len(st.activeStroke))
		copy(cur, st.activeStroke)
		snapshot = append(snapshot, cur)
		st.mu.Unlock()

		if st.Drawing != nil {
			st.Drawing.Set(true)
		}
		if st.Strokes != nil {
			st.Strokes.Set(snapshot)
		}

	case ui.PointerMove:
		if w <= 0 || h <= 0 || !pointFinite {
			return
		}
		pt := domain.Point{X: clampDIP(xRaw, w), Y: clampDIP(yRaw, h)}
		st.mu.Lock()
		if !st.pointerDown || len(st.activeStroke) == 0 || st.totalPoints >= domain.MaxRedInkTotalPoints {
			st.mu.Unlock()
			return
		}
		last := st.activeStroke[len(st.activeStroke)-1]
		dx := pt.X - last.X
		dy := pt.Y - last.Y
		if dx*dx+dy*dy < circleAskMinPointDistSq {
			st.mu.Unlock()
			return
		}
		st.activeStroke = append(st.activeStroke, pt)
		st.totalPoints++
		snapshot := make([][]domain.Point, 0, len(st.strokesBuf)+1)
		for _, prev := range st.strokesBuf {
			if len(prev) > 0 {
				cp := make([]domain.Point, len(prev))
				copy(cp, prev)
				snapshot = append(snapshot, cp)
			}
		}
		cur := make([]domain.Point, len(st.activeStroke))
		copy(cur, st.activeStroke)
		snapshot = append(snapshot, cur)
		st.mu.Unlock()

		if st.Strokes != nil {
			st.Strokes.Set(snapshot)
		}

	case ui.PointerRelease:
		st.mu.Lock()
		if !st.pointerDown {
			st.mu.Unlock()
			return
		}
		if w > 0 && h > 0 && pointFinite && len(st.activeStroke) > 0 && st.totalPoints < domain.MaxRedInkTotalPoints {
			pt := domain.Point{X: clampDIP(xRaw, w), Y: clampDIP(yRaw, h)}
			last := st.activeStroke[len(st.activeStroke)-1]
			dx := pt.X - last.X
			dy := pt.Y - last.Y
			if dx*dx+dy*dy >= circleAskMinPointDistSq {
				st.activeStroke = append(st.activeStroke, pt)
				st.totalPoints++
			}
		}
		if len(st.activeStroke) > 0 && len(st.strokesBuf) < domain.MaxRedInkStrokes {
			cp := make([]domain.Point, len(st.activeStroke))
			copy(cp, st.activeStroke)
			st.strokesBuf = append(st.strokesBuf, cp)
		}
		rawStrokes := clonePointSlices(st.strokesBuf)
		offX, offY := st.offsetX, st.offsetY
		st.offsetX = 0
		st.offsetY = 0
		st.pointerDown = false
		st.activeStroke = nil
		st.strokesBuf = nil
		st.totalPoints = 0
		onComplete := st.OnComplete
		onCancel := st.OnCancel
		st.mu.Unlock()

		if st.Drawing != nil {
			st.Drawing.Set(false)
		}
		if st.Strokes != nil {
			st.Strokes.Set(nil)
		}
		if st.Active != nil {
			st.Active.Set(false)
		}

		if w <= 0 || h <= 0 || len(rawStrokes) == 0 {
			if onCancel != nil {
				onCancel()
			}
			return
		}
		normStrokes := make([][]domain.Point, 0, len(rawStrokes))
		for _, stroke := range rawStrokes {
			if len(stroke) == 0 {
				continue
			}
			norm := make([]domain.Point, len(stroke))
			for i, pt := range stroke {
				norm[i] = domain.Point{
					X: clampNorm((pt.X + offX) / w * circleAskNormScale),
					Y: clampNorm((pt.Y + offY) / h * circleAskNormScale),
				}
			}
			normStrokes = append(normStrokes, norm)
		}
		if len(normStrokes) == 0 {
			if onCancel != nil {
				onCancel()
			}
			return
		}
		ann := domain.RedInkAnnotation{
			DisplayID:     displayID,
			NormalizedROI: domain.ComputeRedInkROI(normStrokes, circleAskROIPadNorm),
			Strokes:       normStrokes,
		}
		if err := ann.Validate(); err != nil {
			if onCancel != nil {
				onCancel()
			}
			return
		}
		if onComplete != nil {
			onComplete(ann)
		}

	case ui.PointerCancel:
		st.mu.Lock()
		st.pointerDown = false
		st.activeStroke = nil
		st.strokesBuf = nil
		st.totalPoints = 0
		st.mu.Unlock()

		if st.Drawing != nil {
			st.Drawing.Set(false)
		}
		if st.Strokes != nil {
			st.Strokes.Set(nil)
		}
	}
}

// CircleAskWindowOptions builds platform-safe frameless transparent overlay window options
// for Circle-to-Ask red-ink drawing. Panel is false so Escape key events arrive cleanly while drawing.
func CircleAskWindowOptions(state *CircleAskState, displayID string, bounds mygo.Rectangle) mygo.WindowOptions {
	if state != nil && displayID != "" && state.DisplayID != nil {
		state.DisplayID.Set(displayID)
	}
	adj := adjustOverlayBoundsForOS(runtime.GOOS, bounds)
	pos := &mygo.Point{X: adj.X, Y: adj.Y}
	return mygo.WindowOptions{
		Title:           "Dive Makeup Circle to Ask",
		Position:        pos,
		Width:           adj.Width,
		Height:          adj.Height,
		UseContentSize:  true,
		Frameless:       true,
		Transparent:     true,
		DisableShadow:   true,
		AlwaysOnTop:     true,
		Panel:           false, // allow Esc key event while drawing
		SkipTaskbar:     true,
		Hidden:          true,
		DisableResize:   true,
		AutoHideMenuBar: true,
		Vibrancy:        mygo.VibrancyNone,
		CornerRadius:    0,
		Content:         ui.View(func() { RenderCircleAsk(state) }),
	}
}

// RenderCircleAsk paints the translucent edge-washed Circle-to-Ask screen overlay with a top
// localized instruction pill and live red (#EF4444) ink strokes ringed by a white contrast halo.
func RenderCircleAsk(state *CircleAskState) {
	if state == nil {
		return
	}
	applyTransparentRoot(ui.Current(), false)
	if state.OnContext != nil {
		state.OnContext(ui.Current())
	}
	ui.Shortcut(0, ui.KeyEscape, func() {
		state.Cancel()
	})

	var canvas ui.Element
	canvas = ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Background(s.RGBA(15, 23, 42, circleAskEdgeWashAlpha)),
		s.Cursor(s.CursorCrosshair),
	).Label(func() string {
		lang := LangZH
		if state.Lang != nil {
			lang = state.Lang.Get()
		}
		return circleAskLabel(lang, "canvas_hint")
	}).OnPointer(func(ev ui.PointerEvent) {
		state.HandlePointer(ev)
	}).Draw(func(p *ui.Painter, r ui.Rect) {
		if p == nil || r.Empty() {
			return
		}
		// Subtle red perimeter cue signaling active Circle-to-Ask capture mode.
		p.Border(r, s.RGBA(239, 68, 68, 0.55), circleAskEdgeBorderWidth, 0)

		if state.Strokes == nil {
			return
		}
		strokes := state.Strokes.Peek()
		if len(strokes) == 0 {
			return
		}
		haloColor := s.RGBA(255, 255, 255, 0.92)
		inkColor := s.Hex(circleAskRedHex)
		for _, stroke := range strokes {
			if len(stroke) == 0 {
				continue
			}
			if len(stroke) == 1 {
				cx := r.X + float32(stroke[0].X)
				cy := r.Y + float32(stroke[0].Y)
				halo := (&ui.Path{}).Circle(cx, cy, circleAskHaloWidth*0.5)
				dot := (&ui.Path{}).Circle(cx, cy, circleAskStrokeWidth*0.5)
				p.FillPath(halo, haloColor)
				p.FillPath(dot, inkColor)
				continue
			}
			path := (&ui.Path{}).Cap(ui.RoundCap).Join(ui.RoundJoin)
			for i, pt := range stroke {
				px := r.X + float32(pt.X)
				py := r.Y + float32(pt.Y)
				if i == 0 {
					path.MoveTo(px, py)
				} else {
					path.LineTo(px, py)
				}
			}
			p.StrokePath(path, circleAskHaloWidth, haloColor)
			p.StrokePath(path, circleAskStrokeWidth, inkColor)
		}
	}).Children(func() {
		// Top floating localized instruction pill.
		ui.Row().Style(
			s.Margin(s.Pad(circleAskBannerTopMargin, 16, 0, 16)),
			s.Padding(s.Pad(8, 16)),
			s.Gap(8),
			s.Align(s.Center),
			s.Radius(999),
			s.Background(s.RGBA(15, 23, 42, 0.88)),
			s.BorderWidth(1),
			s.BorderColor(s.RGBA(255, 255, 255, 0.18)),
		).Children(func() {
			ui.Box().Style(
				s.Width(10),
				s.Height(10),
				s.Radius(999),
				s.NoShrink(true),
				s.BorderWidth(2.2),
				s.BorderColor(s.Hex(circleAskRedHex)),
				s.Background(s.Transparent),
			)
			ui.Text(func() string {
				lang := LangZH
				if state.Lang != nil {
					lang = state.Lang.Get()
				}
				return circleAskLabel(lang, "canvas_hint")
			}).Style(
				s.FontSize(13),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Hex("#F8FAFC")),
				s.NoWrap(true),
			)
		})
	})

	if state.Strokes != nil {
		ui.Watch(func() int {
			st := state.Strokes.Get()
			n := len(st) * 1000
			for _, stroke := range st {
				n += len(stroke)
			}
			return n
		}, func(_, _ int) {
			canvas.Repaint()
		})
	}
}

// renderCircleAskRingIcon paints a crisp high-contrast red ring icon for LiveBar and QuickInput buttons.
func renderCircleAskRingIcon(size float32) {
	ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.NoShrink(true),
	).Draw(func(p *ui.Painter, r ui.Rect) {
		if p == nil || r.Empty() {
			return
		}
		cx := r.X + r.W*0.5
		cy := r.Y + r.H*0.5
		rad := min(r.W, r.H)*0.5 - 1.5
		if rad <= 0 {
			return
		}
		ring := (&ui.Path{}).Circle(cx, cy, rad)
		p.StrokePath(ring, 2.0, s.Hex(circleAskRedHex))
	})
}

// circleAskLabel returns localized Circle-to-Ask and speculative prefill copy for all 8 supported languages.
func circleAskLabel(lang Language, key string) string {
	dict := map[string]locale8{
		"canvas_hint": {
			zh: "拖动红笔圈选区域 · 松手提问 · Esc 取消",
			tw: "拖曳紅筆圈選區域 · 放開提問 · Esc 取消",
			en: "Drag to circle an area · Release to ask · Esc to cancel",
			ja: "ドラッグして赤ペンで囲む · 離して質問 · Escでキャンセル",
			de: "Ziehen zum Einkreisen · Loslassen zum Fragen · Esc zum Abbrechen",
			ko: "드래그해 빨간 원으로 표시 · 놓아서 질문 · Esc 취소",
			es: "Arrastra para rodear un área · Suelta para preguntar · Esc para cancelar",
			fr: "Glissez pour entourer une zone · Relâchez pour demander · Échap pour annuler",
		},
		"trigger_btn": {
			zh: "圈选提问",
			tw: "圈選提問",
			en: "Circle to Ask",
			ja: "囲んで質問",
			de: "Einkreisen & fragen",
			ko: "원 그려 질문",
			es: "Rodear y preguntar",
			fr: "Entourer et demander",
		},
		"pill_badge": {
			zh: "已圈选区域",
			tw: "已圈選區域",
			en: "Area circled",
			ja: "範囲を選択済み",
			de: "Bereich eingekreist",
			ko: "영역 선택됨",
			es: "Área rodeada",
			fr: "Zone entourée",
		},
		"pill_clear": {
			zh: "清除圈选",
			tw: "清除圈選",
			en: "Clear circled area",
			ja: "囲み選択をクリア",
			de: "Markierung löschen",
			ko: "선택 영역 지우기",
			es: "Quitar área rodeada",
			fr: "Effacer la zone entourée",
		},
		"default_prompt": {
			zh: "请看看我用红笔圈出的区域，说明这是什么或该怎么操作。",
			tw: "請看看我用紅筆圈出的區域，說明這是什麼或該怎麼操作。",
			en: "Explain what I circled in red or guide me on what to do next.",
			ja: "赤いペンで囲んだ部分が何か、または次の操作手順を教えてください。",
			de: "Erkläre, was ich rot eingekreist habe, oder zeige mir den nächsten Schritt.",
			ko: "빨간색으로 표시한 영역이 무엇인지 설명하거나 다음 행동을 알려 주세요.",
			es: "Explica lo que he rodeado en rojo o indícame qué hacer a continuación.",
			fr: "Expliquez ce que j'ai entouré en rouge ou guidez-moi pour la suite.",
		},
		"privacy_blocked": {
			zh: "当前窗口受隐私保护，已取消红笔圈选。",
			tw: "目前視窗受隱私保護，已取消紅筆圈選。",
			en: "Current window is privacy-protected; circle-to-ask canceled.",
			ja: "現在のウィンドウはプライバシー保護中のため、囲んで質問をキャンセルしました。",
			de: "Das aktuelle Fenster ist datenschutzgeschützt; Einkreisen abgebrochen.",
			ko: "현재 창은 개인정보 보호 중이므로 원 그려 질문이 취소되었습니다.",
			es: "La ventana actual está protegida por privacidad; se canceló la selección.",
			fr: "La fenêtre actuelle est protégée ; l'outil entourer a été annulé.",
		},
		"capture_unavailable": {
			zh: "当前无法截取屏幕画面，请检查屏幕录制权限或共享显示器设置。",
			tw: "目前無法擷取螢幕畫面，請檢查螢幕錄製權限或共享顯示器設定。",
			en: "Screen capture is unavailable; check Screen Recording permission or display sharing settings.",
			ja: "画面をキャプチャできません。画面収録の権限または共有ディスプレイ設定を確認してください。",
			de: "Bildschirmaufnahme nicht verfügbar. Prüfen Sie die Bildschirmaufnahme-Berechtigung oder Monitorfreigabe.",
			ko: "화면을 캡처할 수 없습니다. 화면 기록 권한 또는 모니터 공유 설정을 확인하세요.",
			es: "No se puede capturar la pantalla; revisa el permiso de grabación o la pantalla compartida.",
			fr: "Capture d'écran indisponible ; vérifiez l'autorisation d'enregistrement d'écran ou l'écran partagé.",
		},
		"hotkey_title": {
			zh: "红笔圈选提问",
			tw: "紅筆圈選提問",
			en: "Circle to Ask",
			ja: "赤ペンで囲んで質問",
			de: "Einkreisen & fragen",
			ko: "빨간 원 그려 질문",
			es: "Rodear y preguntar",
			fr: "Entourer et demander",
		},
		"hotkey_disable": {
			zh: "停用",
			tw: "停用",
			en: "Disable",
			ja: "無効化",
			de: "Deaktivieren",
			ko: "비활성화",
			es: "Desactivar",
			fr: "Désactiver",
		},
		"hotkey_enable": {
			zh: "恢复默认",
			tw: "恢復預設",
			en: "Use Default",
			ja: "デフォルトに戻す",
			de: "Standard",
			ko: "기본값 사용",
			es: "Usar predeterminado",
			fr: "Par défaut",
		},
		"hotkey_disabled_hint": {
			zh: "已停用全局快捷键（仍可通过悬浮岛按钮打开）",
			tw: "已停用全域快速鍵（仍可透過懸浮島按鈕開啟）",
			en: "Global shortcut disabled (still accessible from Floating Island)",
			ja: "グローバルショートカット無効（フローティングバーから利用可能）",
			de: "Globales Kürzel deaktiviert (weiterhin über die Floating Island nutzbar)",
			ko: "전역 단축키 비활성화됨(플로팅 바 버튼으로 계속 사용 가능)",
			es: "Atajo global desactivado (disponible desde la isla flotante)",
			fr: "Raccourci global désactivé (accessible via la barre flottante)",
		},
		"spec_prefill_title": {
			zh: "云端流式半句预请求",
			tw: "雲端串流半句預請求",
			en: "Cloud Streaming Speculative Prefill",
			ja: "クラウド応答の先行プリフィル",
			de: "Spekulatives Cloud-Streaming-Prefill",
			ko: "클라우드 스트리밍 선행 프리필",
			es: "Precarga especulativa en la nube",
			fr: "Préchargement spéculatif cloud",
		},
		"spec_prefill_desc": {
			zh: "本地模型默认启用零计费预热。开启后，云端 API 也会在语音半句时预请求以降低延迟，但可能增加额外 Token 用量。",
			tw: "本機模型預設啟用零計費預熱。開啟後，雲端 API 也會在語音半句時預請求以降低延遲，但可能增加額外 Token 用量。",
			en: "Local models enable zero-cost warm-up by default. When enabled, cloud APIs also prefill mid-utterance to cut latency, which may consume extra tokens.",
			ja: "ローカルモデルは無料で自動予熱します。有効にするとクラウド API も発話途中で先行リクエストし遅延を短縮しますが、トークン消費が増える場合があります。",
			de: "Lokale Modelle nutzen standardmäßig kostenloses Vorwärmen. Aktiviert senden auch Cloud-APIs vorab Anfragen, um die Latenz zu senken (möglicher Mehrverbrauch an Tokens).",
			ko: "로컬 모델은 무료 예열을 기본 활성화합니다. 켜면 클라우드 API도 발화 중간에 미리 요청해 지연을 줄이지만 추가 토큰을 사용할 수 있습니다.",
			es: "Los modelos locales activan el precalentamiento gratuito por defecto. Al activarlo, las API en la nube también precargan a mitad de frase para bajar la latencia (puede usar más tokens).",
			fr: "Les modèles locaux activent le préchauffage gratuit par défaut. Une fois activé, les API cloud préchargent aussi en cours de phrase pour réduire la latence (tokens supplémentaires possibles).",
		},
	}
	v, ok := dict[key]
	if !ok {
		return key
	}
	switch NormalizeLanguage(string(lang)) {
	case LangZH:
		return v.zh
	case LangZHTW:
		return v.tw
	case LangJA:
		return v.ja
	case LangDE:
		return v.de
	case LangKO:
		return v.ko
	case LangES:
		return v.es
	case LangFR:
		return v.fr
	default:
		return v.en
	}
}
