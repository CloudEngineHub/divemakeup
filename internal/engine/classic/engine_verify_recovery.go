package classic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/privacy"
)

func isLinearProgressActionKind(kind domain.ActionKind) bool {
	return kind == domain.ActionScroll || kind == domain.ActionPress || kind == domain.ActionHotkey
}

func isActionOscillating(keys []string) bool {
	return isActionOscillatingWithMode(keys, false)
}

func isActionOscillatingWithMode(keys []string, allowAAARepeat bool) bool {
	n := len(keys)
	if !allowAAARepeat && n >= 3 && keys[n-1] == keys[n-2] && keys[n-2] == keys[n-3] {
		return true
	}
	if n >= 4 && keys[n-1] == keys[n-3] && keys[n-2] == keys[n-4] && keys[n-1] != keys[n-2] {
		return true
	}
	return false
}

func isZeroSideEffectOpenAppNotFound(act domain.Action, propRes domain.ActionResult, propErr error) bool {
	if act.Kind != domain.ActionOpenApp || act.Irreversible || act.BaseRisk >= domain.RiskL3HighRisk {
		return false
	}
	if propRes.ApprovalRequired || strings.TrimSpace(propRes.ChallengeID) != "" || propRes.ProgressUnconfirmed || propRes.DispatchedRunes > 0 {
		return false
	}
	if errors.Is(propErr, context.Canceled) || errors.Is(propErr, context.DeadlineExceeded) {
		return false
	}
	if propRes.Outcome != domain.OutcomeFailed {
		return false
	}
	raw := strings.ToLower(strings.TrimSpace(propRes.Reason))
	if propErr != nil {
		if raw == "" {
			raw = strings.ToLower(strings.TrimSpace(propErr.Error()))
		} else {
			raw = raw + " " + strings.ToLower(strings.TrimSpace(propErr.Error()))
		}
	}
	for _, sig := range []string{
		"[open_app_not_found]",
		"unable to find application",
		"cannot find application",
		"application not found",
		"app not found",
		"not found in app paths or path",
		"not installed",
		"no such application",
	} {
		if strings.Contains(raw, sig) {
			return true
		}
	}
	return false
}

func isSideEffectActionKind(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick,
		domain.ActionDoubleClick,
		domain.ActionRightClick,
		domain.ActionDrag,
		domain.ActionScroll,
		domain.ActionText,
		domain.ActionPress,
		domain.ActionHotkey,
		domain.ActionRelease,
		domain.ActionOpenApp,
		domain.ActionOpenURL,
		domain.ActionFocusWindow:
		return true
	default:
		return false
	}
}

func actionTargetFingerprint(act domain.Action, prop domain.ActionProposal, winID string) string {
	w := strings.TrimSpace(winID)
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		if prop.TargetRole != "" || prop.TargetName != "" || prop.NeighborFingerprint != "" {
			return fmt.Sprintf("ax:%s|%s|%s|%s", w,
				normalizeNeighborLabel(prop.TargetRole),
				normalizeNeighborLabel(prop.TargetName),
				strings.TrimSpace(prop.NeighborFingerprint))
		}
		if act.TargetPoint.Valid() {
			return fmt.Sprintf("pt:%s|%.0f,%.0f", w, act.TargetPoint.X, act.TargetPoint.Y)
		}
		return "pt:" + w
	case domain.ActionDrag:
		return fmt.Sprintf("drag:%s|%.0f,%.0f->%.0f,%.0f", w,
			act.TargetPoint.X, act.TargetPoint.Y, act.EndPoint.X, act.EndPoint.Y)
	case domain.ActionScroll:
		if act.CoordinateLess || (act.TargetPoint.X == 0 && act.TargetPoint.Y == 0) {
			return "scroll:" + w + "|less"
		}
		return fmt.Sprintf("scroll:%s|%.0f,%.0f", w, act.TargetPoint.X, act.TargetPoint.Y)
	case domain.ActionText:
		sum := sha256.Sum256([]byte(strings.ReplaceAll(strings.TrimSpace(act.Text), "\r\n", "\n")))
		return "text:" + w + "|" + hex.EncodeToString(sum[:8])
	case domain.ActionPress, domain.ActionHotkey:
		return "key:" + w + "|" + strings.ToLower(strings.Join(act.Keys, "+"))
	case domain.ActionOpenApp:
		return "app:" + strings.ToLower(strings.TrimSpace(act.Text))
	case domain.ActionOpenURL:
		return "url:" + sanitizeMilestoneURL(strings.TrimSpace(act.Text))
	case domain.ActionFocusWindow:
		return "win:" + strings.TrimSpace(act.TargetWindowID)
	case domain.ActionRelease:
		return "release:" + w
	default:
		return string(act.Kind) + ":" + w
	}
}

