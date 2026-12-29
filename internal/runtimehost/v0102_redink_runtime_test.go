package runtimehost

import (
	"math"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0102ExtractBootstrapRedInk(t *testing.T) {
	// Nil passes through cleanly.
	got, err := extractBootstrapRedInk(stdinBootstrapPayload{})
	if err != nil || got != nil {
		t.Fatalf("expected (nil, nil), got (%+v, %v)", got, err)
	}

	// Valid annotation returns a deep copy.
	orig := domain.RedInkAnnotation{
		DisplayID:     "disp-main",
		NormalizedROI: domain.Rect{X: 10, Y: 20, Width: 300, Height: 200},
		Strokes: [][]domain.Point{
			{{X: 15, Y: 25}, {X: 280, Y: 190}},
		},
	}
	got, err = extractBootstrapRedInk(stdinBootstrapPayload{RedInk: &orig})
	if err != nil {
		t.Fatalf("extractBootstrapRedInk(valid): %v", err)
	}
	if got == nil || got.DisplayID != "disp-main" || len(got.Strokes) != 1 || len(got.Strokes[0]) != 2 {
		t.Fatalf("unexpected extracted RedInk: %+v", got)
	}
	orig.Strokes[0][0].X = 999
	if got.Strokes[0][0].X != 15 {
		t.Fatalf("expected deep copy, got mutated X=%v", got.Strokes[0][0].X)
	}

	// Invalid annotations fail closed.
	tooManyPts := make([]domain.Point, domain.MaxRedInkTotalPoints+1)
	for i := range tooManyPts {
		tooManyPts[i] = domain.Point{X: 10, Y: 10}
	}
	nineStrokes := make([][]domain.Point, domain.MaxRedInkStrokes+1)
	for i := range nineStrokes {
		nineStrokes[i] = []domain.Point{{X: 10, Y: 10}}
	}
	badCases := []struct {
		name string
		ink  domain.RedInkAnnotation
	}{
		{
			name: "nan_coord",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{{{X: math.NaN(), Y: 10}}},
			},
		},
		{
			name: "out_of_range",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{{{X: 1200, Y: 10}}},
			},
		},
		{
			name: "oversized_strokes",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       nineStrokes,
			},
		},
		{
			name: "oversized_points",
			ink: domain.RedInkAnnotation{
				NormalizedROI: domain.Rect{X: 0, Y: 0, Width: 100, Height: 100},
				Strokes:       [][]domain.Point{tooManyPts},
			},
		},
	}
	for _, tc := range badCases {
		ink := tc.ink
		if res, err := extractBootstrapRedInk(stdinBootstrapPayload{RedInk: &ink}); err == nil || res != nil {
			t.Fatalf("%s: expected (nil, error), got (%+v, %v)", tc.name, res, err)
		}
	}
}

func TestV0102ReadStdinBootstrapRedInk(t *testing.T) {
	validJSON := `{"ticket_path":"/tmp/t.ticket","prompt":"hi","red_ink":{"display_id":"d1","normalized_roi":{"X":10,"Y":20,"Width":100,"Height":100},"strokes":[[{"X":15,"Y":25}]]}}`
	boot, err := readStdinBootstrapForMode(strings.NewReader(validJSON), false)
	if err != nil {
		t.Fatalf("readStdinBootstrapForMode valid red_ink: %v", err)
	}
	if boot.RedInk == nil || boot.RedInk.DisplayID != "d1" || len(boot.RedInk.Strokes) != 1 {
		t.Fatalf("unexpected decoded red_ink: %+v", boot.RedInk)
	}

	unknownFieldJSON := `{"ticket_path":"/tmp/t.ticket","prompt":"hi","red_ink":{"display_id":"d1","extra":1,"normalized_roi":{"X":10,"Y":20,"Width":100,"Height":100},"strokes":[[{"X":15,"Y":25}]]}}`
	if _, err := readStdinBootstrapForMode(strings.NewReader(unknownFieldJSON), false); err == nil {
		t.Fatal("expected unknown field inside red_ink to be rejected fail-closed")
	}
}
