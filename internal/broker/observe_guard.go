package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

const (
	// ObserveTokenTTL bounds single-use observe-before-act tokens to 5 minutes.
	ObserveTokenTTL = 5 * time.Minute
	// MaxActiveObserveTokens caps active observation tokens inside SafetyBroker to prevent unbounded growth.
	MaxActiveObserveTokens = 1024
	// DefaultObserveMaxEdge is the upper bound for optional MaxEdge downscaling on MsgBrokerObserve.
	maxObserveEdgePx = 2560
	minObserveEdgePx = 64
	// maxObserveJPEGBytes keeps base64-encoded JPEGs comfortably below IPC's 1 MiB frame ceiling.
	maxObserveJPEGBytes = 640 * 1024
)

var (
	ErrObserveTokenUnknown  = errors.New("broker: unknown observation token (divemakeup_observe required)")
	ErrObserveTokenUsed     = errors.New("broker: observation token already consumed (fresh observation required)")
	ErrObserveTokenExpired  = errors.New("broker: observation token expired (>5m TTL)")
	ErrObserveTokenStale    = errors.New("broker: observation token stale (epoch or display/target revision changed)")
	ErrObserveTokenCapacity = errors.New("broker: active observation token capacity exceeded (fail-closed)")
	ErrObserveTokenRedacted = errors.New("broker: observation was redacted or blocked; cannot execute blind MCP action")
	ErrObserveForbidden     = errors.New("broker: caller role not permitted for broker observe")
)

type observeTokenEntry struct {
	id               string
	principalID      string
	role             domain.PrincipalRole
	sessionID        string
	epoch            uint64
	displayRev       uint64
	targetRev        uint64
	windowID         string
	windowPID        int
	windowAppID      string
	hasWindow        bool
	issuedAt         time.Time
	consumed         bool
	unusableRedacted bool
}

// ObserveTokenStore holds SafetyBroker-authoritative, single-use, 5m observation tokens
// bound to (Principal.PrincipalID, Principal.Role, SessionID, Epoch, DisplayRevision)
// with monotonic target revision checks that tolerate benign window title/clock increments.
type ObserveTokenStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxSize int
	nowFn   func() time.Time
	tokens  map[string]*observeTokenEntry
}

// NewObserveTokenStore constructs a bounded single-use observation token store.
func NewObserveTokenStore(ttl time.Duration, maxSize int, nowFn func() time.Time) *ObserveTokenStore {
	if ttl <= 0 {
		ttl = ObserveTokenTTL
	}
	if maxSize <= 0 {
		maxSize = MaxActiveObserveTokens
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ObserveTokenStore{
		ttl:     ttl,
		maxSize: maxSize,
		nowFn:   nowFn,
		tokens:  make(map[string]*observeTokenEntry),
	}
}

// Issue mints a fresh CSPRNG obs-<hex> token bound to the authoritative observation envelope.
func (s *ObserveTokenStore) Issue(principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64) (string, error) {
	return s.issueEntry(principalID, role, sessionID, epoch, displayRev, targetRev, domain.WindowIdentity{}, false, false)
}

// IssueWithWindow mints a fresh CSPRNG obs-<hex> token bound to the authoritative observation
// envelope and immutable active window identity (WindowID, PID, AppID).
func (s *ObserveTokenStore) IssueWithWindow(principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64, win domain.WindowIdentity) (string, error) {
	hasWin := strings.TrimSpace(win.WindowID) != "" || win.PID > 0 || strings.TrimSpace(win.AppID) != ""
	return s.issueEntry(principalID, role, sessionID, epoch, displayRev, targetRev, win, hasWin, false)
}

// IssueRedacted mints a non-consumable status-only obs-<hex> token for redacted/blocked observations
// so observe callers receive a clean response while Peek/Consume always fail closed.
func (s *ObserveTokenStore) IssueRedacted(principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64) (string, error) {
	return s.issueEntry(principalID, role, sessionID, epoch, displayRev, targetRev, domain.WindowIdentity{}, false, true)
}

func (s *ObserveTokenStore) issueEntry(principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64, win domain.WindowIdentity, hasWindow bool, unusableRedacted bool) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("broker: mint observe token: %w", err)
	}
	id := "obs-" + hex.EncodeToString(raw[:])
	now := s.nowFn()

	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tokens {
		if v.consumed || now.Sub(v.issuedAt) > s.ttl {
			delete(s.tokens, k)
		}
	}
	if len(s.tokens) >= s.maxSize {
		return "", ErrObserveTokenCapacity
	}
	s.tokens[id] = &observeTokenEntry{
		id:               id,
		principalID:      strings.TrimSpace(principalID),
		role:             role,
		sessionID:        sessionID,
		epoch:            epoch,
		displayRev:       displayRev,
		targetRev:        targetRev,
		windowID:         strings.TrimSpace(win.WindowID),
		windowPID:        win.PID,
		windowAppID:      strings.TrimSpace(win.AppID),
		hasWindow:        hasWindow,
		issuedAt:         now,
		unusableRedacted: unusableRedacted,
	}
	return id, nil
}

