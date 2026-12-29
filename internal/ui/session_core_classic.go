package ui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/media/redink"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/skills"
)

// ActiveDecisionRouter returns the live L0/L1 tiered decision router synchronized with Config & SecretStore.
func (c *SessionCore) ActiveDecisionRouter() *decision.Router {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.decisionRouter == nil {
		c.rebuildDecisionRouterLocked()
	}
	return c.decisionRouter
}

func (c *SessionCore) rebuildDecisionRouterLocked() {
	router, err := BuildDecisionRouterWithPolicy(c.cfg.Decision, c.cfg.LocalLLM, c.secrets, c.cfg.Privacy.AllowLANPlaintextHTTP)
	if err != nil {
		c.logger.Warn("decision router fell back to L0 local heuristics", "err", err)
		c.decisionRouter = decision.NewRouter(decision.RouterOptions{
			Strategy: decision.StrategyLocalFirst,
			Cache:    decision.NewCache(256, 5*time.Second, c.nowFn),
		})
		return
	}
	c.decisionRouter = router
}

// BuildDecisionRouter constructs a live L0/L1 tiered decision.Router from cfg and secrets.
func BuildDecisionRouter(cfg config.DecisionConfig, secrets config.SecretReader) (*decision.Router, error) {
	return BuildDecisionRouterWithLocal(cfg, config.LocalLLMConfig{}, secrets)
}

// BuildDecisionRouterWithLocal constructs a live L0/L1 tiered decision.Router while threading the
// user's configured LocalLLMConfig so custom loopback ports (e.g. custom oMLX ports; Issue #9)
// resolve their isolated Keychain local token slot accurately.
func BuildDecisionRouterWithLocal(cfg config.DecisionConfig, localCfg config.LocalLLMConfig, secrets config.SecretReader) (*decision.Router, error) {
	return BuildDecisionRouterWithPolicy(cfg, localCfg, secrets, false)
}

// BuildDecisionRouterWithPolicy constructs a live L0/L1 tiered decision.Router while threading
// local loopback settings and the explicit Privacy.AllowLANPlaintextHTTP policy.
func BuildDecisionRouterWithPolicy(cfg config.DecisionConfig, localCfg config.LocalLLMConfig, secrets config.SecretReader, allowLANPlaintext bool) (*decision.Router, error) {
	strat := decision.StrategyLocalFirst
	switch cfg.EffectiveStrategy() {
	case config.DecisionStrategyHybrid:
		strat = decision.StrategyHybrid
	case config.DecisionStrategyLocalOnly:
		return decision.NewRouter(decision.RouterOptions{
			Strategy: decision.StrategyLocalFirst,
			Cache:    decision.NewCache(256, 5*time.Second, nil),
		}), nil
	}

	opts := decision.RouterOptions{
		Strategy: strat,
		Cache:    decision.NewCache(256, 5*time.Second, nil),
	}

	switch cfg.EffectiveBackend() {
	case config.DecisionBackendLocal:
		return decision.NewRouter(opts), nil

	case config.DecisionBackendGemini:
		if secrets == nil {
			return nil, config.ErrSecretStoreUnsupported
		}
		eng, err := decision.NewGeminiDecisionEngine(decision.GeminiDecisionOptions{
			Model: cfg.ActiveModel(),
			Secret: func() ([]byte, error) {
				k, _, err := config.ResolveSecretWithFallback(
					secrets,
					config.SecretKeyDecisionGeminiAPIKey,
					config.FallbackSecretKeyForDecision(cfg),
				)
				return k, err
			},
		})
		if err != nil {
			return nil, err
		}
		opts.L1Dedicated = eng
		return decision.NewRouter(opts), nil

	case config.DecisionBackendClef:
		if secrets == nil {
			return nil, config.ErrSecretStoreUnsupported
		}
		if strings.TrimSpace(cfg.ClefAccountID) == "" {
			return nil, errors.New("decision: clef_account_id is required")
		}
		eng, err := decision.NewClefDecisionEngine(decision.ClefDecisionOptions{
			AccountID: strings.TrimSpace(cfg.ClefAccountID),
			Model:     cfg.ActiveModel(),
			Secret: func() ([]byte, error) {
				return secrets.Get(config.SecretKeyDecisionClefAPIKey)
			},
		})
		if err != nil {
			return nil, err
		}
		opts.L1Dedicated = eng
		return decision.NewRouter(opts), nil

	case config.DecisionBackendStructured:
		ep, err := config.VerifyCustomHTTPEndpointWithPolicy(cfg.StructuredURL, allowLANPlaintext)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(ep, "/chat/completions") {
			ep = strings.TrimRight(ep, "/") + "/chat/completions"
		}
		fb := config.FallbackSecretKeyForDecision(cfg)
		secretFn := func() ([]byte, error) {
			if config.IsLoopbackEndpoint(ep) {
				return resolveLoopbackToken(localCfg, ep, secrets)
			}
			if secrets == nil {
				return nil, config.ErrSecretStoreUnsupported
			}
			k, _, err := config.ResolveSecretWithFallback(secrets, config.SecretKeyDecisionCustomAPIKey, fb)
			return k, err
		}
		eng, err := decision.NewStructuredDecisionEngine(decision.StructuredDecisionOptions{
			Endpoint:              ep,
			Model:                 cfg.ActiveModel(),
			Secret:                secretFn,
			AllowLANPlaintextHTTP: allowLANPlaintext,
		})
		if err != nil {
			return nil, err
		}
		opts.L2Structured = eng
		return decision.NewRouter(opts), nil

	case config.DecisionBackendOpenAI:
		ep, err := config.VerifyCustomHTTPEndpointWithPolicy(cfg.OpenAIURL, allowLANPlaintext)
		if err != nil {
			return nil, err
		}
		fb := config.FallbackSecretKeyForDecision(cfg)
		eng, err := decision.NewOpenAIDecisionEngine(decision.OpenAIDecisionOptions{
			Name:                  "openai_decisions",
			BaseURL:               ep,
			Model:                 cfg.ActiveModel(),
			SupportsImg:           true,
			AllowLANPlaintextHTTP: allowLANPlaintext,
			SecretFunc: func() ([]byte, error) {
				if config.IsLoopbackEndpoint(ep) {
					return resolveLoopbackToken(localCfg, ep, secrets)
				}
				if secrets == nil {
					return nil, config.ErrSecretStoreUnsupported
				}
				k, _, err := config.ResolveSecretWithFallback(secrets, config.SecretKeyDecisionOpenAIAPIKey, fb)
				return k, err
			},
		})
		if err != nil {
			return nil, err
		}
		opts.L1Dedicated = eng
		return decision.NewRouter(opts), nil

	case config.DecisionBackendJev:
		ep, err := config.VerifyCustomHTTPEndpointWithPolicy(cfg.JevURL, allowLANPlaintext)
		if err != nil {
			return nil, err
		}
		fb := config.FallbackSecretKeyForDecision(cfg)
		eng, err := decision.NewOpenAIDecisionEngine(decision.OpenAIDecisionOptions{
			Name:                  "jev",
			BaseURL:               ep,
			Model:                 cfg.ActiveModel(),
			SupportsImg:           false,
			AllowLANPlaintextHTTP: allowLANPlaintext,
			SecretFunc: func() ([]byte, error) {
				if config.IsLoopbackEndpoint(ep) {
					return resolveLoopbackToken(localCfg, ep, secrets)
				}
				if secrets == nil {
					return nil, config.ErrSecretStoreUnsupported
				}
				k, _, err := config.ResolveSecretWithFallback(secrets, config.SecretKeyDecisionJevAPIKey, fb)
				return k, err
			},
		})
		if err != nil {
			return nil, err
		}
		opts.L1Dedicated = eng
		return decision.NewRouter(opts), nil

	default:
		return decision.NewRouter(opts), nil
	}
}

