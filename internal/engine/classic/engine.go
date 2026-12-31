package classic

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

const (
	defaultMaxSteps               = 15
	maxProgressStepBonus          = 10
	progressExtensionIncrement    = 2
	defaultMaxConsecutiveRefusals = 3
	maxAllowedRefusalLimit        = 5
	defaultUnchangedScreenLimit   = 3
	maxAllowedUnchangedLimit      = 5
	maxConsecutivePureWaits       = 2
	maxConsecutiveOscillations    = 2
	unchangedBucketDeltaThreshold = 8
	defaultInterStepSettleDelay   = 80 * time.Millisecond
	defaultPostScrollSettleDelay  = 170 * time.Millisecond
	postScrollMotionGuardWindow   = 1500 * time.Millisecond
	postScrollMotionGuardTimeout  = 120 * time.Millisecond
	postScrollMotionGuardInterval = 25 * time.Millisecond
	highMotionMeanBucketDelta     = 18
	highMotionMaxBucketDelta      = 36
	maxPlannerAXElements          = 48
	maxSchemaRepairRetries        = 2
	maxPreDispatchDriftRetries    = 3
	preDispatchDriftRetryDelay    = 250 * time.Millisecond
	quietPeriodYieldPollSlice     = 50 * time.Millisecond
	humanInputYieldedAdvisoryText = "[HUMAN_INPUT_YIELDED: The user briefly interacted with the desktop; screen state may have changed. Re-evaluate from the fresh screenshot and continue toward the goal.]"
	outcomeSubmittedNoVisualDelta = "submitted_no_visual_delta"
	outcomeSubmittedSoftUnchanged = "submitted_soft_unchanged"
	unchangedLevel1AdvisoryText   = "Reflection [Level 1/3]: Interior screen appeared visually unchanged after the previous verified step; do NOT repeat the same coordinates — try inspect_roi (2x zoom), wait (for page load/animation), a keyboard shortcut, scrolling, verifying window focus, or ask the user for clarification."
	sameActionAdvisoryText        = "Reflection [Level 2/3]: Exact previous action produced zero screen change; DO NOT repeat the same click/scroll/key — try inspect_roi (2x zoom), wait (for loading/animation), a keyboard shortcut, scrolling, switching window focus, open_url/open_app, or ask clarify_question"
	oscillationReflectionHint     = "Reflection [Oscillation Detected]: Recent actions repeated in an A-A-A or A-B-A-B loop without completing the goal. DO NOT repeat the same coordinates or toggle between the same two actions; try inspect_roi (2x zoom), wait (for loading/animation), a keyboard shortcut, scrolling, or switching window focus."
	somPlannerJPEGQuality         = 88
	maxTwoFrameMotionDT           = 5 * time.Second
	motionLeadCaptureRadiusPx     = 72.0
	motionLeadMinConfidence       = 0.35
)

var (
	// ErrCheckpointAmbiguousPending fails closed when resuming a checkpoint containing
	// any unverified submitted, pending, or unknown action step (Codex P0-3).
	ErrCheckpointAmbiguousPending = errors.New("classic: cannot resume checkpoint with pending, submitted-unverified, or unknown steps (fail-closed)")

	errEpochRevokedDuringCapture = errors.New("classic: execution epoch revoked during post-scroll settle guard")
)

// RunStatus classifies the terminal or paused state of a Classic Engine execution run.
type RunStatus string

const (
	RunCompleted                 RunStatus = "completed"
	RunPausedApproval            RunStatus = "paused_approval"
	RunPausedClarification       RunStatus = "paused_clarification"
	RunPausedConsecutiveRefusals RunStatus = "paused_consecutive_refusals"
	RunPausedUnchangedScreen     RunStatus = "paused_unchanged_screen"
	RunPausedUnverified          RunStatus = "paused_unverified"
	RunPausedMaxSteps            RunStatus = "paused_max_steps"
	RunPausedUnknown             RunStatus = "paused_unknown"
	RunPausedPrivacy             RunStatus = "paused_privacy_or_exclusion"
	RunPausedRejected            RunStatus = "paused_rejected"
	RunStoppedEpoch              RunStatus = "stopped_epoch"
	RunFailed                    RunStatus = "failed"
)