// Peek performs a non-consuming pre-flight check before triggering a live verifier capture.
func (s *ObserveTokenStore) Peek(obsID, principalID string, role domain.PrincipalRole, sessionID string, epoch uint64) error {
	obsID = strings.TrimSpace(obsID)
	if obsID == "" {
		return ErrObserveTokenUnknown
	}
	now := s.nowFn()

	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tokens[obsID]
	if !ok {
		return ErrObserveTokenUnknown
	}
	if rec.consumed {
		return ErrObserveTokenUsed
	}
	if now.Sub(rec.issuedAt) > s.ttl {
		rec.consumed = true
		return ErrObserveTokenExpired
	}
	if rec.principalID != strings.TrimSpace(principalID) || rec.role != role || rec.sessionID != sessionID || rec.epoch != epoch {
		return ErrObserveTokenStale
	}
	if rec.unusableRedacted {
		return ErrObserveTokenRedacted
	}
	return nil
}

func isWindowIndependentObserveAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionOpenApp, domain.ActionOpenURL, domain.ActionFocusWindow:
		return true
	default:
		return false
	}
}

// Consume atomically validates TTL, single-use status, principal identity, role, session, epoch,
// display revision, non-regressing target revision (allowing benign increments from title/clock updates),
// and non-redacted state, marking the token consumed even on mismatch/expiry.
func (s *ObserveTokenStore) Consume(obsID, principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64) error {
	return s.ConsumeWithWindow(obsID, principalID, role, sessionID, epoch, displayRev, targetRev, domain.WindowIdentity{}, "")
}

// ConsumeWithWindow validates the observation envelope plus immutable active window identity
// (WindowID, PID, case-insensitive AppID) for all window-dependent actions.
func (s *ObserveTokenStore) ConsumeWithWindow(obsID, principalID string, role domain.PrincipalRole, sessionID string, epoch, displayRev, targetRev uint64, win domain.WindowIdentity, kind domain.ActionKind) error {
	obsID = strings.TrimSpace(obsID)
	if obsID == "" {
		return ErrObserveTokenUnknown
	}
	now := s.nowFn()

	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tokens[obsID]
	if !ok {
		return ErrObserveTokenUnknown
	}
	if rec.consumed {
		return ErrObserveTokenUsed
	}
	if now.Sub(rec.issuedAt) > s.ttl {
		rec.consumed = true
		return ErrObserveTokenExpired
	}
	if rec.principalID != strings.TrimSpace(principalID) ||
		rec.role != role ||
		rec.sessionID != sessionID ||
		rec.epoch != epoch ||
		targetRev < rec.targetRev {
		rec.consumed = true
		return ErrObserveTokenStale
	}
	if rec.unusableRedacted {
		rec.consumed = true
		return ErrObserveTokenRedacted
	}
	if rec.displayRev != displayRev {
		rec.consumed = true
		if rec.windowID == "wayland-desktop" &&
			strings.EqualFold(rec.windowAppID, "wayland-compositor") &&
			strings.TrimSpace(win.WindowID) == "wayland-desktop" &&
			strings.EqualFold(strings.TrimSpace(win.AppID), "wayland-compositor") &&
			win.PID == rec.windowPID &&
			targetRev == rec.targetRev {
			return fmt.Errorf("%w: Wayland display topology revision changed", ErrObserveTokenStale)
		}
		return ErrObserveTokenStale
	}
	if rec.hasWindow && !isWindowIndependentObserveAction(kind) {
		if strings.TrimSpace(win.WindowID) != rec.windowID ||
			win.PID != rec.windowPID ||
			!strings.EqualFold(strings.TrimSpace(win.AppID), rec.windowAppID) {
			rec.consumed = true
			return ErrObserveTokenStale
		}
	}
	if !isWindowIndependentObserveAction(kind) &&
		(rec.windowID == "wayland-desktop" ||
			strings.TrimSpace(win.WindowID) == "wayland-desktop" ||
			(rec.hasWindow && rec.windowPID <= 0 && strings.EqualFold(rec.windowAppID, "wayland-compositor"))) {
		if targetRev != rec.targetRev {
			rec.consumed = true
			return ErrObserveTokenStale
		}
	}
	rec.consumed = true
	return nil
}

// singleWindowCapturer is an optional observer extension supporting OS-level single-window
// capture when WindowLock is enabled, falling back to full-display capture + #0F172A masking on error.
type singleWindowCapturer interface {
	CaptureLockedWindow(ctx context.Context, windowID string) (*image.RGBA, domain.Rect, error)
}

