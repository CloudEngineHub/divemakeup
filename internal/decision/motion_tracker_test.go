package decision

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func makeSolidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		off := y * img.Stride
		for x := 0; x < w; x++ {
			img.Pix[off] = c.R
			img.Pix[off+1] = c.G
			img.Pix[off+2] = c.B
			img.Pix[off+3] = c.A
			off += 4
		}
	}
	return img
}

func drawCircleRGBA(img *image.RGBA, cx, cy, radius int, c color.RGBA) {
	b := img.Bounds()
	r2 := radius * radius
	for y := cy - radius; y <= cy+radius; y++ {
		if y < b.Min.Y || y >= b.Max.Y {
			continue
		}
		dy := y - cy
		for x := cx - radius; x <= cx+radius; x++ {
			if x < b.Min.X || x >= b.Max.X {
				continue
			}
			dx := x - cx
			if dx*dx+dy*dy <= r2 {
				img.SetRGBA(x, y, c)
			}
		}
	}
}

func assembleSheet2x2(frames []*image.RGBA, dividerPx int, withPipBadge bool) *image.RGBA {
	fw, fh := frames[0].Bounds().Dx(), frames[0].Bounds().Dy()
	sheetW := fw*2 + dividerPx
	sheetH := fh*2 + dividerPx
	sheet := makeSolidRGBA(sheetW, sheetH, color.RGBA{R: 15, G: 23, B: 42, A: 255})
	if dividerPx > 0 {
		div := color.RGBA{R: 255, G: 255, B: 255, A: 255}
		for y := 0; y < sheetH; y++ {
			for dx := 0; dx < dividerPx; dx++ {
				sheet.SetRGBA(fw+dx, y, div)
			}
		}
		for x := 0; x < sheetW; x++ {
			for dy := 0; dy < dividerPx; dy++ {
				sheet.SetRGBA(x, fh+dy, div)
			}
		}
	}
	for idx, src := range frames {
		if idx >= 4 {
			break
		}
		ox := (idx % 2) * (fw + dividerPx)
		oy := (idx / 2) * (fh + dividerPx)
		for y := 0; y < fh; y++ {
			for x := 0; x < fw; x++ {
				sheet.SetRGBA(ox+x, oy+y, src.RGBAAt(x, y))
			}
		}
		if withPipBadge {
			badgeBG := color.RGBA{R: 15, G: 23, B: 42, A: 255}
			badgeFG := color.RGBA{R: 250, G: 204, B: 21, A: 255}
			for by := 4; by < 20; by++ {
				for bx := 4; bx < 8+idx*10+8; bx++ {
					sheet.SetRGBA(ox+bx, oy+by, badgeBG)
				}
			}
			for pip := 0; pip <= idx; pip++ {
				for py := 8; py < 16; py++ {
					for px := 8 + pip*10; px < 14+pip*10; px++ {
						sheet.SetRGBA(ox+px, oy+py, badgeFG)
					}
				}
			}
		}
	}
	return sheet
}

