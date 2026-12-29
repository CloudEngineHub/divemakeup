package telemetry

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestActionStageRecorderPercentilesAndWraparound(t *testing.T) {
	rec := NewActionStageRecorder(100)
	for i := 1; i <= 100; i++ {
		rec.Record(StageModelRTT, time.Duration(i)*time.Millisecond)
	}
	snap := rec.Snapshot()
	if !snap.HasSamples() {
		t.Fatal("expected HasSamples()=true")
	}
	if snap.UpdatedAtUnixMs <= 0 {
		t.Fatalf("expected positive UpdatedAtUnixMs, got %d", snap.UpdatedAtUnixMs)
	}
	m, ok := snap.Stage(StageModelRTT)
	if !ok {
		t.Fatal("Stage(StageModelRTT) returned false")
	}
	if m.Count != 100 || m.LastMs != 100 || m.P50Ms != 50 || m.P95Ms != 95 || m.MaxMs != 100 {
		t.Fatalf("unexpected StageModelRTT summary: %+v", m)
	}

	// Ring wraparound: capacity 8 keeps only the latest 8 samples while Count continues incrementing.
	ring := NewActionStageRecorder(8)
	for i := 1; i <= 16; i++ {
		ring.Record(StageObserve, time.Duration(i)*time.Millisecond)
	}
	rs := ring.Snapshot().ObserveMs
	if rs.Count != 16 {
		t.Fatalf("expected total count=16 after wraparound, got %d", rs.Count)
	}
	if rs.LastMs != 16 || rs.MaxMs != 16 {
		t.Fatalf("expected LastMs=16 MaxMs=16, got %+v", rs)
	}
	// Latest 8 samples are [9,10,11,12,13,14,15,16].
	// percentileSorted idx for q=0.50: int(7*0.50)=3 -> 12.
	// percentileSorted idx for q=0.95: int(7*0.95)=6 -> 15.
	if rs.P50Ms != 12 || rs.P95Ms != 15 {
		t.Fatalf("expected P50=12 P95=15 on wrapped ring [9..16], got %+v", rs)
	}

	ring.Reset()
	empty := ring.Snapshot()
	if empty.HasSamples() || empty.UpdatedAtUnixMs != 0 {
		t.Fatalf("expected empty snapshot after Reset, got %+v", empty)
	}
}

func TestActionStageRecorderIgnoresInvalidInputs(t *testing.T) {
	rec := NewActionStageRecorder(16)
	rec.Record(StageObserve, -5*time.Millisecond)
	rec.Record("secret_window_title_sk-12345678", 10*time.Millisecond)
	rec.Record("https://internal.example/path", 10*time.Millisecond)
	rec.Record("", 10*time.Millisecond)

	// Direct float edge-case checks (NaN / +Inf / -Inf / negative).
	rec.recordMs(0, math.NaN())
	rec.recordMs(0, math.Inf(1))
	rec.recordMs(0, math.Inf(-1))
	rec.recordMs(0, -0.001)
	rec.recordMs(-1, 5)
	rec.recordMs(99, 5)

	snap := rec.Snapshot()
	if snap.HasSamples() {
		t.Fatalf("expected invalid inputs to be ignored, got %+v", snap)
	}

	// Huge finite ms should not turn into Inf after rounding.
	rec.recordMs(0, 1e308)
	s := rec.Snapshot().ObserveMs
	if s.Count != 1 || math.IsNaN(s.LastMs) || math.IsInf(s.LastMs, 0) {
		t.Fatalf("expected finite clamped record for 1e308, got %+v", s)
	}
	if err := ValidateActionStageStats(rec.Snapshot()); err != nil {
		t.Fatalf("ValidateActionStageStats failed on finite huge value: %v", err)
	}

	// Nil receiver safety.
	var nilRec *ActionStageRecorder
	nilRec.Record(StageObserve, time.Millisecond)
	nilRec.Reset()
	if nilRec.Snapshot().HasSamples() {
		t.Fatal("nil receiver snapshot should be empty")
	}
}