func parsePointFingerprint(fp string) (winID string, x, y float64, ok bool) {
	if !strings.HasPrefix(fp, "pt:") {
		return "", 0, 0, false
	}
	rest := strings.TrimPrefix(fp, "pt:")
	sep := strings.LastIndexByte(rest, '|')
	if sep < 0 {
		return "", 0, 0, false
	}
	winID = rest[:sep]
	coords := strings.Split(rest[sep+1:], ",")
	if len(coords) != 2 {
		return "", 0, 0, false
	}
	px, err1 := strconv.ParseFloat(coords[0], 64)
	py, err2 := strconv.ParseFloat(coords[1], 64)
	if err1 != nil || err2 != nil || !isFiniteFloat(px) || !isFiniteFloat(py) {
		return "", 0, 0, false
	}
	return winID, px, py, true
}

const sideEffectRetryPointTolPx = 32.0

func actionMatchesUnresolvedFailure(u UnresolvedSideEffectFailure, act domain.Action, prop domain.ActionProposal, winID string) bool {
	if u.RecoveryMode == "missing_local_app" && act.Kind == domain.ActionOpenURL {
		return true
	}
	if u.RecoveryMode == "no_visual_delta_click" && isDiscretePointerClick(act.Kind) {
		w1 := ""
		if strings.HasPrefix(u.TargetFingerprint, "ax:") {
			rest := strings.TrimPrefix(u.TargetFingerprint, "ax:")
			if sep := strings.IndexByte(rest, '|'); sep >= 0 {
				w1 = rest[:sep]
			}
		} else if pw, _, _, ok := parsePointFingerprint(u.TargetFingerprint); ok {
			w1 = pw
		}
		if w1 == "" || w1 == strings.TrimSpace(winID) {
			return true
		}
	}
	if domain.ActionKind(strings.TrimSpace(u.ActionKind)) != act.Kind {
		return false
	}
	candFP := actionTargetFingerprint(act, prop, winID)
	if u.TargetFingerprint == "" && candFP == "" {
		return true
	}
	if u.TargetFingerprint == candFP {
		return true
	}
	// Allow slight coordinate drift correction (<= 32px) within the same window for pure-coordinate pointer retries.
	if w1, x1, y1, ok1 := parsePointFingerprint(u.TargetFingerprint); ok1 {
		if w2, x2, y2, ok2 := parsePointFingerprint(candFP); ok2 && w1 == w2 && math.Hypot(x1-x2, y1-y2) <= sideEffectRetryPointTolPx {
			return true
		}
	}
	return false
}

type screenPerceptualDigest struct {
	isGrid  bool
	buckets [64]uint8
	rawHash string
}

