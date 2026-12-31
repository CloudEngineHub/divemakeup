package broker

import (
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/privacy"
)

// LastActionVisual returns a deep copy of the broker's latest zero-secret action
// visual feedback snapshot (or nil before any visual lifecycle event occurs).
func (b *SafetyBroker) LastActionVisual() *ipc.ActionVisualFeedback {
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	snap := cloneActionVisual(b.lastActionVisual)
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
		snap = cloneActionVisual(b.lastActionVisual)
		b.mu.Unlock()
	}
	return snap
}

func isAllowedPreHoverKind(kind string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(kind))
	switch norm {
	case "move", "click", "double_click", "right_click", "drag", "scroll", "hotkey", "type", "focus_window", "open_url", "open_app":
		return norm, true
	default:
		return "", false
	}
}

// SetActionPreHover records a strictly read-only visual anticipation hint
// (Phase: "pre_hover", BadgeText: "Aiming") for the active epoch.
// It NEVER moves the OS cursor, acquires a write lease, touches InputLedger, or executes any action,
// and it ONLY updates ActionVisualFeedback when the current visual phase is "", "idle", or "pre_hover".
func (b *SafetyBroker) SetActionPreHover(epoch uint64, req ipc.ActionPreHoverRequest) (bool, error) {
	if b.draining.Load() {
		return false, ErrBrokerDraining
	}
	if epoch == 0 || req.Epoch == 0 || epoch != req.Epoch {
		return false, ErrStaleEpoch
	}
	if epoch != b.epochs.Current() || !b.epochs.IsValid(epoch) {
		return false, ErrStaleEpoch
	}
	kind, ok := isAllowedPreHoverKind(req.ActionKind)
	if !ok {
		return false, fmt.Errorf("%w: unsupported pre_hover action_kind %q", ErrUnsupportedAction, req.ActionKind)
	}
	if !finiteFloat(req.TargetX) || !finiteFloat(req.TargetY) ||
		math.Abs(req.TargetX) > maxCoordAbs || math.Abs(req.TargetY) > maxCoordAbs {
		return false, fmt.Errorf("%w: pre_hover target coordinates must be finite and in bounds", ErrUnsupportedAction)
	}
	var rectCopy *domain.Rect
	if req.TargetRect != nil {
		r := *req.TargetRect
		if !r.Valid() || math.Abs(r.X) > maxCoordAbs || math.Abs(r.Y) > maxCoordAbs ||
			r.Width > maxCoordAbs || r.Height > maxCoordAbs {
			return false, fmt.Errorf("%w: pre_hover target_rect invalid or out of bounds", ErrUnsupportedAction)
		}
		rectCopy = &r
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining.Load() {
		return false, ErrBrokerDraining
	}
	if epoch != b.epochs.Current() || !b.epochs.IsValid(epoch) {
		return false, ErrStaleEpoch
	}
	if b.hasActiveActionLocked() || len(b.challenges) > 0 {
		return false, nil
	}
	if b.lastActionVisual != nil && b.lastActionVisual.Epoch >= epoch {
		switch b.lastActionVisual.Phase {
		case "", "idle", "pre_hover", "completed", "denied":
		case "pending_approval", "executing", "takeover":
			return false, nil
		default:
			return false, nil
		}
	}
	b.actionVisualSeq++
	b.lastActionVisual = &ipc.ActionVisualFeedback{
		Seq:             b.actionVisualSeq,
		Epoch:           epoch,
		Phase:           "pre_hover",
		ActionKind:      kind,
		DisplayID:       sanitizeBadgeString(req.DisplayID, 128),
		TargetX:         req.TargetX,
		TargetY:         req.TargetY,
		TargetRect:      rectCopy,
		BadgeText:       "Aiming",
		UpdatedAtUnixMs: b.nowFn().UTC().UnixMilli(),
	}
	return true, nil
}

func cloneActionVisual(src *ipc.ActionVisualFeedback) *ipc.ActionVisualFeedback {
	if src == nil {
		return nil
	}
	cp := *src
	if src.TargetRect != nil {
		r := *src.TargetRect
		cp.TargetRect = &r
	}
	return &cp
}

func mapVisualActionKind(kind domain.ActionKind) string {
	switch kind {
	case domain.ActionMove:
		return "move"
	case domain.ActionClick:
		return "click"
	case domain.ActionDoubleClick:
		return "double_click"
	case domain.ActionRightClick:
		return "right_click"
	case domain.ActionDrag:
		return "drag"
	case domain.ActionScroll:
		return "scroll"
	case domain.ActionHotkey, domain.ActionPress:
		return "hotkey"
	case domain.ActionText:
		return "type"
	case domain.ActionFocusWindow:
		return "focus_window"
	case domain.ActionOpenURL:
		return "open_url"
	case domain.ActionOpenApp:
		return "open_app"
	default:
		return ""
	}
}

func sanitizeBadgeString(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	clean := strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if unicode.IsControl(r) ||
			unicode.Is(unicode.Cf, r) ||
			unicode.Is(unicode.Zl, r) ||
			unicode.Is(unicode.Zp, r) ||
			domain.IsInvisibleTextRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	trimmed := strings.TrimSpace(b.String())
	if trimmed == "" {
		return ""
	}
	var out strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxRunes {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}

func isNonPointerVisualAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionText, domain.ActionHotkey, domain.ActionPress, domain.ActionFocusWindow, domain.ActionOpenURL, domain.ActionOpenApp:
		return true
	default:
		return false
	}
}

