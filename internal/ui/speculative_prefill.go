package ui

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/media/speech"
	"github.com/web-casa/divemakeup/internal/platform/observe"
)

const (
	// SpeculativeObsTTL caps the lifetime of Tier-1 cached background observation+AX snapshots.
	SpeculativeObsTTL = 2500 * time.Millisecond
	// SpeculativeModelTTL caps the lifetime of Tier-2 cached speculative model replies.
	SpeculativeModelTTL = 3500 * time.Millisecond
	// SpeculativeMinOverlap requires at least 80% normalized rune-prefix overlap for reuse.
	SpeculativeMinOverlap = 0.80
	// SpeculativeMinThrottle enforces a minimum spacing between partial-triggered obs captures.
	SpeculativeMinThrottle = 900 * time.Millisecond
	// SpeculativeMinCJKRunes is the minimum CJK character count before triggering Tier-1 prefill.
	SpeculativeMinCJKRunes = 6
	// SpeculativeMinLatinWords is the minimum word count before triggering Tier-1 prefill.
	SpeculativeMinLatinWords = 3
)

type speculativeObsEntry struct {
	obs        domain.ObservationSnapshot
	elements   []observe.UIElement
	capturedAt time.Time
	windowID   string
	displayRev uint64
	sensitive  bool
}

// SpeculativeObsCache is a thread-safe single-slot Tier-1 (zero-billing) cache for background
// observation snapshots and read-only AX elements gathered while the user is still speaking.
type SpeculativeObsCache struct {
	mu          sync.Mutex
	entry       *speculativeObsEntry
	lastTrigger time.Time
}

// ShouldTriggerPartial reports whether partial transcript text meets the minimum length
// threshold (>= 6 CJK runes or >= 3 word tokens) and throttle interval (>= 900ms).
func (c *SpeculativeObsCache) ShouldTriggerPartial(partial string, now time.Time) bool {
	if c == nil {
		return false
	}
	trimmed := strings.TrimSpace(partial)
	if trimmed == "" {
		return false
	}

	cjkRunes := 0
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjkRunes++
		}
	}
	wordCount := 0
	for _, tok := range strings.Fields(trimmed) {
		for _, r := range tok {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				wordCount++
				break
			}
		}
	}
	if cjkRunes < SpeculativeMinCJKRunes && wordCount < SpeculativeMinLatinWords {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastTrigger.IsZero() && now.Sub(c.lastTrigger) < SpeculativeMinThrottle {
		return false
	}
	c.lastTrigger = now
	return true
}

// Store deep-copies and caches a clean observation snapshot + AX element list. Refuses to store
// self-polluted, sensitive, secure-input, or lockscreen snapshots (fail-closed privacy).
func (c *SpeculativeObsCache) Store(obs domain.ObservationSnapshot, els []observe.UIElement, now time.Time) bool {
	if c == nil {
		return false
	}
	if obs.SelfPolluted ||
		len(obs.SensitiveRects) > 0 ||
		obs.ActiveWindow.SensitiveApp ||
		obs.ActiveWindow.IsSecureInput ||
		domain.IsOSLockscreenWindow(obs.ActiveWindow) {
		return false
	}
	for _, el := range els {
		if el.Sensitive {
			return false
		}
	}

	clonedObs := cloneObservationSnapshot(obs)
	clonedEls := cloneUIElements(els)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry = &speculativeObsEntry{
		obs:        clonedObs,
		elements:   clonedEls,
		capturedAt: now,
		windowID:   clonedObs.ActiveWindow.WindowID,
		displayRev: clonedObs.DisplayRevision,
		sensitive:  false,
	}
	return true
}

