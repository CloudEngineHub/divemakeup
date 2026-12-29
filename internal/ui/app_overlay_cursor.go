package ui

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/dsl"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func (a *DesktopApp) primaryOverlayDisplayID() string {
	a.sandboxMu.RLock()
	physID := a.primaryDisplayID
	sbID := a.sandboxDisplayID
	a.sandboxMu.RUnlock()
	if physID != "" {
		return physID
	}
	if sbID != "" {
		return sbID
	}
	return tutor.SandboxFlyerDisplayID
}

type overlayDisplayMeta struct {
	Origin domain.Point // Desktop logical origin (Bounds.X, Bounds.Y)
	Size   domain.Size  // Logical display size (Bounds.Width, Bounds.Height)
	Scale  float64      // Display scale factor (default 1.0)
	Inset  domain.Point // WorkArea origin offset relative to Bounds origin
}

func lookupDisplayMeta(metas map[string]overlayDisplayMeta, id string, geom tutor.OverlayGeometry) overlayDisplayMeta {
	if m, ok := metas[id]; ok {
		if !isFiniteFloat64(m.Scale) || m.Scale <= 0 {
			m.Scale = 1.0
		}
		return m
	}
	return overlayDisplayMeta{
		Size:  geom.LogicalSize,
		Scale: 1.0,
		Inset: geom.OverlayInset,
	}
}

func desktopDisplayBounds(geom tutor.OverlayGeometry, meta overlayDisplayMeta, goos string) domain.Rect {
	w := geom.LogicalSize.Width
	h := geom.LogicalSize.Height
	if w <= 0 || h <= 0 {
		w = meta.Size.Width
		h = meta.Size.Height
	}
	scale := 1.0
	if strings.EqualFold(goos, "windows") && isFiniteFloat64(meta.Scale) && meta.Scale > 0 {
		scale = meta.Scale
	}
	return domain.Rect{
		X:      meta.Origin.X * scale,
		Y:      meta.Origin.Y * scale,
		Width:  w * scale,
		Height: h * scale,
	}
}

func projectDesktopPointToOverlay(pt domain.Point, geom tutor.OverlayGeometry, meta overlayDisplayMeta, goos string) domain.Point {
	scale := 1.0
	physOrigin := meta.Origin
	if strings.EqualFold(goos, "windows") && isFiniteFloat64(meta.Scale) && meta.Scale > 0 {
		scale = meta.Scale
		physOrigin = domain.Point{X: meta.Origin.X * scale, Y: meta.Origin.Y * scale}
	}
	return domain.Point{
		X: (pt.X-physOrigin.X)/scale - geom.OverlayInset.X,
		Y: (pt.Y-physOrigin.Y)/scale - geom.OverlayInset.Y,
	}
}

func projectDesktopRectToOverlay(r domain.Rect, geom tutor.OverlayGeometry, meta overlayDisplayMeta, goos string) domain.Rect {
	scale := 1.0
	physOrigin := meta.Origin
	if strings.EqualFold(goos, "windows") && isFiniteFloat64(meta.Scale) && meta.Scale > 0 {
		scale = meta.Scale
		physOrigin = domain.Point{X: meta.Origin.X * scale, Y: meta.Origin.Y * scale}
	}
	return domain.Rect{
		X:      (r.X-physOrigin.X)/scale - geom.OverlayInset.X,
		Y:      (r.Y-physOrigin.Y)/scale - geom.OverlayInset.Y,
		Width:  r.Width / scale,
		Height: r.Height / scale,
	}
}

func (a *DesktopApp) resolveExecutionDisplay(av *uiclient.ActionVisualFeedback) (targetDispID string, geom tutor.OverlayGeometry, meta overlayDisplayMeta, bound bool) {
	if a.OverlayManager == nil || av == nil {
		return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
	}
	a.sandboxMu.RLock()
	metas := a.displayMetas
	primaryID := a.primaryDisplayID
	a.sandboxMu.RUnlock()

	explicitID := strings.TrimSpace(av.DisplayID)
	if explicitID != "" {
		g, ok := a.OverlayManager.DisplayOverlayGeometry(explicitID)
		if !ok {
			return explicitID, tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
		}
		return explicitID, g, lookupDisplayMeta(metas, explicitID, g), true
	}

	boundIDs := a.OverlayManager.BoundDisplayIDs()
	if len(boundIDs) == 0 {
		return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
	}
	var probe domain.Point
	hasProbe := false
	if av.TargetX != 0 || av.TargetY != 0 {
		probe = domain.Point{X: av.TargetX, Y: av.TargetY}
		hasProbe = true
	} else if av.TargetRect != nil && av.TargetRect.Valid() {
		probe = domain.Point{
			X: av.TargetRect.X + av.TargetRect.Width/2,
			Y: av.TargetRect.Y + av.TargetRect.Height/2,
		}
		hasProbe = true
	}
	if hasProbe && probe.Valid() {
		for _, id := range boundIDs {
			g, ok := a.OverlayManager.DisplayOverlayGeometry(id)
			if !ok {
				continue
			}
			m := lookupDisplayMeta(metas, id, g)
			if desktopDisplayBounds(g, m, runtime.GOOS).Contains(probe) {
				return id, g, m, true
			}
		}
	}
	if primaryID != "" {
		if g, ok := a.OverlayManager.DisplayOverlayGeometry(primaryID); ok {
			return primaryID, g, lookupDisplayMeta(metas, primaryID, g), true
		}
	}
	firstID := boundIDs[0]
	if g, ok := a.OverlayManager.DisplayOverlayGeometry(firstID); ok {
		return firstID, g, lookupDisplayMeta(metas, firstID, g), true
	}
	return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
}

// localizeActionVisualBadge converts a sanitized broker ActionVisualFeedback event into a short
// localized micro-badge. Raw typed text is NEVER echoed: type actions always display ActionBadgeTyping.
func localizeActionVisualBadge(lang Language, av *uiclient.ActionVisualFeedback) string {
	if av == nil {
		return ""
	}
	c := copyFor(lang)
	switch av.Phase {
	case "pre_hover":
		return actionFeedbackDefaultLabel("pre_hover", lang)
	case "pending_approval":
		return c.ActionBadgePending
	case "denied":
		if av.BadgeText == "Target changed" {
			return c.ActionBadgeTargetChanged
		}
		return c.ActionBadgeNotApproved
	case "takeover":
		return c.ActionBadgeTookOver
	}
	switch av.ActionKind {
	case "type":
		return c.ActionBadgeTyping
	case "click":
		return c.ActionBadgeClick
	case "double_click":
		return c.ActionBadgeDoubleClick
	case "right_click":
		return c.ActionBadgeRightClick
	case "drag":
		return c.ActionBadgeDrag
	case "scroll":
		return c.ActionBadgeScroll
	case "focus_window":
		return c.ActionBadgeFocus
	case "open_url":
		return v078For(lang).ActionBadgeOpenURL
	case "open_app":
		return v078For(lang).ActionBadgeOpenApp
	case "hotkey":
		if isSafeHotkeyBadge(av.BadgeText) {
			return strings.TrimSpace(av.BadgeText)
		}
		return ""
	default:
		return ""
	}
}

const execVisualMaxConsecFailures = 5

func executionVisualTerminalTTL(phase string) time.Duration {
	switch phase {
	case "pre_hover":
		return 1200 * time.Millisecond
	case "completed":
		return 650 * time.Millisecond
	case "denied":
		return 1150 * time.Millisecond // >= 800ms hold + 250ms fade in OverlayManager
	case "takeover":
		return 1800 * time.Millisecond
	case "pending_approval":
		return 60 * time.Second
	case "executing":
		return 15 * time.Second
	default:
		return 0
	}
}

func (a *DesktopApp) stopExecutionVisualPollerLocked() {
	a.execVisualMu.Lock()
	cancel := a.execVisualCancel
	a.execVisualCancel = nil
	timer := a.execVisualClearTimer
	a.execVisualClearTimer = nil
	synthTimer := a.execVisualSynthTimer
	a.execVisualSynthTimer = nil
	a.execVisualClearGen++
	a.execVisualBrokerEpoch = 0
	a.execVisualSeq = 0
	a.execVisualLastExecEp = 0
	a.execVisualLastExecSeq = 0
	a.execVisualLastExecKind = ""
	a.execVisualLastExecPt = domain.Point{}
	a.execVisualConsecFailures = 0
	a.execVisualMu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if synthTimer != nil {
		synthTimer.Stop()
	}
	if cancel != nil {
		cancel()
	}
	a.execVisualWg.Wait()
}

func (a *DesktopApp) stopExecutionVisualPoller() {
	a.execVisualLifeMu.Lock()
	a.stopExecutionVisualPollerLocked()
	a.execVisualLifeMu.Unlock()
}

func (a *DesktopApp) closeExecutionVisualPoller() {
	a.execVisualLifeMu.Lock()
	a.execVisualClosed = true
	a.stopExecutionVisualPollerLocked()
	a.execVisualLifeMu.Unlock()
}

