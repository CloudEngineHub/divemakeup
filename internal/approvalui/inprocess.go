package approvalui

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

// InProcessDecision carries an approval decision produced by the in-process approval window.
type InProcessDecision struct {
	ChallengeID        string
	ChallengeNonce     string
	Epoch              uint64
	Approved           bool
	SetSafetyMode      string
	Origin             string
	AllowAppForSession bool
	SubmittedAt        time.Time
}

// InProcessCallbacks connects an InProcessController to the host process's SafetyBroker.
type InProcessCallbacks struct {
	SubmitDecision               func(ctx context.Context, dec InProcessDecision) error
	MarkShown                    func(ctx context.Context, req ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error)
	ReportWindowBounds           func(challengeID string, epoch uint64, rect domain.Rect)
	ReportPointerEdge            func(pressed bool)
	ReportWindowFocused          func(focused bool)
	ReportWindowFocusedChallenge func(challengeID string, epoch uint64, focused bool)
}

type boundsReport struct {
	challengeID string
	epoch       uint64
	bounds      domain.Rect
}

type pointerEdgeReport struct {
	challengeID string
	epoch       uint64
	pressed     bool
}

type queuedChallenge struct {
	ch  ipc.ApprovalChallengePayload
	gen uint64
}

// InProcessController hosts a single reusable, hidden mygo.Window inside dive-launcher's mygo.App.
// It never configures global mygo.App policy/menu/languages and never calls mygo.App.Quit.
type InProcessController struct {
	callbacks InProcessCallbacks
	logger    *slog.Logger

	mu               sync.Mutex
	stateGen         uint64
	initScheduled    bool
	initializing     bool
	pendingChallenge *ipc.ApprovalChallengePayload
	pendingGen       uint64
	expiryCancel     context.CancelFunc
	activeExpCID     string
	activeExpEpoch   uint64
	activeExpGen     uint64

	ctx           context.Context
	cancel        context.CancelFunc
	model         *ApprovalModel
	win           *mygo.Window
	coord         *persistentApprovalCoordinator
	lastSetPos    mygo.Point
	boundsCh      chan boundsReport
	pointerEdgeCh chan pointerEdgeReport
	showCh        chan queuedChallenge

	shutdown    atomic.Bool
	destroyOnce sync.Once
}

// NewInProcessController creates a controller ready to attach to the host mygo.App UI thread.
func NewInProcessController(callbacks InProcessCallbacks, logger *slog.Logger) *InProcessController {
	return &InProcessController{
		callbacks: callbacks,
		logger:    logger,
	}
}

func (c *InProcessController) currentStateGen() uint64 {
	c.mu.Lock()
	gen := c.stateGen
	c.mu.Unlock()
	return gen
}

func (c *InProcessController) setLastSetPos(pos mygo.Point) {
	c.mu.Lock()
	c.lastSetPos = pos
	c.mu.Unlock()
}

func (c *InProcessController) getLastSetPos() mygo.Point {
	c.mu.Lock()
	pos := c.lastSetPos
	c.mu.Unlock()
	return pos
}

func (c *InProcessController) clearExpiryTimerLocked() {
	if c.expiryCancel != nil {
		c.expiryCancel()
		c.expiryCancel = nil
	}
	c.activeExpCID = ""
	c.activeExpEpoch = 0
	c.activeExpGen = 0
}

func (c *InProcessController) scheduleExpiry(ctx context.Context, coord *persistentApprovalCoordinator, gen uint64, cid string, epoch uint64, expiresAt time.Time) {
	if expiresAt.IsZero() {
		return
	}
	if ttl := time.Until(expiresAt); ttl > 0 {
		expCtx, expCancel := context.WithCancel(ctx)
		c.mu.Lock()
		if c.stateGen == gen && !c.shutdown.Load() {
			c.clearExpiryTimerLocked()
			c.expiryCancel = expCancel
			c.activeExpCID = cid
			c.activeExpEpoch = epoch
			c.activeExpGen = gen
			c.mu.Unlock()
		} else {
			c.mu.Unlock()
			expCancel()
			return
		}
		go func(waitCtx context.Context, g uint64, cID string, ep uint64, wait time.Duration) {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-waitCtx.Done():
				return
			case <-timer.C:
				if c.shutdown.Load() || c.currentStateGen() != g {
					return
				}
				coord.expireChallenge(ctx, cID, ep)
			}
		}(expCtx, gen, cid, epoch, ttl+25*time.Millisecond)
	} else {
		go coord.expireChallenge(ctx, cid, epoch)
	}
}