// ConsumeFresh returns and clears the cached observation iff it is unexpired, clean, and matches
// expectedWindowID (when non-empty) and expectedDispRev (when > 0). Single-use freshness.
func (c *SpeculativeObsCache) ConsumeFresh(now time.Time, maxAge time.Duration, expectedWindowID string, expectedDispRev uint64) (domain.ObservationSnapshot, []observe.UIElement, bool) {
	if c == nil {
		return domain.ObservationSnapshot{}, nil, false
	}
	if maxAge <= 0 {
		maxAge = SpeculativeObsTTL
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil {
		return domain.ObservationSnapshot{}, nil, false
	}
	e := c.entry
	c.entry = nil

	if e.sensitive {
		return domain.ObservationSnapshot{}, nil, false
	}
	age := now.Sub(e.capturedAt)
	if age < 0 || age > maxAge {
		return domain.ObservationSnapshot{}, nil, false
	}
	if expectedWindowID != "" && e.windowID != expectedWindowID {
		return domain.ObservationSnapshot{}, nil, false
	}
	if expectedDispRev > 0 && e.displayRev != expectedDispRev {
		return domain.ObservationSnapshot{}, nil, false
	}
	return e.obs, e.elements, true
}

// Invalidate immediately clears any cached observation (call on focus change, display revision
// bump, privacy pause, or Emergency Stop).
func (c *SpeculativeObsCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entry = nil
	c.mu.Unlock()
}

func cloneObservationSnapshot(obs domain.ObservationSnapshot) domain.ObservationSnapshot {
	out := obs
	out.EncodedJPEG = bytes.Clone(obs.EncodedJPEG)
	out.SensitiveRects = slices.Clone(obs.SensitiveRects)
	if obs.FocusTargetWindow != nil {
		w := *obs.FocusTargetWindow
		out.FocusTargetWindow = &w
	}
	if obs.TopModalWindow != nil {
		w := *obs.TopModalWindow
		out.TopModalWindow = &w
	}
	return out
}

func cloneUIElements(els []observe.UIElement) []observe.UIElement {
	if len(els) == 0 {
		return nil
	}
	out := make([]observe.UIElement, len(els))
	for i, el := range els {
		cp := el
		if el.Checked != nil {
			v := *el.Checked
			cp.Checked = &v
		}
		out[i] = cp
	}
	return out
}

// ShouldAllowModelPrefill reports whether Tier-2 speculative model pre-requests are permitted
// for providerActive. Free local sandbox (ProviderMock) is allowed automatically; metered cloud
// providers and unverified custom endpoints require explicit cloudOptIn (default false).
// Callers with the full config should prefer ShouldAllowModelPrefillForConfig so loopback local
// backends (embedded llama-server, Ollama, LM Studio, Lemonade, oMLX) are also enabled.
func ShouldAllowModelPrefill(providerActive config.ProviderID, cloudOptIn bool) bool {
	if providerActive == config.ProviderMock {
		return true
	}
	return cloudOptIn
}

// ShouldAllowModelPrefillForConfig reports whether Tier-2 speculative model pre-requests are
// permitted for cfg, allowing loopback local inference backends automatically and gating metered
// cloud endpoints behind cfg.UI.SpeculativeModelPrefill.
func ShouldAllowModelPrefillForConfig(cfg config.Config) bool {
	if cfg.Provider.Active == config.ProviderMock {
		return true
	}
	if cfg.Provider.Active == config.ProviderCustom && config.IsLoopbackEndpoint(cfg.Provider.CustomBaseURL) {
		return true
	}
	return cfg.UI.SpeculativeModelPrefill
}

// RunePrefixOverlap returns the normalized rune-prefix overlap ratio in [0.0, 1.0]:
// commonPrefixRunes / max(len(partialRunes), len(finalRunes)). Returns 0.0 if either string
// is empty after normalization.
func RunePrefixOverlap(partial, final string) float64 {
	pr := normalizeSpeculativeRunes(partial)
	fr := normalizeSpeculativeRunes(final)
	if len(pr) == 0 || len(fr) == 0 {
		return 0.0
	}
	limit := len(pr)
	if len(fr) < limit {
		limit = len(fr)
	}
	common := 0
	for common < limit && pr[common] == fr[common] {
		common++
	}
	denom := len(pr)
	if len(fr) > denom {
		denom = len(fr)
	}
	return float64(common) / float64(denom)
}

func normalizeSpeculativeRunes(s string) []rune {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return nil
	}
	var out []rune
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if len(out) > 0 && !prevSpace {
				out = append(out, ' ')
				prevSpace = true
			}
			continue
		}
		out = append(out, r)
		prevSpace = false
	}
	for len(out) > 0 {
		last := out[len(out)-1]
		if unicode.IsSpace(last) || isSpeculativeTrailingPunct(last) {
			out = out[:len(out)-1]
			continue
		}
		break
	}
	return out
}

func isSpeculativeTrailingPunct(r rune) bool {
	switch r {
	case '.', ',', '!', '?', ';', ':',
		'。', '，', '！', '？', '；', '：', '、':
		return true
	default:
		return false
	}
}

