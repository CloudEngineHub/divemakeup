package decision

import (
	"fmt"
	"image"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	defaultMotionGridW            = 32
	defaultMotionGridH            = 24
	defaultMotionDeltaThreshold   = 22
	defaultMotionGlobalShiftRatio = 0.55
	defaultMotionMinSpeedPxPerSec = 40.0
	defaultMotionMaxSpeedPxPerSec = 3200.0
	defaultMotionMaxTracks        = 6
	maxMotionBlobsPerSide         = 32
	localBGSearchRadius           = 4
)

// MotionTrackOptions configures two-frame and contact-sheet motion velocity extraction.
// Zero or out-of-range fields fall back to DefaultMotionTrackOptions values.
type MotionTrackOptions struct {
	GridW            int
	GridH            int
	DeltaThreshold   uint8
	GlobalShiftRatio float64
	MinSpeedPxPerSec float64
	MaxSpeedPxPerSec float64
	MaxTracks        int
}

// DefaultMotionTrackOptions returns the recommended baseline tracking parameters.
func DefaultMotionTrackOptions() MotionTrackOptions {
	return MotionTrackOptions{
		GridW:            defaultMotionGridW,
		GridH:            defaultMotionGridH,
		DeltaThreshold:   defaultMotionDeltaThreshold,
		GlobalShiftRatio: defaultMotionGlobalShiftRatio,
		MinSpeedPxPerSec: defaultMotionMinSpeedPxPerSec,
		MaxSpeedPxPerSec: defaultMotionMaxSpeedPxPerSec,
		MaxTracks:        defaultMotionMaxTracks,
	}
}

// MotionTrack describes one moving object estimate in full-frame pixel coordinates.
// Position represents the object's centroid in the latest observed frame, while
// (VX, VY) represent its estimated velocity in pixels per second.
type MotionTrack struct {
	ID          int
	Position    domain.Point
	VX          float64
	VY          float64
	Speed       float64
	AreaCells   int
	Confidence  float64
	FrameWidth  int
	FrameHeight int
}

// PredictAt extrapolates Position linearly by (VX, VY) * lead.Seconds(), clamped
// to [0, FrameWidth-1] x [0, FrameHeight-1] when frame dimensions are positive.
// Non-finite inputs are handled safely so the returned Point is always finite.
func (t MotionTrack) PredictAt(lead time.Duration) domain.Point {
	baseX, baseY := t.Position.X, t.Position.Y
	if !isFiniteFloat(baseX) {
		baseX = 0
	}
	if !isFiniteFloat(baseY) {
		baseY = 0
	}

	dt := lead.Seconds()
	predX, predY := baseX, baseY
	if isFiniteFloat(dt) {
		if isFiniteFloat(t.VX) {
			deltaX := t.VX * dt
			if isFiniteFloat(deltaX) {
				predX = baseX + deltaX
			} else if math.IsInf(deltaX, 1) {
				predX = math.MaxFloat64
			} else if math.IsInf(deltaX, -1) {
				predX = -math.MaxFloat64
			}
		}
		if isFiniteFloat(t.VY) {
			deltaY := t.VY * dt
			if isFiniteFloat(deltaY) {
				predY = baseY + deltaY
			} else if math.IsInf(deltaY, 1) {
				predY = math.MaxFloat64
			} else if math.IsInf(deltaY, -1) {
				predY = -math.MaxFloat64
			}
		}
	}

	if t.FrameWidth > 0 {
		predX = clampFloat(predX, 0, float64(t.FrameWidth-1))
	} else if !isFiniteFloat(predX) {
		predX = baseX
	}
	if t.FrameHeight > 0 {
		predY = clampFloat(predY, 0, float64(t.FrameHeight-1))
	} else if !isFiniteFloat(predY) {
		predY = baseY
	}
	return domain.Point{X: cleanZero(predX), Y: cleanZero(predY)}
}

type gridCell struct {
	r  float64
	g  float64
	b  float64
	l  float64
	cx float64 // Full-frame pixel center X.
	cy float64 // Full-frame pixel center Y.
}

type motionClass uint8

const (
	motionNone motionClass = iota
	motionDisappear
	motionAppear
)

type motionBlob struct {
	cells    []int
	area     int
	minX     int
	maxX     int
	minY     int
	maxY     int
	cx       float64 // Weighted centroid in full-frame pixel coordinates.
	cy       float64
	meanFG   gridCell
	meanBG   gridCell
	contrast float64
}

type motionCandidate struct {
	prevIdx    int
	currIdx    int
	posCurr    domain.Point
	vx         float64
	vy         float64
	speed      float64
	areaCells  int
	confidence float64
	cost       float64
}

type motionChain struct {
	lastStep   int
	lastPos    domain.Point
	sumVX      float64
	sumVY      float64
	sumConf    float64
	count      int
	latestArea int
	latestVX   float64
	latestVY   float64
	consistent float64
}

// TrackMotionBetweenFrames detects moving objects between two equally sized frames
// separated by dt and returns deterministic velocity tracks sorted by confidence
// and area descending.
func TrackMotionBetweenFrames(prev, curr image.Image, dt time.Duration, opts MotionTrackOptions) []MotionTrack {
	return trackMotionBetweenFramesWithMask(prev, curr, dt, opts, nil)
}

