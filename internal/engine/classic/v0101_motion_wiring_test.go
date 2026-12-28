package classic

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
)

func makeMotionTargetJPEG(t *testing.T, w, h, cx, cy, boxW, boxH int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// Dark uniform background with a bright high-contrast target box.
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.RGBA{R: 20, G: 24, B: 32, A: 255}}, image.Point{}, draw.Src)
	rect := image.Rect(cx-boxW/2, cy-boxH/2, cx+boxW/2, cy+boxH/2).Intersect(img.Bounds())
	draw.Draw(img, rect, &image.Uniform{C: color.RGBA{R: 245, G: 95, B: 40, A: 255}}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("encode motion target jpeg: %v", err)
	}
	return buf.Bytes()
}

type motionTestObserver struct {
	mu     sync.Mutex
	frames []domain.ObservationSnapshot
	idx    int
}

func (o *motionTestObserver) Displays(_ context.Context) ([]domain.DisplayInfo, error) {
	return nil, nil
}

func (o *motionTestObserver) ActiveWindow(_ context.Context, _ int) (domain.WindowIdentity, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.frames) == 0 {
		return domain.WindowIdentity{}, nil
	}
	i := o.idx
	if i >= len(o.frames) {
		i = len(o.frames) - 1
	}
	return o.frames[i].ActiveWindow, nil
}

func (o *motionTestObserver) Capture(_ context.Context, _ ports.CaptureRequest) (domain.ObservationSnapshot, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.frames) == 0 {
		return domain.ObservationSnapshot{}, nil
	}
	i := o.idx
	if i >= len(o.frames) {
		i = len(o.frames) - 1
	} else {
		o.idx++
	}
	return o.frames[i], nil
}

type motionTestProposer struct {
	mu        sync.Mutex
	proposals []domain.ActionProposal
}

func (p *motionTestProposer) Propose(_ context.Context, prop domain.ActionProposal) (domain.ActionResult, error) {
	p.mu.Lock()
	p.proposals = append(p.proposals, prop)
	p.mu.Unlock()
	return domain.ActionResult{
		ActionID: prop.ActionID,
		Epoch:    prop.Epoch,
		Outcome:  domain.OutcomeVerified,
	}, nil
}

type motionTestPlanner struct {
	fn func(step int, req PlanRequest) (PlanDecision, error)
	mu sync.Mutex
	n  int
}

func (p *motionTestPlanner) Name() string { return "motion_test_planner" }

func (p *motionTestPlanner) Plan(_ context.Context, req PlanRequest) (PlanDecision, error) {
	p.mu.Lock()
	step := p.n
	p.n++
	p.mu.Unlock()
	return p.fn(step, req)
}

func TestMotionWiring_InjectsTracksAndExtrapolatesLeadMS(t *testing.T) {
	const (
		frameW = 640
		frameH = 480
	)
	t0 := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	win := domain.WindowIdentity{WindowID: "game-win", AppID: "game", Title: "Target", PID: 101, Integrity: domain.IntegrityMedium}
	// Moving right from x=160 -> x=260 over 250ms => vx ~= +400 px/s.
	frame0 := makeMotionTargetJPEG(t, frameW, frameH, 160, 240, 56, 56)
	frame1 := makeMotionTargetJPEG(t, frameW, frameH, 260, 240, 56, 56)

	obs := &motionTestObserver{
		frames: []domain.ObservationSnapshot{
			{EncodedJPEG: frame0, ActiveWindow: win, CapturedAt: t0, DisplayRevision: 1},
			{EncodedJPEG: frame1, ActiveWindow: win, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 1},
			{EncodedJPEG: frame1, ActiveWindow: win, CapturedAt: t0.Add(500 * time.Millisecond), DisplayRevision: 1},
		},
	}
	prop := &motionTestProposer{}

	var hints []string
	planner := &motionTestPlanner{
		fn: func(step int, req PlanRequest) (PlanDecision, error) {
			hints = append(hints, req.AdvisoryHint)
			switch step {
			case 0:
				return PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionMove,
						TargetPoint: domain.Point{X: 160, Y: 240},
						BaseRisk:    domain.RiskL0ReadOnly,
						Summary:     "initial move",
					},
				}, nil
			case 1:
				return PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 260, Y: 240},
						LeadMS:      250,
						BaseRisk:    domain.RiskL1LowImpact,
						Summary:     "click moving target",
					},
				}, nil
			default:
				return PlanDecision{Done: true, Summary: "done"}, nil
			}
		},
	}

	eng, err := NewEngine(Config{
		SessionID:             "s-motion-lead",
		ShareMode:             domain.ShareFollowActive,
		Observer:              obs,
		Proposer:              prop,
		Planner:               planner,
		ConversationMode:      config.PlannerConversationSingleTurn,
		ReflectMode:           config.PlannerReflectOff,
		InterStepSettleDelay:  -1,
		PostScrollSettleDelay: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), "t-motion-lead", "click the moving target", 1)
	if err != nil || res.Status != RunCompleted {
		t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
	}
	if len(hints) < 2 {
		t.Fatalf("expected >= 2 planner hints, got %d", len(hints))
	}
	if strings.Contains(hints[0], "[MOTION_TRACKS]") {
		t.Fatalf("step 0 should not have [MOTION_TRACKS], got %q", hints[0])
	}
	if !strings.Contains(hints[1], "[MOTION_TRACKS]") {
		t.Fatalf("step 1 missing [MOTION_TRACKS] in AdvisoryHint: %q", hints[1])
	}
	if len(prop.proposals) < 2 {
		t.Fatalf("expected 2 proposals, got %d", len(prop.proposals))
	}
	clicked := prop.proposals[1].Action
	if clicked.LeadMS != 0 {
		t.Fatalf("expected LeadMS reset after extrapolation, got %d", clicked.LeadMS)
	}
	// Expected predicted X ~= 260 + 400*0.25 = 360 px (clamped inside [0, 639]).
	if clicked.TargetPoint.X < 320 || clicked.TargetPoint.X > 410 {
		t.Fatalf("expected extrapolated click X near 360, got (%.1f, %.1f)", clicked.TargetPoint.X, clicked.TargetPoint.Y)
	}
	if math.Abs(clicked.TargetPoint.Y-240) > 25 {
		t.Fatalf("expected extrapolated click Y near 240, got (%.1f, %.1f)", clicked.TargetPoint.X, clicked.TargetPoint.Y)
	}
}

