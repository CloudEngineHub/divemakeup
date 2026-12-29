package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func TestDiagnosticsActionStageStatsAndLocalization(t *testing.T) {
	rec := telemetry.DefaultActionStageRecorder()
	rec.Reset()
	defer rec.Reset()

	rec.Record(telemetry.StageObserve, 5*time.Millisecond)
	rec.Record(telemetry.StageModelRTT, 120*time.Millisecond)
	rec.Record(telemetry.StageGrounding, 14*time.Millisecond)
	rec.Record(telemetry.StageApprovalWait, 300*time.Millisecond)
	rec.Record(telemetry.StageActExec, 19*time.Millisecond)
	rec.Record(telemetry.StagePostVerify, 28*time.Millisecond)

	rep := BuildSanitizedSupportReport(
		config.DefaultConfig(),
		control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"},
		1,
		nil,
		nil,
	)
	raw, err := FormatSupportReportJSON(rep)
	if err != nil {
		t.Fatalf("FormatSupportReportJSON: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal SanitizedSupportReport: %v", err)
	}
	if _, ok := parsed["action_stage_stats"]; !ok {
		t.Fatalf("SanitizedSupportReport JSON missing action_stage_stats: %s", string(raw))
	}
	if rep.ActionStageStats.ModelRTTMs.Count != 1 || rep.ActionStageStats.ModelRTTMs.LastMs != 120 {
		t.Fatalf("unexpected ActionStageStats in SanitizedSupportReport: %+v", rep.ActionStageStats)
	}

	// Verify all 8 concrete languages return localized labels with zero raw enum leaks.
	rawEnums := []string{
		telemetry.StageObserve,
		telemetry.StageModelRTT,
		telemetry.StageGrounding,
		telemetry.StageApprovalWait,
		telemetry.StageActExec,
		telemetry.StagePostVerify,
	}
	for _, lang := range AllConcreteLanguages() {
		rows := BuildStageLatencyDiagnosticRows(rep.ActionStageStats, lang)
		if len(rows) != 6 {
			t.Fatalf("lang=%s expected 6 rows, got %d", lang, len(rows))
		}
		summary := FormatStageLatencySummary(rep.ActionStageStats, lang)
		if strings.TrimSpace(summary) == "" {
			t.Fatalf("lang=%s expected non-empty summary", lang)
		}
		for _, enumKey := range rawEnums {
			if strings.Contains(summary, enumKey) {
				t.Fatalf("lang=%s leaked raw enum key %q in summary: %q", lang, enumKey, summary)
			}
		}
		for _, row := range rows {
			if strings.TrimSpace(row.Label) == "" || row.Label == row.StageKey {
				t.Fatalf("lang=%s missing localized label for %q: %q", lang, row.StageKey, row.Label)
			}
		}
	}
}