func trackMotionBetweenFramesWithMask(prev, curr image.Image, dt time.Duration, opts MotionTrackOptions, ignoreMask []bool) []MotionTrack {
	if prev == nil || curr == nil || dt <= 0 {
		return nil
	}
	dtSec := dt.Seconds()
	if !isFiniteFloat(dtSec) || dtSec <= 0 {
		return nil
	}
	pb := prev.Bounds()
	cb := curr.Bounds()
	if pb.Empty() || cb.Empty() || pb.Dx() != cb.Dx() || pb.Dy() != cb.Dy() {
		return nil
	}
	fullW, fullH := pb.Dx(), pb.Dy()
	norm := normalizeMotionOptions(opts)
	if norm.MaxSpeedPxPerSec < norm.MinSpeedPxPerSec {
		return nil
	}

	gw := norm.GridW
	gh := norm.GridH
	if gw > fullW {
		gw = fullW
	}
	if gh > fullH {
		gh = fullH
	}
	if gw <= 0 || gh <= 0 {
		return nil
	}
	total := gw * gh
	useIgnore := len(ignoreMask) == total

	prevGrid := downsampleFrame(prev, gw, gh)
	currGrid := downsampleFrame(curr, gw, gh)

	thresh := float64(norm.DeltaThreshold)
	colorThresh := thresh * 1.5
	changed := make([]bool, total)
	changedCount := 0
	validCells := 0

	for i := 0; i < total; i++ {
		if useIgnore && ignoreMask[i] {
			continue
		}
		validCells++
		lumDiff := math.Abs(currGrid[i].l - prevGrid[i].l)
		if lumDiff >= thresh || cellColorDist(currGrid[i], prevGrid[i]) >= colorThresh {
			changed[i] = true
			changedCount++
		}
	}
	if validCells == 0 || changedCount == 0 {
		return nil
	}
	if float64(changedCount)/float64(validCells) > norm.GlobalShiftRatio {
		return nil
	}

	// Build a global unchanged palette sample once only if needed for tie-breaking
	// or fallback when local neighborhoods are completely changed.
	var unchangedIndices []int
	collectUnchanged := func() []int {
		if unchangedIndices != nil {
			return unchangedIndices
		}
		unchangedIndices = make([]int, 0, validCells-changedCount)
		for i := 0; i < total; i++ {
			if (useIgnore && ignoreMask[i]) || changed[i] {
				continue
			}
			unchangedIndices = append(unchangedIndices, i)
		}
		return unchangedIndices
	}

	classes := make([]motionClass, total)
	bgCells := make([]gridCell, total)
	scores := make([]float64, total)

	var rs, gs, bs [((2 * localBGSearchRadius) + 1) * ((2 * localBGSearchRadius) + 1)]float64

	for gy := 0; gy < gh; gy++ {
		for gx := 0; gx < gw; gx++ {
			i := gy*gw + gx
			if !changed[i] {
				continue
			}
			pCell := prevGrid[i]
			cCell := currGrid[i]

			nCount := 0
			prevNear := 0
			currNear := 0
			yMin := maxInt(0, gy-localBGSearchRadius)
			yMax := minInt(gh-1, gy+localBGSearchRadius)
			xMin := maxInt(0, gx-localBGSearchRadius)
			xMax := minInt(gw-1, gx+localBGSearchRadius)

			for ny := yMin; ny <= yMax; ny++ {
				rowOff := ny * gw
				for nx := xMin; nx <= xMax; nx++ {
					ni := rowOff + nx
					if changed[ni] || (useIgnore && ignoreMask[ni]) {
						continue
					}
					u := currGrid[ni]
					rs[nCount] = u.r
					gs[nCount] = u.g
					bs[nCount] = u.b
					nCount++

					dp := cellColorDist(u, pCell)
					dc := cellColorDist(u, cCell)
					if dp+6 < dc {
						prevNear++
					} else if dc+6 < dp {
						currNear++
					}
				}
			}

			var bg gridCell
			if nCount >= 3 {
				bg = gridCell{
					r: medianSlice(rs[:nCount]),
					g: medianSlice(gs[:nCount]),
					b: medianSlice(bs[:nCount]),
				}
				bg.l = rgbLuminance(bg.r, bg.g, bg.b)
			} else {
				uIdx := collectUnchanged()
				if len(uIdx) == 0 {
					continue
				}
				bg = medianCells(currGrid, uIdx)
			}

			prevDist := cellColorDist(pCell, bg)
			currDist := cellColorDist(cCell, bg)

			// When a large solid object shifts by a small distance, a local window along
			// its edge can capture both background and unchanged object interior. Break
			// that bimodal tie by checking which state is rarer across all unchanged cells.
			if nCount >= 6 && prevNear*4 >= nCount && currNear*4 >= nCount {
				uIdx := collectUnchanged()
				prevMatches := 0
				currMatches := 0
				for _, ui := range uIdx {
					u := currGrid[ui]
					dp := cellColorDist(u, pCell)
					dc := cellColorDist(u, cCell)
					if dp+6 < dc {
						prevMatches++
					} else if dc+6 < dp {
						currMatches++
					}
				}
				if prevMatches < currMatches {
					classes[i] = motionDisappear
					bgCells[i] = cCell
					scores[i] = math.Max(cellColorDist(pCell, cCell), prevDist)
					continue
				} else if currMatches < prevMatches {
					classes[i] = motionAppear
					bgCells[i] = pCell
					scores[i] = math.Max(cellColorDist(pCell, cCell), currDist)
					continue
				}
			}

			bgCells[i] = bg
			if prevDist > currDist+1e-3 {
				classes[i] = motionDisappear
				scores[i] = prevDist
			} else if currDist > prevDist+1e-3 {
				classes[i] = motionAppear
				scores[i] = currDist
			}
		}
	}

	prevBlobs := extractMotionBlobs(gw, gh, classes, motionDisappear, prevGrid, bgCells, scores)
	currBlobs := extractMotionBlobs(gw, gh, classes, motionAppear, currGrid, bgCells, scores)
	if len(prevBlobs) == 0 || len(currBlobs) == 0 {
		return nil
	}
	if len(prevBlobs) > maxMotionBlobsPerSide {
		prevBlobs = prevBlobs[:maxMotionBlobsPerSide]
	}
	if len(currBlobs) > maxMotionBlobsPerSide {
		currBlobs = currBlobs[:maxMotionBlobsPerSide]
	}

	diag := math.Hypot(float64(fullW), float64(fullH))
	if !isFiniteFloat(diag) || diag <= 0 {
		return nil
	}

	candidates := make([]motionCandidate, 0, len(prevBlobs)*len(currBlobs))
	for pi := range prevBlobs {
		p := &prevBlobs[pi]
		for ci := range currBlobs {
			c := &currBlobs[ci]
			rgbDiff := cellColorDist(p.meanFG, c.meanFG)
			if rgbDiff > 110 {
				continue
			}
			minArea := minInt(p.area, c.area)
			maxArea := maxInt(p.area, c.area)
			areaRatio := float64(minArea) / float64(maxArea)
			if areaRatio < 0.15 {
				continue
			}

			posPrev := domain.Point{X: p.cx, Y: p.cy}
			posCurr := domain.Point{X: c.cx, Y: c.cy}
			areaCells := c.area
			bridge := findOverlapBridge(gw, gh, changed, ignoreMask, useIgnore, prevGrid, currGrid, p, c, thresh)
			hasBridge := len(bridge) > 0
			if hasBridge {
				adjPrev, adjCurr, ok := computeOverlapCentroids(prevGrid, currGrid, p, c, bridge)
				if ok {
					posPrev = adjPrev
					posCurr = adjCurr
					areaCells = c.area + len(bridge)
				} else {
					hasBridge = false
				}
			}

			dx := posCurr.X - posPrev.X
			dy := posCurr.Y - posPrev.Y
			distPx := math.Hypot(dx, dy)
			speed := distPx / dtSec
			if !isFiniteFloat(speed) || speed < norm.MinSpeedPxPerSec || speed > norm.MaxSpeedPxPerSec {
				continue
			}

			rgbSim := clampFloat(1.0-rgbDiff/150.0, 0, 1)
			contrastScore := clampFloat(0.5*(p.contrast+c.contrast)/80.0, 0, 1)
			sizeScore := clampFloat(float64(p.area+c.area)/8.0, 0.35, 1.0)
			conf := clampFloat(0.35*rgbSim+0.25*areaRatio+0.25*contrastScore+0.15*sizeScore, 0.10, 0.99)
			if hasBridge {
				conf = clampFloat(conf+0.04, 0.10, 0.99)
			}

			cost := 1.5*(distPx/diag) + 1.2*(rgbDiff/255.0) + 0.8*(1.0-areaRatio)
			if hasBridge {
				cost -= 0.35
			}

			candidates = append(candidates, motionCandidate{
				prevIdx:    pi,
				currIdx:    ci,
				posCurr:    posCurr,
				vx:         dx / dtSec,
				vy:         dy / dtSec,
				speed:      speed,
				areaCells:  areaCells,
				confidence: conf,
				cost:       cost,
			})
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if math.Abs(candidates[i].cost-candidates[j].cost) > 1e-9 {
			return candidates[i].cost < candidates[j].cost
		}
		if candidates[i].prevIdx != candidates[j].prevIdx {
			return candidates[i].prevIdx < candidates[j].prevIdx
		}
		return candidates[i].currIdx < candidates[j].currIdx
	})

	usedPrev := make([]bool, len(prevBlobs))
	usedCurr := make([]bool, len(currBlobs))
	tracks := make([]MotionTrack, 0, minInt(len(candidates), norm.MaxTracks))
	for _, cand := range candidates {
		if usedPrev[cand.prevIdx] || usedCurr[cand.currIdx] {
			continue
		}
		usedPrev[cand.prevIdx] = true
		usedCurr[cand.currIdx] = true
		tracks = append(tracks, MotionTrack{
			Position: domain.Point{
				X: cleanZero(clampFloat(cand.posCurr.X, 0, float64(fullW-1))),
				Y: cleanZero(clampFloat(cand.posCurr.Y, 0, float64(fullH-1))),
			},
			VX:          cleanZero(cand.vx),
			VY:          cleanZero(cand.vy),
			Speed:       cleanZero(cand.speed),
			AreaCells:   cand.areaCells,
			Confidence:  cand.confidence,
			FrameWidth:  fullW,
			FrameHeight: fullH,
		})
	}

	return finalizeMotionTracks(tracks, norm.MaxTracks)
}

