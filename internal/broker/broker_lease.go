package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func (b *SafetyBroker) isWriteOwnerDisconnecting() bool {
	b.mu.Lock()
	disc := b.writeOwnerDisconnecting
	b.mu.Unlock()
	return disc
}

// LeaseAcquireResult reports metadata for a granted write lease.
type LeaseAcquireResult struct {
	Preexisting bool
	LeaseGen    uint64
}

type autoLeaseReleaseCandidate struct {
	needed      bool
	principalID string
	instGen     uint64
	leaseGen    uint64
}

// CurrentLeaseGen returns the broker's current monotonic write lease generation.
func (b *SafetyBroker) CurrentLeaseGen() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.leaseGen
}

// SnapshotWriteOwner prunes any expired challenges (releasing an idle auto-scoped lease
// outside b.mu if needed) and returns the current write lease owner ID.
func (b *SafetyBroker) SnapshotWriteOwner() string {
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	owner := b.writeOwnerID
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
		owner = b.writeOwnerID
		b.mu.Unlock()
	}
	return owner
}

// AcquireWriteLease grants exclusive write control to one authenticated principal in this login session.
func (b *SafetyBroker) AcquireWriteLease(principalID string, role domain.PrincipalRole) error {
	_, err := b.acquireWriteLeaseInternal(principalID, role, 0, false)
	return err
}

// AcquireWriteLeaseForPrincipal binds the write lease to an IPC-verified principal instance generation,
// preventing reconnected processes with the same name from silently inheriting a stale lease.
func (b *SafetyBroker) AcquireWriteLeaseForPrincipal(caller ipc.VerifiedPrincipal) error {
	_, err := b.AcquireWriteLeaseForPrincipalAutoScoped(caller, false)
	return err
}

// AcquireWriteLeaseForPrincipalAutoScoped acquires or reuses the IPC-verified principal's write lease.
// When autoScoped is true, an existing explicit lease is never downgraded; when autoScoped is false,
// an existing auto-scoped lease owned by the same principal instance is promoted to explicit.
func (b *SafetyBroker) AcquireWriteLeaseForPrincipalAutoScoped(caller ipc.VerifiedPrincipal, autoScoped bool) (LeaseAcquireResult, error) {
	if caller.InstanceGen == 0 {
		return LeaseAcquireResult{}, errors.New("broker: verified principal must have non-zero InstanceGen")
	}
	return b.acquireWriteLeaseInternal(caller.PrincipalID, caller.Role, caller.InstanceGen, autoScoped)
}