// SubmitTextTurn sends a user text prompt paired with either the active offline sandbox observation
// or a live privacy-filtered physical screen observation.
func (c *SessionCore) SubmitTextTurn(ctx context.Context, text string, overlayInset domain.Point) (string, error) {
	return c.SubmitTextTurnWithCursor(ctx, text, overlayInset, domain.Point{}, nil)
}

// SubmitTextTurnWithCursor resolves whole-page overview vs pointer-anchored deictic intent
// (preserving sensitive-control HitTest redaction) before submitting the user text turn
// (v0.5.1 Batch 2.3).
func (c *SessionCore) SubmitTextTurnWithCursor(
	ctx context.Context,
	text string,
	overlayInset domain.Point,
	cursorPt domain.Point,
	elements []grounding.Element,
) (string, error) {
	c.opMu.Lock()
	eng := c.activeEngine
	pol := c.activePolicy
	sandboxID := c.activeSandboxID
	customInstr := strings.TrimSpace(c.cfg.UI.CustomInstructions)
	c.opMu.Unlock()

	if eng == nil || pol == nil {
		return "", ErrSessionNotActive
	}

	effectiveText := text
	if deictic := grounding.ResolveDeicticReference(text, cursorPt, elements); deictic.EnrichedPrompt != "" {
		effectiveText = deictic.EnrichedPrompt
	}
	if sandboxID == "" && customInstr != "" && strings.TrimSpace(effectiveText) != "" {
		effectiveText = "[User guidance preferences]\n" + customInstr + "\n[/User guidance preferences]\n\n" + effectiveText
	}

	if sandboxID != "" {
		dispRev, targetRev := c.overlays.CurrentRevisions()
		obs, err := tutor.BuildSandboxObservation(sandboxID, tutor.FlyerObservationOptions{
			SessionID:       pol.SessionID(),
			Epoch:           eng.CurrentEpoch(),
			DisplayRevision: dispRev,
			TargetRevision:  targetRev,
			OverlayInset:    overlayInset,
		})
		if err != nil {
			return "", err
		}
		turnID, err := eng.SubmitTurn(ctx, tutor.TurnRequest{
			Text:              effectiveText,
			Observation:       &obs,
			ObservationSource: tutor.SourceOfflineSandbox,
		})
		if err != nil {
			c.emitIssue(control.ClassifyError(err))
			return "", err
		}
		return turnID, nil
	}

	if sandboxID == "" && c.overlays != nil {
		c.overlays.NotifyNewTurnStarted()
	}
	var obsPtr *domain.ObservationSnapshot
	var src tutor.ObservationSource
	if pol.ScreenSharingAllowed() && c.observer != nil {
		obs, ok := c.tryConsumeSpeculativeObs(ctx)
		if !ok {
			var err error
			obs, err = c.capturePhysicalForTurn(ctx, *pol, eng)
			if err != nil {
				return "", err
			}
		}
		obsPtr = &obs
		src = tutor.SourcePhysicalCapture
	}
	turnID, err := eng.SubmitTurn(ctx, tutor.TurnRequest{
		Text:              effectiveText,
		Observation:       obsPtr,
		ObservationSource: src,
	})
	if err != nil {
		c.emitIssue(control.ClassifyError(err))
		return "", err
	}
	return turnID, nil
}

// SetSpeculativeObsCache wires a shared Tier-1 SpeculativeObsCache so SubmitTextTurnWithCursor
// can reuse a fresh matching clean snapshot instead of re-capturing on EOS.
func (c *SessionCore) SetSpeculativeObsCache(cache *SpeculativeObsCache) {
	if c == nil {
		return
	}
	c.opMu.Lock()
	c.specObsCache = cache
	c.opMu.Unlock()
}

