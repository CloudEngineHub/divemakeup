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