const maxHotkeyBadgeRunes = 16

func sanitizeActionVisualBadge(proposal domain.ActionProposal) string {
	switch proposal.Action.Kind {
	case domain.ActionMove:
		return "Hover"
	case domain.ActionClick:
		return "Click"
	case domain.ActionDoubleClick:
		return "Double"
	case domain.ActionRightClick:
		return "Right"
	case domain.ActionDrag:
		return "Drag"
	case domain.ActionScroll:
		return "Scroll"
	case domain.ActionText:
		// Zero-secret invariant: NEVER read proposal.Action.Text.
		return "Typing"
	case domain.ActionFocusWindow:
		return "Focus"
	case domain.ActionOpenURL:
		// Zero-secret invariant: NEVER echo URL query params or tokens in visual badges.
		return "Open URL"
	case domain.ActionOpenApp:
		return "Open App"
	case domain.ActionHotkey, domain.ActionPress:
		fallback := "Hotkey"
		if proposal.Action.Kind == domain.ActionPress {
			fallback = "Key"
		}
		canon := domain.CanonicalizeActionKeys(proposal.Action.Keys, "")
		if len(canon) == 0 {
			return fallback
		}
		valid := make([]string, 0, len(canon))
		for _, tok := range canon {
			if !domain.IsKnownActionKeyToken(tok) {
				return fallback
			}
			valid = append(valid, strings.ToLower(tok))
		}
		full := strings.Join(valid, "+")
		if utf8.RuneCountInString(full) <= maxHotkeyBadgeRunes {
			return full
		}
		// Truncate strictly on token boundary (never mid-word).
		const ellipsis = "+…"
		ellipsisRunes := utf8.RuneCountInString(ellipsis)
		var out strings.Builder
		used := 0
		for i, tok := range valid {
			tokRunes := utf8.RuneCountInString(tok)
			sep := 0
			if i > 0 {
				sep = 1
			}
			if used+sep+tokRunes+ellipsisRunes > maxHotkeyBadgeRunes {
				break
			}
			if i > 0 {
				out.WriteByte('+')
			}
			out.WriteString(tok)
			used += sep + tokRunes
		}
		if out.Len() == 0 {
			return fallback
		}
		out.WriteString(ellipsis)
		return out.String()
	default:
		return ""
	}
}