func TestTrackMotionBetweenFramesHorizontalAndDiagonal(t *testing.T) {
	const w, h = 640, 480
	bg := color.RGBA{R: 235, G: 238, B: 242, A: 255}
	cup := color.RGBA{R: 210, G: 60, B: 45, A: 255}
	dt := 250 * time.Millisecond

	t.Run("horizontal non-overlapping", func(t *testing.T) {
		prev := makeSolidRGBA(w, h, bg)
		curr := makeSolidRGBA(w, h, bg)
		drawCircleRGBA(prev, 200, 240, 32, cup)
		drawCircleRGBA(curr, 320, 240, 32, cup) // +120px in 250ms => +480 px/s

		tracks := TrackMotionBetweenFrames(prev, curr, dt, DefaultMotionTrackOptions())
		if len(tracks) != 1 {
			t.Fatalf("expected 1 track, got %d: %+v", len(tracks), tracks)
		}
		tr := tracks[0]
		if tr.ID != 1 {
			t.Fatalf("expected track ID 1, got %d", tr.ID)
		}
		if math.Abs(tr.VX-480) > 60 {
			t.Fatalf("expected VX near +480 px/s, got %.1f", tr.VX)
		}
		if math.Abs(tr.VY) > 30 {
			t.Fatalf("expected VY near 0, got %.1f", tr.VY)
		}
		if math.Abs(tr.Position.X-320) > 20 || math.Abs(tr.Position.Y-240) > 20 {
			t.Fatalf("unexpected current position: %+v", tr.Position)
		}
		pred := tr.PredictAt(250 * time.Millisecond)
		if math.Abs(pred.X-440) > 35 || math.Abs(pred.Y-240) > 25 {
			t.Fatalf("expected PredictAt(250ms) near (440,240), got %+v", pred)
		}
	})

	t.Run("diagonal overlapping small displacement", func(t *testing.T) {
		prev := makeSolidRGBA(w, h, bg)
		curr := makeSolidRGBA(w, h, bg)
		drawCircleRGBA(prev, 220, 300, 60, cup)
		drawCircleRGBA(curr, 260, 260, 60, cup) // (+40,-40)px in 250ms => (+160,-160)px/s (overlapping!)

		tracks := TrackMotionBetweenFrames(prev, curr, dt, DefaultMotionTrackOptions())
		if len(tracks) != 1 {
			t.Fatalf("expected 1 track, got %d: %+v", len(tracks), tracks)
		}
		tr := tracks[0]
		if tr.VX <= 0 || tr.VY >= 0 {
			t.Fatalf("expected (+VX,-VY), got (%.1f, %.1f)", tr.VX, tr.VY)
		}
		if math.Abs(tr.VX-160) > 55 || math.Abs(tr.VY+160) > 55 {
			t.Fatalf("expected velocity near (+160,-160) px/s, got (%.1f, %.1f)", tr.VX, tr.VY)
		}
		pred := tr.PredictAt(250 * time.Millisecond)
		if math.Abs(pred.X-300) > 35 || math.Abs(pred.Y-220) > 35 {
			t.Fatalf("expected PredictAt(250ms) near (300,220), got %+v", pred)
		}
	})

	t.Run("large solid overlapping object preserves sign", func(t *testing.T) {
		prev := makeSolidRGBA(w, h, color.RGBA{R: 20, G: 24, B: 30, A: 255})
		curr := makeSolidRGBA(w, h, color.RGBA{R: 20, G: 24, B: 30, A: 255})
		box := color.RGBA{R: 230, G: 230, B: 230, A: 255}
		for y := 100; y < 380; y++ {
			for x := 140; x < 420; x++ {
				prev.SetRGBA(x, y, box)
			}
			for x := 180; x < 460; x++ {
				curr.SetRGBA(x, y, box)
			}
		}
		tracks := TrackMotionBetweenFrames(prev, curr, 250*time.Millisecond, DefaultMotionTrackOptions())
		if len(tracks) != 1 {
			t.Fatalf("expected 1 track for large shifted box, got %d: %+v", len(tracks), tracks)
		}
		if math.Abs(tracks[0].VX-160) > 65 || math.Abs(tracks[0].VY) > 30 {
			t.Fatalf("expected velocity near (+160,0) px/s, got (%.1f, %.1f)", tracks[0].VX, tracks[0].VY)
		}
	})

	t.Run("isoluminant red circle on matched gray background", func(t *testing.T) {
		gray := color.RGBA{R: 76, G: 76, B: 76, A: 255}
		red := color.RGBA{R: 255, G: 0, B: 0, A: 255}
		prev := makeSolidRGBA(w, h, gray)
		curr := makeSolidRGBA(w, h, gray)
		drawCircleRGBA(prev, 180, 240, 28, red)
		drawCircleRGBA(curr, 300, 240, 28, red)

		tracks := TrackMotionBetweenFrames(prev, curr, dt, DefaultMotionTrackOptions())
		if len(tracks) != 1 || math.Abs(tracks[0].VX-480) > 70 {
			t.Fatalf("expected isoluminant red track near +480 px/s, got %+v", tracks)
		}
	})
}

