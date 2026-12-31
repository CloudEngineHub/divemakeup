package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func (b *SafetyBroker) escalateRepeatClickChallenge(
	ctx context.Context,
	proposal domain.ActionProposal,
	escObs domain.ObservationSnapshot,
	beforeFrame *image.RGBA,
	policyRev, leaseGen uint64,
	irreversible bool,
	failReserved func(string, error) (domain.ActionResult, error),
) (domain.ActionResult, error) {
	if b.approvalSink == nil {
		return failReserved(ErrApprovalSinkMissing.Error(), ErrApprovalSinkMissing)
	}
	if err := b.checkGlobalGates(proposal); err != nil {
		return failReserved(err.Error(), err)
	}
	escWin := resolvedTargetWindow(proposal, escObs)
	escFrame := beforeFrame
	if isPointerPatchAction(proposal.Action.Kind) {
		if b.patchSampler != nil {
			frame, pErr := b.patchSampler(ctx, proposal)
			if pErr != nil || frame == nil {
				if pErr == nil {
					pErr = fmt.Errorf("%w: escalation baseline patch frame unavailable", ErrTargetVerification)
				}
				return failReserved(pErr.Error(), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			escFrame = cloneRGBA(frame)
		} else if len(escObs.EncodedJPEG) > 0 {
			escFrame = decodePatchJPEG(escObs.EncodedJPEG)
		}
	}
	escTarget := approvalTarget{
		Window:          escWin,
		DisplayRevision: escObs.DisplayRevision,
		TargetRevision:  escObs.TargetRevision,
		RegionDigest:    escObs.TargetRegionDigest,
		BeforeFrame:     escFrame,
		Layout:          cloneLayout(escObs.Layout),
	}
	prompt, err := b.mintChallenge(proposal, escTarget, escObs.Layout, policyRev, leaseGen, domain.RiskL3HighRisk, true, irreversible)
	if err != nil {
		return failReserved(err.Error(), err)
	}
	b.approvalSink(prompt)
	return domain.ActionResult{
		ActionID:         proposal.ActionID,
		Epoch:            proposal.Epoch,
		Outcome:          domain.OutcomeNotStarted,
		ApprovalRequired: true,
		ChallengeID:      prompt.ChallengeID,
		Reason:           repeatClickEscalateReason,
	}, nil
}

// SubmitApproval processes an approval response strictly from an IPC-verified RoleApproval process,
// re-verifies full action digest, deadline, quiet period, policy revision, lease, and live target
// instance identity after approval, and consumes the challenge at most once.
//
// Note on quiet period vs approval window clicks: the OS takeover watcher MUST exclude pointer/click
// events targeting the approval window itself so clicking "Approve Action" does not trip QuietPeriod.
// Any physical user input on target desktop windows during review WILL trip QuietPeriod and reject.
func (b *SafetyBroker) SubmitApproval(ctx context.Context, approver ipc.VerifiedPrincipal, sub ApprovalSubmission) (domain.ActionResult, error) {
	if approver.PrincipalID == "" || approver.Role != domain.RoleApproval {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrApprovalRoleRequired.Error()}, ErrApprovalRoleRequired
	}
	if b.draining.Load() {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrBrokerDraining.Error()}, ErrBrokerDraining
	}

	reqMode := strings.ToLower(strings.TrimSpace(sub.SetSafetyMode))
	isRejectOnly := !sub.Approved && reqMode == ""
	isReadOnly := reqMode == "read_only"

	b.mu.Lock()
	now := b.nowFn()
	ch, ok := b.challenges[sub.ChallengeID]
	if !ok || ch.consumed || len(sub.ChallengeNonce) != len(ch.challengeNonce) ||
		subtle.ConstantTimeCompare([]byte(sub.ChallengeNonce), []byte(ch.challengeNonce)) != 1 {
		b.mu.Unlock()
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrInvalidApproval.Error(), ErrorCode: domain.ErrCodeApprovalExpired}, ErrInvalidApproval
	}
	if !isRejectOnly && !isReadOnly && (b.stopping.Load() || !b.monitorHealthy.Load()) {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) {
			ch.consumed = true
			delete(b.challenges, sub.ChallengeID)
			emptyNow := len(b.challenges) == 0
			emptySeq := b.challengeSeq
			rec, hasRec := b.actions[ch.actionID]
			if hasRec && rec.state == actionPending && rec.challengeID == ch.challengeID {
				b.finishPendingActionWithCodeLocked(ch.actionID, domain.OutcomeRejected, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0)
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			}
			cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
			b.mu.Unlock()
			if emptyNow {
				b.notifyChallengesEmptyIfStillEmpty(emptySeq)
			}
			if cand.needed {
				b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
			}
			return b.rejectedWithCode(ch.proposal, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0), ErrInvalidApproval
		}
		b.mu.Unlock()
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrMonitorUnhealthy.Error()}, ErrMonitorUnhealthy
	}
	// Consume single-use challenge immediately regardless of outcome to prevent replay.
	ch.consumed = true
	delete(b.challenges, sub.ChallengeID)
	emptyNow := len(b.challenges) == 0
	emptySeq := b.challengeSeq

	rec, hasRec := b.actions[ch.actionID]
	if !hasRec || rec.state != actionPending || rec.challengeID != ch.challengeID {
		cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
		b.mu.Unlock()
		if emptyNow {
			b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		}
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejectedWithCode(ch.proposal, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0), ErrInvalidApproval
	}
	b.mu.Unlock()
	if emptyNow {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}

	failApprovedWithCode := func(reason, code string, retryMs int64, retErr error) (domain.ActionResult, error) {
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(ch.actionID, domain.OutcomeRejected, reason, code, retryMs)
		b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
		cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
		b.mu.Unlock()
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejectedWithCode(ch.proposal, reason, code, retryMs), retErr
	}
	failApproved := func(reason string, retErr error) (domain.ActionResult, error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		return failApprovedWithCode(reason, code, retryMs, retErr)
	}

	// Recompute and verify full binding digest over immutable stored proposal and target.
	recomputedDigest, err := computeApprovalDigest(ch.sessionID, ch.epoch, ch.principalID, ch.principalRole, ch.actionID, ch.proposal.ObservationID, ch.policyRevision, ch.target, ch.proposal.Action)
	if err != nil || subtle.ConstantTimeCompare([]byte(recomputedDigest), []byte(ch.actionDigest)) != 1 {
		return failApproved("approval digest mismatch", ErrInvalidApproval)
	}

	if sub.Epoch != ch.epoch {
		return failApproved(ErrInvalidApproval.Error(), ErrInvalidApproval)
	}
	now = b.nowFn()
	if !isRejectOnly {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) {
			return failApproved(ErrInvalidApproval.Error(), ErrInvalidApproval)
		}
		if ch.policyRevision != b.policyRevision.Load() {
			return failApproved("policy revision changed during approval", ErrInvalidApproval)
		}
	}

	activePolicyRev := ch.policyRevision
	origin := sub.Origin
	if origin == "" {
		origin = OriginPhysicalPointer
	}
	b.mu.Lock()
	onModeChange := b.onSafetyModeChange
	b.mu.Unlock()

	if reqMode == "read_only" {
		var modeErr error
		if onModeChange != nil {
			modeErr = onModeChange("read_only")
		}
		if err := b.SetPolicyState(b.ApprovalTier(), true); err != nil {
			b.SetReadOnlyLocked(true)
			b.BumpPolicyRevision()
		}
		b.mu.Lock()
		b.writeOwnerID = ""
		b.writeOwnerRole = ""
		b.writeOwnerInstGen = 0
		b.writeOwnerDisconnecting = false
		b.writeOwnerAutoScoped = false
		b.sessionAllowedApps = nil
		b.taskUserIntent = UserIntentFlags{}
		b.leaseGen++
		b.mu.Unlock()
		timing := b.HandleTakeover(domain.RevokeModeSwitch, "switched to read-only in approval window")
		if modeErr != nil {
			return failApprovedWithCode(fmt.Sprintf("switched to read-only mode (persist failed: %v)", modeErr), domain.ErrCodeReadOnlyMode, 0, modeErr)
		}
		if timing.CleanupErr != nil {
			return failApprovedWithCode(fmt.Sprintf("switched to read-only mode (cleanup failed: %v)", timing.CleanupErr), domain.ErrCodeReadOnlyMode, 0, timing.CleanupErr)
		}
		return failApprovedWithCode("switched to read-only mode in approval window", domain.ErrCodeReadOnlyMode, 0, nil)
	}
	if !sub.Approved && reqMode == "" {
		return failApprovedWithCode("rejected by user in approval window", domain.ErrCodeApprovalDenied, 0, nil)
	}
	// Pi P1-1: Enforce needsHand voice-approval ban authoritatively inside SafetyBroker
	// BEFORE applying any tier change or dispatching.
	if err := ValidateApprovalOrigin(ActionFloorVerdict{NeedsHand: ch.needsHand}, origin); err != nil {
		return failApproved(err.Error(), err)
	}
	if err := b.checkGlobalGates(ch.proposal); err != nil {
		return failApproved(err.Error(), err)
	}

	// Confirm the original proposer still holds the exact same write lease generation.
	b.mu.Lock()
	leaseValid := b.writeOwnerID == ch.principalID &&
		b.writeOwnerRole == ch.principalRole &&
		b.leaseGen == ch.leaseGen
	b.mu.Unlock()
	if !leaseValid {
		return failApproved(ErrNoWriteLease.Error(), ErrNoWriteLease)
	}

	switch reqMode {
	case "":
		// Keep active tier and ch.policyRevision unchanged.
	case "full_auto", "relaxed_safe", "standard":
		var nextTier ApprovalTier
		switch reqMode {
		case "full_auto":
			nextTier = ApprovalTierFullAuto
		case "relaxed_safe":
			nextTier = ApprovalTierRelaxedSafe
		case "standard":
			nextTier = ApprovalTierStandard
		}
		if b.draining.Load() {
			return failApproved(ErrBrokerDraining.Error(), ErrBrokerDraining)
		}
		if onModeChange != nil {
			if mErr := onModeChange(reqMode); mErr != nil {
				return failApproved("failed to persist safety mode change", mErr)
			}
		}
		if err := b.SetApprovalTier(nextTier); err != nil {
			return failApproved(err.Error(), err)
		}
		activePolicyRev = b.policyRevision.Load()
		if !sub.Approved {
			return failApprovedWithCode("rejected by user in approval window", domain.ErrCodeApprovalDenied, 0, nil)
		}
	default:
		return failApproved(ErrInvalidApprovalTier.Error(), ErrInvalidApprovalTier)
	}

	// Pre-dispatch re-verification happens INSIDE dispatchMu right before OS Execute (Pi P0-1)
	// with strict post-approval observation freshness bound to approvedAt from b.nowFn() (Codex P1-4).
	l3HumanApproved := ch.effectiveRisk >= domain.RiskL3HighRisk && (origin == OriginPhysicalPointer || origin == OriginKeyboardShortcut)
	res, err := b.dispatch(ctx, ch.proposal, &ch.target, activePolicyRev, ch.leaseGen, ch.irreversible, true, l3HumanApproved, now)
	var esc *repeatClickEscalationError
	if errors.As(err, &esc) {
		return b.escalateRepeatClickChallenge(ctx, ch.proposal, esc.obs, ch.target.BeforeFrame, activePolicyRev, ch.leaseGen, ch.irreversible, failApproved)
	}
	if err == nil && (res.Outcome == domain.OutcomeSubmitted || res.Outcome == domain.OutcomeVerified) &&
		sub.Approved && sub.AllowAppForSession && ch.target.Window.AppID != "" &&
		!privacy.DefaultPolicy().ClassifyWindow(ch.target.Window).Matched &&
		!ch.target.TargetControlSensitive && !ch.irreversible && !actionHasPayOrCurrency(ch.proposal.Action, b.ApprovalTier()) {
		if key := canonicalAppKey(ch.target.Window.AppID); key != "" {
			b.mu.Lock()
			if !b.draining.Load() && b.epochs.IsValid(ch.epoch) {
				if b.sessionAllowedApps == nil {
					b.sessionAllowedApps = make(map[string]bool)
				}
				b.sessionAllowedApps[key] = true
			}
			b.mu.Unlock()
		}
	}
	b.ReleaseAutoScopedLeaseIfIdle(ch.principalID, ch.principalInstGen, ch.leaseGen)
	return res, err
}

