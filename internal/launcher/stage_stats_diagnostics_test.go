package launcher

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/telemetry"
)

func TestActionStageDoctorAndBenchJSON(t *testing.T) {
	rec := telemetry.DefaultActionStageRecorder()
	rec.Reset()
	defer rec.Reset()

	rec.Record(telemetry.StageObserve, 8*time.Millisecond)
	rec.Record(telemetry.StageModelRTT, 140*time.Millisecond)
	rec.Record(telemetry.StageActExec, 15*time.Millisecond)

	doc := RunDoctorReport()
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal DoctorReport: %v", err)
	}
	var docMap map[string]any
	if err := json.Unmarshal(rawDoc, &docMap); err != nil {
		t.Fatalf("unmarshal DoctorReport JSON: %v", err)
	}
	if _, ok := docMap["action_stage_stats"]; !ok {
		t.Fatalf("DoctorReport JSON missing action_stage_stats: %s", string(rawDoc))
	}
	if doc.ActionStageStats.ObserveMs.Count != 1 || doc.ActionStageStats.ModelRTTMs.LastMs != 140 || doc.ActionStageStats.ActExecMs.LastMs != 15 {
		t.Fatalf("unexpected DoctorReport.ActionStageStats: %+v", doc.ActionStageStats)
	}

	bench := RunDeterministicBench()
	rawBench, err := json.Marshal(bench)
	if err != nil {
		t.Fatalf("marshal BenchReport: %v", err)
	}
	var benchMap map[string]any
	if err := json.Unmarshal(rawBench, &benchMap); err != nil {
		t.Fatalf("unmarshal BenchReport JSON: %v", err)
	}
	if _, ok := benchMap["action_stage_stats"]; !ok {
		t.Fatalf("BenchReport JSON missing action_stage_stats: %s", string(rawBench))
	}
	if bench.ActionStageStats.ModelRTTMs.Count != 1 || bench.ActionStageStats.ModelRTTMs.P50Ms != 140 {
		t.Fatalf("unexpected BenchReport.ActionStageStats: %+v", bench.ActionStageStats)
	}
}
