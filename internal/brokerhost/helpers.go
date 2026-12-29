package brokerhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/privacy"
)

const (
	defaultTargetDigestHalfSizePx = 48

	approvalMinAllowedDim    = 100.0
	approvalMaxAllowedWidth  = 680.0
	approvalMaxAllowedHeight = 520.0
	approvalPadX             = 10.0
	approvalPadUniform       = 10.0
	approvalPadTopClientOnly = 40.0
	approvalPadBottomClient  = 12.0
	approvalClientOnlyMaxH   = 290.0
	approvalMaxCoordAbs      = 1_000_000.0
)

func displayTransformsFromInfo(displays []domain.DisplayInfo) []domain.DisplayTransform {
	if len(displays) == 0 {
		return nil
	}
	out := make([]domain.DisplayTransform, 0, len(displays))
	for _, d := range displays {
		out = append(out, domain.DisplayTransform{
			DisplayID:       d.ID,
			IsPrimaryActive: d.IsPrimary,
			PhysicalBounds:  d.PhysicalBounds,
			LogicalBounds:   d.LogicalBounds,
			ScaleFactor:     d.ScaleFactor,
			RotationDegrees: d.RotationDegrees,
		})
	}
	return out
}

func padApprovalLogicalRect(r domain.Rect) domain.Rect {
	padTop := approvalPadUniform
	padBottom := approvalPadUniform
	if r.Height <= approvalClientOnlyMaxH {
		padTop = approvalPadTopClientOnly
		padBottom = approvalPadBottomClient
	}
	return domain.Rect{
		X:      r.X - approvalPadX,
		Y:      r.Y - padTop,
		Width:  r.Width + 2*approvalPadX,
		Height: r.Height + padTop + padBottom,
	}
}

func rectsIntersectOpen(a, b domain.Rect) bool {
	return a.X < b.X+b.Width &&
		b.X < a.X+a.Width &&
		a.Y < b.Y+b.Height &&
		b.Y < a.Y+a.Height
}

// mapLogicalApprovalRectToWatcherSpace converts outer approval window bounds reported in screen
// DIPs (from MyGo Window.Bounds) into the host OS takeover watcher's raw mouse-click coordinate
// space (logical DIPs on macOS/Linux; physical desktop pixels on Windows).
// Invalid or oversized rects fail closed by returning a zero domain.Rect{}.
func mapLogicalApprovalRectToWatcherSpace(logicalRect domain.Rect, tiles []domain.DisplayTransform, goos string) domain.Rect {
	if !logicalRect.Valid() ||
		math.Abs(logicalRect.X) > approvalMaxCoordAbs || math.Abs(logicalRect.Y) > approvalMaxCoordAbs ||
		logicalRect.Width < approvalMinAllowedDim || logicalRect.Width > approvalMaxAllowedWidth ||
		logicalRect.Height < approvalMinAllowedDim || logicalRect.Height > approvalMaxAllowedHeight {
		return domain.Rect{}
	}
	padded := padApprovalLogicalRect(logicalRect)
	if !padded.Valid() {
		return domain.Rect{}
	}
	if !domain.DesktopUsesPhysicalCoords(goos) {
		return padded
	}
	center := domain.Point{
		X: padded.X + padded.Width/2,
		Y: padded.Y + padded.Height/2,
	}
	var matched *domain.DisplayTransform
	for i := range tiles {
		if tiles[i].LogicalBounds.Valid() && tiles[i].LogicalBounds.Contains(center) {
			matched = &tiles[i]
			break
		}
	}
	if matched == nil {
		for i := range tiles {
			if tiles[i].LogicalBounds.Valid() && rectsIntersectOpen(padded, tiles[i].LogicalBounds) {
				matched = &tiles[i]
				break
			}
		}
	}
	if matched == nil {
		for i := range tiles {
			if tiles[i].IsPrimaryActive && tiles[i].LogicalBounds.Valid() {
				matched = &tiles[i]
				break
			}
		}
	}
	if matched == nil {
		for i := range tiles {
			if tiles[i].LogicalBounds.Valid() {
				matched = &tiles[i]
				break
			}
		}
	}
	if matched == nil || !matched.LogicalBounds.Valid() {
		return domain.Rect{}
	}
	if matched.PhysicalBounds.Valid() {
		scaleX := matched.ScaleFactor
		if math.IsNaN(scaleX) || math.IsInf(scaleX, 0) || scaleX <= 0 {
			scaleX = 1.0
		}
		scaleY := scaleX
		sx := matched.PhysicalBounds.Width / matched.LogicalBounds.Width
		sy := matched.PhysicalBounds.Height / matched.LogicalBounds.Height
		if !math.IsNaN(sx) && !math.IsInf(sx, 0) && sx > 0 && !math.IsNaN(sy) && !math.IsInf(sy, 0) && sy > 0 {
			scaleX = sx
			scaleY = sy
		}
		out := domain.Rect{
			X:      matched.PhysicalBounds.X + (padded.X-matched.LogicalBounds.X)*scaleX,
			Y:      matched.PhysicalBounds.Y + (padded.Y-matched.LogicalBounds.Y)*scaleY,
			Width:  padded.Width * scaleX,
			Height: padded.Height * scaleY,
		}
		if !out.Valid() {
			return domain.Rect{}
		}
		return out
	}
	if math.IsNaN(matched.ScaleFactor) || math.IsInf(matched.ScaleFactor, 0) || matched.ScaleFactor <= 0 ||
		matched.LogicalBounds.X != 0 || matched.LogicalBounds.Y != 0 {
		return domain.Rect{}
	}
	out := domain.Rect{
		X:      padded.X * matched.ScaleFactor,
		Y:      padded.Y * matched.ScaleFactor,
		Width:  padded.Width * matched.ScaleFactor,
		Height: padded.Height * matched.ScaleFactor,
	}
	if !out.Valid() {
		return domain.Rect{}
	}
	return out
}