func (a *DesktopApp) isExecutionVisualClosed() bool {
	a.execVisualLifeMu.Lock()
	closed := a.execVisualClosed
	a.execVisualLifeMu.Unlock()
	return closed
}

func (a *DesktopApp) currentSessionIDForPointer() string {
	if a == nil || a.Core == nil {
		return ""
	}
	if pol, ok := a.Core.ActivePolicy(); ok {
		return strings.TrimSpace(pol.SessionID())
	}
	return ""
}

func (a *DesktopApp) capturePTTPointerFor(sessionID string, epoch uint64) {
	if a == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" || epoch == 0 {
		return
	}
	pt, ok := a.sampleLiveCursorPoint()
	if !ok || !pt.Valid() {
		return
	}
	a.pttPointerMu.Lock()
	a.pttPointerPt = pt
	a.pttPointerHas = true
	a.pttPointerSessionID = sid
	a.pttPointerEpoch = epoch
	a.pttPointerMu.Unlock()
}

func (a *DesktopApp) capturePTTPointer() {
	sid, ep := a.currentPTTCommitIdentity()
	a.capturePTTPointerFor(sid, ep)
}

func (a *DesktopApp) capturePTTPointerIfMissing(sessionID string, epoch uint64) {
	if a == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" || epoch == 0 {
		return
	}
	a.pttPointerMu.Lock()
	already := a.pttPointerHas && a.pttPointerSessionID == sid && a.pttPointerEpoch == epoch
	a.pttPointerMu.Unlock()
	if already {
		return
	}
	a.capturePTTPointerFor(sid, epoch)
}

func (a *DesktopApp) clearPTTPointer() {
	if a == nil {
		return
	}
	a.pttPointerMu.Lock()
	a.pttPointerPt = domain.Point{}
	a.pttPointerHas = false
	a.pttPointerSessionID = ""
	a.pttPointerEpoch = 0
	a.pttPointerMu.Unlock()
}

func (a *DesktopApp) consumePTTPointer(ep uint64) *domain.Point {
	if a == nil || ep == 0 {
		return nil
	}
	curSID := a.currentSessionIDForPointer()
	a.pttPointerMu.Lock()
	pt := a.pttPointerPt
	has := a.pttPointerHas
	sid := a.pttPointerSessionID
	storedEp := a.pttPointerEpoch
	a.pttPointerPt = domain.Point{}
	a.pttPointerHas = false
	a.pttPointerSessionID = ""
	a.pttPointerEpoch = 0
	a.pttPointerMu.Unlock()
	if !has || !pt.Valid() || sid == "" || storedEp == 0 || storedEp != ep || curSID == "" || sid != curSID {
		return nil
	}
	cp := pt
	return &cp
}

func (a *DesktopApp) startExecutionVisualPoller(bc *uiclient.BrokerReadClient) {
	if bc == nil {
		a.stopExecutionVisualPoller()
		return
	}
	a.startExecutionVisualPollerWithFetch(bc.Done(), bc.Status)
}

func (a *DesktopApp) startExecutionVisualPollerWithFetch(done <-chan struct{}, fetch func(context.Context) (uiclient.BrokerStatus, error)) {
	a.execVisualLifeMu.Lock()
	defer a.execVisualLifeMu.Unlock()
	if a.execVisualClosed {
		return
	}
	a.stopExecutionVisualPollerLocked()
	if fetch == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.execVisualMu.Lock()
	a.execVisualCancel = cancel
	a.execVisualBrokerEpoch = 0
	a.execVisualSeq = 0
	a.execVisualConsecFailures = 0
	a.execVisualClearGen++
	a.execVisualMu.Unlock()
	a.execVisualWg.Add(1)
	go func() {
		defer a.execVisualWg.Done()
		ticker := time.NewTicker(execVisualPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				callCtx, callCancel := context.WithTimeout(ctx, 100*time.Millisecond)
				st, err := fetch(callCtx)
				callCancel()
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					a.recordExecutionVisualFetchError()
					continue
				}
				a.execVisualMu.Lock()
				a.execVisualConsecFailures = 0
				a.execVisualMu.Unlock()
				a.applyExecutionVisualStatus(ctx, st)
			}
		}
	}()
}

func (a *DesktopApp) recordExecutionVisualFetchError() {
	var (
		prevTimer   *time.Timer
		prevSynth   *time.Timer
		shouldClear bool
	)
	a.execVisualMu.Lock()
	a.execVisualConsecFailures++
	if a.execVisualConsecFailures == execVisualMaxConsecFailures {
		a.execVisualClearGen++
		prevTimer = a.execVisualClearTimer
		a.execVisualClearTimer = nil
		prevSynth = a.execVisualSynthTimer
		a.execVisualSynthTimer = nil
		shouldClear = true
	}
	a.execVisualMu.Unlock()
	a.execVerifyingToken.Store(0)
	if prevTimer != nil {
		prevTimer.Stop()
	}
	if prevSynth != nil {
		prevSynth.Stop()
	}
	if shouldClear {
		a.cancelCursorCompanionAsync()
		if a.OverlayManager != nil {
			a.OverlayManager.ClearExecutionVisual()
		}
	}
}

func (a *DesktopApp) pollExecutionVisualOnce(ctx context.Context, bc *uiclient.BrokerReadClient) bool {
	if bc == nil || a.OverlayManager == nil || ctx.Err() != nil {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	st, err := bc.Status(callCtx)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		a.recordExecutionVisualFetchError()
		return false
	}
	a.execVisualMu.Lock()
	a.execVisualConsecFailures = 0
	a.execVisualMu.Unlock()
	return a.applyExecutionVisualStatus(ctx, st)
}

const (
	takeoverToastTopY               = 76.0
	preExecThinkingTopY             = 82.0
	defaultExecVoiceSettleDelay     = 650 * time.Millisecond
	execClarifyExpiry               = 3 * time.Minute
	execTrayDoneHoldDuration        = 2500 * time.Millisecond
	execVisualPollInterval          = 28 * time.Millisecond
	cursorCompanionActiveInterval   = 16 * time.Millisecond
	cursorCompanionIdleInterval     = 45 * time.Millisecond
	fastActionSynthExecutingHold    = 200 * time.Millisecond
	pointerActionTargetHold         = 400 * time.Millisecond
	fastActionTargetHold            = 440 * time.Millisecond
	cursorCompanionActionSameDistPx = 8.0
)

func isPointerActionKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "click", "double_click", "right_click", "drag", "move":
		return true
	default:
		return false
	}
}

func (a *DesktopApp) companionMotionMode() string {
	if a == nil {
		return "off"
	}
	if a.Core != nil {
		cfg := a.Core.Config()
		return resolveEffectiveActionMotion(cfg.UI.EffectiveActionFeedbackMotion(), cfg.UI.ReduceMotion)
	}
	if a.OverlayManager != nil {
		return a.OverlayManager.EffectiveActionMotion()
	}
	return "full"
}

func (a *DesktopApp) hasLiveCursorSource() bool {
	if a == nil || a.companionQuitting.Load() {
		return false
	}
	a.cursorPointMu.RLock()
	fn := a.cursorPointFn
	a.cursorPointMu.RUnlock()
	return fn != nil
}

func (a *DesktopApp) sampleLiveCursorPoint() (domain.Point, bool) {
	if a == nil || a.companionQuitting.Load() {
		return domain.Point{}, false
	}
	a.cursorPointMu.RLock()
	fn := a.cursorPointFn
	a.cursorPointMu.RUnlock()
	if fn == nil {
		return domain.Point{}, false
	}
	pt, ok := fn()
	if !ok || !pt.Valid() {
		return domain.Point{}, false
	}
	return pt, true
}

func (a *DesktopApp) setCursorPointFn(fn func() (domain.Point, bool)) {
	if a == nil {
		return
	}
	a.cursorPointMu.Lock()
	a.cursorPointFn = fn
	a.cursorPointMu.Unlock()
}

func (a *DesktopApp) resolveLogicalDisplayForPoint(pt domain.Point) (targetDispID string, geom tutor.OverlayGeometry, meta overlayDisplayMeta, bound bool) {
	if a == nil || a.OverlayManager == nil {
		return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
	}
	a.sandboxMu.RLock()
	metas := a.displayMetas
	primaryID := a.primaryDisplayID
	a.sandboxMu.RUnlock()

	boundIDs := a.OverlayManager.BoundDisplayIDs()
	if len(boundIDs) == 0 {
		return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
	}
	if pt.Valid() {
		for _, id := range boundIDs {
			g, ok := a.OverlayManager.DisplayOverlayGeometry(id)
			if !ok {
				continue
			}
			m := lookupDisplayMeta(metas, id, g)
			logicalBounds := domain.Rect{
				X:      m.Origin.X,
				Y:      m.Origin.Y,
				Width:  g.LogicalSize.Width,
				Height: g.LogicalSize.Height,
			}
			if logicalBounds.Contains(pt) {
				return id, g, m, true
			}
		}
	}
	if primaryID != "" {
		if g, ok := a.OverlayManager.DisplayOverlayGeometry(primaryID); ok {
			return primaryID, g, lookupDisplayMeta(metas, primaryID, g), true
		}
	}
	firstID := boundIDs[0]
	if g, ok := a.OverlayManager.DisplayOverlayGeometry(firstID); ok {
		return firstID, g, lookupDisplayMeta(metas, firstID, g), true
	}
	return "", tutor.OverlayGeometry{}, overlayDisplayMeta{}, false
}

