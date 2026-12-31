package classic

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultCooldownBase     = 30 * time.Second
	maxCooldownCap          = 5 * time.Minute
	maxCooldownRetryAfter   = 10 * time.Minute
	defaultRetryBaseBackoff = 400 * time.Millisecond
	maxRetryAfterCap        = 5 * time.Second
	maxPlannerRetriesCap    = 5
)

// PlannerHTTPError records an upstream HTTP status code without ever embedding secrets
// or raw response bodies.
type PlannerHTTPError struct {
	Provider   string
	StatusCode int
	RetryAfter time.Duration
}

func (e *PlannerHTTPError) Error() string {
	return fmt.Sprintf("classic %s: HTTP %d", e.Provider, e.StatusCode)
}

func parseRetryAfterHeader(h http.Header) time.Duration {
	return parseRetryAfterHeaderAt(h, time.Now())
}

func parseRetryAfterHeaderAt(h http.Header, now time.Time) time.Duration {
	if h == nil {
		return 0
	}
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		maxSecs := int64(maxCooldownRetryAfter / time.Second)
		if secs > maxSecs {
			return maxCooldownRetryAfter
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		d := when.Sub(now)
		if d <= 0 {
			return 0
		}
		if d > maxCooldownRetryAfter {
			return maxCooldownRetryAfter
		}
		return d
	}
	return 0
}

func extractRetryAfterDuration(err error) time.Duration {
	var httpErr *PlannerHTTPError
	if errors.As(err, &httpErr) && httpErr.RetryAfter > 0 {
		if httpErr.RetryAfter > maxCooldownRetryAfter {
			return maxCooldownRetryAfter
		}
		return httpErr.RetryAfter
	}
	return 0
}

func isRateLimitError(err error) bool {
	var httpErr *PlannerHTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusTooManyRequests
}

func defaultSleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func computeRetryBackoff(attempt int, err error) time.Duration {
	delay := defaultRetryBaseBackoff
	for i := 0; i < attempt; i++ {
		if delay >= maxRetryAfterCap/2 {
			delay = maxRetryAfterCap
			break
		}
		delay *= 2
	}
	delay += time.Duration(time.Now().UnixNano()%100) * time.Millisecond
	var httpErr *PlannerHTTPError
	if errors.As(err, &httpErr) && httpErr.RetryAfter > delay {
		delay = httpErr.RetryAfter
	}
	if delay > maxRetryAfterCap {
		delay = maxRetryAfterCap
	}
	return delay
}

