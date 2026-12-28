package observe

import (
	"context"
	"errors"
	"image"
	"math"
	"runtime"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestConvertVisionNormalizedBox(t *testing.T) {
	t.Run("bottom_left_to_top_left", func(t *testing.T) {
		got := ConvertVisionNormalizedBox(0.1, 0.2, 0.3, 0.4, 1000, 500)
		want := domain.Rect{X: 100, Y: 200, Width: 300, Height: 200}
		if math.Abs(got.X-want.X) > 1e-6 || math.Abs(got.Y-want.Y) > 1e-6 ||
			math.Abs(got.Width-want.Width) > 1e-6 || math.Abs(got.Height-want.Height) > 1e-6 {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("clamps_out_of_range", func(t *testing.T) {
		got := ConvertVisionNormalizedBox(-0.2, -0.1, 1.5, 1.3, 200, 100)
		want := domain.Rect{X: 0, Y: 0, Width: 200, Height: 100}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("invalid_inputs_return_zero", func(t *testing.T) {
		cases := []struct {
			x, y, w, h float64
			iw, ih     int
		}{
			{0.1, 0.1, 0, 0.2, 100, 100},
			{0.1, 0.1, 0.2, -0.1, 100, 100},
			{math.NaN(), 0.1, 0.2, 0.2, 100, 100},
			{0.1, math.Inf(1), 0.2, 0.2, 100, 100},
			{0.1, 0.1, 0.2, 0.2, 0, 100},
			{1.2, 0.1, 0.2, 0.2, 100, 100},
		}
		for i, tc := range cases {
			if got := ConvertVisionNormalizedBox(tc.x, tc.y, tc.w, tc.h, tc.iw, tc.ih); got.Valid() {
				t.Fatalf("case %d: expected invalid zero rect, got %+v", i, got)
			}
		}
	})
}

func TestNormalizeOCRBlocks(t *testing.T) {
	in := []OCRBlock{
		{Text: "  second ", Bounds: domain.Rect{X: 50, Y: 10, Width: 40, Height: 20}, Confidence: 1.5},
		{Text: "first", Bounds: domain.Rect{X: -5, Y: 10, Width: 20, Height: 20}, Confidence: -0.2},
		{Text: "lower", Bounds: domain.Rect{X: 0, Y: 80, Width: 150, Height: 50}, Confidence: math.NaN()},
		{Text: "   ", Bounds: domain.Rect{X: 1, Y: 1, Width: 10, Height: 10}, Confidence: 0.9},
		{Text: "nanbox", Bounds: domain.Rect{X: math.NaN(), Y: 1, Width: 10, Height: 10}, Confidence: 0.9},
		{Text: "outside", Bounds: domain.Rect{X: 200, Y: 10, Width: 10, Height: 10}, Confidence: 0.9},
	}
	got := normalizeOCRBlocks(in, 100, 100, 2)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Text != "first" || got[0].Bounds != (domain.Rect{X: 0, Y: 10, Width: 15, Height: 20}) || got[0].Confidence != 0 {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Text != "second" || got[1].Bounds != (domain.Rect{X: 50, Y: 10, Width: 40, Height: 20}) || got[1].Confidence != 1 {
		t.Fatalf("got[1] = %+v", got[1])
	}

	all := normalizeOCRBlocks(in, 100, 100, 0)
	if len(all) != 3 {
		t.Fatalf("len(all) = %d, want 3: %+v", len(all), all)
	}
	if all[2].Text != "lower" || all[2].Bounds != (domain.Rect{X: 0, Y: 80, Width: 100, Height: 20}) || all[2].Confidence != 0 {
		t.Fatalf("all[2] = %+v", all[2])
	}
}

func TestRecognizeTextBlocksGuardsAndPlatform(t *testing.T) {
	ctx := context.Background()
	if blocks, err := RecognizeTextBlocks(ctx, nil, OCROptions{}); err != nil || blocks != nil {
		t.Fatalf("nil image: got (%+v, %v), want (nil, nil)", blocks, err)
	}
	if blocks, err := RecognizeTextBlocks(ctx, image.NewRGBA(image.Rectangle{}), OCROptions{}); err != nil || blocks != nil {
		t.Fatalf("empty image: got (%+v, %v), want (nil, nil)", blocks, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := RecognizeTextBlocks(canceled, image.NewRGBA(image.Rect(0, 0, 10, 10)), OCROptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: got %v, want context.Canceled", err)
	}
	if runtime.GOOS == "linux" {
		if _, err := RecognizeTextBlocks(ctx, image.NewRGBA(image.Rect(0, 0, 32, 32)), OCROptions{}); !errors.Is(err, ErrNativeOCRUnavailable) {
			t.Fatalf("linux OCR: got %v, want ErrNativeOCRUnavailable", err)
		}
	}
}

func TestCaptureLockedWindowNonNativeStub(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("non-darwin/non-windows stub test")
	}
	obs := New(Options{})
	defer obs.Close()

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := obs.CaptureLockedWindow(canceled, "123"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: got %v, want context.Canceled", err)
	}
	if _, _, err := obs.CaptureLockedWindow(context.Background(), "123"); !errors.Is(err, ErrSingleWindowCaptureUnsupported) {
		t.Fatalf("stub CaptureLockedWindow: got %v, want ErrSingleWindowCaptureUnsupported", err)
	}
}
