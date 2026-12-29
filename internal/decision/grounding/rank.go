package grounding

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// CandidateSource identifies the grounding producer for a ranked UI candidate.
type CandidateSource string

const (
	SourceAX  CandidateSource = "ax"
	SourceOCR CandidateSource = "ocr"
	SourceSoM CandidateSource = "som"
	SourceVLM CandidateSource = "vlm"
)

const (
	rankSourceBlendWeight     = 0.65
	rankConfidenceBlendWeight = 0.35
	rankMatchExactBonus       = 0.60
	rankMatchPrefixBonus      = 0.40
	rankMatchSubstringBonus   = 0.25
	rankWebContentBonus       = 0.10
	rankSpatialHintMaxBonus   = 0.20
	rankScoreTieEpsilon       = 1e-12
)

// GroundedCandidate wraps a UI Element with provenance, confidence, and optional freshness overrides.
// Keeping this in internal/decision/grounding preserves Pure-Go Core Gate 2c.
type GroundedCandidate struct {
	Element
	Source         CandidateSource `json:"source"`
	BaseConfidence float64         `json:"base_confidence"`
	WindowID       string          `json:"window_id,omitempty"`
	TargetRevision uint64          `json:"target_revision,omitempty"`
	Sensitive      bool            `json:"sensitive,omitempty"`
}

func (c GroundedCandidate) effectiveWindowID() string {
	if w := strings.TrimSpace(c.WindowID); w != "" {
		return w
	}
	return strings.TrimSpace(c.Element.WindowID)
}

func (c GroundedCandidate) effectiveTargetRevision() uint64 {
	if c.TargetRevision > 0 {
		return c.TargetRevision
	}
	return c.Element.TargetRevision
}

func (c GroundedCandidate) effectiveSensitive() bool {
	return c.Sensitive || c.Element.Sensitive
}

// RankOptions configures filtering and scoring for multi-source candidate ranking.
type RankOptions struct {
	ActiveWindowID       string      `json:"active_window_id,omitempty"`
	ActiveTargetRevision uint64      `json:"active_target_revision,omitempty"`
	SpatialHint          SpatialHint `json:"spatial_hint,omitempty"`
	PreferWebContent     bool        `json:"prefer_web_content,omitempty"`
	TargetQuery          string      `json:"target_query,omitempty"`
}

// RankedCandidate pairs a surviving non-sensitive candidate with its deterministic composite score.
type RankedCandidate struct {
	Candidate GroundedCandidate `json:"candidate"`
	Score     float64           `json:"score"`
	Reason    string            `json:"reason,omitempty"`
}

type queryMatchKind uint8

const (
	queryMatchNone queryMatchKind = iota
	queryMatchSubstring
	queryMatchPrefix
	queryMatchExact
)

func (m queryMatchKind) label() string {
	switch m {
	case queryMatchExact:
		return "exact"
	case queryMatchPrefix:
		return "prefix"
	case queryMatchSubstring:
		return "substring"
	default:
		return "none"
	}
}

func (m queryMatchKind) bonus() float64 {
	switch m {
	case queryMatchExact:
		return rankMatchExactBonus
	case queryMatchPrefix:
		return rankMatchPrefixBonus
	case queryMatchSubstring:
		return rankMatchSubstringBonus
	default:
		return 0
	}
}

type candidateEntry struct {
	cand       GroundedCandidate
	source     CandidateSource
	sourcePrio int
	sourceWt   float64
	conf       float64
	match      queryMatchKind
	area       float64
	centerX    float64
	centerY    float64
}

func normalizeCandidateSource(src CandidateSource) (norm CandidateSource, prio int, weight float64) {
	norm = CandidateSource(strings.ToLower(strings.TrimSpace(string(src))))
	switch norm {
	case SourceAX:
		return norm, 4, 1.00
	case SourceSoM:
		return norm, 3, 0.80
	case SourceOCR:
		return norm, 2, 0.60
	case SourceVLM:
		return norm, 1, 0.40
	default:
		return norm, 0, 0.20
	}
}