// Observe captures a sanitized, privacy-redacted observation snapshot and mints a single-use
// 5m obs-<hex> token bound to the caller's role, session, epoch, display revision, and target revision.
// Sensitive-window, SecureInput, lockscreen, and self-pollution redaction are ALWAYS enforced
// independently of full_auto mode.
func (b *SafetyBroker) Observe(ctx context.Context, caller ipc.VerifiedPrincipal, req ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error) {
	if caller.Role != domain.RoleMCP && caller.Role != domain.RoleRuntime {
		return ipc.BrokerObserveResponse{}, ErrObserveForbidden
	}
	if b.draining.Load() {
		return ipc.BrokerObserveResponse{}, ErrBrokerDraining
	}
	if err := ctx.Err(); err != nil {
		return ipc.BrokerObserveResponse{}, err
	}

	epoch := b.epochs.Current()
	lock := b.WindowLock()
	var (
		snap             domain.ObservationSnapshot
		err              error
		directWindowJPEG []byte
		usedDirectWindow bool
	)

	fetchSnapshot := func(includeImage bool) (domain.ObservationSnapshot, error) {
		if b.observerFn != nil {
			return b.observerFn(ctx, includeImage, req.MaxEdge)
		}
		probe := domain.ActionProposal{
			SessionID:     b.sessionID,
			Epoch:         epoch,
			PrincipalID:   caller.PrincipalID,
			PrincipalRole: caller.Role,
			ObservationID: fmt.Sprintf("obs-probe-%d", b.nowFn().UnixNano()),
			Action:        domain.Action{Kind: domain.ActionRelease},
		}
		return b.verifier(ctx, probe)
	}

	var singleCap singleWindowCapturer
	if lock.Enabled && req.IncludeImage {
		if c, ok := b.observerObject().(singleWindowCapturer); ok {
			singleCap = c
		}
	}

	if singleCap != nil {
		// Fetch metadata first so sensitive/lockscreen/drifted targets fail closed without capture.
		snap, err = fetchSnapshot(false)
	} else {
		snap, err = fetchSnapshot(req.IncludeImage)
	}

	var redacted bool
	var redactionReason string
	if err != nil {
		switch {
		case errors.Is(err, privacy.ErrCaptureBlockedSensitive):
			redacted = true
			redactionReason = "sensitive_window"
		case errors.Is(err, privacy.ErrSelfPollutedCapture):
			redacted = true
			redactionReason = "self_polluted"
		default:
			return ipc.BrokerObserveResponse{}, err
		}
	}

	if snap.Epoch != 0 {
		epoch = snap.Epoch
	}
	if !redacted {
		redacted, redactionReason = classifyObserveRedaction(snap)
	}
	if !redacted && lock.Enabled {
		if isWindowLockTargetAllowed(lock, domain.Action{Kind: domain.ActionClick}, snap) != nil {
			redacted = true
			redactionReason = "window_lock_focus_drifted"
		} else if singleCap != nil {
			winImg, winBounds, capErr := singleCap.CaptureLockedWindow(ctx, lock.WindowID)
			switch {
			case errors.Is(capErr, privacy.ErrCaptureBlockedSensitive):
				redacted = true
				redactionReason = "sensitive_window"
			case errors.Is(capErr, privacy.ErrSelfPollutedCapture):
				redacted = true
				redactionReason = "self_polluted"
			case capErr == nil && winImg != nil && !winImg.Bounds().Empty() && winBounds.Valid():
				if encoded, ok := projectDirectWindowToCanvas(winImg, winBounds, snap.Layout, snap.WindowBoundsInPhysical, req.MaxEdge); ok && len(encoded) > 0 {
					directWindowJPEG = encoded
					usedDirectWindow = true
				}
			}
			if !redacted && !usedDirectWindow {
				// Seamless fallback to full-display capture + #0F172A masking.
				snap, err = fetchSnapshot(true)
				if err != nil {
					switch {
					case errors.Is(err, privacy.ErrCaptureBlockedSensitive):
						redacted = true
						redactionReason = "sensitive_window"
					case errors.Is(err, privacy.ErrSelfPollutedCapture):
						redacted = true
						redactionReason = "self_polluted"
					default:
						return ipc.BrokerObserveResponse{}, err
					}
				}
				if snap.Epoch != 0 {
					epoch = snap.Epoch
				}
				if !redacted {
					redacted, redactionReason = classifyObserveRedaction(snap)
				}
				if !redacted && isWindowLockTargetAllowed(lock, domain.Action{Kind: domain.ActionClick}, snap) != nil {
					redacted = true
					redactionReason = "window_lock_focus_drifted"
				}
			}
		}
		if !redacted && !snap.ActiveWindow.Bounds.Valid() {
			redacted = true
			redactionReason = "window_lock_bounds_unverified"
			snap.ActiveWindow = domain.WindowIdentity{}
		}
	}

	var maskedJPEG []byte
	if !redacted && lock.Enabled && req.IncludeImage && !usedDirectWindow && len(snap.EncodedJPEG) > 0 {
		var ok bool
		maskedJPEG, ok = maskObserveJPEGToWindowScope(snap.EncodedJPEG, snap.Layout, snap.ActiveWindow.Bounds, snap.WindowBoundsInPhysical, req.MaxEdge)
		if !ok {
			redacted = true
			redactionReason = "window_lock_out_of_view"
		}
	}

	if b.draining.Load() {
		return ipc.BrokerObserveResponse{}, ErrBrokerDraining
	}
	unusableRedacted := err != nil || redacted || strings.TrimSpace(snap.ActiveWindow.WindowID) == ""
	var tokenID string
	if unusableRedacted {
		tokenID, err = b.observeTokens.IssueRedacted(caller.PrincipalID, caller.Role, b.sessionID, epoch, snap.DisplayRevision, snap.TargetRevision)
	} else {
		tokenID, err = b.observeTokens.IssueWithWindow(caller.PrincipalID, caller.Role, b.sessionID, epoch, snap.DisplayRevision, snap.TargetRevision, snap.ActiveWindow)
	}
	if err != nil {
		return ipc.BrokerObserveResponse{}, err
	}

	appLabel := sanitizeBadgeString(snap.ActiveWindow.AppID, 128)
	resp := ipc.BrokerObserveResponse{
		ObservationID:     tokenID,
		SessionID:         b.sessionID,
		Epoch:             epoch,
		DisplayRevision:   snap.DisplayRevision,
		TargetRevision:    snap.TargetRevision,
		ActiveWindowID:    sanitizeBadgeString(snap.ActiveWindow.WindowID, 128),
		ActiveWindowApp:   appLabel,
		WindowLockEnabled: lock.Enabled,
		Redacted:          redacted,
		RedactionReason:   redactionReason,
	}
	if lock.Enabled {
		resp.LockedWindowID = lock.WindowID
		resp.LockedAppLabel = lock.AppLabel
	}

	if redacted {
		resp.ActiveWindowTitle = "[REDACTED]"
		resp.JPEGBase64 = ""
		if redactionReason == "window_lock_focus_drifted" ||
			redactionReason == "window_lock_bounds_unverified" ||
			redactionReason == "window_lock_out_of_view" {
			resp.ActiveWindowID = ""
			resp.ActiveWindowApp = ""
		}
		return resp, nil
	}

	resp.ActiveWindowTitle = sanitizeBadgeString(telemetry.RedactString(snap.ActiveWindow.Title), 256)
	if req.IncludeImage {
		var imgBytes []byte
		if usedDirectWindow {
			imgBytes = directWindowJPEG
		} else if len(snap.EncodedJPEG) > 0 {
			if lock.Enabled {
				imgBytes = maskedJPEG
			} else {
				imgBytes = encodeBoundedObserveJPEG(snap.EncodedJPEG, req.MaxEdge)
			}
		}
		if len(imgBytes) > 0 && len(imgBytes) <= maxObserveJPEGBytes {
			resp.JPEGBase64 = base64.StdEncoding.EncodeToString(imgBytes)
		}
	}
	return resp, nil
}

