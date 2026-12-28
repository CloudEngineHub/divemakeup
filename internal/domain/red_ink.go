package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxRedInkStrokes bounds the number of freehand strokes in a single annotation.
	MaxRedInkStrokes = 8
	// MaxRedInkTotalPoints bounds the cumulative point count across all strokes.
	MaxRedInkTotalPoints = 256
	// MaxRedInkDisplayIDRunes bounds DisplayID length to prevent oversized IPC payloads.
	MaxRedInkDisplayIDRunes = 128

	redInkNormMax = 1000.0
)

// RedInkAnnotation holds user-drawn freehand circle/box annotations in normalized [0..1000] space.
// Coordinates are strictly validated fail-closed before IPC transmission or in-memory compositing.
type RedInkAnnotation struct {
	DisplayID     string    `json:"display_id,omitempty"`
	NormalizedROI Rect      `json:"normalized_roi"`
	Strokes       [][]Point `json:"strokes"`
}

// Validate enforces fail-closed bounds, finiteness, and UTF-8 hygiene on the annotation.
func (a RedInkAnnotation) Validate() error {
	if !utf8.ValidString(a.DisplayID) {
		return errors.New("red_ink: display_id is not valid UTF-8")
	}
	if utf8.RuneCountInString(a.DisplayID) > MaxRedInkDisplayIDRunes {
		return fmt.Errorf("red_ink: display_id exceeds %d runes", MaxRedInkDisplayIDRunes)
	}
	for _, r := range a.DisplayID {
		if unicode.IsControl(r) {
			return errors.New("red_ink: display_id contains control character")
		}
	}

	if len(a.Strokes) == 0 {
		return errors.New("red_ink: at least one stroke is required")
	}
	if len(a.Strokes) > MaxRedInkStrokes {
		return fmt.Errorf("red_ink: stroke count %d exceeds limit %d", len(a.Strokes), MaxRedInkStrokes)
	}

	totalPoints := 0
	for i, stroke := range a.Strokes {
		if len(stroke) == 0 {
			return fmt.Errorf("red_ink: stroke %d is empty", i)
		}
		totalPoints += len(stroke)
		if totalPoints > MaxRedInkTotalPoints {
			return fmt.Errorf("red_ink: total points exceed limit %d", MaxRedInkTotalPoints)
		}
		for j, pt := range stroke {
			if !pt.Valid() {
				return fmt.Errorf("red_ink: stroke %d point %d is non-finite", i, j)
			}
			if pt.X < 0 || pt.X > redInkNormMax || pt.Y < 0 || pt.Y > redInkNormMax {
				return fmt.Errorf("red_ink: stroke %d point %d out of [0, 1000] bounds", i, j)
			}
		}
	}

	roi := a.NormalizedROI
	if !roi.Valid() {
		return errors.New("red_ink: normalized_roi must be finite with positive width and height")
	}
	if roi.X < 0 || roi.Y < 0 || roi.X+roi.Width > redInkNormMax || roi.Y+roi.Height > redInkNormMax {
		return errors.New("red_ink: normalized_roi out of [0, 1000] bounds")
	}
	return nil
}

// FormatPromptHint formats a structured, bounded ROI hint containing zero untrusted user text.
// Returns an empty string if the annotation fails validation.
func (a RedInkAnnotation) FormatPromptHint() string {
	if a.Validate() != nil {
		return ""
	}
	x := clampRedInkInt(int(math.Round(a.NormalizedROI.X)), 0, 1000)
	y := clampRedInkInt(int(math.Round(a.NormalizedROI.Y)), 0, 1000)
	w := clampRedInkInt(int(math.Round(a.NormalizedROI.Width)), 0, 1000-x)
	h := clampRedInkInt(int(math.Round(a.NormalizedROI.Height)), 0, 1000-y)
	return fmt.Sprintf(
		"[USER_RED_INK_ROI: x=%d,y=%d,w=%d,h=%d (0..1000 normalized; focus on the region circled/boxed in red by the user)]",
		x, y, w, h,
	)
}

// Clone returns a deep copy of the annotation so callers cannot mutate shared stroke slices.
func (a RedInkAnnotation) Clone() RedInkAnnotation {
	out := RedInkAnnotation{
		DisplayID:     a.DisplayID,
		NormalizedROI: a.NormalizedROI,
	}
	if a.Strokes != nil {
		out.Strokes = make([][]Point, len(a.Strokes))
		for i, stroke := range a.Strokes {
			if stroke == nil {
				continue
			}
			cp := make([]Point, len(stroke))
			copy(cp, stroke)
			out.Strokes[i] = cp
		}
	}
	return out
}