func enqueueBoundsKeepLatest(ch chan boundsReport, rep boundsReport) {
	if ch == nil || strings.TrimSpace(rep.challengeID) == "" || rep.epoch == 0 || !rep.bounds.Valid() {
		return
	}
	// Keep-latest non-blocking push so UI callbacks (OnMove / showWindow) never block.
	select {
	case ch <- rep:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- rep:
		default:
		}
	}
}

func enqueuePointerEdgePreferPress(ch chan pointerEdgeReport, rep pointerEdgeReport) {
	if ch == nil || strings.TrimSpace(rep.challengeID) == "" || rep.epoch == 0 {
		return
	}
	select {
	case ch <- rep:
	default:
		// Prefer preserving Press edges so unpositioned Linux evdev click pairing succeeds.
		if rep.pressed {
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- rep:
			default:
			}
		}
	}
}

func enqueueChallengeKeepLatest(ch chan queuedChallenge, req queuedChallenge) {
	if ch == nil {
		return
	}
	select {
	case ch <- req:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- req:
		default:
		}
	}
}

func (c *InProcessController) submitDecisionCallback(ctx context.Context, payload ipc.ApprovalDecisionPayload) error {
	return c.submitDecisionFullCallback(ctx, payload, "", false)
}

func (c *InProcessController) submitDecisionFullCallback(ctx context.Context, payload ipc.ApprovalDecisionPayload, origin string, allowAppForSession bool) error {
	if c.callbacks.SubmitDecision == nil {
		return errors.New("approval decision callback not configured")
	}
	submittedAt := time.Now().UTC()
	if payload.SubmittedAtUnix > 0 {
		submittedAt = time.UnixMilli(payload.SubmittedAtUnix).UTC()
	}
	return c.callbacks.SubmitDecision(ctx, InProcessDecision{
		ChallengeID:        payload.ChallengeID,
		ChallengeNonce:     payload.ChallengeNonce,
		Epoch:              payload.Epoch,
		Approved:           payload.Approved,
		SetSafetyMode:      payload.SetSafetyMode,
		Origin:             origin,
		AllowAppForSession: allowAppForSession,
		SubmittedAt:        submittedAt,
	})
}

func (c *InProcessController) rejectAlreadyExpired(ch ipc.ApprovalChallengePayload) {
	go func(expired ipc.ApprovalChallengePayload) {
		callCtx, callCancel := context.WithTimeout(context.Background(), expiryCallTimeout)
		defer callCancel()
		err := c.submitDecisionCallback(callCtx, ipc.ApprovalDecisionPayload{
			ChallengeID:     expired.ChallengeID,
			ChallengeNonce:  expired.ChallengeNonce,
			Epoch:           expired.Epoch,
			Approved:        false,
			SubmittedAtUnix: time.Now().UTC().UnixMilli(),
		})
		if err != nil && !isTerminalApprovalError(err) && c.logger != nil {
			c.logger.Error("failed to reject already-expired challenge", "challenge_id", expired.ChallengeID, "epoch", expired.Epoch, "reason", "expired", "err", err)
		}
	}(ch)
}

func (c *InProcessController) reportBoundsSync(chID string, epoch uint64, rect domain.Rect) {
	if c.callbacks.ReportWindowBounds == nil || strings.TrimSpace(chID) == "" || epoch == 0 || !rect.Valid() {
		return
	}
	c.callbacks.ReportWindowBounds(chID, epoch, rect)
}

func (c *InProcessController) reportFocus(chID string, epoch uint64, focused bool) {
	if c.callbacks.ReportWindowFocusedChallenge != nil {
		c.callbacks.ReportWindowFocusedChallenge(chID, epoch, focused)
		return
	}
	if c.callbacks.ReportWindowFocused != nil {
		c.callbacks.ReportWindowFocused(focused)
	}
}

