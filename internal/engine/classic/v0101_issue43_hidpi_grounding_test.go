package classic

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"testing"

	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
)

type stubVLMResolver struct {
	pt   domain.Point
	conf float64
}

func (s stubVLMResolver) Resolve(_ context.Context, _ string, _ []byte) (domain.Point, float64, error) {
	return s.pt, s.conf, nil
}

func makeSolidFrameJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 80, B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestV0101Issue43HiDPIGroundingAndInspectUnprojection(t *testing.T) {
	cases := []struct {
		name     string
		goos     string
		physW    float64
		physH    float64
		scale    float64
		encW     float64
		encH     float64
		elemRect domain.Rect
	}{
		{
			name:     "windows_2560x1440_150pct_encoded_1920x1080",
			goos:     "windows",
			physW:    2560,
			physH:    1440,
			scale:    1.5,
			encW:     1920,
			encH:     1080,
			elemRect: domain.Rect{X: 2050, Y: 1125, Width: 200, Height: 100}, // center (2150, 1175)
		},
		{
			name:     "windows_3840x2160_200pct_encoded_1920x1080",
			goos:     "windows",
			physW:    3840,
			physH:    2160,
			scale:    2.0,
			encW:     1920,
			encH:     1080,
			elemRect: domain.Rect{X: 3000, Y: 1600, Width: 200, Height: 100}, // center (3100, 1650)
		},
		{
			name:     "windows_1920x1080_100pct_identity",
			goos:     "windows",
			physW:    1920,
			physH:    1080,
			scale:    1.0,
			encW:     1920,
			encH:     1080,
			elemRect: domain.Rect{X: 1200, Y: 800, Width: 160, Height: 80}, // center (1280, 840)
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logW := math.Round(tc.physW / tc.scale)
			logH := math.Round(tc.physH / tc.scale)
			obs := domain.ObservationSnapshot{
				EncodedJPEG: makeSolidFrameJPEG(t, int(tc.encW), int(tc.encH)),
				ActiveWindow: domain.WindowIdentity{
					WindowID: "win-hidpi",
					Bounds:   domain.Rect{X: tc.elemRect.X - 100, Y: tc.elemRect.Y - 100, Width: tc.elemRect.Width + 200, Height: tc.elemRect.Height + 200},
				},
				Layout: domain.CompositionLayout{
					EncodedSize: domain.Size{Width: tc.encW, Height: tc.encH},
					Tiles: []domain.DisplayTransform{
						{
							DisplayID:          "disp-1",
							Authorized:         true,
							LogicalBounds:      domain.Rect{X: 0, Y: 0, Width: logW, Height: logH},
							PhysicalBounds:     domain.Rect{X: 0, Y: 0, Width: tc.physW, Height: tc.physH},
							UnrotatedPanelSize: domain.Size{Width: tc.physW, Height: tc.physH},
							CropRect:           domain.Rect{X: 0, Y: 0, Width: tc.physW, Height: tc.physH},
							TileRect:           domain.Rect{X: 0, Y: 0, Width: tc.encW, Height: tc.encH},
							ScaleFactor:        tc.scale,
							RotationDegrees:    0,
							IsPrimaryActive:    true,
						},
					},
				},
			}
			els := []grounding.Element{
				{ID: "btn-submit", Role: "Button", Name: "Submit", Bounds: tc.elemRect, Enabled: true},
				{ID: "btn-left", Role: "Button", Name: "Dup", Bounds: domain.Rect{X: 100, Y: 100, Width: 100, Height: 60}, Enabled: true},
				{ID: "btn-right", Role: "Button", Name: "Dup", Bounds: tc.elemRect, Enabled: true},
			}
			wantCenter := els[0].Center()

			// 1. ax_exact: returns exact desktop element center (no downscale truncation).
			gotExact, _, err := resolveGroundedActionPointForOS(context.Background(), nil, grounding.ModeAXThenVLM, "Submit", wantCenter, els, false, obs, tc.goos)
			if err != nil {
				t.Fatalf("ax_exact failed: %v", err)
			}
			if gotExact != wantCenter {
				t.Fatalf("ax_exact got %v, want %v", gotExact, wantCenter)
			}

			// 2. ax_spatial: picks right-most duplicate and returns its exact desktop center.
			gotSpatial, _, err := resolveGroundedActionPointForOS(context.Background(), nil, grounding.ModeAXOnly, "rightmost Dup", domain.Point{}, els, false, obs, tc.goos)
			if err != nil {
				t.Fatalf("ax_spatial failed: %v", err)
			}
			if gotSpatial != wantCenter {
				t.Fatalf("ax_spatial got %v, want %v", gotSpatial, wantCenter)
			}

			// 3. vlm: resolver returns frame pixel coordinates -> unprojected back to desktop pixels.
			frameX := wantCenter.X * (tc.encW / tc.physW)
			frameY := wantCenter.Y * (tc.encH / tc.physH)
			gotVLM, dispID, err := resolveGroundedActionPointForOS(context.Background(), stubVLMResolver{pt: domain.Point{X: frameX, Y: frameY}, conf: 0.9}, grounding.ModeVLMOnly, "Submit", domain.Point{}, els, false, obs, tc.goos)
			if err != nil {
				t.Fatalf("vlm failed: %v", err)
			}
			if dispID != "disp-1" {
				t.Fatalf("vlm dispID = %q, want disp-1", dispID)
			}
			if math.Abs(gotVLM.X-wantCenter.X) > 2.0 || math.Abs(gotVLM.Y-wantCenter.Y) > 2.0 {
				t.Fatalf("vlm got %v, want ~%v", gotVLM, wantCenter)
			}

			// 4. raw: desktop RawPoint is projected into frame space for HitTest and restored verbatim.
			gotRaw, _, err := resolveGroundedActionPointForOS(context.Background(), nil, grounding.ModeAXThenVLM, "Unlisted Label", wantCenter, els, false, obs, tc.goos)
			if err != nil {
				t.Fatalf("raw failed: %v", err)
			}
			if gotRaw != wantCenter {
				t.Fatalf("raw got %v, want %v", gotRaw, wantCenter)
			}

			// 5. inspect 2x crop -> full frame -> desktop coordinates.
			act := domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: frameX, Y: frameY}}
			if err := mapActionFrameToDesktopForOS(&act, obs, tc.goos); err != nil {
				t.Fatalf("mapActionFrameToDesktopForOS failed: %v", err)
			}
			if math.Abs(act.TargetPoint.X-wantCenter.X) > 2.0 || math.Abs(act.TargetPoint.Y-wantCenter.Y) > 2.0 {
				t.Fatalf("inspect unproject got %v, want ~%v", act.TargetPoint, wantCenter)
			}

			// 6. Off-screen RawPoint must not leak unprojected into frame-space HitTest.
			if _, _, err := resolveGroundedActionPointForOS(context.Background(), nil, grounding.ModeAXThenVLM, "Unlisted Label", domain.Point{X: tc.physW + 500, Y: tc.physH + 500}, els, false, obs, tc.goos); err == nil {
				t.Fatal("expected off-screen RawPoint with unlisted target to fail closed")
			}

			// 7. Single-display letterbox Padding must map both AX and VLM coordinates accurately.
			paddedObs := obs
			paddedObs.Layout.Tiles = append([]domain.DisplayTransform(nil), obs.Layout.Tiles...)
			paddedObs.Layout.Tiles[0].Padding = domain.Insets{Left: 120, Right: 120, Top: 60, Bottom: 60}
			contentW := tc.encW - 240
			contentH := tc.encH - 120
			padFX := 120 + (wantCenter.X/tc.physW)*contentW
			padFY := 60 + (wantCenter.Y/tc.physH)*contentH
			gotPadAX, padDispID, err := resolveGroundedActionPointForOS(context.Background(), nil, grounding.ModeAXOnly, "Submit", domain.Point{}, els, false, paddedObs, tc.goos)
			if err != nil {
				t.Fatalf("padded ax_only failed: %v", err)
			}
			if gotPadAX != wantCenter || padDispID != "disp-1" {
				t.Fatalf("padded ax_only got (%v, %q), want (%v, %q)", gotPadAX, padDispID, wantCenter, "disp-1")
			}
			gotPadVLM, _, err := resolveGroundedActionPointForOS(context.Background(), stubVLMResolver{pt: domain.Point{X: padFX, Y: padFY}, conf: 0.9}, grounding.ModeVLMOnly, "Submit", domain.Point{}, els, false, paddedObs, tc.goos)
			if err != nil {
				t.Fatalf("padded vlm failed: %v", err)
			}
			if math.Abs(gotPadVLM.X-wantCenter.X) > 3.0 || math.Abs(gotPadVLM.Y-wantCenter.Y) > 3.0 {
				t.Fatalf("padded vlm got %v, want ~%v", gotPadVLM, wantCenter)
			}
		})
	}
}