func projectLogicalPointToOverlay(pt domain.Point, geom tutor.OverlayGeometry, meta overlayDisplayMeta) domain.Point {
	return domain.Point{
		X: pt.X - meta.Origin.X - geom.OverlayInset.X,
		Y: pt.Y - meta.Origin.Y - geom.OverlayInset.Y,
	}
}

func (a *DesktopApp) noteCursorCompanionTargetHold(dur time.Duration) {
	if a == nil || dur <= 0 {
		return
	}
	until := time.Now().Add(dur)
	a.execCompanionMu.Lock()
	if until.After(a.execCompanionHoldUntil) {
		a.execCompanionHoldUntil = until
	}
	a.execCompanionMu.Unlock()
}

func (a *DesktopApp) startCursorCompanion(seedDispID string, seedPt domain.Point) {
	if a == nil || a.OverlayManager == nil || !a.hasLiveCursorSource() || a.companionMotionMode() == "off" {
		return
	}
	a.execCompanionLifeMu.Lock()
	defer a.execCompanionLifeMu.Unlock()
	if a.execCompanionClosed || a.companionQuitting.Load() {
		return
	}
	now := time.Now()
	a.execCompanionMu.Lock()
	a.execCompanionKeepGen++
	if seedPt.Valid() {
		if !a.execCompanionHasLast || seedDispID != a.execCompanionLastDisp {
			a.execCompanionTrail = []fluidTrailSample{{pos: seedPt, at: now}}
		}
		a.execCompanionLastPt = seedPt
		a.execCompanionLastDisp = seedDispID
		a.execCompanionHasLast = true
		a.execCompanionLastMove = now
	}
	if a.execCompanionCancel != nil {
		a.execCompanionMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.execCompanionGen++
	myGen := a.execCompanionGen
	myKeepGen := a.execCompanionKeepGen
	a.execCompanionCancel = cancel
	a.execCompanionLastTick = now
	a.execCompanionWg.Add(1)
	a.execCompanionMu.Unlock()

	go func(runCtx context.Context, gen uint64, initialKeep uint64) {
		defer a.execCompanionWg.Done()
		seenKeep := initialKeep
		// Wait one active frame interval before the first background tick so the freshly
		// painted seed sample and the next cursor sample are spaced >= 16ms apart.
		firstTimer := time.NewTimer(cursorCompanionActiveInterval)
		select {
		case <-runCtx.Done():
			firstTimer.Stop()
			return
		case <-firstTimer.C:
		}
		for {
			keep, delay := a.stepCursorCompanionOnce(time.Now())
			if !keep {
				a.execCompanionMu.Lock()
				if a.execCompanionGen != gen {
					a.execCompanionMu.Unlock()
					return
				}
				if a.execCompanionKeepGen != seenKeep {
					seenKeep = a.execCompanionKeepGen
					a.execCompanionMu.Unlock()
					continue
				}
				cancelFn := a.execCompanionCancel
				a.execCompanionCancel = nil
				a.execCompanionTrail = nil
				a.execCompanionHasLast = false
				a.execCompanionLastDisp = ""
				a.execCompanionHoldUntil = time.Time{}
				a.execCompanionLastTick = time.Time{}
				a.execCompanionMu.Unlock()
				if cancelFn != nil {
					cancelFn()
				}
				return
			}
			a.execCompanionMu.Lock()
			seenKeep = a.execCompanionKeepGen
			a.execCompanionMu.Unlock()
			if delay <= 0 {
				delay = cursorCompanionIdleInterval
			}
			timer := time.NewTimer(delay)
			select {
			case <-runCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}(ctx, myGen, myKeepGen)
}

func (a *DesktopApp) cancelCursorCompanionAsync() {
	if a == nil {
		return
	}
	a.execCompanionMu.Lock()
	a.execCompanionGen++
	cancel := a.execCompanionCancel
	a.execCompanionCancel = nil
	a.execCompanionTrail = nil
	a.execCompanionHasLast = false
	a.execCompanionLastDisp = ""
	a.execCompanionHoldUntil = time.Time{}
	a.execCompanionLastTick = time.Time{}
	a.execCompanionMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *DesktopApp) stopCursorCompanion() {
	if a == nil {
		return
	}
	a.execCompanionLifeMu.Lock()
	a.cancelCursorCompanionAsync()
	a.execCompanionWg.Wait()
	a.execCompanionLifeMu.Unlock()
}

func (a *DesktopApp) closeCursorCompanion() {
	if a == nil {
		return
	}
	a.execCompanionLifeMu.Lock()
	a.execCompanionClosed = true
	a.cancelCursorCompanionAsync()
	a.execCompanionWg.Wait()
	a.execCompanionLifeMu.Unlock()
}

func (a *DesktopApp) stepCursorCompanionOnce(now time.Time) (keepRunning bool, nextDelay time.Duration) {
	if a == nil || a.OverlayManager == nil || a.companionQuitting.Load() {
		return false, 0
	}
	if a.companionMotionMode() == "off" {
		return false, 0
	}
	_, curFB, curToken := a.OverlayManager.CurrentExecutionVisual()
	taskActive := a.isExecTaskActiveOrSubmitting()

	a.execCompanionMu.Lock()
	holdUntil := a.execCompanionHoldUntil
	a.execCompanionMu.Unlock()

	var (
		effPhase    string
		effKind     string
		effBadge    string
		expectedTok uint64
	)
	if curFB != nil {
		switch curFB.Phase {
		case "takeover", "denied":
			// Never overwrite calm takeover toast or denied highlight with cursor follower.
			return taskActive, cursorCompanionIdleInterval
		case "pending_approval":
			if !curFB.CursorFollow {
				// Preserve concrete amber approval target highlight without moving it.
				return true, cursorCompanionIdleInterval
			}
			effPhase = curFB.Phase
			effKind = curFB.ActionKind
			effBadge = curFB.BadgeText
			expectedTok = curToken
		case "executing":
			if isPointerActionKind(curFB.ActionKind) && !curFB.CursorFollow {
				// Hold concrete pointer glide + click ripple at target until holdUntil elapses.
				if now.Before(holdUntil) {
					return true, cursorCompanionActiveInterval
				}
				if !taskActive {
					return false, 0
				}
				effPhase = "thinking"
				effBadge = v078For(a.currentLangSnapshot()).ThinkingOverlayBadge
				expectedTok = curToken
			} else {
				effPhase = curFB.Phase
				effKind = curFB.ActionKind
				effBadge = curFB.BadgeText
				expectedTok = curToken
			}
		case "completed":
			if !curFB.CursorFollow {
				if now.Before(holdUntil) {
					return true, cursorCompanionActiveInterval
				}
				if !taskActive {
					return false, 0
				}
				effPhase = "thinking"
				effBadge = v078For(a.currentLangSnapshot()).ThinkingOverlayBadge
				expectedTok = curToken
			} else {
				effPhase = curFB.Phase
				effKind = curFB.ActionKind
				effBadge = curFB.BadgeText
				expectedTok = curToken
			}
		case "thinking":
			if !taskActive && a.execThinkingToken.Load() == 0 {
				a.OverlayManager.ClearExecutionVisualIfToken(curToken)
				return false, 0
			}
			effPhase = curFB.Phase
			effKind = ""
			effBadge = curFB.BadgeText
			expectedTok = curToken
		default:
			if !taskActive {
				return false, 0
			}
			effPhase = "thinking"
			effBadge = v078For(a.currentLangSnapshot()).ThinkingOverlayBadge
			expectedTok = curToken
		}
	} else {
		if !taskActive {
			return false, 0
		}
		effPhase = "thinking"
		effBadge = v078For(a.currentLangSnapshot()).ThinkingOverlayBadge
		expectedTok = curToken
	}

	curPt, ok := a.sampleLiveCursorPoint()
	if !ok {
		return taskActive || curFB != nil, cursorCompanionIdleInterval
	}
	dispID, geom, meta, bound := a.resolveLogicalDisplayForPoint(curPt)
	if !bound {
		return taskActive || curFB != nil, cursorCompanionIdleInterval
	}
	overlayPt := projectLogicalPointToOverlay(curPt, geom, meta)

	a.execCompanionMu.Lock()
	moved := !a.execCompanionHasLast || dispID != a.execCompanionLastDisp ||
		math.Hypot(overlayPt.X-a.execCompanionLastPt.X, overlayPt.Y-a.execCompanionLastPt.Y) > fluidStationaryEpsilonPx
	if dispID != a.execCompanionLastDisp {
		a.execCompanionTrail = nil
	}
	if moved || len(a.execCompanionTrail) == 0 {
		a.execCompanionTrail = append(a.execCompanionTrail, fluidTrailSample{pos: overlayPt, at: now})
		a.execCompanionLastPt = overlayPt
		a.execCompanionLastDisp = dispID
		a.execCompanionHasLast = true
		if moved {
			a.execCompanionLastMove = now
		}
	}
	// Prune trail older than 175ms.
	cutoff := now.Add(-defaultFluidTrailDuration)
	keep := 0
	for keep < len(a.execCompanionTrail) && a.execCompanionTrail[keep].at.Before(cutoff) {
		keep++
	}
	if keep > 0 {
		remaining := len(a.execCompanionTrail) - keep
		copy(a.execCompanionTrail, a.execCompanionTrail[keep:])
		a.execCompanionTrail = a.execCompanionTrail[:remaining]
	}
	if len(a.execCompanionTrail) > fluidMaxTrailSamples {
		a.execCompanionTrail = append([]fluidTrailSample(nil), a.execCompanionTrail[len(a.execCompanionTrail)-fluidMaxTrailSamples:]...)
	}
	trailPts := make([]domain.Point, len(a.execCompanionTrail))
	for i, s := range a.execCompanionTrail {
		trailPts[i] = s.pos
	}
	speed := computeTrailSpeedPxSec(a.execCompanionTrail)
	if !a.execCompanionLastTick.IsZero() && effPhase == "thinking" {
		dt := now.Sub(a.execCompanionLastTick).Seconds()
		if dt > 0 {
			if dt > 0.1 {
				dt = 0.1
			}
			a.execCompanionSpinDeg = math.Mod(a.execCompanionSpinDeg+dt*thinkingSpinDegPerSec, 360.0)
		}
	}
	spinDeg := a.execCompanionSpinDeg
	a.execCompanionLastTick = now
	trailLen := len(a.execCompanionTrail)
	a.execCompanionMu.Unlock()

	a.execVisualMu.Lock()
	ep := a.execVisualBrokerEpoch
	a.execVisualMu.Unlock()
	if ep == 0 {
		ep = 1
	}
	prog := math.Mod(float64(now.UnixMilli()%1000)/1000.0, 1.0)
	pillAlpha := 1.0
	if curFB != nil && curFB.Phase == "completed" && curFB.PillAlpha > 0 {
		pillAlpha = curFB.PillAlpha
	}
	tok := a.OverlayManager.UpdateCursorFollowFrame(ep, expectedTok, dispID, &ActionFeedbackVisual{
		Phase:        effPhase,
		ActionKind:   effKind,
		Target:       overlayPt,
		Progress:     prog,
		PillAlpha:    pillAlpha,
		BadgeText:    effBadge,
		Lang:         a.currentLangSnapshot(),
		SpinAngleDeg: spinDeg,
		CursorFollow: true,
		Trail:        trailPts,
		SpeedPxSec:   speed,
	})
	if tok == 0 {
		if !a.isExecTaskActiveOrSubmitting() {
			return false, 0
		}
		return true, cursorCompanionIdleInterval
	}
	if effPhase == "thinking" {
		for {
			cur := a.execThinkingToken.Load()
			if tok <= cur || a.execThinkingToken.CompareAndSwap(cur, tok) {
				break
			}
		}
	}
	if moved || trailLen > 1 {
		return true, cursorCompanionActiveInterval
	}
	return true, cursorCompanionIdleInterval
}

func (a *DesktopApp) showPreExecutionThinkingVisual(_ string) uint64 {
	if a == nil || a.OverlayManager == nil {
		return 0
	}
	// Pass max(1, current broker epoch) so real broker ActionVisual events (Epoch >= 1) ALWAYS
	// preempt this thinking indicator and glide smoothly into the target coordinate.
	a.execVisualMu.Lock()
	ep := a.execVisualBrokerEpoch
	a.execVisualMu.Unlock()
	if ep == 0 {
		ep = 1
	}
	lang := a.currentLangSnapshot()
	badge := v078For(lang).ThinkingOverlayBadge

	// Option 1A: When a live cursor source is available and action motion isn't "off", anchor the
	// glowing Dive logo-arrow + comet ribbon + thinking pill directly on the live mouse cursor.
	if a.companionMotionMode() != "off" {
		if curPt, ok := a.sampleLiveCursorPoint(); ok {
			if dispID, geom, meta, bound := a.resolveLogicalDisplayForPoint(curPt); bound {
				overlayPt := projectLogicalPointToOverlay(curPt, geom, meta)
				tok := a.OverlayManager.UpdateCursorFollowFrame(ep, 0, dispID, &ActionFeedbackVisual{
					Phase:        "thinking",
					Target:       overlayPt,
					PillAlpha:    1.0,
					BadgeText:    badge,
					Lang:         lang,
					CursorFollow: true,
					Trail:        []domain.Point{overlayPt},
				})
				if tok != 0 {
					for {
						cur := a.execThinkingToken.Load()
						if tok <= cur || a.execThinkingToken.CompareAndSwap(cur, tok) {
							break
						}
					}
					a.startCursorCompanion(dispID, overlayPt)
				}
				return tok
			}
		}
	}

	dispID, geom, _, bound := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{})
	if !bound {
		return 0
	}
	y := math.Min(preExecThinkingTopY, math.Max(28.0, geom.LogicalSize.Height*0.14))
	if a.islandHandoff.IsActive() {
		barBottom := 104.0
		if _, anchorY, _, ok := a.islandHandoff.PeekAnchor(); ok {
			_, ih := 0, islandSheetBarHeight+islandSheetPadV
			if a.QuickInput != nil {
				_, ih = a.QuickInput.DesiredSizePeek()
			}
			barBottom = anchorY + float64(ih)
		} else if a.QuickInput != nil {
			_, ih := a.QuickInput.DesiredSizePeek()
			barBottom = 16.0 + float64(ih)
		}
		y = math.Max(148.0, barBottom+44.0)
		maxY := geom.LogicalSize.Height - 40.0
		if maxY > 48.0 && y > maxY {
			y = maxY
		}
	}
	anchor := domain.Point{X: geom.LogicalSize.Width / 2, Y: y}
	tok := a.OverlayManager.ApplyExecutionVisual(ep, dispID, &ActionFeedbackVisual{
		Phase:     "thinking",
		Target:    anchor,
		PillAlpha: 1.0,
		BadgeText: badge,
		Lang:      lang,
	})
	if tok != 0 {
		for {
			cur := a.execThinkingToken.Load()
			if tok <= cur || a.execThinkingToken.CompareAndSwap(cur, tok) {
				break
			}
		}
	}
	return tok
}

func (a *DesktopApp) clearPreExecutionThinkingVisual() {
	if a == nil || a.OverlayManager == nil {
		return
	}
	if tok := a.execThinkingToken.Swap(0); tok != 0 {
		a.OverlayManager.ClearExecutionVisualIfToken(tok)
	}
	if _, curFB, curTok := a.OverlayManager.CurrentExecutionVisual(); curFB != nil && curFB.Phase == "thinking" && curTok != 0 {
		a.OverlayManager.ClearExecutionVisualIfToken(curTok)
	}
	if !a.isExecTaskActiveOrSubmitting() {
		a.cancelCursorCompanionAsync()
	}
}

func (a *DesktopApp) clearPreExecutionThinkingVisualIfToken(tok uint64) {
	if a == nil || tok == 0 {
		return
	}
	a.execThinkingToken.CompareAndSwap(tok, 0)
	if a.OverlayManager != nil && a.OverlayManager.ClearExecutionVisualIfToken(tok) && !a.isExecTaskActiveOrSubmitting() {
		a.cancelCursorCompanionAsync()
	}
}

func (a *DesktopApp) showExecVerifyingVisual() uint64 {
	if a == nil || a.OverlayManager == nil {
		return 0
	}
	if _, curFB, curTok := a.OverlayManager.CurrentExecutionVisual(); curFB != nil && curFB.Phase == "verifying" && curTok != 0 {
		a.execVerifyingToken.Store(curTok)
		return curTok
	}
	a.execVisualMu.Lock()
	ep := a.execVisualBrokerEpoch
	lastPt := a.execVisualLastExecPt
	a.execVisualMu.Unlock()
	if ep == 0 {
		ep = 1
	}
	var (
		dispID   string
		targetPt domain.Point
		bound    bool
	)
	if lastPt.Valid() && (lastPt.X != 0 || lastPt.Y != 0) {
		if dID, geom, meta, ok := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{TargetX: lastPt.X, TargetY: lastPt.Y}); ok {
			pt := projectDesktopPointToOverlay(lastPt, geom, meta, runtime.GOOS)
			if pt.Valid() {
				dispID, targetPt, bound = dID, pt, true
			}
		}
	}
	if !bound {
		if curPt, ok := a.sampleLiveCursorPoint(); ok {
			if dID, geom, meta, okDisp := a.resolveLogicalDisplayForPoint(curPt); okDisp {
				pt := projectLogicalPointToOverlay(curPt, geom, meta)
				if pt.Valid() {
					dispID, targetPt, bound = dID, pt, true
				}
			}
		}
	}
	if !bound {
		dID, geom, _, ok := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{})
		if !ok {
			return 0
		}
		dispID = dID
		targetPt = domain.Point{
			X: geom.LogicalSize.Width / 2,
			Y: math.Min(preExecThinkingTopY, math.Max(28.0, geom.LogicalSize.Height*0.14)),
		}
	}
	lang := a.currentLangSnapshot()
	tok := a.OverlayManager.ApplyExecutionVisual(ep, dispID, &ActionFeedbackVisual{
		Phase:     "verifying",
		Target:    targetPt,
		PillAlpha: 1.0,
		BadgeText: v092Label(lang, "verifying"),
		Lang:      lang,
	})
	if tok != 0 {
		a.execVerifyingToken.Store(tok)
	}
	return tok
}

