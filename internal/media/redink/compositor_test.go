package redink

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func encodeSolidJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func decodeJPEG(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	return img
}

func absDiff(a, b uint8) int {
	d := int(a) - int(b)
	if d < 0 {
		return -d
	}
	return d
}

func TestCompositeJPEG_RedStrokeAndPreservedPixels(t *testing.T) {
	w, h := 400, 300
	bg := color.RGBA{R: 245, G: 245, B: 245, A: 255}
	src := encodeSolidJPEG(t, w, h, bg)

	strokes := [][]domain.Point{
		{
			{X: 250, Y: 500},
			{X: 750, Y: 500},
		},
	}
	ann := domain.RedInkAnnotation{
		DisplayID:     "disp-1",
		NormalizedROI: domain.ComputeRedInkROI(strokes, 12),
		Strokes:       strokes,
	}

	out, err := CompositeJPEG(src, ann)
	if err != nil {
		t.Fatalf("CompositeJPEG: %v", err)
	}
	img := decodeJPEG(t, out)
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("dimensions mismatch: got %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), w, h)
	}

	// Center of horizontal stroke (x=200, y=150) must be strongly red.
	rc, gc, bc, _ := img.At(200, 150).RGBA()
	r8, g8, b8 := uint8(rc>>8), uint8(gc>>8), uint8(bc>>8)
	if !(r8 > 180 && g8 < 120 && b8 < 120) {
		t.Fatalf("expected strongly red pixel on stroke center, got RGB(%d,%d,%d)", r8, g8, b8)
	}

	// Far-away corner pixel (10, 10) must stay nearly unchanged.
	rf, gf, bf, _ := img.At(10, 10).RGBA()
	if absDiff(uint8(rf>>8), bg.R) > 10 || absDiff(uint8(gf>>8), bg.G) > 10 || absDiff(uint8(bf>>8), bg.B) > 10 {
		t.Fatalf("far-away pixel shifted too much: got RGB(%d,%d,%d), bg=%v", uint8(rf>>8), uint8(gf>>8), uint8(bf>>8), bg)
	}
}

func TestCompositeJPEG_DarkBackgroundHaloContrast(t *testing.T) {
	w, h := 400, 300
	bg := color.RGBA{R: 15, G: 18, B: 22, A: 255}
	src := encodeSolidJPEG(t, w, h, bg)

	strokes := [][]domain.Point{
		{{X: 250, Y: 500}, {X: 750, Y: 500}},
	}
	ann := domain.RedInkAnnotation{
		NormalizedROI: domain.ComputeRedInkROI(strokes, 12),
		Strokes:       strokes,
	}
	out, err := CompositeJPEG(src, ann)
	if err != nil {
		t.Fatalf("CompositeJPEG: %v", err)
	}
	img := decodeJPEG(t, out)

	// Center is red.
	rc, gc, bc, _ := img.At(200, 150).RGBA()
	if !(uint8(rc>>8) > 180 && uint8(gc>>8) < 120 && uint8(bc>>8) < 120) {
		t.Fatalf("expected red center on dark bg, got RGB(%d,%d,%d)", uint8(rc>>8), uint8(gc>>8), uint8(bc>>8))
	}

	// Halo pixels immediately adjacent vertically (offset 2..3px) must be significantly brighter than dark bg.
	foundHalo := false
	for dy := 2; dy <= 3; dy++ {
		hr, hg, hb, _ := img.At(200, 150+dy).RGBA()
		lum := 0.299*float64(hr>>8) + 0.587*float64(hg>>8) + 0.114*float64(hb>>8)
		if lum > 90 {
			foundHalo = true
			break
		}
	}
	if !foundHalo {
		t.Fatal("expected bright white halo contrast adjacent to red stroke on dark background")
	}
}

func TestCompositeJPEG_SinglePointStroke(t *testing.T) {
	w, h := 300, 300
	src := encodeSolidJPEG(t, w, h, color.RGBA{R: 250, G: 250, B: 250, A: 255})
	strokes := [][]domain.Point{{{X: 500, Y: 500}}}
	ann := domain.RedInkAnnotation{
		NormalizedROI: domain.ComputeRedInkROI(strokes, 12),
		Strokes:       strokes,
	}
	out, err := CompositeJPEG(src, ann)
	if err != nil {
		t.Fatalf("CompositeJPEG single point: %v", err)
	}
	img := decodeJPEG(t, out)
	rc, gc, bc, _ := img.At(150, 150).RGBA()
	if !(uint8(rc>>8) > 180 && uint8(gc>>8) < 120 && uint8(bc>>8) < 120) {
		t.Fatalf("expected red dot at center, got RGB(%d,%d,%d)", uint8(rc>>8), uint8(gc>>8), uint8(bc>>8))
	}
}

func TestCompositeJPEG_RejectsInvalidInputsAndOversizedHeader(t *testing.T) {
	src := encodeSolidJPEG(t, 64, 64, color.RGBA{R: 128, G: 128, B: 128, A: 255})
	validStrokes := [][]domain.Point{{{X: 100, Y: 100}, {X: 500, Y: 500}}}
	validAnn := domain.RedInkAnnotation{
		NormalizedROI: domain.ComputeRedInkROI(validStrokes, 12),
		Strokes:       validStrokes,
	}

	// Invalid annotation.
	if _, err := CompositeJPEG(src, domain.RedInkAnnotation{}); err == nil {
		t.Fatal("expected error for invalid annotation")
	}
	// Empty bytes.
	if _, err := CompositeJPEG(nil, validAnn); err == nil {
		t.Fatal("expected error for empty JPEG")
	}
	// Corrupt bytes.
	if _, err := CompositeJPEG([]byte("not a jpeg"), validAnn); err == nil {
		t.Fatal("expected error for corrupt JPEG bytes")
	}
	// Crafted oversized JPEG SOF0 header (20000x20000) must be rejected via DecodeConfig before allocation.
	var hdr bytes.Buffer
	hdr.Write([]byte{0xFF, 0xD8}) // SOI
	hdr.Write([]byte{0xFF, 0xC0}) // SOF0
	_ = binary.Write(&hdr, binary.BigEndian, uint16(11))
	hdr.WriteByte(8)                                        // precision
	_ = binary.Write(&hdr, binary.BigEndian, uint16(20000)) // height
	_ = binary.Write(&hdr, binary.BigEndian, uint16(20000)) // width
	hdr.WriteByte(1)                                        // components
	hdr.Write([]byte{1, 0x11, 0})                           // component spec
	hdr.Write([]byte{0xFF, 0xD9})                           // EOI
	if _, err := CompositeJPEG(hdr.Bytes(), validAnn); err == nil {
		t.Fatal("expected error for oversized JPEG header")
	}

	// NaN annotation point.
	badAnn := validAnn.Clone()
	badAnn.Strokes[0][0].X = math.NaN()
	if _, err := CompositeJPEG(src, badAnn); err == nil {
		t.Fatal("expected error for NaN annotation")
	}
}