func TestTrackMotionBetweenFramesStaticGlobalShiftAndGuards(t *testing.T) {
	const w, h = 320, 240
	light := color.RGBA{R: 240, G: 240, B: 240, A: 255}
	dark := color.RGBA{R: 24, G: 28, B: 36, A: 255}
	dt := 200 * time.Millisecond

	frameA := makeSolidRGBA(w, h, light)
	drawCircleRGBA(frameA, 120, 120, 24, color.RGBA{R: 40, G: 90, B: 220, A: 255})
	if tracks := TrackMotionBetweenFrames(frameA, frameA, dt, DefaultMotionTrackOptions()); len(tracks) != 0 {
		t.Fatalf("expected 0 tracks for static frames, got %+v", tracks)
	}

	// Full-screen theme flip exceeds GlobalShiftRatio.
	themeFlipped := makeSolidRGBA(w, h, dark)
	if tracks := TrackMotionBetweenFrames(frameA, themeFlipped, dt, DefaultMotionTrackOptions()); len(tracks) != 0 {
		t.Fatalf("expected 0 tracks for theme flip, got %+v", tracks)
	}

	// Global scroll shifting > 60% of textured bands.
	scrollA := makeSolidRGBA(w, h, light)
	scrollB := makeSolidRGBA(w, h, light)
	for y := 0; y < h; y++ {
		if (y/20)%2 == 0 {
			for x := 0; x < w; x++ {
				scrollA.SetRGBA(x, y, dark)
			}
		} else {
			for x := 0; x < w; x++ {
				scrollB.SetRGBA(x, y, dark)
			}
		}
	}
	if tracks := TrackMotionBetweenFrames(scrollA, scrollB, dt, DefaultMotionTrackOptions()); len(tracks) != 0 {
		t.Fatalf("expected 0 tracks for full-screen scroll, got %+v", tracks)
	}

	// Guard checks: nil, mismatched bounds, empty bounds, non-positive dt.
	if TrackMotionBetweenFrames(nil, frameA, dt, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for nil prev")
	}
	if TrackMotionBetweenFrames(frameA, nil, dt, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for nil curr")
	}
	if TrackMotionBetweenFrames(frameA, makeSolidRGBA(w+10, h, light), dt, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for mismatched bounds")
	}
	if TrackMotionBetweenFrames(image.NewRGBA(image.Rectangle{}), image.NewRGBA(image.Rectangle{}), dt, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for empty bounds")
	}
	if TrackMotionBetweenFrames(frameA, frameA, 0, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for zero dt")
	}
	if TrackMotionBetweenFrames(frameA, frameA, -time.Second, DefaultMotionTrackOptions()) != nil {
		t.Fatal("expected nil for negative dt")
	}
}

func TestTrackMotionContactSheet2x2(t *testing.T) {
	const fullW, fullH = 1280, 720
	const qw, qh = 320, 200
	bg := color.RGBA{R: 235, G: 240, B: 245, A: 255}
	ball := color.RGBA{R: 220, G: 50, B: 47, A: 255}
	totalSpan := 1500 * time.Millisecond // 3 steps of 500ms

	// Ball moves in full-frame coords from (240,200) -> (480,272) -> (720,344) -> (960,416):
	// velocity = (+480, +144) px/s in 1280x720 space.
	frames := make([]*image.RGBA, 4)
	fullPositions := [][2]float64{
		{240, 200},
		{480, 272},
		{720, 344},
		{960, 416},
	}
	for i, pos := range fullPositions {
		img := makeSolidRGBA(qw, qh, bg)
		qx := int(math.Round(pos[0] * float64(qw) / float64(fullW)))
		qy := int(math.Round(pos[1] * float64(qh) / float64(fullH)))
		drawCircleRGBA(img, qx, qy, 12, ball)
		frames[i] = img
	}

	for _, tc := range []struct {
		name      string
		dividerPx int
		withBadge bool
	}{
		{name: "exact quadrants with pip badge", dividerPx: 0, withBadge: true},
		{name: "hairline divider", dividerPx: 2, withBadge: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sheet := assembleSheet2x2(frames, tc.dividerPx, tc.withBadge)
			tracks := TrackMotionContactSheet2x2(sheet, totalSpan, fullW, fullH)
			if len(tracks) != 1 {
				t.Fatalf("expected 1 track, got %d: %+v", len(tracks), tracks)
			}
			tr := tracks[0]
			if tr.FrameWidth != fullW || tr.FrameHeight != fullH {
				t.Fatalf("expected frame size %dx%d, got %dx%d", fullW, fullH, tr.FrameWidth, tr.FrameHeight)
			}
			if math.Abs(tr.VX-480) > 80 || math.Abs(tr.VY-144) > 55 {
				t.Fatalf("expected velocity near (+480,+144) px/s, got (%.1f, %.1f)", tr.VX, tr.VY)
			}
			if math.Abs(tr.Position.X-960) > 50 || math.Abs(tr.Position.Y-416) > 40 {
				t.Fatalf("expected latest position near (960,416), got %+v", tr.Position)
			}
			if tr.Confidence < 0.75 {
				t.Fatalf("expected multi-step boosted confidence >= 0.75, got %.2f", tr.Confidence)
			}
		})
	}

	// Trailing empty slate quadrants (2-frame contact sheet) should still track cleanly.
	twoFrameSheet := assembleSheet2x2(frames[:2], 0, true)
	tracks2 := TrackMotionContactSheet2x2(twoFrameSheet, 500*time.Millisecond, fullW, fullH)
	if len(tracks2) != 1 {
		t.Fatalf("expected 1 track from 2-frame sheet, got %d: %+v", len(tracks2), tracks2)
	}
	if math.Abs(tracks2[0].VX-480) > 90 || math.Abs(tracks2[0].VY-144) > 65 {
		t.Fatalf("unexpected 2-frame sheet velocity: (%.1f, %.1f)", tracks2[0].VX, tracks2[0].VY)
	}
}