// PostVerifier evaluates whether a freshly captured post-action observation confirms the intended
// effect of an OutcomeSubmitted OS action (Codex P0-2 & P1-1).
type PostVerifier func(ctx context.Context, before, after domain.ObservationSnapshot, act domain.Action) (verified bool, detail string)

// PostVerifyResult carries structured post-action verification outcome, optional async-resampled
// observation snapshot, and whether a single non-high-risk discrete pointer click may take the
// checkpoint-safe soft-unchanged recovery turn.
type PostVerifyResult struct {
	OK             bool
	SoftUnchanged  bool
	Detail         string
	LatestSnapshot *domain.ObservationSnapshot
}

// PostVerifierEx extends PostVerifier with structured async-resample snapshot return and
// soft-unchanged recovery signaling. When non-nil, PostVerifierEx takes precedence over PostVerifier.
type PostVerifierEx func(ctx context.Context, before, after domain.ObservationSnapshot, act domain.Action) PostVerifyResult

// FocusedContext carries non-sensitive focused control metadata and optional user-selected text.
// Password/secure controls and sensitive windows are excluded before populating this struct.
type FocusedContext struct {
	Role         string
	Name         string
	Bounds       domain.Rect
	SelectedText string
}

// Config configures a pure-Go Classic discrete observe->plan->propose->verify engine.
type Config struct {
	SessionID              string
	PrincipalID            string
	PrincipalRole          domain.PrincipalRole
	ShareMode              domain.ShareMode
	AuthorizedDisplayIDs   []string
	StartSeq               int // Optional starting logical step sequence (default 1; advances on explicit resume).
	MaxSteps               int
	MaxConsecutiveRefusals int // Circuit breaker for consecutive unsubmitted planner refusals (default 3, max 5).
	UnchangedScreenLimit   int // Pause after N consecutive verified steps with unchanged interior screen (default 2, max 5).
	Observer               ports.Observer
	Proposer               ports.ActionProposer
	Planner                Planner
	Decider                decision.Engine
	Steps                  StepPersistence
	PostVerifier           PostVerifier
	PostVerifierEx         PostVerifierEx
	ExclusionHealthy       func() bool
	Epochs                 *domain.EpochController
	EpochCheck             func(expectedEpoch uint64) bool // Optional remote broker epoch check (Codex P1-7).
	QuietRemainingFn       func() time.Duration            // Optional live human-input quiet-period remaining duration for cooperative yielding.
	Clocks                 *telemetry.SixClockTracker
	GroundingMode          string
	VLMGrounder            grounding.VLMResolver
	AXElementsFn           func(ctx context.Context, pid int) []grounding.Element
	AXSnapshotFn           func(ctx context.Context, pid int) (elements []grounding.Element, truncated bool) // Preferred over AXElementsFn so Truncated propagates fail-closed (Pi Shard 2 P1-1).
	FocusedContextFn       func(ctx context.Context, pid int) *FocusedContext                                // Optional non-sensitive focused element & selected text reader.
	CursorPointFn          func() (domain.Point, bool)                                                       // Optional live read-only cursor position composited strictly onto the Planner JPEG copy.
	MaxImagesPerTask       int                                                                               // Optional per-task ceiling on screenshots passed to Planner (0 = unrestricted/planner-controlled).
	MaxImageBytesPerTask   int64                                                                             // Optional per-task byte ceiling on screenshots passed to Planner (0 = unrestricted/planner-controlled).
	Language               string                                                                            // Optional explicit UI output language code passed through to PlanRequest.Language.
	InterStepSettleDelay   time.Duration                                                                     // Default 80ms between micro-batch sub-actions after click/hotkey/focus_window/open_app/open_url; negative disables delay.
	PostScrollSettleDelay  time.Duration                                                                     // Default 170ms after ActionScroll before next capture; negative disables delay.
	AllowSensitiveTargets  bool                                                                              // Allows observing/driving sensitive/secure-input targets in unattended full_auto VM mode (lockscreens remain blocked).
	UserPointer            *domain.Point                                                                     // Optional cursor position captured at PTT start; injected strictly on StepSeq == 1 for deictic disambiguation.
	RedInk                 *domain.RedInkAnnotation                                                          // Optional user-drawn red-ink annotation (composited in-memory strictly on StepSeq == 1).
	SkillGuidanceFn        func(activeWin domain.WindowIdentity, prompt string) string                       // Optional bounded non-authoritative built-in starter skill matcher.
	ConversationMode       string                                                                            // "" / "prefix_cache" (default) or "single_turn".
	ReflectMode            string                                                                            // "" / "smart" (default), "always", or "off".
	MaxInPrefixImages      int                                                                               // Default 2, clamped to [1, 6].
	PrefixMaxInputTokens   int                                                                               // Optional context token cap for prefix compaction (default DefaultPrefixMaxInputTokens).
	UserInstructions       string                                                                            // Optional task-static user instructions included verbatim in immutable prefix system prompt.
	WaitApproval           func(ctx context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error)
	OnProgress             func(stage string, step int, detail string)
	OnStage                func(stage string, step int, detail string)
	OnStreamPreHover       func(kind string, x, y float64, elemID int)
}

