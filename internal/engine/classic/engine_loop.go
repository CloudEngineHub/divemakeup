package classic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/media/redink"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func (e *Engine) runInternal(
	ctx context.Context,
	taskID, prompt string,
	startEpoch uint64,
	startSeq int,
	priorTranscript []StepTranscript,
	resumeState *resumeAntiRepeatState,
) (RunResult, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(prompt) == "" {
		return RunResult{TaskID: taskID, Status: RunFailed}, errors.New("classic: taskID and prompt are required")
	}
	if startEpoch == 0 {
		startEpoch = e.currentEpoch(1)
	}
	if startSeq <= 0 {
		startSeq = 1
	}
	res := RunResult{
		TaskID:     taskID,
		Transcript: slices.Clone(priorTranscript),
	}
	e.initSteerState(prompt, priorTranscript)
	lastPromptSeen, lastSeenGoalVer := e.currentGoalSnapshot()

	conversationMode := normalizeConversationMode(e.cfg.ConversationMode)
	reflectMode := normalizeReflectMode(e.cfg.ReflectMode)
	prefixPlanner, hasPrefixPlanner := e.cfg.Planner.(PrefixPlanner)
	usePrefix := conversationMode == config.PlannerConversationPrefixCache && hasPrefixPlanner
	metrics := &EngineMetrics{
		ConversationMode: conversationMode,
		ReflectMode:      reflectMode,
	}
	res.Metrics = metrics

	var prefixMem *SharedPrefixMemory
	var prefixTarget PlannerTargetKey
	var prevToolUseID string
	var prevToolTarget PlannerTargetKey
	goalAnchorText := buildGoalAnchorText(taskID, prompt, e.cfg.Language)
	doneRejections := 0
	extraDoneLoopMargin := 0
	lastReflectMutatingStep := 0
	uniqueImgOffset := 0
	uniqueImgHashes := make(map[[32]byte]struct{})
	plannerImagesSent := 0
	var plannerImageBytesSent int64
	taskStartMono := time.Now()
	var lastPlannerRTTMS int64
	var hasHeldInput bool
	var lastLandingPt *domain.Point
	var lastLandingWinID string
	var nextWaitMotionMeta waitMotionMeta
	var pendingHistExtraImg []byte
	var prevMotionImg image.Image
	var prevMotionCapturedAt time.Time
	var prevMotionMono time.Time
	var prevMotionWindowID string
	var prevMotionDisplayRev uint64
	var prevMotionDispSig string

	if resumeState != nil {
		doneRejections = resumeState.doneRejections
		metrics.ReflectorCalls = resumeState.reflectorCalls
		metrics.VerifiedMutatingSteps = resumeState.verifiedMutatingSteps
		metrics.TotalImageBytesSent = resumeState.totalImageBytesSent
		plannerImageBytesSent = resumeState.totalImageBytesSent
		uniqueImgOffset = resumeState.uniqueImagesSent
		metrics.UniqueImagesSent = uniqueImgOffset
		plannerImagesSent = uniqueImgOffset
		lastReflectMutatingStep = resumeState.verifiedMutatingSteps
		goalAnchorText = buildGoalAnchorText(resumeState.cp.TaskID, resumeState.cp.Prompt, e.cfg.Language)
	}
	if usePrefix {
		prefixTarget = normalizePlannerTargetKey(prefixPlanner.TargetKey())
		sysPrompt := ImmutablePrefixSystemPrompt(config.FormatUserInstructionsPromptSection(e.cfg.UserInstructions))
		prefixMem = NewSharedPrefixMemory(sysPrompt, PrefixMemoryConfig{
			MaxInputTokens:    e.cfg.PrefixMaxInputTokens,
			MaxInPrefixImages: e.cfg.MaxInPrefixImages,
			Protocol:          prefixTarget.Protocol,
		})
		if resumeState != nil {
			for _, rt := range buildResumeColdStartTurns(resumeState.cp, e.cfg.Language) {
				prefixMem.AppendTurn(rt, false)
			}
		} else {
			prefixMem.AppendTurn(PrefixTurn{
				Role:        PrefixRoleUser,
				Kind:        TurnKindGoalAnchor,
				GoalVersion: lastSeenGoalVer,
				Pinned:      true,
				Text:        goalAnchorText,
			}, false)
		}
		metrics.PrefixEpoch = prefixMem.PrefixEpoch()
	}
	syncMetrics := func() {
		if prefixMem != nil {
			metrics.PrefixCompactions = prefixMem.CompactionEvents()
			metrics.PrefixEpoch = prefixMem.PrefixEpoch()
		} else {
			metrics.UniqueImagesSent = plannerImagesSent
			metrics.TotalImageBytesSent = plannerImageBytesSent
		}
		res.Metrics = metrics
	}
	trackUniqueFrame := func(raw []byte) {
		if len(raw) == 0 {
			return
		}
		h := sha256.Sum256(raw)
		if _, exists := uniqueImgHashes[h]; !exists {
			uniqueImgHashes[h] = struct{}{}
			metrics.UniqueImagesSent = uniqueImgOffset + len(uniqueImgHashes)
			plannerImagesSent = metrics.UniqueImagesSent
		}
	}
	handleTargetSwitch := func(actualTarget PlannerTargetKey) {
		nt := normalizePlannerTargetKey(actualTarget)
		if nt.IsZero() {
			return
		}
		if !prefixTarget.IsZero() && !nt.Equal(prefixTarget) {
			if usePrefix && prefixMem != nil {
				prefixMem.ResetToColdSummary(goalAnchorText)
				prefixMem.SetProtocol(nt.Protocol)
			}
			prevToolUseID = ""
			prevToolTarget = PlannerTargetKey{}
			syncMetrics()
		}
		prefixTarget = nt
	}
	enforceWireImageBudget := func(curOmit bool, activeRawBytes int64) (bool, bool) {
		if curOmit {
			if usePrefix && prefixMem != nil {
				prefixMem.StripHistoricalImages()
				syncMetrics()
			}
			return true, false
		}
		if e.cfg.MaxImageBytesPerTask <= 0 {
			return false, false
		}
		activeB64 := base64EncodedBytes(activeRawBytes)
		var histB64 int64
		if usePrefix && prefixMem != nil {
			histB64 = prefixMem.InPrefixBase64ImageBytes()
		}
		if plannerImageBytesSent+histB64+activeB64 <= e.cfg.MaxImageBytesPerTask {
			return false, false
		}
		if usePrefix && prefixMem != nil && histB64 > 0 {
			prefixMem.StripHistoricalImages()
			syncMetrics()
			if plannerImageBytesSent+activeB64 <= e.cfg.MaxImageBytesPerTask {
				return false, false
			}
		}
		return true, true
	}
	calcRemainingImageBytes := func() int64 {
		if e.cfg.MaxImageBytesPerTask <= 0 {
			return 0
		}
		rem := e.cfg.MaxImageBytesPerTask - plannerImageBytesSent
		if rem <= 0 {
			return -1
		}
		return rem
	}
	recordMetaForCall := func(meta PrefixCallMeta, callErr error, activeImg []byte, omitScreenshot bool, extraImgs ...[]byte) {
		hasUsageOrWire := callErr == nil || meta.PromptTokens > 0 || meta.OutputTokens > 0 || meta.WireImageBytes > 0 || meta.ImagesInWire > 0
		if !hasUsageOrWire {
			return
		}
		recordPrefixCallMeta(metrics, meta)
		plannerImageBytesSent = metrics.TotalImageBytesSent
		if !omitScreenshot && len(activeImg) > 0 && (meta.ImagesInWire > 0 || (callErr == nil && meta.WireImageBytes > 0)) {
			trackUniqueFrame(activeImg)
			if meta.ImagesInWire >= 2 {
				for _, ei := range extraImgs {
					if len(ei) > 0 {
						trackUniqueFrame(ei)
					}
				}
			}
		}
		if !meta.Target.IsZero() {
			handleTargetSwitch(meta.Target)
		}
	}
	var unresolvedFailure *UnresolvedSideEffectFailure
	sideEffectDoneRejections := 0
	if resumeState != nil && resumeState.unresolvedSideEffectFailure != nil {
		unresolvedFailure = cloneUnresolvedSideEffectFailure(resumeState.unresolvedSideEffectFailure)
	}
	recordUnresolvedFailureWithMode := func(act domain.Action, prop domain.ActionProposal, winID string, stepSeq int, reason, recoveryMode string) {
		if !isSideEffectActionKind(act.Kind) {
			return
		}
		unresolvedFailure = &UnresolvedSideEffectFailure{
			ActionKind:        string(act.Kind),
			TargetFingerprint: actionTargetFingerprint(act, prop, winID),
			Reason:            sanitizeSideEffectErrSummary(reason),
			FailedAtStep:      stepSeq,
			RecoveryMode:      recoveryMode,
		}
		sideEffectDoneRejections = 0
	}
	recordUnresolvedFailure := func(act domain.Action, prop domain.ActionProposal, winID string, stepSeq int, reason string) {
		recordUnresolvedFailureWithMode(act, prop, winID, stepSeq, reason, "")
	}
	clearUnresolvedFailureIfMatched := func(act domain.Action, prop domain.ActionProposal, winID string) {
		if unresolvedFailure == nil || act.Kind == domain.ActionWait {
			return
		}
		if actionMatchesUnresolvedFailure(*unresolvedFailure, act, prop, winID) {
			unresolvedFailure = nil
			sideEffectDoneRejections = 0
		}
	}
	syncGoalUpdateSnapshot := func(snapPrompt string, snapGoalVer int) (changed bool, curPrompt string, curGoalVer int) {
		curPrompt = snapPrompt
		if curPrompt == "" {
			curPrompt = prompt
		}
		curGoalVer = snapGoalVer
		if curGoalVer != lastSeenGoalVer || curPrompt != lastPromptSeen {
			changed = true
			if usePrefix && prefixMem != nil {
				prefixMem.AppendGoalUpdate(curGoalVer, curPrompt)
				syncMetrics()
			}
			doneRejections = 0
			unresolvedFailure = nil
			sideEffectDoneRejections = 0
			lastSeenGoalVer = curGoalVer
			lastPromptSeen = curPrompt
		}
		return changed, curPrompt, curGoalVer
	}
	syncGoalUpdate := func() (changed bool, curPrompt string, curGoalVer int) {
		snapPrompt, snapGoalVer := e.currentGoalSnapshot()
		return syncGoalUpdateSnapshot(snapPrompt, snapGoalVer)
	}

	consecutiveRefusals := 0
	consecutiveDriftRetries := 0
	consecutiveUnchanged := 0
	sameActionUnchanged := 0
	lastUnchangedActionKey := ""
	advisoryHint := ""
	textInterruptNotePending := ""
	softUnchangedAntiRepeatActive := false
	lastUnconfirmedTextKey := ""
	lastUnconfirmedTextWindowID := ""
	lastUnconfirmedTextTargetRev := uint64(0)
	clearUnconfirmedTextGuard := func() {
		lastUnconfirmedTextKey = ""
		lastUnconfirmedTextWindowID = ""
		lastUnconfirmedTextTargetRev = 0
	}
	lastOpenedBrowser := ""
	if resumeState != nil {
		consecutiveUnchanged = resumeState.consecutiveUnchanged
		sameActionUnchanged = resumeState.sameActionUnchanged
		lastUnchangedActionKey = resumeState.lastUnchangedActionKey
		lastUnconfirmedTextKey = resumeState.lastUnconfirmedTextKey
		lastUnconfirmedTextWindowID = resumeState.lastUnconfirmedTextWindowID
		lastUnconfirmedTextTargetRev = resumeState.lastUnconfirmedTextTargetRev
		advisoryHint = resumeState.antiRepeatAdvisory
		if strings.TrimSpace(resumeState.lastOpenedBrowser) != "" {
			if b, err := domain.ValidateOpenURLBrowserTarget(resumeState.lastOpenedBrowser, runtime.GOOS); err == nil {
				lastOpenedBrowser = b
			}
		}
		if consecutiveUnchanged > 0 && strings.TrimSpace(lastUnchangedActionKey) != "" &&
			((len(priorTranscript) > 0 && priorTranscript[len(priorTranscript)-1].Outcome == outcomeSubmittedNoVisualDelta) ||
				strings.TrimSpace(advisoryHint) != "") {
			softUnchangedAntiRepeatActive = true
		}
	}

	commitOpenedBrowser := func(act domain.Action, explicitBrowser string) {
		switch act.Kind {
		case domain.ActionOpenApp:
			if b, err := domain.ValidateOpenURLBrowserTarget(act.Text, runtime.GOOS); err == nil {
				lastOpenedBrowser = b
			}
		case domain.ActionOpenURL:
			if explicitBrowser != "" {
				lastOpenedBrowser = explicitBrowser
			}
		}
	}

	nextSeq := startSeq
	buildCheckpoint := func(ambiguous bool, safe bool) CheckpointState {
		syncMetrics()
		curPrompt, _ := e.currentGoalSnapshot()
		if curPrompt == "" {
			curPrompt = prompt
		}
		return CheckpointState{
			SchemaVersion:                CheckpointSchemaVersion,
			TaskID:                       taskID,
			Prompt:                       curPrompt,
			NextSeq:                      nextSeq,
			Transcript:                   slices.Clone(res.Transcript),
			HasAmbiguousPending:          ambiguous,
			SafeToResume:                 safe && !ambiguous,
			ConsecutiveUnchanged:         consecutiveUnchanged,
			SameActionUnchanged:          sameActionUnchanged,
			LastUnchangedActionKey:       lastUnchangedActionKey,
			LastUnconfirmedTextKey:       lastUnconfirmedTextKey,
			LastUnconfirmedTextWindowID:  lastUnconfirmedTextWindowID,
			LastUnconfirmedTextTargetRev: lastUnconfirmedTextTargetRev,
			AntiRepeatAdvisory:           advisoryHint,
			LastOpenedBrowser:            lastOpenedBrowser,
			DoneRejections:               doneRejections,
			ReflectorCalls:               metrics.ReflectorCalls,
			VerifiedMutatingSteps:        metrics.VerifiedMutatingSteps,
			TotalImageBytesSent:          metrics.TotalImageBytesSent,
			UniqueImagesSent:             metrics.UniqueImagesSent,
			ConversationMode:             conversationMode,
			ReflectMode:                  reflectMode,
			UnresolvedSideEffectFailure:  cloneUnresolvedSideEffectFailure(unresolvedFailure),
		}
	}

	// Zero-LLM desktop micro-command fast-path on fresh task start.
	// If a speculative open_app micro-command fails strictly because no local desktop application
	// with that name is installed (zero OS side effects), fall back seamlessly to either its known
	// hybrid web URL or the full Classic LLM Planner loop instead of aborting at step 1/12.
	stepCeiling := e.cfg.MaxSteps
	if len(priorTranscript) == 0 && startSeq == 1 {
		if microAct, doneSummary, ok := MatchDesktopMicroCommand(prompt, runtime.GOOS); ok {
			microRes, fallbackToPlanner, microErr := e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, startSeq, microAct, doneSummary, resolvedAXTargetMeta{}, &res, &nextSeq, buildCheckpoint, commitOpenedBrowser)
			if !fallbackToPlanner {
				return microRes, microErr
			}
			startSeq = nextSeq
			stepCeiling = e.cfg.MaxSteps + res.StepsRun
			recordUnresolvedFailureWithMode(microAct, domain.ActionProposal{Action: microAct}, "", max(nextSeq-1, 1), fmt.Sprintf("%s %q not found", microAct.Kind, microAct.Text), "missing_local_app")
			advisoryHint = fmt.Sprintf(
				"Local desktop application %q is not installed on this computer; fulfill the user's goal via open_url (if %q is a website or web service) or another appropriate desktop action instead of open_app.",
				microAct.Text,
				microAct.Text,
			)
		} else if hoverTarget, hoverHint, ok := MatchHoverTargetCommand(prompt); ok && (e.cfg.AXSnapshotFn != nil || e.cfg.AXElementsFn != nil) {
			if hoverRes, handled, hoverErr := e.tryRunAXHoverFastPath(ctx, taskID, prompt, startEpoch, startSeq, hoverTarget, hoverHint, &res, &nextSeq, buildCheckpoint, commitOpenedBrowser); handled {
				return hoverRes, hoverErr
			}
		} else if clickTarget, clickKind, ok := MatchNamedControlClickCommand(prompt); ok && (e.cfg.AXSnapshotFn != nil || e.cfg.AXElementsFn != nil) {
			if clickRes, handled, clickErr := e.tryRunAXNamedClickFastPath(ctx, taskID, prompt, startEpoch, startSeq, clickTarget, clickKind, &res, &nextSeq, buildCheckpoint, commitOpenedBrowser); handled {
				return clickRes, clickErr
			}
		}
	}
	var lastProgressDigest screenPerceptualDigest
	var hasLastProgressDigest bool
	var hasLastProgressBaseline bool
	var lastProgressWindowID string
	var lastProgressWindowTitle string
	var lastProgressTargetRev uint64
	updateProgressBaseline := func(snap domain.ObservationSnapshot) {
		hasLastProgressBaseline = true
		lastProgressWindowID = snap.ActiveWindow.WindowID
		lastProgressWindowTitle = snap.ActiveWindow.Title
		lastProgressTargetRev = snap.TargetRevision
		if len(snap.EncodedJPEG) > 0 {
			lastProgressDigest = computeInteriorPerceptualDigest(snap.EncodedJPEG)
			hasLastProgressDigest = true
		} else {
			hasLastProgressDigest = false
		}
	}
	hasObservedChangeFromBaseline := func(snap domain.ObservationSnapshot) bool {
		if !hasLastProgressBaseline {
			return false
		}
		if snap.ActiveWindow.WindowID != lastProgressWindowID ||
			snap.ActiveWindow.Title != lastProgressWindowTitle ||
			snap.TargetRevision != lastProgressTargetRev {
			return true
		}
		if len(snap.EncodedJPEG) > 0 && hasLastProgressDigest {
			return !computeInteriorPerceptualDigest(snap.EncodedJPEG).unchangedFrom(lastProgressDigest)
		}
		return false
	}
	hasObservedChangeBetween := func(a, b domain.ObservationSnapshot) bool {
		if b.ActiveWindow.WindowID != a.ActiveWindow.WindowID ||
			b.ActiveWindow.Title != a.ActiveWindow.Title ||
			b.ActiveWindow.Bounds != a.ActiveWindow.Bounds ||
			b.TargetRevision != a.TargetRevision ||
			b.DisplayRevision != a.DisplayRevision {
			return true
		}
		if len(a.EncodedJPEG) > 0 && len(b.EncodedJPEG) > 0 {
			return !computeInteriorPerceptualDigest(b.EncodedJPEG).unchangedFrom(computeInteriorPerceptualDigest(a.EncodedJPEG))
		}
		return false
	}
	baseStepCeiling := stepCeiling
	maxExtendedCeiling := baseStepCeiling + maxProgressStepBonus
	progressExtensions := 0
	lastActionUnconfirmedHighRisk := false
	lastStepWasVerifiedProgress := false
	type verifiedScreenBaseline struct {
		digest      screenPerceptualDigest
		windowID    string
		windowTitle string
		actionKey   string
	}
	consecutiveWaits := 0
	var pendingWaitBaseline *verifiedScreenBaseline
	recentActionKeys := make([]string, 0, 8)
	oscillating := false
	consecutiveOscillations := 0
	recordActionForOscillation := func(key string, allowAAARepeat bool) int {
		prevConsec := consecutiveOscillations
		if strings.TrimSpace(key) == "" {
			return prevConsec
		}
		if len(recentActionKeys) >= 8 {
			copy(recentActionKeys, recentActionKeys[1:])
			recentActionKeys = recentActionKeys[:7]
		}
		recentActionKeys = append(recentActionKeys, key)
		oscillating = isActionOscillatingWithMode(recentActionKeys, allowAAARepeat)
		if oscillating {
			consecutiveOscillations++
		} else {
			consecutiveOscillations = 0
		}
		return prevConsec
	}
	clearOscillationHistory := func() {
		recentActionKeys = recentActionKeys[:0]
		oscillating = false
		consecutiveOscillations = 0
	}
	appendAdvisoryIfMissing := func(cur, next string) string {
		if next == "" || strings.Contains(cur, next) {
			return cur
		}
		if cur == "" {
			return next
		}
		return cur + " " + next
	}

	var pendingVerifiedBefore *verifiedScreenBaseline
	evaluateUnchanged := func(prevBaseline verifiedScreenBaseline, curObs domain.ObservationSnapshot) (shouldPause bool, detail string) {
		sameWindow := curObs.ActiveWindow.WindowID == prevBaseline.windowID &&
			curObs.ActiveWindow.Title == prevBaseline.windowTitle
		if len(curObs.EncodedJPEG) == 0 {
			consecutiveUnchanged = 0
			sameActionUnchanged = 0
			lastUnchangedActionKey = ""
			advisoryHint = textInterruptNotePending
			softUnchangedAntiRepeatActive = false
			return false, ""
		}
		curDigest := computeInteriorPerceptualDigest(curObs.EncodedJPEG)
		if !(sameWindow && curDigest.unchangedFrom(prevBaseline.digest)) {
			consecutiveUnchanged = 0
			sameActionUnchanged = 0
			lastUnchangedActionKey = ""
			advisoryHint = textInterruptNotePending
			softUnchangedAntiRepeatActive = false
			return false, ""
		}
		consecutiveUnchanged++
		if prevBaseline.actionKey != "" && lastUnchangedActionKey == prevBaseline.actionKey {
			sameActionUnchanged++
			if sameActionUnchanged >= 2 {
				return true, fmt.Sprintf("exact same action produced zero screen change across %d repeats", sameActionUnchanged)
			}
			advisoryHint = appendAdvisoryIfMissing(sameActionAdvisoryText, textInterruptNotePending)
		} else {
			sameActionUnchanged = 0
			lastUnchangedActionKey = prevBaseline.actionKey
			if consecutiveUnchanged >= 2 {
				advisoryHint = appendAdvisoryIfMissing(sameActionAdvisoryText, textInterruptNotePending)
			} else {
				advisoryHint = appendAdvisoryIfMissing(unchangedLevel1AdvisoryText, textInterruptNotePending)
			}
		}
		if consecutiveUnchanged >= e.cfg.UnchangedScreenLimit {
			return true, fmt.Sprintf("interior screen unchanged across %d consecutive verified steps", consecutiveUnchanged)
		}
		return false, ""
	}
	type reflectStatus uint8
	const (
		reflectStatusOK reflectStatus = iota
		reflectStatusDegraded
		reflectStatusStaleGoal
		reflectStatusEpochLost
		reflectStatusCanceled
	)
	runReflect := func(trigger string, obs domain.ObservationSnapshot, stepSeq int, baseOmit bool) (ReflectDecision, reflectStatus) {
		if !usePrefix || prefixMem == nil || reflectMode == config.PlannerReflectOff {
			return ReflectDecision{}, reflectStatusDegraded
		}
		if err := ctx.Err(); err != nil {
			return ReflectDecision{}, reflectStatusCanceled
		}
		if !e.epochValid(startEpoch) {
			return ReflectDecision{}, reflectStatusEpochLost
		}
		curPrompt, preGoalVer := e.currentGoalSnapshot()
		if curPrompt == "" {
			curPrompt = prompt
		}
		e.emitProgress("reflecting", stepSeq, trigger)

		reflectObs := obs
		reflectOmit := baseOmit
		if reflectOmit {
			reflectObs.EncodedJPEG = nil
		}
		if !reflectOmit && len(reflectObs.EncodedJPEG) > 0 && e.cfg.MaxImagesPerTask > 0 && plannerImagesSent >= e.cfg.MaxImagesPerTask {
			reflectOmit = true
			reflectObs.EncodedJPEG = nil
		}
		if reflectOmit {
			prefixMem.StripHistoricalImages()
			syncMetrics()
		}
		nextImgBytes, nextImgW, nextImgH := 0, 0, 0
		if !reflectOmit && len(reflectObs.EncodedJPEG) > 0 {
			nextImgBytes = len(reflectObs.EncodedJPEG)
			if cfg, decErr := jpeg.DecodeConfig(bytes.NewReader(reflectObs.EncodedJPEG)); decErr == nil && cfg.Width > 0 && cfg.Height > 0 {
				nextImgW, nextImgH = cfg.Width, cfg.Height
			}
		}
		prefixMem.CompactIfNeeded(nextImgBytes, nextImgW, nextImgH, false)
		reflectOmit, _ = enforceWireImageBudget(reflectOmit, int64(len(reflectObs.EncodedJPEG)))
		if reflectOmit {
			reflectObs.EncodedJPEG = nil
		}
		syncMetrics()

		metrics.ReflectorCalls++
		rDec, rMeta, rErr := prefixPlanner.ReflectWithPrefix(ctx, PrefixReflectRequest{
			TaskID:         taskID,
			Prompt:         curPrompt,
			Language:       e.cfg.Language,
			StepSeq:        stepSeq,
			SystemPrompt:   prefixMem.SystemPrompt(),
			PrefixTurns:    prefixMem.SnapshotTurns(),
			TargetKey:      prefixTarget,
			PrefixEpoch:    prefixMem.PrefixEpoch(),
			GoalVersion:    preGoalVer,
			TriggerReason:  trigger,
			Observation:    reflectObs,
			OmitScreenshot: reflectOmit,
			History:        slices.Clone(res.Transcript),
		})
		recordMetaForCall(rMeta, rErr, reflectObs.EncodedJPEG, reflectOmit)
		if ctx.Err() != nil {
			return ReflectDecision{}, reflectStatusCanceled
		}
		if !e.epochValid(startEpoch) {
			return ReflectDecision{}, reflectStatusEpochLost
		}
		if _, postGoalVer := e.currentGoalSnapshot(); postGoalVer != preGoalVer {
			return ReflectDecision{}, reflectStatusStaleGoal
		}
		if rErr != nil {
			if errors.Is(rErr, ErrReflectTimeout) {
				metrics.ReflectorTimeouts++
			} else {
				metrics.ReflectorErrors++
			}
			return ReflectDecision{}, reflectStatusDegraded
		}
		return rDec, reflectStatusOK
	}

	commitTurnPair := func(
		turnSeq int,
		turnGoalVer int,
		userText string,
		userImg []byte,
		isSens bool,
		isZoomCrop bool,
		usedTarget PlannerTargetKey,
		assistantDec PlanDecision,
		assistantMeta PrefixCallMeta,
		assistantSummary string,
		turnOutcome string,
		turnVerified bool,
	) {
		if !usePrefix || prefixMem == nil {
			return
		}
		var uProto *ProtocolPayload
		if prevToolUseID != "" && !usedTarget.IsZero() && prevToolTarget.Equal(usedTarget) {
			uProto = &ProtocolPayload{
				Target:          normalizePlannerTargetKey(usedTarget),
				ToolResultForID: prevToolUseID,
			}
		}
		histUserText := userText
		extraImg := pendingHistExtraImg
		pendingHistExtraImg = nil
		if isSens {
			// Full sensitive-target redaction: strip window title, AX tree, focused/selected text, and JPEG.
			histUserText = fmt.Sprintf("[Step #%d: sensitive target frame and screen context omitted from conversation history]", turnSeq)
			userImg = nil
			extraImg = nil
		} else if isZoomCrop {
			if assistantDec.RecallStep > 0 {
				histUserText = histUserText + "\n[recall_step archived screenshot used transiently and omitted from history]"
			} else {
				histUserText = histUserText + "\n[inspect_roi 2x zoom crop used transiently and omitted from history]"
			}
			userImg = nil
			extraImg = nil
		} else if len(userImg) == 0 {
			extraImg = nil
		}
		prefixMem.AppendTurn(PrefixTurn{
			Role:             PrefixRoleUser,
			Kind:             TurnKindFastAct,
			Seq:              turnSeq,
			GoalVersion:      turnGoalVer,
			Text:             histUserText,
			ImageJPEG:        userImg,
			ExtraImageJPEG:   extraImg,
			Outcome:          turnOutcome,
			Verified:         turnVerified,
			SensitiveBlocked: isSens,
			AnchorImage:      !isSens && !isZoomCrop && len(userImg) > 0 && turnSeq > 1 && turnVerified && sanitizeWorkingMemoryNote(assistantDec.WorkingMemory) != "" && prefixMem.Config().MaxInPrefixImages >= 3,
			Protocol:         uProto,
		}, isSens)
		var aProto *ProtocolPayload
		aText := sanitizePlannerText(assistantSummary)
		if isSens {
			nt := normalizePlannerTargetKey(usedTarget)
			aText = "[redacted: sensitive target]"
			if !nt.IsZero() {
				if isAnthropicProtocol(nt.Protocol) {
					redactedBlocks, tid, tname := redactAnthropicBlocksForSensitiveTarget(assistantMeta.AnthropicBlocksRaw, assistantDec.ExtraContent)
					aProto = &ProtocolPayload{
						Target:             nt,
						AnthropicBlocksRaw: redactedBlocks,
						ToolUseID:          tid,
						ToolName:           tname,
					}
				} else {
					aProto = &ProtocolPayload{
						Target:           nt,
						RawAssistantText: `{"note":"step executed on sensitive target; details omitted from history"}`,
					}
				}
			}
		} else {
			aProto = buildAssistantProtocolPayload(usedTarget, assistantDec, assistantMeta)
		}
		prefixMem.AppendTurn(PrefixTurn{
			Role:        PrefixRoleAssistant,
			Kind:        TurnKindFastAct,
			Seq:         turnSeq,
			GoalVersion: turnGoalVer,
			Text:        aText,
			Outcome:     turnOutcome,
			Verified:    turnVerified,
			Protocol:    aProto,
		}, false)
		if aProto != nil && aProto.ToolUseID != "" {
			prevToolUseID = aProto.ToolUseID
			prevToolTarget = normalizePlannerTargetKey(usedTarget)
		} else {
			prevToolUseID = ""
			prevToolTarget = PlannerTargetKey{}
		}
		syncMetrics()
	}

	appendReflectTurn := func(turnSeq, turnGoalVer int, adv string) {
		if !usePrefix || prefixMem == nil || strings.TrimSpace(adv) == "" {
			return
		}
		prefixMem.AppendTurn(PrefixTurn{
			Role:        PrefixRoleUser,
			Kind:        TurnKindReflect,
			Seq:         turnSeq,
			GoalVersion: turnGoalVer,
			Text:        adv,
		}, false)
		syncMetrics()
	}

	type pendingInspectState struct {
		jpeg        []byte
		transform   grounding.ZoomTransform
		windowID    string
		displayRev  uint64
		targetRev   uint64
		frameDigest screenPerceptualDigest
		cropRect    domain.Rect
		fullW       int
		fullH       int
		roiDigest   string
	}
	type recallFrameRecord struct {
		seq  int
		jpeg []byte
	}
	const maxRecallFrames = 12
	var recallHistory []recallFrameRecord
	defer func() {
		for i := range recallHistory {
			clear(recallHistory[i].jpeg)
			recallHistory[i].jpeg = nil
		}
		recallHistory = nil
	}()
	recordRecallFrame := func(frameSeq int, img []byte) {
		if frameSeq <= 0 || len(img) == 0 {
			return
		}
		cp := bytes.Clone(img)
		for i := range recallHistory {
			if recallHistory[i].seq == frameSeq {
				clear(recallHistory[i].jpeg)
				recallHistory[i].jpeg = cp
				return
			}
		}
		if len(recallHistory) >= maxRecallFrames {
			clear(recallHistory[0].jpeg)
			recallHistory[0].jpeg = nil
			recallHistory = append([]recallFrameRecord(nil), recallHistory[1:]...)
		}
		recallHistory = append(recallHistory, recallFrameRecord{seq: frameSeq, jpeg: cp})
	}
	findRecallFrame := func(targetSeq int) (recallFrameRecord, bool) {
		for i := len(recallHistory) - 1; i >= 0; i-- {
			if recallHistory[i].seq == targetSeq {
				return recallHistory[i], true
			}
		}
		return recallFrameRecord{}, false
	}
	var pendingRecall *recallFrameRecord
	var latestWorkingMemory string
	var pendingInspect *pendingInspectState
	var lastScrollOrHighMotionAt time.Time
	var lastObservedDigest *screenPerceptualDigest

	// Track logical action sequence independently from unsubmitted planner refusals so refusals
	// neither create actionID gaps nor inflate StepsRun (Pi Shard 2 P2-6).
	seq := startSeq
	maxLoopTurns := stepCeiling + e.cfg.MaxConsecutiveRefusals
	for turn := 0; turn < maxLoopTurns && res.StepsRun < stepCeiling; turn++ {
		nextSeq = seq
		if err := ctx.Err(); err != nil {
			res.Status = RunStoppedEpoch
			res.Detail = err.Error()
			res.Checkpoint = buildCheckpoint(false, true)
			return res, err
		}
		if !e.epochValid(startEpoch) {
			res.Status = RunStoppedEpoch
			res.Detail = "execution epoch revoked before observation"
			res.Checkpoint = buildCheckpoint(false, true)
			return res, nil
		}

		// 1. Wait cooperatively if human input triggered a quiet period, then run privacy & ExclusionHealth gated observation.
		yielded, qErr := e.waitQuietPeriod(ctx, seq, startEpoch)
		if qErr != nil {
			res.Status = RunStoppedEpoch
			res.Detail = qErr.Error()
			res.Checkpoint = buildCheckpoint(false, true)
			return res, qErr
		}
		if yielded {
			advisoryHint = appendAdvisoryIfMissing(advisoryHint, humanInputYieldedAdvisoryText)
			pendingInspect = nil
			pendingVerifiedBefore = nil
		}
		tObs := time.Now()
		before, err := e.capturePlannerObservation(ctx, startEpoch, lastScrollOrHighMotionAt)
		if e.cfg.Clocks != nil {
			e.cfg.Clocks.Record(telemetry.ClockObs, time.Since(tObs))
		}
		if err != nil {
			if errors.Is(err, errEpochRevokedDuringCapture) || !e.epochValid(startEpoch) {
				res.Status = RunStoppedEpoch
			} else {
				res.Status = RunPausedPrivacy
			}
			res.Detail = err.Error()
			res.Checkpoint = buildCheckpoint(false, true)
			return res, err
		}
		if before.ObservationID == "" {
			before.ObservationID = fmt.Sprintf("%s-obs-%03d", taskID, seq)
		}
		if lastUnconfirmedTextKey != "" &&
			(before.ActiveWindow.WindowID != lastUnconfirmedTextWindowID || before.TargetRevision != lastUnconfirmedTextTargetRev) {
			clearUnconfirmedTextGuard()
		}
		frameCapturedMS := max(time.Since(taskStartMono).Milliseconds(), 0)
		activeWaitMotionMeta := nextWaitMotionMeta
		activeWaitMotionJPEG := activeWaitMotionMeta.jpeg
		nextWaitMotionMeta = waitMotionMeta{}
		pendingHistExtraImg = nil
		if len(before.EncodedJPEG) > 0 {
			curObsDigest := computeInteriorPerceptualDigest(before.EncodedJPEG)
			if lastObservedDigest != nil && isHighMotionFrameDelta(*lastObservedDigest, curObsDigest) {
				lastScrollOrHighMotionAt = time.Now()
			}
			dgCopy := curObsDigest
			lastObservedDigest = &dgCopy
		}

		// Reset consecutive pure-wait tracking when the screen genuinely changes across waits.
		if pendingWaitBaseline != nil {
			if len(before.EncodedJPEG) == 0 {
				consecutiveWaits = 0
				pendingWaitBaseline = nil
			} else {
				sameWaitWin := before.ActiveWindow.WindowID == pendingWaitBaseline.windowID &&
					before.ActiveWindow.Title == pendingWaitBaseline.windowTitle
				curWaitDigest := computeInteriorPerceptualDigest(before.EncodedJPEG)
				if !(sameWaitWin && curWaitDigest.unchangedFrom(pendingWaitBaseline.digest)) {
					consecutiveWaits = 0
					pendingWaitBaseline = nil
					consecutiveUnchanged = 0
					sameActionUnchanged = 0
					lastUnchangedActionKey = ""
					softUnchangedAntiRepeatActive = false
					clearOscillationHistory()
					advisoryHint = textInterruptNotePending
				}
			}
		}

		// Compare interior-masked perceptual screen change AND active window ID/title ONCE per
		// verified step/batch; always clear pendingVerifiedBefore so frameless turns never compare
		// stale digests across gaps (Pi Shard 2 P2-5).
		prevBaseline := pendingVerifiedBefore
		pendingVerifiedBefore = nil
		if prevBaseline != nil {
			if shouldPause, detail := evaluateUnchanged(*prevBaseline, before); shouldPause {
				if usePrefix && reflectMode != config.PlannerReflectOff {
					rDec, rStatus := runReflect("unchanged_or_oscillation", before, seq, false)
					switch rStatus {
					case reflectStatusCanceled:
						res.Status = RunStoppedEpoch
						res.Detail = ctx.Err().Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, ctx.Err()
					case reflectStatusEpochLost:
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during reflection"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					case reflectStatusStaleGoal:
						syncGoalUpdate()
						consecutiveUnchanged = 0
						sameActionUnchanged = 0
						lastUnchangedActionKey = ""
						softUnchangedAntiRepeatActive = false
						clearUnconfirmedTextGuard()
						advisoryHint = "User revised the task goal; preserve already verified steps and continue toward the updated goal."
						continue
					case reflectStatusOK:
						if rDec.GoalSatisfied && !rDec.ShouldContinue {
							res.Status = RunCompleted
							res.Summary = firstNonEmpty(rDec.NextActionPlan, rDec.FailureDiagnosis, "goal satisfied")
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if !rDec.GoalSatisfied && !rDec.ShouldContinue {
							res.Status = RunPausedClarification
							res.ClarifyQuestion = firstNonEmpty(rDec.FailureDiagnosis, rDec.NextActionPlan, detail)
							res.Detail = res.ClarifyQuestion
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if rDec.FailureDiagnosis != "" {
							detail = detail + "; " + rDec.FailureDiagnosis
						}
					}
				}
				res.Status = RunPausedUnchangedScreen
				res.Detail = detail
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
		}

		// 2. Discrete model planning call (never sees secrets or sensitive/polluted frames).
		// Enforce per-task planner screenshot count/byte budget when configured (Codex P1-9).
		// Validate pendingInspect against fresh observation provenance BEFORE delivery so a stale
		// zoom crop from a changed window/revision/frame is NEVER used (Codex B P1-1, ZCode B P2-1).
		plannerObs := before
		var inspectJPEG []byte
		var inspectTransform *grounding.ZoomTransform
		stepAdvisory := advisoryHint
		if strings.Contains(advisoryHint, humanInputYieldedAdvisoryText) {
			advisoryHint = strings.TrimSpace(strings.ReplaceAll(advisoryHint, humanInputYieldedAdvisoryText, ""))
		}
		if pendingInspect != nil {
			curDigest := computeInteriorPerceptualDigest(before.EncodedJPEG)
			curROIDigest, curROIOK := computeROIPixelDigest(before.EncodedJPEG, pendingInspect.cropRect, pendingInspect.fullW, pendingInspect.fullH)
			sameObs := len(before.EncodedJPEG) > 0 &&
				before.ActiveWindow.WindowID == pendingInspect.windowID &&
				before.DisplayRevision == pendingInspect.displayRev &&
				before.TargetRevision == pendingInspect.targetRev &&
				curDigest.unchangedFrom(pendingInspect.frameDigest) &&
				curROIOK && pendingInspect.roiDigest != "" && curROIDigest == pendingInspect.roiDigest
			if sameObs {
				inspectJPEG = pendingInspect.jpeg
				ztCopy := pendingInspect.transform
				inspectTransform = &ztCopy
			} else {
				staleNote := "Previous inspect zoom crop was discarded because the screen changed; please re-evaluate on the fresh full frame."
				if stepAdvisory == "" {
					stepAdvisory = staleNote
				} else {
					stepAdvisory = stepAdvisory + " " + staleNote
				}
			}
			pendingInspect = nil
		}

		// Capture live AX controls ONCE per turn for both the planner Top-48 table/SoM badges and grounding reuse.
		var rawAXEls []grounding.Element
		var rawAXTruncated bool
		var axFetched bool
		var topAX []grounding.Element
		var focusedCtxSummary string
		if before.ActiveWindow.PID > 0 {
			if e.cfg.AXSnapshotFn != nil {
				rawAXEls, rawAXTruncated = e.cfg.AXSnapshotFn(ctx, before.ActiveWindow.PID)
				axFetched = true
			} else if e.cfg.AXElementsFn != nil {
				rawAXEls = e.cfg.AXElementsFn(ctx, before.ActiveWindow.PID)
				axFetched = true
			}
			if axFetched && len(rawAXEls) > 0 {
				visibleBounds := visibleAXFilterBounds(before)
				topAX = filterAndCapAXElements(rawAXEls, visibleBounds, maxPlannerAXElements)
			}
			if e.cfg.FocusedContextFn != nil {
				fc := e.cfg.FocusedContextFn(ctx, before.ActiveWindow.PID)
				if focusedContextWithinAuthorizedBounds(fc, before) {
					focusedCtxSummary = formatFocusedContext(fc)
				}
			}
		}

		activeImgLen := len(plannerObs.EncodedJPEG)
		isSensObs := IsSensitiveObservation(before)
		if !isSensObs && !before.SelfPolluted && len(before.EncodedJPEG) > 0 {
			recordRecallFrame(seq, before.EncodedJPEG)
		}
		var currMotionW, currMotionH int
		var activeTracks []decision.MotionTrack
		curDispSig := displayTopologySignature(before)
		nowMono := time.Now()
		if isSensObs || before.SelfPolluted || len(before.EncodedJPEG) == 0 {
			prevMotionImg = nil
			prevMotionCapturedAt = time.Time{}
			prevMotionMono = time.Time{}
			prevMotionWindowID = ""
			prevMotionDisplayRev = 0
			prevMotionDispSig = ""
			activeWaitMotionMeta = waitMotionMeta{}
		} else {
			sameMotionCtx := prevMotionImg != nil &&
				prevMotionWindowID == before.ActiveWindow.WindowID &&
				prevMotionDisplayRev == before.DisplayRevision &&
				prevMotionDispSig == curDispSig
			if !sameMotionCtx {
				prevMotionImg = nil
				prevMotionCapturedAt = time.Time{}
				prevMotionMono = time.Time{}
			}
			sameWaitCtx := len(activeWaitMotionMeta.jpeg) > 0 &&
				activeWaitMotionMeta.winID == before.ActiveWindow.WindowID &&
				activeWaitMotionMeta.dispRev == before.DisplayRevision &&
				activeWaitMotionMeta.dispSig == curDispSig
			if currImg, w, h, ok := decodeSafeMotionJPEG(before.EncodedJPEG); ok {
				currMotionW = w
				currMotionH = h
				if sameWaitCtx && activeWaitMotionMeta.span > 0 && activeWaitMotionMeta.fullW > 0 && activeWaitMotionMeta.fullH > 0 {
					if sheetImg, _, _, sheetOK := decodeSafeMotionJPEG(activeWaitMotionMeta.jpeg); sheetOK {
						activeTracks = decision.TrackMotionContactSheet2x2(
							sheetImg,
							activeWaitMotionMeta.span,
							activeWaitMotionMeta.fullW,
							activeWaitMotionMeta.fullH,
						)
					}
				} else if sameMotionCtx && prevMotionImg != nil && prevMotionImg.Bounds().Dx() == w && prevMotionImg.Bounds().Dy() == h {
					var dt time.Duration
					if !prevMotionCapturedAt.IsZero() && !before.CapturedAt.IsZero() {
						dt = before.CapturedAt.Sub(prevMotionCapturedAt)
					} else if !prevMotionMono.IsZero() {
						dt = nowMono.Sub(prevMotionMono)
					}
					if dt > 0 && dt <= maxTwoFrameMotionDT {
						activeTracks = decision.TrackMotionBetweenFrames(prevMotionImg, currImg, dt, decision.DefaultMotionTrackOptions())
					}
				}
				prevMotionImg = currImg
				prevMotionCapturedAt = before.CapturedAt
				prevMotionMono = nowMono
				prevMotionWindowID = before.ActiveWindow.WindowID
				prevMotionDisplayRev = before.DisplayRevision
				prevMotionDispSig = curDispSig
			} else {
				prevMotionImg = nil
				prevMotionCapturedAt = time.Time{}
				prevMotionMono = time.Time{}
				prevMotionWindowID = ""
				prevMotionDisplayRev = 0
				prevMotionDispSig = ""
			}
		}
		if len(activeTracks) > 0 {
			stepAdvisory = appendMotionTracksAdvisory(stepAdvisory, decision.FormatMotionTracksForPrompt(activeTracks))
		}
		var activeRecall *recallFrameRecord
		if pendingRecall != nil {
			if e.cfg.GroundingMode != "ax_only" && len(pendingRecall.jpeg) > 0 {
				rc := *pendingRecall
				activeRecall = &rc
				inspectJPEG = nil
				inspectTransform = nil
			}
			pendingRecall = nil
		}
		if activeRecall != nil {
			activeImgLen = len(activeRecall.jpeg)
		} else if len(inspectJPEG) > 0 {
			activeImgLen = len(inspectJPEG)
		}
		imageAllowed := true
		baseBudgetOmit := false
		if activeImgLen > 0 && (e.cfg.MaxImagesPerTask > 0 || e.cfg.MaxImageBytesPerTask > 0) {
			overCount := e.cfg.MaxImagesPerTask > 0 && plannerImagesSent >= e.cfg.MaxImagesPerTask
			var overBytes bool
			if !overCount && e.cfg.MaxImageBytesPerTask > 0 {
				var omitByBytes bool
				omitByBytes, overBytes = enforceWireImageBudget(false, int64(activeImgLen))
				if omitByBytes {
					overBytes = true
				}
			}
			if overCount || overBytes {
				plannerObs.EncodedJPEG = nil
				inspectJPEG = nil
				inspectTransform = nil
				activeRecall = nil
				imageAllowed = false
				baseBudgetOmit = true
				if usePrefix && prefixMem != nil {
					prefixMem.StripHistoricalImages()
					syncMetrics()
				}
				budgetNote := "Planner screenshot budget reached for this task; screenshot omitted for this step."
				if stepAdvisory == "" {
					stepAdvisory = budgetNote
				} else {
					stepAdvisory = stepAdvisory + " " + budgetNote
				}
			}
		}
		var liveCursorPt *domain.Point
		if e.cfg.CursorPointFn != nil {
			if pt, ok := e.cfg.CursorPointFn(); ok && pt.Valid() {
				cp := pt
				liveCursorPt = &cp
			}
		}
		var liveLandingPt *domain.Point
		if !isSensObs && lastLandingPt != nil && lastLandingWinID != "" && lastLandingWinID == before.ActiveWindow.WindowID {
			lp := *lastLandingPt
			liveLandingPt = &lp
		}
		if !imageAllowed || isSensObs || activeRecall != nil || len(inspectJPEG) > 0 || len(plannerObs.EncodedJPEG) == 0 {
			activeWaitMotionJPEG = nil
		}
		if imageAllowed && activeRecall == nil && len(inspectJPEG) == 0 && len(plannerObs.EncodedJPEG) > 0 && (len(topAX) > 0 || liveCursorPt != nil || liveLandingPt != nil) {
			if visJPEG, alignedAX, ok := buildPlannerVisualImageWithLanding(before, topAX, liveCursorPt, liveLandingPt); ok {
				if e.cfg.MaxImageBytesPerTask <= 0 || plannerImageBytesSent+base64EncodedBytes(int64(len(visJPEG))) <= e.cfg.MaxImageBytesPerTask {
					plannerObs.EncodedJPEG = visJPEG
					topAX = alignedAX
					activeImgLen = len(visJPEG)
				}
			}
		}
		// Turn-1 RedInk in-memory compositing: strictly onto plannerObs.EncodedJPEG after SoM/cursor
		// rendering so clean recall frames (before.EncodedJPEG) stay unpolluted by user ink strokes.
		var turn1RedInkJPEG []byte
		if seq == 1 && e.cfg.RedInk != nil {
			projectedInk, projectedOK := domain.ProjectRedInkToObservation(*e.cfg.RedInk, before)
			redInkApplied := false
			if !isSensObs && !before.SelfPolluted && imageAllowed && activeRecall == nil &&
				len(inspectJPEG) == 0 && len(plannerObs.EncodedJPEG) > 0 && projectedOK {
				if inkJPEG, inkErr := redink.CompositeJPEG(plannerObs.EncodedJPEG, projectedInk); inkErr == nil && len(inkJPEG) > 0 {
					if e.cfg.MaxImageBytesPerTask <= 0 || plannerImageBytesSent+base64EncodedBytes(int64(len(inkJPEG))) <= e.cfg.MaxImageBytesPerTask {
						plannerObs.EncodedJPEG = inkJPEG
						activeImgLen = len(inkJPEG)
						turn1RedInkJPEG = inkJPEG
						redInkApplied = true
						if inkHint := projectedInk.FormatPromptHint(); inkHint != "" {
							if stepAdvisory == "" {
								stepAdvisory = inkHint
							} else {
								stepAdvisory = stepAdvisory + " " + inkHint
							}
						}
					}
				}
			}
			if !redInkApplied {
				e.emitProgress("planning", seq, "red_ink_skipped")
				if !isSensObs {
					skipNote := "Note: user red-ink annotation could not be projected onto the current frame; rely on text description or ask for clarification."
					if stepAdvisory == "" {
						stepAdvisory = skipNote
					} else {
						stepAdvisory = stepAdvisory + " " + skipNote
					}
				}
			}
		}
		if !usePrefix && imageAllowed && activeImgLen > 0 && (e.cfg.MaxImagesPerTask > 0 || e.cfg.MaxImageBytesPerTask > 0) {
			plannerImagesSent++
			plannerImageBytesSent += base64EncodedBytes(int64(activeImgLen))
			if len(activeWaitMotionJPEG) > 0 {
				wmB64 := base64EncodedBytes(int64(len(activeWaitMotionJPEG)))
				overWMCount := e.cfg.MaxImagesPerTask > 0 && plannerImagesSent+1 > e.cfg.MaxImagesPerTask
				overWMBytes := e.cfg.MaxImageBytesPerTask > 0 && plannerImageBytesSent+wmB64 > e.cfg.MaxImageBytesPerTask
				if overWMCount || overWMBytes {
					activeWaitMotionJPEG = nil
				} else {
					plannerImagesSent++
					plannerImageBytesSent += wmB64
				}
			}
			syncMetrics()
		}
		var reqUserPointer *domain.Point
		var userPointerHint string
		if seq == 1 && e.cfg.UserPointer != nil && e.cfg.UserPointer.Valid() {
			pt := *e.cfg.UserPointer
			reqUserPointer = &pt
			userPointerHint = formatUserPointerHint(reqUserPointer, topAX)
		}
		if oscillating && !strings.Contains(stepAdvisory, "Oscillation Detected") {
			if stepAdvisory == "" {
				stepAdvisory = oscillationReflectionHint
			} else {
				stepAdvisory = stepAdvisory + " " + oscillationReflectionHint
			}
		}
		goalChanged, curPrompt, curGoalVer := syncGoalUpdate()
		if goalChanged {
			steerNote := "User revised the task goal; preserve already verified steps and continue toward the updated goal."
			if stepAdvisory == "" {
				stepAdvisory = steerNote
			} else {
				stepAdvisory = stepAdvisory + " " + steerNote
			}
		}
		var skillGuidance string
		if e.cfg.SkillGuidanceFn != nil {
			skillGuidance = e.cfg.SkillGuidanceFn(before.ActiveWindow, curPrompt)
		}
		reqSkillGuidance := skillGuidance
		if usePrefix && prefixMem != nil && strings.TrimSpace(skillGuidance) != "" {
			prefixMem.AppendSkillIfNew(stableSkillID(skillGuidance), skillGuidance)
			reqSkillGuidance = ""
			syncMetrics()
		}
		resolveActionTarget := func(bi int, rawAct domain.Action, elemID int, stepBefore domain.ObservationSnapshot, planSummary string) (domain.Action, resolvedAXTargetMeta, bool, error) {
			act := rawAct
			var targetMeta resolvedAXTargetMeta
			isPointerAction := act.Kind == domain.ActionClick || act.Kind == domain.ActionDoubleClick || act.Kind == domain.ActionRightClick || act.Kind == domain.ActionMove
			canResolveElementID := isPointerAction || act.Kind == domain.ActionScroll
			resolvedByElementID := false
			if canResolveElementID && elemID != 0 {
				if elemID < 1 || elemID > len(topAX) {
					return domain.Action{}, resolvedAXTargetMeta{}, false, fmt.Errorf("classic: planner returned out-of-range element_id %d", elemID)
				}
				if bi > 0 {
					// Codex P1-3: Re-verify element_id against a fresh AX snapshot before executing
					// sub-action i > 0 so menus/popups/reflows cleanly end the micro-batch instead of
					// clicking stale coordinates.
					if stepBefore.ActiveWindow.WindowID != before.ActiveWindow.WindowID ||
						stepBefore.ActiveWindow.PID != before.ActiveWindow.PID ||
						e.cfg.AXSnapshotFn == nil {
						return domain.Action{}, resolvedAXTargetMeta{}, true, nil
					}
					origEl := topAX[elemID-1]
					origNeighborFP := ""
					if idx := findElementIndex(rawAXEls, origEl); idx >= 0 {
						origNeighborFP = computeNeighborFingerprint(rawAXEls, idx)
					} else {
						origNeighborFP = computeNeighborFingerprint(topAX, elemID-1)
					}
					freshEls, _ := e.cfg.AXSnapshotFn(ctx, before.ActiveWindow.PID)
					matchedEl, matchedIdx, ok := findFreshMatchingAXElement(freshEls, origEl, origNeighborFP, maxBatchAXDriftPx)
					if !ok {
						return domain.Action{}, resolvedAXTargetMeta{}, true, nil
					}
					act.TargetPoint = matchedEl.Center()
					if act.Summary == "" && matchedEl.Name != "" {
						act.Summary = sanitizePlannerText(matchedEl.Name)
					}
					if !matchedEl.Sensitive {
						targetMeta = resolvedAXTargetMeta{
							Role:                matchedEl.Role,
							Name:                matchedEl.Name,
							NeighborFingerprint: computeNeighborFingerprint(freshEls, matchedIdx),
						}
					}
				} else {
					if stepBefore.ActiveWindow.WindowID != before.ActiveWindow.WindowID {
						return domain.Action{}, resolvedAXTargetMeta{}, false, fmt.Errorf("classic: planner returned stale element_id %d", elemID)
					}
					el := topAX[elemID-1]
					act.TargetPoint = el.Center()
					if act.Summary == "" && el.Name != "" {
						act.Summary = sanitizePlannerText(el.Name)
					}
					if !el.Sensitive {
						fp := ""
						if idx := findElementIndex(rawAXEls, el); idx >= 0 {
							fp = computeNeighborFingerprint(rawAXEls, idx)
						} else {
							fp = computeNeighborFingerprint(topAX, elemID-1)
						}
						targetMeta = resolvedAXTargetMeta{
							Role:                el.Role,
							Name:                el.Name,
							NeighborFingerprint: fp,
						}
					}
				}
				resolvedByElementID = true
			}
			// Deterministic crop -> full-frame -> desktop coordinate unprojection when the planner acted
			// on a 2x inspect zoom image (Codex B P1-2, ZCode B P1-1, Issue #43).
			if bi == 0 && inspectTransform != nil && !resolvedByElementID {
				if err := mapActionCropToFull(&act, *inspectTransform); err != nil {
					return domain.Action{}, resolvedAXTargetMeta{}, false, fmt.Errorf("classic: map inspect crop coordinates to full frame failed: %w", err)
				}
				if err := mapActionFrameToDesktopForOS(&act, stepBefore, runtime.GOOS); err != nil {
					return domain.Action{}, resolvedAXTargetMeta{}, false, fmt.Errorf("classic: map inspect full-frame coordinates to desktop failed: %w", err)
				}
			}
			if act.TargetWindowID == "" && act.Kind != domain.ActionOpenURL && act.Kind != domain.ActionOpenApp {
				act.TargetWindowID = stepBefore.ActiveWindow.WindowID
			}
			if act.Summary == "" {
				act.Summary = planSummary
			}
			// 3a. Hybrid AX / L2 VLM grounding refinement when configured (fail-closed in ax_only mode,
			// propagating SnapshotTruncated from AXSnapshotFn — Pi Shard 2 P1-1 & P2-4).
			// Keeps Elements, RawPoint, VLM output, and HitTest in a single frame pixel space and
			// unprojects the grounded point back to desktop coordinates (Issue #43).
			// Also applies PreferWebContent on browser windows (unless navigating the address bar)
			// and unique-name local AX snapping outside strict ax_only mode.
			if isPointerAction && !resolvedByElementID {
				var els []grounding.Element
				var axTruncated bool
				if axFetched && stepBefore.ActiveWindow.PID == before.ActiveWindow.PID {
					els = rawAXEls
					axTruncated = rawAXTruncated
				} else if e.cfg.AXSnapshotFn != nil {
					els, axTruncated = e.cfg.AXSnapshotFn(ctx, stepBefore.ActiveWindow.PID)
				} else if e.cfg.AXElementsFn != nil {
					els = e.cfg.AXElementsFn(ctx, stepBefore.ActiveWindow.PID)
				}
				preferWeb := IsBrowserWindow(stepBefore.ActiveWindow) && !isAddressBarNavigationIntent(curPrompt, act)
				populateMeta := func(el *grounding.Element, idx int) {
					if el == nil || el.Sensitive {
						return
					}
					fp := ""
					if idx >= 0 && idx < len(els) {
						fp = computeNeighborFingerprint(els, idx)
					}
					targetMeta = resolvedAXTargetMeta{
						Role:                el.Role,
						Name:                el.Name,
						NeighborFingerprint: fp,
					}
				}
				if e.cfg.GroundingMode != "" {
					groundObs := stepBefore
					if seq == 1 && len(turn1RedInkJPEG) > 0 &&
						stepBefore.ActiveWindow.WindowID == before.ActiveWindow.WindowID &&
						stepBefore.DisplayRevision == before.DisplayRevision {
						groundObs.EncodedJPEG = turn1RedInkJPEG
					}
					tGround := time.Now()
					desktopPt, dispID, source, matchedEl, matchedIdx, gErr := resolveGroundedActionPointWithAX(
						ctx,
						e.cfg.VLMGrounder,
						e.cfg.GroundingMode,
						act.Summary,
						act.TargetPoint,
						els,
						axTruncated,
						groundObs,
						runtime.GOOS,
						preferWeb,
					)
					telemetry.DefaultActionStageRecorder().Record(telemetry.StageGrounding, time.Since(tGround))
					if gErr != nil {
						return domain.Action{}, resolvedAXTargetMeta{}, false, gErr
					}
					act.TargetPoint = desktopPt
					if dispID != "" {
						act.DisplayID = dispID
					}
					if (source == "ax_exact" || source == "ax_spatial") && matchedEl != nil {
						populateMeta(matchedEl, matchedIdx)
					} else if e.cfg.GroundingMode != grounding.ModeAXOnly && source == "raw" && len(els) > 0 && act.TargetPoint.Valid() {
						if snappedPt, snapDispID, snapEl, snapIdx, ok := snapActionPointToUniqueLocalAXWithElem(act.TargetPoint, act.Summary, els, stepBefore, runtime.GOOS, preferWeb); ok {
							act.TargetPoint = snappedPt
							if snapDispID != "" {
								act.DisplayID = snapDispID
							}
							populateMeta(snapEl, snapIdx)
						} else if hitEl, hitIdx := resolveHitAXElementWithIndex(els, act.TargetPoint, stepBefore); hitEl != nil && hasDuplicateRoleName(els, *hitEl) {
							populateMeta(hitEl, hitIdx)
						}
					}
				} else if len(els) > 0 && act.TargetPoint.Valid() {
					if snappedPt, snapDispID, snapEl, snapIdx, ok := snapActionPointToUniqueLocalAXWithElem(act.TargetPoint, act.Summary, els, stepBefore, runtime.GOOS, preferWeb); ok {
						act.TargetPoint = snappedPt
						if snapDispID != "" {
							act.DisplayID = snapDispID
						}
						populateMeta(snapEl, snapIdx)
					} else if hitEl, hitIdx := resolveHitAXElementWithIndex(els, act.TargetPoint, stepBefore); hitEl != nil && hasDuplicateRoleName(els, *hitEl) {
						populateMeta(hitEl, hitIdx)
					}
				}
			}
			return act, targetMeta, false, nil
		}

		// Zero-prefix-cache-pollution per-turn dynamic app playbook hint (appended to volatile advisory).
		if appHint := BuildDynamicAppPlaybookHint(before, len(topAX), runtime.GOOS); appHint != "" {
			if stepAdvisory == "" {
				stepAdvisory = appHint
			} else {
				stepAdvisory = stepAdvisory + " " + appHint
			}
		}

		e.emitProgress("planning", seq, fmt.Sprintf("step %d", seq))
		var (
			plan              PlanDecision
			batchActions      []domain.Action
			batchElemIDs      []int
			resolvedFirst     domain.Action
			resolvedFirstMeta resolvedAXTargetMeta
			hasFirst          bool
			repairHint        = stepAdvisory
		)
		planTerminal := false
		planRefused := false
		schemaRetries := 0
		antiRepeatRetried := false
		planDiscardedForSteer := false
		var (
			turnStartSeq               = seq
			turnReqUserText            string
			turnHistImg                []byte
			turnUsedZoomCrop           bool
			turnCallTarget             = prefixTarget
			turnCallMeta               PrefixCallMeta
			turnCommitted              bool
			turnReflected              bool
			plannerSawLiveCurrentFrame bool
		)
		for planAttempt := 0; ; planAttempt++ {
			plannerSawLiveCurrentFrame = false
			if err := ctx.Err(); err != nil {
				res.Status = RunStoppedEpoch
				res.Detail = err.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return res, err
			}
			if planAttempt > 0 && !e.epochValid(startEpoch) {
				res.Status = RunStoppedEpoch
				res.Detail = "execution epoch revoked before schema repair retry"
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
			reqObs := plannerObs
			reqInspectJPEG := inspectJPEG
			reqInspectTransform := inspectTransform
			var reqRecalledSeq int
			var reqRecalledJPEG []byte
			if activeRecall != nil && !baseBudgetOmit {
				reqRecalledSeq = activeRecall.seq
				reqRecalledJPEG = activeRecall.jpeg
			}
			reqWaitMotion := activeWaitMotionJPEG
			omitScreenshot := baseBudgetOmit
			if planAttempt > 0 {
				// Privacy & budget invariant: inline schema-repair and anti-repeat retries NEVER resend screenshots,
				// while preserving inspectTransform text bounds so crop-space coordinate repair can self-heal.
				reqObs.EncodedJPEG = nil
				reqInspectJPEG = nil
				reqRecalledSeq = 0
				reqRecalledJPEG = nil
				reqWaitMotion = nil
				omitScreenshot = true
			}
			// Surface working memory across single-turn mode, post-compaction turns, and cross-provider fallbacks
			// (without mutating prior committed turns in prefix_cache mode).
			reqWorkingMem := latestWorkingMemory
			var onStreamPreHover func(kind string, x, y float64, elemID int)
			if e.cfg.OnStreamPreHover != nil && planAttempt == 0 && !isSensObs {
				axCopy := topAX
				preHoverObs := reqObs
				preHoverTransform := reqInspectTransform
				cb := e.cfg.OnStreamPreHover
				onStreamPreHover = func(kind string, x, y float64, elemID int) {
					if elemID > 0 && elemID <= len(axCopy) {
						c := axCopy[elemID-1].Center()
						if !c.Valid() {
							return
						}
						x, y = c.X, c.Y
					} else if elemID == 0 {
						tmp := domain.Action{
							Kind:        domain.ActionMove,
							TargetPoint: domain.Point{X: x, Y: y},
						}
						if !tmp.TargetPoint.Valid() {
							return
						}
						if preHoverTransform != nil {
							if err := mapActionCropToFull(&tmp, *preHoverTransform); err != nil || !tmp.TargetPoint.Valid() {
								return
							}
						}
						if len(preHoverObs.Layout.Tiles) > 0 {
							if err := mapActionFrameToDesktopForOS(&tmp, preHoverObs, runtime.GOOS); err != nil || !tmp.TargetPoint.Valid() {
								return
							}
						}
						x, y = tmp.TargetPoint.X, tmp.TargetPoint.Y
					} else {
						return
					}
					cb(kind, x, y, elemID)
				}
			}
			planReq := PlanRequest{
				TaskID:           taskID,
				Prompt:           curPrompt,
				Language:         e.cfg.Language,
				StepSeq:          seq,
				History:          res.Transcript,
				Observation:      reqObs,
				AXElements:       topAX,
				UserPointer:      reqUserPointer,
				UserPointerHint:  userPointerHint,
				FocusedContext:   focusedCtxSummary,
				InspectJPEG:      reqInspectJPEG,
				InspectTransform: reqInspectTransform,
				WorkingMemory:    reqWorkingMem,
				RecalledStepSeq:  reqRecalledSeq,
				RecalledJPEG:     reqRecalledJPEG,
				WaitMotionJPEG:   reqWaitMotion,
				TaskElapsedMS:    max(time.Since(taskStartMono).Milliseconds(), 0),
				FrameCapturedMS:  frameCapturedMS,
				LastPlannerRTTMS: lastPlannerRTTMS,
				HasHeldInput:     hasHeldInput,
				AdvisoryHint:     repairHint,
				SkillGuidance:    reqSkillGuidance,
				OmitScreenshot:   omitScreenshot,
				OnStreamPreHover: onStreamPreHover,
			}
			tInf := time.Now()
			var pErr error
			if usePrefix && prefixMem != nil {
				prePlanPrompt, prePlanGoalVer := e.currentGoalSnapshot()
				if prePlanPrompt == "" {
					prePlanPrompt = prompt
				}
				if prePlanGoalVer != lastSeenGoalVer || prePlanPrompt != lastPromptSeen {
					_, curPrompt, curGoalVer = syncGoalUpdateSnapshot(prePlanPrompt, prePlanGoalVer)
					planReq.Prompt = curPrompt
				}
				activeImg := selectPlannerImageJPEG(planReq)
				extraBytes := 0
				if !omitScreenshot && len(reqWaitMotion) > 0 && len(reqRecalledJPEG) == 0 && len(reqInspectJPEG) == 0 && len(activeImg) > 0 {
					maxInPrefix := prefixMem.Config().MaxInPrefixImages
					if (maxInPrefix > 0 && maxInPrefix < 2) || (e.cfg.MaxImagesPerTask > 0 && plannerImagesSent+2 > e.cfg.MaxImagesPerTask) {
						reqWaitMotion = nil
						planReq.WaitMotionJPEG = nil
					} else {
						extraBytes = len(reqWaitMotion)
					}
				}
				nextImgBytes, nextImgW, nextImgH := 0, 0, 0
				nextImgCount := 0
				if !omitScreenshot && len(activeImg) > 0 {
					nextImgBytes = len(activeImg)
					nextImgCount = 1
					if extraBytes > 0 {
						nextImgCount = 2
					}
					if cfg, decErr := jpeg.DecodeConfig(bytes.NewReader(activeImg)); decErr == nil && cfg.Width > 0 && cfg.Height > 0 {
						nextImgW, nextImgH = cfg.Width, cfg.Height
					}
				}
				prefixMem.CompactIfNeededWithCount(nextImgCount, nextImgBytes+extraBytes, nextImgW, nextImgH, false)
				if extraBytes > 0 {
					if omitExtra, _ := enforceWireImageBudget(false, int64(nextImgBytes+extraBytes)); omitExtra {
						reqWaitMotion = nil
						extraBytes = 0
						planReq.WaitMotionJPEG = nil
					}
				}
				omitScreenshot, _ = enforceWireImageBudget(omitScreenshot, int64(len(activeImg)+extraBytes))
				if omitScreenshot {
					reqObs.EncodedJPEG = nil
					reqInspectJPEG = nil
					reqRecalledSeq = 0
					reqRecalledJPEG = nil
					reqWaitMotion = nil
					activeImg = nil
					nextImgBytes = 0
					planReq.Observation = reqObs
					planReq.InspectJPEG = nil
					planReq.RecalledStepSeq = 0
					planReq.RecalledJPEG = nil
					planReq.WaitMotionJPEG = nil
					if planAttempt == 0 {
						reqInspectTransform = nil
						planReq.InspectTransform = nil
					}
					planReq.OmitScreenshot = true
				}
				syncMetrics()

				pReq := PrefixPlanRequest{
					PlanRequest:            planReq,
					SystemPrompt:           prefixMem.SystemPrompt(),
					PrefixTurns:            prefixMem.SnapshotTurns(),
					TargetKey:              prefixTarget,
					PrefixEpoch:            prefixMem.PrefixEpoch(),
					GoalVersion:            prePlanGoalVer,
					Mode:                   prefixModeFastActHeader,
					MaxRemainingImageBytes: calcRemainingImageBytes(),
				}
				var callMeta PrefixCallMeta
				plan, callMeta, pErr = prefixPlanner.PlanWithPrefix(ctx, pReq)
				if errors.Is(pErr, ErrPayloadTooLarge) && ctx.Err() == nil && e.epochValid(startEpoch) {
					recordMetaForCall(callMeta, pErr, activeImg, omitScreenshot, reqWaitMotion)
					reqWaitMotion = nil
					extraBytes = 0
					planReq.WaitMotionJPEG = nil
					compacted := prefixMem.CompactIfNeeded(nextImgBytes, nextImgW, nextImgH, true)
					stripped := 0
					if !compacted {
						stripped = prefixMem.StripHistoricalImages()
					}
					retryUseful := compacted || stripped > 0
					if !compacted && stripped == 0 && !omitScreenshot && len(activeImg) > 0 {
						if shrunkJPEG, ok := shrinkJPEGFor413SameDim(activeImg); ok && len(shrunkJPEG) < len(activeImg) &&
							(e.cfg.MaxImageBytesPerTask <= 0 || plannerImageBytesSent+base64EncodedBytes(int64(len(shrunkJPEG))) <= e.cfg.MaxImageBytesPerTask) {
							if len(reqRecalledJPEG) > 0 {
								reqRecalledJPEG = shrunkJPEG
							} else if len(reqInspectJPEG) > 0 {
								reqInspectJPEG = shrunkJPEG
							} else {
								reqObs.EncodedJPEG = shrunkJPEG
							}
							activeImg = shrunkJPEG
							nextImgBytes = len(shrunkJPEG)
							planReq.Observation = reqObs
							planReq.InspectJPEG = reqInspectJPEG
							planReq.RecalledJPEG = reqRecalledJPEG
							retryUseful = true
						} else {
							omitScreenshot = true
							reqObs.EncodedJPEG = nil
							reqInspectJPEG = nil
							reqInspectTransform = nil
							reqRecalledSeq = 0
							reqRecalledJPEG = nil
							activeImg = nil
							nextImgBytes = 0
							planReq.Observation = reqObs
							planReq.InspectJPEG = nil
							planReq.InspectTransform = nil
							planReq.RecalledStepSeq = 0
							planReq.RecalledJPEG = nil
							planReq.OmitScreenshot = true
							retryUseful = true
						}
					}
					if retryUseful {
						omitScreenshot, _ = enforceWireImageBudget(omitScreenshot, int64(len(activeImg)))
						if omitScreenshot {
							reqObs.EncodedJPEG = nil
							reqInspectJPEG = nil
							reqInspectTransform = nil
							reqRecalledSeq = 0
							reqRecalledJPEG = nil
							activeImg = nil
							nextImgBytes = 0
							planReq.Observation = reqObs
							planReq.InspectJPEG = nil
							planReq.InspectTransform = nil
							planReq.RecalledStepSeq = 0
							planReq.RecalledJPEG = nil
							planReq.OmitScreenshot = true
						}
						syncMetrics()
						pReq.PlanRequest = planReq
						pReq.PrefixTurns = prefixMem.SnapshotTurns()
						pReq.TargetKey = prefixTarget
						pReq.PrefixEpoch = prefixMem.PrefixEpoch()
						pReq.MaxRemainingImageBytes = calcRemainingImageBytes()
						plan, callMeta, pErr = prefixPlanner.PlanWithPrefix(ctx, pReq)
					} else {
						callMeta = PrefixCallMeta{}
					}
				}
				recordMetaForCall(callMeta, pErr, activeImg, omitScreenshot, reqWaitMotion)
				turnCallMeta = callMeta
				if !callMeta.Target.IsZero() {
					turnCallTarget = normalizePlannerTargetKey(callMeta.Target)
				} else {
					turnCallTarget = prefixTarget
				}
				if pErr == nil {
					plannerSawLiveCurrentFrame = !omitScreenshot && len(reqRecalledJPEG) == 0 && len(selectPlannerImageJPEG(planReq)) > 0 && callMeta.ImagesInWire > 0
					if !e.epochValid(startEpoch) {
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during planning"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					if _, postPlanGoalVer := e.currentGoalSnapshot(); postPlanGoalVer != prePlanGoalVer {
						syncGoalUpdate()
						planDiscardedForSteer = true
						break
					}
				}
				turnReqUserText = buildFastActUserPromptText(planReq)
				turnUsedZoomCrop = len(reqInspectJPEG) > 0 || len(reqRecalledJPEG) > 0
				if !omitScreenshot && !isSensObs && !turnUsedZoomCrop && len(reqObs.EncodedJPEG) > 0 {
					turnHistImg = reqObs.EncodedJPEG
					pendingHistExtraImg = reqWaitMotion
				} else {
					turnHistImg = nil
					pendingHistExtraImg = nil
				}
			} else {
				plan, pErr = e.cfg.Planner.Plan(ctx, planReq)
				if pErr == nil {
					plannerSawLiveCurrentFrame = !omitScreenshot && len(reqRecalledJPEG) == 0 && len(selectPlannerImageJPEG(planReq)) > 0
				}
			}
			infDur := time.Since(tInf)
			telemetry.DefaultActionStageRecorder().Record(telemetry.StageModelRTT, infDur)
			lastPlannerRTTMS = max(infDur.Milliseconds(), 0)
			if e.cfg.Clocks != nil {
				e.cfg.Clocks.Record(telemetry.ClockInf, infDur)
			}
			if pErr != nil {
				if IsRecoverableSchemaError(pErr) {
					pendingInspect = nil
					if schemaRetries < maxSchemaRepairRetries {
						schemaRetries++
						repairHint = formatSchemaRepairHint(pErr)
						continue
					}
					res.Status = RunPausedRejected
					res.Detail = fmt.Sprintf("planner returned invalid action schema after %d repair retries: %v", maxSchemaRepairRetries, pErr)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, pErr
				}
				res.Status = RunFailed
				res.Detail = pErr.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return res, pErr
			}
			// Never persist model-emitted working_memory from sensitive observations (even in full_auto).
			if !isSensObs {
				if wm := sanitizeWorkingMemoryNote(plan.WorkingMemory); wm != "" {
					latestWorkingMemory = wm
					if prefixMem != nil {
						prefixMem.SetWorkingMemory(wm)
					}
				}
			}
			if cq := sanitizePlannerText(plan.ClarifyQuestion); cq != "" {
				res.Status = RunPausedClarification
				res.ClarifyQuestion = cq
				res.Summary = sanitizePlannerText(plan.Summary)
				res.Detail = "planner requested user clarification before acting"
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
			// 3-turn consecutive UNSUBMITTED planner refusal circuit breaker (Codex P0-3: applies ONLY
			// before any OS action is proposed; NEVER retries broker denials, unknown, or unverified steps).
			if plan.Refused {
				planRefused = true
				break
			}
			consecutiveRefusals = 0
			if plan.Done {
				// Enforce unresolved side-effect failure guard BEFORE checking PlannerReflectOff,
				// regardless of whether plan.Actions is empty or mixed with done:true.
				if unresolvedFailure != nil {
					errSummary := sanitizeSideEffectErrSummary(unresolvedFailure.Reason)
					if errSummary == "" {
						errSummary = "unknown error"
					}
					if sideEffectDoneRejections < maxReflectDoneRejections {
						sideEffectDoneRejections++
						doneRejections++
						adv := fmt.Sprintf("Previous side-effect action failed and was not completed (%s); verify and retry an alternative action or ask a clarify_question instead of declaring done.", errSummary)
						if usePrefix && !turnCommitted {
							commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, firstNonEmpty(plan.Summary, "premature done rejected after failed side-effect"), "rejected", false)
							turnCommitted = true
						}
						advisoryHint = appendAdvisoryIfMissing(advisoryHint, adv)
						seq++
						nextSeq = seq
						if extraDoneLoopMargin < maxReflectDoneRejections {
							extraDoneLoopMargin++
							maxLoopTurns++
							if res.StepsRun >= stepCeiling {
								stepCeiling++
							}
						}
						planDiscardedForSteer = true
						break
					}
					cq := fmt.Sprintf("Previous side-effect action failed and was not completed (%s)", errSummary)
					res.Status = RunPausedClarification
					res.ClarifyQuestion = cq
					res.Summary = sanitizePlannerText(plan.Summary)
					res.Detail = cq
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if usePrefix && reflectMode != config.PlannerReflectOff {
					doneReflectObs := before
					if !baseBudgetOmit && len(inspectJPEG) == 0 && len(plannerObs.EncodedJPEG) > 0 {
						doneReflectObs = plannerObs
					}
					rDec, rStatus := runReflect("done_gate", doneReflectObs, seq, baseBudgetOmit)
					switch rStatus {
					case reflectStatusCanceled:
						res.Status = RunStoppedEpoch
						res.Detail = ctx.Err().Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, ctx.Err()
					case reflectStatusEpochLost:
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during done_gate reflection"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					case reflectStatusStaleGoal:
						syncGoalUpdate()
						planDiscardedForSteer = true
						advisoryHint = "User revised the task goal; preserve already verified steps and continue toward the updated goal."
						break
					case reflectStatusDegraded:
						if unresolvedFailure != nil {
							errSummary := sanitizeSideEffectErrSummary(unresolvedFailure.Reason)
							if errSummary == "" {
								errSummary = "unknown error"
							}
							cq := fmt.Sprintf("Completion check could not verify task while previous side-effect action remained unresolved (%s)", errSummary)
							res.Status = RunPausedClarification
							res.ClarifyQuestion = sanitizePlannerText(cq)
							res.Summary = sanitizePlannerText(plan.Summary)
							res.Detail = res.ClarifyQuestion
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						res.Status = RunCompleted
						res.Summary = plan.Summary
						res.Detail = "done unverified by reflector (degraded)"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					case reflectStatusOK:
						if rDec.GoalSatisfied {
							res.Status = RunCompleted
							res.Summary = plan.Summary
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if !rDec.ShouldContinue {
							cq := firstNonEmpty(rDec.FailureDiagnosis, rDec.NextActionPlan, "completion check could not confirm the goal")
							res.Status = RunPausedClarification
							res.ClarifyQuestion = cq
							res.Summary = sanitizePlannerText(plan.Summary)
							res.Detail = cq
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						doneRejections++
						metrics.ReflectorDoneRejections++
						commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, firstNonEmpty(plan.Summary, "premature done rejected"), "rejected", false)
						turnCommitted = true
						reflAdv := formatReflectionAdvisory(rDec, "done_gate")
						appendReflectTurn(seq, curGoalVer, reflAdv)
						if doneRejections >= maxReflectDoneRejections {
							cq := fmt.Sprintf("Completion check could not confirm the goal after %d attempts", doneRejections)
							if rDec.FailureDiagnosis != "" {
								cq = cq + ": " + rDec.FailureDiagnosis
							}
							res.Status = RunPausedClarification
							res.ClarifyQuestion = sanitizePlannerText(cq)
							res.Summary = sanitizePlannerText(plan.Summary)
							res.Detail = res.ClarifyQuestion
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						advisoryHint = reflAdv
						seq++
						nextSeq = seq
						if extraDoneLoopMargin < maxReflectDoneRejections {
							extraDoneLoopMargin++
							maxLoopTurns++
							if res.StepsRun >= stepCeiling {
								stepCeiling++
							}
						}
						planDiscardedForSteer = true
						break
					}
					if planDiscardedForSteer {
						break
					}
				}
				res.Status = RunCompleted
				res.Summary = plan.Summary
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
			if plan.RecallStep > 0 && plan.Action == nil {
				planTerminal = true
				break
			}
			if plan.InspectROI != nil && plan.Action == nil {
				planTerminal = true
				break
			}
			if len(plan.Actions) > 0 {
				if len(plan.Actions) > MaxBatchActions {
					vErr := &SchemaValidationError{
						Reason: fmt.Sprintf("actions batch has %d items, exceeding maximum %d (return 1..%d actions)", len(plan.Actions), MaxBatchActions, MaxBatchActions),
					}
					if schemaRetries < maxSchemaRepairRetries {
						schemaRetries++
						repairHint = formatSchemaRepairHint(vErr)
						continue
					}
					res.Status = RunPausedRejected
					res.Detail = fmt.Sprintf("planner returned invalid action schema after %d repair retries: %v", maxSchemaRepairRetries, vErr)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, vErr
				}
				batchActions = plan.Actions
				batchElemIDs = make([]int, len(plan.Actions))
				for i := 0; i < len(plan.Actions) && i < len(plan.ActionElementIDs); i++ {
					batchElemIDs[i] = plan.ActionElementIDs[i]
				}
			} else if plan.Action != nil {
				batchActions = []domain.Action{*plan.Action}
				batchElemIDs = []int{plan.TargetElementID}
			} else {
				vErr := &SchemaValidationError{Reason: "done=false requires a valid \"action\" or \"actions\" array"}
				if schemaRetries < maxSchemaRepairRetries {
					schemaRetries++
					repairHint = formatSchemaRepairHint(vErr)
					continue
				}
				res.Status = RunPausedRejected
				res.Detail = fmt.Sprintf("planner returned invalid action schema after %d repair retries: %v", maxSchemaRepairRetries, vErr)
				res.Checkpoint = buildCheckpoint(false, true)
				return res, vErr
			}
			if vErr := validatePlannedBatch(batchActions, batchElemIDs, len(topAX)); vErr != nil {
				if schemaRetries < maxSchemaRepairRetries {
					schemaRetries++
					repairHint = formatSchemaRepairHint(vErr)
					continue
				}
				res.Status = RunPausedRejected
				res.Detail = fmt.Sprintf("planner returned invalid action schema after %d repair retries: %v", maxSchemaRepairRetries, vErr)
				res.Checkpoint = buildCheckpoint(false, true)
				return res, vErr
			}
			if inspectTransform != nil && len(batchActions) > 0 && batchElemIDs[0] == 0 {
				probeAct := batchActions[0]
				probeAct.Waypoints = slices.Clone(probeAct.Waypoints)
				if mapErr := mapActionCropToFull(&probeAct, *inspectTransform); mapErr != nil {
					maxX := max(inspectTransform.OutputWidth-1, 0)
					maxY := max(inspectTransform.OutputHeight-1, 0)
					cErr := &SchemaValidationError{
						Reason: fmt.Sprintf("Inspect Zoom Active crop dimensions are %dx%d px (valid x: 0..%d, y: 0..%d), but action[0] coordinates fell outside zoomed image bounds (%v); return coordinates strictly inside 0..%d x 0..%d of the zoomed crop or specify a 1-based element_id",
							inspectTransform.OutputWidth, inspectTransform.OutputHeight, maxX, maxY, mapErr, maxX, maxY),
					}
					if schemaRetries < maxSchemaRepairRetries {
						schemaRetries++
						repairHint = formatSchemaRepairHint(cErr)
						continue
					}
					res.Status = RunPausedRejected
					res.Detail = fmt.Sprintf("classic: map inspect crop coordinates to full frame failed: %v", mapErr)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, cErr
				}
			}
			if softUnchangedAntiRepeatActive && consecutiveUnchanged > 0 && strings.TrimSpace(lastUnchangedActionKey) != "" && batchActions[0].Kind != domain.ActionWait {
				candFirst, candMeta, _, rErr := resolveActionTarget(0, batchActions[0], batchElemIDs[0], before, plan.Summary)
				if rErr != nil {
					res.Status = RunPausedRejected
					res.Detail = rErr.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, rErr
				}
				resolvedFirst = candFirst
				resolvedFirstMeta = candMeta
				hasFirst = true
				if isDiscretePointerClick(resolvedFirst.Kind) && actionBucketKey(resolvedFirst) == lastUnchangedActionKey {
					if !antiRepeatRetried {
						antiRepeatRetried = true
						hasFirst = false
						resolvedFirstMeta = resolvedAXTargetMeta{}
						repairHint = fmt.Sprintf("Coordinate (%.0f,%.0f) is blocked because the previous click there produced no UI change; pick a different target, scroll, or finish", resolvedFirst.TargetPoint.X, resolvedFirst.TargetPoint.Y)
						continue
					}
					res.Status = RunPausedUnchangedScreen
					res.Detail = fmt.Sprintf("coordinate (%.0f,%.0f) is blocked because the previous click there produced no UI change", resolvedFirst.TargetPoint.X, resolvedFirst.TargetPoint.Y)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
			}
			break
		}
		if planDiscardedForSteer {
			continue
		}
		if planRefused {
			consecutiveRefusals++
			if consecutiveRefusals >= e.cfg.MaxConsecutiveRefusals {
				res.Status = RunPausedConsecutiveRefusals
				res.Summary = plan.Summary
				res.Detail = fmt.Sprintf("planner refused %d consecutive turns without submitting an OS action", consecutiveRefusals)
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
			advisoryHint = "Previous planning turn refused without proposing a safe action; either propose a valid bounded action, ask a clarification question, or return done=true."
			continue
		}
		// 2a-0. Zero-side-effect read-only historical frame recall step (purely in-memory, zero OS write).
		if planTerminal && plan.RecallStep > 0 && plan.Action == nil {
			if e.cfg.GroundingMode == "ax_only" {
				res.Status = RunPausedPrivacy
				res.Detail = "classic: recall_step screenshot access is forbidden in ax_only mode"
				res.Checkpoint = buildCheckpoint(false, true)
				return res, errors.New(res.Detail)
			}
			actionID := fmt.Sprintf("%s-s%03d", taskID, seq)
			res.StepsRun++
			lastStepWasVerifiedProgress = false
			found, ok := findRecallFrame(plan.RecallStep)
			if !ok || plan.RecallStep >= seq {
				var avail []string
				for _, rf := range recallHistory {
					if rf.seq < seq {
						avail = append(avail, fmt.Sprintf("#%d", rf.seq))
					}
				}
				msg := fmt.Sprintf("recall_step %d is unavailable", plan.RecallStep)
				if len(avail) > 0 {
					msg += " (available steps: " + strings.Join(avail, ", ") + ")"
				}
				res.Transcript = append(res.Transcript, StepTranscript{
					Seq:        seq,
					ActionID:   actionID,
					ActionKind: "recall_frame",
					Summary:    sanitizePlannerText(msg),
					Outcome:    "failed",
					Verified:   false,
				})
				commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, true, turnCallTarget, plan, turnCallMeta, "recall_frame unavailable", "failed", false)
				advisoryHint = msg + "; continue with the live screen or choose an available step number."
				seq++
				continue
			}
			rcCopy := recallFrameRecord{seq: found.seq, jpeg: bytes.Clone(found.jpeg)}
			pendingRecall = &rcCopy
			sum := firstNonEmpty(plan.Summary, fmt.Sprintf("recalled archived screenshot from step #%d", found.seq))
			recEntry := StepTranscript{
				Seq:        seq,
				ActionID:   actionID,
				ActionKind: "recall_frame",
				Summary:    sum,
				Outcome:    "verified",
				Verified:   true,
			}
			res.Transcript = append(res.Transcript, recEntry)
			commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, true, turnCallTarget, plan, turnCallMeta, sum, "verified", true)
			oscillating = false
			advisoryHint = textInterruptNotePending
			seq++
			continue
		}
		// 2a. Zero-side-effect read-only 2x zoom inspect step (v0.5.3): consumes 1 step budget,
		// NEVER proposes an OS write action, and fails closed if ROI intersects any sensitive region.
		if planTerminal && plan.InspectROI != nil && plan.Action == nil {
			if e.cfg.GroundingMode == "ax_only" {
				res.Status = RunPausedPrivacy
				res.Detail = "classic: inspect screenshot crop is forbidden in ax_only mode"
				res.Checkpoint = buildCheckpoint(false, true)
				return res, errors.New(res.Detail)
			}
			sensRects, sensErr := sensitiveRectsInFramePx(before)
			if sensErr != nil {
				res.Status = RunPausedPrivacy
				res.Detail = sensErr.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return res, sensErr
			}
			zoomJPEG, zt, zErr := grounding.CropAndZoomJPEG(before.EncodedJPEG, *plan.InspectROI, sensRects, grounding.DefaultZoomFactor)
			if errors.Is(zErr, grounding.ErrInspectSensitiveROI) {
				res.Status = RunPausedPrivacy
				res.Detail = zErr.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return res, zErr
			}
			actionID := fmt.Sprintf("%s-s%03d", taskID, seq)
			res.StepsRun++
			lastStepWasVerifiedProgress = false
			if zErr != nil {
				res.Transcript = append(res.Transcript, StepTranscript{
					Seq:        seq,
					ActionID:   actionID,
					ActionKind: "inspect",
					Summary:    sanitizePlannerText("inspect failed: " + zErr.Error()),
					Outcome:    "failed",
					Verified:   false,
				})
				commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, "inspect failed", "failed", false)
				advisoryHint = "Previous inspect_roi was invalid or out of bounds; choose a valid ROI inside the frame or propose a concrete action."
				if usePrefix && reflectMode != config.PlannerReflectOff {
					rDec, rStatus := runReflect("action_rejected_or_failed", before, seq, baseBudgetOmit)
					switch rStatus {
					case reflectStatusCanceled:
						res.Status = RunStoppedEpoch
						res.Detail = ctx.Err().Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, ctx.Err()
					case reflectStatusEpochLost:
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during reflection"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					case reflectStatusStaleGoal:
						syncGoalUpdate()
					case reflectStatusOK:
						if rDec.GoalSatisfied && !rDec.ShouldContinue {
							res.Status = RunCompleted
							res.Summary = firstNonEmpty(rDec.NextActionPlan, plan.Summary, "goal satisfied")
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if !rDec.GoalSatisfied && !rDec.ShouldContinue {
							cq := firstNonEmpty(rDec.FailureDiagnosis, rDec.NextActionPlan, "inspect failed")
							res.Status = RunPausedClarification
							res.ClarifyQuestion = cq
							res.Detail = cq
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						reflAdv := formatReflectionAdvisory(rDec, "action_rejected_or_failed")
						appendReflectTurn(seq, curGoalVer, reflAdv)
						advisoryHint = appendAdvisoryIfMissing(advisoryHint, reflAdv)
					}
				}
				seq++
				continue
			}
			roiDigest, roiOK := computeROIPixelDigest(before.EncodedJPEG, zt.CropRect, zt.FullWidth, zt.FullHeight)
			if roiOK {
				pendingInspect = &pendingInspectState{
					jpeg:        zoomJPEG,
					transform:   zt,
					windowID:    before.ActiveWindow.WindowID,
					displayRev:  before.DisplayRevision,
					targetRev:   before.TargetRevision,
					frameDigest: computeInteriorPerceptualDigest(before.EncodedJPEG),
					cropRect:    zt.CropRect,
					fullW:       zt.FullWidth,
					fullH:       zt.FullHeight,
					roiDigest:   roiDigest,
				}
			} else {
				pendingInspect = nil
			}
			sum := plan.Summary
			if sum == "" {
				sum = fmt.Sprintf("inspect 2x zoom (%.0f,%.0f %.0fx%.0f)", zt.CropRect.X, zt.CropRect.Y, zt.CropRect.Width, zt.CropRect.Height)
			}
			inspEntry := StepTranscript{
				Seq:        seq,
				ActionID:   actionID,
				ActionKind: "inspect",
				Summary:    sum,
				Outcome:    "verified",
				Verified:   true,
			}
			res.Transcript = append(res.Transcript, inspEntry)
			e.recordVerifiedStep(inspEntry)
			commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, sum, "verified", true)
			oscillating = false
			advisoryHint = textInterruptNotePending
			if usePrefix && reflectMode == config.PlannerReflectAlways {
				rDec, rStatus := runReflect("always", before, seq, baseBudgetOmit)
				switch rStatus {
				case reflectStatusCanceled:
					res.Status = RunStoppedEpoch
					res.Detail = ctx.Err().Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, ctx.Err()
				case reflectStatusEpochLost:
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked during reflection"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				case reflectStatusStaleGoal:
					syncGoalUpdate()
				case reflectStatusOK:
					if rDec.GoalSatisfied && !rDec.ShouldContinue {
						res.Status = RunCompleted
						res.Summary = firstNonEmpty(rDec.NextActionPlan, sum, "goal satisfied")
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					if !rDec.GoalSatisfied && !rDec.ShouldContinue {
						cq := firstNonEmpty(rDec.FailureDiagnosis, rDec.NextActionPlan, "reflection requested clarification")
						res.Status = RunPausedClarification
						res.ClarifyQuestion = cq
						res.Detail = cq
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					reflAdv := formatReflectionAdvisory(rDec, "always")
					appendReflectTurn(seq, curGoalVer, reflAdv)
					advisoryHint = appendAdvisoryIfMissing(advisoryHint, reflAdv)
				}
			}
			seq++
			continue
		}

		batchBefore := before
		stepBefore := before
		var prevSubActionKind domain.ActionKind
		var pendingFocusClickWinID string
		var lastBatchActionKey string
		var lastNonWaitActionKey string
		batchHasNonWait := false
		batchSawVerifiedChange := false
		batchTurnOutcome := "verified"
		batchTurnVerified := false
		batchTurnSummary := plan.Summary
		batchHadRejectedOrFailed := false
		latestObsForReflect := before

	batchLoop:
		for bi, rawAct := range batchActions {
			if bi > 0 {
				if res.StepsRun >= stepCeiling {
					break
				}
				if err := ctx.Err(); err != nil {
					res.Status = RunStoppedEpoch
					res.Detail = err.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, err
				}
				if !e.epochValid(startEpoch) {
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked during micro-batch"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if rawAct.Kind != domain.ActionWait && shouldSettleBetweenSubActions(prevSubActionKind, rawAct.Kind) {
					if err := sleepCtx(ctx, e.cfg.InterStepSettleDelay); err != nil {
						res.Status = RunStoppedEpoch
						res.Detail = err.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, err
					}
					if !e.epochValid(startEpoch) {
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during micro-batch settle"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
				}
			} else if !e.epochValid(startEpoch) {
				res.Status = RunStoppedEpoch
				res.Detail = "execution epoch revoked before proposal"
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}

			// Pure read-only zero-approval wait step: executes directly via timer/ctx without
			// touching ActionProposer, StepPersistence, or SafetyBroker write paths.
			if rawAct.Kind == domain.ActionWait {
				if batchElemIDs[bi] != 0 {
					res.Status = RunPausedRejected
					res.Detail = "classic: wait action must not specify element_id"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, errors.New(res.Detail)
				}
				if vErr := rawAct.Validate(); vErr != nil {
					res.Status = RunPausedRejected
					res.Detail = vErr.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, vErr
				}
				waitMS, wErr := rawAct.EffectiveWaitMS()
				if wErr != nil {
					res.Status = RunPausedRejected
					res.Detail = wErr.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, wErr
				}
				if rawAct.WaitUntilMS > 0 {
					rem := int(int64(rawAct.WaitUntilMS) - time.Since(taskStartMono).Milliseconds())
					switch {
					case rem <= 0:
						waitMS = 25
					case rem > domain.MaxActionWaitMS:
						waitMS = domain.MaxActionWaitMS
					default:
						waitMS = rem
					}
				}
				waitSum := sanitizePlannerText(rawAct.Summary)
				if waitSum == "" {
					waitSum = fmt.Sprintf("wait %dms", waitMS)
				}
				e.emitProgress("planning", seq, waitSum)
				if !batchHasNonWait && len(batchActions) == 1 && waitMS >= 400 && e.cfg.Observer != nil && imageAllowed && !isSensObs {
					wm, sErr := e.sleepAndCaptureWaitMotionStripWithMeta(ctx, startEpoch, time.Duration(waitMS)*time.Millisecond, before)
					if sErr != nil {
						res.Status = RunStoppedEpoch
						res.Detail = sErr.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, sErr
					}
					nextWaitMotionMeta = wm
				} else if err := sleepCtx(ctx, time.Duration(waitMS)*time.Millisecond); err != nil {
					res.Status = RunStoppedEpoch
					res.Detail = err.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, err
				}
				if !e.epochValid(startEpoch) {
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked during wait"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				actionID := fmt.Sprintf("%s-s%03d", taskID, seq)
				waitEntry := StepTranscript{
					Seq:        seq,
					ActionID:   actionID,
					ActionKind: string(domain.ActionWait),
					Summary:    waitSum,
					Outcome:    "verified",
					Verified:   true,
				}
				res.StepsRun++
				res.Transcript = append(res.Transcript, waitEntry)
				e.recordVerifiedStep(waitEntry)
				if !batchHasNonWait {
					batchTurnOutcome = "verified"
					batchTurnVerified = true
					batchTurnSummary = firstNonEmpty(batchTurnSummary, waitSum)
				}
				seq++
				nextSeq = seq
				prevSubActionKind = domain.ActionWait
				lastStepWasVerifiedProgress = false
				lastActionUnconfirmedHighRisk = false
				recordActionForOscillation("wait", false)
				if batchHasNonWait {
					// Preserve prior non-wait action key and batchBefore baseline for cross-turn stall checks.
					lastBatchActionKey = lastNonWaitActionKey
					if bi == len(batchActions)-1 && !batchSawVerifiedChange && len(batchBefore.EncodedJPEG) > 0 && lastNonWaitActionKey != "" {
						pendingVerifiedBefore = &verifiedScreenBaseline{
							digest:      computeInteriorPerceptualDigest(batchBefore.EncodedJPEG),
							windowID:    batchBefore.ActiveWindow.WindowID,
							windowTitle: batchBefore.ActiveWindow.Title,
							actionKey:   lastNonWaitActionKey,
						}
					}
				} else {
					lastBatchActionKey = "wait"
					consecutiveWaits++
					if pendingWaitBaseline == nil && len(before.EncodedJPEG) > 0 {
						pendingWaitBaseline = &verifiedScreenBaseline{
							digest:      computeInteriorPerceptualDigest(before.EncodedJPEG),
							windowID:    before.ActiveWindow.WindowID,
							windowTitle: before.ActiveWindow.Title,
							actionKey:   "wait",
						}
					}
					if consecutiveWaits > maxConsecutivePureWaits && pendingWaitBaseline != nil && len(before.EncodedJPEG) > 0 {
						sameWaitWin := before.ActiveWindow.WindowID == pendingWaitBaseline.windowID &&
							before.ActiveWindow.Title == pendingWaitBaseline.windowTitle
						curWaitDigest := computeInteriorPerceptualDigest(before.EncodedJPEG)
						if sameWaitWin && curWaitDigest.unchangedFrom(pendingWaitBaseline.digest) {
							consecutiveUnchanged++
							if lastUnchangedActionKey == "wait" {
								sameActionUnchanged++
							} else {
								sameActionUnchanged = 0
								lastUnchangedActionKey = "wait"
							}
							waitHint := unchangedLevel1AdvisoryText
							if consecutiveUnchanged >= 2 {
								waitHint = sameActionAdvisoryText
							}
							advisoryHint = appendAdvisoryIfMissing(advisoryHint, waitHint)
							if consecutiveUnchanged >= e.cfg.UnchangedScreenLimit {
								res.Status = RunPausedUnchangedScreen
								res.Detail = fmt.Sprintf("screen unchanged after %d consecutive wait steps (unchanged count %d)", consecutiveWaits, consecutiveUnchanged)
								res.Checkpoint = buildCheckpoint(false, true)
								return res, nil
							}
						}
					}
				}
				if consecutiveOscillations >= maxConsecutiveOscillations {
					res.Status = RunPausedUnchangedScreen
					res.Detail = fmt.Sprintf("repeated action oscillation detected across %d consecutive turns; paused safely", consecutiveOscillations)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if bi < len(batchActions)-1 {
					break batchLoop
				}
				continue
			}

			// 3. Resolve element_id, crop unprojection, AX/VLM grounding, and local risk pre-evaluation.
			var act domain.Action
			var targetMeta resolvedAXTargetMeta
			if bi == 0 && hasFirst {
				act = resolvedFirst
				targetMeta = resolvedFirstMeta
			} else {
				var stopBatch bool
				var rErr error
				act, targetMeta, stopBatch, rErr = resolveActionTarget(bi, rawAct, batchElemIDs[bi], stepBefore, plan.Summary)
				if rErr != nil {
					res.Status = RunPausedRejected
					res.Detail = rErr.Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, rErr
				}
				if stopBatch {
					pendingVerifiedBefore = nil
					break
				}
			}
			if bi == 0 && act.LeadMS > 0 {
				if batchElemIDs[bi] > 0 {
					act.LeadMS = 0
				} else if len(activeTracks) > 0 && !isSensObs && !before.SelfPolluted {
					applyMotionLeadToAction(&act, activeTracks, before, currMotionW, currMotionH, runtime.GOOS)
				}
			}
			// Toggle / Checkbox Idempotency (P1-8): skip clicking an already-satisfied toggle/checkbox
			// on step 0 when the prompt expresses an explicit single-purpose toggle intent and the
			// resolved AX control actually matches the user's requested toggle label.
			if bi == 0 && res.StepsRun == 0 && len(batchActions) == 1 && act.Kind == domain.ActionClick {
				if wantChecked, toggleTarget, hasToggle := desiredToggleIntentFromPrompt(curPrompt); hasToggle {
					if targetEl := resolveClickAXElement(batchElemIDs[0], topAX, rawAXEls, act.TargetPoint, stepBefore); targetEl != nil &&
						targetEl.Checked != nil &&
						*targetEl.Checked == wantChecked &&
						toggleElementMatchesRequestedTarget(targetEl, toggleTarget) {
						return RunResult{
							TaskID:     taskID,
							Status:     RunCompleted,
							Summary:    fmt.Sprintf("Control %q is already in requested state", sanitizePlannerText(targetEl.Name)),
							Transcript: slices.Clone(res.Transcript),
							Checkpoint: buildCheckpoint(false, true),
						}, nil
					}
				}
			}
			if bi > 0 && softUnchangedAntiRepeatActive && consecutiveUnchanged > 0 && strings.TrimSpace(lastUnchangedActionKey) != "" &&
				isDiscretePointerClick(act.Kind) && actionBucketKey(act) == lastUnchangedActionKey {
				res.Status = RunPausedUnchangedScreen
				res.Detail = fmt.Sprintf("coordinate (%.0f,%.0f) is blocked because the previous click there produced no UI change", act.TargetPoint.X, act.TargetPoint.Y)
				res.Checkpoint = buildCheckpoint(false, true)
				return res, nil
			}
			if lastUnconfirmedTextKey != "" {
				if stepBefore.ActiveWindow.WindowID != lastUnconfirmedTextWindowID || stepBefore.TargetRevision != lastUnconfirmedTextTargetRev {
					clearUnconfirmedTextGuard()
				} else if act.Kind == domain.ActionText &&
					unconfirmedTextGuardKey(stepBefore.ActiveWindow.WindowID, stepBefore.TargetRevision, act.Text) == lastUnconfirmedTextKey {
					consecutiveUnchanged++
					sameActionUnchanged++
					lastUnchangedActionKey = lastUnconfirmedTextKey
					softUnchangedAntiRepeatActive = true
					lastStepWasVerifiedProgress = false
					lastActionUnconfirmedHighRisk = false
					batchTurnOutcome = "rejected"
					batchTurnVerified = false
					batchHasNonWait = true
					pendingVerifiedBefore = nil
					advisoryHint = appendAdvisoryIfMissing(
						fmt.Sprintf("Reflection [Level %d/3]: Previous text input produced no confirmed focus, value, or local pixel change (progress_unconfirmed); repeated identical text input in the same window and target revision was blocked before dispatch — click/focus the input field first or choose another strategy.", min(consecutiveUnchanged, 2)),
						textInterruptNotePending,
					)
					if consecutiveUnchanged >= e.cfg.UnchangedScreenLimit {
						res.Status = RunPausedUnchangedScreen
						res.Detail = fmt.Sprintf("repeated unconfirmed text input blocked deterministically after %d unchanged attempts (progress_unconfirmed); click/focus the input field first or choose another strategy", consecutiveUnchanged)
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					break batchLoop
				}
			}
			explicitOrTaskBrowser := ""
			if act.Kind == domain.ActionOpenURL {
				intent := domain.AnalyzePromptBrowserIntent(curPrompt, runtime.GOOS)
				if strings.TrimSpace(act.App) != "" {
					cleanApp, bErr := domain.ValidateOpenURLBrowserTarget(act.App, runtime.GOOS)
					if bErr != nil {
						res.Status = RunPausedRejected
						res.Detail = bErr.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, bErr
					}
					if intent.IsNegated(cleanApp) {
						if intent.Affirmative != "" {
							act.App = intent.Affirmative
							act.DisableBrowserInheritance = false
							explicitOrTaskBrowser = intent.Affirmative
						} else {
							act.App = ""
							act.DisableBrowserInheritance = true
							explicitOrTaskBrowser = ""
						}
					} else {
						act.App = cleanApp
						act.DisableBrowserInheritance = false
						explicitOrTaskBrowser = cleanApp
					}
				} else {
					if intent.Affirmative != "" {
						act.App = intent.Affirmative
						act.DisableBrowserInheritance = false
						explicitOrTaskBrowser = intent.Affirmative
					} else if intent.Blocked() {
						act.App = ""
						act.DisableBrowserInheritance = true
					} else {
						_, fgIsBrowser := domain.CanonicalBrowserForWindow(stepBefore.ActiveWindow, runtime.GOOS)
						if fgIsBrowser {
							// Leave act.App == "" (DisableBrowserInheritance == false) so SafetyBroker
							// authoritatively stamps its fresh lock-held foreground browser (1 A).
							// Do NOT overwrite lastOpenedBrowser with foreground-inherited browser.
						} else if lastOpenedBrowser != "" {
							act.App = lastOpenedBrowser
							act.DisableBrowserInheritance = false
							explicitOrTaskBrowser = lastOpenedBrowser
						}
					}
				}
			}

			riskEval := decision.EvaluateRiskFailClosed(
				ctx,
				e.cfg.Decider,
				&stepBefore,
				act.BaseRisk,
				decision.Question{
					Name:         "risk",
					Kind:         decision.KindPredicate,
					Instructions: "Does this planned desktop action involve sensitive credentials, payment, deletion, or unexpected UI state?",
				},
				0.70,
				0.60,
			)
			if riskEval.EffectiveRisk > act.BaseRisk {
				act.BaseRisk = riskEval.EffectiveRisk
			}

			// 4. Deterministic logical step actionID (independent of epoch!) persisted BEFORE proposing to SafetyBroker
			// so epoch bumps or restarts can NEVER silently duplicate logical step seq (Codex P0-2 & P1-2).
			actionID := fmt.Sprintf("%s-s%03d", taskID, seq)
			if e.cfg.Steps != nil {
				if err := e.cfg.Steps.RecordPendingStep(ctx, PendingStepIntent{
					TaskID:     taskID,
					Seq:        seq,
					ActionID:   actionID,
					Epoch:      startEpoch,
					ActionKind: string(act.Kind),
					Summary:    act.Summary,
				}); err != nil {
					res.Status = RunPausedUnknown
					res.Detail = fmt.Sprintf("persist pending step failed (aborted before dispatch): %v", err)
					res.Checkpoint = buildCheckpoint(true, false)
					return res, err
				}
			}

			// 5. Submit proposal strictly via ports.ActionProposer (SafetyBroker IPC).
			// Leave process-local DisplayRevision/TargetRevision unset (0) so cross-process
			// Observer counter differences between fresh dive-runtime and persistent dive-broker
			// never cause false drift rejections; SafetyBroker enforces TargetWindowID + Bounds
			// on Propose and pins its own local DisplayRevision/TargetRevision across approval.
			e.emitProgress("executing", seq, act.Summary)
			t0 := time.Now()
			prop := domain.ActionProposal{
				ActionID:      actionID,
				SessionID:     e.cfg.SessionID,
				Epoch:         startEpoch,
				PrincipalID:   e.cfg.PrincipalID,
				PrincipalRole: e.cfg.PrincipalRole,
				ObservationID: stepBefore.ObservationID,
				Action:        act,
			}
			if (isDiscretePointerClick(act.Kind) || act.Kind == domain.ActionMove) &&
				(targetMeta.Role != "" || targetMeta.Name != "" || targetMeta.NeighborFingerprint != "") {
				prop.TargetRole = targetMeta.Role
				prop.TargetName = targetMeta.Name
				prop.NeighborFingerprint = targetMeta.NeighborFingerprint
			}
			if bi == 0 && plannerSawLiveCurrentFrame && !isSensObs && !stepBefore.CapturedAt.IsZero() &&
				len(stepBefore.EncodedJPEG) > 0 && isRepeatClickGuardActionKind(act.Kind) {
				if grid := computeClassicObservedTargetGrid(act, stepBefore); grid != "" {
					prop.ObservedTargetGrid = grid
					prop.ObservedAtUnixNano = stepBefore.CapturedAt.UTC().UnixNano()
				}
			}
			tAct := time.Now()
			propRes, propErr := e.cfg.Proposer.Propose(ctx, prop)
			telemetry.DefaultActionStageRecorder().Record(telemetry.StageActExec, time.Since(tAct))
			dispDur := time.Since(t0)
			if e.cfg.Clocks != nil {
				e.cfg.Clocks.Record(telemetry.ClockDisp, dispDur)
			}
			latencyMS := float64(dispDur.Microseconds()) / 1000.0
			res.StepsRun++

			finalizeWithLabel := func(outcome domain.Outcome, label string, verified bool, extraNote string) error {
				stepSummary := act.Summary
				if extraNote != "" {
					if stepSummary == "" {
						stepSummary = extraNote
					} else {
						stepSummary = stepSummary + " | " + extraNote
					}
				}
				entry := StepTranscript{
					Seq:        seq,
					ActionID:   actionID,
					ActionKind: string(act.Kind),
					Summary:    stepSummary,
					Outcome:    label,
					Verified:   verified,
				}
				res.Transcript = append(res.Transcript, entry)
				if verified {
					e.recordVerifiedStep(entry)
				}
				if e.cfg.Steps != nil {
					return e.cfg.Steps.FinalizeStep(ctx, taskID, actionID, outcome, verified, latencyMS)
				}
				return nil
			}
			finalize := func(outcome domain.Outcome, verified bool, extraNote string) error {
				return finalizeWithLabel(outcome, outcomeLabel(outcome), verified, extraNote)
			}

			// 6. Strict outcome state machine — NEVER auto-retry ambiguous/submitted-unverified/unknown actions (Codex P0-2)
			// AND NEVER swallow FinalizeStep persistence errors (Codex P2-3, ZCode P2-2).
			textInterruptNote := interruptedTextNote(act, propRes, propErr)
			if textInterruptNote != "" {
				textInterruptNotePending = textInterruptNote
				advisoryHint = textInterruptNote
			}
			if propErr != nil {
				outcome := propRes.Outcome
				if outcome == domain.OutcomeNotStarted {
					outcome = domain.OutcomeUnknown
				}
				fErr := finalize(outcome, false, textInterruptNote)
				canDriftRetry := outcome == domain.OutcomeRejected &&
					!propRes.ApprovalRequired &&
					strings.TrimSpace(propRes.ChallengeID) == "" &&
					!propRes.ProgressUnconfirmed &&
					propRes.DispatchedRunes == 0 &&
					isPreDispatchVisualDriftError(propErr) &&
					consecutiveDriftRetries < maxPreDispatchDriftRetries
				if canDriftRetry {
					if fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize pre-dispatch drift rejection failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					consecutiveDriftRetries++
					recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, propErr.Error())
					batchTurnOutcome = "rejected"
					batchTurnVerified = false
					batchHadRejectedOrFailed = true
					pendingInspect = nil
					pendingVerifiedBefore = nil
					seq++
					nextSeq = seq
					if err := sleepCtx(ctx, preDispatchDriftRetryDelay); err != nil {
						res.Status = RunStoppedEpoch
						res.Detail = err.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, err
					}
					if !e.epochValid(startEpoch) {
						res.Status = RunStoppedEpoch
						res.Detail = "execution epoch revoked during pre-dispatch visual drift retry"
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					driftNote := "The screen around the target changed while planning (e.g., page finished loading or an animation/popup moved). Re-evaluate the target on this fresh screenshot before acting."
					advisoryHint = appendAdvisoryIfMissing(driftNote, textInterruptNote)
					break batchLoop
				}
				canQuietYield := outcome == domain.OutcomeRejected &&
					!propRes.ApprovalRequired &&
					strings.TrimSpace(propRes.ChallengeID) == "" &&
					!propRes.ProgressUnconfirmed &&
					propRes.DispatchedRunes == 0 &&
					isQuietPeriodActiveError(propErr)
				if canQuietYield {
					if fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize quiet-period yield failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, propErr.Error())
					batchTurnOutcome = "rejected"
					batchTurnVerified = false
					batchHadRejectedOrFailed = true
					pendingInspect = nil
					pendingVerifiedBefore = nil
					seq++
					nextSeq = seq
					e.emitProgress("yielding", seq, "human_input_yield")
					advisoryHint = appendAdvisoryIfMissing(humanInputYieldedAdvisoryText, textInterruptNote)
					break batchLoop
				}
				if outcome == domain.OutcomeRejected || outcome == domain.OutcomeFailed {
					recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, propErr.Error())
					if !turnCommitted {
						commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, firstNonEmpty(act.Summary, plan.Summary), outcomeLabel(outcome), false)
						turnCommitted = true
					}
					// Fail-closed invariant: Reflector may ONLY provide a read-only sanitized diagnosis
					// when persistence succeeded and zero side effects occurred; it MUST NEVER override
					// fail-closed pause/fail status, CheckpointState, or auto-retry the step.
					if usePrefix && reflectMode != config.PlannerReflectOff &&
						fErr == nil &&
						!propRes.ApprovalRequired &&
						strings.TrimSpace(propRes.ChallengeID) == "" &&
						!propRes.ProgressUnconfirmed &&
						propRes.DispatchedRunes == 0 &&
						ctx.Err() == nil && e.epochValid(startEpoch) {
						turnReflected = true
						rDec, rStatus := runReflect("action_rejected_or_failed", before, seq, baseBudgetOmit)
						switch rStatus {
						case reflectStatusStaleGoal:
							syncGoalUpdate()
						case reflectStatusOK:
							if rDec.FailureDiagnosis != "" {
								res.ClarifyQuestion = sanitizePlannerText(rDec.FailureDiagnosis)
								propErr = fmt.Errorf("%w; reflection: %s", propErr, rDec.FailureDiagnosis)
							}
						}
					}
				}
				if outcome == domain.OutcomeRejected {
					res.Status = RunPausedRejected
					res.Checkpoint = buildCheckpoint(false, false)
				} else {
					res.Status = RunPausedUnknown
					res.Checkpoint = buildCheckpoint(true, false)
				}
				if textInterruptNote != "" {
					res.Detail = propErr.Error() + "; " + textInterruptNote
				} else {
					res.Detail = propErr.Error()
				}
				return res, propErr
			}

			requiredApproval := propRes.ApprovalRequired || strings.TrimSpace(propRes.ChallengeID) != ""
			if propRes.ApprovalRequired {
				if e.cfg.WaitApproval == nil {
					if fErr := finalize(domain.OutcomeNotStarted, false, textInterruptNote); fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize approval pause failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					res.Status = RunPausedApproval
					res.ChallengeID = propRes.ChallengeID
					res.Detail = propRes.Reason
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}

				// Durable approval continuation: keep step pending in StepPersistence while awaiting
				// broker-authoritative resolution (NEVER re-propose the same actionID).
				e.emitProgress("awaiting_approval", seq, propRes.Reason)
				tApp := time.Now()
				waited, wErr := e.cfg.WaitApproval(ctx, prop.ActionID, startEpoch)
				telemetry.DefaultActionStageRecorder().Record(telemetry.StageApprovalWait, time.Since(tApp))
				latencyMS = float64(time.Since(t0).Microseconds()) / 1000.0
				if wErr != nil {
					_ = finalize(domain.OutcomeUnknown, false, textInterruptNote)
					res.Status = RunPausedUnknown
					res.ChallengeID = propRes.ChallengeID
					res.Detail = wErr.Error()
					res.Checkpoint = buildCheckpoint(true, false)
					return res, wErr
				}
				if waited.ActionID != "" && waited.ActionID != prop.ActionID {
					_ = finalize(domain.OutcomeUnknown, false, textInterruptNote)
					res.Status = RunPausedUnknown
					res.ChallengeID = propRes.ChallengeID
					res.Detail = "approval wait returned mismatched action ID"
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if waited.Epoch != 0 && waited.Epoch != startEpoch {
					_ = finalize(domain.OutcomeUnknown, false, textInterruptNote)
					res.Status = RunPausedUnknown
					res.ChallengeID = propRes.ChallengeID
					res.Detail = fmt.Sprintf("execution epoch changed during approval wait (%d -> %d)", startEpoch, waited.Epoch)
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if waited.Outcome == domain.OutcomeNotStarted {
					_ = finalize(domain.OutcomeUnknown, false, textInterruptNote)
					res.Status = RunPausedUnknown
					res.ChallengeID = propRes.ChallengeID
					res.Detail = "approval wait ended without a terminal broker outcome"
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if waited.Outcome == domain.OutcomeRejected &&
					!waited.ProgressUnconfirmed &&
					waited.DispatchedRunes == 0 &&
					isQuietPeriodActiveReason(waited.Reason) {
					if fErr := finalize(domain.OutcomeRejected, false, ""); fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize quiet-period yield failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, waited.Reason)
					batchTurnOutcome = "rejected"
					batchTurnVerified = false
					batchHadRejectedOrFailed = true
					pendingInspect = nil
					pendingVerifiedBefore = nil
					seq++
					nextSeq = seq
					yielded, qErr := e.waitQuietPeriod(ctx, seq, startEpoch)
					if qErr != nil {
						res.Status = RunStoppedEpoch
						res.Detail = qErr.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, qErr
					}
					if !yielded {
						e.emitProgress("yielding", seq, "human_input_yield")
					}
					advisoryHint = appendAdvisoryIfMissing(humanInputYieldedAdvisoryText, textInterruptNote)
					break batchLoop
				}
				propRes.Outcome = waited.Outcome
				propRes.Reason = waited.Reason
				propRes.ApprovalRequired = false
				propRes.DispatchedRunes = waited.DispatchedRunes
				propRes.ProgressUnconfirmed = waited.ProgressUnconfirmed
				if note := interruptedTextNote(act, propRes, nil); note != "" {
					textInterruptNote = note
					textInterruptNotePending = note
					advisoryHint = note
				}
			}

			switch propRes.Outcome {
			case domain.OutcomeVerified:
				if fErr := finalize(domain.OutcomeVerified, true, textInterruptNote); fErr != nil {
					res.Status = RunPausedUnknown
					res.Detail = fmt.Sprintf("finalize verified step failed: %v", fErr)
					res.Checkpoint = buildCheckpoint(true, false)
					return res, fErr
				}
				consecutiveDriftRetries = 0
				if pendingFocusClickWinID != "" && act.Kind == domain.ActionText && stepBefore.ActiveWindow.WindowID == pendingFocusClickWinID &&
					unresolvedFailure != nil && unresolvedFailure.RecoveryMode == "no_visual_delta_click" {
					unresolvedFailure = nil
					sideEffectDoneRejections = 0
				}
				pendingFocusClickWinID = ""
				clearUnresolvedFailureIfMatched(act, prop, stepBefore.ActiveWindow.WindowID)
				if isVerifiedOSMutatingStep(act.Kind, "verified", true) {
					metrics.VerifiedMutatingSteps++
				}
				if act.Hold {
					hasHeldInput = true
				} else if act.Kind == domain.ActionRelease {
					hasHeldInput = false
				}
				if !isSensObs {
					switch act.Kind {
					case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
						if act.TargetPoint.Valid() {
							pt := act.TargetPoint
							lastLandingPt = &pt
							lastLandingWinID = stepBefore.ActiveWindow.WindowID
						}
					case domain.ActionDrag:
						if act.EndPoint.Valid() {
							pt := act.EndPoint
							lastLandingPt = &pt
							lastLandingWinID = stepBefore.ActiveWindow.WindowID
						}
					case domain.ActionOpenURL, domain.ActionOpenApp, domain.ActionFocusWindow:
						lastLandingPt = nil
						lastLandingWinID = ""
					}
				}
				batchTurnOutcome = "verified"
				batchTurnVerified = true
				batchTurnSummary = firstNonEmpty(act.Summary, batchTurnSummary)
				commitOpenedBrowser(act, explicitOrTaskBrowser)
				if textInterruptNote == "" {
					textInterruptNotePending = ""
				}
				softUnchangedAntiRepeatActive = false
				consecutiveWaits = 0
				pendingWaitBaseline = nil
				batchHasNonWait = true
				seq++
				nextSeq = seq
				prevSubActionKind = act.Kind
				lastBatchActionKey = actionBucketKey(act)
				lastNonWaitActionKey = lastBatchActionKey
				lastActionUnconfirmedHighRisk = (act.Irreversible || act.BaseRisk >= domain.RiskL3HighRisk) && propRes.ProgressUnconfirmed
				lastStepWasVerifiedProgress = !lastActionUnconfirmedHighRisk && hasObservedChangeFromBaseline(before)
				if lastStepWasVerifiedProgress {
					clearUnconfirmedTextGuard()
				}
				allowAAARepeat := isLinearProgressActionKind(act.Kind) && lastStepWasVerifiedProgress
				prevConsecOsc := recordActionForOscillation(lastBatchActionKey, allowAAARepeat)
				if prevConsecOsc > 0 && !oscillating && lastStepWasVerifiedProgress {
					clearOscillationHistory()
				}
				updateProgressBaseline(before)
				if act.Kind == domain.ActionScroll {
					lastScrollOrHighMotionAt = time.Now()
				}
				if !e.epochValid(startEpoch) {
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked after verified step"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if consecutiveOscillations >= maxConsecutiveOscillations {
					res.Status = RunPausedUnchangedScreen
					res.Detail = fmt.Sprintf("repeated action oscillation detected across %d consecutive turns; paused safely", consecutiveOscillations)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if act.Kind == domain.ActionScroll {
					if err := sleepCtx(ctx, e.cfg.PostScrollSettleDelay); err != nil {
						res.Status = RunStoppedEpoch
						res.Detail = err.Error()
						res.Checkpoint = buildCheckpoint(false, true)
						return res, err
					}
				}
				if isNavigationActionKind(act.Kind) && bi < len(batchActions)-1 {
					pendingVerifiedBefore = nil
					break batchLoop
				}
				if bi == len(batchActions)-1 {
					if !batchSawVerifiedChange && len(batchBefore.EncodedJPEG) > 0 {
						pendingVerifiedBefore = &verifiedScreenBaseline{
							digest:      computeInteriorPerceptualDigest(batchBefore.EncodedJPEG),
							windowID:    batchBefore.ActiveWindow.WindowID,
							windowTitle: batchBefore.ActiveWindow.Title,
							actionKey:   lastBatchActionKey,
						}
					} else {
						pendingVerifiedBefore = nil
					}
				}

			case domain.OutcomeSubmitted:
				// Codex P0-2 & ZCode P2-7: Verify epoch BEFORE post-action capture, then require substantive
				// PostVerifier confirmation before advancing; otherwise PAUSE cleanly.
				if !e.epochValid(startEpoch) {
					_ = finalize(domain.OutcomeSubmitted, false, textInterruptNote)
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked before post-action verification"
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if e.cfg.PostVerifier == nil && e.cfg.PostVerifierEx == nil {
					_ = finalize(domain.OutcomeSubmitted, false, textInterruptNote)
					res.Status = RunPausedUnverified
					res.Detail = "action submitted to OS without PostVerifier; paused to prevent duplicate execution"
					if textInterruptNote != "" {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if act.Kind == domain.ActionScroll {
					lastScrollOrHighMotionAt = time.Now()
					if err := sleepCtx(ctx, e.cfg.PostScrollSettleDelay); err != nil {
						_ = finalize(domain.OutcomeSubmitted, false, textInterruptNote)
						res.Status = RunStoppedEpoch
						res.Detail = err.Error()
						res.Checkpoint = buildCheckpoint(true, false)
						return res, err
					}
				}
				var after domain.ObservationSnapshot
				var capErr error
				if act.Kind == domain.ActionOpenURL || act.Kind == domain.ActionOpenApp || act.Kind == domain.ActionFocusWindow {
					after, capErr = e.waitForNavigationSettle(ctx, startEpoch, stepBefore)
				} else {
					after, capErr = e.captureSafeObservation(ctx, startEpoch)
				}
				if capErr != nil {
					_ = finalize(domain.OutcomeSubmitted, false, textInterruptNote)
					res.Status = RunPausedUnverified
					res.Detail = fmt.Sprintf("post-action observation failed: %v", capErr)
					if textInterruptNote != "" {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				e.emitProgress("verifying", seq, act.Summary)
				var pvRes PostVerifyResult
				tVerify := time.Now()
				if e.cfg.PostVerifierEx != nil {
					pvRes = e.cfg.PostVerifierEx(ctx, stepBefore, after, act)
				} else {
					vOK, vDetail := e.cfg.PostVerifier(ctx, stepBefore, after, act)
					pvRes = PostVerifyResult{OK: vOK, Detail: vDetail}
				}
				telemetry.DefaultActionStageRecorder().Record(telemetry.StagePostVerify, time.Since(tVerify))
				if pvRes.LatestSnapshot != nil && !pvRes.LatestSnapshot.SelfPolluted &&
					(len(stepBefore.EncodedJPEG) == 0 || len(pvRes.LatestSnapshot.EncodedJPEG) > 0) {
					after = *pvRes.LatestSnapshot
				}
				ok, detail := pvRes.OK, pvRes.Detail
				if !ok && pvRes.SoftUnchanged &&
					!requiredApproval &&
					isDiscretePointerClick(act.Kind) &&
					!act.Irreversible &&
					act.BaseRisk < domain.RiskL3HighRisk &&
					(pvRes.LatestSnapshot == nil || (!pvRes.LatestSnapshot.SelfPolluted && (len(stepBefore.EncodedJPEG) == 0 || len(pvRes.LatestSnapshot.EncodedJPEG) > 0))) {
					clickedEl := resolveClickAXElement(batchElemIDs[bi], topAX, rawAXEls, act.TargetPoint, stepBefore)
					isEditableOrUnknownAX := clickedEl == nil || isEditableFocusAXRole(clickedEl.Role)
					isSameWindowFollowupInput := bi+1 < len(batchActions) &&
						batchActions[bi+1].Kind == domain.ActionText &&
						!IsSensitiveObservation(after) &&
						after.ActiveWindow.WindowID != "" &&
						after.ActiveWindow.WindowID == stepBefore.ActiveWindow.WindowID &&
						after.ActiveWindow.PID == stepBefore.ActiveWindow.PID &&
						after.ActiveWindow.Title == stepBefore.ActiveWindow.Title &&
						after.TopModalWindow == nil &&
						isEditableOrUnknownAX
					if len(batchActions) == 1 || isSameWindowFollowupInput {
						if fErr := finalizeWithLabel(domain.OutcomeSubmitted, outcomeSubmittedNoVisualDelta, false, textInterruptNote); fErr != nil {
							res.Status = RunPausedUnknown
							res.Detail = fmt.Sprintf("finalize soft-unchanged step failed: %v", fErr)
							res.Checkpoint = buildCheckpoint(true, false)
							return res, fErr
						}
						consecutiveDriftRetries = 0
						batchTurnOutcome = outcomeSubmittedNoVisualDelta
						batchTurnVerified = false
						batchTurnSummary = firstNonEmpty(act.Summary, batchTurnSummary)
						latestObsForReflect = after
						seq++
						nextSeq = seq
						bucket := actionBucketKey(act)
						consecutiveUnchanged++
						if lastUnchangedActionKey == bucket {
							sameActionUnchanged++
						} else {
							sameActionUnchanged = 1
							lastUnchangedActionKey = bucket
						}
						softUnchangedAntiRepeatActive = true
						lastStepWasVerifiedProgress = false
						lastActionUnconfirmedHighRisk = false
						recordUnresolvedFailureWithMode(act, prop, stepBefore.ActiveWindow.WindowID, seq, firstNonEmpty(detail, "no visible UI change"), "no_visual_delta_click")
						if isSameWindowFollowupInput {
							pendingFocusClickWinID = after.ActiveWindow.WindowID
						} else {
							pendingFocusClickWinID = ""
						}
						consecutiveWaits = 0
						pendingWaitBaseline = nil
						batchHasNonWait = true
						recordActionForOscillation(bucket, false)
						stepBefore = after
						prevSubActionKind = act.Kind
						lastBatchActionKey = bucket
						lastNonWaitActionKey = bucket
						pendingVerifiedBefore = nil
						if consecutiveUnchanged >= e.cfg.UnchangedScreenLimit {
							res.Status = RunPausedUnchangedScreen
							res.Detail = fmt.Sprintf("click produced no visible UI change across %d consecutive attempts (%s)", consecutiveUnchanged, detail)
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if consecutiveOscillations >= maxConsecutiveOscillations {
							res.Status = RunPausedUnchangedScreen
							res.Detail = fmt.Sprintf("repeated action oscillation detected across %d consecutive turns; paused safely", consecutiveOscillations)
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
						if isSameWindowFollowupInput && e.epochValid(startEpoch) {
							continue
						}
						advisoryHint = appendAdvisoryIfMissing(
							fmt.Sprintf("Reflection [Level %d/3]: Previous click at (%.0f, %.0f) produced no visible UI change after 480ms; do NOT click the exact same coordinates again — try inspect_roi (2x zoom), wait (for page load/animation), a keyboard shortcut, scrolling, switching window focus, or finish if the goal is already satisfied.", min(consecutiveUnchanged, 2), act.TargetPoint.X, act.TargetPoint.Y),
							textInterruptNote,
						)
						break batchLoop
					}
				}
				if ok && pvRes.SoftUnchanged && act.Kind == domain.ActionText && (act.Irreversible || act.BaseRisk >= domain.RiskL3HighRisk) {
					propRes.ProgressUnconfirmed = true
					stepNote := textInterruptNote
					if stepNote == "" {
						stepNote = "progress_unconfirmed: " + firstNonEmpty(detail, "high-risk or irreversible text input produced no confirmed focus, value, or local pixel change")
					}
					if fErr := finalizeWithLabel(domain.OutcomeSubmitted, outcomeSubmittedSoftUnchanged, false, stepNote); fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize soft-unchanged high-risk text step failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					bucket := unconfirmedTextGuardKey(stepBefore.ActiveWindow.WindowID, stepBefore.TargetRevision, act.Text)
					if after.ActiveWindow.WindowID == stepBefore.ActiveWindow.WindowID &&
						after.TargetRevision == stepBefore.TargetRevision {
						lastUnconfirmedTextKey = bucket
						lastUnconfirmedTextWindowID = stepBefore.ActiveWindow.WindowID
						lastUnconfirmedTextTargetRev = stepBefore.TargetRevision
					} else {
						clearUnconfirmedTextGuard()
					}
					consecutiveUnchanged++
					if lastUnchangedActionKey == bucket {
						sameActionUnchanged++
					} else {
						sameActionUnchanged = 1
						lastUnchangedActionKey = bucket
					}
					softUnchangedAntiRepeatActive = true
					lastStepWasVerifiedProgress = false
					lastActionUnconfirmedHighRisk = true
					seq++
					nextSeq = seq
					res.Status = RunPausedUnverified
					res.Detail = firstNonEmpty(detail, "high-risk or irreversible text input produced no confirmed focus, value, or local pixel change; paused")
					if !strings.Contains(res.Detail, "progress_unconfirmed") {
						res.Detail = "progress_unconfirmed: " + res.Detail
					}
					if textInterruptNote != "" {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				if ok && pvRes.SoftUnchanged && !act.Irreversible && act.BaseRisk < domain.RiskL3HighRisk {
					softLabel := outcomeSubmittedSoftUnchanged
					if isDiscretePointerClick(act.Kind) {
						softLabel = outcomeSubmittedNoVisualDelta
					} else if act.Kind != domain.ActionScroll && act.Kind != domain.ActionText {
						softLabel = string(domain.OutcomeSubmitted)
					}
					stepNote := textInterruptNote
					if act.Kind == domain.ActionText {
						propRes.ProgressUnconfirmed = true
						if stepNote == "" {
							stepNote = "progress_unconfirmed: " + firstNonEmpty(detail, "text input produced no confirmed focus, value, or local pixel change")
						}
					}
					if fErr := finalizeWithLabel(domain.OutcomeSubmitted, softLabel, false, stepNote); fErr != nil {
						res.Status = RunPausedUnknown
						res.Detail = fmt.Sprintf("finalize soft-unchanged step failed: %v", fErr)
						res.Checkpoint = buildCheckpoint(true, false)
						return res, fErr
					}
					consecutiveDriftRetries = 0
					batchTurnOutcome = softLabel
					batchTurnVerified = false
					batchTurnSummary = firstNonEmpty(act.Summary, batchTurnSummary)
					latestObsForReflect = after
					commitOpenedBrowser(act, explicitOrTaskBrowser)
					seq++
					nextSeq = seq
					bucket := actionBucketKey(act)
					if act.Kind == domain.ActionText {
						bucket = unconfirmedTextGuardKey(stepBefore.ActiveWindow.WindowID, stepBefore.TargetRevision, act.Text)
						if after.ActiveWindow.WindowID == stepBefore.ActiveWindow.WindowID &&
							after.TargetRevision == stepBefore.TargetRevision {
							lastUnconfirmedTextKey = bucket
							lastUnconfirmedTextWindowID = stepBefore.ActiveWindow.WindowID
							lastUnconfirmedTextTargetRev = stepBefore.TargetRevision
						} else {
							clearUnconfirmedTextGuard()
						}
					}
					consecutiveUnchanged++
					if lastUnchangedActionKey == bucket {
						sameActionUnchanged++
					} else {
						sameActionUnchanged = 1
						lastUnchangedActionKey = bucket
					}
					softUnchangedAntiRepeatActive = true
					lastStepWasVerifiedProgress = false
					lastActionUnconfirmedHighRisk = false
					recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, firstNonEmpty(detail, "no confirmed directional change"))
					consecutiveWaits = 0
					pendingWaitBaseline = nil
					batchHasNonWait = true
					recordActionForOscillation(bucket, false)
					stepBefore = after
					prevSubActionKind = act.Kind
					lastBatchActionKey = bucket
					lastNonWaitActionKey = bucket
					pendingVerifiedBefore = nil
					if consecutiveUnchanged >= e.cfg.UnchangedScreenLimit {
						res.Status = RunPausedUnchangedScreen
						if act.Kind == domain.ActionText {
							res.Detail = fmt.Sprintf("text input unconfirmed (progress_unconfirmed) across %d consecutive soft-unchanged steps (%s)", consecutiveUnchanged, detail)
						} else {
							res.Detail = fmt.Sprintf("screen unchanged across %d consecutive soft-unchanged steps (%s)", consecutiveUnchanged, detail)
						}
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					if consecutiveOscillations >= maxConsecutiveOscillations {
						res.Status = RunPausedUnchangedScreen
						res.Detail = fmt.Sprintf("repeated action oscillation detected across %d consecutive turns; paused safely", consecutiveOscillations)
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					if act.Kind == domain.ActionText {
						advisoryHint = appendAdvisoryIfMissing(
							fmt.Sprintf("Reflection [Level %d/3]: Previous text input produced no confirmed focus, value, or local pixel change (progress_unconfirmed); do NOT repeat the same text — click/focus the input field first or choose another strategy.", min(consecutiveUnchanged, 2)),
							textInterruptNote,
						)
					} else {
						advisoryHint = appendAdvisoryIfMissing(
							fmt.Sprintf("Reflection [Level %d/3]: Previous %s produced no confirmed directional change (%s); do NOT repeat the exact same action — try inspect_roi (2x zoom), wait (for page load/animation), a keyboard shortcut, a different scroll area/boundary, switching window focus, or finish if the goal is already satisfied.", min(consecutiveUnchanged, 2), act.Kind, detail),
							textInterruptNote,
						)
					}
					// Always exit the current micro-batch when an action produced no confirmed change
					// so subsequent actions (e.g. a click assuming a scroll shifted the page) re-observe first.
					break batchLoop
				}
				if fErr := finalize(domain.OutcomeSubmitted, ok, textInterruptNote); fErr != nil {
					res.Status = RunPausedUnknown
					res.Detail = fmt.Sprintf("finalize submitted step failed: %v", fErr)
					res.Checkpoint = buildCheckpoint(true, false)
					return res, fErr
				}
				if !ok {
					res.Status = RunPausedUnverified
					res.Detail = detail
					if res.Detail == "" {
						res.Detail = "postcondition verification did not confirm submitted action; paused"
					}
					if textInterruptNote != "" {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
					res.Checkpoint = buildCheckpoint(true, false)
					return res, nil
				}
				consecutiveDriftRetries = 0
				if pendingFocusClickWinID != "" && act.Kind == domain.ActionText && stepBefore.ActiveWindow.WindowID == pendingFocusClickWinID &&
					unresolvedFailure != nil && unresolvedFailure.RecoveryMode == "no_visual_delta_click" {
					unresolvedFailure = nil
					sideEffectDoneRejections = 0
				}
				pendingFocusClickWinID = ""
				clearUnresolvedFailureIfMatched(act, prop, stepBefore.ActiveWindow.WindowID)
				if isVerifiedOSMutatingStep(act.Kind, "submitted", ok) {
					metrics.VerifiedMutatingSteps++
				}
				if act.Hold {
					hasHeldInput = true
				} else if act.Kind == domain.ActionRelease {
					hasHeldInput = false
				}
				if !isSensObs {
					switch act.Kind {
					case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
						if act.TargetPoint.Valid() {
							pt := act.TargetPoint
							lastLandingPt = &pt
							lastLandingWinID = stepBefore.ActiveWindow.WindowID
						}
					case domain.ActionDrag:
						if act.EndPoint.Valid() {
							pt := act.EndPoint
							lastLandingPt = &pt
							lastLandingWinID = stepBefore.ActiveWindow.WindowID
						}
					case domain.ActionOpenURL, domain.ActionOpenApp, domain.ActionFocusWindow:
						lastLandingPt = nil
						lastLandingWinID = ""
					}
				}
				batchTurnOutcome = "submitted"
				batchTurnVerified = ok
				batchTurnSummary = firstNonEmpty(act.Summary, batchTurnSummary)
				latestObsForReflect = after
				commitOpenedBrowser(act, explicitOrTaskBrowser)
				if textInterruptNote == "" {
					textInterruptNotePending = ""
				}
				softUnchangedAntiRepeatActive = false
				consecutiveWaits = 0
				pendingWaitBaseline = nil
				batchHasNonWait = true
				seq++
				nextSeq = seq
				changed := hasObservedChangeBetween(stepBefore, after)
				stepBefore = after
				prevSubActionKind = act.Kind
				lastBatchActionKey = actionBucketKey(act)
				lastNonWaitActionKey = lastBatchActionKey
				lastActionUnconfirmedHighRisk = (act.Irreversible || act.BaseRisk >= domain.RiskL3HighRisk) && (propRes.ProgressUnconfirmed || pvRes.SoftUnchanged)
				lastStepWasVerifiedProgress = ok && !pvRes.SoftUnchanged && !lastActionUnconfirmedHighRisk && changed
				if lastStepWasVerifiedProgress {
					clearUnconfirmedTextGuard()
				}
				allowAAARepeat := isLinearProgressActionKind(act.Kind) && lastStepWasVerifiedProgress
				prevConsecOsc := recordActionForOscillation(lastBatchActionKey, allowAAARepeat)
				if prevConsecOsc > 0 && !oscillating && lastStepWasVerifiedProgress {
					clearOscillationHistory()
				}
				updateProgressBaseline(after)
				pendingVerifiedBefore = nil
				if consecutiveOscillations >= maxConsecutiveOscillations {
					res.Status = RunPausedUnchangedScreen
					res.Detail = fmt.Sprintf("repeated action oscillation detected across %d consecutive turns; paused safely", consecutiveOscillations)
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				}
				if isNavigationActionKind(act.Kind) && bi < len(batchActions)-1 {
					break batchLoop
				}
				if bi == len(batchActions)-1 {
					if !batchSawVerifiedChange && len(batchBefore.EncodedJPEG) > 0 {
						base := verifiedScreenBaseline{
							digest:      computeInteriorPerceptualDigest(batchBefore.EncodedJPEG),
							windowID:    batchBefore.ActiveWindow.WindowID,
							windowTitle: batchBefore.ActiveWindow.Title,
							actionKey:   lastBatchActionKey,
						}
						if shouldPause, uDetail := evaluateUnchanged(base, after); shouldPause {
							res.Status = RunPausedUnchangedScreen
							res.Detail = uDetail
							res.Checkpoint = buildCheckpoint(false, true)
							return res, nil
						}
					}
				} else if len(after.EncodedJPEG) > 0 && len(batchBefore.EncodedJPEG) > 0 {
					sameWindow := after.ActiveWindow.WindowID == batchBefore.ActiveWindow.WindowID &&
						after.ActiveWindow.Title == batchBefore.ActiveWindow.Title
					if !sameWindow || !computeInteriorPerceptualDigest(after.EncodedJPEG).unchangedFrom(computeInteriorPerceptualDigest(batchBefore.EncodedJPEG)) {
						batchSawVerifiedChange = true
						consecutiveUnchanged = 0
						sameActionUnchanged = 0
						lastUnchangedActionKey = ""
						softUnchangedAntiRepeatActive = false
						if textInterruptNote == "" {
							advisoryHint = ""
						}
					}
				}

			case domain.OutcomeUnknown:
				_ = finalize(domain.OutcomeUnknown, false, textInterruptNote)
				res.Status = RunPausedUnknown
				res.Detail = propRes.Reason
				if textInterruptNote != "" {
					if res.Detail == "" {
						res.Detail = textInterruptNote
					} else {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
				}
				res.Checkpoint = buildCheckpoint(true, false)
				return res, nil

			default:
				recordUnresolvedFailure(act, prop, stepBefore.ActiveWindow.WindowID, seq, propRes.Reason)
				if fErr := finalize(propRes.Outcome, false, textInterruptNote); fErr != nil {
					res.Status = RunPausedUnknown
					res.Detail = fmt.Sprintf("finalize rejected/failed step failed: %v", fErr)
					res.Checkpoint = buildCheckpoint(true, false)
					return res, fErr
				}
				rejLabel := outcomeLabel(propRes.Outcome)
				if !turnCommitted {
					commitTurnPair(seq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, firstNonEmpty(act.Summary, plan.Summary), rejLabel, false)
					turnCommitted = true
				}
				// Fail-closed invariant: Reflector may ONLY enrich Detail/ClarifyQuestion with a
				// read-only sanitized diagnosis when zero side effects occurred; it MUST NEVER
				// convert OutcomeRejected/OutcomeFailed into RunCompleted or auto-retry.
				if usePrefix && reflectMode != config.PlannerReflectOff &&
					(propRes.Outcome == domain.OutcomeRejected || propRes.Outcome == domain.OutcomeFailed) &&
					!propRes.ApprovalRequired &&
					strings.TrimSpace(propRes.ChallengeID) == "" &&
					!propRes.ProgressUnconfirmed &&
					propRes.DispatchedRunes == 0 &&
					ctx.Err() == nil && e.epochValid(startEpoch) {
					turnReflected = true
					rDec, rStatus := runReflect("action_rejected_or_failed", stepBefore, seq, baseBudgetOmit)
					switch rStatus {
					case reflectStatusStaleGoal:
						syncGoalUpdate()
					case reflectStatusOK:
						if rDec.FailureDiagnosis != "" {
							res.ClarifyQuestion = sanitizePlannerText(rDec.FailureDiagnosis)
							if propRes.Reason == "" {
								propRes.Reason = rDec.FailureDiagnosis
							} else {
								propRes.Reason = propRes.Reason + "; reflection: " + rDec.FailureDiagnosis
							}
						}
					}
				}
				res.Status = RunPausedRejected
				res.Detail = propRes.Reason
				if textInterruptNote != "" {
					if res.Detail == "" {
						res.Detail = textInterruptNote
					} else {
						res.Detail = res.Detail + "; " + textInterruptNote
					}
				}
				res.Checkpoint = buildCheckpoint(false, false)
				return res, nil
			}
		}

		if usePrefix && !turnCommitted {
			commitTurnPair(turnStartSeq, curGoalVer, turnReqUserText, turnHistImg, isSensObs, turnUsedZoomCrop, turnCallTarget, plan, turnCallMeta, batchTurnSummary, batchTurnOutcome, batchTurnVerified)
			turnCommitted = true
		}

		if usePrefix && !turnReflected && reflectMode != config.PlannerReflectOff && ctx.Err() == nil && e.epochValid(startEpoch) {
			reflectTrigger := ""
			switch {
			case batchHadRejectedOrFailed:
				reflectTrigger = "action_rejected_or_failed"
			case (consecutiveUnchanged >= 1 && (batchHasNonWait || consecutiveWaits > maxConsecutivePureWaits)) || oscillating || consecutiveOscillations >= 1:
				reflectTrigger = "unchanged_or_oscillation"
			case batchHasNonWait && metrics.VerifiedMutatingSteps > 0 && metrics.VerifiedMutatingSteps-lastReflectMutatingStep >= reflectMilestoneInterval:
				reflectTrigger = "milestone_6_steps"
				lastReflectMutatingStep = metrics.VerifiedMutatingSteps
			case reflectMode == config.PlannerReflectAlways:
				reflectTrigger = "always"
			}
			if reflectTrigger != "" {
				reflectObs := latestObsForReflect
				reflectBaseOmit := baseBudgetOmit
				if batchTurnOutcome == "verified" && batchHasNonWait &&
					(reflectTrigger == "always" || reflectTrigger == "milestone_6_steps") &&
					!reflectBaseOmit && e.epochValid(startEpoch) {
					if freshObs, capErr := e.captureSafeObservation(ctx, startEpoch); capErr == nil && !freshObs.SelfPolluted {
						reflectObs = freshObs
					} else {
						reflectObs = domain.ObservationSnapshot{ActiveWindow: latestObsForReflect.ActiveWindow}
						reflectBaseOmit = true
					}
				}
				rDec, rStatus := runReflect(reflectTrigger, reflectObs, turnStartSeq, reflectBaseOmit)
				switch rStatus {
				case reflectStatusCanceled:
					res.Status = RunStoppedEpoch
					res.Detail = ctx.Err().Error()
					res.Checkpoint = buildCheckpoint(false, true)
					return res, ctx.Err()
				case reflectStatusEpochLost:
					res.Status = RunStoppedEpoch
					res.Detail = "execution epoch revoked during reflection"
					res.Checkpoint = buildCheckpoint(false, true)
					return res, nil
				case reflectStatusStaleGoal:
					syncGoalUpdate()
					advisoryHint = "User revised the task goal; preserve already verified steps and continue toward the updated goal."
				case reflectStatusOK:
					if rDec.GoalSatisfied && !rDec.ShouldContinue {
						res.Status = RunCompleted
						res.Summary = firstNonEmpty(rDec.NextActionPlan, batchTurnSummary, "goal satisfied")
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					if !rDec.GoalSatisfied && !rDec.ShouldContinue {
						cq := firstNonEmpty(rDec.FailureDiagnosis, rDec.NextActionPlan, "reflection paused task for clarification")
						res.Status = RunPausedClarification
						res.ClarifyQuestion = cq
						res.Detail = cq
						res.Checkpoint = buildCheckpoint(false, true)
						return res, nil
					}
					reflAdv := formatReflectionAdvisory(rDec, reflectTrigger)
					appendReflectTurn(turnStartSeq, curGoalVer, reflAdv)
					advisoryHint = appendAdvisoryIfMissing(advisoryHint, reflAdv)
				}
			}
		}

		// Extend step ceiling boundedly (+2 per extension, max +10 above baseMaxSteps) ONLY when
		// real verified progress is occurring without stalls, oscillation, or unconfirmed high-risk steps.
		if res.StepsRun >= stepCeiling &&
			stepCeiling < maxExtendedCeiling &&
			lastStepWasVerifiedProgress &&
			consecutiveUnchanged == 0 &&
			!lastActionUnconfirmedHighRisk &&
			!oscillating &&
			progressExtensions < maxProgressStepBonus {
			add := min(progressExtensionIncrement, maxExtendedCeiling-stepCeiling)
			if add > 0 {
				stepCeiling += add
				maxLoopTurns += add
				progressExtensions += add
			}
		}
	}

	res.Status = RunPausedMaxSteps
	res.Detail = fmt.Sprintf("reached max step limit (%d)", stepCeiling)
	res.Checkpoint = buildCheckpoint(false, true)
	return res, nil
}

func (e *Engine) tryRunAXHoverFastPath(
	ctx context.Context,
	taskID string,
	prompt string,
	startEpoch uint64,
	seq int,
	hoverTarget string,
	hoverHint grounding.SpatialHint,
	res *RunResult,
	nextSeq *int,
	buildCheckpoint func(ambiguous bool, safe bool) CheckpointState,
	commitOpenedBrowser func(act domain.Action, explicitBrowser string),
) (RunResult, bool, error) {
	if err := ctx.Err(); err != nil || !e.epochValid(startEpoch) {
		return RunResult{}, false, nil
	}
	obs, err := e.captureSafeObservation(ctx, startEpoch)
	if err != nil || obs.ActiveWindow.PID <= 0 {
		return RunResult{}, false, nil
	}
	var axEls []grounding.Element
	var axTruncated bool
	if e.cfg.AXSnapshotFn != nil {
		axEls, axTruncated = e.cfg.AXSnapshotFn(ctx, obs.ActiveWindow.PID)
	} else if e.cfg.AXElementsFn != nil {
		axEls = e.cfg.AXElementsFn(ctx, obs.ActiveWindow.PID)
	}
	if len(axEls) == 0 {
		return RunResult{}, false, nil
	}
	gRes, gErr := grounding.ResolveTarget(ctx, nil, grounding.ResolveRequest{
		Mode:              grounding.ModeAXOnly,
		Target:            hoverTarget,
		SpatialHint:       hoverHint,
		Elements:          axEls,
		SnapshotTruncated: axTruncated,
	})
	if gErr != nil || !gRes.Point.Valid() {
		return RunResult{}, false, nil
	}
	summary := "Hover " + sanitizePlannerText(hoverTarget)
	moveAct := domain.Action{
		Kind:           domain.ActionMove,
		TargetWindowID: obs.ActiveWindow.WindowID,
		TargetPoint:    gRes.Point,
		Summary:        summary,
		BaseRisk:       domain.RiskL1LowImpact,
	}
	hoverRes, _, hoverErr := e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, seq, moveAct, summary, resolvedAXTargetMeta{}, res, nextSeq, buildCheckpoint, commitOpenedBrowser)
	return hoverRes, true, hoverErr
}

func (e *Engine) tryRunAXNamedClickFastPath(
	ctx context.Context,
	taskID string,
	prompt string,
	startEpoch uint64,
	seq int,
	targetLabel string,
	clickKind domain.ActionKind,
	res *RunResult,
	nextSeq *int,
	buildCheckpoint func(ambiguous bool, safe bool) CheckpointState,
	commitOpenedBrowser func(act domain.Action, explicitBrowser string),
) (RunResult, bool, error) {
	if err := ctx.Err(); err != nil || !e.epochValid(startEpoch) {
		return RunResult{}, false, nil
	}
	obs, err := e.captureSafeObservation(ctx, startEpoch)
	if err != nil || obs.SelfPolluted || obs.ActiveWindow.PID <= 0 || IsSensitiveObservation(obs) {
		return RunResult{}, false, nil
	}
	var axEls []grounding.Element
	var axTruncated bool
	if e.cfg.AXSnapshotFn != nil {
		axEls, axTruncated = e.cfg.AXSnapshotFn(ctx, obs.ActiveWindow.PID)
	} else if e.cfg.AXElementsFn != nil {
		axEls = e.cfg.AXElementsFn(ctx, obs.ActiveWindow.PID)
	}
	if axTruncated || len(axEls) == 0 {
		return RunResult{}, false, nil
	}

	wantLabel := strings.ToLower(stripSurroundingQuotesBrackets(targetLabel))
	if wantLabel == "" {
		return RunResult{}, false, nil
	}
	visibleBounds := visibleAXFilterBounds(obs)

	var match *grounding.Element
	matchIdx := -1
	for i := range axEls {
		el := &axEls[i]
		if !el.Enabled || isPasswordLikeAXElement(*el) || !isInteractiveAXRole(el.Role) {
			continue
		}
		if !el.Bounds.Valid() {
			continue
		}
		if visibleBounds.Valid() && !rectsIntersect(el.Bounds, visibleBounds) {
			continue
		}
		center := el.Center()
		if !center.Valid() {
			continue
		}
		candLabel := strings.ToLower(stripSurroundingQuotesBrackets(el.Name))
		if candLabel != wantLabel {
			continue
		}
		if match != nil {
			// Ambiguous (>=2 matches): fall through to VLM planner.
			return RunResult{}, false, nil
		}
		match = el
		matchIdx = i
	}
	if match == nil {
		return RunResult{}, false, nil
	}

	cleanName := sanitizePlannerText(stripSurroundingQuotesBrackets(match.Name))
	if cleanName == "" {
		cleanName = sanitizePlannerText(targetLabel)
	}
	summary := "Click " + cleanName
	if clickKind == domain.ActionDoubleClick {
		summary = "Double-click " + cleanName
	}
	clickAct := domain.Action{
		Kind:           clickKind,
		TargetWindowID: obs.ActiveWindow.WindowID,
		TargetPoint:    match.Center(),
		Summary:        summary,
		BaseRisk:       domain.RiskL1LowImpact,
	}
	targetMeta := resolvedAXTargetMeta{}
	if !match.Sensitive {
		targetMeta = resolvedAXTargetMeta{
			Role:                match.Role,
			Name:                match.Name,
			NeighborFingerprint: computeNeighborFingerprint(axEls, matchIdx),
		}
	}
	clickRes, _, clickErr := e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, seq, clickAct, summary, targetMeta, res, nextSeq, buildCheckpoint, commitOpenedBrowser)
	return clickRes, true, clickErr
}

func (e *Engine) runMicroCommandFastPath(
	ctx context.Context,
	taskID string,
	prompt string,
	startEpoch uint64,
	seq int,
	microAct domain.Action,
	doneSummary string,
	targetMeta resolvedAXTargetMeta,
	res *RunResult,
	nextSeq *int,
	buildCheckpoint func(ambiguous bool, safe bool) CheckpointState,
	commitOpenedBrowser func(act domain.Action, explicitBrowser string),
) (RunResult, bool, error) {
	if err := ctx.Err(); err != nil {
		res.Status = RunStoppedEpoch
		res.Detail = err.Error()
		res.Checkpoint = buildCheckpoint(false, true)
		return *res, false, err
	}
	if !e.epochValid(startEpoch) {
		res.Status = RunStoppedEpoch
		res.Detail = "execution epoch revoked before micro-command observation"
		res.Checkpoint = buildCheckpoint(false, true)
		return *res, false, nil
	}

	tObs := time.Now()
	obs, err := e.captureSafeObservation(ctx, startEpoch)
	if e.cfg.Clocks != nil {
		e.cfg.Clocks.Record(telemetry.ClockObs, time.Since(tObs))
	}
	if err != nil {
		res.Status = RunPausedPrivacy
		res.Detail = err.Error()
		res.Checkpoint = buildCheckpoint(false, true)
		return *res, false, err
	}
	if obs.ObservationID == "" {
		obs.ObservationID = fmt.Sprintf("%s-obs-%03d", taskID, seq)
	}

	act := microAct
	if act.Kind == domain.ActionOpenURL && strings.TrimSpace(act.App) == "" {
		intent := domain.AnalyzePromptBrowserIntent(prompt, runtime.GOOS)
		if intent.Affirmative != "" {
			act.App = intent.Affirmative
			act.DisableBrowserInheritance = false
		} else if intent.Blocked() {
			act.App = ""
			act.DisableBrowserInheritance = true
		}
	}
	if act.TargetWindowID == "" && act.Kind != domain.ActionOpenURL && act.Kind != domain.ActionOpenApp {
		act.TargetWindowID = obs.ActiveWindow.WindowID
	}
	if act.Summary == "" {
		act.Summary = doneSummary
	}

	actionID := fmt.Sprintf("%s-s%03d", taskID, seq)
	if e.cfg.Steps != nil {
		if err := e.cfg.Steps.RecordPendingStep(ctx, PendingStepIntent{
			TaskID:     taskID,
			Seq:        seq,
			ActionID:   actionID,
			Epoch:      startEpoch,
			ActionKind: string(act.Kind),
			Summary:    act.Summary,
		}); err != nil {
			res.Status = RunPausedUnknown
			res.Detail = fmt.Sprintf("persist pending micro-command failed (aborted before dispatch): %v", err)
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, err
		}
	}

	if !e.epochValid(startEpoch) {
		res.Status = RunStoppedEpoch
		res.Detail = "execution epoch revoked before micro-command proposal"
		res.Checkpoint = buildCheckpoint(false, true)
		return *res, false, nil
	}

	e.emitProgress("executing", seq, act.Summary)
	t0 := time.Now()
	prop := domain.ActionProposal{
		ActionID:      actionID,
		SessionID:     e.cfg.SessionID,
		Epoch:         startEpoch,
		PrincipalID:   e.cfg.PrincipalID,
		PrincipalRole: e.cfg.PrincipalRole,
		ObservationID: obs.ObservationID,
		Action:        act,
	}
	if (isDiscretePointerClick(act.Kind) || act.Kind == domain.ActionMove) &&
		(targetMeta.Role != "" || targetMeta.Name != "" || targetMeta.NeighborFingerprint != "") {
		prop.TargetRole = targetMeta.Role
		prop.TargetName = targetMeta.Name
		prop.NeighborFingerprint = targetMeta.NeighborFingerprint
	}
	propRes, propErr := e.cfg.Proposer.Propose(ctx, prop)
	dispDur := time.Since(t0)
	if e.cfg.Clocks != nil {
		e.cfg.Clocks.Record(telemetry.ClockDisp, dispDur)
	}
	latencyMS := float64(dispDur.Microseconds()) / 1000.0
	res.StepsRun++

	finalize := func(outcome domain.Outcome, verified bool) error {
		res.Transcript = append(res.Transcript, StepTranscript{
			Seq:        seq,
			ActionID:   actionID,
			ActionKind: string(act.Kind),
			Summary:    act.Summary,
			Outcome:    outcomeLabel(outcome),
			Verified:   verified,
		})
		if e.cfg.Steps != nil {
			return e.cfg.Steps.FinalizeStep(ctx, taskID, actionID, outcome, verified, latencyMS)
		}
		return nil
	}

	tryRecoverMissingLocalApp := func() (RunResult, bool, bool, error) {
		if !isZeroSideEffectOpenAppNotFound(act, propRes, propErr) || ctx.Err() != nil || !e.epochValid(startEpoch) {
			return RunResult{}, false, false, nil
		}
		if webURL, ok := LookupHybridWebFallbackURL(act.Text); ok {
			if fErr := finalize(domain.OutcomeFailed, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize missing-app micro-command failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, true, fErr
			}
			*nextSeq = seq + 1
			urlSum := "Open URL " + webURL
			urlAct := domain.Action{
				Kind:     domain.ActionOpenURL,
				Text:     webURL,
				Summary:  urlSum,
				BaseRisk: domain.RiskL1LowImpact,
			}
			r2, fb2, err2 := e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, seq+1, urlAct, urlSum, resolvedAXTargetMeta{}, res, nextSeq, buildCheckpoint, commitOpenedBrowser)
			return r2, fb2, true, err2
		}
		if e.cfg.Planner != nil {
			if fErr := finalize(domain.OutcomeFailed, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize missing-app micro-command failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, true, fErr
			}
			*nextSeq = seq + 1
			return *res, true, true, nil
		}
		return RunResult{}, false, false, nil
	}

	if propErr != nil {
		if rRec, fbRec, handled, errRec := tryRecoverMissingLocalApp(); handled {
			return rRec, fbRec, errRec
		}
		if seq < 4 &&
			!propRes.ApprovalRequired &&
			strings.TrimSpace(propRes.ChallengeID) == "" &&
			!propRes.ProgressUnconfirmed &&
			propRes.DispatchedRunes == 0 &&
			(propRes.Outcome == domain.OutcomeRejected || propRes.Outcome == domain.OutcomeNotStarted) &&
			(isQuietPeriodActiveError(propErr) || isQuietPeriodActiveReason(propRes.Reason)) {
			if fErr := finalize(domain.OutcomeRejected, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize quiet-period yield failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, fErr
			}
			*nextSeq = seq + 1
			yielded, qErr := e.waitQuietPeriod(ctx, seq+1, startEpoch)
			if qErr != nil {
				res.Status = RunStoppedEpoch
				res.Detail = qErr.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return *res, false, qErr
			}
			if !yielded {
				e.emitProgress("yielding", seq+1, "human_input_yield")
			}
			return e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, seq+1, microAct, doneSummary, targetMeta, res, nextSeq, buildCheckpoint, commitOpenedBrowser)
		}
		outcome := propRes.Outcome
		if outcome == domain.OutcomeNotStarted {
			outcome = domain.OutcomeUnknown
		}
		_ = finalize(outcome, false)
		if outcome == domain.OutcomeRejected || outcome == domain.OutcomeFailed {
			res.Status = RunPausedRejected
			res.Checkpoint = buildCheckpoint(false, false)
		} else {
			res.Status = RunPausedUnknown
			res.Checkpoint = buildCheckpoint(true, false)
		}
		res.Detail = propErr.Error()
		return *res, false, propErr
	}

	if propRes.ApprovalRequired {
		if e.cfg.WaitApproval == nil {
			if fErr := finalize(domain.OutcomeNotStarted, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize approval pause failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, fErr
			}
			res.Status = RunPausedApproval
			res.ChallengeID = propRes.ChallengeID
			res.Detail = propRes.Reason
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, nil
		}

		e.emitProgress("awaiting_approval", seq, propRes.Reason)
		waited, wErr := e.cfg.WaitApproval(ctx, prop.ActionID, startEpoch)
		latencyMS = float64(time.Since(t0).Microseconds()) / 1000.0
		if wErr != nil {
			_ = finalize(domain.OutcomeUnknown, false)
			res.Status = RunPausedUnknown
			res.ChallengeID = propRes.ChallengeID
			res.Detail = wErr.Error()
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, wErr
		}
		if waited.ActionID != "" && waited.ActionID != prop.ActionID {
			_ = finalize(domain.OutcomeUnknown, false)
			res.Status = RunPausedUnknown
			res.ChallengeID = propRes.ChallengeID
			res.Detail = "approval wait returned mismatched action ID"
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, nil
		}
		if waited.Epoch != 0 && waited.Epoch != startEpoch {
			_ = finalize(domain.OutcomeUnknown, false)
			res.Status = RunStoppedEpoch
			res.ChallengeID = propRes.ChallengeID
			res.Detail = fmt.Sprintf("execution epoch changed during approval wait (%d -> %d)", startEpoch, waited.Epoch)
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, nil
		}
		if waited.Outcome == domain.OutcomeNotStarted {
			_ = finalize(domain.OutcomeUnknown, false)
			res.Status = RunPausedUnknown
			res.ChallengeID = propRes.ChallengeID
			res.Detail = "approval wait ended without a terminal broker outcome"
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, nil
		}
		if seq < 4 &&
			waited.Outcome == domain.OutcomeRejected &&
			!waited.ProgressUnconfirmed &&
			waited.DispatchedRunes == 0 &&
			isQuietPeriodActiveReason(waited.Reason) {
			if fErr := finalize(domain.OutcomeRejected, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize quiet-period yield failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, fErr
			}
			*nextSeq = seq + 1
			yielded, qErr := e.waitQuietPeriod(ctx, seq+1, startEpoch)
			if qErr != nil {
				res.Status = RunStoppedEpoch
				res.Detail = qErr.Error()
				res.Checkpoint = buildCheckpoint(false, true)
				return *res, false, qErr
			}
			if !yielded {
				e.emitProgress("yielding", seq+1, "human_input_yield")
			}
			return e.runMicroCommandFastPath(ctx, taskID, prompt, startEpoch, seq+1, microAct, doneSummary, targetMeta, res, nextSeq, buildCheckpoint, commitOpenedBrowser)
		}
		propRes.Outcome = waited.Outcome
		propRes.Reason = waited.Reason
		propRes.ApprovalRequired = false
	}

	if !e.epochValid(startEpoch) {
		_ = finalize(propRes.Outcome, false)
		res.Status = RunStoppedEpoch
		res.Detail = "execution epoch revoked after micro-command proposal/approval"
		res.Checkpoint = buildCheckpoint(true, false)
		return *res, false, nil
	}

	switch propRes.Outcome {
	case domain.OutcomeVerified:
		if fErr := finalize(domain.OutcomeVerified, true); fErr != nil {
			res.Status = RunPausedUnknown
			res.Detail = fmt.Sprintf("finalize verified micro-command failed: %v", fErr)
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, fErr
		}
		if commitOpenedBrowser != nil {
			commitOpenedBrowser(act, act.App)
		}
		*nextSeq = seq + 1
		res.Status = RunCompleted
		res.Summary = doneSummary
		res.Checkpoint = buildCheckpoint(false, true)
		return *res, false, nil

	case domain.OutcomeSubmitted:
		verified := false
		if e.cfg.PostVerifier != nil || e.cfg.PostVerifierEx != nil {
			if act.Kind == domain.ActionScroll {
				if err := sleepCtx(ctx, e.cfg.PostScrollSettleDelay); err != nil {
					_ = finalize(domain.OutcomeSubmitted, false)
					res.Status = RunStoppedEpoch
					res.Detail = err.Error()
					res.Checkpoint = buildCheckpoint(true, false)
					return *res, false, err
				}
			}
			if !e.epochValid(startEpoch) {
				_ = finalize(domain.OutcomeSubmitted, false)
				res.Status = RunStoppedEpoch
				res.Detail = "execution epoch revoked before micro-command post-verification"
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, nil
			}
			after, capErr := e.captureSafeObservation(ctx, startEpoch)
			if capErr != nil {
				_ = finalize(domain.OutcomeSubmitted, false)
				res.Status = RunPausedUnverified
				res.Detail = fmt.Sprintf("post-action observation failed: %v", capErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, nil
			}
			e.emitProgress("verifying", seq, act.Summary)
			var ok bool
			var detail string
			if e.cfg.PostVerifierEx != nil {
				pvRes := e.cfg.PostVerifierEx(ctx, obs, after, act)
				ok, detail = pvRes.OK, pvRes.Detail
			} else {
				ok, detail = e.cfg.PostVerifier(ctx, obs, after, act)
			}
			if fErr := finalize(domain.OutcomeSubmitted, ok); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize submitted micro-command failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, fErr
			}
			if !ok {
				res.Status = RunPausedUnverified
				res.Detail = detail
				if res.Detail == "" {
					res.Detail = "postcondition verification did not confirm submitted micro-command; paused"
				}
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, nil
			}
			verified = true
			if commitOpenedBrowser != nil {
				commitOpenedBrowser(act, act.App)
			}
		} else {
			if fErr := finalize(domain.OutcomeSubmitted, false); fErr != nil {
				res.Status = RunPausedUnknown
				res.Detail = fmt.Sprintf("finalize submitted micro-command failed: %v", fErr)
				res.Checkpoint = buildCheckpoint(true, false)
				return *res, false, fErr
			}
		}
		*nextSeq = seq + 1
		res.Status = RunCompleted
		res.Summary = doneSummary
		res.Checkpoint = buildCheckpoint(!verified, verified)
		return *res, false, nil

	case domain.OutcomeUnknown:
		_ = finalize(domain.OutcomeUnknown, false)
		res.Status = RunPausedUnknown
		res.Detail = propRes.Reason
		res.Checkpoint = buildCheckpoint(true, false)
		return *res, false, nil

	default:
		if rRec, fbRec, handled, errRec := tryRecoverMissingLocalApp(); handled {
			return rRec, fbRec, errRec
		}
		if fErr := finalize(propRes.Outcome, false); fErr != nil {
			res.Status = RunPausedUnknown
			res.Detail = fmt.Sprintf("finalize rejected/failed micro-command failed: %v", fErr)
			res.Checkpoint = buildCheckpoint(true, false)
			return *res, false, fErr
		}
		res.Status = RunPausedRejected
		res.Detail = propRes.Reason
		res.Checkpoint = buildCheckpoint(false, false)
		return *res, false, nil
	}
}

type waitMotionMeta struct {
	jpeg    []byte
	span    time.Duration
	fullW   int
	fullH   int
	winID   string
	dispRev uint64
	dispSig string
}

func decodeSafeMotionJPEG(raw []byte) (image.Image, int, int, bool) {
	if len(raw) == 0 {
		return nil, 0, 0, false
	}
	cfg, cfgErr := jpeg.DecodeConfig(bytes.NewReader(raw))
	if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
		return nil, 0, 0, false
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil || img == nil {
		return nil, 0, 0, false
	}
	return img, cfg.Width, cfg.Height, true
}

func appendMotionTracksAdvisory(cur, formatted string) string {
	if formatted == "" || strings.Contains(cur, "[MOTION_TRACKS]") {
		return cur
	}
	if cur == "" {
		return formatted
	}
	return cur + "\n" + formatted
}

func applyMotionLeadToAction(act *domain.Action, tracks []decision.MotionTrack, obs domain.ObservationSnapshot, frameW, frameH int, goos string) bool {
	if act == nil || act.LeadMS <= 0 || len(tracks) == 0 || !act.TargetPoint.Valid() {
		return false
	}
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
	default:
		return false
	}

	targetFrame := act.TargetPoint
	if len(obs.Layout.Tiles) > 0 {
		fw, fh := frameW, frameH
		if fw <= 0 && tracks[0].FrameWidth > 0 {
			fw = tracks[0].FrameWidth
		}
		if fh <= 0 && tracks[0].FrameHeight > 0 {
			fh = tracks[0].FrameHeight
		}
		mapped, ok := projectDesktopPointToFrameFloatForOS(act.TargetPoint, obs, fw, fh, goos)
		if !ok || !mapped.Valid() {
			return false
		}
		targetFrame = mapped
	}

	bestIdx := -1
	bestDist := math.Inf(1)
	for i, tr := range tracks {
		if tr.Confidence < motionLeadMinConfidence || !tr.Position.Valid() {
			continue
		}
		if math.IsNaN(tr.VX) || math.IsInf(tr.VX, 0) || math.IsNaN(tr.VY) || math.IsInf(tr.VY, 0) {
			continue
		}
		dist := math.Hypot(tr.Position.X-targetFrame.X, tr.Position.Y-targetFrame.Y)
		if dist > motionLeadCaptureRadiusPx {
			continue
		}
		if bestIdx < 0 ||
			dist < bestDist-1e-6 ||
			(math.Abs(dist-bestDist) <= 1e-6 && (tr.Confidence > tracks[bestIdx].Confidence || (tr.Confidence == tracks[bestIdx].Confidence && tr.ID < tracks[bestIdx].ID))) {
			bestIdx = i
			bestDist = dist
		}
	}
	if bestIdx < 0 {
		return false
	}

	leadMS := min(act.LeadMS, domain.MaxActionLeadMS)
	best := tracks[bestIdx]
	predCenter := best.PredictAt(time.Duration(leadMS) * time.Millisecond)
	if !predCenter.Valid() {
		return false
	}
	fwClamp, fhClamp := frameW, frameH
	if fwClamp <= 0 {
		fwClamp = best.FrameWidth
	}
	if fhClamp <= 0 {
		fhClamp = best.FrameHeight
	}
	dx := predCenter.X - best.Position.X
	dy := predCenter.Y - best.Position.Y
	predFrame := domain.Point{
		X: targetFrame.X + dx,
		Y: targetFrame.Y + dy,
	}
	if fwClamp > 1 {
		predFrame.X = clampCoord(predFrame.X, 0, float64(fwClamp-1))
	} else if fwClamp == 1 {
		predFrame.X = 0
	}
	if fhClamp > 1 {
		predFrame.Y = clampCoord(predFrame.Y, 0, float64(fhClamp-1))
	} else if fhClamp == 1 {
		predFrame.Y = 0
	}
	if !predFrame.Valid() {
		return false
	}

	predDesktop := predFrame
	var dispID string
	if len(obs.Layout.Tiles) > 0 {
		fw, fh := frameW, frameH
		if fw <= 0 {
			fw = best.FrameWidth
		}
		if fh <= 0 {
			fh = best.FrameHeight
		}
		if obs.Layout.EncodedSize.Valid() && fw > 0 && fh > 0 {
			encPt := domain.Point{
				X: predFrame.X * (obs.Layout.EncodedSize.Width / float64(fw)),
				Y: predFrame.Y * (obs.Layout.EncodedSize.Height / float64(fh)),
			}
			mapped, dID, err := mapFramePointToDesktopForOS(encPt, obs, goos)
			if err != nil || !mapped.Valid() {
				return false
			}
			predDesktop = mapped
			dispID = dID
		} else if len(obs.Layout.Tiles) == 1 && fw > 0 && fh > 0 {
			dispBounds := tileDesktopBoundsForOS(obs.Layout.Tiles[0], goos)
			if !dispBounds.Valid() {
				return false
			}
			dx := dispBounds.X + (predFrame.X/float64(fw))*dispBounds.Width
			dy := dispBounds.Y + (predFrame.Y/float64(fh))*dispBounds.Height
			if dispBounds.Width > 1 {
				dx = clampCoord(dx, dispBounds.X, dispBounds.X+dispBounds.Width-1)
			}
			if dispBounds.Height > 1 {
				dy = clampCoord(dy, dispBounds.Y, dispBounds.Y+dispBounds.Height-1)
			}
			predDesktop = domain.Point{X: dx, Y: dy}
			dispID = obs.Layout.Tiles[0].DisplayID
		} else {
			return false
		}
	}
	if !predDesktop.Valid() {
		return false
	}
	act.TargetPoint = predDesktop
	if act.DisplayID == "" && dispID != "" {
		act.DisplayID = dispID
	}
	act.LeadMS = 0
	return true
}

func (e *Engine) sleepAndCaptureWaitMotionStripWithMeta(ctx context.Context, epoch uint64, dur time.Duration, initial domain.ObservationSnapshot) (waitMotionMeta, error) {
	if dur < 400*time.Millisecond || e.cfg.Observer == nil {
		return waitMotionMeta{}, sleepCtx(ctx, dur)
	}
	type motionSample struct {
		jpeg   []byte
		digest screenPerceptualDigest
		at     time.Time
		w      int
		h      int
	}
	start := time.Now()
	var collected []motionSample
	if !IsSensitiveObservation(initial) && !initial.SelfPolluted && len(initial.EncodedJPEG) > 0 {
		w, h := 0, 0
		if cfg, cfgErr := jpeg.DecodeConfig(bytes.NewReader(initial.EncodedJPEG)); cfgErr == nil && cfg.Width > 0 && cfg.Height > 0 {
			w, h = cfg.Width, cfg.Height
		}
		collected = append(collected, motionSample{
			jpeg:   initial.EncodedJPEG,
			digest: computeInteriorPerceptualDigest(initial.EncodedJPEG),
			at:     start,
			w:      w,
			h:      h,
		})
	}
	samples := 4
	if len(collected) == 1 {
		samples = 3
	}
	interval := dur / time.Duration(samples)
	if interval < 120*time.Millisecond {
		samples = max(2, int(dur/(120*time.Millisecond)))
		interval = dur / time.Duration(samples)
	}
	for i := 1; i <= samples; i++ {
		target := start.Add(time.Duration(i) * interval)
		if i == samples {
			target = start.Add(dur)
		}
		if wait := time.Until(target); wait > 0 {
			if err := sleepCtx(ctx, wait); err != nil {
				return waitMotionMeta{}, err
			}
		}
		if !e.epochValid(epoch) {
			return waitMotionMeta{}, errEpochRevokedDuringCapture
		}
		if len(collected) >= 4 {
			continue
		}
		snap, err := e.captureSafeObservation(ctx, epoch)
		if err != nil || IsSensitiveObservation(snap) || snap.SelfPolluted || len(snap.EncodedJPEG) == 0 {
			continue
		}
		w, h := 0, 0
		if cfg, cfgErr := jpeg.DecodeConfig(bytes.NewReader(snap.EncodedJPEG)); cfgErr == nil && cfg.Width > 0 && cfg.Height > 0 {
			w, h = cfg.Width, cfg.Height
		}
		collected = append(collected, motionSample{
			jpeg:   snap.EncodedJPEG,
			digest: computeInteriorPerceptualDigest(snap.EncodedJPEG),
			at:     time.Now(),
			w:      w,
			h:      h,
		})
	}
	if len(collected) < 2 {
		return waitMotionMeta{}, nil
	}
	hasChange := false
	for i := 1; i < len(collected); i++ {
		if !collected[i].digest.unchangedFrom(collected[0].digest) {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return waitMotionMeta{}, nil
	}
	jpegs := make([][]byte, len(collected))
	fullW, fullH := 0, 0
	for i := range collected {
		jpegs[i] = collected[i].jpeg
		if collected[i].w > 0 && collected[i].h > 0 {
			fullW, fullH = collected[i].w, collected[i].h
		}
	}
	sheet := buildMotionContactSheet2x2(jpegs)
	if len(sheet) == 0 {
		return waitMotionMeta{}, nil
	}
	span := collected[len(collected)-1].at.Sub(collected[0].at)
	if span <= 0 {
		span = dur
	}
	return waitMotionMeta{
		jpeg:    sheet,
		span:    span,
		fullW:   fullW,
		fullH:   fullH,
		winID:   initial.ActiveWindow.WindowID,
		dispRev: initial.DisplayRevision,
		dispSig: displayTopologySignature(initial),
	}, nil
}

func buildMotionContactSheet2x2(frames [][]byte) []byte {
	if len(frames) < 2 {
		return nil
	}
	if len(frames) > 4 {
		frames = frames[len(frames)-4:]
	}
	const cellW, cellH = 320, 200
	sheet := image.NewRGBA(image.Rect(0, 0, cellW*2, cellH*2))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 15, G: 23, B: 42, A: 255}}, image.Point{}, draw.Src)
	for idx, raw := range frames {
		cfg, cfgErr := jpeg.DecodeConfig(bytes.NewReader(raw))
		if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
			continue
		}
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil || img == nil {
			continue
		}
		sb := img.Bounds()
		sw, sh := sb.Dx(), sb.Dy()
		if sw <= 0 || sh <= 0 {
			continue
		}
		ox := (idx % 2) * cellW
		oy := (idx / 2) * cellH
		for y := 0; y < cellH; y++ {
			sy := sb.Min.Y + (y*sh)/cellH
			for x := 0; x < cellW; x++ {
				sx := sb.Min.X + (x*sw)/cellW
				sheet.Set(ox+x, oy+y, img.At(sx, sy))
			}
		}
		badgeBG := color.RGBA{R: 15, G: 23, B: 42, A: 255}
		badgeFG := color.RGBA{R: 250, G: 204, B: 21, A: 255}
		for by := 4; by < 20; by++ {
			for bx := 4; bx < 8+idx*10+8; bx++ {
				sheet.SetRGBA(ox+bx, oy+by, badgeBG)
			}
		}
		for pip := 0; pip <= idx; pip++ {
			for py := 8; py < 16; py++ {
				for px := 8 + pip*10; px < 14+pip*10; px++ {
					sheet.SetRGBA(ox+px, oy+py, badgeFG)
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, sheet, &jpeg.Options{Quality: 55}); err != nil || buf.Len() == 0 {
		return nil
	}
	return buf.Bytes()
}