// TrackMotionContactSheet2x2 splits a 2x2 contact sheet (TL=0, TR=1, BL=2, BR=3)
// into frames spanning totalSpan, extracts motion across consecutive transitions,
// maps positions and velocities back to (fullW, fullH), and averages consistent
// multi-transition velocity estimates.
func TrackMotionContactSheet2x2(sheet image.Image, totalSpan time.Duration, fullW, fullH int) []MotionTrack {
	if sheet == nil || totalSpan <= 0 || fullW <= 0 || fullH <= 0 {
		return nil
	}
	if !isFiniteFloat(totalSpan.Seconds()) || totalSpan.Seconds() <= 0 {
		return nil
	}
	sb := sheet.Bounds()
	if sb.Empty() || sb.Dx() < 4 || sb.Dy() < 4 {
		return nil
	}
	quadW := sb.Dx() / 2
	quadH := sb.Dy() / 2
	if quadW < 2 || quadH < 2 {
		return nil
	}

	inset := detectContactSheetDividerInset(sheet, sb, quadW, quadH)
	frameW := quadW - inset*2
	frameH := quadH - inset*2
	if frameW < 2 || frameH < 2 {
		inset = 0
		frameW = quadW
		frameH = quadH
	}

	quads := make([]image.Image, 4)
	for idx := 0; idx < 4; idx++ {
		ox := sb.Min.X + (idx%2)*quadW + inset
		oy := sb.Min.Y + (idx/2)*quadH + inset
		rect := image.Rect(ox, oy, ox+frameW, oy+frameH)
		quads[idx] = cropFrame(sheet, rect)
	}

	// Trailing slots in buildMotionContactSheet2x2 remain solid slate (#0f172a) when
	// fewer than 4 frames were captured. Stop before the first empty trailing slot.
	numFrames := 4
	for idx := 2; idx < 4; idx++ {
		if !hasContactSheetPipBadge(quads[idx], idx) && isSolidSlateQuadrant(quads[idx]) && !isSolidSlateQuadrant(quads[idx-1]) {
			numFrames = idx
			break
		}
	}
	if numFrames < 2 {
		return nil
	}

	defaults := DefaultMotionTrackOptions()
	scaleX := float64(fullW) / float64(frameW)
	scaleY := float64(fullH) / float64(frameH)
	minScale := math.Min(scaleX, scaleY)
	maxScale := math.Max(scaleX, scaleY)
	if !isFiniteFloat(minScale) || !isFiniteFloat(maxScale) || minScale <= 0 || maxScale <= 0 {
		return nil
	}

	stepOpts := defaults
	// Relax speed thresholds into quadrant pixel space, then filter strictly after
	// scaling tracks back into full-frame coordinates.
	stepOpts.MinSpeedPxPerSec = defaults.MinSpeedPxPerSec / maxScale
	stepOpts.MaxSpeedPxPerSec = defaults.MaxSpeedPxPerSec / minScale
	stepOpts.MaxTracks = defaults.MaxTracks * 2

	gw := stepOpts.GridW
	gh := stepOpts.GridH
	if gw > frameW {
		gw = frameW
	}
	if gh > frameH {
		gh = frameH
	}

	dt := totalSpan / time.Duration(numFrames-1)
	dtSec := dt.Seconds()
	if !isFiniteFloat(dtSec) || dtSec <= 0 {
		return nil
	}

	hasBadge := make([]bool, numFrames)
	for i := 0; i < numFrames; i++ {
		hasBadge[i] = hasContactSheetPipBadge(quads[i], i)
	}

	chains := make([]motionChain, 0, defaults.MaxTracks*2)
	diagFull := math.Hypot(float64(fullW), float64(fullH))
	maxLinkDist := math.Max(80.0, 0.18*diagFull)

	for step := 0; step < numFrames-1; step++ {
		var ignoreMask []bool
		if hasBadge[step] || hasBadge[step+1] {
			ignoreMask = contactSheetBadgeMask(frameW, frameH, gw, gh)
		}
		rawTracks := trackMotionBetweenFramesWithMask(quads[step], quads[step+1], dt, stepOpts, ignoreMask)
		if len(rawTracks) == 0 {
			continue
		}

		scaled := make([]MotionTrack, 0, len(rawTracks))
		for _, tr := range rawTracks {
			posX := clampFloat((tr.Position.X+0.5)*scaleX-0.5, 0, float64(fullW-1))
			posY := clampFloat((tr.Position.Y+0.5)*scaleY-0.5, 0, float64(fullH-1))
			vx := tr.VX * scaleX
			vy := tr.VY * scaleY
			speed := math.Hypot(vx, vy)
			if !isFiniteFloat(speed) || speed < defaults.MinSpeedPxPerSec || speed > defaults.MaxSpeedPxPerSec {
				continue
			}
			scaled = append(scaled, MotionTrack{
				Position:    domain.Point{X: cleanZero(posX), Y: cleanZero(posY)},
				VX:          cleanZero(vx),
				VY:          cleanZero(vy),
				Speed:       cleanZero(speed),
				AreaCells:   tr.AreaCells,
				Confidence:  tr.Confidence,
				FrameWidth:  fullW,
				FrameHeight: fullH,
			})
		}

		type linkPair struct {
			chainIdx int
			trackIdx int
			dist     float64
			cosSim   float64
		}
		var links []linkPair
		for ci := range chains {
			ch := &chains[ci]
			if ch.lastStep != step-1 {
				continue
			}
			avgVX := ch.sumVX / float64(ch.count)
			avgVY := ch.sumVY / float64(ch.count)
			avgSpeed := math.Hypot(avgVX, avgVY)
			if !isFiniteFloat(avgSpeed) || avgSpeed <= 0 {
				continue
			}
			for ti := range scaled {
				tr := &scaled[ti]
				startX := tr.Position.X - tr.VX*dtSec
				startY := tr.Position.Y - tr.VY*dtSec
				dist := math.Hypot(startX-ch.lastPos.X, startY-ch.lastPos.Y)
				if dist > maxLinkDist {
					continue
				}
				cosSim := (avgVX*tr.VX + avgVY*tr.VY) / (avgSpeed * tr.Speed)
				if cosSim < 0.35 {
					continue
				}
				speedRatio := math.Min(avgSpeed, tr.Speed) / math.Max(avgSpeed, tr.Speed)
				if speedRatio < 0.35 {
					continue
				}
				links = append(links, linkPair{
					chainIdx: ci,
					trackIdx: ti,
					dist:     dist,
					cosSim:   cosSim,
				})
			}
		}

		sort.Slice(links, func(i, j int) bool {
			if math.Abs(links[i].dist-links[j].dist) > 1e-6 {
				return links[i].dist < links[j].dist
			}
			if links[i].chainIdx != links[j].chainIdx {
				return links[i].chainIdx < links[j].chainIdx
			}
			return links[i].trackIdx < links[j].trackIdx
		})

		usedChain := make([]bool, len(chains))
		usedTrack := make([]bool, len(scaled))
		for _, lk := range links {
			if usedChain[lk.chainIdx] || usedTrack[lk.trackIdx] {
				continue
			}
			usedChain[lk.chainIdx] = true
			usedTrack[lk.trackIdx] = true
			ch := &chains[lk.chainIdx]
			tr := scaled[lk.trackIdx]
			ch.lastStep = step
			ch.lastPos = tr.Position
			ch.sumVX += tr.VX
			ch.sumVY += tr.VY
			ch.sumConf += tr.Confidence
			ch.count++
			ch.latestArea = tr.AreaCells
			ch.latestVX = tr.VX
			ch.latestVY = tr.VY
			ch.consistent += clampFloat(lk.cosSim, 0, 1)
		}
		for ti, tr := range scaled {
			if usedTrack[ti] {
				continue
			}
			chains = append(chains, motionChain{
				lastStep:   step,
				lastPos:    tr.Position,
				sumVX:      tr.VX,
				sumVY:      tr.VY,
				sumConf:    tr.Confidence,
				count:      1,
				latestArea: tr.AreaCells,
				latestVX:   tr.VX,
				latestVY:   tr.VY,
			})
		}
	}

	lastTransition := numFrames - 2
	out := make([]MotionTrack, 0, len(chains))
	for _, ch := range chains {
		// Only emit objects still moving in the latest transition so stale tracks
		// from earlier frames do not extrapolate after stopping.
		if ch.lastStep != lastTransition || ch.count <= 0 {
			continue
		}
		vx := ch.sumVX / float64(ch.count)
		vy := ch.sumVY / float64(ch.count)
		speed := math.Hypot(vx, vy)
		if !isFiniteFloat(speed) || speed < defaults.MinSpeedPxPerSec || speed > defaults.MaxSpeedPxPerSec {
			continue
		}
		conf := ch.sumConf / float64(ch.count)
		if ch.count > 1 {
			avgConsistency := ch.consistent / float64(ch.count-1)
			bonus := 0.08
			if ch.count >= 3 {
				bonus = 0.14
			}
			conf = clampFloat(conf+bonus*avgConsistency, 0.10, 0.99)
		} else if numFrames >= 3 {
			conf = clampFloat(conf*0.85, 0.10, 0.99)
		}
		out = append(out, MotionTrack{
			Position: domain.Point{
				X: cleanZero(clampFloat(ch.lastPos.X, 0, float64(fullW-1))),
				Y: cleanZero(clampFloat(ch.lastPos.Y, 0, float64(fullH-1))),
			},
			VX:          cleanZero(vx),
			VY:          cleanZero(vy),
			Speed:       cleanZero(speed),
			AreaCells:   ch.latestArea,
			Confidence:  conf,
			FrameWidth:  fullW,
			FrameHeight: fullH,
		})
	}

	return finalizeMotionTracks(out, defaults.MaxTracks)
}