// IsTransientPlannerError reports whether err is a transient LLM transport/availability failure
// eligible for cooldown & secondary planner fallback.
//   - Eligible: HTTP 429, 502, 503, 504, 529, or network timeout / temporary deadline exceeded.
//   - NEVER eligible: ErrReflectTimeout (dedicated Reflector timeout must not cool down a healthy
//     primary planner), HTTP 401/403 auth errors (avoids re-uploading screenshots on bad keys),
//     HTTP 400/404/422 client/schema errors, ErrPayloadTooLarge, or non-HTTP decode/policy failures.
func IsTransientPlannerError(err error) bool {
	if err == nil || errors.Is(err, ErrReflectTimeout) {
		return false
	}
	var httpErr *PlannerHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusTooManyRequests,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout,
			529:
			return true
		default:
			return false
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

// PlannerTargetKey uniquely identifies a planner protocol, upstream endpoint, and model ID.
type PlannerTargetKey struct {
	Protocol string // "openai_compat" | "openai_responses" | "anthropic"
	Endpoint string
	Model    string
}

func normalizePlannerTargetKey(k PlannerTargetKey) PlannerTargetKey {
	return PlannerTargetKey{
		Protocol: strings.ToLower(strings.TrimSpace(k.Protocol)),
		Endpoint: strings.ToLower(strings.TrimRight(strings.TrimSpace(k.Endpoint), "/")),
		Model:    strings.TrimSpace(k.Model),
	}
}

// Equal reports whether k and other refer to the same normalized (Protocol, Endpoint, Model) target.
func (k PlannerTargetKey) Equal(other PlannerTargetKey) bool {
	return normalizePlannerTargetKey(k) == normalizePlannerTargetKey(other)
}

// IsZero reports whether all key fields are empty after normalization.
func (k PlannerTargetKey) IsZero() bool {
	return normalizePlannerTargetKey(k) == (PlannerTargetKey{})
}

type cooldownEntry struct {
	failures int
	until    time.Time
}

// CooldownRegistry tracks monotonic exponential cooldown windows (base -> 2x -> 4x, capped at 5m)
// per (normalizedEndpoint, modelID) pair.
type CooldownRegistry struct {
	mu      sync.Mutex
	base    time.Duration
	maxCap  time.Duration
	now     func() time.Time
	entries map[PlannerTargetKey]cooldownEntry
}

// NewCooldownRegistry creates a thread-safe CooldownRegistry.
// Non-positive baseCooldown defaults to 30s.
func NewCooldownRegistry(baseCooldown time.Duration, nowFn func() time.Time) *CooldownRegistry {
	if baseCooldown <= 0 {
		baseCooldown = defaultCooldownBase
	}
	if baseCooldown > maxCooldownCap {
		baseCooldown = maxCooldownCap
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &CooldownRegistry{
		base:    baseCooldown,
		maxCap:  maxCooldownCap,
		now:     nowFn,
		entries: make(map[PlannerTargetKey]cooldownEntry),
	}
}

// InCooldown reports whether key is currently in cooldown and the remaining duration until retry.
func (r *CooldownRegistry) InCooldown(key PlannerTargetKey) (bool, time.Duration) {
	if r == nil {
		return false, 0
	}
	nk := normalizePlannerTargetKey(key)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	ent, ok := r.entries[nk]
	if !ok {
		return false, 0
	}
	if !now.Before(ent.until) {
		return false, 0
	}
	return true, ent.until.Sub(now)
}

// RecordFailure advances key's exponential cooldown (base -> 2x -> 4x -> ..., capped at 5m)
// and returns the applied cooldown duration.
func (r *CooldownRegistry) RecordFailure(key PlannerTargetKey) time.Duration {
	return r.RecordFailureWithRetryAfter(key, 0)
}

// RecordFailureWithRetryAfter advances key's exponential cooldown and honors any upstream
// Retry-After duration clamped to [0, maxCooldownRetryAfter] (10m) when longer than backoff.
func (r *CooldownRegistry) RecordFailureWithRetryAfter(key PlannerTargetKey, retryAfter time.Duration) time.Duration {
	if r == nil {
		return 0
	}
	nk := normalizePlannerTargetKey(key)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	ent := r.entries[nk]
	ent.failures++
	dur := r.base
	for i := 1; i < ent.failures; i++ {
		if dur >= r.maxCap/2 {
			dur = r.maxCap
			break
		}
		dur *= 2
	}
	if dur > r.maxCap {
		dur = r.maxCap
	}
	if retryAfter > 0 {
		if retryAfter > maxCooldownRetryAfter {
			retryAfter = maxCooldownRetryAfter
		}
		if retryAfter > dur {
			dur = retryAfter
		}
	}
	ent.until = now.Add(dur)
	r.entries[nk] = ent
	return dur
}

// RecordSuccess clears any accumulated failure streak and cooldown window for key.
func (r *CooldownRegistry) RecordSuccess(key PlannerTargetKey) {
	if r == nil {
		return
	}
	nk := normalizePlannerTargetKey(key)
	r.mu.Lock()
	delete(r.entries, nk)
	r.mu.Unlock()
}

// RouteCapabilities describes optional planner route capabilities for fallback selection.
type RouteCapabilities struct {
	Vision     bool
	Tools      bool
	MaxContext int
}

// PlannerRoute binds a Planner instance to its normalized endpoint/model cooldown key and
// optional capability metadata. When CapabilitiesKnown is false (default zero value), the
// route is treated as capable of all requests for backwards compatibility.
type PlannerRoute struct {
	Key               PlannerTargetKey
	Planner           Planner
	Capabilities      RouteCapabilities
	CapabilitiesKnown bool
}

func routeSupportsRequest(rt PlannerRoute, needVision, needTools bool) bool {
	if !rt.CapabilitiesKnown {
		return true
	}
	if needVision && !rt.Capabilities.Vision {
		return false
	}
	if needTools && !rt.Capabilities.Tools {
		return false
	}
	return true
}

func prefixTurnsHaveImages(turns []PrefixTurn) bool {
	for i := range turns {
		if len(turns[i].ImageJPEG) > 0 || len(turns[i].ExtraImageJPEG) > 0 {
			return true
		}
	}
	return false
}

func resolveRouteModel(rt PlannerRoute, rtKey PlannerTargetKey) string {
	if m := strings.TrimSpace(rtKey.Model); m != "" {
		return m
	}
	if rt.Planner != nil {
		return strings.TrimSpace(rt.Planner.Name())
	}
	return ""
}

// CooldownRouterConfig configures a multi-model transient-error fallback router.
type CooldownRouterConfig struct {
	Primary    PlannerRoute
	Fallbacks  []PlannerRoute
	Cooldown   time.Duration // Defaults to 30s (e.g. from FallbackConfig.CooldownSeconds).
	MaxRetries int           // Per-route transient error retries (clamped to [0, 5]).
	Sleep      func(context.Context, time.Duration) error
	Registry   *CooldownRegistry
	Now        func() time.Time
}

// CooldownRouter routes Plan calls across primary and fallback planners strictly on transient
// LLM errors (429/502/503/504/529/timeout). It NEVER retries 401/403 auth failures and NEVER
// sits in front of desktop ActionProposer execution.
type CooldownRouter struct {
	routes     []PlannerRoute
	registry   *CooldownRegistry
	maxRetries int
	sleep      func(context.Context, time.Duration) error
}

// NewCooldownRouter constructs a validated CooldownRouter.
func NewCooldownRouter(cfg CooldownRouterConfig) (*CooldownRouter, error) {
	if cfg.Primary.Planner == nil {
		return nil, errors.New("classic cooldown router: primary planner is required")
	}
	routes := make([]PlannerRoute, 0, 1+len(cfg.Fallbacks))
	routes = append(routes, PlannerRoute{
		Key:               normalizePlannerTargetKey(cfg.Primary.Key),
		Planner:           cfg.Primary.Planner,
		Capabilities:      cfg.Primary.Capabilities,
		CapabilitiesKnown: cfg.Primary.CapabilitiesKnown,
	})
	for _, fb := range cfg.Fallbacks {
		if fb.Planner == nil {
			continue
		}
		routes = append(routes, PlannerRoute{
			Key:               normalizePlannerTargetKey(fb.Key),
			Planner:           fb.Planner,
			Capabilities:      fb.Capabilities,
			CapabilitiesKnown: fb.CapabilitiesKnown,
		})
	}
	reg := cfg.Registry
	if reg == nil {
		reg = NewCooldownRegistry(cfg.Cooldown, cfg.Now)
	}
	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	if maxRetries > maxPlannerRetriesCap {
		maxRetries = maxPlannerRetriesCap
	}
	sleepFn := cfg.Sleep
	if sleepFn == nil {
		sleepFn = defaultSleepWithContext
	}
	return &CooldownRouter{
		routes:     routes,
		registry:   reg,
		maxRetries: maxRetries,
		sleep:      sleepFn,
	}, nil
}

func (r *CooldownRouter) Name() string {
	return "cooldown_router:" + r.routes[0].Planner.Name()
}

// Close closes primary and fallback planners that implement Close().
func (r *CooldownRouter) Close() {
	for _, rt := range r.routes {
		if c, ok := rt.Planner.(interface{ Close() }); ok {
			c.Close()
		}
	}
}

// Registry exposes the router's CooldownRegistry for inspection in diagnostics/tests.
func (r *CooldownRouter) Registry() *CooldownRegistry {
	return r.registry
}

func (r *CooldownRouter) hasEligibleFallback(fromIdx int, requirePrefix, needVision, needTools bool) bool {
	for i := fromIdx + 1; i < len(r.routes); i++ {
		rt := r.routes[i]
		if requirePrefix {
			if _, ok := rt.Planner.(PrefixPlanner); !ok {
				continue
			}
		}
		if !routeSupportsRequest(rt, needVision, needTools) {
			continue
		}
		if cooling, _ := r.registry.InCooldown(routeTargetKey(rt)); cooling {
			continue
		}
		return true
	}
	return false
}

func (r *CooldownRouter) Plan(ctx context.Context, req PlanRequest) (PlanDecision, error) {
	var lastErr error
	var minRemaining time.Duration
	tried := 0
	skippedForCap := 0
	needVision := !req.OmitScreenshot && len(selectPlannerImageJPEG(req)) > 0
	needTools := req.RequireTools

	for idx, rt := range r.routes {
		if idx > 0 && !routeSupportsRequest(rt, needVision, needTools) {
			skippedForCap++
			continue
		}
		rtKey := routeTargetKey(rt)
		if cooling, rem := r.registry.InCooldown(rtKey); cooling {
			if minRemaining == 0 || rem < minRemaining {
				minRemaining = rem
			}
			continue
		}
		tried++
		var routeErr error
		var routeRetryAfter time.Duration
		rateLimitRetries := 0
		for attempt := 0; attempt <= r.maxRetries; attempt++ {
			dec, err := rt.Planner.Plan(ctx, req)
			if err == nil {
				r.registry.RecordSuccess(rtKey)
				dec.FallbackUsed = idx > 0
				dec.ActualTarget = rtKey
				dec.ActualModel = resolveRouteModel(rt, rtKey)
				return dec, nil
			}
			// Never retry or fall back when caller context was cancelled or when the error is non-transient (e.g. 401/403).
			if ctx.Err() != nil || !IsTransientPlannerError(err) {
				return PlanDecision{}, err
			}
			routeErr = err
			if ra := extractRetryAfterDuration(err); ra > routeRetryAfter {
				routeRetryAfter = ra
			}
			if isRateLimitError(err) {
				if r.hasEligibleFallback(idx, false, needVision, needTools) || rateLimitRetries >= 1 || attempt >= r.maxRetries {
					break
				}
				rateLimitRetries++
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return PlanDecision{}, serr
				}
				continue
			}
			if attempt < r.maxRetries {
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return PlanDecision{}, serr
				}
			}
		}
		r.registry.RecordFailureWithRetryAfter(rtKey, routeRetryAfter)
		lastErr = routeErr
	}

	if tried == 0 {
		if skippedForCap > 0 && minRemaining == 0 {
			return PlanDecision{}, errors.New("classic cooldown router: no eligible planner route matches request capabilities")
		}
		return PlanDecision{}, fmt.Errorf("classic cooldown router: all planner targets in cooldown (next retry in %s)", minRemaining.Round(time.Millisecond))
	}
	return PlanDecision{}, lastErr
}