func (b *SafetyBroker) resolveVisualDisplayID(proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout) string {
	lookup := proposal
	if isNonPointerVisualAction(proposal.Action.Kind) &&
		proposal.Action.TargetPoint.X == 0 && proposal.Action.TargetPoint.Y == 0 &&
		targetWin != nil && targetWin.Bounds.Valid() {
		cx := targetWin.Bounds.X + targetWin.Bounds.Width/2
		cy := targetWin.Bounds.Y + targetWin.Bounds.Height/2
		if finiteFloat(cx) && finiteFloat(cy) {
			lookup.Action.TargetPoint = domain.Point{X: cx, Y: cy}
		}
	}
	return sanitizeBadgeString(
		normalizedClickDisplayID(lookup, domain.ObservationSnapshot{Layout: layout}, b.physicalCoords),
		128,
	)
}

func (b *SafetyBroker) recordActionVisualLocked(phase string, epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout, badge string) {
	actionKind := mapVisualActionKind(proposal.Action.Kind)
	if phase != "takeover" && phase != "idle" && phase != "yielding" && actionKind == "" {
		return
	}
	b.actionVisualSeq++
	av := &ipc.ActionVisualFeedback{
		Seq:             b.actionVisualSeq,
		Epoch:           epoch,
		Phase:           phase,
		ActionKind:      actionKind,
		BadgeText:       sanitizeBadgeString(badge, 24),
		UpdatedAtUnixMs: b.nowFn().UTC().UnixMilli(),
	}
	if phase != "takeover" && phase != "idle" && phase != "yielding" {
		av.DisplayID = b.resolveVisualDisplayID(proposal, targetWin, layout)
		switch proposal.Action.Kind {
		case domain.ActionDrag:
			if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.FromX = proposal.Action.TargetPoint.X
				av.FromY = proposal.Action.TargetPoint.Y
			}
			if finiteFloat(proposal.Action.EndPoint.X) && finiteFloat(proposal.Action.EndPoint.Y) {
				av.TargetX = proposal.Action.EndPoint.X
				av.TargetY = proposal.Action.EndPoint.Y
			}
		case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionScroll:
			if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.TargetX = proposal.Action.TargetPoint.X
				av.TargetY = proposal.Action.TargetPoint.Y
			}
		case domain.ActionText, domain.ActionHotkey, domain.ActionPress, domain.ActionFocusWindow, domain.ActionOpenURL, domain.ActionOpenApp:
			if proposal.Action.TargetPoint.X == 0 && proposal.Action.TargetPoint.Y == 0 {
				if targetWin != nil && targetWin.Bounds.Valid() {
					cx := targetWin.Bounds.X + targetWin.Bounds.Width/2
					cy := targetWin.Bounds.Y + targetWin.Bounds.Height/2
					if finiteFloat(cx) && finiteFloat(cy) {
						av.TargetX = cx
						av.TargetY = cy
					}
				}
			} else if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.TargetX = proposal.Action.TargetPoint.X
				av.TargetY = proposal.Action.TargetPoint.Y
			}
		}
		if targetWin != nil && targetWin.Bounds.Valid() {
			r := targetWin.Bounds
			av.TargetRect = &r
		}
	}
	b.lastActionVisual = av
}

func (b *SafetyBroker) recordActionVisualDeniedLocked(epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout) {
	b.recordActionVisualDeniedWithBadgeLocked(epoch, proposal, targetWin, layout, "Not approved")
}

const (
	postApprovalVerifyFailedBadge = "Target changed"
	postApprovalPatchMaxAttempts  = 5
	postApprovalMaxVerifyBudget   = 1800 * time.Millisecond
)

func (b *SafetyBroker) recordActionVisualDeniedWithBadgeLocked(epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout, badge string) {
	if !b.epochs.IsValid(epoch) {
		return
	}
	if b.lastActionVisual != nil && (b.lastActionVisual.Epoch > epoch || b.lastActionVisual.Phase == "takeover") {
		return
	}
	if strings.TrimSpace(badge) == "" {
		badge = "Not approved"
	}
	b.recordActionVisualLocked("denied", epoch, proposal, targetWin, layout, badge)
}

func isLockscreenWindow(win domain.WindowIdentity) bool {
	return domain.IsOSLockscreenWindow(win)
}

func isDesktopPseudoWindow(win domain.WindowIdentity) bool {
	return win.WindowID == "desktop" &&
		win.PID == 0 &&
		win.ProcessStartUnixNano == 0 &&
		win.Integrity == domain.IntegrityMedium
}

