package classic

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
)

type funcVLMResolver struct {
	fn func(ctx context.Context, target string, frameJPEG []byte) (domain.Point, float64, error)
}

func (f funcVLMResolver) Resolve(ctx context.Context, target string, frameJPEG []byte) (domain.Point, float64, error) {
	return f.fn(ctx, target, frameJPEG)
}

type v0102SnapObs struct {
	snaps []domain.ObservationSnapshot
	idx   int
}

func (o *v0102SnapObs) Displays(context.Context) ([]domain.DisplayInfo, error) { return nil, nil }
func (o *v0102SnapObs) ActiveWindow(context.Context, int) (domain.WindowIdentity, error) {
	if len(o.snaps) > 0 {
		return o.snaps[0].ActiveWindow, nil
	}
	return domain.WindowIdentity{}, nil
}
func (o *v0102SnapObs) Capture(_ context.Context, _ ports.CaptureRequest) (domain.ObservationSnapshot, error) {
	if len(o.snaps) == 0 {
		return domain.ObservationSnapshot{}, nil
	}
	i := o.idx
	if i >= len(o.snaps) {
		i = len(o.snaps) - 1
	}
	o.idx++
	return o.snaps[i], nil
}

func makeV0102TestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeSampleRedInk(displayID string) domain.RedInkAnnotation {
	strokes := [][]domain.Point{
		{
			{X: 200, Y: 200},
			{X: 500, Y: 200},
			{X: 500, Y: 500},
			{X: 200, Y: 500},
			{X: 200, Y: 200},
		},
	}
	return domain.RedInkAnnotation{
		DisplayID:     displayID,
		NormalizedROI: domain.ComputeRedInkROI(strokes, 10),
		Strokes:       strokes,
	}
}

func countRedInkPixels(t *testing.T, data []byte) int {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	b := img.Bounds()
	redCount := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if (r>>8) > 180 && (g>>8) < 110 && (bl>>8) < 110 {
				redCount++
			}
		}
	}
	return redCount
}

func TestV0102FormatAXElementsTableWebTag(t *testing.T) {
	els := []grounding.Element{
		{
			ID:           "el-1",
			Role:         "AXTextField",
			Name:         "Address",
			Bounds:       domain.Rect{X: 100, Y: 40, Width: 300, Height: 30},
			Focused:      false,
			InWebContent: false,
		},
		{
			ID:           "el-2",
			Role:         "AXTextField",
			Name:         "Search",
			Bounds:       domain.Rect{X: 200, Y: 220, Width: 260, Height: 36},
			Focused:      true,
			InWebContent: true,
		},
	}
	got := FormatAXElementsTable(els)
	wantNonWeb := `  [1] role="AXTextField" name="Address" center=(250,55) focused=false` + "\n"
	wantWeb := `  [2] role="AXTextField" name="Search" center=(330,238) focused=true [web]` + "\n"
	if !strings.Contains(got, wantNonWeb) {
		t.Fatalf("non-web element line mismatch; got:\n%s", got)
	}
	if !strings.Contains(got, wantWeb) {
		t.Fatalf("web element line missing [web] tag; got:\n%s", got)
	}
}