func actionHasTargetPoint(act domain.Action) bool {
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
		domain.ActionDrag, domain.ActionMove:
		return act.TargetPoint.Valid()
	default:
		// ActionScroll always uses the full-frame digest so coordinate-less scrolls resolved
		// once inside SafetyBroker.Propose never switch digest modes between Propose and Dispatch.
		return false
	}
}

func pointInImageBounds(pt domain.Point, b image.Rectangle) bool {
	return pt.X >= float64(b.Min.X) && pt.X < float64(b.Max.X) &&
		pt.Y >= float64(b.Min.Y) && pt.Y < float64(b.Max.Y)
}

func resolveImageTargetPoint(p domain.ActionProposal, snap domain.ObservationSnapshot, bounds image.Rectangle) (domain.Point, string, bool) {
	return resolveImageTargetPointForSpace(p, snap, bounds, domain.DesktopUsesPhysicalCoords(runtime.GOOS))
}

func resolveImageTargetPointForSpace(p domain.ActionProposal, snap domain.ObservationSnapshot, bounds image.Rectangle, physicalSpace bool) (domain.Point, string, bool) {
	pt := p.Action.TargetPoint
	if !pt.Valid() {
		return domain.Point{}, "", false
	}
	if len(snap.Layout.Tiles) > 0 {
		if snap.Layout.Validate() != nil {
			return domain.Point{}, "", false
		}
		if d := strings.TrimSpace(p.Action.DisplayID); d != "" {
			for _, tile := range snap.Layout.Tiles {
				if tile.DisplayID != d {
					continue
				}
				if !tile.ContainsDesktopPoint(pt, physicalSpace) {
					return domain.Point{}, "", false
				}
				mapped, err := snap.Layout.MapDesktopPointToModel(d, pt, physicalSpace)
				if err == nil && pointInImageBounds(mapped, bounds) {
					return mapped, d, true
				}
				return domain.Point{}, "", false
			}
			return domain.Point{}, "", false
		}
		for _, tile := range snap.Layout.Tiles {
			if !tile.ContainsDesktopPoint(pt, physicalSpace) {
				continue
			}
			mapped, err := snap.Layout.MapDesktopPointToModel(tile.DisplayID, pt, physicalSpace)
			if err == nil && pointInImageBounds(mapped, bounds) {
				return mapped, tile.DisplayID, true
			}
		}
		return domain.Point{}, "", false
	}
	if pointInImageBounds(pt, bounds) {
		return pt, strings.TrimSpace(p.Action.DisplayID), true
	}
	return domain.Point{}, "", false
}