// ProlongChallengeForApproval applies at most one monotonic floor extension when the isolated
// RoleApproval window actually becomes visible on screen. The extended deadline is never shorter
// than the existing deadline and never exceeds proposal.Deadline or createdAt + 90s.
func (b *SafetyBroker) ProlongChallengeForApproval(vp ipc.VerifiedPrincipal, req ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error) {
	if vp.PrincipalID == "" || vp.Role != domain.RoleApproval {
		return ipc.ApprovalMarkShownResponse{}, ErrApprovalRoleRequired
	}
	if b.draining.Load() {
		return ipc.ApprovalMarkShownResponse{}, ErrBrokerDraining
	}
	challengeID := strings.TrimSpace(req.ChallengeID)
	if challengeID == "" || req.Epoch == 0 {
		return ipc.ApprovalMarkShownResponse{}, ErrInvalidApproval
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowFn()
	ch, ok := b.challenges[challengeID]
	if !ok || ch.consumed || len(req.ChallengeNonce) != len(ch.challengeNonce) ||
		subtle.ConstantTimeCompare([]byte(req.ChallengeNonce), []byte(ch.challengeNonce)) != 1 {
		return ipc.ApprovalMarkShownResponse{}, ErrInvalidApproval
	}
	if req.Epoch != ch.epoch || !b.epochs.IsValid(ch.epoch) || ch.policyRevision != b.policyRevision.Load() {
		return ipc.ApprovalMarkShownResponse{}, ErrInvalidApproval
	}
	if now.After(ch.expiresAt) {
		return ipc.ApprovalMarkShownResponse{}, ErrInvalidApproval
	}
	rec, hasRec := b.actions[ch.actionID]
	if !hasRec || rec.state != actionPending || rec.challengeID != ch.challengeID {
		return ipc.ApprovalMarkShownResponse{}, ErrInvalidApproval
	}
	if ch.prolongedOnce {
		return ipc.ApprovalMarkShownResponse{
			ChallengeID:     ch.challengeID,
			ExpiresAtUnixMs: ch.expiresAt.UTC().UnixMilli(),
			Extended:        false,
		}, nil
	}

	floor := now.Add(10 * time.Second)
	absAnchor := ch.createdAt
	if absAnchor.IsZero() {
		absAnchor = now
	}
	absCap := absAnchor.Add(90 * time.Second)
	if floor.After(absCap) {
		floor = absCap
	}
	if !ch.proposalDeadline.IsZero() && floor.After(ch.proposalDeadline) {
		floor = ch.proposalDeadline
	}
	extended := false
	if floor.After(ch.expiresAt) {
		ch.expiresAt = floor
		extended = true
		ch.prolongedOnce = true
	}
	return ipc.ApprovalMarkShownResponse{
		ChallengeID:     ch.challengeID,
		ExpiresAtUnixMs: ch.expiresAt.UTC().UnixMilli(),
		Extended:        extended,
	}, nil
}

// HasPendingChallenge reports whether an unconsumed, non-expired pending challenge exists
// matching challengeID and epoch.
func (b *SafetyBroker) HasPendingChallenge(challengeID string, epoch uint64) bool {
	if strings.TrimSpace(challengeID) == "" || epoch == 0 {
		return false
	}
	now := b.nowFn()
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(now)
	ch, ok := b.challenges[challengeID]
	valid := ok && !ch.consumed && ch.epoch == epoch && !now.After(ch.expiresAt)
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return valid
}

// PendingChallengeCount returns the number of unconsumed, non-expired, valid-epoch pending challenges.
func (b *SafetyBroker) PendingChallengeCount() int {
	now := b.nowFn()
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(now)
	count := 0
	for _, ch := range b.challenges {
		if !ch.consumed && b.epochs.IsValid(ch.epoch) && !now.After(ch.expiresAt) {
			count++
		}
	}
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return count
}

func (b *SafetyBroker) notifyChallengesEmptyIfStillEmpty(seq uint64) {
	if b.onChallengesEmpty == nil {
		return
	}
	b.mu.Lock()
	stillEmpty := len(b.challenges) == 0 && b.challengeSeq == seq
	cb := b.onChallengesEmpty
	b.mu.Unlock()
	if stillEmpty && cb != nil {
		cb()
	}
}

// FailPendingChallenges immediately rejects all pending approval challenges (e.g., when the isolated
// RoleApproval IPC channel drops) so pending actions fail closed without waiting for TTL expiry.
func (b *SafetyBroker) FailPendingChallenges(reason string) int {
	b.mu.Lock()
	count := len(b.challenges)
	emptySeq := b.challengeSeq
	autoOwnerID := b.writeOwnerID
	autoInstGen := b.writeOwnerInstGen
	autoLeaseGen := b.leaseGen
	touchedAuto := false
	for id, ch := range b.challenges {
		if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
			ch.principalID == autoOwnerID && ch.principalInstGen == autoInstGen && ch.leaseGen == autoLeaseGen {
			touchedAuto = true
		}
		b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, reason)
		b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
		delete(b.challenges, id)
	}
	var cand autoLeaseReleaseCandidate
	if touchedAuto {
		cand = b.autoLeaseReleaseCandidateLocked(autoOwnerID, autoInstGen, autoLeaseGen)
	}
	b.mu.Unlock()
	if count > 0 {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		b.telemetry.Log(telemetry.TraceContext{SessionID: b.sessionID, Epoch: b.epochs.Current()}, "approval_challenges_failed_closed", map[string]string{
			"reason": reason,
			"count":  fmt.Sprintf("%d", count),
		})
	}
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return count
}

