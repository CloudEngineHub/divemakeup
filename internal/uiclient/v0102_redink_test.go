package uiclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestV0102RunExecTaskWithOptionsRedInk(t *testing.T) {
	dir, err := os.MkdirTemp("", "dv-uic-v0102-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: "/test/dive"}
	auth := ipc.NewAuthenticator(30 * time.Second)
	sec, err := auth.RegisterPrincipal("ui-v0102", domain.RoleUI, peer)
	if err != nil {
		t.Fatalf("register principal: %v", err)
	}

	var calls atomic.Int32
	var gotReq ipc.UserIntentRequest
	sock := filepath.Join(dir, "l.sock")
	srv, err := ipc.NewServer(ipc.ServerConfig{
		SocketPath:    sock,
		Authenticator: auth,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		Handler: func(_ context.Context, _ ipc.VerifiedPrincipal, msgType string, payload []byte) (any, error) {
			calls.Add(1)
			if msgType != ipc.MsgUserIntent {
				return nil, ipc.ErrForbiddenRole
			}
			if err := json.Unmarshal(payload, &gotReq); err != nil {
				return nil, err
			}
			return ipc.UserIntentResponse{
				Mode:        "controlled_exec",
				BrokerReady: true,
				ExecTask: &ipc.ExecTaskStatusPayload{
					TaskID: "task-ri-1",
					JobID:  "job-ri-1",
					State:  "running",
					Stage:  "planning",
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ticket := filepath.Join(dir, "ui-v0102.ticket")
	if err := ipc.WriteTicketFileExclusive(ticket, ipc.Ticket{
		PrincipalID: "ui-v0102",
		Role:        domain.RoleUI,
		SocketPath:  sock,
		SecretHex:   hex.EncodeToString(sec),
	}); err != nil {
		t.Fatalf("write ticket: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lc, err := DialLauncherTicket(ctx, ticket)
	if err != nil {
		t.Fatalf("DialLauncherTicket: %v", err)
	}
	defer func() { _ = lc.Close() }()

	validInk := domain.RedInkAnnotation{
		DisplayID:     "disp-main",
		NormalizedROI: domain.Rect{X: 100, Y: 200, Width: 300, Height: 250},
		Strokes: [][]domain.Point{
			{{X: 120, Y: 210}, {X: 380, Y: 420}},
		},
	}

	// Valid RedInk + Pointer round-trips over IPC.
	st, err := lc.RunExecTaskWithOptions(ctx, "what is this?", "follow_active", nil, 5, ExecTaskOptions{
		Pointer: &domain.Point{X: 500, Y: 300},
		RedInk:  &validInk,
	})
	if err != nil {
		t.Fatalf("RunExecTaskWithOptions valid: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 IPC call, got %d", calls.Load())
	}
	if st.JobID != "job-ri-1" {
		t.Fatalf("unexpected ExecTaskStatus: %+v", st)
	}
	if gotReq.RedInk == nil {
		t.Fatal("expected gotReq.RedInk to be non-nil")
	}
	if gotReq.RedInk.DisplayID != "disp-main" || len(gotReq.RedInk.Strokes) != 1 || len(gotReq.RedInk.Strokes[0]) != 2 {
		t.Fatalf("unexpected RedInk payload: %+v", gotReq.RedInk)
	}
	if !gotReq.HasPointer || gotReq.PointerX != 500 || gotReq.PointerY != 300 {
		t.Fatalf("unexpected pointer payload: has=%v x=%v y=%v", gotReq.HasPointer, gotReq.PointerX, gotReq.PointerY)
	}

	// Invalid / oversized / NaN annotations fail closed BEFORE sending IPC.
	tooManyPts := make([]domain.Point, domain.MaxRedInkTotalPoints+1)
	for i := range tooManyPts {
		tooManyPts[i] = domain.Point{X: 10, Y: 10}
	}
	badCases := []struct {
		name string
		ink  domain.RedInkAnnotation
	}{
		{
			name: "empty_strokes",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
			},
		},
		{
			name: "too_many_strokes",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       make([][]domain.Point, domain.MaxRedInkStrokes+1),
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
				Strokes:       [][]domain.Point{{{X: math.NaN(), Y: 10}}},
			},
		},
		{
			name: "out_of_range",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{{{X: 1001, Y: 10}}},
			},
		},
	}

	for _, tc := range badCases {
		before := calls.Load()
		ink := tc.ink
		_, err := lc.RunExecTaskWithOptions(ctx, "bad ink", "follow_active", nil, 5, ExecTaskOptions{RedInk: &ink})
		if err == nil {
			t.Fatalf("%s: expected error, got nil", tc.name)
		}
		if calls.Load() != before {
			t.Fatalf("%s: invalid RedInk must fail closed before sending IPC", tc.name)
		}
	}
}