func isWaylandDesktopIdentity(win domain.WindowIdentity) bool {
	return win.WindowID == "wayland-desktop" &&
		win.AppID == "wayland-compositor" &&
		win.PID == 0 &&
		win.ProcessStartUnixNano == 0
}

func isWaylandDesktopPseudoWindow(win domain.WindowIdentity) bool {
	return isWaylandDesktopIdentity(win) &&
		win.Integrity == domain.IntegrityMedium &&
		win.Bounds.Valid()
}

func tileDesktopBounds(tile domain.DisplayTransform, physicalSpace bool) domain.Rect {
	if physicalSpace {
		if tile.PhysicalBounds.Valid() {
			return tile.PhysicalBounds
		}
		return tile.LogicalBounds
	}
	if tile.LogicalBounds.Valid() {
		return tile.LogicalBounds
	}
	return tile.PhysicalBounds
}

func anyDisplayTileContainsPoint(tiles []domain.DisplayTransform, pt domain.Point, physicalSpace bool) bool {
	for _, tile := range tiles {
		if tile.ContainsDesktopPoint(pt, physicalSpace) {
			return true
		}
	}
	return false
}

func resolveWaylandDesktopScrollCenter(winBounds domain.Rect, displayID string, tiles []domain.DisplayTransform, physicalSpace bool) (domain.Point, bool) {
	displayID = strings.TrimSpace(displayID)
	if displayID != "" {
		for _, tile := range tiles {
			if strings.TrimSpace(tile.DisplayID) == displayID {
				if r := tileDesktopBounds(tile, physicalSpace); r.Valid() {
					return domain.Point{X: r.X + r.Width/2, Y: r.Y + r.Height/2}, true
				}
			}
		}
		return domain.Point{}, false
	}
	if len(tiles) > 0 {
		var firstValid domain.Rect
		for _, tile := range tiles {
			r := tileDesktopBounds(tile, physicalSpace)
			if !r.Valid() {
				continue
			}
			if tile.IsPrimaryActive {
				return domain.Point{X: r.X + r.Width/2, Y: r.Y + r.Height/2}, true
			}
			if !firstValid.Valid() {
				firstValid = r
			}
		}
		if firstValid.Valid() {
			return domain.Point{X: firstValid.X + firstValid.Width/2, Y: firstValid.Y + firstValid.Height/2}, true
		}
		return domain.Point{}, false
	}
	if winBounds.Valid() {
		return domain.Point{X: winBounds.X + winBounds.Width/2, Y: winBounds.Y + winBounds.Height/2}, true
	}
	return domain.Point{}, false
}

func isDesktopAllowedAction(act domain.Action) bool {
	switch act.Kind {
	case domain.ActionOpenApp, domain.ActionOpenURL:
		return true
	case domain.ActionHotkey:
		return isDesktopLauncherHotkey(act)
	default:
		return false
	}
}

// isDesktopLauncherHotkey restricts ActionHotkey on the "desktop" (PID == 0) pseudo-target
// strictly to non-held canonical 2-key global OS launcher shortcuts.
func isDesktopLauncherHotkey(act domain.Action) bool {
	if act.Hold || len(act.Keys) != 2 {
		return false
	}
	k0 := strings.ToLower(strings.TrimSpace(act.Keys[0]))
	k1 := strings.ToLower(strings.TrimSpace(act.Keys[1]))
	if k0 == "" || k1 == "" || k0 == k1 {
		return false
	}

	const (
		modNone = iota
		modCmd
		modSuperWin
		modCtrl
		modAlt
	)
	var modKind int
	var prim string
	for _, k := range [2]string{k0, k1} {
		switch k {
		case "cmd", "command":
			if modKind != modNone {
				return false
			}
			modKind = modCmd
		case "meta", "super", "win", "windows":
			if modKind != modNone {
				return false
			}
			modKind = modSuperWin
		case "ctrl", "control":
			if modKind != modNone {
				return false
			}
			modKind = modCtrl
		case "alt", "option":
			if modKind != modNone {
				return false
			}
			modKind = modAlt
		case "space", "f2", "r", "s":
			if prim != "" {
				return false
			}
			prim = k
		default:
			return false
		}
	}
	if modKind == modNone || prim == "" {
		return false
	}
	switch prim {
	case "space":
		return modKind == modCmd || modKind == modSuperWin || modKind == modCtrl || modKind == modAlt
	case "f2":
		return modKind == modAlt
	case "r", "s":
		return runtime.GOOS != "darwin" && modKind == modSuperWin
	default:
		return false
	}
}