// RunResult summarizes a completed or safely paused Classic Engine run.
type RunResult struct {
	TaskID          string
	Status          RunStatus
	StepsRun        int
	Summary         string
	ClarifyQuestion string
	ChallengeID     string
	Detail          string
	Transcript      []StepTranscript
	Checkpoint      CheckpointState
	Metrics         *EngineMetrics `json:"metrics,omitempty"`
}

// Engine executes bounded discrete Computer Use loops strictly through SafetyBroker's
// ports.ActionProposer interface — NEVER holding direct OS input handles or SQLite handles.
type Engine struct {
	cfg            Config
	steerMu        sync.Mutex
	activePrompt   string
	goalVersion    int
	completedSteps []StepTranscript
}

// Steer updates the active goal mid-flight while preserving the list of already verified steps.
// Empty or whitespace-only instructions are ignored.
func (e *Engine) Steer(revisedInstruction string) {
	if e == nil {
		return
	}
	clean := strings.TrimSpace(revisedInstruction)
	if clean == "" {
		return
	}
	e.steerMu.Lock()
	e.activePrompt = clean
	e.goalVersion++
	e.steerMu.Unlock()
}

func (e *Engine) currentGoalSnapshot() (string, int) {
	if e == nil {
		return "", 1
	}
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	gv := e.goalVersion
	if gv <= 0 {
		gv = 1
	}
	return e.activePrompt, gv
}

func (e *Engine) currentGoalVersion() int {
	_, gv := e.currentGoalSnapshot()
	return gv
}

// ActivePrompt returns the current active task goal (reflecting any mid-flight Steer update).
func (e *Engine) ActivePrompt() string {
	p, _ := e.currentGoalSnapshot()
	return p
}

// CompletedStepsSummary returns a snapshot of all already verified steps preserved across steering.
func (e *Engine) CompletedStepsSummary() []StepTranscript {
	if e == nil {
		return nil
	}
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	return slices.Clone(e.completedSteps)
}

func (e *Engine) initSteerState(prompt string, priorTranscript []StepTranscript) {
	var verified []StepTranscript
	for _, st := range priorTranscript {
		if st.Verified || st.Outcome == "verified" {
			verified = append(verified, st)
		}
	}
	e.steerMu.Lock()
	e.activePrompt = strings.TrimSpace(prompt)
	e.goalVersion = 1
	e.completedSteps = verified
	e.steerMu.Unlock()
}

func (e *Engine) recordVerifiedStep(st StepTranscript) {
	e.steerMu.Lock()
	e.completedSteps = append(e.completedSteps, st)
	e.steerMu.Unlock()
}