// computeStructuralWindowDigest hashes immutable window/topology identity metadata so
// non-pointer actions fail closed on window/PID/bounds/display drift without false
// rejections from 1s menu-bar clock ticks, blinking carets, or approval focus bounces.
func computeStructuralWindowDigest(snap domain.ObservationSnapshot) string {
	w := snap.ActiveWindow
	raw := fmt.Sprintf("win-struct:v1|disp=%d|wid=%s|pid=%d|pstart=%d|app=%s|bounds=%v",
		snap.DisplayRevision,
		w.WindowID, w.PID, w.ProcessStartUnixNano, w.AppID, w.Bounds)
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// computeSnapshotTargetDigest hashes a local ±48px patch around the action target inside the
// decoded JPEG for targeted pointer actions (falling back strictly to the full-frame pixel digest
// if JPEG decoding or mapping fails — never to pixel-blind structural metadata), and uses the
// deterministic structural target window digest strictly for non-pointer actions.
func computeSnapshotTargetDigest(p domain.ActionProposal, snap domain.ObservationSnapshot) string {
	return computeSnapshotTargetDigestForSpace(p, snap, domain.DesktopUsesPhysicalCoords(runtime.GOOS))
}

func computeSnapshotTargetDigestForSpace(p domain.ActionProposal, snap domain.ObservationSnapshot, physicalSpace bool) string {
	if actionHasTargetPoint(p.Action) {
		if len(snap.EncodedJPEG) > 0 {
			if img, err := jpeg.Decode(bytes.NewReader(snap.EncodedJPEG)); err == nil && img != nil {
				if targetPx, displayID, ok := resolveImageTargetPointForSpace(p, snap, img.Bounds(), physicalSpace); ok {
					if dig := privacy.ComputeScopedTargetDigest(img, displayID, snap.ActiveWindow, snap.TargetRevision, targetPx, defaultTargetDigestHalfSizePx); dig != "" {
						return dig
					}
				}
			}
		}
		return broker.ComputeFrameDigest(snap.EncodedJPEG)
	}
	return computeStructuralWindowDigest(snap)
}

type brokerExcludeTracker struct {
	mu          sync.Mutex
	extraPIDs   []int
	launcherPID int
	uiPID       int
	approvalPID int
}

func (t *brokerExcludeTracker) updateAndSync(fn func(*brokerExcludeTracker), apply func([]int)) []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if fn != nil {
		fn(t)
	}
	pids := t.pidsLocked()
	if apply != nil {
		apply(pids)
	}
	return pids
}

func (t *brokerExcludeTracker) setExtraPIDs(extra []int, apply func([]int)) []int {
	return t.updateAndSync(func(tr *brokerExcludeTracker) {
		cleaned := make([]int, 0, len(extra))
		for _, pid := range extra {
			if pid > 0 && !slices.Contains(cleaned, pid) {
				cleaned = append(cleaned, pid)
			}
		}
		tr.extraPIDs = cleaned
	}, apply)
}

func (t *brokerExcludeTracker) setLauncherAndUI(launcherPID, uiPID int, apply func([]int)) []int {
	return t.updateAndSync(func(tr *brokerExcludeTracker) {
		if launcherPID > 0 {
			tr.launcherPID = launcherPID
		}
		if uiPID > 0 {
			tr.uiPID = uiPID
		}
	}, apply)
}

func (t *brokerExcludeTracker) setUIPID(uiPID int, apply func([]int)) []int {
	return t.updateAndSync(func(tr *brokerExcludeTracker) {
		if uiPID > 0 {
			tr.uiPID = uiPID
		}
	}, apply)
}

func (t *brokerExcludeTracker) setApprovalPID(approvalPID int, apply func([]int)) []int {
	return t.updateAndSync(func(tr *brokerExcludeTracker) {
		if approvalPID > 0 {
			tr.approvalPID = approvalPID
		} else {
			tr.approvalPID = 0
		}
	}, apply)
}

func (t *brokerExcludeTracker) clearApprovalPIDIfMatch(pid int, apply func([]int)) []int {
	return t.updateAndSync(func(tr *brokerExcludeTracker) {
		if pid <= 0 || tr.approvalPID == pid {
			tr.approvalPID = 0
		}
	}, apply)
}