func (a *DesktopApp) clearExecVerifyingVisual() {
	if a == nil || a.OverlayManager == nil {
		return
	}
	if tok := a.execVerifyingToken.Swap(0); tok != 0 {
		a.OverlayManager.ClearExecutionVisualIfToken(tok)
	}
	if _, curFB, curTok := a.OverlayManager.CurrentExecutionVisual(); curFB != nil && curFB.Phase == "verifying" && curTok != 0 {
		a.OverlayManager.ClearExecutionVisualIfToken(curTok)
	}
}

func (a *DesktopApp) showPreExecutionLiveBarThinking() {
	if a == nil || a.Dispatcher == nil || a.LiveBar == nil {
		return
	}
	a.cancelOrbDoneTimer()
	a.Dispatcher.Post(WindowRoleLiveBar, func() {
		if a.LiveBar == nil {
			return
		}
		stage := v078For(a.LiveBar.Lang.Get()).ThinkingLiveBarStage
		if a.LiveBar.Speaking != nil {
			a.LiveBar.Speaking.Set(false)
		}
		if a.LiveBar.Busy != nil {
			a.LiveBar.Busy.Set(true)
		}
		if a.LiveBar.OrbOverride != nil {
			a.LiveBar.OrbOverride.Set(OrbThinking)
		}
		if a.LiveBar.ExecTaskActive != nil {
			a.LiveBar.ExecTaskActive.Set(true)
		}
		if a.LiveBar.ExecTaskStage != nil {
			a.LiveBar.ExecTaskStage.Set(stage)
		}
		a.LiveBar.SetTranscript(stage)
	})
}