func TestActionStageRecorderConcurrentRace(t *testing.T) {
	rec := NewActionStageRecorder(32)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				stage := ActionStages[(id+i)%len(ActionStages)]
				rec.Record(stage, time.Duration(i)*100*time.Microsecond)
				if i%17 == 0 {
					_ = rec.Snapshot()
				}
				if i%97 == 0 && id == 0 {
					rec.Reset()
				}
			}
		}(g)
	}
	wg.Wait()
	if err := ValidateActionStageStats(rec.Snapshot()); err != nil {
		t.Fatalf("snapshot invalid after concurrent stress: %v", err)
	}
}

func TestActionStageStatsZeroPIIJSONAndValidation(t *testing.T) {
	rec := NewActionStageRecorder(16)
	rec.Record(StageObserve, 4500*time.Microsecond)
	rec.Record(StageModelRTT, 125*time.Millisecond)
	rec.Record(StageGrounding, 12*time.Millisecond)
	rec.Record(StageApprovalWait, 250*time.Millisecond)
	rec.Record(StageActExec, 18*time.Millisecond)
	rec.Record(StagePostVerify, 32*time.Millisecond)
	rec.Record("WindowTitle: 1Password sk-leak", 99*time.Millisecond)

	snap := rec.Snapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal ActionStageStats: %v", err)
	}
	if strings.Contains(string(raw), "1Password") || strings.Contains(string(raw), "sk-leak") {
		t.Fatalf("ZERO-PII violation in JSON: %s", string(raw))
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal top-level JSON: %v", err)
	}
	wantKeys := map[string]bool{
		StageObserve:         true,
		StageModelRTT:        true,
		StageGrounding:       true,
		StageApprovalWait:    true,
		StageActExec:         true,
		StagePostVerify:      true,
		"updated_at_unix_ms": true,
	}
	gotKeys := make(map[string]bool, len(top))
	for k := range top {
		gotKeys[k] = true
		if k != "updated_at_unix_ms" {
			var metric map[string]any
			if err := json.Unmarshal(top[k], &metric); err != nil {
				t.Fatalf("unmarshal stage %s: %v", k, err)
			}
			for mk, mv := range metric {
				if _, isNum := mv.(float64); !isNum {
					t.Fatalf("expected numeric field %s.%s, got %T (%v)", k, mk, mv, mv)
				}
			}
		}
	}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("unexpected ActionStageStats JSON keys: got=%v want=%v", gotKeys, wantKeys)
	}

	compact := FormatStageStatsCompact(snap, DefaultStageLatencyLabels())
	if !strings.Contains(compact, "Observe:") || !strings.Contains(compact, "Post-Verify:") {
		t.Fatalf("unexpected compact summary: %q", compact)
	}
	if FormatStageStatsCompact(ActionStageStats{}, DefaultStageLatencyLabels()) != "" {
		t.Fatal("expected empty compact summary for zero stats")
	}

	// Validation rejects negative/NaN/Inf fields.
	bad := snap
	bad.ObserveMs.P95Ms = math.NaN()
	if err := ValidateActionStageStats(bad); err == nil {
		t.Fatal("expected ValidateActionStageStats to reject NaN")
	}
	bad = snap
	bad.ActExecMs.MaxMs = math.Inf(1)
	if err := ValidateActionStageStats(bad); err == nil {
		t.Fatal("expected ValidateActionStageStats to reject +Inf")
	}
	bad = snap
	bad.PostVerifyMs.Count = -1
	if err := ValidateActionStageStats(bad); err == nil {
		t.Fatal("expected ValidateActionStageStats to reject negative count")
	}
	bad = snap
	bad.UpdatedAtUnixMs = -10
	if err := ValidateActionStageStats(bad); err == nil {
		t.Fatal("expected ValidateActionStageStats to reject negative updated_at_unix_ms")
	}
}

func TestActionStageDefaultRecorderShared(t *testing.T) {
	def := DefaultActionStageRecorder()
	def.Reset()
	defer def.Reset()

	def.Record(StageActExec, 7*time.Millisecond)
	snap := DefaultActionStageRecorder().Snapshot()
	if snap.ActExecMs.Count != 1 || snap.ActExecMs.LastMs != 7 {
		t.Fatalf("unexpected default recorder snapshot: %+v", snap)
	}
}