// ProjectRedInkToObservation maps single-display [0..1000] red-ink strokes onto the matching
// tile inside obs.Layout.EncodedSize. Returns ok=false for multi-display frames lacking a
// DisplayID, unmatched displays, or invalid tile geometry so ink is never drawn on the wrong monitor.
func ProjectRedInkToObservation(ann RedInkAnnotation, obs ObservationSnapshot) (RedInkAnnotation, bool) {
	if ann.Validate() != nil {
		return RedInkAnnotation{}, false
	}
	dispID := strings.TrimSpace(ann.DisplayID)
	tiles := obs.Layout.Tiles
	if len(tiles) > 1 && dispID == "" {
		return RedInkAnnotation{}, false
	}
	if len(tiles) == 0 {
		if dispID == "" {
			return ann.Clone(), true
		}
		return RedInkAnnotation{}, false
	}

	var (
		tile  DisplayTransform
		found bool
	)
	if dispID != "" {
		for _, candidate := range tiles {
			if candidate.DisplayID == dispID {
				tile = candidate
				found = true
				break
			}
		}
		if !found && len(tiles) == 1 && tiles[0].DisplayID == "" {
			tile = tiles[0]
			found = true
		}
		if !found {
			return RedInkAnnotation{}, false
		}
	} else {
		tile = tiles[0]
	}

	enc := obs.Layout.EncodedSize
	if !enc.Valid() || !tile.TileRect.Valid() {
		return RedInkAnnotation{}, false
	}

	projectedStrokes := make([][]Point, len(ann.Strokes))
	for i, stroke := range ann.Strokes {
		proj := make([]Point, len(stroke))
		for j, pt := range stroke {
			px := tile.TileRect.X + (pt.X/redInkNormMax)*tile.TileRect.Width
			py := tile.TileRect.Y + (pt.Y/redInkNormMax)*tile.TileRect.Height
			ox := px / enc.Width * redInkNormMax
			oy := py / enc.Height * redInkNormMax
			if !finite(ox) || !finite(oy) {
				return RedInkAnnotation{}, false
			}
			proj[j] = Point{
				X: clampRedInkFloat(ox, 0, redInkNormMax),
				Y: clampRedInkFloat(oy, 0, redInkNormMax),
			}
		}
		projectedStrokes[i] = proj
	}

	outDispID := tile.DisplayID
	if outDispID == "" {
		outDispID = dispID
	}
	out := RedInkAnnotation{
		DisplayID:     outDispID,
		NormalizedROI: ComputeRedInkROI(projectedStrokes, 16),
		Strokes:       projectedStrokes,
	}
	if out.Validate() != nil {
		return RedInkAnnotation{}, false
	}
	return out, true
}

// ComputeRedInkROI computes a bounding box around strokes padded by pad units and clamped
// to [0..1000]. Returns a zero Rect when no finite points exist.
func ComputeRedInkROI(strokes [][]Point, pad float64) Rect {
	if !finite(pad) || pad < 0 {
		pad = 0
	}
	found := false
	var minX, minY, maxX, maxY float64
	for _, stroke := range strokes {
		for _, pt := range stroke {
			if !pt.Valid() {
				continue
			}
			x := clampRedInkFloat(pt.X, 0, redInkNormMax)
			y := clampRedInkFloat(pt.Y, 0, redInkNormMax)
			if !found {
				minX, maxX = x, x
				minY, maxY = y, y
				found = true
				continue
			}
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if !found {
		return Rect{}
	}

	x1 := clampRedInkFloat(minX-pad, 0, redInkNormMax)
	y1 := clampRedInkFloat(minY-pad, 0, redInkNormMax)
	x2 := clampRedInkFloat(maxX+pad, 0, redInkNormMax)
	y2 := clampRedInkFloat(maxY+pad, 0, redInkNormMax)

	if x2 <= x1 {
		if x1 < redInkNormMax {
			x2 = clampRedInkFloat(x1+1, 0, redInkNormMax)
		} else {
			x1 = redInkNormMax - 1
		}
	}
	if y2 <= y1 {
		if y1 < redInkNormMax {
			y2 = clampRedInkFloat(y1+1, 0, redInkNormMax)
		} else {
			y1 = redInkNormMax - 1
		}
	}

	w := x2 - x1
	if x1+w > redInkNormMax {
		w = redInkNormMax - x1
	}
	h := y2 - y1
	if y1+h > redInkNormMax {
		h = redInkNormMax - y1
	}
	return Rect{
		X:      x1,
		Y:      y1,
		Width:  w,
		Height: h,
	}
}

func clampRedInkFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampRedInkInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