func (c *SessionCore) tryConsumeSpeculativeObs(ctx context.Context) (domain.ObservationSnapshot, bool) {
	if c == nil {
		return domain.ObservationSnapshot{}, false
	}
	c.opMu.Lock()
	cache := c.specObsCache
	observer := c.observer
	prevWinID := strings.TrimSpace(c.prevTargetWin.WindowID)
	c.opMu.Unlock()
	if c.IsPrivacyPaused() {
		if cache != nil {
			cache.Invalidate()
		}
		return domain.ObservationSnapshot{}, false
	}
	if cache == nil || !c.exclHealth.CanUpload() {
		return domain.ObservationSnapshot{}, false
	}
	var expectedDispRev uint64
	if c.overlays != nil {
		expectedDispRev, _ = c.overlays.CurrentRevisions()
	}
	expectedWinID := prevWinID
	if observer != nil {
		if obsRev := observer.DisplayRevision(); obsRev > expectedDispRev {
			expectedDispRev = obsRev
		}
		if aw, ok := observer.(interface {
			ActiveWindow(context.Context, int) (domain.WindowIdentity, error)
		}); ok {
			if win, err := aw.ActiveWindow(ctx, os.Getpid()); err == nil {
				if win.SensitiveApp || win.IsSecureInput || domain.IsOSLockscreenWindow(win) {
					cache.Invalidate()
					return domain.ObservationSnapshot{}, false
				}
				expectedWinID = strings.TrimSpace(win.WindowID)
			}
		}
	}
	// Fail-closed: only reuse when current active window identity is verified non-empty.
	if expectedWinID == "" {
		return domain.ObservationSnapshot{}, false
	}
	obs, _, ok := cache.ConsumeFresh(c.nowFn(), SpeculativeObsTTL, expectedWinID, expectedDispRev)
	if !ok {
		return domain.ObservationSnapshot{}, false
	}
	return obs, true
}

func isDisplayAuthorizedByPolicy(pol config.SessionPolicy, dispID string) bool {
	dispID = strings.TrimSpace(dispID)
	if dispID == "" {
		return false
	}
	switch pol.ShareMode() {
	case domain.ShareDisabled:
		return false
	case domain.SharePinnedDisplay, domain.ShareExplicitDisplays:
		return slices.Contains(pol.AuthorizedDisplayIDs(), dispID)
	case domain.ShareFollowActive:
		auth := pol.AuthorizedDisplayIDs()
		return auth == nil || slices.Contains(auth, dispID)
	default:
		return false
	}
}

func isDisplayAuthorizedByShareConfig(cfg config.ShareConfig, dispID string) bool {
	dispID = strings.TrimSpace(dispID)
	if dispID == "" {
		return false
	}
	switch cfg.DefaultShareMode {
	case domain.ShareDisabled:
		return false
	case domain.SharePinnedDisplay:
		return len(cfg.AuthorizedDisplayIDs) == 0 || slices.Contains(cfg.AuthorizedDisplayIDs, dispID)
	case domain.ShareExplicitDisplays:
		return slices.Contains(cfg.AuthorizedDisplayIDs, dispID)
	case domain.ShareFollowActive:
		return len(cfg.AuthorizedDisplayIDs) == 0 || slices.Contains(cfg.AuthorizedDisplayIDs, dispID)
	default:
		return false
	}
}

func (c *SessionCore) resolveDefaultObserverDisplayID(ctx context.Context) (string, []domain.DisplayInfo) {
	if c == nil {
		return "", nil
	}
	c.opMu.Lock()
	observer := c.observer
	liveDisplays := slices.Clone(c.liveDisplays)
	c.opMu.Unlock()

	type displayLister interface {
		Displays(context.Context) ([]domain.DisplayInfo, error)
	}
	if lister, ok := observer.(displayLister); ok && lister != nil {
		baseCtx := ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		dispCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		displays, err := lister.Displays(dispCtx)
		cancel()
		if err == nil && len(displays) > 0 {
			first := ""
			for _, d := range displays {
				id := strings.TrimSpace(d.ID)
				if id == "" {
					continue
				}
				if d.IsPrimary {
					return id, displays
				}
				if first == "" {
					first = id
				}
			}
			if first != "" {
				return first, displays
			}
			return "", displays
		}
	}
	for _, d := range liveDisplays {
		if id := strings.TrimSpace(d.DisplayID); id != "" {
			return id, nil
		}
	}
	return "", nil
}

// CaptureCleanObservation captures a single privacy-filtered desktop frame before showing the
// Circle-to-Ask red-ink canvas or running read-only Parallel QA, failing closed on sensitive windows
// or self-pollution.
func (c *SessionCore) CaptureCleanObservation(ctx context.Context) (domain.ObservationSnapshot, error) {
	return c.CaptureCleanObservationForDisplay(ctx, "")
}