func TestFormatMotionTracksForPromptAndPredictAtSafety(t *testing.T) {
	if got := FormatMotionTracksForPrompt(nil); got != "" {
		t.Fatalf("expected empty prompt string for nil tracks, got %q", got)
	}
	if got := FormatMotionTracksForPrompt([]MotionTrack{}); got != "" {
		t.Fatalf("expected empty prompt string for empty tracks, got %q", got)
	}

	tr := MotionTrack{
		ID:          1,
		Position:    domain.Point{X: 412, Y: 300},
		VX:          280,
		VY:          -15,
		Speed:       math.Hypot(280, -15),
		AreaCells:   4,
		Confidence:  0.85,
		FrameWidth:  1280,
		FrameHeight: 720,
	}
	got := FormatMotionTracksForPrompt([]MotionTrack{tr})
	want := "[MOTION_TRACKS]\ntrack#1 pos=(412,300) vel=(+280,-15)px/s pred_250ms=(482,296) pred_500ms=(552,292) conf=0.85"
	if got != want {
		t.Fatalf("prompt mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// Edge clamping.
	edge := MotionTrack{
		Position:    domain.Point{X: 1200, Y: 20},
		VX:          500,
		VY:          -300,
		FrameWidth:  1280,
		FrameHeight: 720,
	}
	pEdge := edge.PredictAt(time.Second)
	if pEdge.X != 1279 || pEdge.Y != 0 {
		t.Fatalf("expected clamped edge (1279,0), got %+v", pEdge)
	}

	// NaN/Inf safety.
	nanTrack := MotionTrack{
		Position:    domain.Point{X: math.NaN(), Y: math.Inf(1)},
		VX:          math.Inf(1),
		VY:          math.NaN(),
		Confidence:  math.NaN(),
		FrameWidth:  640,
		FrameHeight: 480,
	}
	pSafe := nanTrack.PredictAt(time.Duration(math.MaxInt64))
	if !pSafe.Valid() || pSafe.X != 0 || pSafe.Y != 0 {
		t.Fatalf("expected finite safe fallback (0,0), got %+v", pSafe)
	}
	formatted := FormatMotionTracksForPrompt([]MotionTrack{nanTrack})
	if strings.Contains(formatted, "NaN") || strings.Contains(formatted, "Inf") {
		t.Fatalf("formatted prompt leaked non-finite value: %q", formatted)
	}
}

func TestTrackMotionMultipleObjectsAndMaxTracksCap(t *testing.T) {
	const w, h = 640, 480
	bg := color.RGBA{R: 235, G: 238, B: 242, A: 255}
	prev := makeSolidRGBA(w, h, bg)
	curr := makeSolidRGBA(w, h, bg)

	// Two distinctly colored balls moving in opposite horizontal directions.
	red := color.RGBA{R: 220, G: 50, B: 45, A: 255}
	blue := color.RGBA{R: 35, G: 95, B: 220, A: 255}
	drawCircleRGBA(prev, 140, 140, 26, red)
	drawCircleRGBA(curr, 240, 140, 26, red) // +100px => +400 px/s
	drawCircleRGBA(prev, 500, 340, 26, blue)
	drawCircleRGBA(curr, 400, 340, 26, blue) // -100px => -400 px/s

	tracks := TrackMotionBetweenFrames(prev, curr, 250*time.Millisecond, DefaultMotionTrackOptions())
	if len(tracks) != 2 {
		t.Fatalf("expected 2 tracks, got %d: %+v", len(tracks), tracks)
	}
	var sawRight, sawLeft bool
	for _, tr := range tracks {
		if tr.VX > 250 {
			sawRight = true
		}
		if tr.VX < -250 {
			sawLeft = true
		}
	}
	if !sawRight || !sawLeft {
		t.Fatalf("expected opposite horizontal tracks, got %+v", tracks)
	}

	opts := DefaultMotionTrackOptions()
	opts.MaxTracks = 1
	capped := TrackMotionBetweenFrames(prev, curr, 250*time.Millisecond, opts)
	if len(capped) != 1 || capped[0].ID != 1 {
		t.Fatalf("expected MaxTracks=1 cap with ID=1, got %+v", capped)
	}
}