// FormatMotionTracksForPrompt formats velocity tracks into compact deterministic
// lines suitable for vision/action model prompts. Returns empty string when tracks is empty.
func FormatMotionTracksForPrompt(tracks []MotionTrack) string {
	if len(tracks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[MOTION_TRACKS]")
	for i, tr := range tracks {
		id := tr.ID
		if id <= 0 {
			id = i + 1
		}
		pos := tr.PredictAt(0)
		p250 := tr.PredictAt(250 * time.Millisecond)
		p500 := tr.PredictAt(500 * time.Millisecond)
		vx := tr.VX
		vy := tr.VY
		if !isFiniteFloat(vx) {
			vx = 0
		}
		if !isFiniteFloat(vy) {
			vy = 0
		}
		conf := tr.Confidence
		if !isFiniteFloat(conf) {
			conf = 0
		}
		conf = clampFloat(conf, 0, 1)

		fmt.Fprintf(&b, "\ntrack#%d pos=(%.0f,%.0f) vel=(%+.0f,%+.0f)px/s pred_250ms=(%.0f,%.0f) pred_500ms=(%.0f,%.0f) conf=%.2f",
			id,
			cleanZero(math.RoundToEven(pos.X)),
			cleanZero(math.RoundToEven(pos.Y)),
			cleanZero(math.RoundToEven(vx)),
			cleanZero(math.RoundToEven(vy)),
			cleanZero(math.RoundToEven(p250.X)),
			cleanZero(math.RoundToEven(p250.Y)),
			cleanZero(math.RoundToEven(p500.X)),
			cleanZero(math.RoundToEven(p500.Y)),
			conf,
		)
	}
	return b.String()
}

func normalizeMotionOptions(opts MotionTrackOptions) MotionTrackOptions {
	def := DefaultMotionTrackOptions()
	if opts.GridW <= 0 {
		opts.GridW = def.GridW
	}
	if opts.GridH <= 0 {
		opts.GridH = def.GridH
	}
	if opts.DeltaThreshold == 0 {
		opts.DeltaThreshold = def.DeltaThreshold
	}
	if !isFiniteFloat(opts.GlobalShiftRatio) || opts.GlobalShiftRatio <= 0 || opts.GlobalShiftRatio > 1 {
		opts.GlobalShiftRatio = def.GlobalShiftRatio
	}
	if !isFiniteFloat(opts.MinSpeedPxPerSec) || opts.MinSpeedPxPerSec <= 0 {
		opts.MinSpeedPxPerSec = def.MinSpeedPxPerSec
	}
	if !isFiniteFloat(opts.MaxSpeedPxPerSec) || opts.MaxSpeedPxPerSec <= 0 {
		opts.MaxSpeedPxPerSec = def.MaxSpeedPxPerSec
	}
	if opts.MaxTracks <= 0 {
		opts.MaxTracks = def.MaxTracks
	}
	return opts
}

func finalizeMotionTracks(tracks []MotionTrack, maxTracks int) []MotionTrack {
	if len(tracks) == 0 {
		return nil
	}
	sort.Slice(tracks, func(i, j int) bool {
		if math.Abs(tracks[i].Confidence-tracks[j].Confidence) > 1e-9 {
			return tracks[i].Confidence > tracks[j].Confidence
		}
		if tracks[i].AreaCells != tracks[j].AreaCells {
			return tracks[i].AreaCells > tracks[j].AreaCells
		}
		if math.Abs(tracks[i].Position.Y-tracks[j].Position.Y) > 1e-6 {
			return tracks[i].Position.Y < tracks[j].Position.Y
		}
		return tracks[i].Position.X < tracks[j].Position.X
	})
	if maxTracks > 0 && len(tracks) > maxTracks {
		tracks = tracks[:maxTracks]
	}
	for i := range tracks {
		tracks[i].ID = i + 1
	}
	return tracks
}

func downsampleFrame(img image.Image, gw, gh int) []gridCell {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	cells := make([]gridCell, gw*gh)

	rgbaImg, isRGBA := img.(*image.RGBA)
	nrgbaImg, isNRGBA := img.(*image.NRGBA)

	for gy := 0; gy < gh; gy++ {
		y0 := (gy * h) / gh
		y1 := ((gy + 1) * h) / gh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		cy := 0.5 * float64(y0+y1-1)
		for gx := 0; gx < gw; gx++ {
			x0 := (gx * w) / gw
			x1 := ((gx + 1) * w) / gw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			cx := 0.5 * float64(x0+x1-1)

			var sumR, sumG, sumB uint64
			count := uint64((y1 - y0) * (x1 - x0))
			if isRGBA {
				for y := y0; y < y1; y++ {
					row := (b.Min.Y+y-rgbaImg.Rect.Min.Y)*rgbaImg.Stride + (b.Min.X+x0-rgbaImg.Rect.Min.X)*4
					for x := x0; x < x1; x++ {
						sumR += uint64(rgbaImg.Pix[row])
						sumG += uint64(rgbaImg.Pix[row+1])
						sumB += uint64(rgbaImg.Pix[row+2])
						row += 4
					}
				}
			} else if isNRGBA {
				for y := y0; y < y1; y++ {
					row := (b.Min.Y+y-nrgbaImg.Rect.Min.Y)*nrgbaImg.Stride + (b.Min.X+x0-nrgbaImg.Rect.Min.X)*4
					for x := x0; x < x1; x++ {
						sumR += uint64(nrgbaImg.Pix[row])
						sumG += uint64(nrgbaImg.Pix[row+1])
						sumB += uint64(nrgbaImg.Pix[row+2])
						row += 4
					}
				}
			} else {
				for y := y0; y < y1; y++ {
					ay := b.Min.Y + y
					for x := x0; x < x1; x++ {
						r16, g16, b16, _ := img.At(b.Min.X+x, ay).RGBA()
						sumR += uint64(r16 >> 8)
						sumG += uint64(g16 >> 8)
						sumB += uint64(b16 >> 8)
					}
				}
			}

			inv := 1.0 / float64(count)
			r := float64(sumR) * inv
			g := float64(sumG) * inv
			bl := float64(sumB) * inv
			cells[gy*gw+gx] = gridCell{
				r:  r,
				g:  g,
				b:  bl,
				l:  rgbLuminance(r, g, bl),
				cx: cx,
				cy: cy,
			}
		}
	}
	return cells
}

func extractMotionBlobs(gw, gh int, classes []motionClass, target motionClass, fgGrid, bgGrid []gridCell, scores []float64) []motionBlob {
	visited := make([]bool, gw*gh)
	queue := make([]int, 0, 32)
	var blobs []motionBlob

	for i := 0; i < gw*gh; i++ {
		if visited[i] || classes[i] != target {
			continue
		}
		visited[i] = true
		queue = append(queue[:0], i)
		cells := make([]int, 0, 16)
		minX, maxX := gw, -1
		minY, maxY := gh, -1
		var sumW, sumWX, sumWY float64
		var sumFR, sumFG, sumFB float64
		var sumBR, sumBG, sumBB float64
		var sumScore float64

		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			cells = append(cells, cur)
			gx := cur % gw
			gy := cur / gw
			if gx < minX {
				minX = gx
			}
			if gx > maxX {
				maxX = gx
			}
			if gy < minY {
				minY = gy
			}
			if gy > maxY {
				maxY = gy
			}

			fg := fgGrid[cur]
			bg := bgGrid[cur]
			w := scores[cur]
			if w <= 0 {
				w = 1
			}
			sumW += w
			sumWX += w * fg.cx
			sumWY += w * fg.cy
			sumFR += fg.r
			sumFG += fg.g
			sumFB += fg.b
			sumBR += bg.r
			sumBG += bg.g
			sumBB += bg.b
			sumScore += scores[cur]

			for dy := -1; dy <= 1; dy++ {
				ny := gy + dy
				if ny < 0 || ny >= gh {
					continue
				}
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dy == 0 {
						continue
					}
					nx := gx + dx
					if nx < 0 || nx >= gw {
						continue
					}
					ni := ny*gw + nx
					if visited[ni] || classes[ni] != target {
						continue
					}
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
		}

		area := len(cells)
		invArea := 1.0 / float64(area)
		invW := 1.0 / sumW
		mFG := gridCell{r: sumFR * invArea, g: sumFG * invArea, b: sumFB * invArea}
		mFG.l = rgbLuminance(mFG.r, mFG.g, mFG.b)
		mBG := gridCell{r: sumBR * invArea, g: sumBG * invArea, b: sumBB * invArea}
		mBG.l = rgbLuminance(mBG.r, mBG.g, mBG.b)

		blobs = append(blobs, motionBlob{
			cells:    cells,
			area:     area,
			minX:     minX,
			maxX:     maxX,
			minY:     minY,
			maxY:     maxY,
			cx:       sumWX * invW,
			cy:       sumWY * invW,
			meanFG:   mFG,
			meanBG:   mBG,
			contrast: sumScore * invArea,
		})
	}

	sort.Slice(blobs, func(i, j int) bool {
		si := float64(blobs[i].area) * blobs[i].contrast
		sj := float64(blobs[j].area) * blobs[j].contrast
		if math.Abs(si-sj) > 1e-6 {
			return si > sj
		}
		if blobs[i].area != blobs[j].area {
			return blobs[i].area > blobs[j].area
		}
		if blobs[i].minY != blobs[j].minY {
			return blobs[i].minY < blobs[j].minY
		}
		return blobs[i].minX < blobs[j].minX
	})
	return blobs
}

// findOverlapBridge recovers unchanged foreground interior cells connecting the
// vacated tail (p) and leading head (c) of an object whose displacement is smaller
// than its own size.
func findOverlapBridge(gw, gh int, changed, ignoreMask []bool, useIgnore bool, prevGrid, currGrid []gridCell, p, c *motionBlob, thresh float64) []int {
	if cellColorDist(p.meanFG, c.meanFG) > 85 {
		return nil
	}
	fg := avgCell(p.meanFG, c.meanFG)
	bg := avgCell(p.meanBG, c.meanBG)
	fgBgDist := cellColorDist(fg, bg)
	if fgBgDist < thresh {
		return nil
	}

	maxBridge := int(0.45 * float64(gw*gh))
	minX := minInt(p.minX, c.minX)
	maxX := maxInt(p.maxX, c.maxX)
	minY := minInt(p.minY, c.minY)
	maxY := maxInt(p.maxY, c.maxY)
	fgTol := math.Max(45.0, 0.70*fgBgDist)

	currAdj := make([]bool, gw*gh)
	for _, ci := range c.cells {
		gx := ci % gw
		gy := ci / gw
		for dy := -1; dy <= 1; dy++ {
			ny := gy + dy
			if ny < minY || ny > maxY {
				continue
			}
			for dx := -1; dx <= 1; dx++ {
				nx := gx + dx
				if nx < minX || nx > maxX {
					continue
				}
				currAdj[ny*gw+nx] = true
			}
		}
	}

	visited := make([]bool, gw*gh)
	queue := make([]int, 0, 32)
	isValidInterior := func(idx int) bool {
		if changed[idx] || (useIgnore && ignoreMask[idx]) {
			return false
		}
		pu := prevGrid[idx]
		cu := currGrid[idx]
		dpFG := cellColorDist(pu, fg)
		dcFG := cellColorDist(cu, fg)
		if dpFG > fgTol || dcFG > fgTol {
			return false
		}
		return dpFG < cellColorDist(pu, bg) && dcFG < cellColorDist(cu, bg)
	}

	for _, pi := range p.cells {
		gx := pi % gw
		gy := pi / gw
		for dy := -1; dy <= 1; dy++ {
			ny := gy + dy
			if ny < minY || ny > maxY {
				continue
			}
			for dx := -1; dx <= 1; dx++ {
				nx := gx + dx
				if nx < minX || nx > maxX {
					continue
				}
				ni := ny*gw + nx
				if visited[ni] || !isValidInterior(ni) {
					continue
				}
				visited[ni] = true
				queue = append(queue, ni)
			}
		}
	}
	if len(queue) == 0 {
		return nil
	}

	reachesCurr := false
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		if len(queue) > maxBridge {
			return nil
		}
		if currAdj[cur] {
			reachesCurr = true
		}
		gx := cur % gw
		gy := cur / gw
		for dy := -1; dy <= 1; dy++ {
			ny := gy + dy
			if ny < minY || ny > maxY {
				continue
			}
			for dx := -1; dx <= 1; dx++ {
				nx := gx + dx
				if nx < minX || nx > maxX {
					continue
				}
				ni := ny*gw + nx
				if visited[ni] || !isValidInterior(ni) {
					continue
				}
				visited[ni] = true
				queue = append(queue, ni)
			}
		}
	}
	if !reachesCurr {
		return nil
	}
	return queue
}