func TestMotionWiring_StaticAndWindowChangedFramesEmitZeroTracks(t *testing.T) {
	const (
		frameW = 640
		frameH = 480
	)
	t0 := time.Date(2026, 12, 28, 2, 10, 0, 0, time.UTC)
	winA := domain.WindowIdentity{WindowID: "win-a", AppID: "app", Title: "A", PID: 1, Integrity: domain.IntegrityMedium}
	winB := domain.WindowIdentity{WindowID: "win-b", AppID: "app", Title: "B", PID: 2, Integrity: domain.IntegrityMedium}
	frameStatic := makeMotionTargetJPEG(t, frameW, frameH, 160, 240, 56, 56)
	frameShifted := makeMotionTargetJPEG(t, frameW, frameH, 280, 240, 56, 56)

	cases := []struct {
		name   string
		frames []domain.ObservationSnapshot
	}{
		{
			name: "static_frames",
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: frameStatic, ActiveWindow: winA, CapturedAt: t0, DisplayRevision: 1},
				{EncodedJPEG: frameStatic, ActiveWindow: winA, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 1},
			},
		},
		{
			name: "window_changed",
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: frameStatic, ActiveWindow: winA, CapturedAt: t0, DisplayRevision: 1},
				{EncodedJPEG: frameShifted, ActiveWindow: winB, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 1},
			},
		},
		{
			name: "display_topology_changed",
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: frameStatic, ActiveWindow: winA, CapturedAt: t0, DisplayRevision: 1},
				{EncodedJPEG: frameShifted, ActiveWindow: winA, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 2},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hints []string
			planner := &motionTestPlanner{
				fn: func(step int, req PlanRequest) (PlanDecision, error) {
					hints = append(hints, req.AdvisoryHint)
					if step == 0 {
						return PlanDecision{
							Action: &domain.Action{
								Kind:        domain.ActionMove,
								TargetPoint: domain.Point{X: 160, Y: 240},
								BaseRisk:    domain.RiskL0ReadOnly,
								Summary:     "probe",
							},
						}, nil
					}
					return PlanDecision{Done: true, Summary: "done"}, nil
				},
			}
			eng, err := NewEngine(Config{
				SessionID:             "s-motion-" + tc.name,
				ShareMode:             domain.ShareFollowActive,
				Observer:              &motionTestObserver{frames: tc.frames},
				Proposer:              &motionTestProposer{},
				Planner:               planner,
				ConversationMode:      config.PlannerConversationSingleTurn,
				ReflectMode:           config.PlannerReflectOff,
				InterStepSettleDelay:  -1,
				PostScrollSettleDelay: -1,
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := eng.Run(context.Background(), "t-"+tc.name, "observe", 1)
			if err != nil || res.Status != RunCompleted {
				t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
			}
			for i, h := range hints {
				if strings.Contains(h, "[MOTION_TRACKS]") {
					t.Fatalf("step %d unexpectedly injected [MOTION_TRACKS]: %q", i, h)
				}
			}
		})
	}
}

