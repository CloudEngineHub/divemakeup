package redink

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	maxCompositeDim    = 16384
	maxCompositePixels = 64_000_000
	normMax            = 1000.0
	jpegQuality        = 86
)

var (
	haloInkColor    = color.NRGBA{R: 255, G: 255, B: 255, A: 210}
	primaryInkColor = color.NRGBA{R: 239, G: 68, B: 68, A: 240}
)

// CompositeJPEG validates ann, decodes srcJPEG in memory, renders a two-pass high-contrast
// red-ink overlay (white outer halo + #EF4444 primary stroke), and re-encodes to JPEG
// without ever writing to disk.
func CompositeJPEG(srcJPEG []byte, ann domain.RedInkAnnotation) ([]byte, error) {
	if err := ann.Validate(); err != nil {
		return nil, fmt.Errorf("redink: invalid annotation: %w", err)
	}
	if len(srcJPEG) == 0 {
		return nil, errors.New("redink: empty source JPEG")
	}

	cfg, err := jpeg.DecodeConfig(bytes.NewReader(srcJPEG))
	if err != nil {
		return nil, fmt.Errorf("redink: decode JPEG config: %w", err)
	}
	if err := validateDims(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}

	src, err := jpeg.Decode(bytes.NewReader(srcJPEG))
	if err != nil {
		return nil, fmt.Errorf("redink: decode JPEG: %w", err)
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if err := validateDims(w, h); err != nil {
		return nil, err
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, bounds.Min, draw.Src)

	minDim := float64(min(w, h))
	strokeWidth := math.Max(3.0, math.Round(minDim*0.0035))
	redRadius := strokeWidth / 2.0
	haloRadius := redRadius + 1.5

	// Pass 1: subtle white halo so strokes stay legible over dark terminals and photos.
	drawStrokes(dst, w, h, ann.Strokes, haloRadius, haloInkColor)
	// Pass 2: primary #EF4444 red ink over the halo.
	drawStrokes(dst, w, h, ann.Strokes, redRadius, primaryInkColor)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("redink: encode JPEG: %w", err)
	}
	return buf.Bytes(), nil
}

func validateDims(w, h int) error {
	if w <= 0 || h <= 0 || w > maxCompositeDim || h > maxCompositeDim {
		return fmt.Errorf("redink: image dimensions %dx%d out of bounds", w, h)
	}
	if int64(w)*int64(h) > maxCompositePixels {
		return fmt.Errorf("redink: image pixel count %d exceeds %d", int64(w)*int64(h), maxCompositePixels)
	}
	return nil
}

func drawStrokes(dst *image.RGBA, w, h int, strokes [][]domain.Point, radius float64, col color.NRGBA) {
	maxX := float64(max(0, w-1))
	maxY := float64(max(0, h-1))
	step := math.Max(0.5, radius*0.35)

	for _, stroke := range strokes {
		if len(stroke) == 0 {
			continue
		}
		if len(stroke) == 1 {
			cx := (stroke[0].X / normMax) * maxX
			cy := (stroke[0].Y / normMax) * maxY
			// Slightly enlarge isolated dots so they remain crisp under JPEG 4:2:0 chroma subsampling.
			blendDiscOver(dst, cx, cy, radius+1.5, col)
			continue
		}
		for i := 0; i < len(stroke)-1; i++ {
			x0 := (stroke[i].X / normMax) * maxX
			y0 := (stroke[i].Y / normMax) * maxY
			x1 := (stroke[i+1].X / normMax) * maxX
			y1 := (stroke[i+1].Y / normMax) * maxY
			dist := math.Hypot(x1-x0, y1-y0)
			if dist < 1e-6 {
				blendDiscOver(dst, x0, y0, radius, col)
				continue
			}
			steps := int(math.Ceil(dist / step))
			if steps < 1 {
				steps = 1
			}
			invSteps := 1.0 / float64(steps)
			for s := 0; s <= steps; s++ {
				t := float64(s) * invSteps
				blendDiscOver(dst, x0+(x1-x0)*t, y0+(y1-y0)*t, radius, col)
			}
		}
	}
}

func blendDiscOver(dst *image.RGBA, cx, cy, radius float64, col color.NRGBA) {
	bounds := dst.Bounds()
	outer := radius + 0.5
	minX := max(bounds.Min.X, int(math.Floor(cx-outer)))
	maxX := min(bounds.Max.X-1, int(math.Ceil(cx+outer)))
	minY := max(bounds.Min.Y, int(math.Floor(cy-outer)))
	maxY := min(bounds.Max.Y-1, int(math.Ceil(cy+outer)))
	if minX > maxX || minY > maxY {
		return
	}

	srcA := float64(col.A) / 255.0
	sr := float64(col.R)
	sg := float64(col.G)
	sb := float64(col.B)

	for y := minY; y <= maxY; y++ {
		dy := float64(y) - cy
		for x := minX; x <= maxX; x++ {
			dx := float64(x) - cx
			dist := math.Hypot(dx, dy)
			if dist >= outer {
				continue
			}
			cov := 1.0
			if dist > radius-0.5 {
				cov = outer - dist
			}
			alpha := srcA * cov
			if alpha <= 0 {
				continue
			}
			idx := dst.PixOffset(x, y)
			inv := 1.0 - alpha
			dst.Pix[idx+0] = clampByte(float64(dst.Pix[idx+0])*inv + sr*alpha)
			dst.Pix[idx+1] = clampByte(float64(dst.Pix[idx+1])*inv + sg*alpha)
			dst.Pix[idx+2] = clampByte(float64(dst.Pix[idx+2])*inv + sb*alpha)
			dst.Pix[idx+3] = 255
		}
	}
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}