// TargetKey returns the primary route's normalized PlannerTargetKey (preferring PrefixPlanner.TargetKey()).
func (r *CooldownRouter) TargetKey() PlannerTargetKey {
	return routeTargetKey(r.routes[0])
}

func routeTargetKey(rt PlannerRoute) PlannerTargetKey {
	if pp, ok := rt.Planner.(PrefixPlanner); ok {
		if k := normalizePlannerTargetKey(pp.TargetKey()); !k.IsZero() {
			return k
		}
	}
	if k := normalizePlannerTargetKey(rt.Key); !k.IsZero() {
		return k
	}
	if rt.Planner != nil {
		return normalizePlannerTargetKey(PlannerTargetKey{Model: rt.Planner.Name()})
	}
	return PlannerTargetKey{}
}

func buildColdStartTurns(turns []PrefixTurn, goalVersion int) []PrefixTurn {
	summary := BuildColdStartSummaryFromTurns(turns)
	if summary == "" {
		return nil
	}
	return []PrefixTurn{
		{
			Role:        PrefixRoleUser,
			Kind:        TurnKindCompactedSummary,
			GoalVersion: goalVersion,
			Text:        summary,
		},
	}
}

func appendAdvisorySummary(base, summary string) string {
	s := strings.TrimSpace(summary)
	if s == "" {
		return base
	}
	b := strings.TrimSpace(base)
	if b == "" {
		return s
	}
	return b + "\n" + s
}