// InitOnUIThread creates the persistent hidden approval window on the owning mygo.App UI thread.
// Call this from inside mygo.App.WhenReady. It is safe to call multiple times (subsequent calls are no-ops).
func (c *InProcessController) InitOnUIThread() {
	c.mu.Lock()
	if c.shutdown.Load() || c.win != nil || c.initializing {
		c.mu.Unlock()
		return
	}
	c.initializing = true
	c.initScheduled = true
	if c.ctx == nil {
		c.ctx, c.cancel = context.WithCancel(context.Background())
	}
	ctx := c.ctx
	c.mu.Unlock()

	model := NewApprovalModel(Prompt{
		ChallengeID:   "idle",
		ActionSummary: "Waiting for broker challenge",
		ArmDelay:      120 * time.Millisecond,
	}, time.Now)
	model.Invalidate()

	opts := ApprovalWindowOptions(model)
	pos := SafeApprovalWindowPosition(0, 0, false)
	opts.Position = &pos
	opts.Hidden = true
	w := mygo.NewWindow(opts)
	w.SetContentProtection(approvalContentProtection)
	if len(approvalAppIconPNG) > 0 {
		_ = w.SetIcon(approvalAppIconPNG)
	}

	boundsCh := make(chan boundsReport, 1)
	pointerEdgeCh := make(chan pointerEdgeReport, 8)
	showCh := make(chan queuedChallenge, 1)

	var coord *persistentApprovalCoordinator
	model.OnWindowPointerEdge = func(pressed bool) {
		if coord == nil {
			return
		}
		chID, epoch, ok := coord.activeIdentity()
		if !ok {
			return
		}
		enqueuePointerEdgePreferPress(pointerEdgeCh, pointerEdgeReport{
			challengeID: chID,
			epoch:       epoch,
			pressed:     pressed,
		})
	}

	coord = &persistentApprovalCoordinator{
		model:     model,
		logger:    c.logger,
		send:      c.submitDecisionCallback,
		sendFull:  c.submitDecisionFullCallback,
		markShown: c.callbacks.MarkShown,
		onExpiryUpdated: func(cid string, epoch uint64, expiresAt time.Time) {
			c.mu.Lock()
			match := !c.shutdown.Load() && c.activeExpCID == cid && c.activeExpEpoch == epoch
			gen := c.activeExpGen
			c.mu.Unlock()
			if match && coord.matches(cid, epoch) {
				c.scheduleExpiry(ctx, coord, gen, cid, epoch, expiresAt)
			}
		},
		runOnUI: func(fn func()) {
			if c.shutdown.Load() {
				return
			}
			w.Update(fn)
		},
		showWindow: func() {
			if c.shutdown.Load() {
				return
			}
			p := SafeApprovalWindowPosition(model.Prompt.TargetX, model.Prompt.TargetY, model.Prompt.HasTarget)
			c.setLastSetPos(p)
			w.SetPosition(p.X, p.Y)
			preBounds := windowOuterRect(w, p)
			if chID, epoch, ok := coord.activeIdentity(); ok {
				enqueueBoundsKeepLatest(boundsCh, boundsReport{challengeID: chID, epoch: epoch, bounds: preBounds})
			}
			w.Show()
			w.Focus()
			if shownBounds := windowOuterRect(w, p); shownBounds != preBounds {
				if chID, epoch, ok := coord.activeIdentity(); ok {
					enqueueBoundsKeepLatest(boundsCh, boundsReport{challengeID: chID, epoch: epoch, bounds: shownBounds})
				}
			}
		},
		hideWindow:      w.Hide,
		isWindowVisible: w.IsVisible,
		callTimeout:     decisionCallTimeout,
		retryDelay:      decisionRetryDelay,
		expiryTimeout:   expiryCallTimeout,
	}

	w.OnShow(func() {
		model.MarkShown()
		coord.notifyChallengeShown(ctx)
	})
	w.OnMove(func() {
		if chID, epoch, ok := coord.activeIdentity(); ok && w.IsVisible() {
			enqueueBoundsKeepLatest(boundsCh, boundsReport{
				challengeID: chID,
				epoch:       epoch,
				bounds:      windowOuterRect(w, c.getLastSetPos()),
			})
		}
	})
	w.OnFocus(func() {
		chID, epoch, ok := coord.activeIdentity()
		focused := !c.shutdown.Load() && ok && w.IsVisible()
		model.OnWindowFocus(focused)
		c.reportFocus(chID, epoch, focused)
	})
	w.OnBlur(func() {
		chID, epoch, _ := coord.activeIdentity()
		model.MarkHiddenOrBlurred()
		c.reportFocus(chID, epoch, false)
	})
	w.OnHide(func() {
		chID, epoch, _ := coord.activeIdentity()
		model.MarkHiddenOrBlurred()
		c.reportFocus(chID, epoch, false)
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if c.shutdown.Load() {
			return
		}
		e.PreventDefault()
		if coord.isSending() {
			return
		}
		if coord.hasActive() && model.Decided.Get() == "pending" {
			model.Reject()
		} else {
			w.Hide()
		}
	})
	model.OnDecisionWithMode = func(approved bool, setSafetyMode string) {
		coord.submitDecisionFull(ctx, approved, setSafetyMode, "", false, true)
	}
	model.OnDecisionFull = func(approved bool, setSafetyMode string, origin string, allowAppForSession bool) {
		coord.submitDecisionFull(ctx, approved, setSafetyMode, origin, allowAppForSession, true)
	}

	c.mu.Lock()
	if c.shutdown.Load() {
		c.initializing = false
		c.mu.Unlock()
		c.destroyOnce.Do(func() {
			model.Invalidate()
			w.Hide()
			w.Destroy()
		})
		return
	}
	c.model = model
	c.win = w
	c.coord = coord
	c.lastSetPos = pos
	c.boundsCh = boundsCh
	c.pointerEdgeCh = pointerEdgeCh
	c.showCh = showCh
	c.initializing = false

	pending := c.pendingChallenge
	pendingGen := c.pendingGen
	currentGen := c.stateGen
	c.pendingChallenge = nil
	c.pendingGen = 0
	c.mu.Unlock()

	go c.runBoundsWorker(ctx, coord, boundsCh)
	go c.runPointerEdgeWorker(ctx, coord, pointerEdgeCh)
	go c.runShowWorker(ctx, w, model, coord, boundsCh, showCh)

	if pending != nil && pendingGen == currentGen {
		enqueueChallengeKeepLatest(showCh, queuedChallenge{ch: *pending, gen: pendingGen})
	}
}