func classifyObserveRedaction(snap domain.ObservationSnapshot) (bool, string) {
	if snap.SelfPolluted {
		return true, "self_polluted"
	}
	if isLockscreenWindow(snap.ActiveWindow) || (snap.TopModalWindow != nil && isLockscreenWindow(*snap.TopModalWindow)) {
		return true, "lockscreen"
	}
	if snap.ActiveWindow.IsSecureInput || (snap.TopModalWindow != nil && snap.TopModalWindow.IsSecureInput) {
		return true, "secure_input"
	}
	pol := privacy.DefaultPolicy()
	if snap.ActiveWindow.SensitiveApp || pol.IsSensitiveWindow(snap.ActiveWindow) {
		return true, "sensitive_window"
	}
	if snap.TopModalWindow != nil && (snap.TopModalWindow.SensitiveApp || pol.IsSensitiveWindow(*snap.TopModalWindow)) {
		return true, "sensitive_modal"
	}
	return false, ""
}

func projectDirectWindowToCanvas(winImg *image.RGBA, winBounds domain.Rect, layout domain.CompositionLayout, boundsInPhysical bool, maxEdge int) ([]byte, bool) {
	if winImg == nil || winImg.Bounds().Empty() || !winBounds.Valid() {
		return nil, false
	}
	if len(layout.Tiles) == 0 || !layout.EncodedSize.Valid() {
		return nil, false
	}
	canvasW := int(math.Round(layout.EncodedSize.Width))
	canvasH := int(math.Round(layout.EncodedSize.Height))
	if canvasW <= 0 || canvasH <= 0 || canvasW > 16384 || canvasH > 16384 || int64(canvasW)*int64(canvasH) > 64_000_000 {
		return nil, false
	}
	canvasB := image.Rect(0, 0, canvasW, canvasH)

	// Require an unambiguous single unrotated tile projection; fall back to full-display capture + masking otherwise.
	keepRects := projectWindowBoundsToImageRects(canvasB, layout, winBounds, boundsInPhysical)
	if len(keepRects) != 1 {
		return nil, false
	}
	var matchedTile *domain.DisplayTransform
	var matchedSpace domain.Rect
	matchedCount := 0
	for i := range layout.Tiles {
		tile := &layout.Tiles[i]
		space := tile.LogicalBounds
		if boundsInPhysical {
			space = tile.PhysicalBounds
		}
		if !space.Valid() || !tile.ContentTileRect().Valid() {
			continue
		}
		ix0 := max(winBounds.X, space.X)
		iy0 := max(winBounds.Y, space.Y)
		ix1 := min(winBounds.X+winBounds.Width, space.X+space.Width)
		iy1 := min(winBounds.Y+winBounds.Height, space.Y+space.Height)
		if ix1 <= ix0 || iy1 <= iy0 {
			continue
		}
		matchedCount++
		matchedTile = tile
		matchedSpace = space
	}
	if matchedCount != 1 || matchedTile == nil || matchedTile.RotationDegrees != 0 {
		return nil, false
	}

	// Compute the visible portion of winBounds inside matchedSpace (and CropRect if set).
	visX0 := max(winBounds.X, matchedSpace.X)
	visY0 := max(winBounds.Y, matchedSpace.Y)
	visX1 := min(winBounds.X+winBounds.Width, matchedSpace.X+matchedSpace.Width)
	visY1 := min(winBounds.Y+winBounds.Height, matchedSpace.Y+matchedSpace.Height)
	if panel := matchedTile.EffectivePanelSize(); matchedTile.CropRect.Valid() && panel.Valid() {
		scaleX := matchedSpace.Width / panel.Width
		scaleY := matchedSpace.Height / panel.Height
		cropDispX0 := matchedSpace.X + matchedTile.CropRect.X*scaleX
		cropDispY0 := matchedSpace.Y + matchedTile.CropRect.Y*scaleY
		cropDispX1 := matchedSpace.X + (matchedTile.CropRect.X+matchedTile.CropRect.Width)*scaleX
		cropDispY1 := matchedSpace.Y + (matchedTile.CropRect.Y+matchedTile.CropRect.Height)*scaleY
		visX0 = max(visX0, cropDispX0)
		visY0 = max(visY0, cropDispY0)
		visX1 = min(visX1, cropDispX1)
		visY1 = min(visY1, cropDispY1)
	}
	if visX1 <= visX0 || visY1 <= visY0 {
		return nil, false
	}

	srcB := winImg.Bounds()
	srcW, srcH := float64(srcB.Dx()), float64(srcB.Dy())
	su0 := (visX0 - winBounds.X) / winBounds.Width
	sv0 := (visY0 - winBounds.Y) / winBounds.Height
	su1 := (visX1 - winBounds.X) / winBounds.Width
	sv1 := (visY1 - winBounds.Y) / winBounds.Height
	srcX0 := float64(srcB.Min.X) + su0*srcW
	srcY0 := float64(srcB.Min.Y) + sv0*srcH
	srcXSpan := (su1 - su0) * srcW
	srcYSpan := (sv1 - sv0) * srcH
	if srcXSpan <= 0 || srcYSpan <= 0 {
		return nil, false
	}

	dstRect := keepRects[0]
	dstW, dstH := dstRect.Dx(), dstRect.Dy()
	if dstW <= 0 || dstH <= 0 {
		return nil, false
	}

	canvas := image.NewRGBA(canvasB)
	for y := canvasB.Min.Y; y < canvasB.Max.Y; y++ {
		off := canvas.PixOffset(canvasB.Min.X, y)
		for x := 0; x < canvasW; x++ {
			i := off + x*4
			canvas.Pix[i] = windowLockMaskColor.R
			canvas.Pix[i+1] = windowLockMaskColor.G
			canvas.Pix[i+2] = windowLockMaskColor.B
			canvas.Pix[i+3] = windowLockMaskColor.A
		}
	}
	for y := 0; y < dstH; y++ {
		sy := int(srcY0 + (float64(y)+0.5)*srcYSpan/float64(dstH))
		if sy < srcB.Min.Y {
			sy = srcB.Min.Y
		} else if sy >= srcB.Max.Y {
			sy = srcB.Max.Y - 1
		}
		dstOff := canvas.PixOffset(dstRect.Min.X, dstRect.Min.Y+y)
		for x := 0; x < dstW; x++ {
			sx := int(srcX0 + (float64(x)+0.5)*srcXSpan/float64(dstW))
			if sx < srcB.Min.X {
				sx = srcB.Min.X
			} else if sx >= srcB.Max.X {
				sx = srcB.Max.X - 1
			}
			sOff := winImg.PixOffset(sx, sy)
			dOff := dstOff + x*4
			canvas.Pix[dOff] = winImg.Pix[sOff]
			canvas.Pix[dOff+1] = winImg.Pix[sOff+1]
			canvas.Pix[dOff+2] = winImg.Pix[sOff+2]
			canvas.Pix[dOff+3] = 255
		}
	}

	encoded := encodeObserveRGBA(canvas, maxEdge)
	if len(encoded) == 0 {
		return nil, false
	}
	return encoded, true
}