func computeOverlapCentroids(prevGrid, currGrid []gridCell, p, c *motionBlob, bridge []int) (domain.Point, domain.Point, bool) {
	bg := avgCell(p.meanBG, c.meanBG)
	fgContrast := 0.5 * (p.contrast + c.contrast)
	if fgContrast < 1 {
		return domain.Point{}, domain.Point{}, false
	}

	var sumWP, sumPX, sumPY float64
	var sumWC, sumCX, sumCY float64
	addCell := func(idx int) {
		pc := prevGrid[idx]
		cc := currGrid[idx]
		wp := clampFloat(cellColorDist(pc, bg)/fgContrast, 0, 1)
		wc := clampFloat(cellColorDist(cc, bg)/fgContrast, 0, 1)
		sumWP += wp
		sumPX += wp * pc.cx
		sumPY += wp * pc.cy
		sumWC += wc
		sumCX += wc * cc.cx
		sumCY += wc * cc.cy
	}
	for _, idx := range p.cells {
		addCell(idx)
	}
	for _, idx := range c.cells {
		addCell(idx)
	}
	for _, idx := range bridge {
		addCell(idx)
	}
	if sumWP <= 1e-6 || sumWC <= 1e-6 {
		return domain.Point{}, domain.Point{}, false
	}
	posPrev := domain.Point{X: sumPX / sumWP, Y: sumPY / sumWP}
	posCurr := domain.Point{X: sumCX / sumWC, Y: sumCY / sumWC}
	if !posPrev.Valid() || !posCurr.Valid() {
		return domain.Point{}, domain.Point{}, false
	}
	return posPrev, posCurr, true
}