// CaptureCleanObservationForDisplay captures a single privacy-filtered desktop frame scoped to
// preferredDisplayID (when non-empty and authorized by policy/config) with secondary tiles
// disabled so Circle-to-Ask always aligns with the monitor being drawn on.
func (c *SessionCore) CaptureCleanObservationForDisplay(ctx context.Context, preferredDisplayID string) (domain.ObservationSnapshot, error) {
	if c == nil {
		return domain.ObservationSnapshot{}, errors.New("circle_ask: session core unavailable")
	}
	preferred := strings.TrimSpace(preferredDisplayID)
	c.opMu.Lock()
	eng := c.activeEngine
	pol := c.activePolicy
	sandboxID := c.activeSandboxID
	observer := c.observer
	shareCfg := c.cfg.Share
	c.opMu.Unlock()

	if observer == nil {
		return domain.ObservationSnapshot{}, errors.New("circle_ask: screen observer unavailable")
	}
	if pol != nil && eng != nil && sandboxID == "" {
		if !pol.ScreenSharingAllowed() {
			return domain.ObservationSnapshot{}, errors.New("circle_ask: screen sharing disabled")
		}
		if preferred != "" {
			if !isDisplayAuthorizedByPolicy(*pol, preferred) {
				return domain.ObservationSnapshot{}, errors.New("circle_ask: display not authorized for screen sharing")
			}
			return c.capturePhysicalForTurnWithDisplay(ctx, *pol, eng, preferred)
		}
		return c.capturePhysicalForTurn(ctx, *pol, eng)
	}
	if shareCfg.DefaultShareMode == domain.ShareDisabled {
		return domain.ObservationSnapshot{}, errors.New("circle_ask: screen sharing disabled")
	}
	if !c.queryPermissions().ScreenGranted() {
		return domain.ObservationSnapshot{}, errors.New("circle_ask: screen recording permission required")
	}
	shareMode := shareCfg.DefaultShareMode
	authIDs := slices.Clone(shareCfg.AuthorizedDisplayIDs)
	includeSecondary := shareCfg.IncludeSecondaryTile
	if preferred != "" {
		if !isDisplayAuthorizedByShareConfig(shareCfg, preferred) {
			return domain.ObservationSnapshot{}, errors.New("circle_ask: display not authorized for screen sharing")
		}
		if len(shareCfg.AuthorizedDisplayIDs) == 0 {
			defID, obsDisplays := c.resolveDefaultObserverDisplayID(ctx)
			if len(obsDisplays) == 1 && defID != "" &&
				!slices.ContainsFunc(obsDisplays, func(d domain.DisplayInfo) bool {
					return strings.TrimSpace(d.ID) == preferred
				}) {
				preferred = defID
			}
		}
		shareMode = domain.SharePinnedDisplay
		authIDs = []string{preferred}
		includeSecondary = false
	} else if shareMode == domain.SharePinnedDisplay && len(authIDs) == 0 {
		if defID, _ := c.resolveDefaultObserverDisplayID(ctx); defID != "" {
			authIDs = []string{defID}
		}
	}
	var ep uint64
	if c.epochs != nil {
		ep = c.epochs.Current()
	}
	req := ports.CaptureRequest{
		SessionID:            "circle-ask",
		Epoch:                ep,
		ShareMode:            shareMode,
		AuthorizedDisplayIDs: authIDs,
		IncludeSecondaryTile: includeSecondary,
		MaxLongEdgePx:        1920,
		MaxEncodedBytes:      config.DefaultMaxJPEGBytes,
	}
	out, err := observer.CaptureDetailed(ctx, req)
	if errors.Is(err, privacy.ErrCaptureBlockedSensitive) {
		return domain.ObservationSnapshot{}, err
	}
	if errors.Is(err, privacy.ErrSelfPollutedCapture) || errors.Is(err, privacy.ErrExclusionFailed) {
		return domain.ObservationSnapshot{}, err
	}
	if err != nil {
		return domain.ObservationSnapshot{}, err
	}
	if out.Snapshot.SelfPolluted || len(out.Snapshot.SensitiveRects) > 0 ||
		out.Snapshot.ActiveWindow.SensitiveApp || out.Snapshot.ActiveWindow.IsSecureInput ||
		domain.IsOSLockscreenWindow(out.Snapshot.ActiveWindow) {
		return domain.ObservationSnapshot{}, privacy.ErrCaptureBlockedSensitive
	}
	return out.Snapshot, nil
}

// SubmitPreCapturedTextTurn submits a Tutor text turn using a pre-captured clean snapshot and an
// optional validated RedInkAnnotation. Never forges SessionID or Epoch: stale, undated, or
// mismatched snapshots trigger a fresh capture. Red-ink strokes are projected onto obs's matching
// display tile and composited strictly in memory onto a copy of JPEG bytes (never mutating preObs
// or writing to disk).
func (c *SessionCore) SubmitPreCapturedTextTurn(
	ctx context.Context,
	text string,
	preObs *domain.ObservationSnapshot,
	capturedAt time.Time,
	redInk *domain.RedInkAnnotation,
) (string, error) {
	if c == nil {
		return "", ErrSessionNotActive
	}
	if redInk != nil {
		if err := redInk.Validate(); err != nil {
			return "", err
		}
	}
	c.opMu.Lock()
	eng := c.activeEngine
	pol := c.activePolicy
	sandboxID := c.activeSandboxID
	observer := c.observer
	customInstr := strings.TrimSpace(c.cfg.UI.CustomInstructions)
	c.opMu.Unlock()

	if eng == nil || pol == nil {
		return "", ErrSessionNotActive
	}

	effectiveText := text
	if sandboxID == "" && customInstr != "" && strings.TrimSpace(effectiveText) != "" {
		effectiveText = "[User guidance preferences]\n" + customInstr + "\n[/User guidance preferences]\n\n" + effectiveText
	}

	var (
		obs domain.ObservationSnapshot
		src tutor.ObservationSource
	)
	if sandboxID != "" {
		var dispRev, targetRev uint64
		if c.overlays != nil {
			dispRev, targetRev = c.overlays.CurrentRevisions()
		}
		var err error
		obs, err = tutor.BuildSandboxObservation(sandboxID, tutor.FlyerObservationOptions{
			SessionID:       pol.SessionID(),
			Epoch:           eng.CurrentEpoch(),
			DisplayRevision: dispRev,
			TargetRevision:  targetRev,
		})
		if err != nil {
			return "", err
		}
		src = tutor.SourceOfflineSandbox
	} else {
		curEpoch := eng.CurrentEpoch()
		now := c.nowFn()
		age := now.Sub(capturedAt)
		needFresh := preObs == nil ||
			capturedAt.IsZero() ||
			age < 0 ||
			age > PendingCircleAskTTL ||
			preObs.SessionID != pol.SessionID() ||
			preObs.Epoch == 0 ||
			preObs.Epoch != curEpoch
		if needFresh {
			if observer == nil || !pol.ScreenSharingAllowed() {
				return "", tutor.ErrStaleTurnEpoch
			}
			var err error
			if redInk != nil && strings.TrimSpace(redInk.DisplayID) != "" && isDisplayAuthorizedByPolicy(*pol, redInk.DisplayID) {
				obs, err = c.capturePhysicalForTurnWithDisplay(ctx, *pol, eng, strings.TrimSpace(redInk.DisplayID))
			} else {
				obs, err = c.capturePhysicalForTurn(ctx, *pol, eng)
			}
			if err != nil {
				return "", err
			}
		} else {
			obs = cloneObservationSnapshot(*preObs)
		}
		src = tutor.SourcePhysicalCapture
	}

	if redInk != nil {
		projectedInk, ok := domain.ProjectRedInkToObservation(*redInk, obs)
		if !ok {
			return "", errors.New("circle_ask: red-ink display mismatch")
		}
		composited, err := redink.CompositeJPEG(obs.EncodedJPEG, projectedInk)
		if err != nil {
			return "", err
		}
		obs.EncodedJPEG = composited
		if hint := projectedInk.FormatPromptHint(); hint != "" {
			if strings.TrimSpace(effectiveText) != "" {
				effectiveText = effectiveText + "\n\n" + hint
			} else {
				effectiveText = hint
			}
		}
	}
	if sandboxID == "" && c.overlays != nil {
		c.overlays.NotifyNewTurnStarted()
	}
	turnID, err := eng.SubmitTurn(ctx, tutor.TurnRequest{
		Text:              effectiveText,
		Observation:       &obs,
		ObservationSource: src,
	})
	if err != nil {
		c.emitIssue(control.ClassifyError(err))
		return "", err
	}
	return turnID, nil
}

