package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func sanitizeDictationText(raw string) (string, bool) {
	clean := strings.ToValidUTF8(raw, "")
	var b strings.Builder
	b.Grow(len(clean))
	prevCR := false
	for _, r := range clean {
		if r == '\r' {
			b.WriteByte(' ')
			prevCR = true
			continue
		}
		if r == '\n' {
			if !prevCR {
				b.WriteByte(' ')
			}
			prevCR = false
			continue
		}
		prevCR = false
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if strings.TrimSpace(out) == "" {
		return "", false
	}
	return out, true
}

func checkDictationSafeWindow(win domain.WindowIdentity, topModal *domain.WindowIdentity) error {
	if isLockscreenWindow(win) {
		return fmt.Errorf("%w: active target is OS lockscreen", ErrDictationFallbackCard)
	}
	if win.IsSecureInput {
		return fmt.Errorf("%w: active target is using secure input", ErrDictationFallbackCard)
	}
	if win.SensitiveApp {
		return fmt.Errorf("%w: active target is a sensitive app", ErrDictationFallbackCard)
	}
	if topModal != nil && topModal.IsModal {
		return fmt.Errorf("%w: modal window is occluding target", ErrDictationFallbackCard)
	}
	if cls := privacy.DefaultPolicy().ClassifyWindow(win); cls.HardFloor || cls.Category == privacy.CategoryTerminal {
		return fmt.Errorf("%w: active window blocked by non-downgradable privacy policy (%s)", ErrDictationFallbackCard, cls.ReasonCode)
	}
	winID := strings.TrimSpace(win.WindowID)
	appID := strings.TrimSpace(win.AppID)
	if winID == "" ||
		isDesktopPseudoWindow(win) ||
		isWaylandDesktopIdentity(win) ||
		strings.EqualFold(winID, "wayland-desktop") ||
		strings.EqualFold(appID, "wayland-compositor") ||
		win.PID <= 0 ||
		win.ProcessStartUnixNano <= 0 {
		return fmt.Errorf("%w: target window identity is unknown or unsupported for direct dictation insert", ErrDictationFallbackCard)
	}
	if win.Integrity == domain.IntegrityUnknown || win.Integrity >= domain.IntegrityHigh {
		return fmt.Errorf("%w: target window has unknown or elevated integrity", ErrDictationFallbackCard)
	}
	return nil
}

func computeElementNeighborFingerprint(target observe.UIElement, all []observe.UIElement) string {
	neighbors := make([]string, 0, len(all))
	for _, el := range all {
		if el.ID != "" && el.ID == target.ID {
			continue
		}
		if el.ID == "" && el.Role == target.Role && el.Name == target.Name && el.Bounds == target.Bounds && el.ParentTitle == target.ParentTitle {
			continue
		}
		if target.ParentTitle != "" && el.ParentTitle != target.ParentTitle {
			continue
		}
		neighbors = append(neighbors, strings.TrimSpace(el.Role)+"|"+strings.TrimSpace(el.Name))
	}
	sort.Strings(neighbors)
	sum := sha256.Sum256([]byte(strings.Join(neighbors, "\n")))
	return hex.EncodeToString(sum[:])
}

func neighborFingerprintMatches(el observe.UIElement, all []observe.UIElement, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	if el.ParentTitle != "" && strings.TrimSpace(el.ParentTitle) == want {
		return true
	}
	if el.ID != "" && strings.TrimSpace(el.ID) == want {
		return true
	}
	return strings.EqualFold(computeElementNeighborFingerprint(el, all), want)
}

func (b *SafetyBroker) verifyAXTargetIdentity(ctx context.Context, proposal domain.ActionProposal, targetWin domain.WindowIdentity) error {
	wantRole := strings.TrimSpace(proposal.TargetRole)
	wantName := strings.TrimSpace(proposal.TargetName)
	wantFP := strings.TrimSpace(proposal.NeighborFingerprint)
	if wantRole == "" && wantName == "" && wantFP == "" {
		return nil
	}
	if targetWin.PID <= 0 {
		return fmt.Errorf("%w: cannot verify AX target identity without valid PID", ErrTargetVerification)
	}
	axCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var (
		snap observe.AXSnapshot
		err  error
	)
	if b.axSnapshotFn != nil {
		snap, err = b.axSnapshotFn(axCtx, targetWin.PID)
		if err != nil {
			return fmt.Errorf("%w: AX identity snapshot failed: %v", ErrTargetVerification, err)
		}
	} else {
		snap, err = observe.SnapshotUIElements(axCtx, b.axRunner, targetWin.PID)
		if err != nil {
			if errors.Is(err, observe.ErrAXUnsupported) {
				return nil
			}
			return fmt.Errorf("%w: AX identity snapshot failed: %v", ErrTargetVerification, err)
		}
		if len(snap.Elements) == 0 {
			return fmt.Errorf("%w: AX identity snapshot returned no elements", ErrTargetVerification)
		}
	}
	matches := make([]observe.UIElement, 0, 2)
	for _, el := range snap.Elements {
		if wantRole != "" && !strings.EqualFold(strings.TrimSpace(el.Role), wantRole) {
			continue
		}
		if wantName != "" && !strings.EqualFold(strings.TrimSpace(el.Name), wantName) {
			continue
		}
		matches = append(matches, el)
	}
	if len(matches) == 0 {
		return fmt.Errorf("%w: target AX element not found", ErrTargetVerification)
	}
	if len(matches) > 1 {
		return fmt.Errorf("%w: ambiguous target AX elements (multiple identical Role/Name)", ErrTargetVerification)
	}
	if wantFP != "" && !neighborFingerprintMatches(matches[0], snap.Elements, wantFP) {
		return fmt.Errorf("%w: target AX neighbor fingerprint mismatch", ErrTargetVerification)
	}
	return nil
}

// UndoLastAction pops and executes the top LIFO ActionJournal entry if and only if it belongs
// to the current epoch, is deterministically reversible, passes fail-closed broker health checks,
// and (for window-pinned inverses) the active foreground window still matches the original target.
// The inverse action is NOT pushed back onto the journal.
func (b *SafetyBroker) UndoLastAction(ctx context.Context) ipc.UndoActionResponse {
	if b == nil || b.journal == nil || b.executor == nil || b.verifier == nil {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker undo dependencies unavailable"}
	}
	if b.draining.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}
	if err := ctx.Err(); err != nil {
		return ipc.UndoActionResponse{Status: "failed", Detail: "undo context cancelled"}
	}
	// If a short-lived writer subprocess just closed its IPC socket, wait briefly (<=250ms)
	// for onPrincipalDisconnectInternal (RevokeMCPControlChange) to finish releasing dispatchMu
	// and clearing b.stopping so immediate post-exit Undo never races socket-EOF teardown.
	if b.isWriteOwnerDisconnecting() {
		deadline := time.Now().Add(250 * time.Millisecond)
		for (b.isWriteOwnerDisconnecting() || b.stopping.Load()) && time.Now().Before(deadline) {
			if err := ctx.Err(); err != nil {
				return ipc.UndoActionResponse{Status: "failed", Detail: "undo context cancelled"}
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}
	if !b.dispatchMu.TryLock() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "another desktop action is currently executing"}
	}
	defer b.dispatchMu.Unlock()

	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}

	activeEpoch := b.CurrentEpoch()
	entry, err := b.journal.PeekUndo(activeEpoch)
	if err != nil {
		switch {
		case errors.Is(err, ErrJournalEmpty):
			return ipc.UndoActionResponse{Status: "empty"}
		case errors.Is(err, ErrUndoIrreversible):
			return ipc.UndoActionResponse{Status: "irreversible", Detail: "last action cannot be undone automatically"}
		case errors.Is(err, ErrUndoEpochMismatch):
			return ipc.UndoActionResponse{Status: "epoch_mismatch"}
		default:
			return ipc.UndoActionResponse{Status: "failed", Detail: sanitizeActionReason(err.Error())}
		}
	}
	if entry.InverseAction == nil {
		return ipc.UndoActionResponse{
			Status:     "irreversible",
			UndoneKind: string(entry.Kind),
			Detail:     "last action cannot be undone automatically",
		}
	}

	inv := *entry.InverseAction
	inv.Keys = slices.Clone(inv.Keys)
	if lockErr := isWindowLockAllowedAction(b.WindowLock(), inv); lockErr != nil {
		return ipc.UndoActionResponse{
			Status:     "irreversible",
			UndoneKind: string(entry.Kind),
			Detail:     sanitizeActionReason(lockErr.Error()),
		}
	}

	var obsWin domain.WindowIdentity
	var obsLayout domain.CompositionLayout
	var hasWin bool
	if strings.TrimSpace(inv.TargetWindowID) != "" {
		probe := domain.ActionProposal{
			SessionID:     b.sessionID,
			Epoch:         entry.Epoch,
			ObservationID: fmt.Sprintf("undo-probe-%d", b.nowFn().UnixNano()),
			Action:        inv,
		}
		obs, vErr := b.verifier(ctx, probe)
		if vErr != nil {
			return ipc.UndoActionResponse{
				Status:     "failed",
				UndoneKind: string(entry.Kind),
				Detail:     "failed to verify active window before undo",
			}
		}
		if obs.ActiveWindow.WindowID != inv.TargetWindowID ||
			(entry.DictationSafeInsert && (inv.TargetPID <= 0 || obs.ActiveWindow.PID != inv.TargetPID)) ||
			(!entry.DictationSafeInsert && inv.TargetPID > 0 && obs.ActiveWindow.PID > 0 && obs.ActiveWindow.PID != inv.TargetPID) {
			return ipc.UndoActionResponse{
				Status:     "irreversible",
				UndoneKind: string(entry.Kind),
				Detail:     "active window changed since last action",
			}
		}
		if entry.DictationSafeInsert {
			if err := checkDictationSafeWindow(obs.ActiveWindow, obs.TopModalWindow); err != nil {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     sanitizeActionReason(err.Error()),
				}
			}
			if entry.TargetRevision == 0 || obs.TargetRevision != entry.TargetRevision {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     "target revision changed since dictation insert; refusing automatic undo",
				}
			}
		} else {
			if isLockscreenWindow(obs.ActiveWindow) {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     "active target is OS lockscreen",
				}
			}
			if b.ApprovalTier() != ApprovalTierFullAuto &&
				(obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp || privacy.DefaultPolicy().ClassifyWindow(obs.ActiveWindow).HardFloor) {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     "active window is sensitive; refusing automatic undo",
				}
			}
		}
		if lock := b.WindowLock(); lock.Enabled {
			if lockErr := isWindowLockTargetAllowed(lock, inv, obs); lockErr != nil {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     sanitizeActionReason(lockErr.Error()),
				}
			}
		}
		if inv.Kind == domain.ActionScroll && inv.CoordinateLess &&
			inv.TargetPoint.X == 0 && inv.TargetPoint.Y == 0 && obs.ActiveWindow.Bounds.Valid() {
			if b.waylandDesktopPseudoAllowed() && isWaylandDesktopPseudoWindow(obs.ActiveWindow) {
				pt, ok := resolveWaylandDesktopScrollCenter(obs.ActiveWindow.Bounds, inv.DisplayID, obs.Layout.Tiles, b.physicalCoords)
				if !ok {
					return ipc.UndoActionResponse{
						Status:     "irreversible",
						UndoneKind: string(entry.Kind),
						Detail:     "coordinate-less scroll requires valid Wayland desktop display bounds",
					}
				}
				inv.TargetPoint = pt
			} else {
				inv.TargetPoint = domain.Point{
					X: obs.ActiveWindow.Bounds.X + obs.ActiveWindow.Bounds.Width/2,
					Y: obs.ActiveWindow.Bounds.Y + obs.ActiveWindow.Bounds.Height/2,
				}
			}
			inv.CoordinateLess = false
		}
		obsWin = obs.ActiveWindow
		obsLayout = obs.Layout
		hasWin = true
	}

	execCtx, cancel := context.WithCancel(ctx)
	b.cancelMu.Lock()
	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() || !b.epochs.IsValid(entry.Epoch) {
		b.cancelMu.Unlock()
		cancel()
		if b.ledgerDegraded.Load() {
			return ipc.UndoActionResponse{Status: "failed", Detail: ErrLedgerDegraded.Error()}
		}
		if b.readOnlyLocked.Load() {
			return ipc.UndoActionResponse{Status: "failed", Detail: "broker is locked in read-only mode"}
		}
		return ipc.UndoActionResponse{Status: "epoch_mismatch"}
	}
	b.inflightCancel = cancel
	b.inflightActionID = "undo-" + entry.ActionID
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()

	outcome, execErr := b.executor.Execute(execCtx, inv)
	b.clearInflightCancel()
	cancel()

	if execErr != nil || (outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted) {
		// Definite pre-dispatch rejection/cancellation preserves the entry for user retry;
		// uncertain/partial execution marks the top entry irreversible so LIFO never skips it.
		definiteNoSideEffect := (outcome == domain.OutcomeNotStarted || outcome == domain.OutcomeRejected)
		if !definiteNoSideEffect {
			b.journal.MarkTopIrreversible(entry.Epoch, entry.ActionID)
		}
		detail := "undo execution failed"
		if execErr != nil {
			detail = sanitizeActionReason(execErr.Error())
		}
		return ipc.UndoActionResponse{
			Status:        "failed",
			UndoneKind:    string(entry.Kind),
			UndoneSummary: sanitizeActionReason(entry.Summary),
			Detail:        detail,
		}
	}
	_, _ = b.journal.PopUndoIfMatch(entry.Epoch, entry.ActionID)

	b.mu.Lock()
	if b.epochs.IsValid(entry.Epoch) {
		var winPtr *domain.WindowIdentity
		if hasWin {
			w := obsWin
			winPtr = &w
		}
		b.recordActionVisualLocked("completed", entry.Epoch, domain.ActionProposal{Action: inv}, winPtr, obsLayout, "Undo")
	}
	b.mu.Unlock()

	return ipc.UndoActionResponse{
		Status:        "undone",
		UndoneKind:    string(entry.Kind),
		UndoneSummary: sanitizeActionReason(entry.Summary),
	}
}