func mergeAttemptMeta(total *PrefixCallMeta, attempt PrefixCallMeta, fallbackTarget PlannerTargetKey) {
	if total == nil {
		return
	}
	total.WireImageBytes += max(attempt.WireImageBytes, 0)
	total.PromptTokens += max(attempt.PromptTokens, 0)
	total.CachedReadTokens += max(attempt.CachedReadTokens, 0)
	total.CacheCreationTokens += max(attempt.CacheCreationTokens, 0)
	total.OutputTokens += max(attempt.OutputTokens, 0)
	if attempt.CacheUsageKnown {
		total.CacheUsageKnown = true
		if attempt.CacheKnownPromptTokens > 0 {
			total.CacheKnownPromptTokens += attempt.CacheKnownPromptTokens
		} else {
			total.CacheKnownPromptTokens += max(attempt.PromptTokens, 0)
		}
	}
	total.ImagesInWire = attempt.ImagesInWire
	if !attempt.Target.IsZero() {
		total.Target = attempt.Target
	} else if !fallbackTarget.IsZero() {
		total.Target = fallbackTarget
	}
}

func clearPlanRequestImages(req *PlanRequest) {
	if req == nil {
		return
	}
	req.OmitScreenshot = true
	req.Observation.EncodedJPEG = nil
	req.InspectJPEG = nil
	req.InspectTransform = nil
	req.RecalledJPEG = nil
	req.RecalledStepSeq = 0
	req.WaitMotionJPEG = nil
}

