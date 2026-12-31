package classic

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// UnresolvedSideEffectFailure records a failed or unconfirmed side-effect action that must be
// explicitly retried and verified (or cleared by a user goal update) before done=true is accepted.
type UnresolvedSideEffectFailure struct {
	ActionKind        string `json:"action_kind"`
	TargetFingerprint string `json:"target_fingerprint,omitempty"`
	Reason            string `json:"reason,omitempty"`
	FailedAtStep      int    `json:"failed_at_step"`
	RecoveryMode      string `json:"recovery_mode,omitempty"`
}

func cloneUnresolvedSideEffectFailure(u *UnresolvedSideEffectFailure) *UnresolvedSideEffectFailure {
	if u == nil {
		return nil
	}
	cp := *u
	return &cp
}

// CheckpointState captures a serializable, fail-closed execution checkpoint.
// ResumeFromCheckpoint refuses to resume whenever HasAmbiguousPending is true or any
// transcript step is unverified-submitted, pending, or unknown (Codex P0-3).
type CheckpointState struct {
	SchemaVersion                int                          `json:"schema_version,omitempty"`
	TaskID                       string                       `json:"task_id"`
	Prompt                       string                       `json:"prompt"`
	NextSeq                      int                          `json:"next_seq"`
	Transcript                   []StepTranscript             `json:"transcript"`
	HasAmbiguousPending          bool                         `json:"has_ambiguous_pending"`
	SafeToResume                 bool                         `json:"safe_to_resume"`
	ConsecutiveUnchanged         int                          `json:"consecutive_unchanged,omitempty"`
	SameActionUnchanged          int                          `json:"same_action_unchanged,omitempty"`
	LastUnchangedActionKey       string                       `json:"last_unchanged_action_key,omitempty"`
	LastUnconfirmedTextKey       string                       `json:"last_unconfirmed_text_key,omitempty"`
	LastUnconfirmedTextWindowID  string                       `json:"last_unconfirmed_text_window_id,omitempty"`
	LastUnconfirmedTextTargetRev uint64                       `json:"last_unconfirmed_text_target_rev,omitempty"`
	AntiRepeatAdvisory           string                       `json:"anti_repeat_advisory,omitempty"`
	LastOpenedBrowser            string                       `json:"last_opened_browser,omitempty"`
	DoneRejections               int                          `json:"done_rejections,omitempty"`
	ReflectorCalls               int                          `json:"reflector_calls,omitempty"`
	VerifiedMutatingSteps        int                          `json:"verified_mutating_steps,omitempty"`
	TotalImageBytesSent          int64                        `json:"total_image_bytes_sent,omitempty"`
	UniqueImagesSent             int                          `json:"unique_images_sent,omitempty"`
	ConversationMode             string                       `json:"conversation_mode,omitempty"`
	ReflectMode                  string                       `json:"reflect_mode,omitempty"`
	UnresolvedSideEffectFailure  *UnresolvedSideEffectFailure `json:"unresolved_side_effect_failure,omitempty"`
}

// ValidateForResume fails closed if checkpoint metadata is invalid, NextSeq regresses below
// any recorded step Seq, or any step has unknown/corrupt/unverified OS state (Codex P0-3, Pi Shard 2 P1-3).
func (c CheckpointState) ValidateForResume() error {
	if c.SchemaVersion < 0 || c.SchemaVersion > CheckpointSchemaVersion {
		return fmt.Errorf("classic: unsupported checkpoint schema_version %d", c.SchemaVersion)
	}
	if strings.TrimSpace(c.TaskID) == "" || strings.TrimSpace(c.Prompt) == "" || c.NextSeq < 1 {
		return errors.New("classic: invalid checkpoint metadata")
	}
	if c.HasAmbiguousPending || !c.SafeToResume {
		return ErrCheckpointAmbiguousPending
	}
	if c.ConsecutiveUnchanged < 0 || c.SameActionUnchanged < 0 {
		return ErrCheckpointAmbiguousPending
	}
	if c.DoneRejections < 0 || c.ReflectorCalls < 0 || c.VerifiedMutatingSteps < 0 ||
		c.TotalImageBytesSent < 0 || c.UniqueImagesSent < 0 {
		return ErrCheckpointAmbiguousPending
	}
	if cm := strings.ToLower(strings.TrimSpace(c.ConversationMode)); cm != "" &&
		cm != config.PlannerConversationPrefixCache && cm != config.PlannerConversationSingleTurn {
		return fmt.Errorf("classic: invalid checkpoint conversation_mode %q", c.ConversationMode)
	}
	if rm := strings.ToLower(strings.TrimSpace(c.ReflectMode)); rm != "" &&
		rm != config.PlannerReflectSmart && rm != config.PlannerReflectAlways && rm != config.PlannerReflectOff {
		return fmt.Errorf("classic: invalid checkpoint reflect_mode %q", c.ReflectMode)
	}
	maxSeq := 0
	for _, st := range c.Transcript {
		if st.Seq <= 0 || st.Seq <= maxSeq {
			return ErrCheckpointAmbiguousPending
		}
		maxSeq = st.Seq
		switch st.Outcome {
		case "verified":
			if !st.Verified {
				return ErrCheckpointAmbiguousPending
			}
		case "submitted":
			if !st.Verified {
				return ErrCheckpointAmbiguousPending
			}
		case outcomeSubmittedNoVisualDelta:
			// Completed Broker dispatch cleanly with valid post-action observation and zero visual delta;
			// never allow forged Verified=true or non-click ActionKind on a no-delta step.
			if st.Verified || !isDiscretePointerClick(domain.ActionKind(st.ActionKind)) {
				return ErrCheckpointAmbiguousPending
			}
		case outcomeSubmittedSoftUnchanged:
			// Scroll and text soft-unchanged steps completed Broker dispatch with valid post-action
			// observation and no confirmed change; strictly unverified.
			if st.Verified || (domain.ActionKind(st.ActionKind) != domain.ActionScroll && domain.ActionKind(st.ActionKind) != domain.ActionText) {
				return ErrCheckpointAmbiguousPending
			}
		case "rejected", "failed":
			// Safely unexecuted or definitively failed prior steps are non-ambiguous.
		default:
			// Fail closed on "unknown", "not_started", empty, or unrecognized/corrupt outcome values!
			return ErrCheckpointAmbiguousPending
		}
	}
	if maxSeq > 0 && c.NextSeq <= maxSeq {
		return ErrCheckpointAmbiguousPending
	}
	if len(c.Transcript) > 0 {
		lastOutcome := c.Transcript[len(c.Transcript)-1].Outcome
		if lastOutcome == outcomeSubmittedNoVisualDelta || lastOutcome == outcomeSubmittedSoftUnchanged {
			if c.ConsecutiveUnchanged < 1 || strings.TrimSpace(c.LastUnchangedActionKey) == "" {
				return ErrCheckpointAmbiguousPending
			}
		}
	}
	if c.LastUnconfirmedTextKey != "" {
		if !strings.HasPrefix(c.LastUnconfirmedTextKey, "text-unconfirmed:") {
			return errors.New("classic: invalid checkpoint last_unconfirmed_text_key prefix")
		}
		digest := strings.TrimPrefix(c.LastUnconfirmedTextKey, "text-unconfirmed:")
		if len(digest) != 64 {
			return errors.New("classic: invalid checkpoint last_unconfirmed_text_key digest length")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return fmt.Errorf("classic: invalid checkpoint last_unconfirmed_text_key digest: %w", err)
		}
	}
	if strings.TrimSpace(c.LastOpenedBrowser) != "" {
		if _, err := domain.ValidateOpenURLBrowserTarget(c.LastOpenedBrowser, runtime.GOOS); err != nil {
			return fmt.Errorf("classic: invalid checkpoint last_opened_browser: %w", err)
		}
	}
	if c.UnresolvedSideEffectFailure != nil {
		if strings.TrimSpace(c.UnresolvedSideEffectFailure.ActionKind) == "" || c.UnresolvedSideEffectFailure.FailedAtStep < 0 {
			return errors.New("classic: invalid checkpoint unresolved_side_effect_failure")
		}
	}
	return nil
}