func cropFrame(img image.Image, rect image.Rectangle) image.Image {
	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	if si, ok := img.(subImager); ok {
		return si.SubImage(rect)
	}
	dst := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	for y := 0; y < rect.Dy(); y++ {
		for x := 0; x < rect.Dx(); x++ {
			dst.Set(x, y, img.At(rect.Min.X+x, rect.Min.Y+y))
		}
	}
	return dst
}

// detectContactSheetDividerInset checks whether a 2x2 contact sheet has a 1-2px
// uniform hairline divider along the horizontal/vertical midpoint and returns
// the inset to trim per side inside each quadrant.
func detectContactSheetDividerInset(sheet image.Image, sb image.Rectangle, quadW, quadH int) int {
	if quadW < 32 || quadH < 24 {
		return 0
	}
	midX := sb.Min.X + quadW
	midY := sb.Min.Y + quadH
	if isUniformVerticalLine(sheet, midX, sb.Min.Y, sb.Max.Y) &&
		isUniformHorizontalLine(sheet, midY, sb.Min.X, sb.Max.X) {
		if midX-1 >= sb.Min.X && midY-1 >= sb.Min.Y &&
			isUniformVerticalLine(sheet, midX-1, sb.Min.Y, sb.Max.Y) &&
			isUniformHorizontalLine(sheet, midY-1, sb.Min.X, sb.Max.X) {
			return 2
		}
		return 1
	}
	return 0
}