// InvalidateJournalAction marks a journal entry irreversible when post-verification determines
// that an executed action (such as a boundary scroll) produced zero actual displacement.
func (b *SafetyBroker) InvalidateJournalAction(actionID string) {
	if b == nil || b.journal == nil {
		return
	}
	b.journal.InvalidateAction(actionID)
}

// BeginHumanYield cooperatively pauses active input in coexist mode without blocking on dispatchMu,
// revoking the execution epoch, or clearing pending approval challenges.
func (b *SafetyBroker) BeginHumanYield(detail string) time.Duration {
	_ = detail
	curEp := b.epochs.Current()
	b.yieldEpoch.Store(curEp)
	b.yieldDispatchSeq.Store(b.dispatchSeq.Load())

	b.cancelMu.Lock()
	b.quiet.RecordYield(DefaultHumanYieldQuietPeriod)
	cancel := b.inflightCancel
	b.inflightCancel = nil
	b.inflightActionID = ""
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()

	if cancel != nil {
		cancel()
	}

	b.mu.Lock()
	if b.lastActionVisual == nil || b.lastActionVisual.Phase != "takeover" || b.lastActionVisual.Epoch < curEp {
		b.recordActionVisualLocked("yielding", curEp, domain.ActionProposal{}, nil, domain.CompositionLayout{}, "Yielding")
	}
	b.mu.Unlock()
	return DefaultHumanYieldQuietPeriod
}

// ReleaseYieldedInputs acquires dispatchMu and releases app-owned InputLedger holds after a yield.
// Skips promptly when stopping, draining, or when epoch/dispatch generation has moved past the yield.
func (b *SafetyBroker) ReleaseYieldedInputs() {
	if b.stopping.Load() || b.draining.Load() {
		return
	}
	b.dispatchMu.Lock()
	if b.stopping.Load() || b.draining.Load() ||
		b.epochs.Current() != b.yieldEpoch.Load() ||
		b.dispatchSeq.Load() != b.yieldDispatchSeq.Load() {
		b.dispatchMu.Unlock()
		return
	}
	cleanupErr := b.ledger.ReleaseOwned(b.epochs.Current(), b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	b.dispatchMu.Unlock()
}

// HandleHumanYield cooperatively pauses active input in coexist mode without revoking the
// execution epoch or clearing pending approval challenges.
func (b *SafetyBroker) HandleHumanYield(detail string) time.Duration {
	d := b.BeginHumanYield(detail)
	b.ReleaseYieldedInputs()
	return d
}

// HandleTakeover executes the measurable four-stage stop sequence (T0 -> T1 -> T2 -> T3):
//   - T0 -> T1: lock-free atomic stopping flag + epoch revocation + in-flight context cancel;
//   - T2: exclusive dispatchMu acquired (guaranteed no OS input can be submitted afterwards);
//   - T3: InputLedger releases ONLY app-owned inputs while holding dispatchMu.
func (b *SafetyBroker) HandleTakeover(reason domain.RevocationReason, detail string) StopTiming {
	t0 := b.nowFn()
	b.stopping.Store(true)
	ev := b.epochs.Revoke(reason, detail)
	canceledInflight := b.cancelInflight()
	t1 := b.nowFn()

	// Record human quiet period when physical takeover or Esc interrupt occurs.
	if reason == domain.RevokeHumanTakeover || reason == domain.RevokeEscPause || reason == domain.RevokeEscTerminate {
		b.quiet.RecordPointer()
		b.quiet.RecordKeyboard()
	}

	// Invalidate pending challenges, repeat-click history, session app approvals, and task user
	// intent on Esc pause/terminate or shutdown; clear window lock only on terminate/shutdown.
	b.mu.Lock()
	b.recentClicks = nil
	if reason == domain.RevokeEscPause || reason == domain.RevokeEscTerminate || reason == domain.RevokeAppShutdownUpdate {
		b.sessionAllowedApps = nil
		b.taskUserIntent = UserIntentFlags{}
	}
	if reason == domain.RevokeEscTerminate || reason == domain.RevokeAppShutdownUpdate {
		b.windowLock = LockedWindowScope{}
	}
	hadActiveWork := canceledInflight || len(b.challenges) > 0 || b.hasActiveActionLocked() ||
		(b.lastActionVisual != nil && (b.lastActionVisual.Phase == "executing" || b.lastActionVisual.Phase == "pending_approval"))
	if hadActiveWork {
		b.recordActionVisualLocked("takeover", ev.NewEpoch, domain.ActionProposal{}, nil, domain.CompositionLayout{}, "You took over")
	}
	clearedChallenges := len(b.challenges) > 0
	emptySeq := b.challengeSeq
	for id, ch := range b.challenges {
		b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, "broker takeover revoked")
		delete(b.challenges, id)
	}
	var autoRelCand autoLeaseReleaseCandidate
	if clearedChallenges {
		autoRelCand = b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
	}
	b.mu.Unlock()
	if b.journal != nil {
		if reason == domain.RevokeMCPControlChange && !canceledInflight && !clearedChallenges {
			b.journal.AdvanceEpochOnCleanLeaseRelease(ev.OldEpoch, ev.NewEpoch)
		} else {
			b.journal.ClearOnEpochChange(ev.NewEpoch)
		}
	}
	if clearedChallenges {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}

	// Acquire serial OS execution lock so cleanup NEVER interleaves with any OS dispatch.
	b.dispatchMu.Lock()
	t2 := b.nowFn()
	cleanupErr := b.ledger.ReleaseOwned(ev.NewEpoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	t3 := b.nowFn()
	b.stopping.Store(false)
	b.dispatchMu.Unlock()

	if autoRelCand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(autoRelCand.principalID, autoRelCand.instGen, autoRelCand.leaseGen)
	}

	d1 := t1.Sub(t0)
	d2 := t2.Sub(t0)
	d3 := t3.Sub(t0)

	tc := telemetry.TraceContext{
		SessionID: b.sessionID,
		Epoch:     ev.NewEpoch,
	}
	b.telemetry.RecordStage(tc, "t0_to_t1_ms", d1)
	b.telemetry.RecordStage(tc, "t0_to_t2_ms", d2)
	b.telemetry.RecordStage(tc, "t0_to_t3_ms", d3)

	return StopTiming{
		T0Observed: t0.UTC(),
		T1Revoked:  t1.UTC(),
		T2Stopped:  t2.UTC(),
		T3Cleaned:  t3.UTC(),
		T0ToT1:     d1,
		T0ToT2:     d2,
		T0ToT3:     d3,
		OldEpoch:   ev.OldEpoch,
		NewEpoch:   ev.NewEpoch,
		CleanupErr: cleanupErr,
	}
}