func (b *SafetyBroker) mintChallenge(
	proposal domain.ActionProposal,
	target approvalTarget,
	layout domain.CompositionLayout,
	policyRev, leaseGen uint64,
	risk domain.ActionRisk,
	needsHand bool,
	irreversible bool,
) (ApprovalPrompt, error) {
	idBytes := make([]byte, 12)
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return ApprovalPrompt{}, err
	}
	if _, err := rand.Read(nonceBytes); err != nil {
		return ApprovalPrompt{}, err
	}

	digest, err := computeApprovalDigest(
		proposal.SessionID,
		proposal.Epoch,
		proposal.PrincipalID,
		proposal.PrincipalRole,
		proposal.ActionID,
		proposal.ObservationID,
		policyRev,
		target,
		proposal.Action,
	)
	if err != nil {
		return ApprovalPrompt{}, err
	}

	now := b.nowFn()
	expiresAt := now.Add(b.approvalTTL)
	if !proposal.Deadline.IsZero() && proposal.Deadline.Before(expiresAt) {
		expiresAt = proposal.Deadline
	}

	ch := &pendingChallenge{
		challengeID:      hex.EncodeToString(idBytes),
		challengeNonce:   hex.EncodeToString(nonceBytes),
		sessionID:        proposal.SessionID,
		epoch:            proposal.Epoch,
		leaseGen:         leaseGen,
		principalID:      proposal.PrincipalID,
		principalRole:    proposal.PrincipalRole,
		actionID:         proposal.ActionID,
		actionDigest:     digest,
		policyRevision:   policyRev,
		effectiveRisk:    risk,
		needsHand:        needsHand,
		irreversible:     irreversible,
		target:           target,
		createdAt:        now,
		proposalDeadline: proposal.Deadline,
		expiresAt:        expiresAt,
		proposal:         cloneProposal(proposal),
	}

	b.mu.Lock()
	if cand := b.pruneExpiredChallengesLocked(now); cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}

	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrStaleEpoch
	}
	if policyRev != b.policyRevision.Load() {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrInvalidApproval
	}
	if b.writeOwnerID != proposal.PrincipalID || b.writeOwnerRole != proposal.PrincipalRole || b.leaseGen != leaseGen {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrNoWriteLease
	}
	// Single active interactive challenge at a time prevents silent overwrite in Approval UI (Codex P1-20).
	if len(b.challenges) >= 1 || len(b.challenges) >= b.maxPendingChallenges {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrTooManyPending
	}
	rec, exists := b.actions[proposal.ActionID]
	if !exists || rec.state != actionPending {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrDuplicateActionID
	}
	ch.principalInstGen = rec.principalInstanceGen
	rec.challengeID = ch.challengeID
	b.actions[proposal.ActionID] = rec
	b.challenges[ch.challengeID] = ch
	b.challengeSeq++
	b.recordActionVisualLocked("pending_approval", ch.epoch, ch.proposal, &target.Window, target.Layout, "Pending")

	langFn := b.currentLangFn
	modeFn := b.currentSafetyModeFn
	activeTier := ApprovalTierStandard
	if b.approvalPolicy != nil {
		activeTier = b.approvalPolicy.Tier()
	}
	b.mu.Unlock()

	sensitiveTarget := target.TargetControlSensitive || target.Window.IsSecureInput || target.Window.SensitiveApp || privacy.DefaultPolicy().ClassifyWindow(target.Window).HardFloor
	typedEcho := ch.proposal.Action.Text
	if sensitiveTarget {
		typedEcho = "<redacted>"
	}
	reqScroll := len(typedEcho) > 240
	targetX, targetY, hasTarget := approvalPromptTargetPoint(ch.proposal.Action, layout, b.physicalCoords)
	var lang string
	if langFn != nil {
		lang = strings.TrimSpace(langFn())
	}
	currentSafetyMode := safetyModeFromApprovalTier(activeTier)
	if modeFn != nil {
		if m := strings.TrimSpace(modeFn()); m != "" {
			currentSafetyMode = m
		}
	}
	proposerNote := ""
	if note := strings.TrimSpace(telemetry.RedactString(ch.proposal.Action.Summary)); note != "" {
		proposerNote = truncateUTF8Runes(note, 120, 360)
	}

	return ApprovalPrompt{
		ChallengeID:          ch.challengeID,
		ChallengeNonce:       ch.challengeNonce,
		SessionID:            ch.sessionID,
		Epoch:                ch.epoch,
		PrincipalID:          ch.principalID,
		PrincipalRole:        ch.principalRole,
		ActionID:             ch.actionID,
		ActionDigest:         ch.actionDigest,
		ActionKind:           ch.proposal.Action.Kind,
		ActionTarget:         formatApprovalActionTarget(ch.proposal.Action),
		ProposerNote:         proposerNote,
		TargetWindowID:       target.Window.WindowID,
		TargetAppID:          target.Window.AppID,
		TargetTitle:          target.Window.Title,
		TargetX:              targetX,
		TargetY:              targetY,
		HasTarget:            hasTarget,
		PolicyRevision:       ch.policyRevision,
		EffectiveRisk:        ch.effectiveRisk,
		NeedsHand:            ch.needsHand,
		TypedEcho:            typedEcho,
		SensitiveRedacted:    sensitiveTarget,
		RequireScrollConfirm: reqScroll,
		Summary:              canonicalApprovalSummary(ch.proposal.Action, target.Window),
		Lang:                 lang,
		CurrentSafetyMode:    currentSafetyMode,
		ExpiresAt:            expiresAt.UTC(),
	}, nil
}