// NewEngine validates required components and creates a fail-closed Classic Engine.
func NewEngine(cfg Config) (*Engine, error) {
	if strings.TrimSpace(cfg.SessionID) == "" {
		return nil, errors.New("classic: SessionID is required")
	}
	if cfg.Observer == nil {
		return nil, errors.New("classic: Observer is required")
	}
	if cfg.Proposer == nil {
		return nil, errors.New("classic: ActionProposer is required")
	}
	if cfg.Planner == nil {
		return nil, errors.New("classic: Planner is required")
	}
	if cfg.Decider == nil {
		cfg.Decider = decision.NewLocalDecider()
	}
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = defaultMaxSteps
	}
	if cfg.MaxConsecutiveRefusals <= 0 {
		cfg.MaxConsecutiveRefusals = defaultMaxConsecutiveRefusals
	}
	if cfg.MaxConsecutiveRefusals > maxAllowedRefusalLimit {
		cfg.MaxConsecutiveRefusals = maxAllowedRefusalLimit
	}
	if cfg.UnchangedScreenLimit <= 0 {
		cfg.UnchangedScreenLimit = defaultUnchangedScreenLimit
	}
	if cfg.UnchangedScreenLimit > maxAllowedUnchangedLimit {
		cfg.UnchangedScreenLimit = maxAllowedUnchangedLimit
	}
	if cfg.StartSeq <= 0 {
		cfg.StartSeq = 1
	}
	if cfg.InterStepSettleDelay == 0 {
		cfg.InterStepSettleDelay = defaultInterStepSettleDelay
	} else if cfg.InterStepSettleDelay < 0 {
		cfg.InterStepSettleDelay = 0
	}
	if cfg.PostScrollSettleDelay == 0 {
		cfg.PostScrollSettleDelay = defaultPostScrollSettleDelay
	} else if cfg.PostScrollSettleDelay < 0 {
		cfg.PostScrollSettleDelay = 0
	}
	if cfg.PrincipalRole == "" {
		cfg.PrincipalRole = domain.RoleRuntime
	}
	return &Engine{cfg: cfg}, nil
}

func (e *Engine) emitProgress(stage string, step int, detail string) {
	clean := sanitizePlannerText(detail)
	if e.cfg.OnProgress != nil {
		e.cfg.OnProgress(stage, step, clean)
	}
	if e.cfg.OnStage != nil {
		e.cfg.OnStage(stage, step, clean)
	}
}

func (e *Engine) currentEpoch(fallback uint64) uint64 {
	if e.cfg.Epochs != nil {
		return e.cfg.Epochs.Current()
	}
	return fallback
}

func (e *Engine) epochValid(epoch uint64) bool {
	if e.cfg.Epochs != nil && !e.cfg.Epochs.IsValid(epoch) {
		return false
	}
	if e.cfg.EpochCheck != nil && !e.cfg.EpochCheck(epoch) {
		return false
	}
	return true
}