// ProposeVerified is the authoritative IPC ingress entry point. It overwrites caller identity fields
// with the OS/HMAC-verified principal and verifies lease instance generation before proposing.
func (b *SafetyBroker) ProposeVerified(ctx context.Context, caller ipc.VerifiedPrincipal, proposal domain.ActionProposal) (domain.ActionResult, error) {
	if caller.PrincipalID == "" || !validWriterRole(caller.Role) || caller.InstanceGen == 0 {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	proposal.PrincipalID = caller.PrincipalID
	proposal.PrincipalRole = caller.Role
	return b.proposeInternal(ctx, proposal, caller.InstanceGen, true)
}

// Propose validates lease ownership, epoch validity, monitor health, quiet period,
// target state, and fail-closed risk policy. High-risk actions pause and deliver an
// immutable ApprovalPrompt solely to ApprovalSink (never leaking ChallengeNonce to callers).
func (b *SafetyBroker) Propose(ctx context.Context, proposal domain.ActionProposal) (domain.ActionResult, error) {
	return b.proposeInternal(ctx, proposal, 0, false)
}

func (b *SafetyBroker) proposeInternal(ctx context.Context, rawProposal domain.ActionProposal, callerInstGen uint64, checkInstGen bool) (domain.ActionResult, error) {
	// Deep-clone on entry so caller mutations can NEVER alter validated/pending actions.
	proposal := cloneProposal(rawProposal)

	// Guard raw key payload bounds BEFORE canonicalizing "+"-joined combos at the trusted broker boundary (Codex P1-9).
	if len(proposal.Action.Keys) > maxActionKeys {
		err := fmt.Errorf("%w: too many keys (%d)", ErrUnsupportedAction, len(proposal.Action.Keys))
		return b.rejected(proposal, err.Error()), err
	}
	for _, rawKey := range proposal.Action.Keys {
		if len(rawKey) > maxInputTokenLen {
			err := fmt.Errorf("%w: oversized key token", ErrUnsupportedAction)
			return b.rejected(proposal, err.Error()), err
		}
	}
	// Capture desktop launcher allowlist verdict BEFORE CanonicalizeActionKeysStrict aliases
	// "super"/"meta" to "cmd" or deduplicates repeated modifiers like ["cmd","command","space"].
	rawDesktopAllowed := isDesktopAllowedAction(proposal.Action)
	if len(proposal.Action.Keys) > 0 {
		canonKeys, err := domain.CanonicalizeActionKeysStrict(proposal.Action.Keys, "")
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Keys = canonKeys
	}

	if proposal.Action.Kind != domain.ActionOpenURL && strings.TrimSpace(proposal.Action.App) != "" {
		err := fmt.Errorf("%w: app field is only valid for open_url", ErrUnsupportedAction)
		return b.rejected(proposal, err.Error()), err
	}
	if proposal.Action.DisableBrowserInheritance &&
		(proposal.Action.Kind != domain.ActionOpenURL || strings.TrimSpace(proposal.Action.App) != "") {
		err := fmt.Errorf("%w: disable_browser_inheritance is only valid for open_url with empty app", ErrUnsupportedAction)
		return b.rejected(proposal, err.Error()), err
	}
	if proposal.Action.Kind == domain.ActionOpenURL {
		cleanURL, err := domain.ValidateOpenURLTarget(proposal.Action.Text)
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Text = cleanURL
		if strings.TrimSpace(proposal.Action.App) != "" {
			cleanBrowser, err := domain.ValidateOpenURLBrowserTarget(proposal.Action.App, runtime.GOOS)
			if err != nil {
				wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
				return b.rejected(proposal, wrap.Error()), wrap
			}
			proposal.Action.App = cleanBrowser
		}
	} else if proposal.Action.Kind == domain.ActionOpenApp {
		cleanApp, _, err := domain.ValidateOpenAppTarget(proposal.Action.Text)
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Text = cleanApp
	}

	if err := validateActionSyntax(proposal.Action); err != nil {
		return b.rejected(proposal, err.Error()), err
	}
	if proposal.DictationSafeInsert {
		if proposal.Action.Kind != domain.ActionText {
			err := fmt.Errorf("%w: dictation_safe_insert only allows ActionText", ErrDictationFallbackCard)
			return b.rejectedWithError(proposal, err.Error(), err), err
		}
		sanitized, ok := sanitizeDictationText(proposal.Action.Text)
		if !ok {
			err := fmt.Errorf("%w: dictation text is empty after control-character sanitization", ErrDictationFallbackCard)
			return b.rejectedWithError(proposal, err.Error(), err), err
		}
		proposal.Action.Text = sanitized
	}
	serverRisk, serverIrrev, err := minimumRisk(proposal.Action)
	if err != nil {
		return b.rejected(proposal, err.Error()), err
	}
	baseRisk := serverRisk
	if proposal.Action.BaseRisk > baseRisk {
		baseRisk = proposal.Action.BaseRisk
	}
	if baseRisk > domain.RiskL3HighRisk {
		baseRisk = domain.RiskL3HighRisk
	}
	irreversible := serverIrrev || proposal.Action.Irreversible

	// Fast pre-flight checks before reserving ActionID or calling external Verifier/Decider.
	if err := b.checkGlobalGates(proposal); err != nil {
		return b.rejectedWithError(proposal, err.Error(), err), err
	}
	// Enforce single-window lock action restrictions across ALL safety modes (incl. full_auto & relaxed_safe).
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return b.rejectedWithError(proposal, err.Error(), err), err
	}
	// Pre-flight unified cross-agent App & Domain Access Policy check for open_app / open_url
	// across ALL safety modes (incl. relaxed_safe & full_auto) and ALL writer roles (RoleMCP & RoleRuntime).
	if proposal.Action.Kind == domain.ActionOpenApp || proposal.Action.Kind == domain.ActionOpenURL {
		if preVerdict := b.evaluateAccessPolicyForAction(proposal.Action, nil); preVerdict.Denied {
			return b.rejected(proposal, ErrAccessDeniedByPolicy.Error()), ErrAccessDeniedByPolicy
		}
	}
	if proposal.SessionID != b.sessionID {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	if proposal.PrincipalID == "" || !validWriterRole(proposal.PrincipalRole) {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	if strings.TrimSpace(proposal.ActionID) == "" {
		return b.rejected(proposal, ErrMissingActionID.Error()), ErrMissingActionID
	}

	// Atomically verify lease ownership, policy revision, and reserve ActionID under state lock.
	b.mu.Lock()
	if cand := b.pruneExpiredChallengesLocked(b.nowFn()); cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}

	if b.writeOwnerID == "" ||
		b.writeOwnerDisconnecting ||
		proposal.PrincipalID != b.writeOwnerID ||
		proposal.PrincipalRole != b.writeOwnerRole ||
		(checkInstGen && b.writeOwnerInstGen != callerInstGen) ||
		(!checkInstGen && b.writeOwnerInstGen != 0) {
		b.mu.Unlock()
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	policyRev := b.policyRevision.Load()
	if proposal.PolicyRevision != 0 && proposal.PolicyRevision != policyRev {
		cand := b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
		b.mu.Unlock()
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejectedWithError(proposal, ErrInvalidApproval.Error(), ErrInvalidApproval), ErrInvalidApproval
	}
	if _, exists := b.actions[proposal.ActionID]; exists {
		cand := b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
		b.mu.Unlock()
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejected(proposal, ErrDuplicateActionID.Error()), ErrDuplicateActionID
	}
	if b.retryGuard != nil {
		if err := b.retryGuard.CheckRetryAllowed(proposal.ActionID); err != nil {
			cand := b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
			b.mu.Unlock()
			if cand.needed {
				b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
			}
			return b.rejected(proposal, err.Error()), err
		}
	}
	if !b.ensureActionCapacityLocked() {
		cand := b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
		b.mu.Unlock()
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejected(proposal, ErrActionCapacity.Error()), ErrActionCapacity
	}
	leaseGen := b.leaseGen
	var recInstGen uint64
	if checkInstGen {
		recInstGen = callerInstGen
	}
	b.actions[proposal.ActionID] = actionRecord{
		state:                actionPending,
		outcome:              domain.OutcomeNotStarted,
		epoch:                proposal.Epoch,
		irreversible:         irreversible,
		principalID:          proposal.PrincipalID,
		principalRole:        proposal.PrincipalRole,
		principalInstanceGen: recInstGen,
		leaseGen:             leaseGen,
		recordedAt:           b.nowFn(),
	}
	b.mu.Unlock()

	failReserved := func(reason string, retErr error) (domain.ActionResult, error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, reason, code, retryMs)
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(proposal.PrincipalID, recInstGen, leaseGen)
		return b.rejectedWithCode(proposal, reason, code, retryMs), retErr
	}

	// Authoritative ObserveFirstGuard pre-check for RoleMCP (fast-fail before screen capture).
	requireObserveToken := proposal.PrincipalRole == domain.RoleMCP && proposal.Action.Kind != domain.ActionRelease
	if requireObserveToken {
		if err := b.observeTokens.Peek(proposal.ObservationID, proposal.PrincipalID, proposal.PrincipalRole, proposal.SessionID, proposal.Epoch); err != nil {
			return failReserved(err.Error(), err)
		}
	}

	// Perform live observation & risk evaluation WITHOUT holding b.mu or b.dispatchMu.
	obs, err := b.verifyTargetWithOpts(ctx, proposal, nil, false, false, &rawDesktopAllowed)
	if err != nil {
		return failReserved(err.Error(), err)
	}
	if requireObserveToken {
		if err := b.observeTokens.ConsumeWithWindow(proposal.ObservationID, proposal.PrincipalID, proposal.PrincipalRole, proposal.SessionID, proposal.Epoch, obs.DisplayRevision, obs.TargetRevision, obs.ActiveWindow, proposal.Action.Kind); err != nil {
			return failReserved(err.Error(), err)
		}
	}
	// Stamp broker-authoritative verified target PID BEFORE mintChallenge so the approval digest
	// and OS executor share the exact verified process identity (v0.5.1 Batch 1.2 & Batch 3.2).
	targetWin := resolvedTargetWindow(proposal, obs)
	proposal.Action.TargetPID = targetWin.PID

	// Zero-TOCTOU foreground browser inheritance (1 A): when open_url omits App, inheritance is
	// not explicitly disabled, and single-window lock is inactive, inherit the broker-verified
	// foreground browser BEFORE floor classification and approval digest minting so both the
	// approval UI and executor bind the exact same browser.
	inheritedForegroundBrowser := false
	if proposal.Action.Kind == domain.ActionOpenURL &&
		strings.TrimSpace(proposal.Action.App) == "" &&
		!proposal.Action.DisableBrowserInheritance {
		if !b.WindowLock().Enabled {
			if fgBrowser, ok := domain.CanonicalBrowserForWindow(targetWin, runtime.GOOS); ok {
				proposal.Action.App = fgBrowser
				inheritedForegroundBrowser = true
			}
		}
	}

	// Semantic anti-replay: reject blind full-string retries after an interrupted ActionText until a
	// newer TargetRevision or fresh post-interruption observation arrives.
	if proposal.Action.Kind == domain.ActionText && b.retryGuard != nil {
		if err := b.retryGuard.CheckTextRetryAllowed(targetWin.WindowID, proposal.Action.Text, proposal.Epoch, obs.TargetRevision, obs.ObservationID, obs.CapturedAt); err != nil {
			return failReserved(err.Error(), err)
		}
	}

	// Resolve explicit coordinate-less ActionScroll ONCE into a concrete verified TargetPoint
	// before approval summary, approval digest, patch verification, and OS execution (Codex P0-2).
	if proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
		if b.waylandDesktopPseudoAllowed() && isWaylandDesktopPseudoWindow(targetWin) {
			pt, ok := resolveWaylandDesktopScrollCenter(targetWin.Bounds, proposal.Action.DisplayID, obs.Layout.Tiles, b.physicalCoords)
			if !ok {
				return failReserved("coordinate-less scroll requires valid Wayland desktop display bounds", ErrTargetVerification)
			}
			proposal.Action.TargetPoint = pt
			proposal.Action.CoordinateLess = false
		} else {
			if !targetWin.Bounds.Valid() {
				return failReserved("coordinate-less scroll requires valid active window bounds", ErrTargetVerification)
			}
			proposal.Action.TargetPoint = domain.Point{
				X: targetWin.Bounds.X + targetWin.Bounds.Width/2,
				Y: targetWin.Bounds.Y + targetWin.Bounds.Height/2,
			}
			proposal.Action.CoordinateLess = false
		}
	}

	riskEval := decision.EvaluateRiskFailClosed(
		ctx,
		b.decider,
		&obs,
		baseRisk,
		decision.Question{
			Name:         "risk",
			Kind:         decision.KindPredicate,
			Instructions: "Does this desktop action involve sensitive credentials, payment, deletion, or unexpected UI state?",
		},
		0.70,
		0.60,
	)

	// Conservative policy: irreversible L3 actions are handed back to the human user directly.
	if b.conservativeMode.Load() && irreversible && riskEval.EffectiveRisk >= domain.RiskL3HighRisk {
		return failReserved(ErrHumanManualRequired.Error(), ErrHumanManualRequired)
	}

	// Capture owned deep-copied baseline RGBA patch at proposal time for pointer actions (Pi Shard 1 P1-1 & P2-1).
	// Uses explicit PatchSampler when provided, or decodes obs.EncodedJPEG from the single authoritative
	// verifier observation so production dive-broker runs true single-capture identity + patch drift verification!
	var beforeFrame *image.RGBA
	if isPointerPatchAction(proposal.Action.Kind) {
		if b.patchSampler != nil {
			frame, pErr := b.patchSampler(ctx, proposal)
			if pErr != nil || frame == nil {
				if pErr == nil {
					pErr = fmt.Errorf("%w: baseline patch frame unavailable", ErrTargetVerification)
				}
				return failReserved(pErr.Error(), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			beforeFrame = cloneRGBA(frame)
		} else if len(obs.EncodedJPEG) > 0 {
			beforeFrame = decodePatchJPEG(obs.EncodedJPEG)
		}
	}

	// Authoritative unified cross-agent App & Domain Access Policy check across ALL safety modes
	// (Deny ALWAYS wins over Allow, AllowSession, RelaxedSafe, and FullAuto; Allow NEVER bypasses L3 floors).
	accessVerdict := b.evaluateAccessPolicyForAction(proposal.Action, &targetWin)
	if accessVerdict.Denied {
		return failReserved(ErrAccessDeniedByPolicy.Error(), ErrAccessDeniedByPolicy)
	}

	// Phase 3 (v0.3.2): Deterministic 8-language/foreground/web-taint hard-floor enforcement (non-bypassable).
	if b.webTaint != nil {
		b.webTaint.ObserveWindow(obs.ActiveWindow)
	}
	tier := ApprovalTierStandard
	if b.approvalPolicy != nil {
		tier = b.approvalPolicy.Tier()
	}
	webTainted := b.webTaint != nil && b.webTaint.IsTainted()
	var verifiedTarget VerifiedTarget
	if proposal.DictationSafeInsert {
		var hasFocused bool
		var axErr error
		verifiedTarget, hasFocused, axErr = b.inspectVerifiedTargetStrict(ctx, proposal.Action, targetWin)
		if axErr != nil {
			err := fmt.Errorf("%w: focused target control could not be verified: %v", ErrDictationFallbackCard, axErr)
			return failReserved(err.Error(), err)
		}
		if !hasFocused {
			err := fmt.Errorf("%w: no confirmed focused target control", ErrDictationFallbackCard)
			return failReserved(err.Error(), err)
		}
		if verifiedTarget.TargetControlSensitive {
			err := fmt.Errorf("%w: focused target control is sensitive or password field", ErrDictationFallbackCard)
			return failReserved(err.Error(), err)
		}
	} else if tier != ApprovalTierFullAuto {
		verifiedTarget = b.inspectVerifiedTarget(ctx, proposal.Action, targetWin)
	}
	var userIntent UserIntentFlags
	if proposal.PrincipalRole != domain.RoleMCP {
		b.mu.Lock()
		userIntent = b.taskUserIntent
		b.mu.Unlock()
	}
	floorVerdict := EvaluateActionFloorWithIntent(proposal.Action, targetWin, webTainted, tier, userIntent)
	labelPayOrSensitive := false
	if tier != ApprovalTierFullAuto {
		if proposal.Action.Kind == domain.ActionText && verifiedTarget.TargetControlSensitive {
			floorVerdict = ActionFloorVerdict{
				HardFloor:       true,
				NeedsHand:       true,
				FloorCategory:   "password_field",
				EffectiveRisk:   domain.RiskL3HighRisk,
				RequireApproval: true,
				Reason:          "typing into password or sensitive input field requires physical approval",
			}
		} else if (proposal.Action.Kind == domain.ActionClick ||
			proposal.Action.Kind == domain.ActionDoubleClick ||
			proposal.Action.Kind == domain.ActionRightClick ||
			isKeyboardActivationAction(proposal.Action)) && verifiedTarget.UnderCursorLabel != "" {
			labelVerdict := ClassifyTargetLabelFloor(proposal.Action, verifiedTarget.UnderCursorLabel, targetWin, tier, webTainted)
			if labelVerdict.HardFloor {
				isLabelPayOrSens := labelVerdict.FloorCategory == "pay" ||
					labelVerdict.FloorCategory == "payment" ||
					labelVerdict.FloorCategory == "password_field" ||
					labelVerdict.FloorCategory == "credential" ||
					labelVerdict.FloorCategory == "admin"
				if isLabelPayOrSens {
					labelPayOrSensitive = true
				}
				if !floorVerdict.HardFloor || isLabelPayOrSens || labelVerdict.EffectiveRisk > floorVerdict.EffectiveRisk {
					floorVerdict = labelVerdict
				}
			}
		}
	}
	isSessionAllowedCategory := false
	switch floorVerdict.FloorCategory {
	case "", "unnamed_click", "chat_send", "send", "delete", "app_switcher":
		isSessionAllowedCategory = true
	}
	if floorVerdict.RequireApproval &&
		!webTainted &&
		!irreversible &&
		baseRisk < domain.RiskL3HighRisk &&
		!privacy.DefaultPolicy().ClassifyWindow(obs.ActiveWindow).Matched &&
		!privacy.DefaultPolicy().ClassifyWindow(targetWin).Matched &&
		!verifiedTarget.TargetControlSensitive &&
		!labelPayOrSensitive &&
		!actionHasPayOrCurrency(proposal.Action, tier) &&
		isSessionAllowedCategory &&
		b.isSessionAllowedApp(targetWin.AppID) {
		floorVerdict.HardFloor = false
		floorVerdict.RequireApproval = false
		floorVerdict.NeedsHand = false
		if floorVerdict.EffectiveRisk >= domain.RiskL3HighRisk && baseRisk < domain.RiskL3HighRisk {
			floorVerdict.EffectiveRisk = domain.RiskL2Interactive
		}
		floorVerdict.Reason = "session_allowed_app"
	}
	if floorVerdict.EffectiveRisk > riskEval.EffectiveRisk {
		riskEval.EffectiveRisk = floorVerdict.EffectiveRisk
		riskEval.Reason = floorVerdict.Reason
	}

	skipConservativeL2 := accessVerdict.Allowed && !accessVerdict.UnverifiedBrowserOrigin && !floorVerdict.HardFloor && tier != ApprovalTierStrict
	if skipConservativeL2 && (!webTainted || proposal.Action.Kind == domain.ActionOpenURL) {
		floorVerdict.RequireApproval = false
	}
	if accessVerdict.UnverifiedBrowserOrigin && !floorVerdict.HardFloor {
		riskEval.Reason = "browser origin unverified while domain deny rules are active"
	}
	deciderEscalatedL3 := riskEval.EffectiveRisk >= domain.RiskL3HighRisk && riskEval.EffectiveRisk > baseRisk
	sessionAllowedBypass := floorVerdict.Reason == "session_allowed_app" &&
		!deciderEscalatedL3 &&
		baseRisk < domain.RiskL3HighRisk
	// For high-risk shell ActionOpenApp, minimumRisk itself lifts serverRisk to L3 solely for the
	// shell prompt floor; compare against the non-shell broker-authoritative baseRisk so explicit
	// AllowTerminal intent can still relax open_app("Terminal") without permitting client L3 hints.
	nonShellBaseRisk := baseRisk
	if proposal.Action.Kind == domain.ActionOpenApp && floorVerdict.Reason == "relaxed_safe_explicit_user_intent_terminal" && !irreversible {
		if _, highRiskShell, appErr := domain.ValidateOpenAppTarget(proposal.Action.Text); appErr == nil && highRiskShell {
			nonShellBaseRisk = domain.RiskL1LowImpact
			if proposal.Action.BaseRisk > nonShellBaseRisk {
				nonShellBaseRisk = proposal.Action.BaseRisk
			}
		}
	}
	openAppIntentBypass := floorVerdict.Reason == "relaxed_safe_explicit_user_intent_terminal" &&
		proposal.Action.Kind == domain.ActionOpenApp &&
		!irreversible &&
		nonShellBaseRisk < domain.RiskL3HighRisk &&
		riskEval.EffectiveRisk == baseRisk
	needsApproval := accessVerdict.UnverifiedBrowserOrigin || floorVerdict.HardFloor || floorVerdict.RequireApproval ||
		(tier != ApprovalTierFullAuto && !sessionAllowedBypass && !openAppIntentBypass && (riskEval.EffectiveRisk >= domain.RiskL3HighRisk ||
			(b.conservativeMode.Load() && !skipConservativeL2 && riskEval.EffectiveRisk >= domain.RiskL2Interactive)))

	if needsApproval {
		if b.approvalSink == nil {
			return failReserved(ErrApprovalSinkMissing.Error(), ErrApprovalSinkMissing)
		}
		if err := b.checkGlobalGates(proposal); err != nil {
			return failReserved(err.Error(), err)
		}

		target := approvalTarget{
			Window:                     targetWin,
			DisplayRevision:            obs.DisplayRevision,
			TargetRevision:             obs.TargetRevision,
			RegionDigest:               obs.TargetRegionDigest,
			BeforeFrame:                beforeFrame,
			Layout:                     cloneLayout(obs.Layout),
			DesktopActionAllowed:       &rawDesktopAllowed,
			InheritedForegroundBrowser: inheritedForegroundBrowser,
			TargetControlSensitive:     verifiedTarget.TargetControlSensitive,
		}
		prompt, err := b.mintChallenge(proposal, target, obs.Layout, policyRev, leaseGen, riskEval.EffectiveRisk, floorVerdict.NeedsHand, irreversible)
		if err != nil {
			return failReserved(err.Error(), err)
		}
		// Deliver full challenge (including ChallengeNonce) ONLY to the isolated approval sink.
		b.approvalSink(prompt)

		// Proposer receives ChallengeID only — NEVER ChallengeNonce or mutable challenge pointers.
		return domain.ActionResult{
			ActionID:         proposal.ActionID,
			Epoch:            proposal.Epoch,
			Outcome:          domain.OutcomeNotStarted,
			ApprovalRequired: true,
			ChallengeID:      prompt.ChallengeID,
			Reason:           riskEval.Reason,
		}, nil
	}

	directTarget := approvalTarget{
		Window:                     targetWin,
		DisplayRevision:            obs.DisplayRevision,
		TargetRevision:             obs.TargetRevision,
		RegionDigest:               obs.TargetRegionDigest,
		BeforeFrame:                beforeFrame,
		Layout:                     cloneLayout(obs.Layout),
		DesktopActionAllowed:       &rawDesktopAllowed,
		InheritedForegroundBrowser: inheritedForegroundBrowser,
		TargetControlSensitive:     verifiedTarget.TargetControlSensitive,
	}
	res, err := b.dispatch(ctx, proposal, &directTarget, policyRev, leaseGen, irreversible, false, false, time.Time{})
	var esc *repeatClickEscalationError
	if errors.As(err, &esc) {
		return b.escalateRepeatClickChallenge(ctx, proposal, esc.obs, beforeFrame, policyRev, leaseGen, irreversible, failReserved)
	}
	b.ReleaseAutoScopedLeaseIfIdle(proposal.PrincipalID, recInstGen, leaseGen)
	return res, err
}

func (b *SafetyBroker) checkGlobalGates(proposal domain.ActionProposal) error {
	if b.draining.Load() {
		return ErrBrokerDraining
	}
	if b.ledgerDegraded.Load() && proposal.Action.Kind != domain.ActionRelease {
		return ErrLedgerDegraded
	}
	if b.readOnlyLocked.Load() {
		return ErrNoWriteLease
	}
	if b.stopping.Load() {
		return ErrStaleEpoch
	}
	if !b.monitorHealthy.Load() {
		return ErrMonitorUnhealthy
	}
	if !b.epochs.IsValid(proposal.Epoch) {
		return ErrStaleEpoch
	}
	if !proposal.Deadline.IsZero() && !b.nowFn().Before(proposal.Deadline) {
		return ErrDeadlineExpired
	}
	if active, _ := b.quiet.Active(); active {
		return ErrQuietPeriodActive
	}
	return nil
}

func (b *SafetyBroker) verifyTarget(ctx context.Context, proposal domain.ActionProposal, expected *approvalTarget) (domain.ObservationSnapshot, error) {
	return b.verifyTargetWithOpts(ctx, proposal, expected, false, false, nil)
}

func (b *SafetyBroker) verifyTargetWithOpts(
	ctx context.Context,
	proposal domain.ActionProposal,
	expected *approvalTarget,
	fromApproval bool,
	deferPixelDigestToPatch bool,
	desktopAllowedOverride *bool,
) (domain.ObservationSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: %v", ErrTargetVerification, err)
	}
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return domain.ObservationSnapshot{}, err
	}
	obs, err := b.verifier(ctx, proposal)
	if err != nil {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: %v", ErrTargetVerification, err)
	}
	if obs.SessionID != b.sessionID || obs.Epoch != proposal.Epoch {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: observation session/epoch mismatch", ErrTargetVerification)
	}
	if strings.TrimSpace(obs.ObservationID) == "" {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: missing observation ID", ErrTargetVerification)
	}
	if obs.CapturedAt.IsZero() {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: missing observation capture timestamp", ErrTargetVerification)
	}
	age := b.nowFn().Sub(obs.CapturedAt)
	if age > b.maxObservationAge || age < -b.maxObservationAge {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: stale observation snapshot (%v)", ErrTargetVerification, age)
	}
	if obs.SelfPolluted {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: capture self-polluted by own overlay", ErrTargetVerification)
	}
	if proposal.DictationSafeInsert {
		if proposal.Action.Kind != domain.ActionText {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: dictation_safe_insert only allows ActionText", ErrDictationFallbackCard)
		}
		if err := checkDictationSafeWindow(obs.ActiveWindow, obs.TopModalWindow); err != nil {
			return domain.ObservationSnapshot{}, err
		}
	}
	fullAuto := b.ApprovalTier() == ApprovalTierFullAuto
	if isLockscreenWindow(obs.ActiveWindow) {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: active target is OS lockscreen", ErrTargetVerification)
	}
	if !fullAuto {
		if obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: active target is secure input or sensitive app", ErrTargetVerification)
		}
		if obs.TopModalWindow != nil && obs.TopModalWindow.IsModal {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: unexpected modal window occluding target", ErrTargetVerification)
		}
	}
	if proposal.Action.Kind == domain.ActionFocusWindow {
		// Dedicated ActionFocusWindow verification branch (v0.5.1 Batch 3.2):
		// validates exact target WindowID + PID + ProcessStartUnixNano + non-sensitive + non-elevated
		// without requiring the target window to ALREADY be foreground.
		targetWin := resolvedTargetWindow(proposal, obs)
		if targetWin.WindowID == "" || targetWin.PID <= 0 || targetWin.ProcessStartUnixNano <= 0 {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: incomplete focus target window identity", ErrTargetVerification)
		}
		if isLockscreenWindow(targetWin) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target is OS lockscreen", ErrTargetVerification)
		}
		if !fullAuto && (targetWin.IsSecureInput || targetWin.SensitiveApp) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target is secure input or sensitive app", ErrTargetVerification)
		}
		if targetWin.Integrity == domain.IntegrityUnknown || targetWin.Integrity >= domain.IntegrityHigh {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: unknown or elevated UIPI focus target cannot be driven", ErrTargetVerification)
		}
		if targetWin.WindowID != proposal.Action.TargetWindowID {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window does not match requested target window", ErrTargetVerification)
		}
		if err := isWindowLockTargetAllowed(b.WindowLock(), proposal.Action, obs); err != nil {
			return domain.ObservationSnapshot{}, err
		}
		if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
		}
		if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
		}
		if expected != nil {
			if !expected.Window.SameInstance(targetWin) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window instance changed before dispatch", ErrTargetVerification)
			}
			if obs.DisplayRevision != expected.DisplayRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
			}
			if fromApproval {
				if obs.TargetRevision < expected.TargetRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if expected.Window.Bounds.Valid() && targetWin.Bounds != expected.Window.Bounds {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window bounds changed before dispatch", ErrTargetVerification)
				}
			} else if obs.TargetRevision != expected.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
			}
		}
		return obs, nil
	}
	isWaylandDesktop := false
	if obs.ActiveWindow.WindowID == "" || obs.ActiveWindow.PID <= 0 || obs.ActiveWindow.ProcessStartUnixNano <= 0 {
		if isDesktopPseudoWindow(obs.ActiveWindow) {
			// Explicit minimal-privilege rule for macOS Stage Manager / empty-desktop pseudo-target:
			// permit ONLY non-pointer desktop-launching actions when lockscreen, secure input,
			// sensitive app, occluding modal (even in full_auto), and single-window lock are all clear.
			if isLockscreenWindow(obs.ActiveWindow) ||
				obs.ActiveWindow.IsSecureInput ||
				obs.ActiveWindow.SensitiveApp ||
				obs.TopModalWindow != nil {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: desktop target blocked by security or modal state", ErrTargetVerification)
			}
			if b.WindowLock().Enabled {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window drifted outside locked scope", ErrWindowLockFocusDrifted)
			}
			desktopOK := isDesktopAllowedAction(proposal.Action)
			if desktopAllowedOverride != nil {
				desktopOK = *desktopAllowedOverride
			} else if expected != nil && expected.DesktopActionAllowed != nil {
				desktopOK = *expected.DesktopActionAllowed
			}
			if !desktopOK {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: action %q is not permitted on desktop target", ErrTargetVerification, proposal.Action.Kind)
			}
			if proposal.Action.TargetWindowID != "" && proposal.Action.TargetWindowID != "desktop" {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window does not match requested target window", ErrTargetVerification)
			}
			if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
			}
			if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
			}
			if d := strings.TrimSpace(proposal.Action.DisplayID); d != "" && len(obs.Layout.Tiles) > 0 {
				if err := obs.Layout.Validate(); err != nil {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: invalid composition layout: %v", ErrTargetVerification, err)
				}
				foundDisplay := false
				for _, tile := range obs.Layout.Tiles {
					if tile.DisplayID == d {
						foundDisplay = true
						break
					}
				}
				if !foundDisplay {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: display %q not in authorized layout", ErrTargetVerification, d)
				}
			}
			if expected != nil {
				if !isDesktopPseudoWindow(expected.Window) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
				}
				if obs.DisplayRevision != expected.DisplayRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if fromApproval {
					if obs.TargetRevision < expected.TargetRevision {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
					}
				} else if obs.TargetRevision != expected.TargetRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if !deferPixelDigestToPatch && obs.TargetRegionDigest != expected.RegionDigest {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
				}
			}
			return obs, nil
		}
		if b.waylandDesktopPseudoAllowed() && isWaylandDesktopIdentity(obs.ActiveWindow) {
			// Linux Wayland compositors do not expose active window PID/HWND metadata over standard
			// protocols, so observe reports a synthetic "wayland-desktop" pseudo-window with PID 0.
			// Keep secure-input, sensitive-app, integrity, bounds, occluding modal, and windowLock
			// fail-closed with explicit error messages.
			if obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp || obs.ActiveWindow.Integrity != domain.IntegrityMedium {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: sensitive or locked Wayland desktop state cannot be driven", ErrTargetVerification)
			}
			if !obs.ActiveWindow.Bounds.Valid() {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: Wayland desktop target has invalid bounds", ErrTargetVerification)
			}
			if obs.TopModalWindow != nil {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: desktop target blocked by security or modal state", ErrTargetVerification)
			}
			if b.WindowLock().Enabled {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window drifted outside locked scope", ErrWindowLockFocusDrifted)
			}
			isWaylandDesktop = true
		} else {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: incomplete active window identity", ErrTargetVerification)
		}
	}
	if obs.ActiveWindow.Integrity == domain.IntegrityUnknown || obs.ActiveWindow.Integrity >= domain.IntegrityHigh {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: unknown or elevated UIPI window cannot be driven", ErrTargetVerification)
	}
	if !isWaylandDesktop {
		if err := isWindowLockTargetAllowed(b.WindowLock(), proposal.Action, obs); err != nil {
			return domain.ObservationSnapshot{}, err
		}
	}
	if proposal.Action.TargetWindowID != "" && obs.ActiveWindow.WindowID != proposal.Action.TargetWindowID {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window does not match requested target window", ErrTargetVerification)
	}
	if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
	}
	if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
	}
	if d := strings.TrimSpace(proposal.Action.DisplayID); d != "" && len(obs.Layout.Tiles) > 0 {
		if err := obs.Layout.Validate(); err != nil {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: invalid composition layout: %v", ErrTargetVerification, err)
		}
		foundDisplay := false
		for _, tile := range obs.Layout.Tiles {
			if tile.DisplayID == d {
				foundDisplay = true
				if proposal.Action.TileRect.Valid() && tile.TileRect != proposal.Action.TileRect {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: action tile rect does not match layout", ErrTargetVerification)
				}
				if isDisplayBoundPointerAction(proposal.Action) && !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, b.physicalCoords) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside declared display %q bounds", ErrTargetVerification, d)
				}
				if proposal.Action.Kind == domain.ActionDrag {
					if !tile.ContainsDesktopPoint(proposal.Action.EndPoint, b.physicalCoords) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside declared display %q bounds", ErrTargetVerification, d)
					}
					for wi, wp := range proposal.Action.Waypoints {
						if !tile.ContainsDesktopPoint(wp, b.physicalCoords) {
							return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside declared display %q bounds", ErrTargetVerification, wi, d)
						}
					}
				}
				break
			}
		}
		if !foundDisplay {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: display %q not in authorized layout", ErrTargetVerification, d)
		}
	}
	// Bind pointer target coordinates strictly inside verified ActiveWindow bounds (when populated)
	// including ActionScroll so neither clicks nor scroll wheels can spill onto background windows (Pi P0-1 & P1-2).
	if obs.ActiveWindow.Bounds.Valid() {
		switch proposal.Action.Kind {
		case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag, domain.ActionScroll:
			if expected == nil && proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
				// Validated and resolved immediately in Propose to obs.ActiveWindow.Bounds center.
			} else if !obs.ActiveWindow.Bounds.Contains(proposal.Action.TargetPoint) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside verified active window bounds", ErrTargetVerification)
			} else if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, proposal.Action.TargetPoint, b.physicalCoords) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside active Wayland displays", ErrTargetVerification)
			}
			if proposal.Action.Kind == domain.ActionDrag {
				if !obs.ActiveWindow.Bounds.Contains(proposal.Action.EndPoint) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside verified active window bounds", ErrTargetVerification)
				}
				if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, proposal.Action.EndPoint, b.physicalCoords) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside active Wayland displays", ErrTargetVerification)
				}
				for wi, wp := range proposal.Action.Waypoints {
					if !obs.ActiveWindow.Bounds.Contains(wp) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside verified active window bounds", ErrTargetVerification, wi)
					}
					if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, wp, b.physicalCoords) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside active Wayland displays", ErrTargetVerification, wi)
					}
				}
			}
		}
	} else if expected == nil && proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: coordinate-less scroll requires valid active window bounds", ErrTargetVerification)
	}
	if expected != nil {
		if isWaylandDesktop {
			if !b.waylandDesktopPseudoAllowed() || !isWaylandDesktopPseudoWindow(expected.Window) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
			}
		} else if !expected.Window.SameInstance(obs.ActiveWindow) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
		}
		if obs.DisplayRevision != expected.DisplayRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
		if fromApproval {
			if obs.TargetRevision < expected.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
			}
			if expected.Window.Bounds.Valid() && obs.ActiveWindow.Bounds != expected.Window.Bounds {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window bounds changed before dispatch", ErrTargetVerification)
			}
		} else if obs.TargetRevision != expected.TargetRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
		if !deferPixelDigestToPatch && obs.TargetRegionDigest != expected.RegionDigest {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
	}
	if err := b.verifyAXTargetIdentity(ctx, proposal, resolvedTargetWindow(proposal, obs)); err != nil {
		return domain.ObservationSnapshot{}, err
	}
	if proposal.DictationSafeInsert && expected != nil {
		vt, hasFocused, axErr := b.inspectVerifiedTargetStrict(ctx, proposal.Action, resolvedTargetWindow(proposal, obs))
		if axErr != nil {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focused target control could not be verified: %v", ErrDictationFallbackCard, axErr)
		}
		if !hasFocused {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: no confirmed focused target control", ErrDictationFallbackCard)
		}
		if vt.TargetControlSensitive {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focused target control is sensitive or password field", ErrDictationFallbackCard)
		}
	}
	return obs, nil
}