func safetyModeFromApprovalTier(tier ApprovalTier) string {
	switch tier {
	case ApprovalTierFullAuto:
		return "full_auto"
	case ApprovalTierRelaxedSafe:
		return "relaxed_safe"
	default:
		return "standard"
	}
}

func formatApprovalActionTarget(act domain.Action) string {
	var out string
	switch act.Kind {
	case domain.ActionOpenApp:
		out = strings.TrimSpace(act.Text)
	case domain.ActionOpenURL:
		if u, err := url.Parse(strings.TrimSpace(act.Text)); err == nil && u.Scheme != "" && u.Host != "" {
			if u.Path == "" || u.Path == "/" {
				out = u.Scheme + "://" + u.Host
			} else {
				out = u.Scheme + "://" + u.Host + "/*"
			}
		} else {
			out = "invalid-url"
		}
		if app := strings.TrimSpace(act.App); app != "" {
			out = fmt.Sprintf("%s (%s)", out, app)
		}
	case domain.ActionHotkey, domain.ActionPress:
		out = strings.Join(act.Keys, "+")
	case domain.ActionFocusWindow:
		out = strings.TrimSpace(act.TargetWindowID)
	case domain.ActionDrag:
		out = fmt.Sprintf("(%.0f, %.0f) -> (%.0f, %.0f)", act.TargetPoint.X, act.TargetPoint.Y, act.EndPoint.X, act.EndPoint.Y)
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		out = fmt.Sprintf("(%.0f, %.0f)", act.TargetPoint.X, act.TargetPoint.Y)
	}
	if act.Hold {
		if out != "" {
			out += " [HOLD]"
		} else {
			out = "[HOLD]"
		}
	}
	return out
}