func classifyCandidateQueryMatch(el Element, query string) queryMatchKind {
	if query == "" {
		return queryMatchNone
	}
	lowerQuery := strings.ToLower(query)
	normName := strings.ToLower(normalizeSnapLabel(el.Name))
	if normName != "" {
		if normName == lowerQuery {
			return queryMatchExact
		}
		if strings.HasPrefix(normName, lowerQuery) {
			return queryMatchPrefix
		}
		if strings.Contains(normName, lowerQuery) {
			return queryMatchSubstring
		}
	}
	if wantParent, wantName, ok := splitParentQualifiedTarget(query); ok {
		if strings.EqualFold(normalizeSnapLabel(el.ParentTitle), wantParent) &&
			strings.EqualFold(normalizeSnapLabel(el.Name), wantName) {
			return queryMatchExact
		}
	}
	return queryMatchNone
}

// RankCandidates deterministically filters and ranks UI candidates across AX, SoM, OCR, and VLM sources.
//   - Drops candidates with invalid/non-finite bounds, stale TargetRevision, or mismatched WindowID.
//   - Fails closed with ErrHitTestSensitiveTarget if all matching surviving candidates are sensitive;
//     otherwise drops sensitive candidates before scoring.
//   - Computes a composite score blending source priority (AX > SoM > OCR > VLM), confidence,
//     target name match, optional web-content preference, and optional spatial hint bonus.
func RankCandidates(cands []GroundedCandidate, opts RankOptions) ([]RankedCandidate, error) {
	if len(cands) == 0 {
		return nil, nil
	}

	activeWin := strings.TrimSpace(opts.ActiveWindowID)
	activeRev := opts.ActiveTargetRevision

	query := normalizeSnapLabel(ParseTargetName(opts.TargetQuery))
	hint := opts.SpatialHint
	if hint == SpatialNone && query != "" {
		if clean, extracted := ExtractSpatialHint(query); extracted != SpatialNone && clean != "" {
			query = normalizeSnapLabel(clean)
			hint = extracted
		}
	}
	hasQuery := query != ""

	entries := make([]candidateEntry, 0, len(cands))
	totalSensitive := 0
	totalNonSensitive := 0
	matchedSensitive := 0
	matchedNonSensitive := 0

	for _, c := range cands {
		if !c.Bounds.Valid() {
			continue
		}
		center := c.Center()
		if !isFinitePoint(center) {
			continue
		}
		area := c.Bounds.Width * c.Bounds.Height
		if math.IsNaN(area) || math.IsInf(area, 0) || area <= 0 {
			continue
		}

		candRev := c.effectiveTargetRevision()
		if activeRev > 0 && candRev > 0 && candRev != activeRev {
			continue
		}
		candWin := c.effectiveWindowID()
		if activeWin != "" && candWin != "" && candWin != activeWin {
			continue
		}

		match := classifyCandidateQueryMatch(c.Element, query)
		if c.effectiveSensitive() {
			totalSensitive++
			if hasQuery && match != queryMatchNone {
				matchedSensitive++
			}
			continue
		}
		totalNonSensitive++
		if hasQuery && match != queryMatchNone {
			matchedNonSensitive++
		}

		normSrc, prio, wt := normalizeCandidateSource(c.Source)
		conf := c.BaseConfidence
		if math.IsNaN(conf) || math.IsInf(conf, 0) {
			conf = 0
		} else {
			conf = clampFloat(conf, 0, 1)
		}

		cp := c
		cp.Source = normSrc
		cp.BaseConfidence = conf
		cp.WindowID = candWin
		cp.TargetRevision = candRev
		cp.Element.WindowID = candWin
		cp.Element.TargetRevision = candRev

		entries = append(entries, candidateEntry{
			cand:       cp,
			source:     normSrc,
			sourcePrio: prio,
			sourceWt:   wt,
			conf:       conf,
			match:      match,
			area:       area,
			centerX:    center.X,
			centerY:    center.Y,
		})
	}

	if hasQuery {
		if matchedSensitive > 0 && matchedNonSensitive == 0 {
			return nil, ErrHitTestSensitiveTarget
		}
	} else if totalSensitive > 0 && totalNonSensitive == 0 {
		return nil, ErrHitTestSensitiveTarget
	}

	if len(entries) == 0 {
		return nil, nil
	}

	minX, maxX := entries[0].centerX, entries[0].centerX
	minY, maxY := entries[0].centerY, entries[0].centerY
	for i := 1; i < len(entries); i++ {
		if entries[i].centerX < minX {
			minX = entries[i].centerX
		}
		if entries[i].centerX > maxX {
			maxX = entries[i].centerX
		}
		if entries[i].centerY < minY {
			minY = entries[i].centerY
		}
		if entries[i].centerY > maxY {
			maxY = entries[i].centerY
		}
	}

	spanX := maxX - minX
	spanY := maxY - minY

	out := make([]RankedCandidate, 0, len(entries))
	for _, e := range entries {
		score := rankSourceBlendWeight*e.sourceWt + rankConfidenceBlendWeight*e.conf + e.match.bonus()
		webBoost := false
		if opts.PreferWebContent && e.cand.InWebContent {
			score += rankWebContentBonus
			webBoost = true
		}

		spatialBonus := 0.0
		switch hint {
		case SpatialLeft:
			if spanX > 0 {
				spatialBonus = rankSpatialHintMaxBonus * (maxX - e.centerX) / spanX
			}
		case SpatialRight:
			if spanX > 0 {
				spatialBonus = rankSpatialHintMaxBonus * (e.centerX - minX) / spanX
			}
		case SpatialTop:
			if spanY > 0 {
				spatialBonus = rankSpatialHintMaxBonus * (maxY - e.centerY) / spanY
			}
		case SpatialBottom:
			if spanY > 0 {
				spatialBonus = rankSpatialHintMaxBonus * (e.centerY - minY) / spanY
			}
		}
		score += spatialBonus
		if math.IsNaN(score) || math.IsInf(score, 0) {
			continue
		}

		var reasonParts []string
		srcLabel := string(e.source)
		if srcLabel == "" {
			srcLabel = "unknown"
		}
		reasonParts = append(reasonParts, fmt.Sprintf("source=%s", srcLabel))
		if hasQuery {
			reasonParts = append(reasonParts, fmt.Sprintf("match=%s", e.match.label()))
		}
		if webBoost {
			reasonParts = append(reasonParts, "web=true")
		}
		if hint != SpatialNone && spatialBonus > 0 {
			reasonParts = append(reasonParts, fmt.Sprintf("spatial=%s", hint))
		}

		out = append(out, RankedCandidate{
			Candidate: e.cand,
			Score:     score,
			Reason:    strings.Join(reasonParts, " "),
		})
	}

	// Build a lookup from candidate slice index via parallel metadata slice for deterministic sorting.
	// Since RankedCandidate does not embed area/priority directly, sort indices and materialize in order.
	type sortRow struct {
		ranked RankedCandidate
		entry  candidateEntry
	}
	rows := make([]sortRow, len(out))
	for i := range out {
		rows[i] = sortRow{ranked: out[i], entry: entries[i]}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if diff := a.ranked.Score - b.ranked.Score; math.Abs(diff) > rankScoreTieEpsilon {
			return diff > 0
		}
		if a.entry.sourcePrio != b.entry.sourcePrio {
			return a.entry.sourcePrio > b.entry.sourcePrio
		}
		if diff := a.entry.conf - b.entry.conf; math.Abs(diff) > rankScoreTieEpsilon {
			return diff > 0
		}
		if a.entry.cand.Enabled != b.entry.cand.Enabled {
			return a.entry.cand.Enabled
		}
		if a.entry.cand.Focused != b.entry.cand.Focused {
			return a.entry.cand.Focused
		}
		if a.entry.cand.InWebContent != b.entry.cand.InWebContent {
			return a.entry.cand.InWebContent
		}
		if diff := a.entry.area - b.entry.area; math.Abs(diff) > rankScoreTieEpsilon {
			return diff < 0
		}
		if a.entry.cand.ID != b.entry.cand.ID {
			return a.entry.cand.ID < b.entry.cand.ID
		}
		if a.entry.cand.Name != b.entry.cand.Name {
			return a.entry.cand.Name < b.entry.cand.Name
		}
		if a.entry.cand.Role != b.entry.cand.Role {
			return a.entry.cand.Role < b.entry.cand.Role
		}
		if a.entry.cand.Bounds.Y != b.entry.cand.Bounds.Y {
			return a.entry.cand.Bounds.Y < b.entry.cand.Bounds.Y
		}
		return a.entry.cand.Bounds.X < b.entry.cand.Bounds.X
	})

	for i := range rows {
		out[i] = rows[i].ranked
	}
	return out, nil
}
