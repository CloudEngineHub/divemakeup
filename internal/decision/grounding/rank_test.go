package grounding

import (
	"errors"
	"math"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func testCand(id, name string, src CandidateSource, conf float64, bounds domain.Rect) GroundedCandidate {
	return GroundedCandidate{
		Element: Element{
			ID:      id,
			Role:    "AXButton",
			Name:    name,
			Bounds:  bounds,
			Enabled: true,
		},
		Source:         src,
		BaseConfidence: conf,
	}
}

func TestRankCandidatesFiltersStaleAndCrossWindow(t *testing.T) {
	b := domain.Rect{X: 10, Y: 20, Width: 80, Height: 30}
	fresh := testCand("fresh", "Submit", SourceAX, 0.9, b)
	fresh.WindowID = "win-1"
	fresh.TargetRevision = 5

	staleTop := testCand("stale-top", "Submit", SourceAX, 0.99, b)
	staleTop.WindowID = "win-1"
	staleTop.TargetRevision = 4

	staleEmbedded := testCand("stale-emb", "Submit", SourceAX, 0.99, b)
	staleEmbedded.Element.WindowID = "win-1"
	staleEmbedded.Element.TargetRevision = 3

	otherWinTop := testCand("other-top", "Submit", SourceAX, 0.99, b)
	otherWinTop.WindowID = "win-2"
	otherWinTop.TargetRevision = 5

	otherWinEmbedded := testCand("other-emb", "Submit", SourceAX, 0.99, b)
	otherWinEmbedded.Element.WindowID = "win-3"
	otherWinEmbedded.Element.TargetRevision = 5

	missingRev := testCand("missing-rev", "Submit", SourceAX, 0.99, b)
	missingRev.WindowID = "win-1"
	missingRev.TargetRevision = 0

	missingWin := testCand("missing-win", "Submit", SourceAX, 0.99, b)
	missingWin.WindowID = ""
	missingWin.TargetRevision = 5

	ranked, err := RankCandidates(
		[]GroundedCandidate{staleTop, staleEmbedded, otherWinTop, otherWinEmbedded, missingRev, missingWin, fresh},
		RankOptions{
			ActiveWindowID:       "win-1",
			ActiveTargetRevision: 5,
			TargetQuery:          "Submit",
		},
	)
	if err != nil {
		t.Fatalf("RankCandidates unexpected err: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Candidate.ID != "fresh" {
		t.Fatalf("expected only fresh same-window candidate, got %+v", ranked)
	}
}

func TestRankCandidatesSensitiveFiltering(t *testing.T) {
	b := domain.Rect{X: 10, Y: 20, Width: 100, Height: 30}

	// Sensitive-only without query -> ErrHitTestSensitiveTarget.
	sensTop := testCand("s1", "Password", SourceAX, 0.9, b)
	sensTop.Sensitive = true
	sensEmb := testCand("s2", "PIN", SourceSoM, 0.9, b)
	sensEmb.Element.Sensitive = true
	if _, err := RankCandidates([]GroundedCandidate{sensTop, sensEmb}, RankOptions{}); !errors.Is(err, ErrHitTestSensitiveTarget) {
		t.Fatalf("expected ErrHitTestSensitiveTarget for sensitive-only, got %v", err)
	}

	// Query matching ONLY sensitive candidate even when unrelated non-sensitive candidate exists -> ErrHitTestSensitiveTarget.
	cancel := testCand("c1", "Cancel", SourceAX, 0.9, b)
	if _, err := RankCandidates([]GroundedCandidate{sensTop, cancel}, RankOptions{TargetQuery: "Password"}); !errors.Is(err, ErrHitTestSensitiveTarget) {
		t.Fatalf("expected ErrHitTestSensitiveTarget when all matching candidates are sensitive, got %v", err)
	}

	// Mixed sensitive + non-sensitive matching query -> drops sensitive, returns non-sensitive.
	safeDup := testCand("s-safe", "Password Help", SourceOCR, 0.8, b)
	ranked, err := RankCandidates([]GroundedCandidate{sensTop, safeDup}, RankOptions{TargetQuery: "Password"})
	if err != nil {
		t.Fatalf("mixed sensitive/non-sensitive should not error, got %v", err)
	}
	if len(ranked) != 1 || ranked[0].Candidate.ID != "s-safe" {
		t.Fatalf("expected only non-sensitive candidate, got %+v", ranked)
	}
}

func TestRankCandidatesSourcePriorityAndMatchWeighting(t *testing.T) {
	b := domain.Rect{X: 10, Y: 10, Width: 60, Height: 24}
	cVLM := testCand("vlm", "Save", SourceVLM, 0.8, b)
	cOCR := testCand("ocr", "Save", SourceOCR, 0.8, b)
	cSoM := testCand("som", "Save", SourceSoM, 0.8, b)
	cAX := testCand("ax", "Save", SourceAX, 0.8, b)

	ranked, err := RankCandidates([]GroundedCandidate{cVLM, cOCR, cSoM, cAX}, RankOptions{TargetQuery: "Save"})
	if err != nil {
		t.Fatalf("RankCandidates: %v", err)
	}
	want := []string{"ax", "som", "ocr", "vlm"}
	if len(ranked) != len(want) {
		t.Fatalf("got %d ranked candidates, want %d", len(ranked), len(want))
	}
	for i, w := range want {
		if ranked[i].Candidate.ID != w {
			t.Fatalf("rank[%d] = %s (score=%.4f), want %s (all=%+v)", i, ranked[i].Candidate.ID, ranked[i].Score, w, ranked)
		}
		if i > 0 && ranked[i].Score >= ranked[i-1].Score {
			t.Fatalf("expected strictly descending scores: rank[%d]=%.4f >= rank[%d]=%.4f", i, ranked[i].Score, i-1, ranked[i-1].Score)
		}
	}

	// Exact name match on OCR outranks unrelated AX element.
	otherAX := testCand("ax-other", "Dismiss", SourceAX, 1.0, b)
	rankedMatch, err := RankCandidates([]GroundedCandidate{otherAX, cOCR}, RankOptions{TargetQuery: "Save"})
	if err != nil {
		t.Fatalf("RankCandidates match: %v", err)
	}
	if len(rankedMatch) != 2 || rankedMatch[0].Candidate.ID != "ocr" {
		t.Fatalf("expected exact OCR match to beat unrelated AX, got %+v", rankedMatch)
	}

	// PreferWebContent breaks tie toward web content control.
	chrome := testCand("chrome", "Save", SourceAX, 0.9, b)
	web := testCand("web", "Save", SourceAX, 0.9, b)
	web.InWebContent = true
	rankedWeb, err := RankCandidates([]GroundedCandidate{chrome, web}, RankOptions{TargetQuery: "Save", PreferWebContent: true})
	if err != nil {
		t.Fatalf("RankCandidates web: %v", err)
	}
	if len(rankedWeb) != 2 || rankedWeb[0].Candidate.ID != "web" {
		t.Fatalf("expected web content candidate first, got %+v", rankedWeb)
	}
}

func TestRankCandidatesSpatialHintTieBreak(t *testing.T) {
	left := testCand("left", "Apply", SourceAX, 0.9, domain.Rect{X: 20, Y: 100, Width: 60, Height: 24})
	right := testCand("right", "Apply", SourceAX, 0.9, domain.Rect{X: 300, Y: 100, Width: 60, Height: 24})
	top := testCand("top", "Apply", SourceAX, 0.9, domain.Rect{X: 100, Y: 10, Width: 60, Height: 24})
	bottom := testCand("bottom", "Apply", SourceAX, 0.9, domain.Rect{X: 100, Y: 400, Width: 60, Height: 24})

	rLeft, err := RankCandidates([]GroundedCandidate{right, left}, RankOptions{TargetQuery: "Apply", SpatialHint: SpatialLeft})
	if err != nil || len(rLeft) != 2 || rLeft[0].Candidate.ID != "left" {
		t.Fatalf("SpatialLeft got %+v err=%v", rLeft, err)
	}
	rRight, err := RankCandidates([]GroundedCandidate{left, right}, RankOptions{TargetQuery: "Apply", SpatialHint: SpatialRight})
	if err != nil || len(rRight) != 2 || rRight[0].Candidate.ID != "right" {
		t.Fatalf("SpatialRight got %+v err=%v", rRight, err)
	}
	rTop, err := RankCandidates([]GroundedCandidate{bottom, top}, RankOptions{TargetQuery: "Apply", SpatialHint: SpatialTop})
	if err != nil || len(rTop) != 2 || rTop[0].Candidate.ID != "top" {
		t.Fatalf("SpatialTop got %+v err=%v", rTop, err)
	}
	rBottom, err := RankCandidates([]GroundedCandidate{top, bottom}, RankOptions{TargetQuery: "Apply", SpatialHint: SpatialBottom})
	if err != nil || len(rBottom) != 2 || rBottom[0].Candidate.ID != "bottom" {
		t.Fatalf("SpatialBottom got %+v err=%v", rBottom, err)
	}
	// Implicit spatial hint extracted from TargetQuery.
	rExtracted, err := RankCandidates([]GroundedCandidate{right, left}, RankOptions{TargetQuery: "left Apply"})
	if err != nil || len(rExtracted) != 2 || rExtracted[0].Candidate.ID != "left" {
		t.Fatalf("extracted SpatialLeft got %+v err=%v", rExtracted, err)
	}
}

func TestRankCandidatesRejectsInvalidNonFiniteBounds(t *testing.T) {
	valid := testCand("ok", "OK", SourceAX, 0.9, domain.Rect{X: 10, Y: 10, Width: 50, Height: 20})
	badNaN := testCand("nan", "OK", SourceAX, 1.0, domain.Rect{X: math.NaN(), Y: 10, Width: 50, Height: 20})
	badInf := testCand("inf", "OK", SourceAX, 1.0, domain.Rect{X: 10, Y: math.Inf(1), Width: 50, Height: 20})
	badNegInfW := testCand("neginf", "OK", SourceAX, 1.0, domain.Rect{X: 10, Y: 10, Width: math.Inf(-1), Height: 20})
	badZero := testCand("zero", "OK", SourceAX, 1.0, domain.Rect{X: 10, Y: 10, Width: 0, Height: 20})
	badOverflow := testCand("overflow", "OK", SourceAX, 1.0, domain.Rect{X: math.MaxFloat64, Y: 10, Width: math.MaxFloat64, Height: 20})

	ranked, err := RankCandidates(
		[]GroundedCandidate{badNaN, badInf, badNegInfW, badZero, badOverflow, valid},
		RankOptions{TargetQuery: "OK"},
	)
	if err != nil {
		t.Fatalf("RankCandidates unexpected err: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Candidate.ID != "ok" {
		t.Fatalf("expected only valid finite-bound candidate, got %+v", ranked)
	}
}