func (t *brokerExcludeTracker) pidsLocked() []int {
	out := make([]int, 0, 3+len(t.extraPIDs))
	for _, pid := range []int{t.launcherPID, t.uiPID, t.approvalPID} {
		if pid > 0 && !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	for _, pid := range t.extraPIDs {
		if pid > 0 && !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	return out
}

func shouldHandleTakeoverSignal(sig ports.TakeoverSignal, hasActiveWork bool) bool {
	if sig.Reason == domain.RevokeEscPause || sig.Reason == domain.RevokeEscTerminate {
		return true
	}
	return hasActiveWork
}

// smokeNoopExecutor is strictly for M0 structural smoke checks — it performs NO OS input injection.
type smokeNoopExecutor struct{}

func (smokeNoopExecutor) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	return domain.OutcomeVerified, nil
}
func (smokeNoopExecutor) ReleaseKey(string) error    { return nil }
func (smokeNoopExecutor) ReleaseButton(string) error { return nil }

func smokeVerifier(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
	return domain.ObservationSnapshot{
		ObservationID: p.ObservationID,
		SessionID:     p.SessionID,
		Epoch:         p.Epoch,
		CapturedAt:    time.Now(),
		ActiveWindow: domain.WindowIdentity{
			WindowID:             "smoke-win",
			PID:                  os.Getpid(),
			ProcessStartUnixNano: 1,
			AppID:                "divemakeup.smoke",
			Title:                "M0 Smoke",
			Integrity:            domain.IntegrityMedium,
		},
	}, nil
}

func mintRandomSourceTag() (uint64, error) {
	var b [8]byte
	for i := 0; i < 8; i++ {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("broker: CSPRNG unavailable for takeover source tag: %w", err)
		}
		if runtime.GOOS == "windows" {
			// On 64-bit Windows 11 (26100+), win32kbase!SynthesizeMouseInput truncates
			// MOUSEINPUT.dwExtraInfo to 32 bits before delivering to WH_MOUSE_LL; mask to
			// a non-zero 31-bit positive integer so zero-extension and sign-extension are
			// identical and can never collide with Windows Pen/Touch MI_WP_SIGNATURE (0xFF5157xx).
			u31 := binary.LittleEndian.Uint32(b[:4]) & 0x7FFFFFFF
			if u31 != 0 {
				return uint64(u31), nil
			}
			continue
		}
		if tag := binary.LittleEndian.Uint64(b[:]); tag != 0 {
			return tag, nil
		}
	}
	return 0, fmt.Errorf("broker: CSPRNG generated zero source tag repeatedly")
}

func newPortalTokenStore() *observe.PortalTokenStore {
	if runtime.GOOS != "linux" {
		return nil
	}
	tokPath, err := config.DefaultPortalRestoreTokenPath()
	if err != nil || tokPath == "" {
		return nil
	}
	return &observe.PortalTokenStore{
		Load: func() (string, error) {
			return config.LoadPortalRestoreToken(tokPath)
		},
		Save: func(token string) error {
			return config.SavePortalRestoreToken(tokPath, token)
		},
		Clear: func() error {
			return config.RemovePortalRestoreToken(tokPath)
		},
	}
}

func resolveBrokerBinDir() (string, error) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "", fmt.Errorf("broker: resolve executable path: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
		exe = resolved
	}
	return filepath.Clean(filepath.Dir(exe)), nil
}

func parseApprovalTierFlag(raw string) (broker.ApprovalTier, error) {
	switch broker.ApprovalTier(strings.TrimSpace(raw)) {
	case broker.ApprovalTierStandard:
		return broker.ApprovalTierStandard, nil
	case broker.ApprovalTierStrict:
		return broker.ApprovalTierStrict, nil
	case broker.ApprovalTierRelaxedSafe:
		return broker.ApprovalTierRelaxedSafe, nil
	case broker.ApprovalTierFullAuto:
		return broker.ApprovalTierFullAuto, nil
	default:
		return "", broker.ErrInvalidApprovalTier
	}
}

func isPrivilegedApprovalTier(tier broker.ApprovalTier) bool {
	return tier == broker.ApprovalTierRelaxedSafe || tier == broker.ApprovalTierFullAuto
}

func safetyModeFromTier(tier broker.ApprovalTier) string {
	switch tier {
	case broker.ApprovalTierFullAuto:
		return "full_auto"
	case broker.ApprovalTierRelaxedSafe:
		return "relaxed_safe"
	default:
		return "standard"
	}
}

func safetyModeFromConfig(cfg config.Config) string {
	if cfg.Execution.EffectiveStartupMode() == config.ExecutionModeReadOnly {
		return "read_only"
	}
	switch cfg.Execution.EffectiveApprovalTier() {
	case config.ApprovalPolicyFullAuto:
		return "full_auto"
	case config.ApprovalPolicyRelaxedSafe:
		return "relaxed_safe"
	default:
		return "standard"
	}
}