func (b *SafetyBroker) acquireWriteLeaseInternal(principalID string, role domain.PrincipalRole, instGen uint64, autoScoped bool) (LeaseAcquireResult, error) {
	if b.draining.Load() {
		return LeaseAcquireResult{}, ErrBrokerDraining
	}
	if b.readOnlyLocked.Load() {
		return LeaseAcquireResult{}, ErrNoWriteLease
	}
	if strings.TrimSpace(principalID) == "" {
		return LeaseAcquireResult{}, errors.New("broker: non-empty principalID is required for write lease")
	}
	if !validWriterRole(role) {
		return LeaseAcquireResult{}, fmt.Errorf("broker: role %q is not permitted to acquire a write lease", role)
	}
	for attempt := 0; attempt < 2; attempt++ {
		b.mu.Lock()
		cand := b.pruneExpiredChallengesLocked(b.nowFn())
		if cand.needed {
			b.mu.Unlock()
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
			continue
		}
		// Re-check draining/read-only inside b.mu to eliminate check-then-act race (Codex P1-11).
		if b.draining.Load() {
			b.mu.Unlock()
			return LeaseAcquireResult{}, ErrBrokerDraining
		}
		if b.readOnlyLocked.Load() {
			b.mu.Unlock()
			return LeaseAcquireResult{}, ErrNoWriteLease
		}
		if b.writeOwnerID != "" {
			if b.writeOwnerDisconnecting || b.writeOwnerID != principalID || b.writeOwnerRole != role || b.writeOwnerInstGen != instGen {
				ownerID := b.writeOwnerID
				ownerRole := b.writeOwnerRole
				b.mu.Unlock()
				return LeaseAcquireResult{}, fmt.Errorf("%w: held by %s (%s)", ErrWriteLeaseConflict, ownerID, ownerRole)
			}
			// Never downgrade an explicit lease to auto-scoped; promote auto-scoped to explicit when requested.
			if !autoScoped && b.writeOwnerAutoScoped {
				b.writeOwnerAutoScoped = false
			}
			res := LeaseAcquireResult{Preexisting: true, LeaseGen: b.leaseGen}
			b.mu.Unlock()
			return res, nil
		}
		b.leaseGen++
		b.writeOwnerID = principalID
		b.writeOwnerRole = role
		b.writeOwnerInstGen = instGen
		b.writeOwnerDisconnecting = false
		b.writeOwnerAutoScoped = autoScoped
		res := LeaseAcquireResult{Preexisting: false, LeaseGen: b.leaseGen}
		b.mu.Unlock()
		return res, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining.Load() {
		return LeaseAcquireResult{}, ErrBrokerDraining
	}
	if b.readOnlyLocked.Load() {
		return LeaseAcquireResult{}, ErrNoWriteLease
	}
	if b.writeOwnerID != "" {
		if b.writeOwnerDisconnecting || b.writeOwnerID != principalID || b.writeOwnerRole != role || b.writeOwnerInstGen != instGen {
			return LeaseAcquireResult{}, fmt.Errorf("%w: held by %s (%s)", ErrWriteLeaseConflict, b.writeOwnerID, b.writeOwnerRole)
		}
		if !autoScoped && b.writeOwnerAutoScoped {
			b.writeOwnerAutoScoped = false
		}
		return LeaseAcquireResult{Preexisting: true, LeaseGen: b.leaseGen}, nil
	}
	b.leaseGen++
	b.writeOwnerID = principalID
	b.writeOwnerRole = role
	b.writeOwnerInstGen = instGen
	b.writeOwnerDisconnecting = false
	b.writeOwnerAutoScoped = autoScoped
	return LeaseAcquireResult{Preexisting: false, LeaseGen: b.leaseGen}, nil
}

// ReleaseAutoScopedLeaseForPrincipal releases an idle auto-scoped write lease owned by vp
// without invoking HandleTakeover or bumping the execution epoch.
func (b *SafetyBroker) ReleaseAutoScopedLeaseForPrincipal(vp ipc.VerifiedPrincipal, leaseGen uint64) bool {
	if b == nil || vp.PrincipalID == "" || vp.InstanceGen == 0 || !validWriterRole(vp.Role) {
		return false
	}
	if leaseGen == 0 {
		b.mu.Lock()
		if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
			b.writeOwnerID == vp.PrincipalID && b.writeOwnerRole == vp.Role && b.writeOwnerInstGen == vp.InstanceGen {
			leaseGen = b.leaseGen
		}
		b.mu.Unlock()
		if leaseGen == 0 {
			return false
		}
	}
	return b.ReleaseAutoScopedLeaseIfIdle(vp.PrincipalID, vp.InstanceGen, leaseGen)
}

// ReleaseAutoScopedLeaseIfIdle releases an auto-scoped write lease strictly when no pending
// challenge, pending/dispatching action, or in-flight dispatch remains bound to leaseGen.
// It never calls HandleTakeover and never bumps the execution epoch.
// Lock ordering: dispatchMu -> cancelMu (leaf) / mu (leaf). Never call while holding mu or dispatchMu.
func (b *SafetyBroker) ReleaseAutoScopedLeaseIfIdle(principalID string, instGen, leaseGen uint64) bool {
	if b == nil || principalID == "" || leaseGen == 0 {
		return false
	}
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()

	b.cancelMu.Lock()
	hasInflight := b.inflightLeaseGen == leaseGen && b.inflightCancel != nil
	b.cancelMu.Unlock()
	if hasInflight {
		return false
	}

	b.mu.Lock()
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting ||
		b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen ||
		b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		b.mu.Unlock()
		return false
	}
	b.mu.Unlock()

	// Release any app-owned held inputs under dispatchMu before exposing the free lease,
	// without bumping epoch or calling HandleTakeover.
	if b.ledger != nil && b.ledger.HasOwned() {
		if relErr := b.ledger.ReleaseOwned(b.epochs.Current(), b.executor.ReleaseKey, b.executor.ReleaseButton); relErr != nil {
			b.markLedgerDegraded()
		} else {
			b.clearLedgerDegradedIfClean()
		}
	}

	b.mu.Lock()
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting ||
		b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen ||
		b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		b.mu.Unlock()
		return false
	}
	b.writeOwnerID = ""
	b.writeOwnerRole = ""
	b.writeOwnerInstGen = 0
	b.writeOwnerDisconnecting = false
	b.writeOwnerAutoScoped = false
	b.leaseGen++
	b.mu.Unlock()
	return true
}