func (c *SessionCore) capturePhysicalForTurn(ctx context.Context, pol config.SessionPolicy, eng *tutor.TutorEngine) (domain.ObservationSnapshot, error) {
	return c.capturePhysicalForTurnWithDisplay(ctx, pol, eng, "")
}

func (c *SessionCore) capturePhysicalForTurnWithDisplay(ctx context.Context, pol config.SessionPolicy, eng *tutor.TutorEngine, preferredDisplayID string) (domain.ObservationSnapshot, error) {
	var (
		out       observe.CaptureOutcome
		dispRev   uint64
		targetRev uint64
		health    privacy.ExclusionHealth
	)
	for attempt := 0; attempt < 2; attempt++ {
		if c.exclHealth.NeedsVerification() {
			if err := c.verifyExclusionHealth(ctx, pol, false); err != nil {
				return domain.ObservationSnapshot{}, err
			}
		}
		if !c.exclHealth.CanUpload() {
			c.emitIssue(control.NewIssue(control.IssueSelfPollutionDetected))
			return domain.ObservationSnapshot{}, tutor.ErrExclusionUnverified
		}

		probeGen := c.exclHealth.Generation()
		req := pol.CaptureRequest(1920)
		req.Epoch = eng.CurrentEpoch()
		if preferredDisplayID != "" {
			req.ShareMode = domain.SharePinnedDisplay
			req.AuthorizedDisplayIDs = []string{preferredDisplayID}
			req.IncludeSecondaryTile = false
		}
		var err error
		out, err = c.observer.CaptureDetailed(ctx, req)
		if errors.Is(err, privacy.ErrCaptureBlockedSensitive) {
			c.SetPrivacyPaused(true)
			c.AbortPTT(PTTSourceAny, 0, false)
			eng.SafetyStop(control.StopSourceSensitiveWindow, "sensitive window blocked capture")
			c.emitIssue(control.NewSensitiveWindowIssue(c.recordSafetyPauseError(err)))
			return domain.ObservationSnapshot{}, err
		}
		dispRev, targetRev = c.overlays.CurrentRevisions()
		obsRev := max(out.DisplayRevision, dispRev)
		if errors.Is(err, privacy.ErrSelfPollutedCapture) || errors.Is(err, privacy.ErrExclusionFailed) {
			c.exclHealth.RecordObservation(probeGen, obsRev, out.Exclusion, out.SelfPollution, err)
			c.AbortPTT(PTTSourceAny, 0, false)
			eng.SafetyStop(control.StopSourceSelfPollution, "self-pollution or exclusion failure")
			c.emitIssue(control.NewIssue(control.IssueSelfPollutionDetected))
			return domain.ObservationSnapshot{}, err
		}
		health = c.exclHealth.RecordObservation(probeGen, obsRev, out.Exclusion, out.SelfPollution, err)
		if err != nil {
			c.emitIssue(control.ClassifyError(err))
			return domain.ObservationSnapshot{}, err
		}
		if attempt == 0 && health == privacy.HealthUnknown && !out.SelfPollution.Polluted && out.Exclusion != privacy.ExclusionFailed {
			continue
		}
		// Fail-closed on ANY state other than Healthy or Degraded (including Unknown/Verifying/Blocked; Pi P2-1).
		if health != privacy.HealthHealthy && health != privacy.HealthDegraded {
			c.AbortPTT(PTTSourceAny, 0, false)
			eng.SafetyStop(control.StopSourceSelfPollution, "exclusion health unverified or blocked")
			c.emitIssue(control.NewIssue(control.IssueSelfPollutionDetected))
			if health == privacy.HealthBlocked {
				return domain.ObservationSnapshot{}, privacy.ErrSelfPollutedCapture
			}
			return domain.ObservationSnapshot{}, tutor.ErrExclusionUnverified
		}
		break
	}
	if health == privacy.HealthDegraded {
		c.emitIssue(control.NewIssue(control.IssueExclusionDegraded))
	}
	snap := out.Snapshot
	if c.overlays != nil {
		c.opMu.Lock()
		prevRect := c.prevTargetRect
		prevWin := c.prevTargetWin
		c.opMu.Unlock()

		curWin := snap.ActiveWindow
		curWinID := strings.TrimSpace(curWin.WindowID)
		prevWinID := strings.TrimSpace(prevWin.WindowID)
		curAppID := strings.TrimSpace(curWin.AppID)
		prevAppID := strings.TrimSpace(prevWin.AppID)

		curVerified := !curWin.IsSecureInput && !curWin.SensitiveApp && curWin.Bounds.Valid() &&
			(curWinID != "" || curAppID != "")
		prevVerified := !prevWin.IsSecureInput && !prevWin.SensitiveApp && prevWin.Bounds.Valid() &&
			(prevWinID != "" || prevAppID != "")

		sameIdentity := false
		if prevVerified && curVerified &&
			prevWin.PID == curWin.PID &&
			prevWin.ProcessStartUnixNano == curWin.ProcessStartUnixNano &&
			prevAppID == curAppID {
			if curWinID != "" || prevWinID != "" {
				sameIdentity = curWinID != "" && prevWinID != "" && curWinID == prevWinID
			} else {
				sameBounds := math.Abs(curWin.Bounds.X-prevWin.Bounds.X) <= targetMoveClearThresholdDIP &&
					math.Abs(curWin.Bounds.Y-prevWin.Bounds.Y) <= targetMoveClearThresholdDIP &&
					math.Abs(curWin.Bounds.Width-prevWin.Bounds.Width) <= targetMoveClearThresholdDIP &&
					math.Abs(curWin.Bounds.Height-prevWin.Bounds.Height) <= targetMoveClearThresholdDIP
				sameIdentity = curAppID != "" && prevAppID != "" && sameBounds
			}
		}

		if prevVerified && (!curVerified || !sameIdentity) {
			// Underlying non-Dive target window changed identity, lost valid bounds (e.g. minimized/offscreen),
			// or became unverified/sensitive: fail closed by advancing TargetRevision and clearing active annotations.
			_, curTargetRev := c.overlays.CurrentRevisions()
			nextRev := max(curTargetRev+1, snap.TargetRevision)
			c.overlays.SetTargetRevision(nextRev)
			dispRev, targetRev = c.overlays.CurrentRevisions()
		} else if curWin.Bounds.Valid() && prevRect.Valid() && (!prevVerified || sameIdentity) {
			if c.overlays.NotifyTargetWindowMoved(prevRect, curWin.Bounds) {
				dispRev, targetRev = c.overlays.CurrentRevisions()
			}
		}

		c.opMu.Lock()
		if !curVerified {
			c.prevTargetWin = domain.WindowIdentity{}
			c.prevTargetRect = domain.Rect{}
		} else {
			c.prevTargetWin = curWin
			c.prevTargetRect = curWin.Bounds
		}
		c.opMu.Unlock()
	}
	if snap.DisplayRevision < dispRev {
		snap.DisplayRevision = dispRev
		snap.Layout.TopologyRevision = dispRev
	}
	if snap.TargetRevision < targetRev {
		snap.TargetRevision = targetRev
	}
	return snap, nil
}