func (c *InProcessController) runBoundsWorker(ctx context.Context, coord *persistentApprovalCoordinator, boundsCh <-chan boundsReport) {
	for {
		select {
		case <-ctx.Done():
			return
		case rep := <-boundsCh:
			if c.shutdown.Load() || !coord.matches(rep.challengeID, rep.epoch) {
				continue
			}
			c.reportBoundsSync(rep.challengeID, rep.epoch, rep.bounds)
		}
	}
}

func (c *InProcessController) runPointerEdgeWorker(ctx context.Context, coord *persistentApprovalCoordinator, pointerEdgeCh <-chan pointerEdgeReport) {
	for {
		select {
		case <-ctx.Done():
			return
		case rep := <-pointerEdgeCh:
			if c.shutdown.Load() || !coord.matches(rep.challengeID, rep.epoch) {
				continue
			}
			if c.callbacks.ReportPointerEdge != nil {
				c.callbacks.ReportPointerEdge(rep.pressed)
			}
		}
	}
}

func (c *InProcessController) runShowWorker(
	ctx context.Context,
	w *mygo.Window,
	model *ApprovalModel,
	coord *persistentApprovalCoordinator,
	boundsCh chan boundsReport,
	showCh <-chan queuedChallenge,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-showCh:
			if c.shutdown.Load() || c.currentStateGen() != req.gen {
				continue
			}
			chCopy := req.ch
			expiresAt := time.UnixMilli(chCopy.ExpiresAtUnix)
			// Codex P1-20: Never display an already-expired challenge; immediately reject fail-closed.
			if !expiresAt.IsZero() && !time.Now().Before(expiresAt) {
				c.rejectAlreadyExpired(chCopy)
				continue
			}

			// 1. Reposition the hidden window on the UI thread and read its real outer bounds.
			boundsReady := make(chan domain.Rect, 1)
			w.Update(func() {
				defer close(boundsReady)
				if c.shutdown.Load() || c.currentStateGen() != req.gen {
					return
				}
				coord.setActive(chCopy)
				model.LoadPrompt(approvalPromptFromChallenge(chCopy, expiresAt))
				w.SetTitle(approvalCopyFor(model.currentLangPeek()).windowTitle)
				// Force a real hidden -> shown transition so OnShow starts the arming timer
				// strictly after the new prompt has been committed to the window (Codex P1-19).
				if w.IsVisible() {
					w.Hide()
				}
				pos := SafeApprovalWindowPosition(model.Prompt.TargetX, model.Prompt.TargetY, model.Prompt.HasTarget)
				c.setLastSetPos(pos)
				w.SetPosition(pos.X, pos.Y)
				boundsReady <- windowOuterRect(w, pos)
			})
			var preBounds domain.Rect
			var ok bool
			select {
			case preBounds, ok = <-boundsReady:
				if !ok {
					continue
				}
			case <-ctx.Done():
				return
			}

			if c.shutdown.Load() || c.currentStateGen() != req.gen || !coord.matches(chCopy.ChallengeID, chCopy.Epoch) {
				continue
			}

			// 2. Prime active expiry identity before Show() so an immediate MarkShown callback
			// cannot be clobbered by the pre-show expiresAt value.
			c.mu.Lock()
			if c.stateGen == req.gen && !c.shutdown.Load() {
				c.clearExpiryTimerLocked()
				c.activeExpCID = chCopy.ChallengeID
				c.activeExpEpoch = chCopy.Epoch
				c.activeExpGen = req.gen
			}
			c.mu.Unlock()
			// Synchronously report real outer window bounds BEFORE showing the window so the
			// watcher covers the exact dialog rect from the first frame.
			c.reportBoundsSync(chCopy.ChallengeID, chCopy.Epoch, preBounds)

			// 3. Show & focus only if this challenge is still active and unexpired, and re-sync
			// asynchronously if the OS clamped window bounds on Show (e.g., menu bar offset).
			w.Update(func() {
				if c.shutdown.Load() || c.currentStateGen() != req.gen || !coord.matches(chCopy.ChallengeID, chCopy.Epoch) {
					return
				}
				if !expiresAt.IsZero() && !time.Now().Before(expiresAt) {
					return
				}
				w.Show()
				w.Focus()
				if shownBounds := windowOuterRect(w, c.getLastSetPos()); shownBounds != preBounds {
					enqueueBoundsKeepLatest(boundsCh, boundsReport{
						challengeID: chCopy.ChallengeID,
						epoch:       chCopy.Epoch,
						bounds:      shownBounds,
					})
				}
			})

			// 4. Automatically expire challenge and notify broker fail-closed before clearing.
			if authExp, ok := coord.activeExpiry(chCopy.ChallengeID, chCopy.Epoch); ok {
				expiresAt = authExp
			}
			c.scheduleExpiry(ctx, coord, req.gen, chCopy.ChallengeID, chCopy.Epoch, expiresAt)
		}
	}
}