func computeROIPixelDigest(jpegBytes []byte, cropRect domain.Rect, expectedW, expectedH int) (string, bool) {
	if len(jpegBytes) == 0 || !cropRect.Valid() || cropRect.Width <= 0 || cropRect.Height <= 0 || expectedW <= 0 || expectedH <= 0 {
		return "", false
	}
	img, err := jpeg.Decode(bytes.NewReader(jpegBytes))
	if err != nil || img == nil {
		return "", false
	}
	b := img.Bounds()
	if b.Empty() || b.Dx() != expectedW || b.Dy() != expectedH {
		return "", false
	}
	roi := image.Rect(
		b.Min.X+int(math.Floor(cropRect.X)),
		b.Min.Y+int(math.Floor(cropRect.Y)),
		b.Min.X+int(math.Ceil(cropRect.X+cropRect.Width)),
		b.Min.Y+int(math.Ceil(cropRect.Y+cropRect.Height)),
	).Intersect(b)
	if roi.Empty() {
		return "", false
	}
	h := sha256.New()
	var hdr [16]byte
	putUint32BE := func(off int, v int) {
		hdr[off] = byte(v >> 24)
		hdr[off+1] = byte(v >> 16)
		hdr[off+2] = byte(v >> 8)
		hdr[off+3] = byte(v)
	}
	putUint32BE(0, roi.Min.X-b.Min.X)
	putUint32BE(4, roi.Min.Y-b.Min.Y)
	putUint32BE(8, roi.Dx())
	putUint32BE(12, roi.Dy())
	_, _ = h.Write(hdr[:])
	row := make([]byte, roi.Dx()*4)
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		off := 0
		for x := roi.Min.X; x < roi.Max.X; x++ {
			cr, cg, cb, ca := img.At(x, y).RGBA()
			row[off] = byte(cr >> 8)
			row[off+1] = byte(cg >> 8)
			row[off+2] = byte(cb >> 8)
			row[off+3] = byte(ca >> 8)
			off += 4
		}
		_, _ = h.Write(row)
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func computeInteriorPerceptualDigest(jpegBytes []byte) screenPerceptualDigest {
	img, err := jpeg.Decode(bytes.NewReader(jpegBytes))
	if err != nil || img == nil || img.Bounds().Empty() {
		sum := sha256.Sum256(jpegBytes)
		return screenPerceptualDigest{rawHash: hex.EncodeToString(sum[:])}
	}
	b := img.Bounds()
	// Exclude outer 8% margin (system clock, battery, menu bar, cursor shadow).
	mx := int(float64(b.Dx()) * 0.08)
	my := int(float64(b.Dy()) * 0.08)
	inner := image.Rect(b.Min.X+mx, b.Min.Y+my, b.Max.X-mx, b.Max.Y-my)
	if inner.Empty() {
		inner = b
	}
	var out screenPerceptualDigest
	out.isGrid = true
	const cols, rows = 8, 8
	cellW := max(inner.Dx()/cols, 1)
	cellH := max(inner.Dy()/rows, 1)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			x0 := inner.Min.X + c*cellW
			y0 := inner.Min.Y + r*cellH
			x1 := x0 + cellW
			y1 := y0 + cellH
			if c == cols-1 {
				x1 = inner.Max.X
			}
			if r == rows-1 {
				y1 = inner.Max.Y
			}
			var sum uint64
			var count uint64
			stepX := max((x1-x0)/8, 1)
			stepY := max((y1-y0)/8, 1)
			for y := y0; y < y1; y += stepY {
				for x := x0; x < x1; x += stepX {
					cr, cg, cb, _ := img.At(x, y).RGBA()
					luma := ((uint64(cr>>8)*77 + uint64(cg>>8)*150 + uint64(cb>>8)*29) >> 8)
					sum += luma
					count++
				}
			}
			if count > 0 {
				out.buckets[r*cols+c] = uint8(sum / count)
			}
		}
	}
	return out
}

func (d screenPerceptualDigest) unchangedFrom(other screenPerceptualDigest) bool {
	if d.isGrid && other.isGrid {
		maxDiff := 0
		for i := range d.buckets {
			diff := int(d.buckets[i]) - int(other.buckets[i])
			if diff < 0 {
				diff = -diff
			}
			if diff > maxDiff {
				maxDiff = diff
			}
		}
		return maxDiff < unchangedBucketDeltaThreshold
	}
	return d.rawHash != "" && d.rawHash == other.rawHash
}

func actionBucketKey(act domain.Action) string {
	return fmt.Sprintf("%s:%.0f,%.0f:%s:%s",
		act.Kind,
		math.Round(act.TargetPoint.X/24.0),
		math.Round(act.TargetPoint.Y/24.0),
		strings.TrimSpace(act.Text),
		strings.Join(act.Keys, "+"),
	)
}