// PrimaryDisplayBounds returns the logical bounds of the primary live display (or 1280x720 fallback)
// for M1 read-only Desktop Skills visual cue projection.
func (c *SessionCore) PrimaryDisplayBounds() domain.Rect {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if len(c.liveDisplays) > 0 && c.liveDisplays[0].LogicalSize.Valid() {
		return domain.Rect{
			X:      0,
			Y:      0,
			Width:  c.liveDisplays[0].LogicalSize.Width,
			Height: c.liveDisplays[0].LogicalSize.Height,
		}
	}
	return domain.Rect{X: 0, Y: 0, Width: 1280, Height: 720}
}

// CaptureReadOnlySkillObservation captures one strictly local, M1 read-only observation snapshot
// for Desktop Skills Phase A recording (zero keystroke hooks, zero cloud uploads, fail-closed on
// missing Screen Recording permission or sensitive windows; Codex B3).
func (c *SessionCore) CaptureReadOnlySkillObservation(ctx context.Context) (skills.RecordObservationInput, error) {
	if c == nil || c.observer == nil {
		return skills.RecordObservationInput{}, errors.New("session: read-only screen observer unavailable")
	}
	perms := c.queryPermissions()
	if !perms.ScreenGranted() {
		return skills.RecordObservationInput{}, errors.New("session: screen recording permission required")
	}
	c.opMu.Lock()
	cfg := c.cfg.Clone()
	liveDisplays := slices.Clone(c.liveDisplays)
	ep := c.epochs.Current()
	now := c.nowFn()
	c.opMu.Unlock()

	visibleIDs := make([]string, 0, len(liveDisplays))
	for _, d := range liveDisplays {
		visibleIDs = append(visibleIDs, d.DisplayID)
	}
	validIDs, _, _ := config.ValidateAuthorizedDisplaysAgainstTopology(cfg.Share, visibleIDs)
	dispID := ""
	if len(validIDs) > 0 {
		dispID = validIDs[0]
	} else if len(visibleIDs) > 0 {
		dispID = visibleIDs[0]
	}
	maxBytes := cfg.Privacy.MaxJPEGBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultMaxJPEGBytes
	}
	var authIDs []string
	if dispID != "" {
		authIDs = []string{dispID}
	}
	req := ports.CaptureRequest{
		SessionID:            "skill-record",
		Epoch:                ep,
		ShareMode:            domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: authIDs,
		MaxLongEdgePx:        1280,
		MaxEncodedBytes:      maxBytes,
	}
	out, err := c.observer.CaptureDetailed(ctx, req)
	if errors.Is(err, privacy.ErrCaptureBlockedSensitive) {
		return skills.RecordObservationInput{
			ObservedAt: now,
			ActiveWindow: domain.WindowIdentity{
				IsSecureInput: true,
			},
		}, nil
	}
	if err != nil {
		return skills.RecordObservationInput{}, err
	}
	snap := out.Snapshot
	var rgba *image.RGBA
	if len(snap.EncodedJPEG) > 0 {
		if decoded, derr := jpeg.Decode(bytes.NewReader(snap.EncodedJPEG)); derr == nil {
			b := decoded.Bounds()
			img := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
			draw.Draw(img, img.Bounds(), decoded, b.Min, draw.Src)
			rgba = img
		}
	}
	obsAt := snap.CapturedAt
	if obsAt.IsZero() {
		obsAt = now
	}
	win := snap.ActiveWindow
	if !win.Bounds.Valid() && win.WindowID != "off-display" && rgba != nil {
		win.Bounds = domain.Rect{
			X:      0,
			Y:      0,
			Width:  float64(rgba.Bounds().Dx()),
			Height: float64(rgba.Bounds().Dy()),
		}
	}
	var ocrBlocks []skills.OCRTextBlock
	if rgba != nil && !snap.SelfPolluted && !win.IsSecureInput &&
		snap.ActiveWindow.WindowID != "off-display" && snap.ActiveWindow.Bounds.Valid() &&
		len(snap.Layout.Tiles) == 1 && snap.Layout.Tiles[0].RotationDegrees == 0 {
		tile := snap.Layout.Tiles[0]
		targetBounds := tile.LogicalBounds
		if snap.WindowBoundsInPhysical && tile.PhysicalBounds.Valid() {
			targetBounds = tile.PhysicalBounds
		}
		imgW := float64(rgba.Bounds().Dx())
		imgH := float64(rgba.Bounds().Dy())
		srcRect := domain.Rect{X: 0, Y: 0, Width: imgW, Height: imgH}
		tileOutOfBounds := false
		if tile.TileRect.Valid() {
			if tile.TileRect.X >= 0 && tile.TileRect.Y >= 0 &&
				tile.TileRect.X+tile.TileRect.Width <= imgW+1e-6 &&
				tile.TileRect.Y+tile.TileRect.Height <= imgH+1e-6 {
				srcRect = tile.TileRect
			} else {
				tileOutOfBounds = true
			}
		}
		if !tileOutOfBounds && srcRect.Valid() && targetBounds.Valid() {
			if rawOCR, oerr := observe.RecognizeTextBlocks(ctx, rgba, observe.OCROptions{Accurate: false, MaxBlocks: 256}); oerr == nil && len(rawOCR) > 0 {
				sx := targetBounds.Width / srcRect.Width
				sy := targetBounds.Height / srcRect.Height
				ox := targetBounds.X
				oy := targetBounds.Y
				ocrBlocks = make([]skills.OCRTextBlock, 0, len(rawOCR))
				for _, blk := range rawOCR {
					if !blk.Bounds.Valid() {
						continue
					}
					mapped := domain.Rect{
						X:      ox + (blk.Bounds.X-srcRect.X)*sx,
						Y:      oy + (blk.Bounds.Y-srcRect.Y)*sy,
						Width:  blk.Bounds.Width * sx,
						Height: blk.Bounds.Height * sy,
					}
					if !mapped.Valid() {
						continue
					}
					center := domain.Point{X: mapped.X + mapped.Width/2, Y: mapped.Y + mapped.Height/2}
					if !snap.ActiveWindow.Bounds.Contains(center) {
						continue
					}
					if rectOverlapsAny(mapped, snap.SensitiveRects) {
						continue
					}
					ocrBlocks = append(ocrBlocks, skills.OCRTextBlock{
						Text:       blk.Text,
						Bounds:     mapped,
						Confidence: blk.Confidence,
					})
				}
			}
		}
	}
	return skills.RecordObservationInput{
		ObservedAt:     obsAt,
		ActiveWindow:   win,
		FrameRGBA:      rgba,
		OCRBlocks:      ocrBlocks,
		SensitiveRects: append([]domain.Rect(nil), snap.SensitiveRects...),
	}, nil
}