func TestV0102RedInkTurn1CompositingAndIsolation(t *testing.T) {
	cleanJPEG := makeV0102TestJPEG(t, 400, 300, color.RGBA{R: 230, G: 230, B: 230, A: 255})
	cleanCopy := append([]byte(nil), cleanJPEG...)
	ann := makeSampleRedInk("disp-1")

	makeObs := func(dispID string) domain.ObservationSnapshot {
		return domain.ObservationSnapshot{
			ObservationID:   "obs-1",
			DisplayRevision: 1,
			TargetRevision:  1,
			ActiveWindow:    domain.WindowIdentity{WindowID: "win-1", PID: 101, ProcessStartUnixNano: 1, Integrity: domain.IntegrityMedium, AppID: "com.apple.TextEdit", Title: "Notes"},
			EncodedJPEG:     cleanCopy,
			Layout: domain.CompositionLayout{
				EncodedSize: domain.Size{Width: 400, Height: 300},
				Tiles: []domain.DisplayTransform{
					{
						DisplayID:          dispID,
						Authorized:         true,
						TileRect:           domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
						UnrotatedPanelSize: domain.Size{Width: 400, Height: 300},
						CropRect:           domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
						LogicalBounds:      domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
						PhysicalBounds:     domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
						ScaleFactor:        1.0,
					},
				},
			},
		}
	}

	var sawStep1JPEG, sawStep2JPEG []byte
	var sawStep1Hint, sawStep2Hint string
	calls := 0
	planner := funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
		calls++
		if calls == 1 {
			sawStep1JPEG = append([]byte(nil), req.Observation.EncodedJPEG...)
			sawStep1Hint = req.AdvisoryHint
			return PlanDecision{
				Action:  &domain.Action{Kind: domain.ActionWait, WaitMS: 10, Summary: "wait"},
				Summary: "wait",
			}, nil
		}
		sawStep2JPEG = append([]byte(nil), req.Observation.EncodedJPEG...)
		sawStep2Hint = req.AdvisoryHint
		return PlanDecision{Done: true, Summary: "done"}, nil
	}}

	obs := &v0102SnapObs{snaps: []domain.ObservationSnapshot{makeObs("disp-1"), makeObs("disp-1"), makeObs("disp-1")}}
	prop := &v078Proposer{}
	eng, err := NewEngine(Config{
		SessionID: "sess-redink-1",
		ShareMode: domain.ShareFollowActive,
		Observer:  obs,
		Proposer:  prop,
		Planner:   planner,
		RedInk:    &ann,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	res, err := eng.Run(context.Background(), "t-redink", "click what I circled", 1)
	if err != nil || res.Status != RunCompleted {
		t.Fatalf("Run failed: res=%+v err=%v", res, err)
	}
	if !bytes.Equal(cleanCopy, cleanJPEG) {
		t.Fatal("before.EncodedJPEG was mutated in-place by red-ink compositing")
	}
	if countRedInkPixels(t, sawStep1JPEG) == 0 {
		t.Fatal("expected Turn-1 planner JPEG to contain composited red-ink pixels")
	}
	if !strings.Contains(sawStep1Hint, "[USER_RED_INK_ROI:") {
		t.Fatalf("expected Turn-1 AdvisoryHint to include red-ink ROI hint, got %q", sawStep1Hint)
	}
	if countRedInkPixels(t, sawStep2JPEG) != 0 {
		t.Fatal("expected Turn-2 planner JPEG to remain clean without red-ink strokes")
	}
	if strings.Contains(sawStep2Hint, "[USER_RED_INK_ROI:") {
		t.Fatalf("expected Turn-2 AdvisoryHint to omit red-ink ROI hint, got %q", sawStep2Hint)
	}

	// Verify display mismatch skips both compositing and hint, and emits red_ink_skipped diagnostic.
	var mismatchJPEG []byte
	var mismatchHint string
	var mismatchEvents []string
	engMismatch, err := NewEngine(Config{
		SessionID: "sess-redink-mismatch",
		ShareMode: domain.ShareFollowActive,
		Observer:  &v0102SnapObs{snaps: []domain.ObservationSnapshot{makeObs("disp-2")}},
		Proposer:  &v078Proposer{},
		OnProgress: func(stage string, _ int, detail string) {
			mismatchEvents = append(mismatchEvents, stage+":"+detail)
		},
		Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			mismatchJPEG = append([]byte(nil), req.Observation.EncodedJPEG...)
			mismatchHint = req.AdvisoryHint
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
		RedInk: &ann,
	})
	if err != nil {
		t.Fatalf("NewEngine mismatch: %v", err)
	}
	if _, err := engMismatch.Run(context.Background(), "t-redink-mismatch", "check", 1); err != nil {
		t.Fatalf("mismatch Run: %v", err)
	}
	if countRedInkPixels(t, mismatchJPEG) != 0 {
		t.Fatal("mismatched display must not receive red-ink pixels")
	}
	if strings.Contains(mismatchHint, "[USER_RED_INK_ROI:") {
		t.Fatalf("mismatched display must not receive red-ink prompt hint, got %q", mismatchHint)
	}
	if !strings.Contains(mismatchHint, "red-ink annotation could not be projected") {
		t.Fatalf("mismatched display should receive red-ink skipped advisory note, got %q", mismatchHint)
	}
	sawSkippedEvent := false
	for _, ev := range mismatchEvents {
		if ev == "planning:red_ink_skipped" {
			sawSkippedEvent = true
			break
		}
	}
	if !sawSkippedEvent {
		t.Fatalf("expected planning:red_ink_skipped progress event, got %v", mismatchEvents)
	}

	// Verify multi-tile composition projects DisplayID-scoped RedInk onto the matching tile
	// and rejects multi-tile frames lacking a DisplayID.
	multiObs := makeObs("disp-1")
	multiObs.Layout.EncodedSize = domain.Size{Width: 800, Height: 300}
	multiObs.Layout.Tiles = append(multiObs.Layout.Tiles, domain.DisplayTransform{
		DisplayID:          "disp-2",
		Authorized:         true,
		TileRect:           domain.Rect{X: 400, Y: 0, Width: 400, Height: 300},
		UnrotatedPanelSize: domain.Size{Width: 400, Height: 300},
		CropRect:           domain.Rect{X: 0, Y: 0, Width: 400, Height: 300},
		LogicalBounds:      domain.Rect{X: 400, Y: 0, Width: 400, Height: 300},
		PhysicalBounds:     domain.Rect{X: 400, Y: 0, Width: 400, Height: 300},
		ScaleFactor:        1.0,
	})
	if projected, ok := domain.ProjectRedInkToObservation(ann, multiObs); !ok || projected.NormalizedROI.X >= 500 {
		t.Fatalf("expected multi-display projection onto left tile disp-1, got ok=%v roi=%+v", ok, projected.NormalizedROI)
	}
	emptyDispAnn := ann
	emptyDispAnn.DisplayID = ""
	if _, ok := domain.ProjectRedInkToObservation(emptyDispAnn, multiObs); ok {
		t.Fatal("multi-display composition with empty RedInk.DisplayID must fail closed")
	}

	// Verify Turn-1 L2 VLMGrounder receives the red-ink-annotated image without mutating stepBefore,
	// while Turn-2 receives the clean un-inked frame.
	var grounderRedPerCall []int
	gPlanCalls := 0
	engGround, err := NewEngine(Config{
		SessionID:     "sess-redink-grounder",
		ShareMode:     domain.ShareFollowActive,
		GroundingMode: grounding.ModeAXThenVLM,
		Observer:      &v0102SnapObs{snaps: []domain.ObservationSnapshot{makeObs("disp-1"), makeObs("disp-1"), makeObs("disp-1"), makeObs("disp-1")}},
		Proposer:      &v078Proposer{},
		VLMGrounder: funcVLMResolver{fn: func(_ context.Context, _ string, frameJPEG []byte) (domain.Point, float64, error) {
			grounderRedPerCall = append(grounderRedPerCall, countRedInkPixels(t, frameJPEG))
			return domain.Point{X: 120, Y: 100}, 0.9, nil
		}},
		Planner: funcPlanner{fn: func(_ context.Context, _ PlanRequest) (PlanDecision, error) {
			gPlanCalls++
			if gPlanCalls <= 2 {
				return PlanDecision{
					Action:  &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 120, Y: 100}, Summary: "Click circled item"},
					Summary: "Click circled item",
				}, nil
			}
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
		RedInk: &ann,
	})
	if err != nil {
		t.Fatalf("NewEngine grounder: %v", err)
	}
	if _, err := engGround.Run(context.Background(), "t-redink-ground", "click circled", 1); err != nil {
		t.Fatalf("grounder Run: %v", err)
	}
	if len(grounderRedPerCall) < 2 {
		t.Fatalf("expected at least 2 VLMGrounder calls (Turn-1 & Turn-2), got %v", grounderRedPerCall)
	}
	if grounderRedPerCall[0] == 0 {
		t.Fatalf("expected Turn-1 VLMGrounder to see red-ink JPEG, got per-call red pixels %v", grounderRedPerCall)
	}
	if grounderRedPerCall[1] != 0 {
		t.Fatalf("expected Turn-2 VLMGrounder to see clean JPEG without red ink, got per-call red pixels %v", grounderRedPerCall)
	}
	if !bytes.Equal(cleanCopy, cleanJPEG) {
		t.Fatal("cleanCopy was mutated by VLMGrounder red-ink pass-through")
	}

	// Verify MaxImageBytesPerTask byte cap prevents oversized composited image replacement.
	var cappedJPEG []byte
	var cappedHint string
	engCap, err := NewEngine(Config{
		SessionID:            "sess-redink-cap",
		ShareMode:            domain.ShareFollowActive,
		Observer:             &v0102SnapObs{snaps: []domain.ObservationSnapshot{makeObs("disp-1")}},
		Proposer:             &v078Proposer{},
		MaxImageBytesPerTask: base64EncodedBytes(int64(len(cleanJPEG))),
		Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			cappedJPEG = append([]byte(nil), req.Observation.EncodedJPEG...)
			cappedHint = req.AdvisoryHint
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
		RedInk: &ann,
	})
	if err != nil {
		t.Fatalf("NewEngine cap: %v", err)
	}
	if _, err := engCap.Run(context.Background(), "t-redink-cap", "check", 1); err != nil {
		t.Fatalf("cap Run: %v", err)
	}
	if countRedInkPixels(t, cappedJPEG) != 0 {
		t.Fatal("expected byte-capped turn to skip red-ink replacement when composited JPEG exceeds cap")
	}
	if strings.Contains(cappedHint, "[USER_RED_INK_ROI:") {
		t.Fatalf("expected byte-capped turn to omit red-ink hint, got %q", cappedHint)
	}
}

func TestV0102DynamicAppPlaybookInVolatileAdvisory(t *testing.T) {
	browserObs := domain.ObservationSnapshot{
		ObservationID: "obs-browser",
		ActiveWindow:  domain.WindowIdentity{WindowID: "w-chrome", PID: 200, ProcessStartUnixNano: 1, Integrity: domain.IntegrityMedium, AppID: "com.google.Chrome", Title: "Google Chrome"},
		EncodedJPEG:   makeV0102TestJPEG(t, 200, 150, color.RGBA{R: 255, G: 255, B: 255, A: 255}),
	}
	var gotReq PlanRequest
	eng, err := NewEngine(Config{
		SessionID: "sess-playbook",
		ShareMode: domain.ShareFollowActive,
		Observer:  &v0102SnapObs{snaps: []domain.ObservationSnapshot{browserObs}},
		Proposer:  &v078Proposer{},
		AXSnapshotFn: func(_ context.Context, _ int) ([]grounding.Element, bool) {
			return []grounding.Element{
				{ID: "el-1", Role: "AXButton", Name: "Search", Bounds: domain.Rect{X: 20, Y: 20, Width: 80, Height: 30}, Enabled: true, InWebContent: true},
			}, false
		},
		Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			gotReq = req
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if _, err := eng.Run(context.Background(), "t-pb", "find docs", 1); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(gotReq.AdvisoryHint, "[APP_HINT:BROWSER]") {
		t.Fatalf("expected [APP_HINT:BROWSER] in volatile AdvisoryHint, got %q", gotReq.AdvisoryHint)
	}
	userPrompt := buildUserPromptText(gotReq)
	staticIdx := strings.Index(userPrompt, "Goal: find docs")
	hintIdx := strings.Index(userPrompt, "Harness Advisory:")
	if staticIdx < 0 || hintIdx <= staticIdx {
		t.Fatalf("expected dynamic hint after task-static prefix, got prompt:\n%s", userPrompt)
	}

	// Empty AX tree produces [APP_HINT:VISUAL_ONLY].
	var visHint string
	engVis, _ := NewEngine(Config{
		SessionID: "sess-playbook-vis",
		ShareMode: domain.ShareFollowActive,
		Observer:  &v0102SnapObs{snaps: []domain.ObservationSnapshot{browserObs}},
		Proposer:  &v078Proposer{},
		Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			visHint = req.AdvisoryHint
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
	})
	if _, err := engVis.Run(context.Background(), "t-pb-vis", "play", 1); err != nil {
		t.Fatalf("Run visual-only: %v", err)
	}
	if !strings.Contains(visHint, "[APP_HINT:VISUAL_ONLY]") {
		t.Fatalf("expected [APP_HINT:VISUAL_ONLY], got %q", visHint)
	}
}

func TestV0102AddressBarIntentAndLocalAXSnapping(t *testing.T) {
	if !isAddressBarNavigationIntent("focus the address bar", domain.Action{}) {
		t.Fatal("expected address bar intent true")
	}
	if !isAddressBarNavigationIntent("打开地址栏", domain.Action{}) {
		t.Fatal("expected 中文地址栏 intent true")
	}
	if !isAddressBarNavigationIntent("go to https://example.com", domain.Action{}) {
		t.Fatal("expected https:// intent true")
	}
	if isAddressBarNavigationIntent("search shoes in page", domain.Action{Summary: "Click Search"}) {
		t.Fatal("expected in-page search NOT to be address bar navigation")
	}
	if isAddressBarNavigationIntent("Open https://example.com and search shoes", domain.Action{Summary: "Click Search"}) {
		t.Fatal("multi-step URL goal must keep preferWeb=true on subsequent in-page Click Search action")
	}
	if !isAddressBarNavigationIntent("Open https://example.com and search shoes", domain.Action{Summary: "Focus address bar"}) {
		t.Fatal("explicit address bar action must still match address bar navigation intent")
	}
	if !isAddressBarNavigationIntent("search docs", domain.Action{Text: "https://example.com"}) {
		t.Fatal("action text containing URL must match address bar navigation intent")
	}

	// Default classic loop (GroundingMode == "") snaps nearby click to unique web control in browser.
	omnibox := grounding.Element{ID: "el-1", Role: "AXTextField", Name: "Search", Bounds: domain.Rect{X: 200, Y: 50, Width: 200, Height: 30}, Enabled: true, InWebContent: false}
	webSearch := grounding.Element{ID: "el-2", Role: "AXTextField", Name: "Search", Bounds: domain.Rect{X: 200, Y: 70, Width: 200, Height: 30}, Enabled: true, InWebContent: true}
	browserObs := domain.ObservationSnapshot{
		ObservationID: "obs-snap",
		ActiveWindow:  domain.WindowIdentity{WindowID: "w-chrome", PID: 300, ProcessStartUnixNano: 1, Integrity: domain.IntegrityMedium, AppID: "com.google.Chrome", Title: "Google Chrome"},
		EncodedJPEG:   makeV0102TestJPEG(t, 800, 600, color.RGBA{R: 240, G: 240, B: 240, A: 255}),
	}
	prop := &v078Proposer{}
	calls := 0
	eng, err := NewEngine(Config{
		SessionID: "sess-snap-default",
		ShareMode: domain.ShareFollowActive,
		Observer:  &v0102SnapObs{snaps: []domain.ObservationSnapshot{browserObs, browserObs}},
		Proposer:  prop,
		AXSnapshotFn: func(_ context.Context, _ int) ([]grounding.Element, bool) {
			return []grounding.Element{omnibox, webSearch}, false
		},
		Planner: funcPlanner{fn: func(_ context.Context, _ PlanRequest) (PlanDecision, error) {
			calls++
			if calls == 1 {
				return PlanDecision{
					Action:  &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 295, Y: 105}, Summary: "Click Search"},
					Summary: "Click Search",
				}, nil
			}
			return PlanDecision{Done: true, Summary: "done"}, nil
		}},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if _, err := eng.Run(context.Background(), "t-snap", "search docs on page", 1); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(prop.actions) != 1 {
		t.Fatalf("expected 1 proposed action, got %d", len(prop.actions))
	}
	want := webSearch.Center()
	if prop.actions[0].TargetPoint != want {
		t.Fatalf("expected snapped web center %+v, got %+v", want, prop.actions[0].TargetPoint)
	}

	// GroundingMode == "ax_only" MUST NEVER run heuristic snapping (fail closed).
	propOnly := &v078Proposer{}
	engOnly, err := NewEngine(Config{
		SessionID:     "sess-snap-axonly",
		ShareMode:     domain.ShareFollowActive,
		GroundingMode: grounding.ModeAXOnly,
		Observer:      &v0102SnapObs{snaps: []domain.ObservationSnapshot{browserObs}},
		Proposer:      propOnly,
		AXSnapshotFn: func(_ context.Context, _ int) ([]grounding.Element, bool) {
			return []grounding.Element{omnibox, webSearch}, false
		},
		Planner: funcPlanner{fn: func(_ context.Context, _ PlanRequest) (PlanDecision, error) {
			return PlanDecision{
				Action:  &domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 295, Y: 105}, Summary: "Search"},
				Summary: "Search",
			}, nil
		}},
	})
	if err != nil {
		t.Fatalf("NewEngine ax_only: %v", err)
	}
	resOnly, err := engOnly.Run(context.Background(), "t-snap-axonly", "search docs", 1)
	if err == nil && resOnly.Status == RunCompleted {
		t.Fatalf("expected ax_only with ambiguous web/chrome controls to fail closed, got res=%+v", resOnly)
	}

	// GroundingMode == "ax_then_vlm" propagates PreferWebContent to ResolveTarget.
	gotPt, _, src, err := resolveGroundedActionPointWithWebPref(
		context.Background(),
		nil,
		grounding.ModeAXThenVLM,
		"Search",
		domain.Point{X: 300, Y: 85},
		[]grounding.Element{omnibox, webSearch},
		false,
		browserObs,
		"darwin",
		true,
	)
	if err != nil || src != "ax_exact" || gotPt != webSearch.Center() {
		t.Fatalf("expected ax_exact web match %+v, got pt=%+v src=%q err=%v", webSearch.Center(), gotPt, src, err)
	}

	// HiDPI scaling: Windows 200% (3840x2160 physical -> 1920x1080 frame).
	// Offset of 140 physical px = 70 frame px (<= 80px DefaultLocalAXSnapRadiusPx).
	winObs := domain.ObservationSnapshot{
		Layout: domain.CompositionLayout{
			EncodedSize: domain.Size{Width: 1920, Height: 1080},
			Tiles: []domain.DisplayTransform{
				{
					DisplayID:          "win-disp-1",
					Authorized:         true,
					TileRect:           domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
					UnrotatedPanelSize: domain.Size{Width: 3840, Height: 2160},
					CropRect:           domain.Rect{X: 0, Y: 0, Width: 3840, Height: 2160},
					LogicalBounds:      domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
					PhysicalBounds:     domain.Rect{X: 0, Y: 0, Width: 3840, Height: 2160},
					ScaleFactor:        2.0,
				},
			},
		},
	}
	submitHiDPI := grounding.Element{ID: "el-7", Role: "Button", Name: "Submit", Bounds: domain.Rect{X: 1000, Y: 1000, Width: 200, Height: 80}, Enabled: true}
	snappedPt, snapDispID, ok := snapActionPointToUniqueLocalAX(
		domain.Point{X: 1100, Y: 1180}, // center Y=1040 + 140 physical px (= 70 frame px)
		"Click Submit",
		[]grounding.Element{submitHiDPI},
		winObs,
		"windows",
		false,
	)
	if !ok || snappedPt != submitHiDPI.Center() || snapDispID != "win-disp-1" {
		t.Fatalf("HiDPI snap failed: ok=%v pt=%+v disp=%q want=%+v", ok, snappedPt, snapDispID, submitHiDPI.Center())
	}
}

func TestV0102OpenSettingsMicroCommandsAndCompactVerb(t *testing.T) {
	cases := []struct {
		goal      string
		wantTopic string
		wantRisk  domain.ActionRisk
	}{
		{"@open_settings wifi", "settings.wifi", domain.RiskL1LowImpact},
		{"@open_settings settings.bluetooth", "settings.bluetooth", domain.RiskL1LowImpact},
		{"@open_settings firewall", "settings.firewall", domain.RiskL3HighRisk},
		{`@open_settings "proxy"`, "settings.proxy", domain.RiskL3HighRisk},
		{"打开蓝牙设置", "settings.bluetooth", domain.RiskL1LowImpact},
		{"open wifi settings", "settings.wifi", domain.RiskL1LowImpact},
		{"open firewall settings", "settings.firewall", domain.RiskL3HighRisk},
		{"打开防火墙设置", "settings.firewall", domain.RiskL3HighRisk},
		{"打开 settings.wifi", "settings.wifi", domain.RiskL1LowImpact},
		{"open settings.proxy", "settings.proxy", domain.RiskL3HighRisk},
		{"请帮我打开蓝牙设置。", "settings.bluetooth", domain.RiskL1LowImpact},
	}
	for _, tc := range cases {
		act, _, ok := MatchDesktopMicroCommand(tc.goal, "darwin")
		if !ok {
			t.Fatalf("expected %q to match open_settings micro-command", tc.goal)
		}
		if act.Kind != domain.ActionOpenApp || act.Text != tc.wantTopic || act.BaseRisk != tc.wantRisk {
			t.Fatalf("%q: got act=%+v, want kind=open_app topic=%q risk=%v", tc.goal, act, tc.wantTopic, tc.wantRisk)
		}
	}

	rejects := []string{
		"@open_settings",
		"@open_settings evil",
		"@open_settings settings.evil",
		"@open_settings wifi;id",
		"open settings.evil",
		"打开 settings.unknown",
		"open settings",
		"打开设置",
	}
	for _, bad := range rejects {
		if act, _, ok := MatchDesktopMicroCommand(bad, "darwin"); ok {
			t.Fatalf("expected %q to be rejected (must NOT fall back to URL), got %+v", bad, act)
		}
	}

	// Compact verb parser in wire.go.
	decWifi, err := ParsePlanJSON(`@open_settings wifi`)
	if err != nil || decWifi.Action == nil || decWifi.Action.Kind != domain.ActionOpenApp || decWifi.Action.Text != "settings.wifi" || decWifi.Action.BaseRisk != domain.RiskL1LowImpact {
		t.Fatalf("compact @open_settings wifi failed: dec=%+v err=%v", decWifi, err)
	}
	decFW, err := ParsePlanJSON(`@open_settings "settings.firewall"`)
	if err != nil || decFW.Action == nil || decFW.Action.Kind != domain.ActionOpenApp || decFW.Action.Text != "settings.firewall" || decFW.Action.BaseRisk != domain.RiskL3HighRisk {
		t.Fatalf("compact @open_settings firewall failed: dec=%+v err=%v", decFW, err)
	}
	if _, err := ParsePlanJSON(`@open_settings evil`); err == nil || !IsRecoverableSchemaError(err) {
		t.Fatalf("expected recoverable SchemaValidationError for @open_settings evil, got %v", err)
	}

	// End-to-end Engine.Run zero-LLM execution for high-risk settings phrase.
	llmCalls := 0
	var sawRisk domain.ActionRisk
	prop := &v078Proposer{
		onCall: func(_ int, p domain.ActionProposal) (domain.ActionResult, error) {
			sawRisk = p.Action.BaseRisk
			return domain.ActionResult{
				ActionID:         p.ActionID,
				Epoch:            p.Epoch,
				Outcome:          domain.OutcomeNotStarted,
				ApprovalRequired: true,
				ChallengeID:      "chal-fw-1",
			}, nil
		},
	}
	eng, err := NewEngine(Config{
		SessionID: "sess-settings-micro",
		ShareMode: domain.ShareFollowActive,
		Observer:  &v078Obs{},
		Proposer:  prop,
		Planner: funcPlanner{fn: func(_ context.Context, _ PlanRequest) (PlanDecision, error) {
			llmCalls++
			return PlanDecision{Done: true}, nil
		}},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	res, err := eng.Run(context.Background(), "t-fw", "open firewall settings", 1)
	if err != nil || res.Status != RunPausedApproval || res.ChallengeID != "chal-fw-1" {
		t.Fatalf("expected approval pause for firewall settings, got res=%+v err=%v", res, err)
	}
	if llmCalls != 0 || sawRisk != domain.RiskL3HighRisk {
		t.Fatalf("expected 0 LLM calls and L3 risk floor, got llmCalls=%d risk=%v", llmCalls, sawRisk)
	}
}