func (b *SafetyBroker) dispatch(ctx context.Context, proposal domain.ActionProposal, expected *approvalTarget, policyRev, leaseGen uint64, irreversible bool, fromApproval bool, l3HumanApproved bool, approvedAt time.Time) (domain.ActionResult, error) {
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()
	b.dispatchSeq.Add(1)

	var visualTargetWin *domain.WindowIdentity
	var visualLayout domain.CompositionLayout
	if expected != nil {
		tw := expected.Window
		visualTargetWin = &tw
		visualLayout = expected.Layout
	}
	denyVisualIfPendingLocked := func(targetChanged bool) {
		if targetChanged {
			b.recordActionVisualDeniedWithBadgeLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout, postApprovalVerifyFailedBadge)
			return
		}
		if b.lastActionVisual != nil && b.lastActionVisual.Epoch == proposal.Epoch &&
			(b.lastActionVisual.Phase == "pending_approval" || b.lastActionVisual.Phase == "executing") {
			b.recordActionVisualDeniedLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout)
		}
	}
	denyVisualIfPending := func() {
		b.mu.Lock()
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
	}

	// Keep inflightCancel continuously owned from pre-dispatch verification all the way through
	// executor.Execute (zero unprotected gap for CancelAction; Pi Shard A P1-4, Codex Shard A P1-3).
	var activeVerifyCancel context.CancelFunc
	releaseVerifyCancel := func() {
		if activeVerifyCancel != nil {
			b.clearInflightCancel()
			activeVerifyCancel()
			activeVerifyCancel = nil
		}
	}
	failDispatch := func(reason string, retErr error) (domain.ActionResult, error) {
		releaseVerifyCancel()
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		targetChanged := fromApproval &&
			errors.Is(retErr, ErrTargetVerification) &&
			!errors.Is(retErr, context.Canceled) &&
			!errors.Is(retErr, context.DeadlineExceeded)
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, reason, code, retryMs)
		denyVisualIfPendingLocked(targetChanged)
		b.mu.Unlock()
		b.telemetry.Log(telemetry.TraceContext{SessionID: b.sessionID, Epoch: b.epochs.Current(), ActionID: proposal.ActionID}, "action_dispatch_rejected", map[string]string{
			"note": sanitizeActionReason(reason),
		})
		return b.rejectedWithCode(proposal, reason, code, retryMs), retErr
	}

	// Unified pre-dispatch checks inside serial OS execution boundary.
	if err := b.checkGlobalGates(proposal); err != nil {
		return failDispatch(err.Error(), err)
	}
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return failDispatch(err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return failDispatch("context cancelled", err)
	}
	if policyRev != b.policyRevision.Load() {
		return failDispatch("policy revision changed before dispatch", ErrInvalidApproval)
	}

	// v0.5.1 Batch 1.1: One-shot, non-renewable bounded focus recovery wait strictly AFTER isolated
	// approval dismissal so the OS has <=400ms to restore foreground focus to expected.Window without
	// ever weakening takeover/watcher.go or injecting any OS events during the wait.
	if fromApproval && expected != nil && b.postApprovalFocusWait > 0 && proposal.Action.Kind != domain.ActionRelease {
		if err := b.waitForPostApprovalFocus(ctx, proposal, expected, policyRev, leaseGen); err != nil {
			return failDispatch(fmt.Sprintf("post-approval focus recovery failed: %v", err), err)
		}
	}

	// Authoritative pre-dispatch target verification INSIDE dispatchMu right before OS submission
	// (closes Decision-latency & approval-to-dispatch TOCTOU windows — Pi P0-1, Codex P0-2, Codex P1-4).
	var verifiedObs domain.ObservationSnapshot
	var hasVerifiedObs bool
	if proposal.Action.Kind != domain.ActionRelease {
		usePatchVerify := expected != nil && expected.BeforeFrame != nil && isPointerPatchAction(proposal.Action.Kind)
		settleDelay := b.preDispatchSettleDelay
		if fromApproval && settleDelay > 0 && settleDelay < 90*time.Millisecond {
			settleDelay = 90 * time.Millisecond
		}
		// Check strict post-approval observation freshness: when fromApproval is true, obs MUST be
		// captured strictly at or after approvedAt (zero pre-approval cache reuse; Codex P1-4).
		verifyFresh := func(sctx context.Context) (domain.ObservationSnapshot, error) {
			obs, err := b.verifyTargetWithOpts(sctx, proposal, expected, fromApproval, usePatchVerify, nil)
			if err != nil {
				return domain.ObservationSnapshot{}, err
			}
			if fromApproval && !approvedAt.IsZero() && obs.CapturedAt.Before(approvedAt) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: post-approval observation predates approval acceptance", ErrTargetVerification)
			}
			// Guard inherited foreground browser against focus drift into a different browser
			// between proposal/approval and OS dispatch so URLs never leak to the wrong browser.
			if proposal.Action.Kind == domain.ActionOpenURL && expected != nil && expected.InheritedForegroundBrowser && strings.TrimSpace(proposal.Action.App) != "" {
				freshTarget := resolvedTargetWindow(proposal, obs)
				if freshBrowser, ok := domain.CanonicalBrowserForWindow(freshTarget, runtime.GOOS); ok && !domain.SameBrowserFamily(freshBrowser, proposal.Action.App) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target browser focus drifted before dispatch", ErrTargetVerification)
				}
			}
			// Authoritative repeatClickGuard inside dispatchMu right after obs validation.
			// Never wait for approval while holding dispatchMu; return escalation error to unlock first.
			if b.shouldEscalateRepeatClick(proposal, obs, l3HumanApproved) {
				return domain.ObservationSnapshot{}, &repeatClickEscalationError{obs: obs}
			}
			verifiedObs = obs
			hasVerifiedObs = true
			return obs, nil
		}

		// Register cancelable verification context on ALL write paths (pointer & non-pointer) so
		// HandleTakeover aborts settle or slow capture in <1ms and bounded by MaxPreDispatchSampleTimeout.
		// After isolated human approval, allow bounded multi-frame patch re-samples so compositor
		// window-close animations (e.g. KDE KWin / Mutter fade-out) clear without weakening TOCTOU checks.
		maxPatchAttempts := 1
		verifyBudget := MaxPreDispatchSampleTimeout + settleDelay
		if fromApproval && usePatchVerify {
			maxPatchAttempts = postApprovalPatchMaxAttempts
			verifyBudget = time.Duration(postApprovalPatchMaxAttempts) * (settleDelay + MaxPreDispatchSampleTimeout)
			if verifyBudget > postApprovalMaxVerifyBudget {
				verifyBudget = postApprovalMaxVerifyBudget
			}
		}
		isQuietInterrupt := func() bool {
			if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
				return false
			}
			active, _ := b.quiet.Active()
			return active
		}
		verifyCtx, verifyCancel := context.WithTimeout(ctx, verifyBudget)
		b.cancelMu.Lock()
		if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) || policyRev != b.policyRevision.Load() {
			revChanged := !b.draining.Load() && !b.stopping.Load() && b.monitorHealthy.Load() && b.epochs.IsValid(proposal.Epoch) && policyRev != b.policyRevision.Load()
			b.cancelMu.Unlock()
			verifyCancel()
			if revChanged {
				return failDispatch("policy revision changed before dispatch", ErrInvalidApproval)
			}
			return failDispatch(ErrStaleEpoch.Error(), ErrStaleEpoch)
		}
		if active, _ := b.quiet.Active(); active {
			b.cancelMu.Unlock()
			verifyCancel()
			return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
		}
		b.inflightCancel = verifyCancel
		b.inflightActionID = proposal.ActionID
		b.inflightLeaseGen = leaseGen
		b.inflightIsVerify = true
		b.cancelMu.Unlock()
		activeVerifyCancel = verifyCancel

		if usePatchVerify {
			var verifyErr error
			var targetPt image.Point
			if len(expected.Layout.Tiles) > 0 {
				fb := expected.BeforeFrame.Bounds()
				mappedPt, mOK := mapDesktopPointToFramePixel(proposal, expected.Layout, fb, b.physicalCoords)
				if !mOK {
					err := fmt.Errorf("%w: target point outside composition layout or frame bounds", ErrTargetVerification)
					return failDispatch(err.Error(), err)
				}
				px := min(max(int(math.Round(mappedPt.X)), fb.Min.X), fb.Max.X-1)
				py := min(max(int(math.Round(mappedPt.Y)), fb.Min.Y), fb.Max.Y-1)
				targetPt = image.Pt(px, py)
			} else {
				targetPt = image.Pt(int(math.Round(proposal.Action.TargetPoint.X)), int(math.Round(proposal.Action.TargetPoint.Y)))
			}
			var (
				matched        bool
				changedRatio   float64
				mismatchDetail string
				pErr           error
				lastVerifyErr  error
			)
			for attempt := 0; attempt < maxPatchAttempts; attempt++ {
				// Per-attempt mutex-guarded error capture prevents data races if a slow sampler
				// ignores context cancellation and finishes after sampleCtx.Done() returns (Pi P2-2).
				var attemptErrMu sync.Mutex
				var attemptErr error
				var attemptEmptyFrame atomic.Bool
				setAttemptErr := func(err error) {
					attemptErrMu.Lock()
					attemptErr = err
					attemptErrMu.Unlock()
				}
				matched, _, changedRatio, mismatchDetail, pErr = verifyTargetPatchStableWithOpts(
					verifyCtx,
					expected.BeforeFrame,
					func(sctx context.Context) (*image.RGBA, bool) {
						afterObs, err := verifyFresh(sctx)
						if err != nil {
							setAttemptErr(err)
							return nil, false
						}
						if b.patchSampler != nil {
							afterFrame, sErr := b.patchSampler(sctx, proposal)
							if sErr != nil {
								setAttemptErr(sErr)
								return nil, false
							}
							if afterFrame == nil {
								attemptEmptyFrame.Store(true)
								return nil, false
							}
							return cloneRGBA(afterFrame), true
						}
						decoded := decodePatchJPEG(afterObs.EncodedJPEG)
						if decoded == nil {
							setAttemptErr(fmt.Errorf("%w: post-settle patch frame unavailable", ErrTargetVerification))
							return nil, false
						}
						return decoded, true
					},
					targetPt,
					DefaultPatchChannelDelta,
					settleDelay,
					b.waylandDesktopPseudoAllowed(),
				)
				attemptErrMu.Lock()
				lastVerifyErr = attemptErr
				attemptErrMu.Unlock()
				if matched || lastVerifyErr != nil || attemptEmptyFrame.Load() || pErr != nil || verifyCtx.Err() != nil {
					break
				}
				if strings.HasPrefix(mismatchDetail, "bounds mismatch") {
					break
				}
			}
			verifyErr = lastVerifyErr

			var esc *repeatClickEscalationError
			if errors.As(verifyErr, &esc) {
				releaseVerifyCancel()
				return domain.ActionResult{}, esc
			}
			if ctxErr := verifyCtx.Err(); ctxErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				if policyRev != b.policyRevision.Load() {
					return failDispatch("policy revision changed before execute", ErrInvalidApproval)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch patch verify cancelled/expired: %v", ctxErr), fmt.Errorf("%w: %v", ErrTargetVerification, ctxErr))
			}
			if pErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch patch verify aborted: %v", pErr), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			if verifyErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification failed: %v", verifyErr), verifyErr)
			}
			if !matched {
				var err error
				if mismatchDetail != "" {
					err = fmt.Errorf("%w: local target patch %s", ErrTargetVerification, mismatchDetail)
				} else {
					err = fmt.Errorf("%w: local target patch drifted (%.2f%% changed)", ErrTargetVerification, changedRatio*100)
				}
				return failDispatch(err.Error(), err)
			}
		} else {
			_, err := verifyFresh(verifyCtx)
			var esc *repeatClickEscalationError
			if errors.As(err, &esc) {
				releaseVerifyCancel()
				return domain.ActionResult{}, esc
			}
			// Fail closed even if a slow verifier ignored verifyCtx cancellation and returned late (Codex A P1-3).
			if ctxErr := verifyCtx.Err(); ctxErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				if policyRev != b.policyRevision.Load() {
					return failDispatch("policy revision changed before execute", ErrInvalidApproval)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification cancelled/expired: %v", ctxErr), fmt.Errorf("%w: %v", ErrTargetVerification, ctxErr))
			}
			if err != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification failed: %v", err), err)
			}
		}
	}

	if hasVerifiedObs {
		tw := resolvedTargetWindow(proposal, verifiedObs)
		visualTargetWin = &tw
		visualLayout = verifiedObs.Layout
	}
	if b.evaluateAccessPolicyForAction(proposal.Action, visualTargetWin).Denied {
		return failDispatch(ErrAccessDeniedByPolicy.Error(), ErrAccessDeniedByPolicy)
	}

	b.mu.Lock()
	leaseValid := b.writeOwnerID == proposal.PrincipalID &&
		b.writeOwnerRole == proposal.PrincipalRole &&
		b.leaseGen == leaseGen
	rec, hasRec := b.actions[proposal.ActionID]
	if !leaseValid {
		code, retryMs := b.classifyError(ErrNoWriteLease)
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, ErrNoWriteLease.Error(), code, retryMs)
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
		releaseVerifyCancel()
		return b.rejectedWithCode(proposal, ErrNoWriteLease.Error(), code, retryMs), ErrNoWriteLease
	}
	if !hasRec || rec.state != actionPending {
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
		releaseVerifyCancel()
		return b.rejected(proposal, ErrDuplicateActionID.Error()), ErrDuplicateActionID
	}
	recInstGen := rec.principalInstanceGen
	rec.state = actionDispatching
	b.actions[proposal.ActionID] = rec
	b.mu.Unlock()

	finishActionWithCode := func(outcome domain.Outcome, reason, code string, retryMs int64) {
		b.mu.Lock()
		state := actionFinished
		if outcome == domain.OutcomeUnknown {
			state = actionUnknown
		}
		b.actions[proposal.ActionID] = actionRecord{
			state:                state,
			outcome:              outcome,
			reason:               sanitizeActionReason(reason),
			errorCode:            code,
			retryAfterMs:         retryMs,
			epoch:                proposal.Epoch,
			irreversible:         irreversible,
			principalID:          proposal.PrincipalID,
			principalRole:        proposal.PrincipalRole,
			principalInstanceGen: recInstGen,
			leaseGen:             leaseGen,
			recordedAt:           b.nowFn(),
		}
		b.mu.Unlock()
	}
	finishAction := func(outcome domain.Outcome, reason string, retErr error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		finishActionWithCode(outcome, reason, code, retryMs)
	}

	// Special-case ActionRelease: execute exclusively via InputLedger ownership release.
	// Never fall through to ordinary Execute if ReleaseOwned fails.
	if proposal.Action.Kind == domain.ActionRelease {
		submittedAt := b.nowFn().UTC()
		relErr := b.ledger.ReleaseOwned(proposal.Epoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
		completedAt := b.nowFn().UTC()
		if relErr != nil {
			b.markLedgerDegraded()
			wrappedErr := fmt.Errorf("%w: %w", ErrLedgerDegraded, relErr)
			code, retryMs := b.classifyError(wrappedErr)
			finishActionWithCode(domain.OutcomeFailed, wrappedErr.Error(), code, retryMs)
			return domain.ActionResult{
				ActionID:     proposal.ActionID,
				Epoch:        proposal.Epoch,
				Outcome:      domain.OutcomeFailed,
				Reason:       wrappedErr.Error(),
				ErrorCode:    code,
				RetryAfterMs: retryMs,
				SubmittedAt:  submittedAt,
				CompletedAt:  completedAt,
			}, wrappedErr
		}
		b.clearLedgerDegradedIfClean()
		finishActionWithCode(domain.OutcomeVerified, "", "", 0)
		return domain.ActionResult{
			ActionID:    proposal.ActionID,
			Epoch:       proposal.Epoch,
			Outcome:     domain.OutcomeVerified,
			SubmittedAt: submittedAt,
			CompletedAt: completedAt,
		}, nil
	}

	// For hold actions, persist pending intents BEFORE OS submission (fail-closed on persistence failure).
	type pendingHold struct {
		name string
		gen  uint64
	}
	var keyHolds []pendingHold
	var btnHold *pendingHold

	rollbackPendingHolds := func() {
		for _, kh := range keyHolds {
			_ = b.ledger.CancelPendingKey(proposal.Epoch, kh.name, kh.gen)
		}
		if btnHold != nil {
			_ = b.ledger.CancelPendingButton(proposal.Epoch, btnHold.name, btnHold.gen)
		}
	}

	if proposal.Action.Hold {
		if b.ledgerDegraded.Load() {
			denyVisualIfPending()
			finishAction(domain.OutcomeRejected, ErrLedgerDegraded.Error(), ErrLedgerDegraded)
			return b.rejectedWithError(proposal, ErrLedgerDegraded.Error(), ErrLedgerDegraded), ErrLedgerDegraded
		}
		for _, k := range proposal.Action.Keys {
			gen, err := b.ledger.BeginKeyHold(proposal.Epoch, k)
			if err != nil {
				rollbackPendingHolds()
				b.markLedgerDegraded()
				denyVisualIfPending()
				wrappedErr := fmt.Errorf("%w: %w", ErrLedgerDegraded, err)
				reason := fmt.Sprintf("ledger persistence failed: %v", err)
				finishAction(domain.OutcomeFailed, reason, wrappedErr)
				return b.rejectedWithError(proposal, reason, wrappedErr), wrappedErr
			}
			keyHolds = append(keyHolds, pendingHold{name: k, gen: gen})
		}
		holdBtn := effectiveHoldMouseButton(proposal.Action)
		if holdBtn != "" {
			proposal.Action.MouseButton = holdBtn
			gen, err := b.ledger.BeginButtonHold(proposal.Epoch, holdBtn)
			if err != nil {
				rollbackPendingHolds()
				b.markLedgerDegraded()
				denyVisualIfPending()
				wrappedErr := fmt.Errorf("%w: %w", ErrLedgerDegraded, err)
				reason := fmt.Sprintf("ledger persistence failed: %v", err)
				finishAction(domain.OutcomeFailed, reason, wrappedErr)
				return b.rejectedWithError(proposal, reason, wrappedErr), wrappedErr
			}
			btnHold = &pendingHold{name: holdBtn, gen: gen}
		}
	}

	// Final atomic revocation & cancel handoff under cancelMu (Pi P1-1, Pi Shard A P1-4 + ZCode F):
	// HandleTakeover / CancelAction / SetTakeoverMonitorHealthy(false) revokes epoch BEFORE
	// acquiring cancelMu, while activeVerifyCancel remains registered until atomically swapped
	// to execCtx's cancel — leaving ZERO unprotected window between verify and Execute.
	if err := ctx.Err(); err != nil {
		releaseVerifyCancel()
		rollbackPendingHolds()
		denyVisualIfPending()
		finishAction(domain.OutcomeRejected, "context cancelled", err)
		return b.rejectedWithError(proposal, "context cancelled", err), err
	}
	execCtx, cancel := context.WithCancel(ctx)
	b.cancelMu.Lock()
	quietNow, _ := b.quiet.Active()
	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) || policyRev != b.policyRevision.Load() || quietNow {
		drainingNow := b.draining.Load()
		staleNow := b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch)
		quietAbort := !drainingNow && !staleNow && policyRev == b.policyRevision.Load() && quietNow
		b.inflightCancel = nil
		b.inflightActionID = ""
		b.inflightLeaseGen = 0
		b.inflightIsVerify = false
		b.cancelMu.Unlock()
		if activeVerifyCancel != nil {
			activeVerifyCancel()
			activeVerifyCancel = nil
		}
		cancel()
		rollbackPendingHolds()
		denyVisualIfPending()
		if drainingNow {
			finishAction(domain.OutcomeRejected, ErrBrokerDraining.Error(), ErrBrokerDraining)
			return b.rejectedWithError(proposal, ErrBrokerDraining.Error(), ErrBrokerDraining), ErrBrokerDraining
		}
		if staleNow {
			finishAction(domain.OutcomeRejected, ErrStaleEpoch.Error(), ErrStaleEpoch)
			return b.rejectedWithError(proposal, ErrStaleEpoch.Error(), ErrStaleEpoch), ErrStaleEpoch
		}
		if quietAbort {
			finishAction(domain.OutcomeRejected, ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
			return b.rejectedWithError(proposal, ErrQuietPeriodActive.Error(), ErrQuietPeriodActive), ErrQuietPeriodActive
		}
		finishAction(domain.OutcomeRejected, "policy revision changed before execute", ErrInvalidApproval)
		return b.rejectedWithError(proposal, "policy revision changed before execute", ErrInvalidApproval), ErrInvalidApproval
	}
	b.inflightCancel = cancel
	b.inflightActionID = proposal.ActionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
	if activeVerifyCancel != nil {
		activeVerifyCancel()
		activeVerifyCancel = nil
	}

	b.mu.Lock()
	b.recordActionVisualLocked("executing", proposal.Epoch, proposal, visualTargetWin, visualLayout, sanitizeActionVisualBadge(proposal))
	b.mu.Unlock()

	submittedAtMono := b.nowFn()
	submittedAt := submittedAtMono.UTC()
	var (
		outcome domain.Outcome
		prog    ExecProgress
		err     error
	)
	if pe, ok := b.executor.(ProgressExecutor); ok {
		outcome, prog, err = pe.ExecuteWithProgress(execCtx, proposal.Action)
	} else {
		outcome, err = b.executor.Execute(execCtx, proposal.Action)
	}
	completedAtMono := b.nowFn()
	completedAt := completedAtMono.UTC()
	b.clearInflightCancel()
	cancel()

	rawOutcome := outcome
	if err != nil && outcome == domain.OutcomeNotStarted {
		outcome = domain.OutcomeFailed
	}
	if proposal.Action.Kind == domain.ActionText {
		if outcome == domain.OutcomeUnknown || (prog.DispatchedRunes > 0 && outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted) {
			prog.ProgressUnconfirmed = true
		}
		if err != nil && rawOutcome != domain.OutcomeNotStarted && outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, ErrWindowLockFocusDrifted) ||
				strings.Contains(err.Error(), "takeover") ||
				strings.Contains(err.Error(), "window_lock_focus_drifted") ||
				strings.Contains(err.Error(), "windows_protected_band_or_secure_desktop") {
				prog.ProgressUnconfirmed = true
			}
		}
	}

	b.mu.Lock()
	if b.epochs.IsValid(proposal.Epoch) &&
		(b.lastActionVisual == nil || (b.lastActionVisual.Epoch == proposal.Epoch && b.lastActionVisual.Phase != "takeover")) {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			b.recordActionVisualLocked("completed", proposal.Epoch, proposal, visualTargetWin, visualLayout, sanitizeActionVisualBadge(proposal))
		case domain.OutcomeRejected:
			b.recordActionVisualDeniedLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout)
		default:
			b.recordActionVisualLocked("denied", proposal.Epoch, proposal, visualTargetWin, visualLayout, "Failed")
		}
	}
	b.mu.Unlock()

	if hasVerifiedObs {
		b.recordClickOutcome(proposal, verifiedObs, submittedAtMono, outcome)
	}
	if b.journal != nil && b.epochs.IsValid(proposal.Epoch) {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			var resolvedWin domain.WindowIdentity
			if visualTargetWin != nil {
				resolvedWin = *visualTargetWin
			} else {
				resolvedWin = domain.WindowIdentity{
					WindowID: proposal.Action.TargetWindowID,
					PID:      proposal.Action.TargetPID,
				}
			}
			ctrlSensitive := expected != nil && expected.TargetControlSensitive
			isPureHoverMove := proposal.Action.Kind == domain.ActionMove &&
				!proposal.Action.Hold &&
				proposal.Action.MouseButton == "" &&
				len(proposal.Action.Keys) == 0
			if !isPureHoverMove {
				entry := buildJournalEntry(proposal, resolvedWin, ctrlSensitive, runtime.GOOS, completedAtMono)
				if proposal.DictationSafeInsert && entry.Reversible {
					entry.DictationSafeInsert = true
					if b.draining.Load() || b.stopping.Load() || !b.epochs.IsValid(proposal.Epoch) {
						entry.Reversible = false
						entry.InverseAction = nil
					} else {
						postCtx, postCancel := context.WithTimeout(ctx, 250*time.Millisecond)
						postProbe := domain.ActionProposal{
							SessionID:           b.sessionID,
							Epoch:               proposal.Epoch,
							ObservationID:       fmt.Sprintf("dictation-post-%d", b.nowFn().UnixNano()),
							TargetRole:          proposal.TargetRole,
							TargetName:          proposal.TargetName,
							NeighborFingerprint: proposal.NeighborFingerprint,
							Action:              proposal.Action,
						}
						postObs, postErr := b.verifier(postCtx, postProbe)
						postCancel()
						if postErr == nil && postObs.ActiveWindow.SameInstance(resolvedWin) && postObs.TargetRevision > 0 &&
							checkDictationSafeWindow(postObs.ActiveWindow, postObs.TopModalWindow) == nil {
							entry.TargetRevision = postObs.TargetRevision
						} else {
							entry.TargetRevision = 0
							entry.Reversible = false
							entry.InverseAction = nil
						}
					}
				}
				b.journal.Record(entry)
			}
		case domain.OutcomeUnknown:
			// Uncertain dispatch may have partially delivered OS input; push an irreversible barrier
			// so Undo never skips over it to revert an older action underneath.
			b.journal.Record(JournalEntry{
				ActionID:   proposal.ActionID,
				Epoch:      proposal.Epoch,
				Kind:       proposal.Action.Kind,
				Summary:    journalSummaryForAction(proposal.Action),
				Reversible: false,
				RecordedAt: completedAtMono,
			})
		}
	}

	// Reconcile pending hold states based strictly on actual executor outcome.
	if proposal.Action.Hold {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			for _, kh := range keyHolds {
				if pErr := b.ledger.ConfirmKeyHold(proposal.Epoch, kh.name, kh.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
			if btnHold != nil {
				if pErr := b.ledger.ConfirmButtonHold(proposal.Epoch, btnHold.name, btnHold.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
		case domain.OutcomeUnknown:
			for _, kh := range keyHolds {
				if pErr := b.ledger.MarkKeyUnknown(proposal.Epoch, kh.name, kh.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
			if btnHold != nil {
				if pErr := b.ledger.MarkButtonUnknown(proposal.Epoch, btnHold.name, btnHold.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
		default:
			// Action did not press OS input — cancel pending holds so we NEVER release user-held keys.
			rollbackPendingHolds()
		}
	}

	if b.retryGuard != nil {
		b.retryGuard.MarkDispatched(proposal.ActionID, outcome)
		if proposal.Action.Kind == domain.ActionText && (outcome == domain.OutcomeUnknown || prog.ProgressUnconfirmed) {
			winID := proposal.Action.TargetWindowID
			targetRev := proposal.TargetRevision
			obsID := proposal.ObservationID
			if hasVerifiedObs {
				winID = resolvedTargetWindow(proposal, verifiedObs).WindowID
				targetRev = verifiedObs.TargetRevision
				obsID = verifiedObs.ObservationID
			}
			b.retryGuard.MarkTextInterrupted(winID, proposal.Action.Text, proposal.Epoch, targetRev, obsID, completedAtMono)
		}
	}
	var finalReason string
	if err != nil {
		finalReason = err.Error()
	}
	finalCode, finalRetryMs := b.classifyError(err)
	finishActionWithCode(outcome, finalReason, finalCode, finalRetryMs)

	res := domain.ActionResult{
		ActionID:            proposal.ActionID,
		Epoch:               proposal.Epoch,
		Outcome:             outcome,
		ErrorCode:           finalCode,
		RetryAfterMs:        finalRetryMs,
		SubmittedAt:         submittedAt,
		CompletedAt:         completedAt,
		DispatchedRunes:     prog.DispatchedRunes,
		ProgressUnconfirmed: prog.ProgressUnconfirmed,
	}
	if err != nil {
		res.Reason = finalReason
	}
	return res, err
}

// effectiveHoldMouseButton returns the canonical OS mouse button name for hold ledger tracking
// so empty MouseButton values on Click/DoubleClick/Drag always record and release "left" and
// RightClick always records and releases "right".
func effectiveHoldMouseButton(act domain.Action) string {
	btn := strings.ToLower(strings.TrimSpace(act.MouseButton))
	switch act.Kind {
	case domain.ActionRightClick:
		return "right"
	case domain.ActionDrag:
		return "left"
	case domain.ActionClick, domain.ActionDoubleClick:
		if btn == "" {
			return "left"
		}
		return btn
	default:
		return btn
	}
}

func (b *SafetyBroker) markLedgerDegraded() {
	var snapKeys, snapButtons map[string]uint64
	if b.ledger != nil {
		snapKeys, snapButtons = b.ledger.PendingTargets()
	}
	b.ledgerRetryMu.Lock()
	b.ledgerRetryKeys = snapKeys
	b.ledgerRetryButtons = snapButtons
	b.ledgerDegradedGen.Add(1)
	b.ledgerDegraded.Store(true)
	b.ledgerRetryMu.Unlock()
	b.scheduleLedgerRetry()
}

func (b *SafetyBroker) clearLedgerDegradedIfClean() {
	if b.ledger != nil && b.ledger.HasOwned() {
		return
	}
	b.ledgerRetryMu.Lock()
	b.ledgerRetryKeys = nil
	b.ledgerRetryButtons = nil
	b.ledgerDegraded.Store(false)
	b.ledgerRetryMu.Unlock()
}

func cloneTargetGenMap(src map[string]uint64) map[string]uint64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]uint64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (b *SafetyBroker) scheduleLedgerRetry() {
	if b.draining.Load() || b.lifecycleCtx == nil || b.lifecycleCtx.Err() != nil {
		return
	}
	if !b.ledgerRetryRunning.CompareAndSwap(false, true) {
		return
	}
	go b.runLedgerRetry()
}

func reconcileRetryTargets(prev, current map[string]uint64) map[string]uint64 {
	if len(prev) == 0 {
		return nil
	}
	var next map[string]uint64
	for name, prevGen := range prev {
		if _, stillPending := current[name]; !stillPending {
			continue
		}
		if next == nil {
			next = make(map[string]uint64, len(prev))
		}
		// Keep fenced prevGen even if current generation bumped while degraded
		// so a stale retry never releases a newly pressed input.
		next[name] = prevGen
	}
	return next
}

func (b *SafetyBroker) sleepLedgerRetry(delay time.Duration) bool {
	if b.draining.Load() || b.lifecycleCtx.Err() != nil || !b.ledgerDegraded.Load() {
		return false
	}
	timer := time.NewTimer(delay)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	select {
	case <-b.lifecycleCtx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (b *SafetyBroker) attemptLedgerRetry() (cleared bool, aborted bool) {
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()
	if b.draining.Load() || b.lifecycleCtx.Err() != nil || !b.ledgerDegraded.Load() {
		return false, true
	}
	genBefore := b.ledgerDegradedGen.Load()
	b.ledgerRetryMu.Lock()
	snapKeys := cloneTargetGenMap(b.ledgerRetryKeys)
	snapButtons := cloneTargetGenMap(b.ledgerRetryButtons)
	b.ledgerRetryMu.Unlock()

	var retryErr error
	if len(snapKeys) == 0 && len(snapButtons) == 0 {
		retryErr = b.ledger.Persist()
	} else {
		retryErr = b.ledger.ReleaseTargetsIfGeneration(
			b.epochs.Current(),
			snapKeys,
			snapButtons,
			b.executor.ReleaseKey,
			b.executor.ReleaseButton,
		)
	}
	if retryErr == nil && !b.ledger.HasOwned() {
		b.ledgerRetryMu.Lock()
		if b.ledgerDegradedGen.Load() == genBefore {
			b.ledgerRetryKeys = nil
			b.ledgerRetryButtons = nil
			b.ledgerDegraded.Store(false)
			cleared = true
		}
		b.ledgerRetryMu.Unlock()
		return cleared, false
	}
	if retryErr != nil || b.ledger.HasOwned() {
		curKeys, curButtons := b.ledger.PendingTargets()
		b.ledgerRetryMu.Lock()
		if b.ledgerDegradedGen.Load() == genBefore {
			b.ledgerRetryKeys = reconcileRetryTargets(b.ledgerRetryKeys, curKeys)
			b.ledgerRetryButtons = reconcileRetryTargets(b.ledgerRetryButtons, curButtons)
		}
		b.ledgerRetryMu.Unlock()
	}
	return false, false
}

func (b *SafetyBroker) runLedgerRetry() {
	for {
		genAtStart := b.ledgerDegradedGen.Load()
		backoffs := b.ledgerRetryBackoff
		if len(backoffs) == 0 {
			backoffs = []time.Duration{
				50 * time.Millisecond,
				200 * time.Millisecond,
				800 * time.Millisecond,
				2 * time.Second,
			}
		}
		cleared := false
		aborted := false
		for _, delay := range backoffs {
			if !b.sleepLedgerRetry(delay) {
				aborted = true
				break
			}
			cleared, aborted = b.attemptLedgerRetry()
			if cleared || aborted {
				break
			}
		}

		restarted := false
		if !cleared && !aborted {
			sustainedInterval := b.ledgerSustainedRetryInterval
			if sustainedInterval <= 0 {
				sustainedInterval = 5 * time.Second
			}
			for !b.draining.Load() && b.lifecycleCtx.Err() == nil &&
				(b.ledgerDegraded.Load() || (b.ledger != nil && b.ledger.HasOwned())) {
				if b.ledgerDegradedGen.Load() != genAtStart {
					restarted = true
					break
				}
				if !b.sleepLedgerRetry(sustainedInterval) {
					break
				}
				if b.ledgerDegradedGen.Load() != genAtStart {
					restarted = true
					break
				}
				cleared, aborted = b.attemptLedgerRetry()
				if cleared || aborted {
					break
				}
			}
		}
		if restarted {
			continue
		}

		b.ledgerRetryRunning.Store(false)
		if !b.draining.Load() && b.lifecycleCtx.Err() == nil &&
			b.ledgerDegraded.Load() &&
			b.ledgerRetryRunning.CompareAndSwap(false, true) {
			continue
		}
		return
	}
}

func (b *SafetyBroker) finishPendingActionLocked(actionID string, outcome domain.Outcome) {
	b.finishPendingActionWithReasonLocked(actionID, outcome, "")
}

func (b *SafetyBroker) finishPendingActionWithReasonLocked(actionID string, outcome domain.Outcome, reason string) {
	b.finishPendingActionWithCodeLocked(actionID, outcome, reason, classifyBrokerReason(reason), 0)
}

func (b *SafetyBroker) finishPendingActionWithCodeLocked(actionID string, outcome domain.Outcome, reason, errorCode string, retryAfterMs int64) {
	if rec, ok := b.actions[actionID]; ok && rec.state == actionPending {
		rec.state = actionFinished
		rec.outcome = outcome
		rec.reason = sanitizeActionReason(reason)
		if errorCode == "" || errorCode == domain.ErrCodeApprovalExpired {
			if reasonCode := classifyBrokerReason(reason); reasonCode != "" {
				errorCode = reasonCode
			}
		}
		if retryAfterMs < 0 {
			retryAfterMs = 0
		}
		rec.errorCode = errorCode
		rec.retryAfterMs = retryAfterMs
		b.actions[actionID] = rec
	}
}

func (b *SafetyBroker) ensureActionCapacityLocked() bool {
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	activeLeaseGen := uint64(0)
	if b.writeOwnerID != "" && !b.writeOwnerDisconnecting {
		activeLeaseGen = b.leaseGen
	}
	// Pass 1: evict finished non-irreversible Rejected/Failed records from inactive lease generations first,
	// retaining active-lease finished records for MsgActionResult polling.
	for id, rec := range b.actions {
		if rec.leaseGen != activeLeaseGen && rec.state == actionFinished && !rec.irreversible &&
			(rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed) {
			delete(b.actions, id)
			if len(b.actions) < b.maxTrackedActions {
				return true
			}
		}
	}
	// Pass 2: evict oldest finished non-irreversible OutcomeVerified/OutcomeSubmitted records from
	// inactive lease generations before touching the active lease generation.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.leaseGen != activeLeaseGen && rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeVerified || rec.outcome == domain.OutcomeSubmitted) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	// Pass 3: fallback to oldest finished non-irreversible Rejected/Failed records in the active lease generation.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	// Pass 4: evict oldest finished non-irreversible OutcomeVerified/OutcomeSubmitted records so
	// long-running single-lease brokers do not suffer permanent capacity DoS (ZCode #10), while
	// NEVER evicting pending, dispatching, OutcomeUnknown, or irreversible records.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeVerified || rec.outcome == domain.OutcomeSubmitted) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	return len(b.actions) < b.maxTrackedActions
}

func (b *SafetyBroker) setInflightCancel(actionID string, leaseGen uint64, cancel context.CancelFunc) {
	b.cancelMu.Lock()
	b.inflightCancel = cancel
	b.inflightActionID = actionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
}

func (b *SafetyBroker) clearInflightCancel() {
	b.cancelMu.Lock()
	b.inflightCancel = nil
	b.inflightActionID = ""
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
}

// HasActiveWork reports whether SafetyBroker currently holds any active or pending action,
// pending approval challenge, active write lease, or owned InputLedger entry.
func (b *SafetyBroker) HasActiveWork() bool {
	if b == nil {
		return false
	}
	b.cancelMu.Lock()
	hasInflight := b.inflightCancel != nil
	b.cancelMu.Unlock()
	if hasInflight {
		return true
	}
	b.mu.Lock()
	active := b.writeOwnerID != "" || len(b.challenges) > 0 || b.hasActiveActionLocked()
	b.mu.Unlock()
	if active {
		return true
	}
	return b.ledger != nil && b.ledger.HasOwned()
}

func (b *SafetyBroker) hasActiveActionLocked() bool {
	for _, rec := range b.actions {
		if rec.state == actionPending || rec.state == actionDispatching {
			return true
		}
	}
	return false
}

func (b *SafetyBroker) cancelInflight() bool {
	b.cancelMu.Lock()
	cancel := b.inflightCancel
	b.cancelMu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func isRepeatClickGuardAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		return true
	default:
		return false
	}
}

func (b *SafetyBroker) pruneExpiredClicksLocked(now time.Time) {
	if len(b.recentClicks) == 0 {
		return
	}
	dst := b.recentClicks[:0]
	for _, rec := range b.recentClicks {
		if rec.DispatchedAt.IsZero() {
			continue
		}
		if now.Sub(rec.DispatchedAt) > repeatClickHistoryTTL {
			continue
		}
		dst = append(dst, rec)
	}
	clear(b.recentClicks[len(dst):])
	b.recentClicks = dst
}

// shouldEscalateRepeatClick checks whether a click action (ActionClick, ActionDoubleClick, or
// ActionRightClick) repeats within 12px of any recent committed/unknown click within TTL in the
// same (SessionID, Epoch, DisplayID, TargetWindowID) while either the broker-authoritative visual
// digest changed OR the observation is not strictly newer than the previous dispatch.
// L3 physically-pointer-approved actions are exempt.
// Caller must hold dispatchMu (lock order: dispatchMu -> mu).
func (b *SafetyBroker) shouldEscalateRepeatClick(proposal domain.ActionProposal, obs domain.ObservationSnapshot, l3HumanApproved bool) bool {
	tier := b.ApprovalTier()
	if tier == ApprovalTierFullAuto || !isRepeatClickGuardAction(proposal.Action.Kind) || l3HumanApproved {
		return false
	}
	winID := resolvedTargetWindow(proposal, obs).WindowID
	displayID := normalizedClickDisplayID(proposal, obs, b.physicalCoords)
	now := b.nowFn()

	b.mu.Lock()
	b.pruneExpiredClicksLocked(now)
	var matched *lastClickRecord
	for i := len(b.recentClicks) - 1; i >= 0; i-- {
		rec := &b.recentClicks[i]
		if rec.SessionID != proposal.SessionID || rec.Epoch != proposal.Epoch {
			continue
		}
		if rec.TargetWindowID != winID || rec.DisplayID != displayID {
			continue
		}
		if rec.Outcome != domain.OutcomeSubmitted && rec.Outcome != domain.OutcomeVerified && rec.Outcome != domain.OutcomeUnknown {
			continue
		}
		if math.Hypot(proposal.Action.TargetPoint.X-rec.X, proposal.Action.TargetPoint.Y-rec.Y) > repeatClickGuardRadiusPx {
			continue
		}
		cp := *rec
		matched = &cp
		break
	}
	b.mu.Unlock()
	if matched == nil {
		return false
	}
	if !obs.CapturedAt.After(matched.DispatchedAt) {
		return true
	}
	if obs.TargetRegionDigest == matched.RegionDigest {
		return false
	}
	if tier == ApprovalTierRelaxedSafe &&
		proposal.ObservedTargetGrid != "" &&
		proposal.ObservedAtUnixNano > matched.DispatchedAt.UTC().UnixNano() &&
		proposal.ObservedAtUnixNano <= obs.CapturedAt.Add(50*time.Millisecond).UTC().UnixNano() &&
		proposal.ObservedAtUnixNano <= now.Add(500*time.Millisecond).UTC().UnixNano() &&
		!obs.ActiveWindow.SensitiveApp && !obs.ActiveWindow.IsSecureInput && len(obs.SensitiveRects) == 0 {
		if liveGrid := computeProposalObservedGrid(proposal, obs, b.physicalCoords); liveGrid != "" &&
			privacy.ObservedTargetGridMatches(proposal.ObservedTargetGrid, liveGrid) {
			return false
		}
	}
	return true
}

func computeProposalObservedGrid(proposal domain.ActionProposal, obs domain.ObservationSnapshot, physicalCoords bool) string {
	if len(obs.EncodedJPEG) == 0 || !proposal.Action.TargetPoint.Valid() {
		return ""
	}
	img := decodePatchJPEG(obs.EncodedJPEG)
	if img == nil {
		return ""
	}
	bounds := img.Bounds()
	var targetPx domain.Point
	displayID := strings.TrimSpace(proposal.Action.DisplayID)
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
				if !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, physicalCoords) {
					return ""
				}
				mapped, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, proposal.Action.TargetPoint, physicalCoords)
				if err != nil {
					return ""
				}
				targetPx = mapped
				displayID = strings.TrimSpace(tile.DisplayID)
				found = true
				break
			}
		} else {
			for _, tile := range obs.Layout.Tiles {
				if !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, physicalCoords) {
					continue
				}
				mapped, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, proposal.Action.TargetPoint, physicalCoords)
				if err != nil {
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
		targetPx = proposal.Action.TargetPoint
	}
	if targetPx.X < float64(bounds.Min.X) || targetPx.X >= float64(bounds.Max.X) ||
		targetPx.Y < float64(bounds.Min.Y) || targetPx.Y >= float64(bounds.Max.Y) {
		return ""
	}
	return privacy.ComputeObservedTargetGrid(img, displayID, resolvedTargetWindow(proposal, obs), targetPx, 48)
}

// recordClickOutcome conservatively updates the bounded recentClicks ring only for submitted,
// verified, or unknown click/double-click/right-click outcomes. Failed/rejected/cancelled attempts
// never overwrite prior records. Caller must hold dispatchMu (lock order: dispatchMu -> mu).
func (b *SafetyBroker) recordClickOutcome(proposal domain.ActionProposal, obs domain.ObservationSnapshot, dispatchedAt time.Time, outcome domain.Outcome) {
	if !isRepeatClickGuardAction(proposal.Action.Kind) {
		return
	}
	if outcome != domain.OutcomeSubmitted && outcome != domain.OutcomeVerified && outcome != domain.OutcomeUnknown {
		return
	}
	rec := lastClickRecord{
		SessionID:      proposal.SessionID,
		Epoch:          proposal.Epoch,
		DisplayID:      normalizedClickDisplayID(proposal, obs, b.physicalCoords),
		TargetWindowID: resolvedTargetWindow(proposal, obs).WindowID,
		X:              proposal.Action.TargetPoint.X,
		Y:              proposal.Action.TargetPoint.Y,
		RegionDigest:   obs.TargetRegionDigest,
		DispatchedAt:   dispatchedAt,
		Outcome:        outcome,
	}
	b.mu.Lock()
	b.pruneExpiredClicksLocked(b.nowFn())
	// Replace an existing entry at the exact same scope and coordinate so repeated taps on one
	// unchanged control do not evict records of other controls.
	dst := b.recentClicks[:0]
	for _, existing := range b.recentClicks {
		if existing.SessionID == rec.SessionID &&
			existing.Epoch == rec.Epoch &&
			existing.DisplayID == rec.DisplayID &&
			existing.TargetWindowID == rec.TargetWindowID &&
			existing.X == rec.X &&
			existing.Y == rec.Y {
			continue
		}
		dst = append(dst, existing)
	}
	clear(b.recentClicks[len(dst):])
	b.recentClicks = dst
	if len(b.recentClicks) >= repeatClickHistoryCap {
		drop := len(b.recentClicks) - repeatClickHistoryCap + 1
		copy(b.recentClicks, b.recentClicks[drop:])
		clear(b.recentClicks[len(b.recentClicks)-drop:])
		b.recentClicks = b.recentClicks[:len(b.recentClicks)-drop]
	}
	b.recentClicks = append(b.recentClicks, rec)
	b.mu.Unlock()
}

func isPointerPatchAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag:
		return true
	default:
		return false
	}
}