func mapDesktopPointToFramePixel(p domain.ActionProposal, layout domain.CompositionLayout, bounds image.Rectangle, physicalSpace bool) (domain.Point, bool) {
	pt := p.Action.TargetPoint
	if !pt.Valid() || bounds.Empty() || layout.Validate() != nil {
		return domain.Point{}, false
	}
	inImage := func(mapped domain.Point) bool {
		return mapped.X >= float64(bounds.Min.X) && mapped.X < float64(bounds.Max.X) &&
			mapped.Y >= float64(bounds.Min.Y) && mapped.Y < float64(bounds.Max.Y)
	}
	if d := strings.TrimSpace(p.Action.DisplayID); d != "" {
		for _, tile := range layout.Tiles {
			if tile.DisplayID != d {
				continue
			}
			if !tile.ContainsDesktopPoint(pt, physicalSpace) {
				return domain.Point{}, false
			}
			mapped, err := layout.MapDesktopPointToModel(d, pt, physicalSpace)
			if err == nil && inImage(mapped) {
				return mapped, true
			}
			return domain.Point{}, false
		}
		return domain.Point{}, false
	}
	for _, tile := range layout.Tiles {
		if !tile.ContainsDesktopPoint(pt, physicalSpace) {
			continue
		}
		mapped, err := layout.MapDesktopPointToModel(tile.DisplayID, pt, physicalSpace)
		if err == nil && inImage(mapped) {
			return mapped, true
		}
	}
	return domain.Point{}, false
}

func (b *SafetyBroker) rejected(proposal domain.ActionProposal, reason string) domain.ActionResult {
	return b.rejectedWithCode(proposal, reason, classifyBrokerReason(reason), 0)
}

func (b *SafetyBroker) rejectedWithError(proposal domain.ActionProposal, reason string, err error) domain.ActionResult {
	code, retryMs := b.classifyErrorWithReason(reason, err)
	return b.rejectedWithCode(proposal, reason, code, retryMs)
}

func (b *SafetyBroker) classifyErrorWithReason(reason string, err error) (code string, retryAfterMs int64) {
	if errors.Is(err, ErrInvalidApproval) {
		if reasonCode := classifyBrokerReason(reason); reasonCode != "" {
			return reasonCode, 0
		}
	}
	code, retryMs := b.classifyError(err)
	if code == "" {
		code = classifyBrokerReason(reason)
	}
	return code, retryMs
}

func (b *SafetyBroker) rejectedWithCode(proposal domain.ActionProposal, reason, code string, retryAfterMs int64) domain.ActionResult {
	if retryAfterMs < 0 {
		retryAfterMs = 0
	}
	return domain.ActionResult{
		ActionID:     proposal.ActionID,
		Epoch:        proposal.Epoch,
		Outcome:      domain.OutcomeRejected,
		Reason:       reason,
		ErrorCode:    code,
		RetryAfterMs: retryAfterMs,
	}
}

func (b *SafetyBroker) classifyError(err error) (code string, retryAfterMs int64) {
	if err == nil {
		return "", 0
	}
	if errors.Is(err, ErrNoWriteLease) && b != nil && b.readOnlyLocked.Load() {
		return domain.ErrCodeReadOnlyMode, 0
	}
	var quietRem time.Duration
	if errors.Is(err, ErrQuietPeriodActive) && b != nil {
		quietRem = b.QuietRemaining()
	}
	return classifyBrokerError(err, quietRem)
}