// ShouldReuseSpeculativeReply decides whether a Tier-2 speculative model reply produced for
// partial may be safely reused for final. Enforces TTL, non-empty matching WindowID, matching
// DisplayRevision, >= 80% normalized prefix overlap, and absence of revision/stop cues.
func ShouldReuseSpeculativeReply(
	partial, final string,
	partialWinID, finalWinID string,
	partialDispRev, finalDispRev uint64,
	capturedAt, now time.Time,
) bool {
	age := now.Sub(capturedAt)
	if age < 0 || age > SpeculativeModelTTL {
		return false
	}
	pWin := strings.TrimSpace(partialWinID)
	fWin := strings.TrimSpace(finalWinID)
	if pWin == "" || fWin == "" || pWin != fWin {
		return false
	}
	if partialDispRev != finalDispRev {
		return false
	}
	if RunePrefixOverlap(partial, final) < SpeculativeMinOverlap {
		return false
	}
	if speech.ContainsRevisionCue(final) {
		return false
	}
	if speech.AnalyzeVoiceUtteranceStreaming(final, false).IsStandaloneStop {
		return false
	}
	// Also inspect the trailing suffix beyond the shared prefix so appended self-corrections
	// without leading whitespace never slip through.
	pr := normalizeSpeculativeRunes(partial)
	fr := normalizeSpeculativeRunes(final)
	limit := len(pr)
	if len(fr) < limit {
		limit = len(fr)
	}
	common := 0
	for common < limit && pr[common] == fr[common] {
		common++
	}
	if common < len(fr) {
		suffix := string(fr[common:])
		if speech.ContainsRevisionCue(suffix) {
			return false
		}
	}
	return true
}

type speculativeModelEntry struct {
	partial     string
	winID       string
	dispRev     uint64
	gen         uint64
	startedAt   time.Time
	completedAt time.Time
	answer      string
	ready       bool
}

// SpeculativeModelCache manages a single-slot Tier-2 speculative model request lifecycle with
// monotonic generation fencing and immediate cancellation on superseding partials or Emergency Stop.
type SpeculativeModelCache struct {
	mu     sync.Mutex
	entry  *speculativeModelEntry
	cancel context.CancelFunc
	gen    uint64
}

// Begin cancels any prior in-flight speculative request, registers a new generation slot for
// partial, and returns its derived cancellable context and monotonic generation ID.
func (c *SpeculativeModelCache) Begin(parent context.Context, partial, winID string, dispRev uint64, now time.Time) (context.Context, uint64) {
	if c == nil {
		return context.Background(), 0
	}
	if parent == nil {
		parent = context.Background()
	}

	ctx, cancel := context.WithCancel(parent)

	c.mu.Lock()
	prevCancel := c.cancel
	c.gen++
	myGen := c.gen
	c.cancel = cancel
	c.entry = &speculativeModelEntry{
		partial:   partial,
		winID:     strings.TrimSpace(winID),
		dispRev:   dispRev,
		gen:       myGen,
		startedAt: now,
	}
	c.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	return ctx, myGen
}

// Store commits a speculative model answer iff gen is still the active generation and answer is
// non-empty. Returns false if discarded as stale or empty.
func (c *SpeculativeModelCache) Store(gen uint64, answer string, completedAt time.Time) bool {
	if c == nil || gen == 0 || strings.TrimSpace(answer) == "" {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen || c.entry == nil || c.entry.gen != gen {
		return false
	}
	c.entry.answer = answer
	c.entry.completedAt = completedAt
	c.entry.ready = true
	c.cancel = nil
	return true
}

// ConsumeIfReusable returns and clears the cached reply iff it is complete and satisfies
// ShouldReuseSpeculativeReply against the final utterance and current window/display context.
func (c *SpeculativeModelCache) ConsumeIfReusable(final, winID string, dispRev uint64, now time.Time) (string, bool) {
	if c == nil {
		return "", false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil || !c.entry.ready {
		return "", false
	}
	e := c.entry
	c.entry = nil

	if !ShouldReuseSpeculativeReply(e.partial, final, e.winID, winID, e.dispRev, dispRev, e.completedAt, now) {
		return "", false
	}
	return e.answer, true
}

// IsCurrent reports whether gen matches the latest uncancelled speculative generation.
func (c *SpeculativeModelCache) IsCurrent(gen uint64) bool {
	if c == nil || gen == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen == gen
}

// Cancel immediately aborts any in-flight speculative request and clears cached state
// (call on Emergency Stop, privacy pause, or window focus switch).
func (c *SpeculativeModelCache) Cancel() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	cancel := c.cancel
	c.cancel = nil
	c.entry = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