func (a *DesktopApp) clearPreExecutionLiveBarThinking() {
	if a == nil || a.Dispatcher == nil || a.LiveBar == nil {
		return
	}
	if a.isExecTaskActiveOrSubmitting() {
		return
	}
	a.Dispatcher.Post(WindowRoleLiveBar, func() {
		if a.LiveBar == nil || a.isExecTaskActiveOrSubmitting() {
			return
		}
		if a.LiveBar.ExecTaskActive != nil {
			a.LiveBar.ExecTaskActive.Set(false)
		}
		if a.LiveBar.ExecTaskStage != nil {
			a.LiveBar.ExecTaskStage.Set("")
		}
		if a.LiveBar.Busy != nil {
			a.LiveBar.Busy.Set(false)
		}
		stage := v078For(a.LiveBar.Lang.Get()).ThinkingLiveBarStage
		if a.LiveBar.TranscriptText != nil && a.LiveBar.TranscriptText.Get() == stage {
			a.LiveBar.SetTranscript("")
		}
	})
}

func shouldRunSystemFluidCursor(cfg config.Config, goos string) bool {
	if !cfg.UI.EffectiveExperimentalSystemFluidCursor(goos) {
		return false
	}
	effMotion := resolveEffectiveActionMotion(cfg.UI.EffectiveActionFeedbackMotion(), cfg.UI.ReduceMotion)
	return effMotion == "full" && !cfg.UI.ReduceMotion
}

func (a *DesktopApp) syncSystemFluidCursor() {
	if a == nil || a.Core == nil || a.OverlayManager == nil {
		return
	}
	cfg := a.Core.Config()
	preset := cfg.UI.EffectiveSystemFluidCursorPreset()
	if !shouldRunSystemFluidCursor(cfg, runtime.GOOS) {
		a.stopSystemFluidCursor()
		return
	}
	obs, ok := a.Core.observer.(*observe.Observer)
	if !ok || obs == nil {
		a.stopSystemFluidCursor()
		return
	}
	a.systemFluidMu.Lock()
	if a.systemFluidCtrl != nil {
		a.systemFluidCtrl.SetPreset(preset)
		a.systemFluidMu.Unlock()
		return
	}
	var lastSampleMu sync.Mutex
	var lastSampleDispID string
	ctrl := NewSystemFluidCursorController(SystemFluidCursorOptions{
		Overlay: a.OverlayManager,
		Preset:  preset,
		Sampler: func() (domain.Point, bool, string, bool, bool) {
			s, ok := obs.SampleSystemCursor()
			if !ok {
				return domain.Point{}, false, "", true, false
			}
			yield := s.YieldToNative || a.isExecTaskActiveOrSubmitting()
			if yield || !s.Visible || !s.Position.Valid() {
				return domain.Point{}, s.Visible, s.Shape, yield, true
			}
			id, geom, meta, bound := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{
				TargetX: s.Position.X,
				TargetY: s.Position.Y,
			})
			lastSampleMu.Lock()
			if bound {
				lastSampleDispID = id
			} else {
				lastSampleDispID = ""
			}
			lastSampleMu.Unlock()
			if !bound {
				return s.Position, s.Visible, s.Shape, false, true
			}
			return projectDesktopPointToOverlay(s.Position, geom, meta, runtime.GOOS), s.Visible, s.Shape, false, true
		},
		DisplayIDFn: func(overlayPt domain.Point) string {
			lastSampleMu.Lock()
			id := lastSampleDispID
			lastSampleMu.Unlock()
			if id != "" {
				return id
			}
			resolvedID, _, _, bound := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{
				TargetX: overlayPt.X,
				TargetY: overlayPt.Y,
			})
			if bound {
				return resolvedID
			}
			return ""
		},
	})
	a.systemFluidCtrl = ctrl
	ctrl.Start()
	a.systemFluidMu.Unlock()
}

func (a *DesktopApp) stopSystemFluidCursor() {
	if a == nil {
		return
	}
	a.systemFluidMu.Lock()
	ctrl := a.systemFluidCtrl
	a.systemFluidCtrl = nil
	a.systemFluidMu.Unlock()
	if ctrl != nil {
		ctrl.Stop()
	}
}

func (a *DesktopApp) scheduleExecutionVisualTerminalTTL(ctx context.Context, clearGen uint64, phase string, token uint64) {
	ttl := executionVisualTerminalTTL(phase)
	if ttl <= 0 || token == 0 {
		return
	}
	tok := token
	timer := time.AfterFunc(ttl, func() {
		if ctx.Err() != nil {
			return
		}
		a.execVisualMu.Lock()
		stillCurrent := a.execVisualClearGen == clearGen
		if stillCurrent {
			a.execVisualClearTimer = nil
		}
		a.execVisualMu.Unlock()
		if stillCurrent && a.OverlayManager != nil {
			a.OverlayManager.ClearExecutionVisualIfToken(tok)
		}
	})
	a.execVisualMu.Lock()
	if a.execVisualClearGen == clearGen && ctx.Err() == nil {
		a.execVisualClearTimer = timer
	} else {
		timer.Stop()
	}
	a.execVisualMu.Unlock()
}

