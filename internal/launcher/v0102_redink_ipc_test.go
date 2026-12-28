package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func TestV0102RunExecTaskRedInkBootstrap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell stub for dive-runtime")
	}
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	capFile := filepath.Join(t.TempDir(), "boot-redink.json")
	script := fmt.Sprintf(`#!/bin/sh
IFS= read -r line
printf '%%s' "$line" > %q
echo '{"TaskID":"task-redink","Status":"completed","StepsRun":1,"Summary":"ok"}'
`, capFile)

	orch, lc, _, uiBin, _ := setupV092ExecTestHarnessWithProvision(t, script)
	ctx := context.Background()

	validInk := domain.RedInkAnnotation{
		DisplayID:     "disp-1",
		NormalizedROI: domain.Rect{X: 120, Y: 180, Width: 240, Height: 200},
		Strokes: [][]domain.Point{
			{{X: 130, Y: 190}, {X: 350, Y: 370}},
		},
	}

	// 1. Valid RedInk + origin pointer (0,0) both forward cleanly over stdin bootstrap JSON.
	st, err := lc.RunExecTaskWithOptions(ctx, "explain circled item", "follow_active", nil, 0, uiclient.ExecTaskOptions{
		Pointer: &domain.Point{X: 0, Y: 0},
		RedInk:  &validInk,
	})
	if err != nil {
		t.Fatalf("RunExecTaskWithOptions(valid): %v", err)
	}
	waitForExecTaskIdle(t, orch, lc, st.JobID)
	raw, err := os.ReadFile(capFile)
	if err != nil {
		t.Fatalf("read captured bootstrap: %v", err)
	}
	var payload struct {
		HasPointer bool                     `json:"has_pointer"`
		PointerX   *float64                 `json:"pointer_x"`
		PointerY   *float64                 `json:"pointer_y"`
		RedInk     *domain.RedInkAnnotation `json:"red_ink"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal bootstrap %q: %v", string(raw), err)
	}
	if !payload.HasPointer || payload.PointerX == nil || *payload.PointerX != 0 || payload.PointerY == nil || *payload.PointerY != 0 {
		t.Fatalf("expected explicit origin pointer alongside red_ink, got %s", string(raw))
	}
	if payload.RedInk == nil || payload.RedInk.DisplayID != "disp-1" || len(payload.RedInk.Strokes) != 1 || len(payload.RedInk.Strokes[0]) != 2 {
		t.Fatalf("unexpected red_ink in runtime bootstrap: %s", string(raw))
	}

	// 2. Malformed / oversized RedInk is rejected fail-closed in handleRunExecTask without spawning runtime.
	vp := ipc.VerifiedPrincipal{
		PrincipalID: "ui-test",
		Role:        domain.RoleUI,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: uiBin},
	}
	tooManyPts := make([]domain.Point, domain.MaxRedInkTotalPoints+1)
	for i := range tooManyPts {
		tooManyPts[i] = domain.Point{X: 10, Y: 10}
	}
	nineStrokes := make([][]domain.Point, domain.MaxRedInkStrokes+1)
	for i := range nineStrokes {
		nineStrokes[i] = []domain.Point{{X: 10, Y: 10}}
	}
	badCases := []struct {
		name string
		ink  domain.RedInkAnnotation
	}{
		{
			name: "nine_strokes",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       nineStrokes,
			},
		},
		{
			name: "too_many_points",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{tooManyPts},
			},
		},
		{
			name: "nan_point",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{{{X: math.NaN(), Y: 20}}},
			},
		},
	}
	for _, tc := range badCases {
		_ = os.Remove(capFile)
		ink := tc.ink
		_, err := orch.handleRunExecTask(vp, ipc.UserIntentRequest{
			Action:    "run_exec_task",
			Prompt:    "bad red ink " + tc.name,
			ShareMode: "follow_active",
			RedInk:    &ink,
		})
		if err == nil {
			t.Fatalf("%s: expected fail-closed rejection, got nil", tc.name)
		}
		if _, statErr := os.Stat(capFile); !os.IsNotExist(statErr) {
			t.Fatalf("%s: runtime subprocess must NOT have been spawned", tc.name)
		}
		orch.mu.Lock()
		active := orch.activeExecJob
		orch.mu.Unlock()
		if active != nil {
			t.Fatalf("%s: activeExecJob must remain nil after rejection", tc.name)
		}
	}
}