var windowLockMaskColor = color.RGBA{R: 15, G: 23, B: 42, A: 255} // #0F172A

// maskObserveJPEGToWindowScope masks every pixel outside winBounds to #0F172A across all
// matching tiles in layout (respecting boundsInPhysical, CropRect, and 0/90/180/270 rotations).
// Fails closed (returns nil, false) when decoding fails, bounds are invalid/off-screen, or the
// resulting JPEG exceeds maxObserveJPEGBytes.
func maskObserveJPEGToWindowScope(raw []byte, layout domain.CompositionLayout, winBounds domain.Rect, boundsInPhysical bool, maxEdge int) ([]byte, bool) {
	if len(raw) == 0 || !winBounds.Valid() {
		return nil, false
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil || img == nil {
		return nil, false
	}
	imgB := img.Bounds()
	imgW, imgH := imgB.Dx(), imgB.Dy()
	if imgW <= 0 || imgH <= 0 {
		return nil, false
	}

	keepRects := projectWindowBoundsToImageRects(imgB, layout, winBounds, boundsInPhysical)
	if len(keepRects) == 0 {
		return nil, false
	}

	masked := image.NewRGBA(imgB)
	// Fill entire canvas with #0F172A, then copy back only the verified locked-window regions.
	for y := imgB.Min.Y; y < imgB.Max.Y; y++ {
		off := masked.PixOffset(imgB.Min.X, y)
		for x := 0; x < imgW; x++ {
			i := off + x*4
			masked.Pix[i] = windowLockMaskColor.R
			masked.Pix[i+1] = windowLockMaskColor.G
			masked.Pix[i+2] = windowLockMaskColor.B
			masked.Pix[i+3] = windowLockMaskColor.A
		}
	}
	for _, r := range keepRects {
		draw.Draw(masked, r, img, r.Min, draw.Src)
	}

	var outImg image.Image = masked
	if maxEdge > maxObserveEdgePx {
		maxEdge = maxObserveEdgePx
	}
	if maxEdge > 0 && maxEdge < minObserveEdgePx {
		maxEdge = minObserveEdgePx
	}
	if maxEdge > 0 && max(imgW, imgH) > maxEdge {
		outImg = downscaleImageNearest(outImg, maxEdge)
	}
	for _, q := range []int{78, 60, 45} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: q}); err == nil && buf.Len() <= maxObserveJPEGBytes {
			return buf.Bytes(), true
		}
	}
	return nil, false
}