func isUniformVerticalLine(img image.Image, x, y0, y1 int) bool {
	if y1-y0 < 8 {
		return false
	}
	ref := samplePixel(img, x, y0+2)
	for i := 0; i < 12; i++ {
		y := y0 + ((y1 - y0 - 1) * i / 11)
		if cellColorDist(samplePixel(img, x, y), ref) > 10 {
			return false
		}
	}
	// Avoid misclassifying a solid shared background as a divider line.
	if x-3 >= img.Bounds().Min.X && x+3 < img.Bounds().Max.X {
		diff := 0
		for i := 1; i < 11; i++ {
			y := y0 + ((y1 - y0 - 1) * i / 11)
			if cellColorDist(samplePixel(img, x-3, y), ref) > 18 ||
				cellColorDist(samplePixel(img, x+3, y), ref) > 18 {
				diff++
			}
		}
		return diff >= 3
	}
	return false
}

func isUniformHorizontalLine(img image.Image, y, x0, x1 int) bool {
	if x1-x0 < 8 {
		return false
	}
	ref := samplePixel(img, x0+2, y)
	for i := 0; i < 12; i++ {
		x := x0 + ((x1 - x0 - 1) * i / 11)
		if cellColorDist(samplePixel(img, x, y), ref) > 10 {
			return false
		}
	}
	if y-3 >= img.Bounds().Min.Y && y+3 < img.Bounds().Max.Y {
		diff := 0
		for i := 1; i < 11; i++ {
			x := x0 + ((x1 - x0 - 1) * i / 11)
			if cellColorDist(samplePixel(img, x, y-3), ref) > 18 ||
				cellColorDist(samplePixel(img, x, y+3), ref) > 18 {
				diff++
			}
		}
		return diff >= 3
	}
	return false
}