func estimateActiveWireImageBytes(req PlanRequest) int64 {
	if req.OmitScreenshot {
		return 0
	}
	img := selectPlannerImageJPEG(req)
	if len(img) == 0 {
		return 0
	}
	total := base64EncodedBytes(int64(len(img)))
	if len(req.RecalledJPEG) == 0 && len(req.InspectJPEG) == 0 && len(req.WaitMotionJPEG) > 0 {
		total += base64EncodedBytes(int64(len(req.WaitMotionJPEG)))
	}
	return total
}

func estimatePrefixTurnsBase64Bytes(turns []PrefixTurn) int64 {
	var total int64
	for i := range turns {
		if len(turns[i].ImageJPEG) > 0 {
			total += base64EncodedBytes(int64(len(turns[i].ImageJPEG)))
		}
		if len(turns[i].ExtraImageJPEG) > 0 {
			total += base64EncodedBytes(int64(len(turns[i].ExtraImageJPEG)))
		}
	}
	return total
}

func stripImagesFromTurns(turns []PrefixTurn) []PrefixTurn {
	if len(turns) == 0 {
		return nil
	}
	out := make([]PrefixTurn, len(turns))
	for i, t := range turns {
		cp := clonePrefixTurn(t)
		if len(cp.ImageJPEG) > 0 || len(cp.ExtraImageJPEG) > 0 {
			cp.ImageJPEG = nil
			cp.ImageWidth = 0
			cp.ImageHeight = 0
			cp.ImageBytes = 0
			cp.ExtraImageJPEG = nil
			cp.ExtraImageWidth = 0
			cp.ExtraImageHeight = 0
			cp.ExtraImageBytes = 0
			cp.AnchorImage = false
			if !strings.Contains(cp.Text, strippedImagePlaceholder) {
				if strings.TrimSpace(cp.Text) == "" {
					cp.Text = strippedImagePlaceholder
				} else {
					cp.Text = strings.TrimRight(cp.Text, "\n") + "\n" + strippedImagePlaceholder
				}
			}
		}
		out[i] = cp
	}
	return out
}