func (e *Engine) captureSafeObservation(ctx context.Context, epoch uint64) (domain.ObservationSnapshot, error) {
	// Codex P1-4 & P1-7: refuse capture/upload whenever ShareMode is disabled, display scope is empty
	// for pinned modes, or capture-side self-exclusion health is unverified.
	if e.cfg.ShareMode == domain.ShareDisabled {
		return domain.ObservationSnapshot{}, errors.New("classic: screen sharing disabled (fail-closed)")
	}
	if (e.cfg.ShareMode == domain.SharePinnedDisplay || e.cfg.ShareMode == domain.ShareExplicitDisplays) &&
		len(e.cfg.AuthorizedDisplayIDs) == 0 {
		return domain.ObservationSnapshot{}, errors.New("classic: authorized display IDs required for pinned/explicit share mode")
	}
	if e.cfg.ExclusionHealthy != nil && !e.cfg.ExclusionHealthy() {
		return domain.ObservationSnapshot{}, errors.New("classic: capture self-exclusion unverified (fail-closed)")
	}

	tObs := time.Now()
	snap, err := e.cfg.Observer.Capture(ctx, ports.CaptureRequest{
		SessionID:            e.cfg.SessionID,
		Epoch:                epoch,
		ShareMode:            e.cfg.ShareMode,
		AuthorizedDisplayIDs: e.cfg.AuthorizedDisplayIDs,
	})
	telemetry.DefaultActionStageRecorder().Record(telemetry.StageObserve, time.Since(tObs))
	if err != nil {
		return domain.ObservationSnapshot{}, err
	}
	// Re-check ExclusionHealthy after capture in case Capture updated the live exclusion state machine (ZCode P1-2).
	if e.cfg.ExclusionHealthy != nil && !e.cfg.ExclusionHealthy() {
		return domain.ObservationSnapshot{}, errors.New("classic: capture self-exclusion degraded during frame capture (fail-closed)")
	}
	// Never transmit self-polluted, secure-input, sensitive-app, or elevated/unknown UIPI observations to models.
	if snap.SelfPolluted {
		return domain.ObservationSnapshot{}, errors.New("classic: self-polluted capture frame blocked from model upload")
	}
	if domain.IsOSLockscreenWindow(snap.ActiveWindow) ||
		(!e.cfg.AllowSensitiveTargets && (snap.ActiveWindow.IsSecureInput || snap.ActiveWindow.SensitiveApp)) {
		return domain.ObservationSnapshot{}, errors.New("classic: sensitive app or secure input blocked from model upload " + formatSanitizedSurfaceDiag(snap.ActiveWindow))
	}
	if snap.ActiveWindow.Integrity == domain.IntegrityUnknown || snap.ActiveWindow.Integrity >= domain.IntegrityHigh {
		return domain.ObservationSnapshot{}, errors.New("classic: unknown or elevated UIPI target blocked from model upload " + formatSanitizedSurfaceDiag(snap.ActiveWindow))
	}
	return snap, nil
}

// Run executes up to cfg.MaxSteps bounded iterations for taskID starting at startEpoch.
// It NEVER auto-retries OutcomeSubmitted (without fresh verification), OutcomeUnknown,
// ApprovalRequired, persistence failures, or epoch revocations (Codex P0-2, P0-3, P1-2, P2-3).
func (e *Engine) Run(ctx context.Context, taskID, prompt string, startEpoch uint64) (RunResult, error) {
	return e.runInternal(ctx, taskID, prompt, startEpoch, e.cfg.StartSeq, nil, nil)
}

// ResumeFromCheckpoint validates cp fail-closed before resuming from cp.NextSeq with prior transcript.
// Any checkpoint with pending, submitted-unverified, or unknown steps is rejected with ErrCheckpointAmbiguousPending.
func (e *Engine) ResumeFromCheckpoint(ctx context.Context, cp CheckpointState, startEpoch uint64) (RunResult, error) {
	if err := cp.ValidateForResume(); err != nil {
		return RunResult{
			TaskID:     cp.TaskID,
			Status:     RunPausedUnknown,
			Detail:     err.Error(),
			Transcript: slices.Clone(cp.Transcript),
			Checkpoint: cp,
		}, err
	}
	rs := &resumeAntiRepeatState{
		consecutiveUnchanged:         cp.ConsecutiveUnchanged,
		sameActionUnchanged:          cp.SameActionUnchanged,
		lastUnchangedActionKey:       cp.LastUnchangedActionKey,
		lastUnconfirmedTextKey:       cp.LastUnconfirmedTextKey,
		lastUnconfirmedTextWindowID:  cp.LastUnconfirmedTextWindowID,
		lastUnconfirmedTextTargetRev: cp.LastUnconfirmedTextTargetRev,
		antiRepeatAdvisory:           cp.AntiRepeatAdvisory,
		lastOpenedBrowser:            cp.LastOpenedBrowser,
		doneRejections:               cp.DoneRejections,
		reflectorCalls:               cp.ReflectorCalls,
		verifiedMutatingSteps:        cp.VerifiedMutatingSteps,
		totalImageBytesSent:          cp.TotalImageBytesSent,
		uniqueImagesSent:             cp.UniqueImagesSent,
		unresolvedSideEffectFailure:  cloneUnresolvedSideEffectFailure(cp.UnresolvedSideEffectFailure),
		cp:                           cp,
	}
	return e.runInternal(ctx, cp.TaskID, cp.Prompt, startEpoch, cp.NextSeq, cp.Transcript, rs)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