func (b *SafetyBroker) hasPendingChallengeOrActionForLeaseGenLocked(leaseGen uint64) bool {
	for _, ch := range b.challenges {
		if ch.leaseGen == leaseGen && !ch.consumed {
			return true
		}
	}
	for _, rec := range b.actions {
		if rec.leaseGen == leaseGen && (rec.state == actionPending || rec.state == actionDispatching) {
			return true
		}
	}
	return false
}

func (b *SafetyBroker) autoLeaseReleaseCandidateLocked(principalID string, instGen, leaseGen uint64) autoLeaseReleaseCandidate {
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting || b.writeOwnerID == "" {
		return autoLeaseReleaseCandidate{}
	}
	if b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen {
		return autoLeaseReleaseCandidate{}
	}
	if b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		return autoLeaseReleaseCandidate{}
	}
	return autoLeaseReleaseCandidate{
		needed:      true,
		principalID: principalID,
		instGen:     instGen,
		leaseGen:    leaseGen,
	}
}

// OnPrincipalDisconnect immediately revokes the principal's write lease, increments Epoch,
// cancels any in-flight dispatch, and expires pending approval challenges owned by that principal.
func (b *SafetyBroker) OnPrincipalDisconnect(principalID string) {
	b.onPrincipalDisconnectInternal(principalID, 0, false)
}

// OnPrincipalInstanceDisconnect revokes the lease only if the disconnected process matches instGen.
func (b *SafetyBroker) OnPrincipalInstanceDisconnect(principalID string, instGen uint64) {
	b.onPrincipalDisconnectInternal(principalID, instGen, true)
}

func (b *SafetyBroker) onPrincipalDisconnectInternal(principalID string, instGen uint64, matchInst bool) {
	if principalID == "" {
		return
	}
	b.mu.Lock()
	wasOwner := !b.writeOwnerDisconnecting && b.writeOwnerID == principalID && (!matchInst || b.writeOwnerInstGen == instGen)
	ownerInst := b.writeOwnerInstGen
	if wasOwner {
		// Invalidate the disconnecting owner's leaseGen immediately so its in-flight
		// proposals/approvals cannot proceed, while keeping writeOwnerID occupied until
		// HandleTakeover finishes revoking the old epoch and releasing held inputs.
		// This linearizes lease handoff so the next writer never acquires a lease at a
		// pre-takeover epoch or gets its inputs released by the previous writer's cleanup.
		b.writeOwnerDisconnecting = true
		b.leaseGen++
	}
	clearedChallenges := false
	for id, ch := range b.challenges {
		if ch.principalID == principalID && (!matchInst || ch.principalInstGen == instGen) {
			b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, "principal disconnected")
			b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			delete(b.challenges, id)
			clearedChallenges = true
		}
	}
	var autoRelCand autoLeaseReleaseCandidate
	if !wasOwner && clearedChallenges {
		autoRelCand = b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
	}
	emptyNow := clearedChallenges && len(b.challenges) == 0
	emptySeq := b.challengeSeq
	b.mu.Unlock()

	if emptyNow {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}
	if autoRelCand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(autoRelCand.principalID, autoRelCand.instGen, autoRelCand.leaseGen)
	}
	if wasOwner {
		// Release any held keys/buttons owned by the disconnected writer BEFORE exposing the free lease.
		_ = b.HandleTakeover(domain.RevokeMCPControlChange, "write-lease owner disconnected")
		b.mu.Lock()
		if b.writeOwnerID == principalID && (!matchInst || b.writeOwnerInstGen == ownerInst) {
			b.writeOwnerID = ""
			b.writeOwnerRole = ""
			b.writeOwnerInstGen = 0
			b.writeOwnerDisconnecting = false
			b.writeOwnerAutoScoped = false
		}
		b.mu.Unlock()
	}
}

