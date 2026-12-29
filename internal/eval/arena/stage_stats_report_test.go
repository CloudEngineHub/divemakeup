package arena

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/telemetry"
)

func TestActionStageArenaReportJSONAndValidation(t *testing.T) {
	rec := telemetry.DefaultActionStageRecorder()
	rec.Reset()
	defer rec.Reset()

	// Empty recorder keeps action_stage_stats omitted for compact backward-compatible JSON.
	emptyRep, err := Aggregate(nil, nil, RunMetadata{Model: "test-model"})
	if err != nil {
		t.Fatalf("Aggregate empty: %v", err)
	}
	if emptyRep.ActionStageStats != nil {
		t.Fatalf("expected nil ActionStageStats when recorder has no samples, got %+v", emptyRep.ActionStageStats)
	}
	emptyJSON, err := json.Marshal(emptyRep)
	if err != nil {
		t.Fatalf("marshal empty report: %v", err)
	}
	if strings.Contains(string(emptyJSON), `"action_stage_stats"`) {
		t.Fatalf("expected action_stage_stats omitted when empty, got: %s", string(emptyJSON))
	}

	// Populated recorder is included in JSON, validated, and rendered in Markdown.
	rec.Record(telemetry.StageObserve, 6*time.Millisecond)
	rec.Record(telemetry.StageGrounding, 11*time.Millisecond)
	rec.Record(telemetry.StagePostVerify, 22*time.Millisecond)

	rep, err := Aggregate(nil, nil, RunMetadata{Model: "test-model"})
	if err != nil {
		t.Fatalf("Aggregate populated: %v", err)
	}
	if rep.ActionStageStats == nil || !rep.ActionStageStats.HasSamples() {
		t.Fatalf("expected populated ActionStageStats, got %+v", rep.ActionStageStats)
	}
	if err := ValidateReport(rep); err != nil {
		t.Fatalf("ValidateReport failed on valid ActionStageStats: %v", err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal populated report: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal populated report JSON: %v", err)
	}
	if _, ok := parsed["action_stage_stats"]; !ok {
		t.Fatalf("AggregatedReport JSON missing action_stage_stats: %s", string(raw))
	}
	md := RenderReportMarkdown(rep)
	if !strings.Contains(md, "## Action Stage Latency") || !strings.Contains(md, "`post_verify_ms`") {
		t.Fatalf("expected Action Stage Latency section in Markdown:\n%s", md)
	}

	// ValidateReport rejects invalid ActionStageStats.
	bad := *rep.ActionStageStats
	bad.PostVerifyMs.P95Ms = math.NaN()
	rep.ActionStageStats = &bad
	if err := ValidateReport(rep); err == nil {
		t.Fatal("expected ValidateReport to reject NaN action_stage_stats")
	}
}

func TestOfflineAggregateUsesPerTaskActionStageStatsAndIgnoresGlobal(t *testing.T) {
	rec := telemetry.DefaultActionStageRecorder()
	rec.Reset()
	defer rec.Reset()

	// Populate global recorder with unrelated samples that must NOT leak into offline aggregates.
	rec.Record(telemetry.StagePostVerify, 999*time.Millisecond)
	rec.Record(telemetry.StageObserve, 888*time.Millisecond)

	// (a) Offline exports with no telemetry -> ActionStageStats remains nil.
	exports := []*ParsedExport{
		{ID: "courier", Code: "D1", Category: CategoryD, HasScore: true, Score: 800, Pass: true, Date: "2026-12-29T01:00:00Z"},
	}
	repExportsOnly, err := Aggregate(exports, nil, RunMetadata{Model: "offline"})
	if err != nil {
		t.Fatalf("Aggregate exports-only: %v", err)
	}
	if repExportsOnly.ActionStageStats != nil {
		t.Fatalf("expected nil ActionStageStats for offline exports without stage stats, got %+v", repExportsOnly.ActionStageStats)
	}

	// (b) Offline telemetry without ActionStageStats -> ActionStageStats remains nil.
	telNoStages := map[string]*TaskTelemetry{
		"courier": {TaskID: "courier", CacheUsageKnown: true, StepsRun: 4},
	}
	repNoStages, err := Aggregate(exports, telNoStages, RunMetadata{Model: "offline"})
	if err != nil {
		t.Fatalf("Aggregate telemetry without stage stats: %v", err)
	}
	if repNoStages.ActionStageStats != nil {
		t.Fatalf("expected nil ActionStageStats for offline telemetry without stage stats, got %+v", repNoStages.ActionStageStats)
	}

	// (c) Per-task ActionStageStats merge accurately across tasks without leaking global PostVerifyMs.
	telWithStages := map[string]*TaskTelemetry{
		"courier": {
			TaskID: "courier",
			ActionStageStats: &telemetry.ActionStageStats{
				ObserveMs: telemetry.StageMetricSummary{
					Count: 2, LastMs: 12, P50Ms: 10, P95Ms: 20, MaxMs: 25,
				},
				ModelRTTMs: telemetry.StageMetricSummary{
					Count: 1, LastMs: 100, P50Ms: 100, P95Ms: 100, MaxMs: 100,
				},
				UpdatedAtUnixMs: 1000,
			},
		},
		"desk": {
			TaskID: "desk",
			ActionStageStats: &telemetry.ActionStageStats{
				ObserveMs: telemetry.StageMetricSummary{
					Count: 3, LastMs: 30, P50Ms: 20, P95Ms: 40, MaxMs: 50,
				},
				GroundingMs: telemetry.StageMetricSummary{
					Count: 4, LastMs: 15, P50Ms: 14, P95Ms: 19, MaxMs: 22,
				},
				UpdatedAtUnixMs: 2000,
			},
		},
	}
	repMerged, err := Aggregate(exports, telWithStages, RunMetadata{Model: "offline"})
	if err != nil {
		t.Fatalf("Aggregate with per-task stage stats: %v", err)
	}
	if repMerged.ActionStageStats == nil {
		t.Fatal("expected merged ActionStageStats, got nil")
	}
	got := repMerged.ActionStageStats
	// Observe: count=2+3=5, p50=(2*10+3*20)/5=16, p95=(2*20+3*40)/5=32, max=50, last=30 (ts=2000 > 1000).
	if got.ObserveMs.Count != 5 || got.ObserveMs.P50Ms != 16 || got.ObserveMs.P95Ms != 32 || got.ObserveMs.MaxMs != 50 || got.ObserveMs.LastMs != 30 {
		t.Fatalf("unexpected merged ObserveMs: %+v", got.ObserveMs)
	}
	if got.ModelRTTMs.Count != 1 || got.ModelRTTMs.LastMs != 100 {
		t.Fatalf("unexpected merged ModelRTTMs: %+v", got.ModelRTTMs)
	}
	if got.GroundingMs.Count != 4 || got.GroundingMs.LastMs != 15 {
		t.Fatalf("unexpected merged GroundingMs: %+v", got.GroundingMs)
	}
	if got.PostVerifyMs.Count != 0 {
		t.Fatalf("global PostVerifyMs leaked into offline report: %+v", got.PostVerifyMs)
	}
	if got.UpdatedAtUnixMs != 2000 {
		t.Fatalf("expected UpdatedAtUnixMs=2000, got %d", got.UpdatedAtUnixMs)
	}
	if err := ValidateReport(repMerged); err != nil {
		t.Fatalf("ValidateReport failed on merged stage stats: %v", err)
	}

	// (d) MergeTaskTelemetry preserves and merges ActionStageStats for repeated task records.
	mergedTel, err := MergeTaskTelemetry([]*TaskTelemetry{
		{
			TaskID: "courier",
			ActionStageStats: &telemetry.ActionStageStats{
				ObserveMs:       telemetry.StageMetricSummary{Count: 1, LastMs: 8, P50Ms: 8, P95Ms: 8, MaxMs: 8},
				UpdatedAtUnixMs: 500,
			},
		},
		{
			TaskID: "courier",
			ActionStageStats: &telemetry.ActionStageStats{
				ObserveMs:       telemetry.StageMetricSummary{Count: 3, LastMs: 12, P50Ms: 12, P95Ms: 16, MaxMs: 20},
				UpdatedAtUnixMs: 900,
			},
		},
	})
	if err != nil {
		t.Fatalf("MergeTaskTelemetry: %v", err)
	}
	if mergedTel.ActionStageStats == nil || mergedTel.ActionStageStats.ObserveMs.Count != 4 || mergedTel.ActionStageStats.ObserveMs.P50Ms != 11 || mergedTel.ActionStageStats.ObserveMs.LastMs != 12 {
		t.Fatalf("unexpected merged task telemetry stage stats: %+v", mergedTel.ActionStageStats)
	}
}