func rectOverlapsAny(r domain.Rect, rects []domain.Rect) bool {
	if !r.Valid() {
		return false
	}
	for _, other := range rects {
		if !other.Valid() {
			continue
		}
		if r.X < other.X+other.Width && r.X+r.Width > other.X &&
			r.Y < other.Y+other.Height && r.Y+r.Height > other.Y {
			return true
		}
	}
	return false
}

// GradeSandbox performs pure read-only deterministic grading of rendered OverlayManager annotations
// WITHOUT mutating funnel counters or writing onboarding.json (safe for polling loops; Pi P2-9).
func (c *SessionCore) GradeSandbox(sandboxID string, overlayInset domain.Point) tutor.SandboxResult {
	spec, ok := tutor.SandboxByID(sandboxID)
	if !ok {
		return tutor.SandboxResult{SandboxID: sandboxID}
	}
	_, cmds, _ := c.overlays.SnapshotDisplay(spec.DisplayID)
	return tutor.VerifySandboxAnnotations(spec.ID, cmds, overlayInset)
}

// VerifySandbox deterministically grades rendered OverlayManager annotations for sandboxID
// and records completion once into OnboardingMachine + OnboardingStore.
func (c *SessionCore) VerifySandbox(sandboxID string, overlayInset domain.Point) tutor.SandboxResult {
	res := c.GradeSandbox(sandboxID, overlayInset)
	if _, ok := tutor.SandboxByID(sandboxID); !ok {
		return res
	}

	c.opMu.Lock()
	c.onboarding.RecordSandboxResult(res.SandboxID, res.Passed)
	_ = c.persistOnboardingLocked(c.onboarding.State())
	c.opMu.Unlock()

	if c.cb.OnSandboxVerified != nil {
		c.cb.OnSandboxVerified(res)
	}
	return res
}