// PlanWithPrefix routes shared-prefix multi-turn planning across primary and fallback routes.
// When falling over to a route with a different PlannerTargetKey, it strips incompatible
// protocol-bound history and starts a clean cold prefix with a bounded redacted semantic summary.
// If a fallback route does not implement PrefixPlanner, it degrades seamlessly to single-turn Plan().
func (r *CooldownRouter) PlanWithPrefix(ctx context.Context, req PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
	var lastErr error
	var minRemaining time.Duration
	var totalMeta PrefixCallMeta
	tried := 0
	skippedForCap := 0
	remBytes := req.MaxRemainingImageBytes
	needTools := req.RequireTools

	for idx, rt := range r.routes {
		rtKey := routeTargetKey(rt)
		pp, isPrefix := rt.Planner.(PrefixPlanner)
		reqNeedVision := !req.OmitScreenshot && (len(selectPlannerImageJPEG(req.PlanRequest)) > 0 || (isPrefix && prefixTurnsHaveImages(req.PrefixTurns)))
		if req.MaxRemainingImageBytes != 0 && remBytes < 0 {
			reqNeedVision = false
		}
		if idx > 0 && !routeSupportsRequest(rt, reqNeedVision, needTools) {
			skippedForCap++
			continue
		}
		if cooling, rem := r.registry.InCooldown(rtKey); cooling {
			if minRemaining == 0 || rem < minRemaining {
				minRemaining = rem
			}
			continue
		}
		tried++
		var routeErr error
		var routeRetryAfter time.Duration
		rateLimitRetries := 0

		for attempt := 0; attempt <= r.maxRetries; attempt++ {
			var (
				dec  PlanDecision
				meta PrefixCallMeta
				err  error
			)
			if isPrefix {
				effReq := req
				effReq.MaxRemainingImageBytes = remBytes
				if !req.TargetKey.IsZero() && !req.TargetKey.Equal(rtKey) {
					// Cross-provider / cross-protocol cold-start: never leak incompatible ExtraContent or tool_use blocks.
					effReq.PrefixTurns = buildColdStartTurns(req.PrefixTurns, req.GoalVersion)
					effReq.TargetKey = rtKey
					effReq.PrefixEpoch = req.PrefixEpoch + 1
				} else if effReq.TargetKey.IsZero() {
					effReq.TargetKey = rtKey
				}
				if req.MaxRemainingImageBytes != 0 {
					needed := estimateActiveWireImageBytes(effReq.PlanRequest) + estimatePrefixTurnsBase64Bytes(effReq.PrefixTurns)
					if remBytes < 0 || needed > remBytes {
						clearPlanRequestImages(&effReq.PlanRequest)
						effReq.PrefixTurns = stripImagesFromTurns(effReq.PrefixTurns)
					}
				}
				dec, meta, err = pp.PlanWithPrefix(ctx, effReq)
			} else {
				singleReq := req.PlanRequest
				if req.MaxRemainingImageBytes != 0 {
					needed := estimateActiveWireImageBytes(singleReq)
					if remBytes < 0 || needed > remBytes {
						clearPlanRequestImages(&singleReq)
					}
				}
				if len(req.PrefixTurns) > 0 {
					singleReq.AdvisoryHint = appendAdvisorySummary(singleReq.AdvisoryHint, BuildColdStartSummaryFromTurns(req.PrefixTurns))
				}
				dec, err = rt.Planner.Plan(ctx, singleReq)
				meta = PrefixCallMeta{Target: rtKey}
				if !singleReq.OmitScreenshot {
					if img := selectPlannerImageJPEG(singleReq); len(img) > 0 {
						meta.ImagesInWire = 1
						meta.WireImageBytes = base64EncodedBytes(int64(len(img)))
						if len(singleReq.RecalledJPEG) == 0 && len(singleReq.InspectJPEG) == 0 && len(singleReq.WaitMotionJPEG) > 0 {
							meta.ImagesInWire++
							meta.WireImageBytes += base64EncodedBytes(int64(len(singleReq.WaitMotionJPEG)))
						}
					}
				}
			}
			mergeAttemptMeta(&totalMeta, meta, rtKey)
			if err == nil {
				r.registry.RecordSuccess(rtKey)
				meta.WireImageBytes = totalMeta.WireImageBytes
				meta.PromptTokens = totalMeta.PromptTokens
				meta.CacheKnownPromptTokens = totalMeta.CacheKnownPromptTokens
				meta.CachedReadTokens = totalMeta.CachedReadTokens
				meta.CacheCreationTokens = totalMeta.CacheCreationTokens
				meta.OutputTokens = totalMeta.OutputTokens
				meta.CacheUsageKnown = totalMeta.CacheUsageKnown
				if meta.Target.IsZero() {
					meta.Target = rtKey
				}
				actualTarget := normalizePlannerTargetKey(meta.Target)
				actualModel := resolveRouteModel(rt, actualTarget)
				meta.FallbackUsed = idx > 0
				meta.ActualTarget = actualTarget
				meta.ActualModel = actualModel
				dec.FallbackUsed = idx > 0
				dec.ActualTarget = actualTarget
				dec.ActualModel = actualModel
				return dec, meta, nil
			}
			if req.MaxRemainingImageBytes != 0 && meta.WireImageBytes > 0 {
				if remBytes > 0 {
					remBytes -= meta.WireImageBytes
					if remBytes <= 0 {
						remBytes = -1
					}
				} else {
					remBytes = -1
				}
			}
			if ctx.Err() != nil || !IsTransientPlannerError(err) {
				return PlanDecision{}, totalMeta, err
			}
			routeErr = err
			if ra := extractRetryAfterDuration(err); ra > routeRetryAfter {
				routeRetryAfter = ra
			}
			if isRateLimitError(err) {
				fbNeedVision := !req.OmitScreenshot && (len(selectPlannerImageJPEG(req.PlanRequest)) > 0 || prefixTurnsHaveImages(req.PrefixTurns))
				if req.MaxRemainingImageBytes != 0 && remBytes < 0 {
					fbNeedVision = false
				}
				if r.hasEligibleFallback(idx, false, fbNeedVision, needTools) || rateLimitRetries >= 1 || attempt >= r.maxRetries {
					break
				}
				rateLimitRetries++
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return PlanDecision{}, totalMeta, serr
				}
				continue
			}
			if attempt < r.maxRetries {
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return PlanDecision{}, totalMeta, serr
				}
			}
		}
		r.registry.RecordFailureWithRetryAfter(rtKey, routeRetryAfter)
		lastErr = routeErr
	}

	if tried == 0 {
		if skippedForCap > 0 && minRemaining == 0 {
			return PlanDecision{}, totalMeta, errors.New("classic cooldown router: no eligible planner route matches request capabilities")
		}
		return PlanDecision{}, totalMeta, fmt.Errorf("classic cooldown router: all planner targets in cooldown (next retry in %s)", minRemaining.Round(time.Millisecond))
	}
	return PlanDecision{}, totalMeta, lastErr
}

