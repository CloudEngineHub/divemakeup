package telemetry

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// Fixed, zero-PII action-pipeline stage latency keys.
// Arbitrary strings are rejected by ActionStageRecorder so window titles, URLs,
// prompts, coordinates, or secrets can never be stored as metric keys.
const (
	StageObserve      = "observe_ms"
	StageModelRTT     = "model_rtt_ms"
	StageGrounding    = "grounding_ms"
	StageApprovalWait = "approval_wait_ms"
	StageActExec      = "act_exec_ms"
	StagePostVerify   = "post_verify_ms"
)

const defaultActionStageCapacity = 128

// ActionStages lists all 6 canonical action-stage latency keys in execution order.
var ActionStages = []string{
	StageObserve,
	StageModelRTT,
	StageGrounding,
	StageApprovalWait,
	StageActExec,
	StagePostVerify,
}

func stageIndex(stage string) (int, bool) {
	switch stage {
	case StageObserve:
		return 0, true
	case StageModelRTT:
		return 1, true
	case StageGrounding:
		return 2, true
	case StageApprovalWait:
		return 3, true
	case StageActExec:
		return 4, true
	case StagePostVerify:
		return 5, true
	default:
		return -1, false
	}
}

// StageMetricSummary holds strictly numeric, zero-PII latency statistics for a single stage.
// Count tracks total accepted samples since creation/Reset; P50/P95/Max reflect the bounded
// sliding window of the most recent recorded samples.
type StageMetricSummary struct {
	Count  int64   `json:"count"`
	LastMs float64 `json:"last_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	MaxMs  float64 `json:"max_ms"`
}

// ActionStageStats is an immutable, zero-PII snapshot of all 6 per-stage latency summaries.
type ActionStageStats struct {
	ObserveMs       StageMetricSummary `json:"observe_ms"`
	ModelRTTMs      StageMetricSummary `json:"model_rtt_ms"`
	GroundingMs     StageMetricSummary `json:"grounding_ms"`
	ApprovalWaitMs  StageMetricSummary `json:"approval_wait_ms"`
	ActExecMs       StageMetricSummary `json:"act_exec_ms"`
	PostVerifyMs    StageMetricSummary `json:"post_verify_ms"`
	UpdatedAtUnixMs int64              `json:"updated_at_unix_ms"`
}

// HasSamples reports whether at least one stage has recorded a sample.
func (s ActionStageStats) HasSamples() bool {
	return s.ObserveMs.Count > 0 ||
		s.ModelRTTMs.Count > 0 ||
		s.GroundingMs.Count > 0 ||
		s.ApprovalWaitMs.Count > 0 ||
		s.ActExecMs.Count > 0 ||
		s.PostVerifyMs.Count > 0
}

// Stage returns the summary for one of the 6 canonical stage constants.
func (s ActionStageStats) Stage(stage string) (StageMetricSummary, bool) {
	switch stage {
	case StageObserve:
		return s.ObserveMs, true
	case StageModelRTT:
		return s.ModelRTTMs, true
	case StageGrounding:
		return s.GroundingMs, true
	case StageApprovalWait:
		return s.ApprovalWaitMs, true
	case StageActExec:
		return s.ActExecMs, true
	case StagePostVerify:
		return s.PostVerifyMs, true
	default:
		return StageMetricSummary{}, false
	}
}

// ValidateActionStageStats checks that all stage counts and millisecond metrics are finite
// and non-negative.
func ValidateActionStageStats(s ActionStageStats) error {
	if s.UpdatedAtUnixMs < 0 {
		return errors.New("action_stage_stats.updated_at_unix_ms must be non-negative")
	}
	for _, stage := range ActionStages {
		m, _ := s.Stage(stage)
		if m.Count < 0 {
			return fmt.Errorf("action_stage_stats.%s.count must be non-negative", stage)
		}
		for name, val := range map[string]float64{
			"last_ms": m.LastMs,
			"p50_ms":  m.P50Ms,
			"p95_ms":  m.P95Ms,
			"max_ms":  m.MaxMs,
		} {
			if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
				return fmt.Errorf("action_stage_stats.%s.%s must be finite and non-negative", stage, name)
			}
		}
	}
	return nil
}

type stageRing struct {
	buf    []float64
	cap    int
	head   int
	count  int64
	lastMs float64
}

func (r *stageRing) push(ms float64) {
	if r.cap <= 0 {
		r.cap = defaultActionStageCapacity
	}
	if len(r.buf) < r.cap {
		r.buf = append(r.buf, ms)
	} else {
		r.buf[r.head] = ms
		r.head = (r.head + 1) % r.cap
	}
	r.count++
	r.lastMs = ms
}

func (r *stageRing) reset() {
	r.buf = nil
	r.head = 0
	r.count = 0
	r.lastMs = 0
}

func (r *stageRing) summary() StageMetricSummary {
	if len(r.buf) == 0 {
		return StageMetricSummary{}
	}
	cp := make([]float64, len(r.buf))
	copy(cp, r.buf)
	slices.Sort(cp)
	return StageMetricSummary{
		Count:  r.count,
		LastMs: r.lastMs,
		P50Ms:  percentileSorted(cp, 0.50),
		P95Ms:  percentileSorted(cp, 0.95),
		MaxMs:  cp[len(cp)-1],
	}
}

// ActionStageRecorder records bounded sliding-window latency samples across the 6 fixed
// action-pipeline stages. It is safe for concurrent use and stores zero PII.
type ActionStageRecorder struct {
	mu              sync.RWMutex
	capacity        int
	rings           [6]stageRing
	updatedAtUnixMs int64
}

// NewActionStageRecorder creates a thread-safe recorder retaining up to capacity samples per stage.
// If capacity <= 0, it defaults to 128 samples per stage.
func NewActionStageRecorder(capacity int) *ActionStageRecorder {
	if capacity <= 0 {
		capacity = defaultActionStageCapacity
	}
	rec := &ActionStageRecorder{capacity: capacity}
	for i := range rec.rings {
		rec.rings[i].cap = capacity
	}
	return rec
}

var defaultActionStageRecorder = NewActionStageRecorder(defaultActionStageCapacity)

// DefaultActionStageRecorder returns the process-wide shared zero-PII latency recorder.
func DefaultActionStageRecorder() *ActionStageRecorder {
	return defaultActionStageRecorder
}

// Record adds a duration sample for one of the 6 canonical stages.
// Negative durations and unknown stage names are ignored safely.
func (r *ActionStageRecorder) Record(stage string, d time.Duration) {
	if r == nil || d < 0 {
		return
	}
	idx, ok := stageIndex(stage)
	if !ok {
		return
	}
	ms := float64(d) / float64(time.Millisecond)
	r.recordMs(idx, ms)
}

func (r *ActionStageRecorder) recordMs(idx int, ms float64) {
	if r == nil || idx < 0 || idx >= len(r.rings) {
		return
	}
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return
	}
	if rounded := math.Round(ms*1000) / 1000; !math.IsNaN(rounded) && !math.IsInf(rounded, 0) {
		ms = rounded
	}
	nowMs := time.Now().UTC().UnixMilli()
	r.mu.Lock()
	r.rings[idx].push(ms)
	r.updatedAtUnixMs = nowMs
	r.mu.Unlock()
}

// Snapshot computes an immutable summary across all 6 stages.
func (r *ActionStageRecorder) Snapshot() ActionStageStats {
	if r == nil {
		return ActionStageStats{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return ActionStageStats{
		ObserveMs:       r.rings[0].summary(),
		ModelRTTMs:      r.rings[1].summary(),
		GroundingMs:     r.rings[2].summary(),
		ApprovalWaitMs:  r.rings[3].summary(),
		ActExecMs:       r.rings[4].summary(),
		PostVerifyMs:    r.rings[5].summary(),
		UpdatedAtUnixMs: r.updatedAtUnixMs,
	}
}

// Reset clears all recorded samples and resets UpdatedAtUnixMs to 0.
func (r *ActionStageRecorder) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	for i := range r.rings {
		r.rings[i].reset()
	}
	r.updatedAtUnixMs = 0
	r.mu.Unlock()
}

// StageLatencyLabels supplies display labels for formatting non-PII latency summaries.
type StageLatencyLabels struct {
	Observe      string
	ModelRTT     string
	Grounding    string
	ApprovalWait string
	ActExec      string
	PostVerify   string
}

// DefaultStageLatencyLabels returns compact canonical English technical labels.
func DefaultStageLatencyLabels() StageLatencyLabels {
	return StageLatencyLabels{
		Observe:      "Observe",
		ModelRTT:     "Model RTT",
		Grounding:    "Grounding",
		ApprovalWait: "Approval Wait",
		ActExec:      "Action Exec",
		PostVerify:   "Post-Verify",
	}
}

func (l StageLatencyLabels) labelFor(stage string) string {
	def := DefaultStageLatencyLabels()
	pick := func(v, fallback string) string {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return fallback
	}
	switch stage {
	case StageObserve:
		return pick(l.Observe, def.Observe)
	case StageModelRTT:
		return pick(l.ModelRTT, def.ModelRTT)
	case StageGrounding:
		return pick(l.Grounding, def.Grounding)
	case StageApprovalWait:
		return pick(l.ApprovalWait, def.ApprovalWait)
	case StageActExec:
		return pick(l.ActExec, def.ActExec)
	case StagePostVerify:
		return pick(l.PostVerify, def.PostVerify)
	default:
		return stage
	}
}

// FormatStageStatsLines returns one compact, zero-PII diagnostic line per stage with samples.
func FormatStageStatsLines(stats ActionStageStats, labels StageLatencyLabels) []string {
	lines := make([]string, 0, len(ActionStages))
	for _, stage := range ActionStages {
		m, ok := stats.Stage(stage)
		if !ok || m.Count <= 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf(
			"%s: p50=%.1fms p95=%.1fms max=%.1fms (n=%d)",
			labels.labelFor(stage),
			m.P50Ms,
			m.P95Ms,
			m.MaxMs,
			m.Count,
		))
	}
	return lines
}

// FormatStageStatsCompact formats all sampled stages into a single non-PII diagnostic line.
// Returns an empty string when no samples have been recorded.
func FormatStageStatsCompact(stats ActionStageStats, labels StageLatencyLabels) string {
	lines := FormatStageStatsLines(stats, labels)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, " | ")
}