// BeginPendingAction gates speculative completion audio/transcripts on TutorEngine while an
// external execution action is in flight.
func (c *SessionCore) BeginPendingAction(actionID string) {
	if c == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	c.opMu.Lock()
	eng := c.activeEngine
	pol := c.activePolicy
	c.opMu.Unlock()
	if eng == nil || pol == nil {
		return
	}
	eng.BeginPendingAction(pol.SessionID(), eng.CurrentEpoch(), actionID)
}

// ResolvePendingAction resolves a previously begun pending action on TutorEngine, flushing
// buffered output on success or discarding it and emitting localizedFailureNotice on failure.
func (c *SessionCore) ResolvePendingAction(res domain.ActionResult, localizedFailureNotice string) {
	if c == nil || strings.TrimSpace(res.ActionID) == "" {
		return
	}
	c.opMu.Lock()
	eng := c.activeEngine
	pol := c.activePolicy
	c.opMu.Unlock()
	if eng == nil || pol == nil {
		return
	}
	eng.ResolvePendingAction(pol.SessionID(), eng.CurrentEpoch(), res, localizedFailureNotice)
}

// EvaluateUserUtterance routes user speech/text through TutorEngine's 3-path non-destructive guard
// (wait-free standalone stop, backchannel duck-resume, and mid-flight revision steering).
func (c *SessionCore) EvaluateUserUtterance(text string, isFinal bool, moment tutor.TurnMoment) (tutor.TurnDecision, bool) {
	if c == nil {
		return tutor.TurnDecision{}, false
	}
	c.opMu.Lock()
	eng := c.activeEngine
	c.opMu.Unlock()
	if eng == nil {
		return tutor.TurnDecision{}, false
	}
	return eng.EvaluateUserUtterance(text, isFinal, moment), true
}

// SetReplayVisible records whether the Native GPU Replay window is currently shown under opMu
// so StartLiveSession and Replay visibility checks are strictly serialized (Codex P1-1, P1-25).
func (c *SessionCore) SetReplayVisible(visible bool) {
	c.opMu.Lock()
	c.replayVisible.Store(visible)
	c.opMu.Unlock()
}

// SuspendSharingForReplay halts active LIVE desktop screen sharing fail-closed before revealing Replay
// whenever capture-side exclusion has not yet been verified, while preserving offline zero-capture
// sandboxes intact (AGENTS.md §2.4, Codex P1-25 & P2-08).
func (c *SessionCore) SuspendSharingForReplay(reason string) bool {
	c.opMu.Lock()
	isLiveSharing := c.activePolicy != nil && c.activeSandboxID == "" && c.activePolicy.ScreenSharingAllowed()
	inTransition := c.transitioning
	c.opMu.Unlock()
	if inTransition {
		return false
	}
	if isLiveSharing {
		c.StopSession(control.StopSourceSelfPollution, reason)
	}
	c.opMu.Lock()
	stillLive := c.activePolicy != nil && c.activeSandboxID == "" && c.activePolicy.ScreenSharingAllowed()
	c.opMu.Unlock()
	return !stillLive
}

// QueryActiveWindowIdentity returns the current foreground window identity using the read-only
// observer without performing a full accessibility tree snapshot.
func (c *SessionCore) QueryActiveWindowIdentity(ctx context.Context) (domain.WindowIdentity, error) {
	if c == nil || c.observer == nil {
		return domain.WindowIdentity{}, errors.New("session: read-only screen observer unavailable")
	}
	type activeWindowQuerier interface {
		ActiveWindow(ctx context.Context, excludePID int) (domain.WindowIdentity, error)
	}
	awq, ok := c.observer.(activeWindowQuerier)
	if !ok {
		return domain.WindowIdentity{}, observe.ErrAXUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return awq.ActiveWindow(ctx, 0)
}

// QueryActiveWindowElements captures strictly read-only accessibility/UIA controls for the
// current foreground target window under a bounded timeout runner so hung apps never stall UI.
func (c *SessionCore) QueryActiveWindowElements(ctx context.Context) (domain.WindowIdentity, observe.AXSnapshot, error) {
	if c == nil || c.observer == nil {
		return domain.WindowIdentity{}, observe.AXSnapshot{}, errors.New("session: read-only screen observer unavailable")
	}
	type activeWindowQuerier interface {
		ActiveWindow(ctx context.Context, excludePID int) (domain.WindowIdentity, error)
	}
	awq, ok := c.observer.(activeWindowQuerier)
	if !ok {
		return domain.WindowIdentity{}, observe.AXSnapshot{}, observe.ErrAXUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}
	win, err := awq.ActiveWindow(ctx, 0)
	if err != nil {
		return domain.WindowIdentity{}, observe.AXSnapshot{}, err
	}
	if win.PID <= 0 {
		return win, observe.AXSnapshot{}, errors.New("session: active window PID unavailable")
	}
	c.axRunnerMu.Lock()
	if c.axRunner == nil {
		c.axRunner = observe.NewBoundedAXRunner(2, 400*time.Millisecond)
	}
	runner := c.axRunner
	c.axRunnerMu.Unlock()
	snap, err := observe.SnapshotUIElements(ctx, runner, win.PID)
	return win, snap, err
}