func classifyBrokerError(err error, quietRem time.Duration) (code string, retryAfterMs int64) {
	if err == nil {
		return "", 0
	}
	var re *ipc.RemoteError
	if errors.As(err, &re) && re != nil && re.Code != "" {
		retryMs := re.RetryAfterMs
		if retryMs < 0 {
			retryMs = 0
		}
		return re.Code, retryMs
	}
	switch {
	case errors.Is(err, ErrQuietPeriodActive):
		var ms int64
		if quietRem > 0 {
			ms = quietRem.Milliseconds()
			if ms <= 0 {
				ms = 1
			}
		}
		return domain.ErrCodeTakeoverQuietPeriod, ms
	case errors.Is(err, ErrObserveTokenUnknown),
		errors.Is(err, ErrObserveTokenUsed),
		errors.Is(err, ErrObserveTokenExpired),
		errors.Is(err, ErrObserveTokenStale),
		errors.Is(err, ErrStaleEpoch),
		errors.Is(err, ErrDeadlineExpired):
		return domain.ErrCodeObservationStale, 0
	case errors.Is(err, ErrWindowLockActionOutsideScope),
		errors.Is(err, ErrWindowLockFocusDrifted):
		return domain.ErrCodeTargetOutsideBounds, 0
	case errors.Is(err, ErrTargetVerification):
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "outside") || strings.Contains(msg, "out of bounds") || strings.Contains(msg, "not in authorized layout") {
			return domain.ErrCodeTargetOutsideBounds, 0
		}
		return domain.ErrCodeObservationStale, 0
	case errors.Is(err, ErrWriteLeaseConflict):
		return domain.ErrCodeWriteLeaseBusy, 0
	case errors.Is(err, ErrApprovalSinkMissing),
		errors.Is(err, ipc.ErrApprovalUnavailable):
		return domain.ErrCodeApprovalChannelUnavail, 0
	case errors.Is(err, ErrInvalidApproval):
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "policy revision changed") || strings.Contains(msg, "epoch revoked") {
			return domain.ErrCodeObservationStale, 0
		}
		return domain.ErrCodeApprovalExpired, 0
	case errors.Is(err, ErrDictationFallbackCard):
		return domain.ErrCodeDictationFallbackCard, 0
	case errors.Is(err, ErrObserveTokenRedacted),
		errors.Is(err, privacy.ErrCaptureBlockedSensitive),
		errors.Is(err, privacy.ErrSelfPollutedCapture):
		return domain.ErrCodeSensitiveSurfaceRedacted, 0
	case errors.Is(err, ErrLedgerDegraded):
		return domain.ErrCodeLedgerDegraded, 0
	default:
		return "", 0
	}
}

func classifyBrokerReason(reason string) string {
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "rejected by user in approval window"):
		return domain.ErrCodeApprovalDenied
	case strings.HasPrefix(lower, "switched to read-only mode"):
		return domain.ErrCodeReadOnlyMode
	case strings.Contains(lower, "approval challenge expired"):
		return domain.ErrCodeApprovalExpired
	case strings.Contains(lower, "approval push delivery failed"),
		strings.Contains(lower, "approval subscriber disconnected"),
		strings.Contains(lower, "ipc server unavailable"):
		return domain.ErrCodeApprovalChannelUnavail
	case strings.Contains(lower, "policy revision changed"),
		strings.Contains(lower, "epoch revoked"),
		strings.Contains(lower, "broker takeover revoked"):
		return domain.ErrCodeObservationStale
	case strings.Contains(lower, "ledger persistence failed"):
		return domain.ErrCodeLedgerDegraded
	default:
		return ""
	}
}

func isDisplayBoundPointerAction(act domain.Action) bool {
	switch act.Kind {
	case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag:
		return act.TargetPoint.Valid()
	case domain.ActionScroll:
		return !act.CoordinateLess && act.TargetPoint.Valid()
	default:
		return false
	}
}