func (a *DesktopApp) applyExecutionVisualStatus(ctx context.Context, st uiclient.BrokerStatus) bool {
	if ctx.Err() != nil {
		return false
	}
	a.brokerMonitorHealthy.Store(st.MonitorHealthy)
	a.brokerLockdownMode.Store(st.LockdownModeEnabled)
	a.applyWindowLockState(st.WindowLockEnabled, st.LockedAppLabel)
	if a.OverlayManager == nil {
		return false
	}
	av := st.ActionVisual
	if av == nil || av.Seq == 0 || av.Epoch == 0 {
		return false
	}
	a.execVisualMu.Lock()
	if av.Epoch < a.execVisualBrokerEpoch {
		a.execVisualMu.Unlock()
		return false
	}
	if av.Epoch > a.execVisualBrokerEpoch {
		a.execVisualBrokerEpoch = av.Epoch
		a.execVisualSeq = 0
		a.execVisualLastExecEp = 0
		a.execVisualLastExecSeq = 0
		a.execVisualLastExecKind = ""
		a.execVisualLastExecPt = domain.Point{}
	}
	if av.Seq <= a.execVisualSeq {
		a.execVisualMu.Unlock()
		return false
	}
	a.execVisualSeq = av.Seq
	prevTimer := a.execVisualClearTimer
	a.execVisualClearTimer = nil
	prevSynth := a.execVisualSynthTimer
	a.execVisualSynthTimer = nil
	a.execVisualClearGen++
	clearGen := a.execVisualClearGen

	sawMatchingExec := a.execVisualLastExecEp == av.Epoch &&
		a.execVisualLastExecSeq > 0 &&
		av.Seq == a.execVisualLastExecSeq+1 &&
		a.execVisualLastExecKind == av.ActionKind &&
		math.Hypot(av.TargetX-a.execVisualLastExecPt.X, av.TargetY-a.execVisualLastExecPt.Y) <= cursorCompanionActionSameDistPx
	if av.Phase == "executing" {
		a.execVisualLastExecEp = av.Epoch
		a.execVisualLastExecSeq = av.Seq
		a.execVisualLastExecKind = av.ActionKind
		a.execVisualLastExecPt = domain.Point{X: av.TargetX, Y: av.TargetY}
	}
	a.execVisualMu.Unlock()
	a.execVerifyingToken.Store(0)
	if prevTimer != nil {
		prevTimer.Stop()
	}
	if prevSynth != nil {
		prevSynth.Stop()
	}
	if av.Phase == "idle" {
		a.cancelCursorCompanionAsync()
		a.OverlayManager.ClearExecutionVisual()
		return true
	}
	if av.Phase == "executing" {
		switch av.ActionKind {
		case "click", "double_click", "right_click", "drag":
			if fn, ok := a.onBarDodgeClickFunc.Load().(func(float64, float64)); ok && fn != nil {
				fn(av.TargetX, av.TargetY)
			}
		}
	}

	hasConcreteTarget := av.TargetX != 0 || av.TargetY != 0 || (av.TargetRect != nil && av.TargetRect.Valid())
	targetDispID, geom, meta, bound := a.resolveExecutionDisplay(av)
	var (
		fromPt       domain.Point
		targetPt     domain.Point
		targetRect   *domain.Rect
		cursorFollow bool
		livePt       domain.Point
		hasLivePt    bool
	)
	if av.Phase != "takeover" && av.Phase != "denied" {
		livePt, hasLivePt = a.sampleLiveCursorPoint()
	}
	if !hasConcreteTarget && av.Phase != "takeover" && av.Phase != "denied" && hasLivePt && a.companionMotionMode() != "off" {
		if dispID, g, m, okDisp := a.resolveLogicalDisplayForPoint(livePt); okDisp {
			targetDispID = dispID
			geom = g
			meta = m
			bound = true
			targetPt = projectLogicalPointToOverlay(livePt, g, m)
			cursorFollow = true
		}
	}
	if bound && !cursorFollow {
		if av.TargetRect != nil && av.TargetRect.Valid() {
			r := projectDesktopRectToOverlay(*av.TargetRect, geom, meta, runtime.GOOS)
			if r.Valid() {
				targetRect = &r
			}
		}
		if av.ActionKind == "drag" || av.FromX != 0 || av.FromY != 0 {
			fromPt = projectDesktopPointToOverlay(domain.Point{X: av.FromX, Y: av.FromY}, geom, meta, runtime.GOOS)
		}
		switch {
		case av.Phase == "takeover" && av.TargetX == 0 && av.TargetY == 0:
			targetPt = takeoverToastAnchor(geom)
		case av.TargetX == 0 && av.TargetY == 0 && targetRect != nil:
			targetPt = domain.Point{X: targetRect.X + targetRect.Width/2, Y: targetRect.Y + targetRect.Height/2}
		case av.TargetX == 0 && av.TargetY == 0:
			targetPt = domain.Point{X: geom.LogicalSize.Width / 2, Y: geom.LogicalSize.Height / 2}
		default:
			targetPt = projectDesktopPointToOverlay(domain.Point{X: av.TargetX, Y: av.TargetY}, geom, meta, runtime.GOOS)
		}
	}

	var glideOrigin *domain.Point
	if bound && !cursorFollow && hasLivePt && isPointerActionKind(av.ActionKind) && av.ActionKind != "drag" && av.Phase != "takeover" && av.Phase != "denied" {
		if liveDisp, liveGeom, liveMeta, liveBound := a.resolveLogicalDisplayForPoint(livePt); liveBound && liveDisp == targetDispID {
			curOv := projectLogicalPointToOverlay(livePt, liveGeom, liveMeta)
			if curOv.Valid() && targetPt.Valid() && math.Hypot(targetPt.X-curOv.X, targetPt.Y-curOv.Y) >= fluidGlideMinDistDIP {
				originCopy := curOv
				glideOrigin = &originCopy
			}
		}
	}

	lang := a.currentLangSnapshot()
	fb := &ActionFeedbackVisual{
		Phase:        av.Phase,
		ActionKind:   av.ActionKind,
		From:         fromPt,
		Target:       targetPt,
		TargetRect:   targetRect,
		Progress:     1.0,
		PillAlpha:    1.0,
		BadgeText:    localizeActionVisualBadge(lang, av),
		Lang:         lang,
		GlideOrigin:  glideOrigin,
		CursorFollow: cursorFollow,
	}
	if cursorFollow {
		fb.Trail = []domain.Point{targetPt}
		token := a.OverlayManager.UpdateCursorFollowFrame(av.Epoch, 0, targetDispID, fb)
		a.execVisualMu.Lock()
		stale := a.execVisualClearGen != clearGen || ctx.Err() != nil
		a.execVisualMu.Unlock()
		if stale {
			if token != 0 {
				a.OverlayManager.ClearExecutionVisualIfToken(token)
			}
			return false
		}
		if token != 0 {
			a.startCursorCompanion(targetDispID, targetPt)
		}
		a.scheduleExecutionVisualTerminalTTL(ctx, clearGen, av.Phase, token)
		return token != 0
	}

	// Fast <5ms pointer action synthesis (e.g. macOS AXPress clicks finishing between 28ms polls):
	// play a brief 200ms "executing" comet-glide + click-pulse before transitioning to "completed".
	if av.Phase == "completed" && !sawMatchingExec && isPointerActionKind(av.ActionKind) && hasConcreteTarget && bound && a.companionMotionMode() != "off" {
		execAV := *av
		execAV.Phase = "executing"
		execFB := cloneActionFeedback(fb)
		execFB.Phase = "executing"
		execFB.Progress = 0
		execFB.PillAlpha = 1.0
		execFB.BadgeText = localizeActionVisualBadge(lang, &execAV)
		a.noteCursorCompanionTargetHold(fastActionTargetHold)
		execTok := a.OverlayManager.ApplyExecutionVisual(av.Epoch, targetDispID, execFB)
		a.execVisualMu.Lock()
		stale := a.execVisualClearGen != clearGen || ctx.Err() != nil
		a.execVisualMu.Unlock()
		if stale {
			if execTok != 0 {
				a.OverlayManager.ClearExecutionVisualIfToken(execTok)
			}
			return false
		}
		if a.hasLiveCursorSource() {
			a.startCursorCompanion(targetDispID, domain.Point{})
		}
		compFB := cloneActionFeedback(fb)
		synthTimer := time.AfterFunc(fastActionSynthExecutingHold, func() {
			if ctx.Err() != nil {
				return
			}
			a.execVisualMu.Lock()
			stillCurrent := a.execVisualClearGen == clearGen
			if stillCurrent {
				a.execVisualSynthTimer = nil
			}
			a.execVisualMu.Unlock()
			if !stillCurrent || a.OverlayManager == nil {
				return
			}
			compTok := a.OverlayManager.ApplyExecutionVisual(av.Epoch, targetDispID, compFB)
			if compTok == 0 {
				return
			}
			a.execVisualMu.Lock()
			stillCurrent = a.execVisualClearGen == clearGen && ctx.Err() == nil
			a.execVisualMu.Unlock()
			if !stillCurrent {
				a.OverlayManager.ClearExecutionVisualIfToken(compTok)
				return
			}
			a.scheduleExecutionVisualTerminalTTL(ctx, clearGen, av.Phase, compTok)
		})
		a.execVisualMu.Lock()
		if a.execVisualClearGen == clearGen && ctx.Err() == nil {
			a.execVisualSynthTimer = synthTimer
		} else {
			synthTimer.Stop()
		}
		a.execVisualMu.Unlock()
		return execTok != 0
	}

	if av.Phase == "executing" && isPointerActionKind(av.ActionKind) && hasConcreteTarget {
		a.noteCursorCompanionTargetHold(pointerActionTargetHold)
	}
	token := a.OverlayManager.ApplyExecutionVisual(av.Epoch, targetDispID, fb)
	a.execVisualMu.Lock()
	stale := a.execVisualClearGen != clearGen || ctx.Err() != nil
	a.execVisualMu.Unlock()
	if stale {
		if token != 0 {
			a.OverlayManager.ClearExecutionVisualIfToken(token)
		}
		return false
	}
	if a.hasLiveCursorSource() && a.companionMotionMode() != "off" && (av.Phase == "executing" || av.Phase == "thinking") {
		a.startCursorCompanion(targetDispID, domain.Point{})
	}
	a.scheduleExecutionVisualTerminalTTL(ctx, clearGen, av.Phase, token)
	return true
}