// PendingStepIntent is persisted BEFORE calling ActionProposer.Propose (Codex P0-2).
type PendingStepIntent struct {
	TaskID     string
	Seq        int
	ActionID   string
	Epoch      uint64
	ActionKind string
	Summary    string
}

// StepPersistence records step intents and post-dispatch verification status without coupling
// internal/engine/classic to internal/store or internal/broker (Codex P0-2 & P1-6).
type StepPersistence interface {
	RecordPendingStep(ctx context.Context, intent PendingStepIntent) error
	FinalizeStep(ctx context.Context, taskID, actionID string, outcome domain.Outcome, verified bool, latencyMS float64) error
}

func sanitizeSurfaceDiagField(raw string, maxChars int) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxChars))
	n := 0
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if n >= maxChars {
			break
		}
		b.WriteRune(r)
		n++
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return "-"
	}
	return s
}

func formatSanitizedSurfaceDiag(win domain.WindowIdentity) string {
	return fmt.Sprintf("(os=%s app=%s window=%s pid=%d integrity=%d)",
		runtime.GOOS,
		sanitizeSurfaceDiagField(win.AppID, 48),
		sanitizeSurfaceDiagField(win.WindowID, 48),
		win.PID,
		int(win.Integrity),
	)
}

type resumeAntiRepeatState struct {
	consecutiveUnchanged         int
	sameActionUnchanged          int
	lastUnchangedActionKey       string
	lastUnconfirmedTextKey       string
	lastUnconfirmedTextWindowID  string
	lastUnconfirmedTextTargetRev uint64
	antiRepeatAdvisory           string
	lastOpenedBrowser            string
	doneRejections               int
	reflectorCalls               int
	verifiedMutatingSteps        int
	totalImageBytesSent          int64
	uniqueImagesSent             int
	unresolvedSideEffectFailure  *UnresolvedSideEffectFailure
	cp                           CheckpointState
}

func sanitizeSideEffectErrSummary(raw string) string {
	clean := strings.ToValidUTF8(strings.TrimSpace(raw), "")
	clean = milestoneURLRe.ReplaceAllStringFunc(clean, sanitizeMilestoneURL)
	clean = telemetry.RedactString(clean)
	clean = sanitizePlannerText(clean)
	return truncateRunesEllipsis(clean, 200)
}

func outcomeLabel(o domain.Outcome) string {
	switch o {
	case domain.OutcomeNotStarted:
		return "not_started"
	case domain.OutcomeSubmitted:
		return "submitted"
	case domain.OutcomeVerified:
		return "verified"
	case domain.OutcomeRejected:
		return "rejected"
	case domain.OutcomeFailed:
		return "failed"
	case domain.OutcomeUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

func interruptedTextNote(act domain.Action, propRes domain.ActionResult, propErr error) string {
	if act.Kind != domain.ActionText {
		return ""
	}
	interrupted := propRes.ProgressUnconfirmed || (propRes.DispatchedRunes > 0 && propRes.Outcome != domain.OutcomeVerified && (propErr != nil || propRes.Outcome != domain.OutcomeSubmitted))
	if !interrupted {
		return ""
	}
	return fmt.Sprintf("text input interrupted after ~%d runes (unconfirmed); inspect target field on screen before typing remaining characters", propRes.DispatchedRunes)
}