func normalizedClickDisplayID(proposal domain.ActionProposal, obs domain.ObservationSnapshot, physicalCoords bool) string {
	pt := proposal.Action.TargetPoint
	declared := strings.TrimSpace(proposal.Action.DisplayID)
	if len(obs.Layout.Tiles) > 0 {
		// Resolve ownership strictly against the tile containing TargetPoint in the platform's
		// authoritative coordinate space (physical on Windows, logical on macOS/Linux) so empty
		// vs explicit DisplayID calls on mixed-DPI displays cannot bypass repeatClickGuard.
		if declared != "" {
			for _, tile := range obs.Layout.Tiles {
				if strings.TrimSpace(tile.DisplayID) == declared && tile.ContainsDesktopPoint(pt, physicalCoords) {
					return declared
				}
			}
		}
		for _, tile := range obs.Layout.Tiles {
			if tile.ContainsDesktopPoint(pt, physicalCoords) {
				return strings.TrimSpace(tile.DisplayID)
			}
		}
		if declared != "" {
			return declared
		}
		if len(obs.Layout.Tiles) == 1 {
			return strings.TrimSpace(obs.Layout.Tiles[0].DisplayID)
		}
		return ""
	}
	return declared
}

func cloneLayout(l domain.CompositionLayout) domain.CompositionLayout {
	l.Tiles = slices.Clone(l.Tiles)
	return l
}

func cloneProposal(p domain.ActionProposal) domain.ActionProposal {
	p.Action.Keys = slices.Clone(p.Action.Keys)
	p.Action.Waypoints = slices.Clone(p.Action.Waypoints)
	return p
}

func finiteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func resolvedTargetWindow(proposal domain.ActionProposal, obs domain.ObservationSnapshot) domain.WindowIdentity {
	if proposal.Action.Kind == domain.ActionFocusWindow && obs.FocusTargetWindow != nil {
		return *obs.FocusTargetWindow
	}
	return obs.ActiveWindow
}