func selectOverlayBounds(d mygo.Display) mygo.Rectangle {
	if d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
		return d.WorkArea
	}
	if d.Bounds.Width > 0 && d.Bounds.Height > 0 {
		return d.Bounds
	}
	return mygo.Rectangle{X: 0, Y: 0, Width: 1280, Height: 720}
}

// canonicalDisplayID aligns MyGo's Screen.Displays() identifier with internal/platform/observe's
// native capture display IDs on every OS:
//   - Windows: Win32 MONITORINFOEX.szDevice (`\\.\DISPLAY1` exposed as d.Label) (Audit P0-3)
//   - macOS/Linux: numeric CGDirectDisplayID / X11/Wayland ID
func canonicalDisplayID(goos string, id int64, label string) string {
	if strings.EqualFold(strings.TrimSpace(goos), "windows") {
		if clean := strings.TrimSpace(label); clean != "" {
			return clean
		}
	}
	return strconv.FormatInt(id, 10)
}

func displayIDString(d mygo.Display) string {
	return canonicalDisplayID(runtime.GOOS, d.ID, d.Label)
}

func (a *DesktopApp) stopNumberBadgeTimerLocked() {
	if a.numberBadgeTimer != nil {
		a.numberBadgeTimer.Stop()
		a.numberBadgeTimer = nil
	}
}

func (a *DesktopApp) scheduleNumberBadgeExpiryLocked(gen uint64) {
	a.stopNumberBadgeTimerLocked()
	var tm *time.Timer
	tm = time.AfterFunc(NumberBadgeTTL, func() {
		a.numberBadgeTimerMu.Lock()
		if a.numberBadgeTimer == tm {
			a.numberBadgeTimer = nil
		}
		cleared := a.numberBadges.ClearIfGen(gen)
		if cleared && a.OverlayManager != nil {
			a.OverlayManager.ClearNumberedBadges()
		}
		a.numberBadgeTimerMu.Unlock()
	})
	a.numberBadgeTimer = tm
}

func (a *DesktopApp) handleShowNumberBadges() bool {
	if a == nil || a.Core == nil || a.OverlayManager == nil {
		return false
	}
	a.numberBadgeTimerMu.Lock()
	reqSeq := a.numberBadgeReqSeq.Add(1)
	a.stopNumberBadgeTimerLocked()
	a.numberBadges.Clear()
	a.OverlayManager.ClearNumberedBadges()
	a.numberBadgeTimerMu.Unlock()

	if a.QuickInput != nil && a.QuickInput.StatusHint != nil {
		lang := LangZH
		if a.QuickInput.Lang != nil {
			lang = a.QuickInput.Lang.Get()
		}
		a.QuickInput.StatusHint.Set(v078For(lang).NumberBadgesScanningHint)
	}

	go func(seq uint64) {
		ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
		defer cancel()
		win, snap, err := a.Core.QueryActiveWindowElements(ctx)
		if a.numberBadgeReqSeq.Load() != seq {
			return
		}
		postQuickInput := func(fn func()) {
			if a.QuickInput == nil {
				return
			}
			if a.Dispatcher != nil {
				a.Dispatcher.Post(WindowRoleQuickInput, func() {
					if a.QuickInput == nil || a.numberBadgeReqSeq.Load() != seq {
						return
					}
					fn()
				})
			}
		}
		if err != nil {
			postQuickInput(func() {
				lang := LangZH
				if a.QuickInput.Lang != nil {
					lang = a.QuickInput.Lang.Get()
				}
				if a.QuickInput.StatusHint != nil {
					a.QuickInput.StatusHint.Set("")
				}
				if a.QuickInput.ErrorText != nil {
					a.QuickInput.ErrorText.Set(v078For(lang).NumberBadgesEmptyHint)
				}
			})
			return
		}
		dispID, geom, meta, bound := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{
			TargetX: win.Bounds.X + win.Bounds.Width/2,
			TargetY: win.Bounds.Y + win.Bounds.Height/2,
		})
		if !bound {
			dispID = a.primaryOverlayDisplayID()
			if g, ok := a.OverlayManager.DisplayOverlayGeometry(dispID); ok {
				geom = g
			}
			a.sandboxMu.RLock()
			metas := a.displayMetas
			a.sandboxMu.RUnlock()
			meta = lookupDisplayMeta(metas, dispID, geom)
		}
		targets, badges := BuildNumberedTargets(snap.Elements, win.Bounds, meta.Origin, geom.OverlayInset, geom.LogicalSize, MaxNumberBadges)
		if len(targets) == 0 {
			postQuickInput(func() {
				lang := LangZH
				if a.QuickInput.Lang != nil {
					lang = a.QuickInput.Lang.Get()
				}
				if a.QuickInput.StatusHint != nil {
					a.QuickInput.StatusHint.Set(v078For(lang).NumberBadgesEmptyHint)
				}
			})
			return
		}
		a.numberBadgeTimerMu.Lock()
		if a.numberBadgeReqSeq.Load() != seq {
			a.numberBadgeTimerMu.Unlock()
			return
		}
		gen := a.numberBadges.SetForWindow(dispID, win.WindowID, win.PID, targets, time.Now())
		a.scheduleNumberBadgeExpiryLocked(gen)
		a.OverlayManager.SetNumberedBadges(dispID, badges)
		a.numberBadgeTimerMu.Unlock()

		count := len(targets)
		postQuickInput(func() {
			lang := LangZH
			if a.QuickInput.Lang != nil {
				lang = a.QuickInput.Lang.Get()
			}
			if a.QuickInput.StatusHint != nil {
				a.QuickInput.StatusHint.Set(fmt.Sprintf(v078For(lang).NumberBadgesShownFmt, count))
			}
		})
	}(reqSeq)
	return true
}

func (a *DesktopApp) clearNumberBadges() {
	if a == nil {
		return
	}
	a.numberBadgeTimerMu.Lock()
	a.numberBadgeReqSeq.Add(1)
	a.stopNumberBadgeTimerLocked()
	a.numberBadges.Clear()
	if a.OverlayManager != nil {
		a.OverlayManager.ClearNumberedBadges()
	}
	a.numberBadgeTimerMu.Unlock()
}

func (a *DesktopApp) resolveFollowUpOrBadgePrompt(raw string) (resolved string, handledLocal bool, hint string) {
	if a == nil {
		return raw, false, ""
	}
	now := time.Now()
	lang := a.currentLangSnapshot()
	// P1-5: Standalone Undo command routes straight to LauncherClient.UndoLastAction (0 LLM calls).
	if IsStandaloneUndoCommand(raw) {
		if !a.isExecModeActive() {
			return "", true, v0715Label(lang, "undo_requires_exec")
		}
		go a.handleUndoCommandAsync()
		return "", true, ""
	}
	// P1-7: Re-verified 15s Hover -> "Click it" fast click (0 LLM calls).
	if mode, ok := ParseClickItCommand(raw); ok {
		a.hoverMu.Lock()
		anchor := a.hoverAnchor
		a.hoverAnchor = hoverAnchor{}
		a.hoverMu.Unlock()
		curPt, hasLive := a.getLiveCursorPoint()
		var curWin domain.WindowIdentity
		winOK := false
		if a.Core != nil {
			checkCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			if w, err := a.Core.QueryActiveWindowIdentity(checkCtx); err == nil {
				curWin = w
				winOK = true
			}
			cancel()
		}
		if !winOK || !VerifyHoverAnchor(anchor, now, hasLive, curPt, curWin) {
			return "", true, v0715Label(lang, "hover_stale_or_moved")
		}
		if a.isExecModeActive() {
			target := NumberedTarget{Label: anchor.label, Center: anchor.point}
			return FormatFastClickGoalWithWindow(target, mode, anchor.windowID), false, ""
		}
		return "", true, v0715Label(lang, "hover_stale_or_moved")
	}
	// P1-7: Pure "Hover over X" command with spatial disambiguation (left/right/top/bottom).
	if targetLabel, spatial, ok := ParseHoverCommand(raw); ok && a.isExecModeActive() {
		go a.handleHoverCommandAsync(targetLabel, spatial)
		return "", true, ""
	}
	if idx, mode, ok := ParseNumberClickCommand(raw); ok {
		target, total, winID, winPID, found := a.numberBadges.LookupWithMeta(idx, now)
		if total == 0 {
			// Fail closed: never leak "click N" / "点击 N" to the cloud LLM when badges are empty or expired.
			return "", true, v078For(lang).NumberBadgesExpiredOrEmptyHint
		}
		if !found {
			return "", true, fmt.Sprintf(v078For(lang).NumberBadgeNotFoundFmt, idx, total)
		}
		if (winID != "" || winPID > 0) && a.Core != nil {
			checkCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			curWin, err := a.Core.QueryActiveWindowIdentity(checkCtx)
			cancel()
			if err == nil {
				winSwitched := (winID != "" && curWin.WindowID != "" && curWin.WindowID != winID) ||
					(winPID > 0 && curWin.PID > 0 && curWin.PID != winPID)
				if winSwitched {
					a.clearNumberBadges()
					return "", true, v078For(lang).NumberBadgesWindowChangedHint
				}
			}
		}
		a.clearNumberBadges()
		if a.isExecModeActive() {
			return FormatFastClickGoal(target, mode), false, ""
		}
		if a.OverlayManager != nil {
			dispID, geom, meta, bound := a.resolveExecutionDisplay(&uiclient.ActionVisualFeedback{
				TargetX: target.Center.X,
				TargetY: target.Center.Y,
			})
			if !bound {
				dispID = a.primaryOverlayDisplayID()
				if g, ok := a.OverlayManager.DisplayOverlayGeometry(dispID); ok {
					geom = g
				}
				a.sandboxMu.RLock()
				metas := a.displayMetas
				a.sandboxMu.RUnlock()
				meta = lookupDisplayMeta(metas, dispID, geom)
			}
			rx := target.Bounds.X - meta.Origin.X - geom.OverlayInset.X
			ry := target.Bounds.Y - meta.Origin.Y - geom.OverlayInset.Y
			ep := a.Epochs.Current()
			dRev, tRev := a.OverlayManager.CurrentRevisions()
			_ = a.OverlayManager.ApplyBatch(ep, dRev, tRev, []tutor.OverlayBatchItem{
				{
					DisplayID: dispID,
					Command: dsl.AnnotationCommand{
						Op:     dsl.AnnotRect,
						ID:     fmt.Sprintf("badge-target-%d", idx),
						Color:  "#2563EB",
						Points: []domain.Point{{X: rx, Y: ry}, {X: rx + target.Bounds.Width, Y: ry + target.Bounds.Height}},
					},
				},
			})
		}
		return "", true, ""
	}
	if nextPrompt, matched, hasDir := a.scrollFollowUp.ResolveFollowUp(raw, now); matched {
		if !hasDir {
			return "", true, v078For(lang).ScrollFollowUpNoDirHint
		}
		a.scrollFollowUp.RecordFromCommand(nextPrompt, now)
		return nextPrompt, false, ""
	}
	a.scrollFollowUp.RecordFromCommand(raw, now)
	return raw, false, ""
}