// ShowChallenge displays ch on the reused hidden approval window (thread-safe).
// If InitOnUIThread has not run yet, the latest challenge is queued and mygo.App.WhenReady is
// registered lazily to initialize the window on the UI thread.
func (c *InProcessController) ShowChallenge(ch ipc.ApprovalChallengePayload) {
	if c.shutdown.Load() {
		return
	}
	expiresAt := time.UnixMilli(ch.ExpiresAtUnix)
	if !expiresAt.IsZero() && !time.Now().Before(expiresAt) {
		c.rejectAlreadyExpired(ch)
		return
	}

	c.mu.Lock()
	if c.shutdown.Load() {
		c.mu.Unlock()
		return
	}
	c.stateGen++
	myGen := c.stateGen
	c.clearExpiryTimerLocked()
	if c.win == nil {
		chCopy := ch
		c.pendingChallenge = &chCopy
		c.pendingGen = myGen
		needSchedule := !c.initScheduled
		if needSchedule {
			c.initScheduled = true
		}
		c.mu.Unlock()
		if needSchedule {
			mygo.App.WhenReady(c.InitOnUIThread)
		}
		return
	}
	showCh := c.showCh
	c.mu.Unlock()

	enqueueChallengeKeepLatest(showCh, queuedChallenge{ch: ch, gen: myGen})
}

// ClearChallenges invalidates any pending/active challenge and hides the reused window
// without quitting mygo.App.
func (c *InProcessController) ClearChallenges() {
	var chID string
	var epoch uint64
	c.mu.Lock()
	c.stateGen++
	myGen := c.stateGen
	c.pendingChallenge = nil
	c.pendingGen = 0
	c.clearExpiryTimerLocked()
	if c.coord != nil {
		chID, epoch, _ = c.coord.activeIdentity()
		c.coord.clearAll()
	}
	win := c.win
	model := c.model
	c.mu.Unlock()
	c.reportFocus(chID, epoch, false)

	if win == nil || c.shutdown.Load() {
		return
	}
	win.Update(func() {
		if c.shutdown.Load() || c.currentStateGen() != myGen {
			return
		}
		model.Invalidate()
		if win.IsVisible() {
			win.Hide()
		}
	})
}

// Shutdown stops background workers and hides/destroys the approval window on app exit.
// Safe to call multiple times and from either the UI thread or a background goroutine.
func (c *InProcessController) Shutdown() {
	c.shutdown.Store(true)

	c.mu.Lock()
	c.stateGen++
	c.pendingChallenge = nil
	c.pendingGen = 0
	c.clearExpiryTimerLocked()
	if c.coord != nil {
		c.coord.clearAll()
	}
	cancel := c.cancel
	c.cancel = nil
	win := c.win
	model := c.model
	c.mu.Unlock()
	c.reportFocus("", 0, false)

	if cancel != nil {
		cancel()
	}
	if win == nil {
		return
	}
	mygo.RunOnMain(func() {
		c.destroyOnce.Do(func() {
			if model != nil {
				model.Invalidate()
			}
			win.Hide()
			win.Destroy()
		})
	})
}
