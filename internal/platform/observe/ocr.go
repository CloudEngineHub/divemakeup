package observe

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	defaultMaxOCRBlocks = 256
	maxOCRImageDim      = 8192
)

// ErrNativeOCRUnavailable indicates OS-native offline OCR is unavailable on this platform or installation.
var ErrNativeOCRUnavailable = errors.New("observe: native offline OCR unavailable on this platform")

// OCRBlock represents one recognized text block with pixel bounds in the source image's
// top-left coordinate system ([0..W) x [0..H)).
type OCRBlock struct {
	Text       string
	Bounds     domain.Rect
	Confidence float64
}

// OCROptions configures in-memory OS-native offline OCR execution.
type OCROptions struct {
	Accurate  bool
	MaxBlocks int
}

// RecognizeTextBlocks runs strictly in-memory, offline, OS-native OCR on img without writing
// temporary files or invoking subprocesses. Blocks are validated, clamped to [0..W) x [0..H),
// sorted top-to-bottom left-to-right, and capped at opts.MaxBlocks (default 256).
func RecognizeTextBlocks(ctx context.Context, img *image.RGBA, opts OCROptions) ([]OCRBlock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if img == nil {
		return nil, nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, nil
	}
	if w > maxOCRImageDim || h > maxOCRImageDim {
		return nil, fmt.Errorf("observe: OCR image dimensions %dx%d exceed max %d", w, h, maxOCRImageDim)
	}
	maxBlocks := opts.MaxBlocks
	if maxBlocks <= 0 {
		maxBlocks = defaultMaxOCRBlocks
	}
	opts.MaxBlocks = maxBlocks

	raw, err := recognizeTextBlocksPlatform(ctx, img, opts)
	if err != nil {
		return nil, err
	}
	return normalizeOCRBlocks(raw, w, h, maxBlocks), nil
}

// ConvertVisionNormalizedBox converts a macOS Vision normalized bounding box (bottom-left origin,
// [0..1] coordinates) into top-left pixel coordinates clamped to [0..imgW) x [0..imgH).
// Returns the zero domain.Rect if inputs are invalid, non-finite, or outside the image.
func ConvertVisionNormalizedBox(x, y, w, h float64, imgW, imgH int) domain.Rect {
	if imgW <= 0 || imgH <= 0 {
		return domain.Rect{}
	}
	if !isFiniteFloat(x) || !isFiniteFloat(y) || !isFiniteFloat(w) || !isFiniteFloat(h) {
		return domain.Rect{}
	}
	if w <= 0 || h <= 0 {
		return domain.Rect{}
	}
	fw, fh := float64(imgW), float64(imgH)
	px := x * fw
	py := (1.0 - y - h) * fh
	pw := w * fw
	ph := h * fh
	return clampRectToImage(domain.Rect{X: px, Y: py, Width: pw, Height: ph}, imgW, imgH)
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampRectToImage(r domain.Rect, imgW, imgH int) domain.Rect {
	if imgW <= 0 || imgH <= 0 {
		return domain.Rect{}
	}
	if !isFiniteFloat(r.X) || !isFiniteFloat(r.Y) || !isFiniteFloat(r.Width) || !isFiniteFloat(r.Height) {
		return domain.Rect{}
	}
	if r.Width <= 0 || r.Height <= 0 {
		return domain.Rect{}
	}
	right := r.X + r.Width
	bottom := r.Y + r.Height
	if !isFiniteFloat(right) || !isFiniteFloat(bottom) {
		return domain.Rect{}
	}
	fw, fh := float64(imgW), float64(imgH)
	x0 := max(0.0, min(fw, r.X))
	y0 := max(0.0, min(fh, r.Y))
	x1 := max(0.0, min(fw, right))
	y1 := max(0.0, min(fh, bottom))
	if x1 <= x0 || y1 <= y0 {
		return domain.Rect{}
	}
	out := domain.Rect{
		X:      x0,
		Y:      y0,
		Width:  x1 - x0,
		Height: y1 - y0,
	}
	if !out.Valid() {
		return domain.Rect{}
	}
	return out
}

func normalizeOCRBlocks(blocks []OCRBlock, imgW, imgH, maxBlocks int) []OCRBlock {
	if len(blocks) == 0 || imgW <= 0 || imgH <= 0 {
		return nil
	}
	if maxBlocks <= 0 {
		maxBlocks = defaultMaxOCRBlocks
	}
	out := make([]OCRBlock, 0, min(len(blocks), maxBlocks))
	for _, blk := range blocks {
		text := strings.TrimSpace(blk.Text)
		if text == "" {
			continue
		}
		rect := clampRectToImage(blk.Bounds, imgW, imgH)
		if !rect.Valid() {
			continue
		}
		conf := blk.Confidence
		if !isFiniteFloat(conf) {
			conf = 0
		} else if conf < 0 {
			conf = 0
		} else if conf > 1 {
			conf = 1
		}
		out = append(out, OCRBlock{
			Text:       text,
			Bounds:     rect,
			Confidence: conf,
		})
	}
	slices.SortFunc(out, func(a, b OCRBlock) int {
		switch {
		case a.Bounds.Y < b.Bounds.Y:
			return -1
		case a.Bounds.Y > b.Bounds.Y:
			return 1
		case a.Bounds.X < b.Bounds.X:
			return -1
		case a.Bounds.X > b.Bounds.X:
			return 1
		default:
			return strings.Compare(a.Text, b.Text)
		}
	})
	if len(out) > maxBlocks {
		out = out[:maxBlocks]
	}
	return out
}