// ReflectWithPrefix routes read-only same-prefix reflection across PrefixPlanner routes.
// ErrReflectTimeout MUST NEVER trigger RecordFailure or cool down a healthy primary planner.
func (r *CooldownRouter) ReflectWithPrefix(ctx context.Context, req PrefixReflectRequest) (ReflectDecision, PrefixCallMeta, error) {
	var lastErr error
	var minRemaining time.Duration
	var totalMeta PrefixCallMeta
	tried := 0
	supported := 0
	skippedForCap := 0
	needVision := !req.OmitScreenshot && (len(selectPlannerImageJPEG(PlanRequest{Observation: req.Observation, OmitScreenshot: req.OmitScreenshot})) > 0 || prefixTurnsHaveImages(req.PrefixTurns))
	needTools := req.RequireTools

	for idx, rt := range r.routes {
		pp, isPrefix := rt.Planner.(PrefixPlanner)
		if !isPrefix {
			continue
		}
		supported++
		if idx > 0 && !routeSupportsRequest(rt, needVision, needTools) {
			skippedForCap++
			continue
		}
		rtKey := routeTargetKey(rt)
		if cooling, rem := r.registry.InCooldown(rtKey); cooling {
			if minRemaining == 0 || rem < minRemaining {
				minRemaining = rem
			}
			continue
		}
		tried++
		effReq := req
		if !req.TargetKey.IsZero() && !req.TargetKey.Equal(rtKey) {
			effReq.PrefixTurns = buildColdStartTurns(req.PrefixTurns, req.GoalVersion)
			effReq.TargetKey = rtKey
			effReq.PrefixEpoch = req.PrefixEpoch + 1
		} else if effReq.TargetKey.IsZero() {
			effReq.TargetKey = rtKey
		}

		var routeErr error
		var routeRetryAfter time.Duration
		rateLimitRetries := 0
		for attempt := 0; attempt <= r.maxRetries; attempt++ {
			dec, meta, err := pp.ReflectWithPrefix(ctx, effReq)
			mergeAttemptMeta(&totalMeta, meta, rtKey)
			if err == nil {
				r.registry.RecordSuccess(rtKey)
				meta.WireImageBytes = totalMeta.WireImageBytes
				meta.PromptTokens = totalMeta.PromptTokens
				meta.CacheKnownPromptTokens = totalMeta.CacheKnownPromptTokens
				meta.CachedReadTokens = totalMeta.CachedReadTokens
				meta.CacheCreationTokens = totalMeta.CacheCreationTokens
				meta.OutputTokens = totalMeta.OutputTokens
				meta.CacheUsageKnown = totalMeta.CacheUsageKnown
				if meta.Target.IsZero() {
					meta.Target = rtKey
				}
				actualTarget := normalizePlannerTargetKey(meta.Target)
				meta.FallbackUsed = idx > 0
				meta.ActualTarget = actualTarget
				meta.ActualModel = resolveRouteModel(rt, actualTarget)
				return dec, meta, nil
			}
			// Reflector timeout MUST NEVER mark a healthy primary route as failed/cooling down.
			if errors.Is(err, ErrReflectTimeout) {
				return ReflectDecision{}, totalMeta, err
			}
			if ctx.Err() != nil || !IsTransientPlannerError(err) {
				return ReflectDecision{}, totalMeta, err
			}
			routeErr = err
			if ra := extractRetryAfterDuration(err); ra > routeRetryAfter {
				routeRetryAfter = ra
			}
			if isRateLimitError(err) {
				if r.hasEligibleFallback(idx, true, needVision, needTools) || rateLimitRetries >= 1 || attempt >= r.maxRetries {
					break
				}
				rateLimitRetries++
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return ReflectDecision{}, totalMeta, serr
				}
				continue
			}
			if attempt < r.maxRetries {
				delay := computeRetryBackoff(attempt, err)
				if serr := r.sleep(ctx, delay); serr != nil {
					return ReflectDecision{}, totalMeta, serr
				}
			}
		}
		r.registry.RecordFailureWithRetryAfter(rtKey, routeRetryAfter)
		lastErr = routeErr
	}

	if supported == 0 {
		return ReflectDecision{}, totalMeta, errors.New("classic cooldown router: no planner route supports PrefixPlanner reflection")
	}
	if tried == 0 {
		if skippedForCap > 0 && minRemaining == 0 {
			return ReflectDecision{}, totalMeta, errors.New("classic cooldown router: no eligible reflector route matches request capabilities")
		}
		return ReflectDecision{}, totalMeta, fmt.Errorf("classic cooldown router: all reflector targets in cooldown (next retry in %s)", minRemaining.Round(time.Millisecond))
	}
	return ReflectDecision{}, totalMeta, lastErr
}