// canonicalApprovalSummary generates a broker-authoritative action description from verified
// action parameters and target window identity so untrusted proposers cannot spoof approval copy (Codex P1-21).
func canonicalApprovalSummary(act domain.Action, target domain.WindowIdentity) string {
	appName := strings.TrimSpace(target.AppID)
	if appName == "" {
		appName = "active window"
	}
	var base string
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
		base = fmt.Sprintf("%s at (%.0f, %.0f) in %s", act.Kind, act.TargetPoint.X, act.TargetPoint.Y, appName)
	case domain.ActionDrag:
		base = fmt.Sprintf("drag (%.0f, %.0f)->(%.0f, %.0f) in %s", act.TargetPoint.X, act.TargetPoint.Y, act.EndPoint.X, act.EndPoint.Y, appName)
	case domain.ActionScroll:
		base = fmt.Sprintf("scroll (dx=%.0f, dy=%.0f) at (%.0f, %.0f) in %s", act.DeltaX, act.DeltaY, act.TargetPoint.X, act.TargetPoint.Y, appName)
	case domain.ActionHotkey, domain.ActionPress:
		base = fmt.Sprintf("%s [%s] in %s", act.Kind, strings.Join(act.Keys, "+"), appName)
	case domain.ActionText:
		// Never display raw typed text (could contain sensitive strings); display byte length only.
		base = fmt.Sprintf("type text (%d bytes) in %s", len(act.Text), appName)
	case domain.ActionOpenURL:
		// Never display path tokens, query params, fragments, or embedded tokens in approval summaries.
		redactedURL := "invalid-url"
		if u, err := url.Parse(act.Text); err == nil && u.Scheme != "" && u.Host != "" {
			if u.Path == "" || u.Path == "/" {
				redactedURL = u.Scheme + "://" + u.Host
			} else {
				redactedURL = u.Scheme + "://" + u.Host + "/*"
			}
		}
		if app := strings.TrimSpace(act.App); app != "" {
			base = fmt.Sprintf("open_url %s in %q", redactedURL, app)
		} else {
			base = fmt.Sprintf("open_url %s", redactedURL)
		}
	case domain.ActionOpenApp:
		base = fmt.Sprintf("open_app %q", act.Text)
	default:
		base = fmt.Sprintf("%s in %s", act.Kind, appName)
	}
	if act.Hold {
		base += " [HOLD]"
	}
	if note := strings.TrimSpace(telemetry.RedactString(act.Summary)); note != "" {
		note = truncateUTF8Runes(note, 80, 240)
		base += fmt.Sprintf(" (proposer note: %s)", note)
	}
	return base
}