func isSolidSlateQuadrant(img image.Image) bool {
	slate := gridCell{r: 15, g: 23, b: 42}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return true
	}
	for gy := 0; gy < 8; gy++ {
		y := b.Min.Y + ((gy*2 + 1) * h / 16)
		for gx := 0; gx < 8; gx++ {
			x := b.Min.X + ((gx*2 + 1) * w / 16)
			if cellColorDist(samplePixel(img, x, y), slate) > 14 {
				return false
			}
		}
	}
	return true
}

// hasContactSheetPipBadge matches the top-left yellow pip overlay drawn by
// engine/classic.buildMotionContactSheet2x2 so growing pips never create false tracks.
func hasContactSheetPipBadge(img image.Image, idx int) bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 160 || h < 100 || idx < 0 || idx > 3 {
		return false
	}
	badgeBG := gridCell{r: 15, g: 23, b: 42}
	badgeFG := gridCell{r: 250, g: 204, b: 21}

	bgX := b.Min.X + (5*w)/320
	bgY := b.Min.Y + (5*h)/200
	if cellColorDist(samplePixel(img, bgX, bgY), badgeBG) > 45 {
		return false
	}
	for pip := 0; pip <= idx; pip++ {
		px := b.Min.X + ((8+pip*10+3)*w)/320
		py := b.Min.Y + (12*h)/200
		if px >= b.Max.X || py >= b.Max.Y {
			return false
		}
		if cellColorDist(samplePixel(img, px, py), badgeFG) > 55 {
			return false
		}
	}
	return true
}

func contactSheetBadgeMask(frameW, frameH, gw, gh int) []bool {
	mask := make([]bool, gw*gh)
	maxX := (48 * frameW) / 320
	maxY := (22 * frameH) / 200
	if maxX <= 0 || maxY <= 0 {
		return mask
	}
	for gy := 0; gy < gh; gy++ {
		y0 := (gy * frameH) / gh
		if y0 >= maxY {
			break
		}
		for gx := 0; gx < gw; gx++ {
			x0 := (gx * frameW) / gw
			if x0 >= maxX {
				break
			}
			mask[gy*gw+gx] = true
		}
	}
	return mask
}

func samplePixel(img image.Image, x, y int) gridCell {
	r16, g16, b16, _ := img.At(x, y).RGBA()
	r := float64(r16 >> 8)
	g := float64(g16 >> 8)
	bl := float64(b16 >> 8)
	return gridCell{r: r, g: g, b: bl, l: rgbLuminance(r, g, bl)}
}

func medianCells(cells []gridCell, indices []int) gridCell {
	n := len(indices)
	rs := make([]float64, n)
	gs := make([]float64, n)
	bs := make([]float64, n)
	for i, idx := range indices {
		c := cells[idx]
		rs[i] = c.r
		gs[i] = c.g
		bs[i] = c.b
	}
	r := medianSlice(rs)
	g := medianSlice(gs)
	b := medianSlice(bs)
	return gridCell{r: r, g: g, b: b, l: rgbLuminance(r, g, b)}
}

func medianSlice(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sort.Float64s(vals)
	mid := len(vals) / 2
	if len(vals)%2 == 1 {
		return vals[mid]
	}
	return 0.5 * (vals[mid-1] + vals[mid])
}

func rgbLuminance(r, g, b float64) float64 {
	return 0.299*r + 0.587*g + 0.114*b
}

func cellColorDist(a, b gridCell) float64 {
	dr := a.r - b.r
	dg := a.g - b.g
	db := a.b - b.b
	return math.Sqrt((dr*dr + dg*dg + db*db) / 3.0)
}

func avgCell(a, b gridCell) gridCell {
	r := 0.5 * (a.r + b.r)
	g := 0.5 * (a.g + b.g)
	bl := 0.5 * (a.b + b.b)
	return gridCell{r: r, g: g, b: bl, l: rgbLuminance(r, g, bl)}
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func cleanZero(v float64) float64 {
	if v == 0 {
		return 0
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