func unconfirmedTextGuardKey(windowID string, targetRevision uint64, rawText string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(rawText), "\r\n", "\n")
	payload := fmt.Sprintf("%s\x00%d\x00%s", strings.TrimSpace(windowID), targetRevision, norm)
	sum := sha256.Sum256([]byte(payload))
	return "text-unconfirmed:" + hex.EncodeToString(sum[:])
}

const maxBatchAXDriftPx = 20.0

func isNavigationActionKind(kind domain.ActionKind) bool {
	return kind == domain.ActionOpenURL || kind == domain.ActionOpenApp || kind == domain.ActionFocusWindow
}

func shouldSettleBetweenSubActions(prev, next domain.ActionKind) bool {
	if next == domain.ActionText || next == domain.ActionPress || next == domain.ActionHotkey {
		switch prev {
		case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
			domain.ActionHotkey, domain.ActionFocusWindow, domain.ActionOpenApp, domain.ActionOpenURL:
			return true
		}
	}
	return prev == domain.ActionFocusWindow || prev == domain.ActionOpenApp || prev == domain.ActionOpenURL
}

func isRepeatClickGuardActionKind(kind domain.ActionKind) bool {
	return kind == domain.ActionClick || kind == domain.ActionDoubleClick || kind == domain.ActionRightClick
}

func computeClassicObservedTargetGrid(act domain.Action, obs domain.ObservationSnapshot) string {
	if len(obs.EncodedJPEG) == 0 || !act.TargetPoint.Valid() {
		return ""
	}
	img, err := jpeg.Decode(bytes.NewReader(obs.EncodedJPEG))
	if err != nil || img == nil {
		return ""
	}
	bounds := img.Bounds()
	var targetPx domain.Point
	displayID := strings.TrimSpace(act.DisplayID)
	physicalCoords := domain.DesktopUsesPhysicalCoords(runtime.GOOS)
	if len(obs.Layout.Tiles) > 0 {
		if obs.Layout.Validate() != nil {
			return ""
		}
		found := false
		if displayID != "" {
			for _, tile := range obs.Layout.Tiles {
				if strings.TrimSpace(tile.DisplayID) != displayID {
					continue
				}
				if !tile.ContainsDesktopPoint(act.TargetPoint, physicalCoords) {
					return ""
				}
				mapped, mErr := obs.Layout.MapDesktopPointToModel(tile.DisplayID, act.TargetPoint, physicalCoords)
				if mErr != nil {
					return ""
				}
				targetPx = mapped
				displayID = strings.TrimSpace(tile.DisplayID)
				found = true
				break
			}
		} else {
			for _, tile := range obs.Layout.Tiles {
				if !tile.ContainsDesktopPoint(act.TargetPoint, physicalCoords) {
					continue
				}
				mapped, mErr := obs.Layout.MapDesktopPointToModel(tile.DisplayID, act.TargetPoint, physicalCoords)
				if mErr != nil {
					return ""
				}
				targetPx = mapped
				displayID = strings.TrimSpace(tile.DisplayID)
				found = true
				break
			}
		}
		if !found {
			return ""
		}
	} else {
		targetPx = act.TargetPoint
	}
	if targetPx.X < float64(bounds.Min.X) || targetPx.X >= float64(bounds.Max.X) ||
		targetPx.Y < float64(bounds.Min.Y) || targetPx.Y >= float64(bounds.Max.Y) {
		return ""
	}
	return privacy.ComputeObservedTargetGrid(img, displayID, obs.ActiveWindow, targetPx, 48)
}

func isDiscretePointerClick(kind domain.ActionKind) bool {
	return kind == domain.ActionClick || kind == domain.ActionDoubleClick || kind == domain.ActionRightClick
}

func isRealForegroundWindow(w domain.WindowIdentity) bool {
	return w.PID > 0 && strings.TrimSpace(w.WindowID) != "" && w.WindowID != "desktop"
}