// truncateUTF8Runes sanitizes invalid UTF-8 sequences and truncates safely at a UTF-8 rune
// boundary while enforcing a hard byte ceiling against oversized multi-byte inputs (v0.5.1 Batch 1.6).
func truncateUTF8Runes(s string, maxRunes, maxBytes int) string {
	clean := strings.ToValidUTF8(s, "")
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	runes := 0
	lastGood := 0
	truncated := false
	for idx, r := range clean {
		rLen := utf8.RuneLen(r)
		if runes+1 > maxRunes || idx+rLen > maxBytes {
			truncated = true
			break
		}
		runes++
		lastGood = idx + rLen
	}
	if !truncated {
		return clean
	}
	return clean[:lastGood] + "..."
}

// isTransientFocusMismatchErr identifies strictly transient focus-handoff errors right after the
// approval window dismisses (foreground briefly empty or still switching back to expected.Window).
// Hard security violations (sensitive app, secure input, elevated UIPI, self-pollution, or visual drift)
// NEVER retry and fail closed immediately.
func isTransientFocusMismatchErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "incomplete active window identity") ||
		strings.Contains(msg, "target window instance changed before dispatch") ||
		strings.Contains(msg, "active window does not match requested target window") ||
		strings.Contains(msg, "window_lock_focus_drifted")
}