func projectWindowBoundsToImageRects(imgB image.Rectangle, layout domain.CompositionLayout, winBounds domain.Rect, boundsInPhysical bool) []image.Rectangle {
	if len(layout.Tiles) == 0 {
		x0 := imgB.Min.X + int(math.Floor(winBounds.X))
		y0 := imgB.Min.Y + int(math.Floor(winBounds.Y))
		x1 := imgB.Min.X + int(math.Ceil(winBounds.X+winBounds.Width))
		y1 := imgB.Min.Y + int(math.Ceil(winBounds.Y+winBounds.Height))
		r := image.Rect(x0, y0, x1, y1).Intersect(imgB)
		if r.Empty() {
			return nil
		}
		return []image.Rectangle{r}
	}
	if !layout.EncodedSize.Valid() {
		return nil
	}

	imgW, imgH := imgB.Dx(), imgB.Dy()
	sx := float64(imgW) / layout.EncodedSize.Width
	sy := float64(imgH) / layout.EncodedSize.Height
	var keep []image.Rectangle

	for _, tile := range layout.Tiles {
		space := tile.LogicalBounds
		if boundsInPhysical {
			space = tile.PhysicalBounds
		}
		if !space.Valid() {
			continue
		}
		content := tile.ContentTileRect()
		if !content.Valid() {
			continue
		}
		ix0 := max(winBounds.X, space.X)
		iy0 := max(winBounds.Y, space.Y)
		ix1 := min(winBounds.X+winBounds.Width, space.X+space.Width)
		iy1 := min(winBounds.Y+winBounds.Height, space.Y+space.Height)
		if ix1 <= ix0 || iy1 <= iy0 {
			continue
		}

		du0 := (ix0 - space.X) / space.Width
		dv0 := (iy0 - space.Y) / space.Height
		du1 := (ix1 - space.X) / space.Width
		dv1 := (iy1 - space.Y) / space.Height

		u0, v0, u1, v1, ok := projectDisplayNormRectToTileUV(tile, du0, dv0, du1, dv1)
		if !ok {
			continue
		}

		mx0 := content.X + u0*content.Width
		my0 := content.Y + v0*content.Height
		mx1 := content.X + u1*content.Width
		my1 := content.Y + v1*content.Height

		x0 := imgB.Min.X + int(math.Floor(mx0*sx))
		y0 := imgB.Min.Y + int(math.Floor(my0*sy))
		x1 := imgB.Min.X + int(math.Ceil(mx1*sx))
		y1 := imgB.Min.Y + int(math.Ceil(my1*sy))
		r := image.Rect(x0, y0, x1, y1).Intersect(imgB)
		if !r.Empty() {
			keep = append(keep, r)
		}
	}
	return keep
}

func projectDisplayNormRectToTileUV(tile domain.DisplayTransform, du0, dv0, du1, dv1 float64) (u0, v0, u1, v1 float64, ok bool) {
	switch tile.RotationDegrees {
	case 0, 90, 180, 270:
	default:
		return 0, 0, 0, 0, false
	}

	panel := tile.EffectivePanelSize()
	if !tile.CropRect.Valid() || !panel.Valid() {
		return du0, dv0, du1, dv1, true
	}

	// Transform normalized rotated-display rect into unrotated panel space (matching domain.displayToPanel).
	var px0, py0, px1, py1 float64
	switch tile.RotationDegrees {
	case 0:
		px0, px1 = du0*panel.Width, du1*panel.Width
		py0, py1 = dv0*panel.Height, dv1*panel.Height
	case 90:
		px0, px1 = dv0*panel.Width, dv1*panel.Width
		py0, py1 = (1.0-du1)*panel.Height, (1.0-du0)*panel.Height
	case 180:
		px0, px1 = (1.0-du1)*panel.Width, (1.0-du0)*panel.Width
		py0, py1 = (1.0-dv1)*panel.Height, (1.0-dv0)*panel.Height
	case 270:
		px0, px1 = (1.0-dv1)*panel.Width, (1.0-dv0)*panel.Width
		py0, py1 = du0*panel.Height, du1*panel.Height
	}

	cx0 := max(px0, tile.CropRect.X)
	cy0 := max(py0, tile.CropRect.Y)
	cx1 := min(px1, tile.CropRect.X+tile.CropRect.Width)
	cy1 := min(py1, tile.CropRect.Y+tile.CropRect.Height)
	if cx1 <= cx0 || cy1 <= cy0 {
		return 0, 0, 0, 0, false
	}

	ur0 := (cx0 - tile.CropRect.X) / tile.CropRect.Width
	ur1 := (cx1 - tile.CropRect.X) / tile.CropRect.Width
	vr0 := (cy0 - tile.CropRect.Y) / tile.CropRect.Height
	vr1 := (cy1 - tile.CropRect.Y) / tile.CropRect.Height

	// Inverse rotation from unrotated CropRect back into model ContentTileRect (matching domain.PanelPhysicalToModel).
	switch tile.RotationDegrees {
	case 0:
		u0, u1 = ur0, ur1
		v0, v1 = vr0, vr1
	case 90:
		u0, u1 = 1.0-vr1, 1.0-vr0
		v0, v1 = ur0, ur1
	case 180:
		u0, u1 = 1.0-ur1, 1.0-ur0
		v0, v1 = 1.0-vr1, 1.0-vr0
	case 270:
		u0, u1 = vr0, vr1
		v0, v1 = 1.0-ur1, 1.0-ur0
	}
	return u0, v0, u1, v1, true
}