// ActionStatusForPrincipal returns the broker-authoritative outcome for actionID strictly
// when actionID was proposed by principalID (Pi P1-4).
func (b *SafetyBroker) ActionStatusForPrincipal(principalID, actionID string) (domain.Outcome, bool) {
	if strings.TrimSpace(principalID) == "" || strings.TrimSpace(actionID) == "" {
		return domain.OutcomeNotStarted, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, ok := b.actions[actionID]
	if !ok || rec.principalID == "" || rec.principalID != principalID || !validWriterRole(rec.principalRole) {
		return domain.OutcomeNotStarted, false
	}
	return rec.outcome, true
}

// QueryActionResult returns the sanitized, broker-authoritative lifecycle state and outcome
// of actionID strictly for the originating verified principal instance (never exposing nonces
// or challenge internals). Missing/evicted records return State="unknown".
func (b *SafetyBroker) QueryActionResult(caller ipc.VerifiedPrincipal, actionID string) (ipc.ActionResultResponse, error) {
	if strings.TrimSpace(caller.PrincipalID) == "" {
		return ipc.ActionResultResponse{}, ErrNoWriteLease
	}
	if !validWriterRole(caller.Role) {
		return ipc.ActionResultResponse{}, ipc.ErrForbiddenRole
	}
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return ipc.ActionResultResponse{}, ErrMissingActionID
	}

	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	if cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}
	defer b.mu.Unlock()

	rec, exists := b.actions[actionID]
	if !exists {
		return ipc.ActionResultResponse{
			ActionID: actionID,
			State:    "unknown",
			Epoch:    b.epochs.Current(),
		}, nil
	}
	if rec.principalID != caller.PrincipalID {
		return ipc.ActionResultResponse{}, ErrUnknownActionID
	}
	if caller.InstanceGen == 0 || rec.principalInstanceGen != caller.InstanceGen {
		return ipc.ActionResultResponse{}, ErrNoWriteLease
	}

	state := "unknown"
	switch rec.state {
	case actionPending:
		state = "pending"
	case actionDispatching:
		state = "dispatching"
	case actionFinished, actionUnknown:
		state = "finished"
	}
	epoch := rec.epoch
	if epoch == 0 {
		epoch = b.epochs.Current()
	}
	return ipc.ActionResultResponse{
		ActionID:     actionID,
		State:        state,
		Outcome:      rec.outcome,
		Reason:       sanitizeActionReason(rec.reason),
		ErrorCode:    rec.errorCode,
		RetryAfterMs: rec.retryAfterMs,
		Epoch:        epoch,
	}, nil
}

