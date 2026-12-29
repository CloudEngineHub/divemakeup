package launcher

import (
	"context"
	"math"
	"os"
	"testing"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func TestV0102RunExecTaskRedInkBootstrap(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	orch, lc, _, uiBin, _ := setupV092ExecTestHarnessWithProvision(t, "")
	ctx := context.Background()

	validInk := domain.RedInkAnnotation{
		DisplayID:     "disp-1",
		NormalizedROI: domain.Rect{X: 120, Y: 180, Width: 240, Height: 200},
		Strokes: [][]domain.Point{
			{{X: 130, Y: 190}, {X: 350, Y: 370}},
		},
	}

	// 1. Valid RedInk + origin pointer (0,0) are accepted by handleRunExecTask.
	st, err := lc.RunExecTaskWithOptions(ctx, "explain circled item", "follow_active", nil, 0, uiclient.ExecTaskOptions{
		Pointer: &domain.Point{X: 0, Y: 0},
		RedInk:  &validInk,
	})
	if err != nil {
		t.Fatalf("RunExecTaskWithOptions(valid): %v", err)
	}
	orch.mu.Lock()
	job := orch.activeExecJob
	orch.mu.Unlock()
	if job != nil {
		job.markCancelled()
		<-job.done
	}
	if st.JobID == "" {
		t.Fatal("expected non-empty job ID")
	}

	// 2. Malformed / oversized RedInk is rejected fail-closed without leaving activeExecJob set.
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
		orch.mu.Lock()
		active := orch.activeExecJob
		orch.mu.Unlock()
		if active != nil {
			t.Fatalf("%s: activeExecJob must remain nil after rejection", tc.name)
		}
	}
}