func encodeObserveRGBA(img image.Image, maxEdge int) []byte {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if maxEdge > maxObserveEdgePx {
		maxEdge = maxObserveEdgePx
	}
	if maxEdge > 0 && maxEdge < minObserveEdgePx {
		maxEdge = minObserveEdgePx
	}
	outImg := img
	if maxEdge > 0 && max(w, h) > maxEdge {
		outImg = downscaleImageNearest(outImg, maxEdge)
	}
	for _, q := range []int{78, 60, 45} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: q}); err == nil && buf.Len() <= maxObserveJPEGBytes {
			return buf.Bytes()
		}
	}
	return nil
}

func encodeBoundedObserveJPEG(raw []byte, maxEdge int) []byte {
	if len(raw) == 0 {
		return nil
	}
	if maxEdge <= 0 && len(raw) <= maxObserveJPEGBytes {
		return raw
	}
	if maxEdge > maxObserveEdgePx {
		maxEdge = maxObserveEdgePx
	}
	if maxEdge > 0 && maxEdge < minObserveEdgePx {
		maxEdge = minObserveEdgePx
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil || img == nil {
		if len(raw) <= maxObserveJPEGBytes {
			return raw
		}
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if maxEdge > 0 && max(w, h) > maxEdge {
		img = downscaleImageNearest(img, maxEdge)
	} else if len(raw) <= maxObserveJPEGBytes {
		return raw
	}

	for _, q := range []int{78, 60, 45} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err == nil && buf.Len() <= maxObserveJPEGBytes {
			return buf.Bytes()
		}
	}
	return nil
}

func downscaleImageNearest(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	longEdge := max(w, h)
	if longEdge <= maxEdge || maxEdge <= 0 {
		return src
	}
	scale := float64(maxEdge) / float64(longEdge)
	nw := max(1, int(math.Round(float64(w)*scale)))
	nh := max(1, int(math.Round(float64(h)*scale)))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + (y*h)/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + (x*w)/nw
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// VerifiedTarget captures broker-verified control metadata derived from read-only AX/UIA
// snapshots for the active target window immediately before floor classification.
type VerifiedTarget struct {
	TargetControlSensitive bool
	UnderCursorLabel       string
}

func isInteractiveControlRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "button", "axbutton", "link", "axlink", "hyperlink",
		"menuitem", "axmenuitem", "checkbox", "axcheckbox",
		"radiobutton", "axradiobutton", "switch", "tab", "tabitem",
		"listitem", "splitbutton", "menubutton":
		return true
	default:
		return false
	}
}

func isRootContainerRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "axwindow", "window", "axapplication", "axwebarea", "document":
		return true
	default:
		return false
	}
}

func combineTargetLabels(interactiveName, smallestName string) string {
	interactiveName = strings.TrimSpace(interactiveName)
	smallestName = strings.TrimSpace(smallestName)
	if interactiveName != "" && smallestName != "" && !strings.EqualFold(interactiveName, smallestName) {
		return interactiveName + " | " + smallestName
	}
	if interactiveName != "" {
		return interactiveName
	}
	return smallestName
}