func overlayManagerHasAnnotations(mgr *OverlayManager) bool {
	if mgr == nil {
		return false
	}
	mgr.mu.RLock()
	stores := make([]*OverlayStore, 0, len(mgr.bindings))
	for _, b := range mgr.bindings {
		stores = append(stores, b.store)
	}
	mgr.mu.RUnlock()
	for _, st := range stores {
		if _, items, _ := st.Snapshot(); len(items) > 0 {
			return true
		}
	}
	return false
}

// annotationVisualDodgeActions translates ALL committed visual overlay commands in a batch
// into global-screen-space synthetic point/segment queries for ComputeDodgePositionForActions
// (visual anti-occlusion only — adds both display origin and overlay inset; Codex B P2-7, Pi B P1-1).
func annotationVisualDodgeActions(displayOrigin, inset domain.Point, cmds []dsl.AnnotationCommand) []domain.Action {
	offset := func(p domain.Point) domain.Point {
		return domain.Point{
			X: displayOrigin.X + inset.X + p.X,
			Y: displayOrigin.Y + inset.Y + p.Y,
		}
	}
	var out []domain.Action
	for _, cmd := range cmds {
		if cmd.Op == dsl.AnnotClear || len(cmd.Points) == 0 {
			continue
		}
		switch cmd.Op {
		case dsl.AnnotLine, dsl.AnnotPolyline:
			if len(cmd.Points) >= 2 {
				for i := 0; i+1 < len(cmd.Points); i++ {
					out = append(out, domain.Action{
						Kind:        domain.ActionDrag,
						TargetPoint: offset(cmd.Points[i]),
						EndPoint:    offset(cmd.Points[i+1]),
					})
				}
				continue
			}
		case dsl.AnnotRect:
			if len(cmd.Points) >= 2 {
				p0, p1 := offset(cmd.Points[0]), offset(cmd.Points[1])
				tl := domain.Point{X: p0.X, Y: p0.Y}
				tr := domain.Point{X: p1.X, Y: p0.Y}
				br := domain.Point{X: p1.X, Y: p1.Y}
				bl := domain.Point{X: p0.X, Y: p1.Y}
				out = append(out,
					domain.Action{Kind: domain.ActionDrag, TargetPoint: tl, EndPoint: tr},
					domain.Action{Kind: domain.ActionDrag, TargetPoint: tr, EndPoint: br},
					domain.Action{Kind: domain.ActionDrag, TargetPoint: br, EndPoint: bl},
					domain.Action{Kind: domain.ActionDrag, TargetPoint: bl, EndPoint: tl},
					domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: (p0.X + p1.X) / 2, Y: (p0.Y + p1.Y) / 2}},
				)
				continue
			}
		case dsl.AnnotCircle:
			center := offset(cmd.Points[0])
			out = append(out, domain.Action{Kind: domain.ActionClick, TargetPoint: center})
			if cmd.Radius > 0 {
				r := cmd.Radius
				out = append(out,
					domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: center.X - r, Y: center.Y}},
					domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: center.X + r, Y: center.Y}},
					domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: center.X, Y: center.Y - r}},
					domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: center.X, Y: center.Y + r}},
				)
			}
			continue
		}
		for _, pt := range cmd.Points {
			out = append(out, domain.Action{
				Kind:        domain.ActionClick,
				TargetPoint: offset(pt),
			})
		}
	}
	return out
}

func clonePendingCircleAsk(p *PendingCircleAsk) *PendingCircleAsk {
	if p == nil {
		return nil
	}
	out := &PendingCircleAsk{
		Annotation: p.Annotation.Clone(),
		DisplayID:  p.DisplayID,
		CapturedAt: p.CapturedAt,
	}
	if p.CleanObs != nil {
		cp := cloneObservationSnapshot(*p.CleanObs)
		out.CleanObs = &cp
	}
	return out
}

func isPendingCircleAskFresh(p *PendingCircleAsk, now time.Time) bool {
	if p == nil {
		return false
	}
	if p.CapturedAt.IsZero() {
		return true
	}
	age := now.Sub(p.CapturedAt)
	return age >= 0 && age <= PendingCircleAskTTL
}

func (a *DesktopApp) peekPendingCircleAsk() *PendingCircleAsk {
	if a == nil {
		return nil
	}
	now := time.Now()
	expired := false
	a.circleAskMu.Lock()
	if a.pendingCircleAsk != nil && !isPendingCircleAskFresh(a.pendingCircleAsk, now) {
		a.pendingCircleAsk = nil
		expired = true
	}
	out := clonePendingCircleAsk(a.pendingCircleAsk)
	a.circleAskMu.Unlock()
	if expired && a.Dispatcher != nil && a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
				a.QuickInput.HasCircleAsk.Set(false)
			}
		})
	}
	return out
}

func (a *DesktopApp) takePendingCircleAsk() *PendingCircleAsk {
	if a == nil {
		return nil
	}
	now := time.Now()
	expired := false
	a.circleAskMu.Lock()
	taken := a.pendingCircleAsk
	a.pendingCircleAsk = nil
	if taken != nil && !isPendingCircleAskFresh(taken, now) {
		taken = nil
		expired = true
	}
	a.circleAskMu.Unlock()
	if (taken != nil || expired) && a.Dispatcher != nil && a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
				a.QuickInput.HasCircleAsk.Set(false)
			}
		})
	}
	return taken
}

func (a *DesktopApp) setPendingCircleAsk(p *PendingCircleAsk) {
	if a == nil {
		return
	}
	has := p != nil
	a.circleAskMu.Lock()
	a.pendingCircleAsk = clonePendingCircleAsk(p)
	a.circleAskMu.Unlock()
	if a.Dispatcher != nil && a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
				a.QuickInput.HasCircleAsk.Set(has)
			}
		})
	}
}

func (a *DesktopApp) clearPendingCircleAsk() {
	if a == nil {
		return
	}
	a.circleAskMu.Lock()
	a.pendingCircleAsk = nil
	a.activeCircleObs = nil
	a.activeCircleDispID = ""
	a.activeCircleAt = time.Time{}
	a.circleAskMu.Unlock()
	if a.Dispatcher != nil && a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput != nil && a.QuickInput.HasCircleAsk != nil {
				a.QuickInput.HasCircleAsk.Set(false)
			}
		})
	}
}

func (a *DesktopApp) resetCircleAskSafe() {
	if a == nil || a.CircleAsk == nil {
		return
	}
	gen := a.CircleAsk.PostReset(a.Dispatcher)
	if fn, ok := a.hideCircleAskIfGen.Load().(func(uint64)); ok && fn != nil {
		fn(gen)
	}
}