func TestMotionWiring_SensitiveFrameClearsPrevMotion(t *testing.T) {
	const (
		frameW = 640
		frameH = 480
	)
	t0 := time.Date(2026, 12, 28, 2, 15, 0, 0, time.UTC)
	winNormal := domain.WindowIdentity{WindowID: "win-1", AppID: "app", Title: "Normal", PID: 1, Integrity: domain.IntegrityMedium}
	winSens := domain.WindowIdentity{WindowID: "win-1", AppID: "app", Title: "Vault", PID: 1, Integrity: domain.IntegrityMedium, SensitiveApp: true}
	f0 := makeMotionTargetJPEG(t, frameW, frameH, 160, 240, 56, 56)
	f1 := makeMotionTargetJPEG(t, frameW, frameH, 260, 240, 56, 56)
	f2 := makeMotionTargetJPEG(t, frameW, frameH, 360, 240, 56, 56)

	var hints []string
	planner := &motionTestPlanner{
		fn: func(step int, req PlanRequest) (PlanDecision, error) {
			hints = append(hints, req.AdvisoryHint)
			if step < 2 {
				return PlanDecision{
					Action: &domain.Action{
						Kind:        domain.ActionMove,
						TargetPoint: domain.Point{X: 160, Y: 240},
						BaseRisk:    domain.RiskL0ReadOnly,
						Summary:     "move",
					},
				}, nil
			}
			return PlanDecision{Done: true, Summary: "done"}, nil
		},
	}
	eng, err := NewEngine(Config{
		SessionID:             "s-motion-sens",
		ShareMode:             domain.ShareFollowActive,
		AllowSensitiveTargets: true,
		Observer: &motionTestObserver{
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: f0, ActiveWindow: winNormal, CapturedAt: t0, DisplayRevision: 1},
				{EncodedJPEG: f1, ActiveWindow: winSens, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 1},
				{EncodedJPEG: f2, ActiveWindow: winNormal, CapturedAt: t0.Add(500 * time.Millisecond), DisplayRevision: 1},
			},
		},
		Proposer:              &motionTestProposer{},
		Planner:               planner,
		ConversationMode:      config.PlannerConversationSingleTurn,
		ReflectMode:           config.PlannerReflectOff,
		InterStepSettleDelay:  -1,
		PostScrollSettleDelay: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), "t-motion-sens", "observe", 1)
	if err != nil || res.Status != RunCompleted {
		t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
	}
	for i, h := range hints {
		if strings.Contains(h, "[MOTION_TRACKS]") {
			t.Fatalf("step %d leaked [MOTION_TRACKS] across sensitive frame: %q", i, h)
		}
	}
}