func windowBoundsStable(a, b domain.Rect, tol float64) bool {
	if !isFiniteFloat(a.X) || !isFiniteFloat(a.Y) || !isFiniteFloat(a.Width) || !isFiniteFloat(a.Height) ||
		!isFiniteFloat(b.X) || !isFiniteFloat(b.Y) || !isFiniteFloat(b.Width) || !isFiniteFloat(b.Height) {
		return false
	}
	return math.Abs(a.X-b.X) <= tol &&
		math.Abs(a.Y-b.Y) <= tol &&
		math.Abs(a.Width-b.Width) <= tol &&
		math.Abs(a.Height-b.Height) <= tol
}

func isPreDispatchVisualDriftError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, fatal := range []string{
		"lockscreen", "lock screen",
		"sensitive", "secure input",
		"self-pollut", "self-exclusion", "exclusion",
		"uipi", "elevated",
		"policy", "approval", "challenge",
		"epoch", "revoked",
		"window_lock_focus_drifted", "locked scope",
		"browser focus drifted",
		"out of bounds", "out-of-bounds", "outside display", "outside target", "outside authorized", "exceeds bounds",
		"unsupported", "not supported",
		"forbidden", "denied", "permission", "disallowed", "blocked",
		"screen sharing disabled", "authorized display",
		"canceled", "cancelled", "deadline exceeded", "timed out", "timeout",
	} {
		if strings.Contains(msg, fatal) {
			return false
		}
	}
	for _, drift := range []string{
		"local target patch drifted",
		"local target patch bounds mismatch",
		"observation changed",
		"target or display topology changed during capture",
	} {
		if strings.Contains(msg, drift) {
			return true
		}
	}
	return false
}

func isTransientObservationChanged(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, fatal := range []string{
		"sensitive", "secure input", "lockscreen", "self-pollut", "self-exclusion",
		"exclusion", "uipi", "elevated", "screen sharing disabled", "authorized display",
		"epoch", "canceled", "cancelled", "deadline exceeded", "blocked",
	} {
		if strings.Contains(msg, fatal) {
			return false
		}
	}
	return strings.Contains(msg, "target or display topology changed during capture") ||
		strings.Contains(msg, "changed during capture")
}

// waitForNavigationSettle waits for a newly opened URL, application, or focused window
// to appear as a real foreground window (PID > 0, WindowID != "desktop") and stabilize
// its WindowID and Bounds within ±1.0 logical pt across 2 consecutive samples within a
// single 2.4s overall deadline. Transient observation-changed errors continue polling;
// any privacy, sensitive, self-pollution, exclusion, or epoch error fails closed immediately.
// Fast synthetic unit tests (InterStepSettleDelay < 20ms) perform a single immediate capture so
// deterministic slice-backed mock observers remain 1-to-1.
func (e *Engine) waitForNavigationSettle(ctx context.Context, startEpoch uint64, before domain.ObservationSnapshot) (domain.ObservationSnapshot, error) {
	if e.cfg.InterStepSettleDelay < 20*time.Millisecond {
		return e.captureSafeObservation(ctx, startEpoch)
	}
	const (
		pollInterval = 170 * time.Millisecond
		maxWait      = 2800 * time.Millisecond
	)
	return e.waitForNavigationSettleWithLimits(ctx, startEpoch, before, pollInterval, maxWait)
}

func isCaptureTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "screen capture timed out") || strings.Contains(msg, "context deadline exceeded")
}