func resolveVerifiedTargetFromElements(act domain.Action, elements []observe.UIElement) VerifiedTarget {
	var out VerifiedTarget
	if len(elements) == 0 {
		return out
	}
	switch act.Kind {
	case domain.ActionText:
		anyFocused := false
		anyPasswordControl := false
		for _, el := range elements {
			isPwd := el.Sensitive && IsPasswordElementRoleOrClass(el.Role)
			if isPwd {
				anyPasswordControl = true
			}
			if el.Focused {
				anyFocused = true
				if el.Sensitive || IsPasswordElementRoleOrClass(el.Role) {
					out.TargetControlSensitive = true
					break
				}
			}
		}
		// Fail closed when the OS UI toolkit could not report child focus (e.g. XAML/custom dialog)
		// and a visible password field exists inside the active target window.
		if !anyFocused && anyPasswordControl {
			out.TargetControlSensitive = true
		}
	case domain.ActionPress, domain.ActionHotkey:
		if !isKeyboardActivationAction(act) {
			return out
		}
		hasNonRootFocused := false
		for _, el := range elements {
			if el.Focused && !isRootContainerRole(el.Role) {
				hasNonRootFocused = true
				break
			}
		}
		var (
			hasBestNamed            bool
			bestNameArea            float64
			bestName                string
			hasBestInteractiveNamed bool
			bestInteractiveArea     float64
			bestInteractiveName     string
		)
		for _, el := range elements {
			if !el.Focused {
				continue
			}
			if hasNonRootFocused && isRootContainerRole(el.Role) {
				continue
			}
			if el.Sensitive || IsPasswordElementRoleOrClass(el.Role) {
				out.TargetControlSensitive = true
			}
			area := math.Inf(1)
			if el.Bounds.Valid() {
				area = el.Bounds.Width * el.Bounds.Height
			}
			if name := strings.TrimSpace(el.Name); name != "" {
				if !hasBestNamed || area < bestNameArea {
					hasBestNamed = true
					bestNameArea = area
					bestName = name
				}
				if isInteractiveControlRole(el.Role) {
					if !hasBestInteractiveNamed || area < bestInteractiveArea {
						hasBestInteractiveNamed = true
						bestInteractiveArea = area
						bestInteractiveName = name
					}
				}
			}
		}
		out.UnderCursorLabel = combineTargetLabels(bestInteractiveName, bestName)
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		if !act.TargetPoint.Valid() {
			return out
		}
		var (
			hasBest                 bool
			bestArea                float64
			bestSens                bool
			hasBestInteractive      bool
			bestInteractiveSensArea float64
			bestInteractiveSens     bool
			hasBestNamed            bool
			bestNameArea            float64
			bestName                string
			hasBestInteractiveNamed bool
			bestInteractiveArea     float64
			bestInteractiveName     string
		)
		for _, el := range elements {
			if !el.Bounds.Valid() || !el.Bounds.Contains(act.TargetPoint) {
				continue
			}
			area := el.Bounds.Width * el.Bounds.Height
			elSens := el.Sensitive || IsPasswordElementRoleOrClass(el.Role)
			if !hasBest || area < bestArea {
				hasBest = true
				bestArea = area
				bestSens = elSens
			}
			interactive := isInteractiveControlRole(el.Role)
			if interactive && (!hasBestInteractive || area < bestInteractiveSensArea) {
				hasBestInteractive = true
				bestInteractiveSensArea = area
				bestInteractiveSens = elSens
			}
			if name := strings.TrimSpace(el.Name); name != "" {
				if !hasBestNamed || area < bestNameArea {
					hasBestNamed = true
					bestNameArea = area
					bestName = name
				}
				if interactive && (!hasBestInteractiveNamed || area < bestInteractiveArea) {
					hasBestInteractiveNamed = true
					bestInteractiveArea = area
					bestInteractiveName = name
				}
			}
		}
		out.TargetControlSensitive = bestSens || bestInteractiveSens
		out.UnderCursorLabel = combineTargetLabels(bestInteractiveName, bestName)
	}
	return out
}

func (b *SafetyBroker) inspectVerifiedTargetStrict(ctx context.Context, act domain.Action, targetWin domain.WindowIdentity) (VerifiedTarget, bool, error) {
	if targetWin.PID <= 0 {
		return VerifiedTarget{}, false, errors.New("missing target window PID for AX focus verification")
	}
	if act.Kind != domain.ActionText {
		return VerifiedTarget{}, false, errors.New("strict AX focus verification only supports text insertion")
	}
	var (
		snap observe.AXSnapshot
		err  error
	)
	axCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if b.axSnapshotFn != nil {
		snap, err = b.axSnapshotFn(axCtx, targetWin.PID)
	} else {
		snap, err = observe.SnapshotUIElements(axCtx, b.axRunner, targetWin.PID)
	}
	if err != nil {
		return VerifiedTarget{}, false, err
	}
	if len(snap.Elements) == 0 {
		return VerifiedTarget{}, false, errors.New("AX snapshot returned no elements")
	}
	anyFocused := false
	for _, el := range snap.Elements {
		if el.Focused {
			anyFocused = true
			break
		}
	}
	return resolveVerifiedTargetFromElements(act, snap.Elements), anyFocused, nil
}

func (b *SafetyBroker) inspectVerifiedTarget(ctx context.Context, act domain.Action, targetWin domain.WindowIdentity) VerifiedTarget {
	if targetWin.PID <= 0 {
		return VerifiedTarget{}
	}
	if act.Kind != domain.ActionText &&
		act.Kind != domain.ActionClick &&
		act.Kind != domain.ActionDoubleClick &&
		act.Kind != domain.ActionRightClick &&
		!isKeyboardActivationAction(act) {
		return VerifiedTarget{}
	}
	var (
		snap observe.AXSnapshot
		err  error
	)
	axCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if b.axSnapshotFn != nil {
		snap, err = b.axSnapshotFn(axCtx, targetWin.PID)
	} else {
		snap, err = observe.SnapshotUIElements(axCtx, b.axRunner, targetWin.PID)
	}
	if err != nil {
		return VerifiedTarget{}
	}
	return resolveVerifiedTargetFromElements(act, snap.Elements)
}