func TestMotionWiring_WaitContactSheet2x2AndNonZeroOriginClamping(t *testing.T) {
	const (
		frameW = 640
		frameH = 480
	)
	// Test non-zero-origin display clamping helper directly.
	obs := domain.ObservationSnapshot{
		Layout: domain.CompositionLayout{
			EncodedSize: domain.Size{Width: frameW, Height: frameH},
			Tiles: []domain.DisplayTransform{
				{
					DisplayID:          "disp-2",
					Authorized:         true,
					PhysicalBounds:     domain.Rect{X: 1920, Y: 100, Width: frameW, Height: frameH},
					LogicalBounds:      domain.Rect{X: 1920, Y: 100, Width: frameW, Height: frameH},
					TileRect:           domain.Rect{X: 0, Y: 0, Width: frameW, Height: frameH},
					UnrotatedPanelSize: domain.Size{Width: frameW, Height: frameH},
					CropRect:           domain.Rect{X: 0, Y: 0, Width: frameW, Height: frameH},
					ScaleFactor:        1,
					RotationDegrees:    0,
				},
			},
		},
	}
	act := domain.Action{
		Kind:        domain.ActionClick,
		TargetPoint: domain.Point{X: 1920 + 600, Y: 100 + 240},
		LeadMS:      250,
	}
	tracks := []decision.MotionTrack{
		{
			ID:          1,
			Position:    domain.Point{X: 600, Y: 240},
			VX:          800, // Would overshoot 640 by +200px without clamping.
			VY:          0,
			Speed:       800,
			Confidence:  0.9,
			FrameWidth:  frameW,
			FrameHeight: frameH,
		},
	}
	if !applyMotionLeadToAction(&act, tracks, obs, frameW, frameH, "linux") {
		t.Fatal("expected applyMotionLeadToAction to succeed on non-zero-origin display")
	}
	if act.LeadMS != 0 {
		t.Fatalf("expected LeadMS=0 after extrapolation, got %d", act.LeadMS)
	}
	if act.TargetPoint.X != 1920+frameW-1 || act.TargetPoint.Y != 100+240 {
		t.Fatalf("expected clamped point (%.0f, %.0f), got (%.1f, %.1f)",
			float64(1920+frameW-1), float64(100+240), act.TargetPoint.X, act.TargetPoint.Y)
	}
	if act.DisplayID != "disp-2" {
		t.Fatalf("expected DisplayID=disp-2, got %q", act.DisplayID)
	}

	// Verify wait contact sheet path injects [MOTION_TRACKS].
	win := domain.WindowIdentity{WindowID: "wait-win", AppID: "app", Title: "Wait", PID: 9, Integrity: domain.IntegrityMedium}
	f0 := makeMotionTargetJPEG(t, frameW, frameH, 120, 240, 56, 56)
	f1 := makeMotionTargetJPEG(t, frameW, frameH, 200, 240, 56, 56)
	f2 := makeMotionTargetJPEG(t, frameW, frameH, 280, 240, 56, 56)
	f3 := makeMotionTargetJPEG(t, frameW, frameH, 360, 240, 56, 56)
	var step1Hint string
	var sawWaitSheet bool
	planner := &motionTestPlanner{
		fn: func(step int, req PlanRequest) (PlanDecision, error) {
			if step == 0 {
				return PlanDecision{
					Action: &domain.Action{
						Kind:     domain.ActionWait,
						WaitMS:   450,
						BaseRisk: domain.RiskL0ReadOnly,
						Summary:  "observe motion",
					},
				}, nil
			}
			step1Hint = req.AdvisoryHint
			sawWaitSheet = len(req.WaitMotionJPEG) > 0
			return PlanDecision{Done: true, Summary: "done"}, nil
		},
	}
	eng, err := NewEngine(Config{
		SessionID: "s-motion-wait",
		ShareMode: domain.ShareFollowActive,
		Observer: &motionTestObserver{
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: f0, ActiveWindow: win, DisplayRevision: 1},
				{EncodedJPEG: f1, ActiveWindow: win, DisplayRevision: 1},
				{EncodedJPEG: f2, ActiveWindow: win, DisplayRevision: 1},
				{EncodedJPEG: f3, ActiveWindow: win, DisplayRevision: 1},
			},
		},
		Proposer:              &motionTestProposer{},
		Planner:               planner,
		ConversationMode:      config.PlannerConversationSingleTurn,
		ReflectMode:           config.PlannerReflectOff,
		InterStepSettleDelay:  -1,
		PostScrollSettleDelay: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), "t-motion-wait", "wait and track", 1)
	if err != nil || res.Status != RunCompleted {
		t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
	}
	if !sawWaitSheet {
		t.Fatal("expected WaitMotionJPEG contact sheet after 450ms wait")
	}
	if !strings.Contains(step1Hint, "[MOTION_TRACKS]") {
		t.Fatalf("expected [MOTION_TRACKS] from 2x2 wait contact sheet, got %q", step1Hint)
	}
}