func validateActionSyntax(a domain.Action) error {
	if a.TargetPID != 0 {
		return fmt.Errorf("%w: proposer must not set target_pid", ErrUnsupportedAction)
	}
	if a.CoordinateLess {
		if a.Kind != domain.ActionScroll || a.TargetPoint.X != 0 || a.TargetPoint.Y != 0 {
			return fmt.Errorf("%w: coordinate_less is only valid for ActionScroll with zero target_point", ErrUnsupportedAction)
		}
	}
	if a.Kind == domain.ActionFocusWindow && strings.TrimSpace(a.TargetWindowID) == "" {
		return fmt.Errorf("%w: focus_window requires target_window_id", ErrUnsupportedAction)
	}
	if strings.TrimSpace(a.App) != "" {
		if a.Kind != domain.ActionOpenURL {
			return fmt.Errorf("%w: app field is only valid for open_url", ErrUnsupportedAction)
		}
		if _, err := domain.ValidateOpenURLBrowserTarget(a.App, runtime.GOOS); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.DisableBrowserInheritance {
		if a.Kind != domain.ActionOpenURL || strings.TrimSpace(a.App) != "" {
			return fmt.Errorf("%w: disable_browser_inheritance is only valid for open_url with empty app", ErrUnsupportedAction)
		}
	}
	if a.Kind == domain.ActionOpenURL {
		if _, err := domain.ValidateOpenURLTarget(a.Text); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.Kind == domain.ActionOpenApp {
		if _, _, err := domain.ValidateOpenAppTarget(a.Text); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.WaitUntilMS != 0 {
		if a.Kind != domain.ActionWait || a.WaitUntilMS < 0 || a.WaitUntilMS > 86_400_000 {
			return fmt.Errorf("%w: wait_until_ms is only valid (0..86400000) for wait", ErrUnsupportedAction)
		}
	}
	if a.LeadMS < 0 || a.LeadMS > domain.MaxActionLeadMS {
		return fmt.Errorf("%w: lead_ms must be in 0..%d", ErrUnsupportedAction, domain.MaxActionLeadMS)
	}
	if a.Hold {
		switch a.Kind {
		case domain.ActionMove, domain.ActionClick, domain.ActionDrag, domain.ActionPress, domain.ActionHotkey:
		default:
			return fmt.Errorf("%w: hold=true is only valid for move, click, drag, press, or hotkey", ErrUnsupportedAction)
		}
	}
	if len(a.Waypoints) > 0 {
		if a.Kind != domain.ActionDrag {
			return fmt.Errorf("%w: waypoints are only valid for drag", ErrUnsupportedAction)
		}
		if len(a.Waypoints) > domain.MaxActionWaypoints {
			return fmt.Errorf("%w: too many waypoints (%d)", ErrUnsupportedAction, len(a.Waypoints))
		}
		for i, wp := range a.Waypoints {
			if !finiteFloat(wp.X) || !finiteFloat(wp.Y) {
				return fmt.Errorf("%w: non-finite waypoint[%d]", ErrUnsupportedAction, i)
			}
			if math.Abs(wp.X) > maxCoordAbs || math.Abs(wp.Y) > maxCoordAbs {
				return fmt.Errorf("%w: waypoint[%d] coordinate out of bounds", ErrUnsupportedAction, i)
			}
		}
	}
	if !finiteFloat(a.TargetPoint.X) || !finiteFloat(a.TargetPoint.Y) ||
		!finiteFloat(a.EndPoint.X) || !finiteFloat(a.EndPoint.Y) ||
		!finiteFloat(a.DeltaX) || !finiteFloat(a.DeltaY) {
		return fmt.Errorf("%w: non-finite numeric parameter", ErrUnsupportedAction)
	}
	if math.Abs(a.TargetPoint.X) > maxCoordAbs || math.Abs(a.TargetPoint.Y) > maxCoordAbs ||
		math.Abs(a.EndPoint.X) > maxCoordAbs || math.Abs(a.EndPoint.Y) > maxCoordAbs {
		return fmt.Errorf("%w: coordinate out of bounds", ErrUnsupportedAction)
	}
	if math.Abs(a.DeltaX) > maxScrollDelta || math.Abs(a.DeltaY) > maxScrollDelta {
		return fmt.Errorf("%w: scroll delta out of bounds", ErrUnsupportedAction)
	}
	if len(a.Keys) > maxActionKeys {
		return fmt.Errorf("%w: too many keys (%d)", ErrUnsupportedAction, len(a.Keys))
	}
	for _, k := range a.Keys {
		if !ValidKeyToken(k) {
			return fmt.Errorf("%w: invalid key token %q", ErrUnsupportedAction, k)
		}
	}
	if a.MouseButton != "" && !ValidMouseButton(a.MouseButton) {
		return fmt.Errorf("%w: invalid mouse button %q", ErrUnsupportedAction, a.MouseButton)
	}
	if a.Kind == domain.ActionDrag && a.MouseButton != "" && a.MouseButton != "left" {
		return fmt.Errorf("%w: drag only supports left mouse button (got %q)", ErrUnsupportedAction, a.MouseButton)
	}
	if len(a.Text) > maxActionTextBytes || !utf8.ValidString(a.Text) {
		return fmt.Errorf("%w: invalid text payload", ErrUnsupportedAction)
	}
	return nil
}

// minimumRisk computes the broker-authoritative risk floor and irreversibility baseline
// independent of client-declared hints.
func minimumRisk(a domain.Action) (domain.ActionRisk, bool, error) {
	switch a.Kind {
	case domain.ActionMove:
		if a.Hold || len(a.Keys) != 0 || a.MouseButton != "" {
			return domain.RiskL2Interactive, false, nil
		}
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionScroll, domain.ActionRelease, domain.ActionOpenURL:
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionOpenApp:
		_, highRiskShell, err := domain.ValidateOpenAppTarget(a.Text)
		if err != nil {
			return domain.RiskL3HighRisk, true, fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
		if highRiskShell {
			// Escalate to L3 isolated physical-pointer approval (irreversible=false so conservative mode prompts instead of outright rejecting).
			return domain.RiskL3HighRisk, false, nil
		}
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
		domain.ActionDrag, domain.ActionText, domain.ActionPress,
		domain.ActionHotkey, domain.ActionFocusWindow:
		return domain.RiskL2Interactive, false, nil
	default:
		return domain.RiskL3HighRisk, true, fmt.Errorf("%w: unknown kind %q", ErrUnsupportedAction, a.Kind)
	}
}