func brokerTierFromConfig(cfg config.Config) broker.ApprovalTier {
	if cfg.Execution.EffectiveStartupMode() == config.ExecutionModeReadOnly {
		return broker.ApprovalTierStandard
	}
	switch cfg.Execution.EffectiveApprovalTier() {
	case config.ApprovalPolicyFullAuto:
		return broker.ApprovalTierFullAuto
	case config.ApprovalPolicyRelaxedSafe:
		return broker.ApprovalTierRelaxedSafe
	case config.ApprovalPolicyStrict:
		return broker.ApprovalTierStrict
	default:
		return broker.ApprovalTierStandard
	}
}

type cfgFileStamp struct {
	modTime time.Time
	size    int64
	sha256  string
	exists  bool
}

// executionPolicyFromReload decides which safety mode a live config reload applies. ok is false when the
// file vanished: Load then returns the first-run defaults, which are not the user's choice, so the
// broker keeps its current mode (or locks fail-closed if the file previously existed). A damaged file
// always locks the broker to read-only.
func executionPolicyFromReload(res config.LoadResult) (mode string, tier broker.ApprovalTier, ok bool) {
	if res.RecoveredFromCorrupt {
		return "read_only", broker.ApprovalTierStandard, true
	}
	if res.CreatedDefault {
		return "", "", false
	}
	return safetyModeFromConfig(res.Config), brokerTierFromConfig(res.Config), true
}

func lockBrokerFailClosed(b *broker.SafetyBroker, obs *observe.Observer, liveSafetyMode *atomic.Value, logger *slog.Logger) {
	if obs != nil {
		obs.SetAllowSensitiveCapture(false)
	}
	if b != nil {
		if err := b.SetPolicyState(broker.ApprovalTierStandard, true); err != nil {
			b.SetReadOnlyLocked(true)
			if logger != nil {
				logger.Warn("broker fail-closed: reset policy state failed", "err", err)
			}
		}
	}
	if liveSafetyMode != nil {
		liveSafetyMode.Store("read_only")
	}
}