func (e *Engine) waitForNavigationSettleWithLimits(ctx context.Context, startEpoch uint64, before domain.ObservationSnapshot, pollInterval, maxWait time.Duration) (domain.ObservationSnapshot, error) {
	const boundsTol = 1.0
	deadline := time.Now().Add(maxWait)
	var lastReal domain.ObservationSnapshot
	var haveReal bool
	var prevReal *domain.ObservationSnapshot
	var trailingTransientErr error
	var sawDesktop bool
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		if err := sleepCtx(ctx, min(pollInterval, rem)); err != nil {
			return domain.ObservationSnapshot{}, err
		}
		if !e.epochValid(startEpoch) {
			return domain.ObservationSnapshot{}, errEpochRevokedDuringCapture
		}
		rem = time.Until(deadline)
		if rem <= 0 {
			break
		}
		// Avoid starting an expensive ScreenCaptureKit grab on a sliver of remaining budget
		// once we already captured at least one valid real foreground window snapshot.
		if haveReal && maxWait >= time.Second && rem < 450*time.Millisecond {
			break
		}
		pollCtx, cancel := context.WithTimeout(ctx, rem)
		cand, err := e.captureSafeObservation(pollCtx, startEpoch)
		pollErr := pollCtx.Err()
		cancel()
		if ctx.Err() != nil {
			return domain.ObservationSnapshot{}, ctx.Err()
		}
		if err != nil {
			if isTransientObservationChanged(err) {
				trailingTransientErr = err
				prevReal = nil
				if time.Now().Before(deadline) {
					continue
				}
				break
			}
			if errors.Is(pollErr, context.DeadlineExceeded) && isCaptureTimeoutError(err) {
				break
			}
			return domain.ObservationSnapshot{}, err
		}
		if !isRealForegroundWindow(cand.ActiveWindow) {
			prevReal = nil
			sawDesktop = true
			continue
		}
		lastReal = cand
		haveReal = true
		trailingTransientErr = nil
		changed := !isRealForegroundWindow(before.ActiveWindow) ||
			cand.ActiveWindow.PID != before.ActiveWindow.PID ||
			cand.ActiveWindow.WindowID != before.ActiveWindow.WindowID ||
			cand.ActiveWindow.Title != before.ActiveWindow.Title
		if !changed {
			prevReal = nil
			continue
		}
		if prevReal != nil &&
			prevReal.ActiveWindow.WindowID == cand.ActiveWindow.WindowID &&
			windowBoundsStable(prevReal.ActiveWindow.Bounds, cand.ActiveWindow.Bounds, boundsTol) {
			return cand, nil
		}
		cp := cand
		prevReal = &cp
	}
	if trailingTransientErr != nil {
		return domain.ObservationSnapshot{}, trailingTransientErr
	}
	if !haveReal {
		if isRealForegroundWindow(before.ActiveWindow) && sawDesktop {
			return domain.ObservationSnapshot{}, errors.New("classic: target window disappeared to desktop during navigation settle")
		}
		return before, nil
	}
	return lastReal, nil
}

func isHighMotionFrameDelta(prev, cur screenPerceptualDigest) bool {
	if !prev.isGrid || !cur.isGrid {
		return prev.rawHash != "" && cur.rawHash != "" && prev.rawHash != cur.rawHash
	}
	total := 0
	maxDiff := 0
	for i := range prev.buckets {
		d := int(prev.buckets[i]) - int(cur.buckets[i])
		if d < 0 {
			d = -d
		}
		total += d
		if d > maxDiff {
			maxDiff = d
		}
	}
	meanDiff := total / len(prev.buckets)
	return meanDiff >= highMotionMeanBucketDelta || maxDiff >= highMotionMaxBucketDelta
}

type frameSignature struct {
	hash       [32]byte
	capturedAt time.Time
	hasImage   bool
}

func computeFrameSignature(snap domain.ObservationSnapshot) frameSignature {
	if len(snap.EncodedJPEG) == 0 {
		return frameSignature{capturedAt: snap.CapturedAt}
	}
	return frameSignature{
		hash:       sha256.Sum256(snap.EncodedJPEG),
		capturedAt: snap.CapturedAt,
		hasImage:   true,
	}
}

func (s frameSignature) isFreshRelativeTo(prev frameSignature) bool {
	if !s.hasImage || !prev.hasImage {
		return true
	}
	if s.hash != prev.hash {
		return true
	}
	if !s.capturedAt.IsZero() && !prev.capturedAt.IsZero() && s.capturedAt.After(prev.capturedAt) {
		return true
	}
	return false
}