// CancelPrincipalAction performs exact action-bound and lease-generation-bound cancellation (Codex P1-5, Pi P1-1).
// Unknown, cross-principal, or already-finished action IDs NEVER revoke the global epoch, disturb unrelated
// in-flight actions/challenges, or touch the InputLedger.
func (b *SafetyBroker) CancelPrincipalAction(caller ipc.VerifiedPrincipal, actionID string) (bool, uint64, error) {
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return false, b.epochs.Current(), ErrMissingActionID
	}
	if caller.PrincipalID == "" || caller.InstanceGen == 0 || !validWriterRole(caller.Role) {
		return false, b.epochs.Current(), ErrNoWriteLease
	}

	b.mu.Lock()
	isOwner := b.writeOwnerID == caller.PrincipalID &&
		b.writeOwnerRole == caller.Role &&
		b.writeOwnerInstGen == caller.InstanceGen
	if !isOwner {
		b.mu.Unlock()
		return false, b.epochs.Current(), ErrNoWriteLease
	}
	leaseGen := b.leaseGen
	rec, exists := b.actions[actionID]
	if !exists || (rec.principalID != "" && rec.principalID != caller.PrincipalID) || (rec.leaseGen != 0 && rec.leaseGen != leaseGen) {
		b.mu.Unlock()
		return false, b.epochs.Current(), ErrUnknownActionID
	}
	switch rec.state {
	case actionFinished, actionUnknown:
		confirmed := rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed
		b.mu.Unlock()
		return confirmed, b.epochs.Current(), nil
	case actionPending:
		// Cancel ONLY this pending action and its associated challenge without touching unrelated actions or epoch!
		clearedChallenge := false
		if rec.challengeID != "" {
			if ch, ok := b.challenges[rec.challengeID]; ok && ch.actionID == actionID && ch.leaseGen == leaseGen {
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
				delete(b.challenges, rec.challengeID)
				clearedChallenge = true
			}
		}
		b.finishPendingActionWithReasonLocked(actionID, domain.OutcomeRejected, "cancelled by principal")
		cand := b.autoLeaseReleaseCandidateLocked(caller.PrincipalID, caller.InstanceGen, leaseGen)
		emptyNow := clearedChallenge && len(b.challenges) == 0
		emptySeq := b.challengeSeq
		b.mu.Unlock()
		if emptyNow {
			b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		}
		// If dispatch() is already running pre-dispatch target verification for this exact pending action,
		// cancel its verifyCtx immediately so it aborts in <1ms without holding dispatchMu.
		b.cancelMu.Lock()
		var verifyCancel context.CancelFunc
		if b.inflightActionID == actionID && b.inflightLeaseGen == leaseGen && b.inflightCancel != nil {
			verifyCancel = b.inflightCancel
		}
		b.cancelMu.Unlock()
		if verifyCancel != nil {
			verifyCancel()
		}
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return true, b.epochs.Current(), nil
	}
	b.mu.Unlock()

	// rec.state == actionDispatching: cancel ONLY if this exact (actionID, leaseGen) is currently executing.
	b.cancelMu.Lock()
	matchedInflight := b.inflightActionID == actionID && b.inflightLeaseGen == leaseGen && b.inflightCancel != nil
	var targetCancel context.CancelFunc
	if matchedInflight {
		targetCancel = b.inflightCancel
	}
	b.cancelMu.Unlock()

	if !matchedInflight {
		// Dispatch already finished between lock releases; inspect final outcome without touching unrelated actions.
		b.mu.Lock()
		finalRec, ok := b.actions[actionID]
		b.mu.Unlock()
		confirmed := ok && (finalRec.outcome == domain.OutcomeRejected || finalRec.outcome == domain.OutcomeFailed)
		return confirmed, b.epochs.Current(), nil
	}

	ev := b.epochs.Revoke(domain.RevokeApprovalCancelled, "principal cancelled active action")
	if b.journal != nil {
		b.journal.ClearOnEpochChange(ev.NewEpoch)
	}
	targetCancel()

	b.dispatchMu.Lock()
	cleanupErr := b.ledger.ReleaseOwned(ev.NewEpoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	b.dispatchMu.Unlock()

	confirmed := cleanupErr == nil
	b.mu.Lock()
	if finalRec, ok := b.actions[actionID]; ok {
		switch finalRec.outcome {
		case domain.OutcomeUnknown, domain.OutcomeSubmitted, domain.OutcomeVerified:
			confirmed = false
		}
	}
	b.mu.Unlock()
	return confirmed, ev.NewEpoch, cleanupErr
}

func validWriterRole(role domain.PrincipalRole) bool {
	switch role {
	case domain.RoleRuntime, domain.RoleMCP:
		return true
	default:
		// RoleUI (read-only cmd/dive), RoleApproval, and RoleSupervisor NEVER hold write leases (ADR-0003).
		return false
	}
}
