package ui

import (
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestResultCardAndDoneToastPlacementBounds(t *testing.T) {
	// Standard display: top-right ResultCard and bottom-center DoneToast stay inside workArea and do not overlap.
	wa := domain.Rect{X: 0, Y: 28, Width: 1280, Height: 692}
	card := ComputeResultCardBounds(wa, 360, 200)
	toast := ComputeDoneToastBounds(wa, 320, 62)

	if card.X+card.Width != wa.X+wa.Width-ResultCardEdgeMargin || card.Y != wa.Y+ResultCardEdgeMargin {
		t.Fatalf("unexpected top-right card bounds: %+v for workArea %+v", card, wa)
	}
	if toast.Y+toast.Height != wa.Y+wa.Height-DoneToastEdgeMargin {
		t.Fatalf("unexpected bottom-center toast bounds: %+v for workArea %+v", toast, wa)
	}
	if !card.Valid() || !toast.Valid() {
		t.Fatalf("invalid bounds card=%+v toast=%+v", card, toast)
	}

	// Negative multi-monitor coordinates.
	neg := domain.Rect{X: -1920, Y: -100, Width: 1920, Height: 1080}
	nc := ComputeResultCardBounds(neg, 360, 200)
	if nc.X < neg.X || nc.Y < neg.Y || nc.X+nc.Width > neg.X+neg.Width || nc.Y+nc.Height > neg.Y+neg.Height {
		t.Fatalf("negative monitor card out of bounds: %+v not inside %+v", nc, neg)
	}

	// Oversized card clamped cleanly inside tiny work area.
	tiny := domain.Rect{X: 10, Y: 20, Width: 200, Height: 120}
	tc := ComputeResultCardBounds(tiny, 500, 400)
	if tc.X != tiny.X || tc.Y != tiny.Y || tc.Width != tiny.Width || tc.Height != tiny.Height {
		t.Fatalf("tiny workArea clamp mismatch: got %+v want %+v", tc, tiny)
	}

	// Invalid work area falls back to safe positive rect.
	fc := ComputeResultCardBounds(domain.Rect{Width: -5, Height: 0}, 0, 0)
	if !fc.Valid() {
		t.Fatalf("expected valid fallback rect, got %+v", fc)
	}
}

func TestResultCardAndDoneToastWindowOptions(t *testing.T) {
	b := domain.Rect{X: 900, Y: 44, Width: 360, Height: 200}
	rcOpts := ResultCardWindowOptions(b)
	if !rcOpts.DisableFocus || !rcOpts.AlwaysOnTop || !rcOpts.Frameless || !rcOpts.Transparent || !rcOpts.Panel {
		t.Fatalf("ResultCardWindowOptions safety flags invalid: %+v", rcOpts)
	}
	if rcOpts.IgnoreMouseEvents {
		t.Fatalf("ResultCardWindowOptions must remain clickable, got IgnoreMouseEvents=true")
	}
	if rcOpts.Vibrancy != mygo.VibrancyNone || rcOpts.CornerRadius != 0 {
		t.Fatalf("ResultCardWindowOptions must keep VibrancyNone & CornerRadius=0: %+v", rcOpts)
	}

	dtOpts := DoneToastWindowOptions(domain.Rect{X: 480, Y: 640, Width: 320, Height: 62})
	if !dtOpts.DisableFocus || !dtOpts.IgnoreMouseEvents || !dtOpts.AlwaysOnTop || !dtOpts.Frameless || !dtOpts.Transparent || !dtOpts.Panel {
		t.Fatalf("DoneToastWindowOptions safety flags invalid: %+v", dtOpts)
	}
	if dtOpts.Vibrancy != mygo.VibrancyNone || dtOpts.CornerRadius != 0 {
		t.Fatalf("DoneToastWindowOptions must keep VibrancyNone & CornerRadius=0: %+v", dtOpts)
	}
}

func drainUIPoster(ch <-chan func()) {
	for {
		select {
		case fn := <-ch:
			fn()
		default:
			return
		}
	}
}

func TestResultCardGenCancelHoverAndPinPause(t *testing.T) {
	st := NewResultCardState(LangEN)
	defer st.Hide()
	st.SetAutoHideDuration(40 * time.Millisecond)

	postCh := make(chan func(), 32)
	var postMu sync.Mutex
	var postedCount int
	st.SetUIPoster(func(fn func()) {
		postMu.Lock()
		postedCount++
		postMu.Unlock()
		postCh <- fn
	})

	// Show gen 1, then immediately show gen 2; stale gen 1 expiry must NOT hide gen 2.
	st.Show("First", "Body 1", "", false)
	gen1 := st.Generation()
	st.Show("Second", "Body 2", "meta", true)
	gen2 := st.Generation()
	drainUIPoster(postCh)
	if gen2 <= gen1 {
		t.Fatalf("expected monotonic generation increase: gen1=%d gen2=%d", gen1, gen2)
	}
	st.expireIfCurrent(gen1)
	drainUIPoster(postCh)
	if !st.Visible.Peek() || st.Title.Peek() != "Second" {
		t.Fatalf("stale gen %d hid active card gen %d", gen1, gen2)
	}

	// Hover pauses auto-hide past the timeout.
	st.SetHovered(true)
	drainUIPoster(postCh)
	time.Sleep(70 * time.Millisecond)
	drainUIPoster(postCh)
	if !st.Visible.Peek() {
		t.Fatal("hovered ResultCard auto-hid unexpectedly")
	}

	// Pin also keeps card visible after leaving hover.
	st.SetPinned(true)
	st.SetHovered(false)
	drainUIPoster(postCh)
	time.Sleep(70 * time.Millisecond)
	drainUIPoster(postCh)
	if !st.Visible.Peek() {
		t.Fatal("pinned ResultCard auto-hid unexpectedly")
	}

	// Unpinning while not hovered restarts auto-hide.
	st.SetPinned(false)
	deadline := time.Now().Add(500 * time.Millisecond)
	for st.Visible.Peek() && time.Now().Before(deadline) {
		drainUIPoster(postCh)
		time.Sleep(10 * time.Millisecond)
	}
	drainUIPoster(postCh)
	if st.Visible.Peek() || st.IsVisible() {
		t.Fatal("ResultCard did not auto-hide after unpinning")
	}
	postMu.Lock()
	defer postMu.Unlock()
	if postedCount == 0 {
		t.Fatal("expected UI poster to be called for state mutations")
	}
}

func TestResultCardDelayedPosterShowThenSetHoveredFalseStaysVisible(t *testing.T) {
	st := NewResultCardState(LangEN)
	defer st.Hide()
	st.SetAutoHideDuration(200 * time.Millisecond)

	postCh := make(chan func(), 16)
	st.SetUIPoster(func(fn func()) { postCh <- fn })

	// Enqueue Show without draining poster, then immediately trigger SetHovered(false) & SetPinned(false).
	st.Show("Answer", "Still visible", "meta", false)
	st.SetHovered(false)
	st.SetPinned(false)

	drainUIPoster(postCh)
	if !st.Visible.Peek() || !st.IsVisible() {
		t.Fatal("SetHovered(false)/SetPinned(false) must not drop pending Show visibility update")
	}
	if st.Title.Peek() != "Answer" || st.Body.Peek() != "Still visible" {
		t.Fatalf("unexpected card content after drain: title=%q body=%q", st.Title.Peek(), st.Body.Peek())
	}
}

func TestDoneToastAutoHideAndStaleGen(t *testing.T) {
	st := NewDoneToastState(LangZH)
	defer st.Hide()
	st.SetAutoHideDuration(35 * time.Millisecond)
	postCh := make(chan func(), 32)
	st.SetUIPoster(func(fn func()) { postCh <- fn })

	st.Show("已插入", "Ctrl+Z 撤销")
	gen1 := st.Generation()
	st.Show("第二次插入", "")
	drainUIPoster(postCh)
	st.expireIfCurrent(gen1)
	drainUIPoster(postCh)
	if !st.Visible.Peek() || st.Message.Peek() != "第二次插入" {
		t.Fatalf("stale toast gen %d hid current toast", gen1)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for st.Visible.Peek() && time.Now().Before(deadline) {
		drainUIPoster(postCh)
		time.Sleep(10 * time.Millisecond)
	}
	drainUIPoster(postCh)
	if st.Visible.Peek() || st.IsVisible() {
		t.Fatal("DoneToast did not auto-hide")
	}
}

func TestResultCardAndDoneToastRenderViews(t *testing.T) {
	rc := NewResultCardState(LangEN)
	defer rc.Hide()
	var copied, inserted string
	var closed int
	rc.OnCopy = func(text string) { copied = text }
	rc.OnInsert = func(text string) { inserted = text }
	rc.OnClose = func() { closed++ }
	rc.Show("Dictation Result", "Hello Dive Makeup", "Fallback copy mode", true)

	tt := mygoui.NewTester(func() { renderResultCardView(rc) }, 380, 220)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Dictation Result") || !tt.HasText("Hello Dive Makeup") {
		t.Fatalf("ResultCard missing expected text; texts=%v", tt.Texts())
	}
	if err := tt.Click("Pin"); err != nil {
		t.Fatalf("click Pin: %v", err)
	}
	tt.Frame()
	if !rc.Pinned.Peek() || !tt.HasText("Unpin") {
		t.Fatalf("expected Pin toggle to switch to Unpin; pinned=%v texts=%v", rc.Pinned.Peek(), tt.Texts())
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tt.Frame()
	if copied != "Hello Dive Makeup" || !tt.HasText("Copied") {
		t.Fatalf("copy failed: copied=%q texts=%v", copied, tt.Texts())
	}
	if err := tt.Click("Insert at cursor"); err != nil {
		t.Fatalf("click Insert: %v", err)
	}
	if inserted != "Hello Dive Makeup" {
		t.Fatalf("inserted=%q, want Hello Dive Makeup", inserted)
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click Close: %v", err)
	}
	tt.Frame()
	if closed != 1 || rc.Visible.Peek() {
		t.Fatalf("close failed: closed=%d visible=%v", closed, rc.Visible.Peek())
	}

	dt := NewDoneToastState(LangEN)
	defer dt.Hide()
	dt.Show("Inserted at cursor", "Cmd+Z to undo")
	tt2 := mygoui.NewTester(func() { renderDoneToastView(dt) }, 340, 80)
	defer tt2.Close()
	tt2.Frame()
	if !tt2.HasText("Inserted at cursor") || !tt2.HasText("Cmd+Z to undo") {
		t.Fatalf("DoneToast missing expected text; texts=%v", tt2.Texts())
	}
}