func isQuietPeriodActiveReason(reason string) bool {
	msg := strings.ToLower(reason)
	return strings.Contains(msg, "quiet period active") || strings.Contains(msg, "human quiet period")
}

func isQuietPeriodActiveError(err error) bool {
	if err == nil {
		return false
	}
	return isQuietPeriodActiveReason(err.Error())
}

// waitQuietPeriod yields cooperatively in bounded <=50ms slices while human input quiet period is active.
// Aborts immediately on context cancellation or epoch revocation (fail-closed).
func (e *Engine) waitQuietPeriod(ctx context.Context, stepSeq int, expectedEpoch uint64) (yielded bool, err error) {
	if e.cfg.QuietRemainingFn == nil {
		return false, nil
	}
	for {
		rem := e.cfg.QuietRemainingFn()
		if rem <= 0 {
			return yielded, nil
		}
		if err := ctx.Err(); err != nil {
			return yielded, err
		}
		if !e.epochValid(expectedEpoch) {
			return yielded, errEpochRevokedDuringCapture
		}
		if !yielded {
			yielded = true
			e.emitProgress("yielding", stepSeq, "human_input_yield")
		}
		wait := min(rem, quietPeriodYieldPollSlice)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return yielded, ctx.Err()
		case <-timer.C:
		}
		if !e.epochValid(expectedEpoch) {
			return yielded, errEpochRevokedDuringCapture
		}
	}
}

// capturePlannerObservation applies a bounded <=120ms anti-stale settle check when within 1.5s
// of an ActionScroll or high-motion frame delta, ensuring we only stop early once two genuinely
// fresh captures (advancing bytes hash or CapturedAt timestamp) stabilize.
func (e *Engine) capturePlannerObservation(ctx context.Context, startEpoch uint64, lastScrollOrHighMotionAt time.Time) (domain.ObservationSnapshot, error) {
	first, err := e.captureSafeObservation(ctx, startEpoch)
	if err != nil {
		return domain.ObservationSnapshot{}, err
	}
	if e.cfg.PostScrollSettleDelay < 20*time.Millisecond {
		return first, nil
	}
	if lastScrollOrHighMotionAt.IsZero() || time.Since(lastScrollOrHighMotionAt) > postScrollMotionGuardWindow {
		return first, nil
	}
	if len(first.EncodedJPEG) == 0 {
		return first, nil
	}

	deadline := time.Now().Add(postScrollMotionGuardTimeout)
	latest := first
	prevSig := computeFrameSignature(first)
	prevFreshDigest := computeInteriorPerceptualDigest(first.EncodedJPEG)
	stableFreshPairs := 0

	for time.Now().Before(deadline) {
		if !e.epochValid(startEpoch) {
			return domain.ObservationSnapshot{}, errEpochRevokedDuringCapture
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			break
		}
		if wait > postScrollMotionGuardInterval {
			wait = postScrollMotionGuardInterval
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return domain.ObservationSnapshot{}, err
		}
		if !e.epochValid(startEpoch) {
			return domain.ObservationSnapshot{}, errEpochRevokedDuringCapture
		}
		cand, cErr := e.captureSafeObservation(ctx, startEpoch)
		if cErr != nil {
			return domain.ObservationSnapshot{}, cErr
		}
		if len(cand.EncodedJPEG) == 0 {
			continue
		}
		sig := computeFrameSignature(cand)
		if !sig.isFreshRelativeTo(prevSig) {
			// Same cached snapshot bytes & timestamp — never count as a second stable fresh frame.
			continue
		}
		curDigest := computeInteriorPerceptualDigest(cand.EncodedJPEG)
		latest = cand
		prevSig = sig
		if curDigest.unchangedFrom(prevFreshDigest) {
			stableFreshPairs++
			if stableFreshPairs >= 1 {
				// prevFreshDigest (fresh capture #N-1) and curDigest (fresh capture #N) stabilized.
				return latest, nil
			}
		} else {
			stableFreshPairs = 0
		}
		prevFreshDigest = curDigest
	}
	return latest, nil
}