func TestMotionWiring_AimOffsetElementIDAndRadius(t *testing.T) {
	const (
		frameW = 640
		frameH = 480
	)

	t.Run("preserves off-center aim offset plus velocity*dt", func(t *testing.T) {
		act := domain.Action{
			Kind:        domain.ActionClick,
			TargetPoint: domain.Point{X: 220, Y: 190}, // (+20, -10) off-center from track centroid (200, 200)
			LeadMS:      250,
		}
		tracks := []decision.MotionTrack{
			{
				ID:          1,
				Position:    domain.Point{X: 200, Y: 200},
				VX:          400, // +100px over 250ms
				VY:          -80, // -20px over 250ms
				Speed:       math.Hypot(400, -80),
				Confidence:  0.9,
				FrameWidth:  frameW,
				FrameHeight: frameH,
			},
		}
		if !applyMotionLeadToAction(&act, tracks, domain.ObservationSnapshot{}, frameW, frameH, "linux") {
			t.Fatal("expected applyMotionLeadToAction to succeed")
		}
		if act.LeadMS != 0 {
			t.Fatalf("expected LeadMS=0, got %d", act.LeadMS)
		}
		if math.Abs(act.TargetPoint.X-320) > 1e-6 || math.Abs(act.TargetPoint.Y-170) > 1e-6 {
			t.Fatalf("expected aim offset preserved at (320, 170), got (%.3f, %.3f)", act.TargetPoint.X, act.TargetPoint.Y)
		}
	})

	t.Run("static control 120px away from moving blob is NOT pulled", func(t *testing.T) {
		act := domain.Action{
			Kind:        domain.ActionClick,
			TargetPoint: domain.Point{X: 320, Y: 200}, // 120px away from (200, 200), outside 72px capture radius
			LeadMS:      250,
		}
		tracks := []decision.MotionTrack{
			{
				ID:          1,
				Position:    domain.Point{X: 200, Y: 200},
				VX:          400,
				VY:          0,
				Speed:       400,
				Confidence:  0.9,
				FrameWidth:  frameW,
				FrameHeight: frameH,
			},
		}
		if applyMotionLeadToAction(&act, tracks, domain.ObservationSnapshot{}, frameW, frameH, "linux") {
			t.Fatalf("expected static control 120px away NOT to be captured, got point %+v", act.TargetPoint)
		}
		if act.TargetPoint.X != 320 || act.TargetPoint.Y != 200 {
			t.Fatalf("target point must remain unchanged, got %+v", act.TargetPoint)
		}
	})

	t.Run("element_id > 0 targets are NOT displaced by nearby moving blob", func(t *testing.T) {
		t0 := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
		win := domain.WindowIdentity{WindowID: "ax-win", AppID: "app", Title: "Editor", PID: 55, Integrity: domain.IntegrityMedium}
		frame0 := makeMotionTargetJPEG(t, frameW, frameH, 160, 240, 56, 56)
		frame1 := makeMotionTargetJPEG(t, frameW, frameH, 260, 240, 56, 56)

		obs := &motionTestObserver{
			frames: []domain.ObservationSnapshot{
				{EncodedJPEG: frame0, ActiveWindow: win, CapturedAt: t0, DisplayRevision: 1},
				{EncodedJPEG: frame1, ActiveWindow: win, CapturedAt: t0.Add(250 * time.Millisecond), DisplayRevision: 1},
				{EncodedJPEG: frame1, ActiveWindow: win, CapturedAt: t0.Add(500 * time.Millisecond), DisplayRevision: 1},
			},
		}
		prop := &motionTestProposer{}
		planner := &motionTestPlanner{
			fn: func(step int, req PlanRequest) (PlanDecision, error) {
				switch step {
				case 0:
					return PlanDecision{
						Action: &domain.Action{
							Kind:        domain.ActionMove,
							TargetPoint: domain.Point{X: 160, Y: 240},
							BaseRisk:    domain.RiskL0ReadOnly,
							Summary:     "prime motion",
						},
					}, nil
				case 1:
					return PlanDecision{
						TargetElementID: 1,
						Action: &domain.Action{
							Kind:     domain.ActionClick,
							LeadMS:   250,
							BaseRisk: domain.RiskL1LowImpact,
							Summary:  "click grounded AX button",
						},
					}, nil
				default:
					return PlanDecision{Done: true, Summary: "done"}, nil
				}
			},
		}
		eng, err := NewEngine(Config{
			SessionID:             "s-motion-ax-elem",
			ShareMode:             domain.ShareFollowActive,
			Observer:              obs,
			Proposer:              prop,
			Planner:               planner,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			InterStepSettleDelay:  -1,
			PostScrollSettleDelay: -1,
			AXSnapshotFn: func(context.Context, int) ([]grounding.Element, bool) {
				return []grounding.Element{
					// Centered at (260, 240), right on top of the moving blob.
					{ID: "btn-1", Role: "AXButton", Name: "OK", Bounds: domain.Rect{X: 230, Y: 220, Width: 60, Height: 40}, Enabled: true},
				}, false
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), "t-motion-ax-elem", "click OK button", 1)
		if err != nil || res.Status != RunCompleted {
			t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
		}
		if len(prop.proposals) < 2 {
			t.Fatalf("expected 2 proposals, got %d", len(prop.proposals))
		}
		clicked := prop.proposals[1].Action
		if clicked.LeadMS != 0 {
			t.Fatalf("expected LeadMS reset to 0 for element_id target, got %d", clicked.LeadMS)
		}
		if clicked.TargetPoint.X != 260 || clicked.TargetPoint.Y != 240 {
			t.Fatalf("element_id target must stay at AX center (260, 240), got (%.1f, %.1f)", clicked.TargetPoint.X, clicked.TargetPoint.Y)
		}
	})
}