func (b *SafetyBroker) waitForPostApprovalFocus(
	ctx context.Context,
	proposal domain.ActionProposal,
	expected *approvalTarget,
	policyRev, leaseGen uint64,
) error {
	waitCtx, waitCancel := context.WithTimeout(ctx, b.postApprovalFocusWait)
	b.cancelMu.Lock()
	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
		b.cancelMu.Unlock()
		waitCancel()
		return ErrStaleEpoch
	}
	if active, _ := b.quiet.Active(); active {
		b.cancelMu.Unlock()
		waitCancel()
		return ErrQuietPeriodActive
	}
	b.inflightCancel = waitCancel
	b.inflightActionID = proposal.ActionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = true
	b.cancelMu.Unlock()
	defer func() {
		b.clearInflightCancel()
		waitCancel()
	}()

	isQuietNow := func() bool {
		if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
			return false
		}
		active, _ := b.quiet.Active()
		return active
	}

	deferPixelDigest := expected != nil && expected.BeforeFrame != nil && isPointerPatchAction(proposal.Action.Kind)
	var lastErr error
	for {
		if err := b.checkGlobalGates(proposal); err != nil {
			return err
		}
		if policyRev != b.policyRevision.Load() {
			return ErrInvalidApproval
		}
		if err := waitCtx.Err(); err != nil {
			if isQuietNow() {
				return ErrQuietPeriodActive
			}
			if policyRev != b.policyRevision.Load() {
				return ErrInvalidApproval
			}
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("%w: %v", ErrTargetVerification, err)
		}
		_, err := b.verifyTargetWithOpts(waitCtx, proposal, expected, true, deferPixelDigest, nil)
		if err == nil {
			return nil
		}
		if isQuietNow() {
			return ErrQuietPeriodActive
		}
		if !isTransientFocusMismatchErr(err) {
			return err
		}
		lastErr = err
		timer := time.NewTimer(postApprovalPollInterval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if isQuietNow() {
				return ErrQuietPeriodActive
			}
			if policyRev != b.policyRevision.Load() {
				return ErrInvalidApproval
			}
			return lastErr
		case <-timer.C:
		}
	}
}