func applyBrokerConfigReload(
	logger *slog.Logger,
	cfgStore *config.Store,
	b *broker.SafetyBroker,
	obs *observe.Observer,
	watcher *takeover.Watcher,
	liveLang *atomic.Value,
	liveSafetyMode *atomic.Value,
	syncTier bool,
	everExisted *bool,
) (bool, cfgFileStamp) {
	var loadRes config.LoadResult
	for attempt := 0; attempt < 2; attempt++ {
		var loadErr error
		loadRes, loadErr = cfgStore.Load()
		if loadErr != nil || loadRes.ReadError {
			if logger != nil {
				logger.Warn("broker config reload failed; locking fail-closed", "err", loadErr, "read_error", loadRes.ReadError)
			}
			if syncTier {
				lockBrokerFailClosed(b, obs, liveSafetyMode, logger)
			}
			return false, cfgFileStamp{}
		}
		if !loadRes.FileExisted {
			break
		}
		curFI, statErr := os.Lstat(cfgStore.Path())
		if statErr == nil && curFI.Mode()&os.ModeSymlink == 0 &&
			curFI.ModTime().Equal(loadRes.FileModTime) && curFI.Size() == loadRes.FileSize {
			break
		}
		if attempt == 0 {
			continue
		}
		if logger != nil {
			logger.Warn("broker config file changed repeatedly during reload; locking fail-closed", "err", statErr)
		}
		if syncTier {
			lockBrokerFailClosed(b, obs, liveSafetyMode, logger)
		}
		return false, cfgFileStamp{}
	}
	if !loadRes.CreatedDefault && everExisted != nil {
		*everExisted = true
	}
	if len(loadRes.IgnoredUnknownFields) > 0 && logger != nil {
		logger.Warn("broker config ignored unknown non-security fields", "fields", loadRes.IgnoredUnknownFields)
	}
	if b != nil {
		if pol := b.AccessPolicy(); pol != nil {
			if changed, err := pol.LoadConfigChanged(loadRes.Config.AccessControl); err != nil {
				if logger != nil {
					logger.Warn("broker config reload: access policy reload failed; keeping previous rules", "err", err)
				}
			} else if changed {
				b.BumpPolicyRevision()
			}
		} else if nextPol, err := broker.NewAppDomainPolicy(loadRes.Config.AccessControl); err == nil {
			b.SetAccessPolicy(nextPol)
		} else if logger != nil {
			logger.Warn("broker config reload: access policy init failed", "err", err)
		}
	}
	if watcher != nil {
		watcher.SetMouseMode(takeover.ParseMouseMode(loadRes.Config.UI.EffectiveMouseTakeoverMode()))
		if loadRes.Config.UI.GentleMouseDeadZonePx > 0 {
			watcher.SetGentleMouseDeadZone(float64(loadRes.Config.UI.GentleMouseDeadZonePx), takeover.MaxGentleMouseDeadZoneDur)
		} else {
			watcher.SetGentleMouseDeadZone(0, 0)
		}
	}
	if liveLang != nil {
		if norm := config.NormalizeLanguageCode(loadRes.Config.UI.Language); norm != "" {
			liveLang.Store(norm)
		}
	}
	if syncTier {
		if loadRes.RecoveredFromCorrupt {
			if logger != nil {
				logger.Warn("broker config was corrupt or unsupported; locking read-only", "reason", loadRes.RecoveryReason)
			}
			lockBrokerFailClosed(b, obs, liveSafetyMode, logger)
		} else if loadRes.CreatedDefault {
			if everExisted != nil && *everExisted {
				if logger != nil {
					logger.Warn("broker config file disappeared after existing; locking fail-closed")
				}
				lockBrokerFailClosed(b, obs, liveSafetyMode, logger)
				return false, cfgFileStamp{}
			}
			// Brand-new install before any save: keep the CLI -approval-tier flag passed by dive-launcher.
			return true, cfgFileStamp{}
		} else {
			nextMode, nextTier, ok := executionPolicyFromReload(loadRes)
			if !ok {
				return false, cfgFileStamp{}
			}
			// When tightening away from full_auto, disable sensitive capture BEFORE updating tier/mode.
			if obs != nil && nextMode != "full_auto" {
				obs.SetAllowSensitiveCapture(false)
			}
			if b != nil {
				wantLocked := nextMode == "read_only"
				if nextTier != b.ApprovalTier() || wantLocked != b.IsReadOnlyLocked() {
					if err := b.SetPolicyState(nextTier, wantLocked); err != nil {
						if logger != nil {
							logger.Warn("broker config reload: update policy state failed; locking fail-closed", "tier", nextTier, "err", err)
						}
						lockBrokerFailClosed(b, obs, liveSafetyMode, logger)
						return false, cfgFileStamp{}
					}
				}
			}
			if obs != nil {
				obs.SetAllowSensitiveCapture(nextMode == "full_auto")
			}
			if liveSafetyMode != nil {
				liveSafetyMode.Store(nextMode)
			}
		}
	}
	stamp := cfgFileStamp{
		modTime: loadRes.FileModTime,
		size:    loadRes.FileSize,
		sha256:  loadRes.FileSHA256,
		exists:  loadRes.FileExisted,
	}
	if stamp.exists && everExisted != nil {
		*everExisted = true
	}
	return true, stamp
}

func sameOSDir(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func expectedExecutableForRole(role domain.PrincipalRole) (string, bool) {
	switch role {
	case domain.RoleApproval:
		return "dive-approval", true
	case domain.RoleSupervisor:
		return "dive-supervisor", true
	case domain.RoleUI:
		return "dive", true
	case domain.RoleRuntime:
		return "dive-runtime", true
	case domain.RoleMCP:
		return "dive-mcp", true
	default:
		// RoleLauncher and unknown roles can NEVER be provisioned via ProvisionPeer.
		return "", false
	}
}

func canonicalExecutablePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty executable path")
	}
	fi, err := os.Lstat(raw)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", errors.New("executable must be a regular non-symlink file")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved == "" {
		return "", errors.New("cannot resolve canonical executable path")
	}
	return filepath.Clean(resolved), nil
}

func isAllowedPeerExecutableBase(role domain.PrincipalRole, actualBase string) bool {
	expectedBase, ok := expectedExecutableForRole(role)
	if !ok {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(actualBase, expectedBase+".exe") || strings.EqualFold(actualBase, "dive-launcher.exe")
	}
	return actualBase == expectedBase || actualBase == "dive-launcher"
}