func (b *SafetyBroker) pruneExpiredChallengesLocked(now time.Time) autoLeaseReleaseCandidate {
	hadAny := len(b.challenges) > 0
	autoOwnerID := b.writeOwnerID
	autoInstGen := b.writeOwnerInstGen
	autoLeaseGen := b.leaseGen
	touchedAuto := false
	for id, ch := range b.challenges {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) || ch.policyRevision != b.policyRevision.Load() {
			reason := "approval challenge expired"
			if !b.epochs.IsValid(ch.epoch) {
				reason = "execution epoch revoked"
			} else if ch.policyRevision != b.policyRevision.Load() {
				reason = "policy revision changed"
			}
			if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
				ch.principalID == autoOwnerID && ch.principalInstGen == autoInstGen && ch.leaseGen == autoLeaseGen {
				touchedAuto = true
			}
			b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, reason)
			if now.After(ch.expiresAt) || ch.policyRevision != b.policyRevision.Load() {
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			}
			delete(b.challenges, id)
		}
	}
	if hadAny && len(b.challenges) == 0 && b.onChallengesEmpty != nil {
		seq := b.challengeSeq
		go b.notifyChallengesEmptyIfStillEmpty(seq)
	}
	if touchedAuto {
		return b.autoLeaseReleaseCandidateLocked(autoOwnerID, autoInstGen, autoLeaseGen)
	}
	return autoLeaseReleaseCandidate{}
}

func approvalPromptTargetPoint(act domain.Action, layout domain.CompositionLayout, physicalCoords bool) (float64, float64, bool) {
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
		domain.ActionDrag, domain.ActionScroll, domain.ActionMove:
		if !act.TargetPoint.Valid() {
			return 0, 0, false
		}
		pt := act.TargetPoint
		if physicalCoords && len(layout.Tiles) > 0 {
			declared := strings.TrimSpace(act.DisplayID)
			var matched *domain.DisplayTransform
			if declared != "" {
				for i := range layout.Tiles {
					if strings.TrimSpace(layout.Tiles[i].DisplayID) == declared && layout.Tiles[i].ContainsDesktopPoint(pt, true) {
						matched = &layout.Tiles[i]
						break
					}
				}
			}
			if matched == nil {
				for i := range layout.Tiles {
					if layout.Tiles[i].ContainsDesktopPoint(pt, true) {
						matched = &layout.Tiles[i]
						break
					}
				}
			}
			if matched != nil {
				if matched.LogicalBounds.Valid() && matched.PhysicalBounds.Valid() {
					lx := matched.LogicalBounds.X + (pt.X-matched.PhysicalBounds.X)*(matched.LogicalBounds.Width/matched.PhysicalBounds.Width)
					ly := matched.LogicalBounds.Y + (pt.Y-matched.PhysicalBounds.Y)*(matched.LogicalBounds.Height/matched.PhysicalBounds.Height)
					lp := domain.Point{X: lx, Y: ly}
					if lp.Valid() {
						return lp.X, lp.Y, true
					}
				} else if matched.ScaleFactor > 0 && !math.IsNaN(matched.ScaleFactor) && !math.IsInf(matched.ScaleFactor, 0) {
					lp := domain.Point{X: pt.X / matched.ScaleFactor, Y: pt.Y / matched.ScaleFactor}
					if lp.Valid() {
						return lp.X, lp.Y, true
					}
				}
			}
		}
		return pt.X, pt.Y, true
	}
	return 0, 0, false
}

type approvalDigestEnvelope struct {
	SessionID           string               `json:"session_id"`
	Epoch               uint64               `json:"epoch"`
	PrincipalID         string               `json:"principal_id"`
	PrincipalRole       domain.PrincipalRole `json:"principal_role"`
	ActionID            string               `json:"action_id"`
	ObservationID       string               `json:"observation_id"`
	PolicyRevision      uint64               `json:"policy_revision"`
	TargetWindowID      string               `json:"target_window_id"`
	TargetPID           int                  `json:"target_pid"`
	TargetProcStartNano int64                `json:"target_proc_start_nano"`
	DisplayRevision     uint64               `json:"display_revision"`
	TargetRevision      uint64               `json:"target_revision"`
	TargetRegionDigest  string               `json:"target_region_digest"`
	Action              domain.Action        `json:"action"`
}

func computeApprovalDigest(
	sessionID string,
	epoch uint64,
	principalID string,
	principalRole domain.PrincipalRole,
	actionID string,
	observationID string,
	policyRev uint64,
	target approvalTarget,
	act domain.Action,
) (string, error) {
	env := approvalDigestEnvelope{
		SessionID:           sessionID,
		Epoch:               epoch,
		PrincipalID:         principalID,
		PrincipalRole:       principalRole,
		ActionID:            actionID,
		ObservationID:       observationID,
		PolicyRevision:      policyRev,
		TargetWindowID:      target.Window.WindowID,
		TargetPID:           target.Window.PID,
		TargetProcStartNano: target.Window.ProcessStartUnixNano,
		DisplayRevision:     target.DisplayRevision,
		TargetRevision:      target.TargetRevision,
		TargetRegionDigest:  target.RegionDigest,
		Action:              act,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
