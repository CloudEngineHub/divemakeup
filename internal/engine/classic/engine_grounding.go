package classic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"runtime"
	"slices"
	"strings"

	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func isPasswordLikeAXElement(el grounding.Element) bool {
	if el.Sensitive {
		return true
	}
	r := strings.ToLower(strings.TrimSpace(el.Role))
	return strings.Contains(r, "password") || strings.Contains(r, "securetext") || strings.Contains(r, "secure")
}

// mapActionCropToFull maps pointer/drag/scroll coordinates returned in zoomed inspect crop space
// deterministically back to full-frame pixel space before grounding, risk evaluation, or proposal.
func mapActionCropToFull(act *domain.Action, zt grounding.ZoomTransform) error {
	if act == nil {
		return nil
	}
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
		pt, err := zt.MapCropToFull(act.TargetPoint)
		if err != nil {
			return err
		}
		act.TargetPoint = pt
	case domain.ActionDrag:
		p0, err := zt.MapCropToFull(act.TargetPoint)
		if err != nil {
			return err
		}
		p1, err := zt.MapCropToFull(act.EndPoint)
		if err != nil {
			return err
		}
		var mapped []domain.Point
		if len(act.Waypoints) > 0 {
			mapped = make([]domain.Point, len(act.Waypoints))
			for i, wp := range act.Waypoints {
				mappedWP, wErr := zt.MapCropToFull(wp)
				if wErr != nil {
					return wErr
				}
				mapped[i] = mappedWP
			}
		}
		act.TargetPoint = p0
		act.EndPoint = p1
		if mapped != nil {
			act.Waypoints = mapped
		}
	case domain.ActionScroll:
		if !act.CoordinateLess && (act.TargetPoint.X != 0 || act.TargetPoint.Y != 0) {
			pt, err := zt.MapCropToFull(act.TargetPoint)
			if err != nil {
				return err
			}
			act.TargetPoint = pt
		}
	}
	return nil
}

// sensitiveRectsInFramePx converts OverlayLocal/DIP SensitiveRects into EncodedJPEG pixel space so
// fail-closed inspect privacy checks remain exact across HiDPI/Retina displays (Pi Shard B P1-2).
// When SensitiveRects are present on a multi-tile frame whose per-tile ownership is ambiguous,
// fails closed with grounding.ErrInspectSensitiveROI rather than silently degrading to 1x.
func sensitiveRectsInFramePx(obs domain.ObservationSnapshot) ([]domain.Rect, error) {
	if len(obs.SensitiveRects) == 0 {
		return nil, nil
	}
	if len(obs.Layout.Tiles) > 1 {
		return nil, grounding.ErrInspectSensitiveROI
	}
	var sx, sy, offX, offY float64 = 1.0, 1.0, 0.0, 0.0
	if len(obs.Layout.Tiles) == 1 {
		tile := obs.Layout.Tiles[0]
		contentRect := tile.ContentTileRect()
		if !contentRect.Valid() {
			contentRect = tile.TileRect
		}
		if contentRect.Valid() && tile.LogicalBounds.Valid() {
			sx = contentRect.Width / tile.LogicalBounds.Width
			sy = contentRect.Height / tile.LogicalBounds.Height
			offX = contentRect.X
			offY = contentRect.Y
		} else if obs.Layout.EncodedSize.Valid() && tile.LogicalBounds.Valid() {
			sx = obs.Layout.EncodedSize.Width / tile.LogicalBounds.Width
			sy = obs.Layout.EncodedSize.Height / tile.LogicalBounds.Height
		}
	}
	out := make([]domain.Rect, 0, len(obs.SensitiveRects)*2)
	for _, r := range obs.SensitiveRects {
		if !r.Valid() {
			continue
		}
		if sx != 1.0 || sy != 1.0 || offX != 0 || offY != 0 {
			out = append(out, domain.Rect{
				X:      offX + r.X*sx,
				Y:      offY + r.Y*sy,
				Width:  r.Width * sx,
				Height: r.Height * sy,
			})
		}
		// Include raw rect as well for callers supplying frame-pixel coordinates directly.
		out = append(out, r)
	}
	return out, nil
}

type resolvedAXTargetMeta struct {
	Role                string
	Name                string
	NeighborFingerprint string
}

func normalizeNeighborLabel(s string) string {
	clean := strings.TrimSpace(strings.ToLower(s))
	if clean == "" {
		return ""
	}
	clean = strings.Join(strings.Fields(clean), " ")
	return truncateRunesEllipsis(clean, 64)
}

// computeNeighborFingerprint derives a deterministic short SHA-256 hex digest from an element's
// normalized parent/container title, role, name, and immediate non-sensitive sibling roles & names.
// When ParentTitle is non-empty, sibling lookup stays within the same parent container so inserting
// an unrelated row elsewhere does not perturb the fingerprint.
func computeNeighborFingerprint(elems []grounding.Element, idx int) string {
	if idx < 0 || idx >= len(elems) {
		return ""
	}
	cur := elems[idx]
	if cur.Sensitive {
		return ""
	}
	curParent := normalizeNeighborLabel(cur.ParentTitle)
	prevRole, prevName := "", ""
	for i := idx - 1; i >= 0; i-- {
		if elems[i].Sensitive {
			continue
		}
		if curParent != "" && normalizeNeighborLabel(elems[i].ParentTitle) != curParent {
			break
		}
		prevRole = normalizeNeighborLabel(elems[i].Role)
		prevName = normalizeNeighborLabel(elems[i].Name)
		break
	}
	nextRole, nextName := "", ""
	for i := idx + 1; i < len(elems); i++ {
		if elems[i].Sensitive {
			continue
		}
		if curParent != "" && normalizeNeighborLabel(elems[i].ParentTitle) != curParent {
			break
		}
		nextRole = normalizeNeighborLabel(elems[i].Role)
		nextName = normalizeNeighborLabel(elems[i].Name)
		break
	}
	payload := fmt.Sprintf("p=%s\x00r=%s\x00n=%s\x00prev=%s:%s\x00next=%s:%s",
		curParent,
		normalizeNeighborLabel(cur.Role),
		normalizeNeighborLabel(cur.Name),
		prevRole, prevName,
		nextRole, nextName,
	)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:8])
}

func findElementIndex(elems []grounding.Element, target grounding.Element) int {
	for i, el := range elems {
		if target.ID != "" && el.ID == target.ID && el.Role == target.Role && el.Name == target.Name && el.Bounds == target.Bounds {
			return i
		}
	}
	for i, el := range elems {
		if el.Role == target.Role && el.Name == target.Name && el.ParentTitle == target.ParentTitle && el.Bounds == target.Bounds {
			return i
		}
	}
	return -1
}

func hasDuplicateRoleName(elems []grounding.Element, target grounding.Element) bool {
	count := 0
	for _, el := range elems {
		if !el.Enabled || el.Sensitive || !el.Bounds.Valid() {
			continue
		}
		if el.Role == target.Role && el.Name == target.Name {
			count++
			if count > 1 {
				return true
			}
		}
	}
	return false
}

func findFreshMatchingAXElement(fresh []grounding.Element, orig grounding.Element, origNeighborFP string, maxDriftPx float64) (grounding.Element, int, bool) {
	type candMatch struct {
		el  grounding.Element
		idx int
	}
	origC := orig.Center()
	var candidates []candMatch
	var idMatches []candMatch
	for i, cand := range fresh {
		if !cand.Enabled || cand.Sensitive || !cand.Bounds.Valid() {
			continue
		}
		if cand.Role != orig.Role || cand.Name != orig.Name {
			continue
		}
		if orig.ID != "" && cand.ID != "" && cand.ID != orig.ID {
			continue
		}
		cm := candMatch{el: cand, idx: i}
		candidates = append(candidates, cm)
		if orig.ID != "" && cand.ID == orig.ID {
			idMatches = append(idMatches, cm)
		}
	}
	if len(idMatches) > 0 {
		candidates = idMatches
	}
	if len(candidates) == 0 {
		return grounding.Element{}, -1, false
	}
	if len(candidates) == 1 {
		cm := candidates[0]
		cc := cm.el.Center()
		if math.Hypot(cc.X-origC.X, cc.Y-origC.Y) <= maxDriftPx {
			return cm.el, cm.idx, true
		}
		return grounding.Element{}, -1, false
	}
	// Multiple elements share identical (Role, Name) with no unique ID separating them:
	// require an exact, unique NeighborFingerprint match (fail closed if missing, 0, or >1).
	wantFP := strings.TrimSpace(origNeighborFP)
	if wantFP == "" {
		return grounding.Element{}, -1, false
	}
	var fpMatches []candMatch
	for _, cm := range candidates {
		if computeNeighborFingerprint(fresh, cm.idx) == wantFP {
			fpMatches = append(fpMatches, cm)
		}
	}
	if len(fpMatches) != 1 {
		return grounding.Element{}, -1, false
	}
	cm := fpMatches[0]
	cc := cm.el.Center()
	if math.Hypot(cc.X-origC.X, cc.Y-origC.Y) <= maxDriftPx {
		return cm.el, cm.idx, true
	}
	return grounding.Element{}, -1, false
}

func isInteractiveAXRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	for _, tok := range []string{
		"button", "link", "hyperlink", "textfield", "textarea", "searchfield",
		"combobox", "tab", "menuitem", "checkbox", "radio", "switch", "slider", "edit",
	} {
		if strings.Contains(r, tok) {
			return true
		}
	}
	return false
}

func rectsIntersect(a, b domain.Rect) bool {
	return a.X < b.X+b.Width && a.X+a.Width > b.X &&
		a.Y < b.Y+b.Height && a.Y+a.Height > b.Y
}

func intersectRects(a, b domain.Rect) domain.Rect {
	x0 := math.Max(a.X, b.X)
	y0 := math.Max(a.Y, b.Y)
	x1 := math.Min(a.X+a.Width, b.X+b.Width)
	y1 := math.Min(a.Y+a.Height, b.Y+b.Height)
	if x1 <= x0 || y1 <= y0 {
		return domain.Rect{}
	}
	return domain.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}

func tileDesktopBoundsForOS(tile domain.DisplayTransform, goos string) domain.Rect {
	if domain.DesktopUsesPhysicalCoords(goos) {
		if tile.PhysicalBounds.Valid() {
			return tile.PhysicalBounds
		}
		return tile.LogicalBounds
	}
	if tile.LogicalBounds.Valid() {
		return tile.LogicalBounds
	}
	return tile.PhysicalBounds
}

func tileDesktopBounds(tile domain.DisplayTransform) domain.Rect {
	return tileDesktopBoundsForOS(tile, runtime.GOOS)
}

func mapFramePointToDesktopForOS(framePt domain.Point, obs domain.ObservationSnapshot, goos string) (domain.Point, string, error) {
	if !framePt.Valid() {
		return domain.Point{}, "", errors.New("classic: non-finite frame point")
	}
	if len(obs.Layout.Tiles) == 0 || !obs.Layout.EncodedSize.Valid() {
		return framePt, "", nil
	}
	encW, encH := obs.Layout.EncodedSize.Width, obs.Layout.EncodedSize.Height
	px := clampCoord(framePt.X, 0, encW-1)
	py := clampCoord(framePt.Y, 0, encH-1)
	mapped, err := obs.Layout.MapModelPoint(domain.Point{X: px, Y: py})
	if err != nil {
		return domain.Point{}, "", err
	}
	if domain.DesktopUsesPhysicalCoords(goos) {
		if mapped.DesktopPhysical.Valid() {
			return mapped.DesktopPhysical, mapped.DisplayID, nil
		}
		return mapped.DesktopLogical, mapped.DisplayID, nil
	}
	if mapped.DesktopLogical.Valid() {
		return mapped.DesktopLogical, mapped.DisplayID, nil
	}
	return mapped.DesktopPhysical, mapped.DisplayID, nil
}

func mapActionFrameToDesktopForOS(act *domain.Action, obs domain.ObservationSnapshot, goos string) error {
	if act == nil || len(obs.Layout.Tiles) == 0 || !obs.Layout.EncodedSize.Valid() {
		return nil
	}
	assignDisp := func(dispID string) {
		if act.DisplayID == "" && dispID != "" {
			act.DisplayID = dispID
		}
	}
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove, domain.ActionScroll:
		if act.Kind == domain.ActionScroll && (act.CoordinateLess || (act.TargetPoint.X == 0 && act.TargetPoint.Y == 0)) {
			break
		}
		pt, dispID, err := mapFramePointToDesktopForOS(act.TargetPoint, obs, goos)
		if err != nil {
			return err
		}
		act.TargetPoint = pt
		assignDisp(dispID)
	case domain.ActionDrag:
		p0, dispID, err := mapFramePointToDesktopForOS(act.TargetPoint, obs, goos)
		if err != nil {
			return err
		}
		p1, _, err := mapFramePointToDesktopForOS(act.EndPoint, obs, goos)
		if err != nil {
			return err
		}
		var mappedWPs []domain.Point
		if len(act.Waypoints) > 0 {
			mappedWPs = make([]domain.Point, len(act.Waypoints))
			for i, wp := range act.Waypoints {
				mwp, _, wErr := mapFramePointToDesktopForOS(wp, obs, goos)
				if wErr != nil {
					return wErr
				}
				mappedWPs[i] = mwp
			}
		}
		act.TargetPoint = p0
		act.EndPoint = p1
		if mappedWPs != nil {
			act.Waypoints = mappedWPs
		}
		assignDisp(dispID)
	}
	return nil
}

func projectDesktopPointToFrameFloatForOS(pt domain.Point, obs domain.ObservationSnapshot, frameW, frameH int, goos string) (domain.Point, bool) {
	if !pt.Valid() || frameW <= 0 || frameH <= 0 || len(obs.Layout.Tiles) == 0 {
		return domain.Point{}, false
	}
	usePhys := domain.DesktopUsesPhysicalCoords(goos)
	tileIdx := -1
	for i, t := range obs.Layout.Tiles {
		if t.ContainsDesktopPoint(pt, usePhys) {
			tileIdx = i
			break
		}
	}
	if tileIdx < 0 {
		return domain.Point{}, false
	}
	tile := obs.Layout.Tiles[tileIdx]
	dispBounds := tileDesktopBoundsForOS(tile, goos)
	if !dispBounds.Valid() {
		return domain.Point{}, false
	}
	encScaleX, encScaleY := 1.0, 1.0
	if obs.Layout.EncodedSize.Valid() {
		encScaleX = float64(frameW) / obs.Layout.EncodedSize.Width
		encScaleY = float64(frameH) / obs.Layout.EncodedSize.Height
	}
	if tile.RotationDegrees != 0 {
		if obs.Layout.Validate() != nil {
			return domain.Point{}, false
		}
		mp, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, pt, usePhys)
		if err != nil {
			return domain.Point{}, false
		}
		return domain.Point{X: mp.X * encScaleX, Y: mp.Y * encScaleY}, true
	}
	contentRect := tile.ContentTileRect()
	if !contentRect.Valid() {
		contentRect = tile.TileRect
	}
	var tileImgRect domain.Rect
	if contentRect.Valid() && obs.Layout.EncodedSize.Valid() {
		tileImgRect = domain.Rect{
			X:      contentRect.X * encScaleX,
			Y:      contentRect.Y * encScaleY,
			Width:  contentRect.Width * encScaleX,
			Height: contentRect.Height * encScaleY,
		}
	} else if len(obs.Layout.Tiles) == 1 {
		tileImgRect = domain.Rect{Width: float64(frameW), Height: float64(frameH)}
	} else {
		return domain.Point{}, false
	}
	if !tileImgRect.Valid() {
		return domain.Point{}, false
	}
	fx := tileImgRect.X + (pt.X-dispBounds.X)*(tileImgRect.Width/dispBounds.Width)
	fy := tileImgRect.Y + (pt.Y-dispBounds.Y)*(tileImgRect.Height/dispBounds.Height)
	return domain.Point{X: fx, Y: fy}, true
}

func projectAXElementToImageBoundsForOS(el grounding.Element, obs domain.ObservationSnapshot, imgW, imgH int, goos string) (domain.Rect, bool) {
	if !el.Bounds.Valid() || imgW <= 0 || imgH <= 0 {
		return domain.Rect{}, false
	}
	if len(obs.Layout.Tiles) == 0 {
		proj := grounding.ProjectBoundsToFramePx(el.Bounds, domain.Rect{Width: float64(imgW), Height: float64(imgH)}, imgW, imgH)
		return proj, proj.Valid()
	}
	usePhys := domain.DesktopUsesPhysicalCoords(goos)
	tileIdx := -1
	if len(obs.Layout.Tiles) == 1 {
		tileIdx = 0
	} else {
		center := el.Center()
		for i, t := range obs.Layout.Tiles {
			if t.ContainsDesktopPoint(center, usePhys) {
				tileIdx = i
				break
			}
		}
		if tileIdx < 0 {
			for i, t := range obs.Layout.Tiles {
				if rectsIntersect(el.Bounds, tileDesktopBoundsForOS(t, goos)) {
					tileIdx = i
					break
				}
			}
		}
	}
	if tileIdx < 0 {
		return domain.Rect{}, false
	}
	tile := obs.Layout.Tiles[tileIdx]
	dispBounds := tileDesktopBoundsForOS(tile, goos)
	if !dispBounds.Valid() {
		return domain.Rect{}, false
	}
	encScaleX, encScaleY := 1.0, 1.0
	contentRect := tile.ContentTileRect()
	if !contentRect.Valid() {
		contentRect = tile.TileRect
	}
	if obs.Layout.EncodedSize.Valid() {
		encScaleX = float64(imgW) / obs.Layout.EncodedSize.Width
		encScaleY = float64(imgH) / obs.Layout.EncodedSize.Height
	}
	var tileImgRect domain.Rect
	if contentRect.Valid() && obs.Layout.EncodedSize.Valid() {
		tileImgRect = domain.Rect{
			X:      contentRect.X * encScaleX,
			Y:      contentRect.Y * encScaleY,
			Width:  contentRect.Width * encScaleX,
			Height: contentRect.Height * encScaleY,
		}
	} else if contentRect.Valid() {
		tileImgRect = contentRect
	} else if len(obs.Layout.Tiles) == 1 {
		tileImgRect = domain.Rect{Width: float64(imgW), Height: float64(imgH)}
	} else {
		return domain.Rect{}, false
	}
	if !tileImgRect.Valid() {
		return domain.Rect{}, false
	}
	if tile.RotationDegrees != 0 {
		if obs.Layout.Validate() != nil {
			return domain.Rect{}, false
		}
		eps := 1e-3
		x0 := clampCoord(el.Bounds.X, dispBounds.X, dispBounds.X+dispBounds.Width-eps)
		y0 := clampCoord(el.Bounds.Y, dispBounds.Y, dispBounds.Y+dispBounds.Height-eps)
		x1 := clampCoord(el.Bounds.X+el.Bounds.Width, dispBounds.X, dispBounds.X+dispBounds.Width-eps)
		y1 := clampCoord(el.Bounds.Y+el.Bounds.Height, dispBounds.Y, dispBounds.Y+dispBounds.Height-eps)
		if x1 <= x0 || y1 <= y0 {
			return domain.Rect{}, false
		}
		p0, err0 := obs.Layout.MapDesktopPointToModel(tile.DisplayID, domain.Point{X: x0, Y: y0}, usePhys)
		p1, err1 := obs.Layout.MapDesktopPointToModel(tile.DisplayID, domain.Point{X: x1, Y: y1}, usePhys)
		if err0 == nil && err1 == nil {
			minX := clampCoord(math.Min(p0.X, p1.X)*encScaleX, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
			maxX := clampCoord(math.Max(p0.X, p1.X)*encScaleX, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
			minY := clampCoord(math.Min(p0.Y, p1.Y)*encScaleY, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
			maxY := clampCoord(math.Max(p0.Y, p1.Y)*encScaleY, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
			if maxX > minX && maxY > minY {
				return domain.Rect{X: minX, Y: minY, Width: maxX - minX, Height: maxY - minY}, true
			}
		}
		return domain.Rect{}, false
	}
	sx := tileImgRect.Width / dispBounds.Width
	sy := tileImgRect.Height / dispBounds.Height
	x0 := clampCoord(tileImgRect.X+(el.Bounds.X-dispBounds.X)*sx, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
	y0 := clampCoord(tileImgRect.Y+(el.Bounds.Y-dispBounds.Y)*sy, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
	x1 := clampCoord(tileImgRect.X+(el.Bounds.X+el.Bounds.Width-dispBounds.X)*sx, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
	y1 := clampCoord(tileImgRect.Y+(el.Bounds.Y+el.Bounds.Height-dispBounds.Y)*sy, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
	if x1 <= x0 || y1 <= y0 {
		return domain.Rect{}, false
	}
	return domain.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}, true
}

func isAddressBarNavigationIntent(goal string, act domain.Action) bool {
	var text string
	if strings.TrimSpace(act.Summary) == "" && strings.TrimSpace(act.Text) == "" {
		text = strings.ToLower(goal)
	} else {
		text = strings.ToLower(act.Summary + " " + act.Text)
	}
	for _, kw := range []string{
		"address bar",
		"url bar",
		"omnibox",
		"地址栏",
		"网址栏",
		"http://",
		"https://",
	} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

func projectAXElementsForObservation(origEls []grounding.Element, obs domain.ObservationSnapshot, frameW, frameH int, goos string) (projFrameElems []grounding.Element, projOrigMap []grounding.Element) {
	projFrameElems = make([]grounding.Element, 0, len(origEls))
	projOrigMap = make([]grounding.Element, 0, len(origEls))
	for _, el := range origEls {
		proj, ok := projectAXElementToImageBoundsForOS(el, obs, frameW, frameH, goos)
		if !ok || !proj.Valid() {
			continue
		}
		cp := el
		cp.Bounds = proj
		projFrameElems = append(projFrameElems, cp)
		projOrigMap = append(projOrigMap, el)
	}
	return projFrameElems, projOrigMap
}

func snapActionPointToUniqueLocalAX(
	origDesktopPt domain.Point,
	targetOrSummary string,
	origEls []grounding.Element,
	obs domain.ObservationSnapshot,
	goos string,
	preferWebContent bool,
) (domain.Point, string, bool) {
	pt, dispID, _, _, ok := snapActionPointToUniqueLocalAXWithElem(origDesktopPt, targetOrSummary, origEls, obs, goos, preferWebContent)
	return pt, dispID, ok
}

func snapActionPointToUniqueLocalAXWithElem(
	origDesktopPt domain.Point,
	targetOrSummary string,
	origEls []grounding.Element,
	obs domain.ObservationSnapshot,
	goos string,
	preferWebContent bool,
) (domain.Point, string, *grounding.Element, int, bool) {
	if !origDesktopPt.Valid() || len(origEls) == 0 {
		return domain.Point{}, "", nil, -1, false
	}
	frameW, frameH := 0, 0
	if obs.Layout.EncodedSize.Valid() {
		frameW = int(obs.Layout.EncodedSize.Width)
		frameH = int(obs.Layout.EncodedSize.Height)
	}
	hasLayout := frameW > 0 && frameH > 0 && len(obs.Layout.Tiles) > 0
	if !hasLayout {
		matched, ok := grounding.SnapPointToUniqueLocalAX(origDesktopPt, targetOrSummary, origEls, grounding.DefaultLocalAXSnapRadiusPx, preferWebContent)
		if !ok {
			return domain.Point{}, "", nil, -1, false
		}
		idx := findElementIndex(origEls, matched)
		cp := matched
		return matched.Center(), "", &cp, idx, true
	}
	localPt, ok := projectDesktopPointToFrameFloatForOS(origDesktopPt, obs, frameW, frameH, goos)
	if !ok {
		return domain.Point{}, "", nil, -1, false
	}
	projFrameElems, projOrigMap := projectAXElementsForObservation(origEls, obs, frameW, frameH, goos)
	matched, ok := grounding.SnapPointToUniqueLocalAX(localPt, targetOrSummary, projFrameElems, grounding.DefaultLocalAXSnapRadiusPx, preferWebContent)
	if !ok {
		return domain.Point{}, "", nil, -1, false
	}
	_, dispID, _ := mapFramePointToDesktopForOS(matched.Center(), obs, goos)
	for i, pe := range projFrameElems {
		if pe.ID == matched.ID && pe.Role == matched.Role && pe.Name == matched.Name && pe.ParentTitle == matched.ParentTitle && pe.Bounds == matched.Bounds {
			origEl := projOrigMap[i]
			origIdx := findElementIndex(origEls, origEl)
			return origEl.Center(), dispID, &origEl, origIdx, true
		}
	}
	desktopPt, dID, mapErr := mapFramePointToDesktopForOS(matched.Center(), obs, goos)
	if mapErr != nil {
		return domain.Point{}, "", nil, -1, false
	}
	return desktopPt, dID, nil, -1, true
}

func resolveGroundedActionPointForOS(
	ctx context.Context,
	vlm grounding.VLMResolver,
	mode string,
	target string,
	origDesktopPt domain.Point,
	origEls []grounding.Element,
	axTruncated bool,
	obs domain.ObservationSnapshot,
	goos string,
) (domain.Point, string, error) {
	pt, dispID, _, err := resolveGroundedActionPointWithWebPref(ctx, vlm, mode, target, origDesktopPt, origEls, axTruncated, obs, goos, false)
	return pt, dispID, err
}

func resolveGroundedActionPointWithWebPref(
	ctx context.Context,
	vlm grounding.VLMResolver,
	mode string,
	target string,
	origDesktopPt domain.Point,
	origEls []grounding.Element,
	axTruncated bool,
	obs domain.ObservationSnapshot,
	goos string,
	preferWebContent bool,
) (domain.Point, string, string, error) {
	pt, dispID, source, _, _, err := resolveGroundedActionPointWithAX(ctx, vlm, mode, target, origDesktopPt, origEls, axTruncated, obs, goos, preferWebContent)
	return pt, dispID, source, err
}

func resolveGroundedActionPointWithAX(
	ctx context.Context,
	vlm grounding.VLMResolver,
	mode string,
	target string,
	origDesktopPt domain.Point,
	origEls []grounding.Element,
	axTruncated bool,
	obs domain.ObservationSnapshot,
	goos string,
	preferWebContent bool,
) (domain.Point, string, string, *grounding.Element, int, error) {
	frameW, frameH := 0, 0
	if obs.Layout.EncodedSize.Valid() {
		frameW = int(obs.Layout.EncodedSize.Width)
		frameH = int(obs.Layout.EncodedSize.Height)
	}
	hasLayout := frameW > 0 && frameH > 0 && len(obs.Layout.Tiles) > 0
	reqPt := origDesktopPt
	gReq := grounding.ResolveRequest{
		Mode:              mode,
		Target:            target,
		PreferWebContent:  preferWebContent,
		RawPoint:          &reqPt,
		Elements:          origEls,
		SnapshotTruncated: axTruncated,
		FrameJPEG:         obs.EncodedJPEG,
		FrameWidth:        frameW,
		FrameHeight:       frameH,
	}
	var (
		projOrigMap    []grounding.Element
		projFrameElems []grounding.Element
	)
	if hasLayout {
		if fp, ok := projectDesktopPointToFrameFloatForOS(origDesktopPt, obs, frameW, frameH, goos); ok {
			reqPt = fp
			gReq.RawPoint = &reqPt
		} else {
			// Never mix an unprojected off-screen desktop point with frame-space elements during HitTest.
			gReq.RawPoint = nil
		}
		// Always project elements via projectAXElementToImageBoundsForOS so ContentTileRect/Padding,
		// multi-display compositions, and rotated displays share one exact frame pixel space.
		projFrameElems, projOrigMap = projectAXElementsForObservation(origEls, obs, frameW, frameH, goos)
		gReq.Elements = projFrameElems
	}

	gRes, gErr := grounding.ResolveTarget(ctx, vlm, gReq)
	if gErr != nil {
		return domain.Point{}, "", "", nil, -1, gErr
	}
	if !hasLayout {
		var matchedEl *grounding.Element
		matchedIdx := -1
		if gRes.MatchedElement != nil {
			cp := *gRes.MatchedElement
			matchedEl = &cp
			matchedIdx = findElementIndex(origEls, cp)
		}
		return gRes.Point, "", gRes.Source, matchedEl, matchedIdx, nil
	}
	if gRes.Source == "raw" {
		if origDesktopPt.Valid() {
			return origDesktopPt, "", gRes.Source, nil, -1, nil
		}
	}
	if (gRes.Source == "ax_exact" || gRes.Source == "ax_spatial") && gRes.MatchedElement != nil {
		m := *gRes.MatchedElement
		if len(projFrameElems) == len(projOrigMap) {
			for i, pe := range projFrameElems {
				if pe.ID == m.ID && pe.Role == m.Role && pe.Name == m.Name && pe.ParentTitle == m.ParentTitle && pe.Bounds == m.Bounds {
					_, dispID, _ := mapFramePointToDesktopForOS(gRes.Point, obs, goos)
					origEl := projOrigMap[i]
					origIdx := findElementIndex(origEls, origEl)
					return origEl.Center(), dispID, gRes.Source, &origEl, origIdx, nil
				}
			}
		}
	}
	desktopPt, dispID, mapErr := mapFramePointToDesktopForOS(gRes.Point, obs, goos)
	if mapErr != nil {
		return domain.Point{}, "", "", nil, -1, fmt.Errorf("classic: map grounded frame point to desktop failed: %w", mapErr)
	}
	return desktopPt, dispID, gRes.Source, nil, -1, nil
}

func visibleAXFilterBounds(obs domain.ObservationSnapshot) domain.Rect {
	win := obs.ActiveWindow.Bounds
	if len(obs.Layout.Tiles) == 1 {
		disp := tileDesktopBounds(obs.Layout.Tiles[0])
		if win.Valid() && disp.Valid() {
			if inter := intersectRects(win, disp); inter.Valid() {
				return inter
			}
			return win
		}
		if disp.Valid() {
			return disp
		}
	}
	return win
}

func clampCoord(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// projectAXElementToImageBounds projects an element's desktop bounds (logical points on
// macOS/Linux, physical desktop pixels on Windows) into the actual decoded pixel coordinates
// of obs.EncodedJPEG, accurately handling Retina 2x scaling, downsampled JPEGs, multi-tile
// offsets, padding insets, and rotated displays.
func projectAXElementToImageBounds(el grounding.Element, obs domain.ObservationSnapshot, imgW, imgH int) (domain.Rect, bool) {
	if !el.Bounds.Valid() || imgW <= 0 || imgH <= 0 {
		return domain.Rect{}, false
	}
	if len(obs.Layout.Tiles) == 0 {
		proj := grounding.ProjectBoundsToFramePx(el.Bounds, domain.Rect{Width: float64(imgW), Height: float64(imgH)}, imgW, imgH)
		return proj, proj.Valid()
	}

	usePhys := domain.DesktopUsesPhysicalCoords(runtime.GOOS)
	tileIdx := -1
	if len(obs.Layout.Tiles) == 1 {
		tileIdx = 0
	} else {
		center := el.Center()
		for i, t := range obs.Layout.Tiles {
			if t.ContainsDesktopPoint(center, usePhys) {
				tileIdx = i
				break
			}
		}
		if tileIdx < 0 {
			for i, t := range obs.Layout.Tiles {
				if rectsIntersect(el.Bounds, tileDesktopBounds(t)) {
					tileIdx = i
					break
				}
			}
		}
	}
	if tileIdx < 0 {
		return domain.Rect{}, false
	}
	tile := obs.Layout.Tiles[tileIdx]
	dispBounds := tileDesktopBounds(tile)
	if !dispBounds.Valid() {
		return domain.Rect{}, false
	}

	encScaleX, encScaleY := 1.0, 1.0
	contentRect := tile.ContentTileRect()
	if !contentRect.Valid() {
		contentRect = tile.TileRect
	}
	if obs.Layout.EncodedSize.Valid() {
		encScaleX = float64(imgW) / obs.Layout.EncodedSize.Width
		encScaleY = float64(imgH) / obs.Layout.EncodedSize.Height
	}
	var tileImgRect domain.Rect
	if contentRect.Valid() && obs.Layout.EncodedSize.Valid() {
		tileImgRect = domain.Rect{
			X:      contentRect.X * encScaleX,
			Y:      contentRect.Y * encScaleY,
			Width:  contentRect.Width * encScaleX,
			Height: contentRect.Height * encScaleY,
		}
	} else if contentRect.Valid() {
		tileImgRect = contentRect
	} else if len(obs.Layout.Tiles) == 1 {
		tileImgRect = domain.Rect{Width: float64(imgW), Height: float64(imgH)}
	} else {
		return domain.Rect{}, false
	}
	if !tileImgRect.Valid() {
		return domain.Rect{}, false
	}

	if tile.RotationDegrees != 0 {
		if obs.Layout.Validate() != nil {
			return domain.Rect{}, false
		}
		eps := 1e-3
		x0 := clampCoord(el.Bounds.X, dispBounds.X, dispBounds.X+dispBounds.Width-eps)
		y0 := clampCoord(el.Bounds.Y, dispBounds.Y, dispBounds.Y+dispBounds.Height-eps)
		x1 := clampCoord(el.Bounds.X+el.Bounds.Width, dispBounds.X, dispBounds.X+dispBounds.Width-eps)
		y1 := clampCoord(el.Bounds.Y+el.Bounds.Height, dispBounds.Y, dispBounds.Y+dispBounds.Height-eps)
		if x1 <= x0 || y1 <= y0 {
			return domain.Rect{}, false
		}
		p0, err0 := obs.Layout.MapDesktopPointToModel(tile.DisplayID, domain.Point{X: x0, Y: y0}, usePhys)
		p1, err1 := obs.Layout.MapDesktopPointToModel(tile.DisplayID, domain.Point{X: x1, Y: y1}, usePhys)
		if err0 == nil && err1 == nil {
			minX := math.Min(p0.X, p1.X) * encScaleX
			maxX := math.Max(p0.X, p1.X) * encScaleX
			minY := math.Min(p0.Y, p1.Y) * encScaleY
			maxY := math.Max(p0.Y, p1.Y) * encScaleY
			minX = clampCoord(minX, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
			maxX = clampCoord(maxX, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
			minY = clampCoord(minY, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
			maxY = clampCoord(maxY, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
			if maxX > minX && maxY > minY {
				return domain.Rect{X: minX, Y: minY, Width: maxX - minX, Height: maxY - minY}, true
			}
		}
		return domain.Rect{}, false
	}

	sx := tileImgRect.Width / dispBounds.Width
	sy := tileImgRect.Height / dispBounds.Height
	x0 := clampCoord(tileImgRect.X+(el.Bounds.X-dispBounds.X)*sx, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
	y0 := clampCoord(tileImgRect.Y+(el.Bounds.Y-dispBounds.Y)*sy, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
	x1 := clampCoord(tileImgRect.X+(el.Bounds.X+el.Bounds.Width-dispBounds.X)*sx, tileImgRect.X, tileImgRect.X+tileImgRect.Width)
	y1 := clampCoord(tileImgRect.Y+(el.Bounds.Y+el.Bounds.Height-dispBounds.Y)*sy, tileImgRect.Y, tileImgRect.Y+tileImgRect.Height)
	if x1 <= x0 || y1 <= y0 {
		return domain.Rect{}, false
	}
	return domain.Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}, true
}

// buildPlannerSoMImage preserves the SoM-only entry point for callers/tests without a live cursor.
func buildPlannerSoMImage(obs domain.ObservationSnapshot, elements []grounding.Element) ([]byte, []grounding.Element, bool) {
	return buildPlannerVisualImage(obs, elements, nil)
}

// buildPlannerVisualImage decodes a copy of obs.EncodedJPEG (NEVER mutating obs.EncodedJPEG),
// optionally renders numbered Set-of-Marks badges [1..N] via grounding.RenderSoMOverlay and/or
// composites a crisp 14x20 white-outlined black arrow cursor at cursorPt.
func buildPlannerVisualImage(obs domain.ObservationSnapshot, elements []grounding.Element, cursorPt *domain.Point) ([]byte, []grounding.Element, bool) {
	return buildPlannerVisualImageWithLanding(obs, elements, cursorPt, nil)
}

func buildPlannerVisualImageWithLanding(obs domain.ObservationSnapshot, elements []grounding.Element, cursorPt, landingPt *domain.Point) ([]byte, []grounding.Element, bool) {
	if len(obs.EncodedJPEG) == 0 {
		return nil, elements, false
	}
	hasSoMCandidate := false
	for _, el := range elements {
		if !el.Sensitive && el.Enabled && el.Bounds.Valid() {
			hasSoMCandidate = true
			break
		}
	}
	hasCursorCandidate := cursorPt != nil && cursorPt.Valid()
	hasLandingCandidate := landingPt != nil && landingPt.Valid()
	if !hasSoMCandidate && !hasCursorCandidate && !hasLandingCandidate {
		return nil, elements, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(obs.EncodedJPEG))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || int64(cfg.Width)*int64(cfg.Height) > 32*1024*1024 {
		return nil, elements, false
	}
	var alignedAX []grounding.Element
	var scaledElems []grounding.Element
	if hasSoMCandidate {
		alignedAX = make([]grounding.Element, 0, min(len(elements), maxPlannerAXElements))
		scaledElems = make([]grounding.Element, 0, min(len(elements), maxPlannerAXElements))
		for _, el := range elements {
			if len(alignedAX) >= maxPlannerAXElements {
				break
			}
			if el.Sensitive || !el.Enabled || !el.Bounds.Valid() {
				continue
			}
			scaledBounds, ok := projectAXElementToImageBounds(el, obs, cfg.Width, cfg.Height)
			if !ok || !scaledBounds.Valid() {
				continue
			}
			cp := el
			cp.Bounds = scaledBounds
			alignedAX = append(alignedAX, el)
			scaledElems = append(scaledElems, cp)
		}
	}
	cursorPX, cursorPY, cursorOK := 0, 0, false
	if hasCursorCandidate {
		cursorPX, cursorPY, cursorOK = projectDesktopPointToImagePoint(*cursorPt, obs, cfg.Width, cfg.Height)
	}
	landingPX, landingPY, landingOK := 0, 0, false
	if hasLandingCandidate {
		landingPX, landingPY, landingOK = projectDesktopPointToImagePoint(*landingPt, obs, cfg.Width, cfg.Height)
	}
	if len(alignedAX) == 0 && !cursorOK && !landingOK {
		return nil, elements, false
	}
	img, err := jpeg.Decode(bytes.NewReader(obs.EncodedJPEG))
	if err != nil || img == nil || img.Bounds().Empty() || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil, elements, false
	}
	var canvas *image.RGBA
	outAX := elements
	if len(alignedAX) > 0 {
		annotated, badges := grounding.RenderSoMOverlay(img, scaledElems, maxPlannerAXElements)
		if annotated != nil && len(badges) == len(alignedAX) {
			canvas = annotated
			outAX = alignedAX
		}
	}
	if canvas == nil {
		if !cursorOK && !landingOK {
			return nil, elements, false
		}
		sb := img.Bounds()
		canvas = image.NewRGBA(image.Rect(0, 0, sb.Dx(), sb.Dy()))
		draw.Draw(canvas, canvas.Bounds(), img, sb.Min, draw.Src)
	}
	if landingOK {
		drawLandingCrosshair(canvas, landingPX, landingPY)
	}
	if cursorOK {
		drawCompositeCursorArrow(canvas, cursorPX, cursorPY)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: somPlannerJPEGQuality}); err != nil || buf.Len() == 0 {
		return nil, elements, false
	}
	return buf.Bytes(), outAX, true
}

// projectDesktopPointToImagePoint projects a desktop point using the exact same coordinate
// mapping rules as projectAXElementToImageBounds (Retina, downsampling, multi-tile, rotation).
// Off-tile points return ok=false instead of clamping onto an unrelated display edge.
func projectDesktopPointToImagePoint(pt domain.Point, obs domain.ObservationSnapshot, imgW, imgH int) (int, int, bool) {
	if !pt.Valid() || imgW <= 0 || imgH <= 0 {
		return 0, 0, false
	}
	var fx, fy float64
	if len(obs.Layout.Tiles) == 0 {
		if pt.X < 0 || pt.Y < 0 || pt.X >= float64(imgW) || pt.Y >= float64(imgH) {
			return 0, 0, false
		}
		fx, fy = pt.X, pt.Y
	} else {
		usePhys := domain.DesktopUsesPhysicalCoords(runtime.GOOS)
		tileIdx := -1
		for i, t := range obs.Layout.Tiles {
			if t.ContainsDesktopPoint(pt, usePhys) {
				tileIdx = i
				break
			}
		}
		if tileIdx < 0 {
			return 0, 0, false
		}
		tile := obs.Layout.Tiles[tileIdx]
		dispBounds := tileDesktopBounds(tile)
		if !dispBounds.Valid() {
			return 0, 0, false
		}
		encScaleX, encScaleY := 1.0, 1.0
		contentRect := tile.ContentTileRect()
		if !contentRect.Valid() {
			contentRect = tile.TileRect
		}
		if obs.Layout.EncodedSize.Valid() {
			encScaleX = float64(imgW) / obs.Layout.EncodedSize.Width
			encScaleY = float64(imgH) / obs.Layout.EncodedSize.Height
		}
		var tileImgRect domain.Rect
		if contentRect.Valid() && obs.Layout.EncodedSize.Valid() {
			tileImgRect = domain.Rect{
				X:      contentRect.X * encScaleX,
				Y:      contentRect.Y * encScaleY,
				Width:  contentRect.Width * encScaleX,
				Height: contentRect.Height * encScaleY,
			}
		} else if contentRect.Valid() {
			tileImgRect = contentRect
		} else if len(obs.Layout.Tiles) == 1 {
			tileImgRect = domain.Rect{Width: float64(imgW), Height: float64(imgH)}
		} else {
			return 0, 0, false
		}
		if !tileImgRect.Valid() {
			return 0, 0, false
		}
		if tile.RotationDegrees != 0 {
			if obs.Layout.Validate() != nil {
				return 0, 0, false
			}
			mp, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, pt, usePhys)
			if err != nil {
				return 0, 0, false
			}
			fx = mp.X * encScaleX
			fy = mp.Y * encScaleY
			if fx < tileImgRect.X-1e-3 || fx > tileImgRect.X+tileImgRect.Width+1e-3 ||
				fy < tileImgRect.Y-1e-3 || fy > tileImgRect.Y+tileImgRect.Height+1e-3 {
				return 0, 0, false
			}
		} else {
			sx := tileImgRect.Width / dispBounds.Width
			sy := tileImgRect.Height / dispBounds.Height
			fx = tileImgRect.X + (pt.X-dispBounds.X)*sx
			fy = tileImgRect.Y + (pt.Y-dispBounds.Y)*sy
		}
	}
	px := int(math.Round(fx))
	py := int(math.Round(fy))
	if px < 0 {
		px = 0
	} else if px >= imgW {
		px = imgW - 1
	}
	if py < 0 {
		py = 0
	} else if py >= imgH {
		py = imgH - 1
	}
	return px, py, true
}

// 14x20 standard pointer arrow mask ('B' = black fill, 'W' = 1px white outline).
// Anchor offset (dx = col - 1, dy = row - 1) places the exact tip 'B' at (px, py).
var compositeCursorArrowMask = [20]string{
	"WWW...........",
	"WBW...........",
	"WBBW..........",
	"WBBBW.........",
	"WBBBBW........",
	"WBBBBBW.......",
	"WBBBBBBW......",
	"WBBBBBBBW.....",
	"WBBBBBBBBW....",
	"WBBBBBBBBBW...",
	"WBBBBBBBBBBW..",
	"WBBBBBBBBBBBW.",
	"WBBBBBBWWWWWW.",
	"WBBBWBBBW.....",
	"WBBW.WBBBW....",
	"WBW..WBBBW....",
	"WW....WBBBW...",
	"......WBBBW...",
	".......WBBW...",
	".......WWWW...",
}

func drawCompositeCursorArrow(dst *image.RGBA, px, py int) {
	if dst == nil {
		return
	}
	b := dst.Bounds()
	black := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for row, line := range compositeCursorArrowMask {
		y := py + row - 1
		if y < b.Min.Y || y >= b.Max.Y {
			continue
		}
		for col := 0; col < len(line); col++ {
			ch := line[col]
			if ch == '.' {
				continue
			}
			x := px + col - 1
			if x < b.Min.X || x >= b.Max.X {
				continue
			}
			if ch == 'B' {
				dst.SetRGBA(x, y, black)
			} else if ch == 'W' {
				dst.SetRGBA(x, y, white)
			}
		}
	}
}

func drawLandingCrosshair(dst *image.RGBA, px, py int) {
	if dst == nil {
		return
	}
	b := dst.Bounds()
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	red := color.RGBA{R: 255, G: 32, B: 32, A: 255}
	set := func(x, y int, c color.RGBA) {
		if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
			dst.SetRGBA(x, y, c)
		}
	}
	const rad = 12
	for dy := -rad - 1; dy <= rad+1; dy++ {
		for dx := -rad - 1; dx <= rad+1; dx++ {
			dist := math.Hypot(float64(dx), float64(dy))
			if dist >= rad-1.5 && dist <= rad+1.5 {
				if dist >= rad-0.7 && dist <= rad+0.7 {
					set(px+dx, py+dy, red)
				} else {
					set(px+dx, py+dy, white)
				}
			}
		}
	}
	for d := -rad - 5; d <= rad+5; d++ {
		if absInt(d) < 3 {
			continue
		}
		set(px+d, py-1, white)
		set(px+d, py+1, white)
		set(px-1, py+d, white)
		set(px+1, py+d, white)
	}
	for d := -rad - 5; d <= rad+5; d++ {
		set(px+d, py, red)
		set(px, py+d, red)
	}
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			set(px+dx, py+dy, red)
		}
	}
}

func displayTopologySignature(obs domain.ObservationSnapshot) string {
	if len(obs.Layout.Tiles) == 0 && !obs.Layout.EncodedSize.Valid() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "enc=%.0fx%.0f;", obs.Layout.EncodedSize.Width, obs.Layout.EncodedSize.Height)
	for _, t := range obs.Layout.Tiles {
		fmt.Fprintf(&b, "%s|p=%.0f,%.0f,%.0f,%.0f|l=%.0f,%.0f,%.0f,%.0f|r=%.0f,%.0f,%.0f,%.0f|rot=%d;",
			t.DisplayID,
			t.PhysicalBounds.X, t.PhysicalBounds.Y, t.PhysicalBounds.Width, t.PhysicalBounds.Height,
			t.LogicalBounds.X, t.LogicalBounds.Y, t.LogicalBounds.Width, t.LogicalBounds.Height,
			t.TileRect.X, t.TileRect.Y, t.TileRect.Width, t.TileRect.Height,
			t.RotationDegrees,
		)
	}
	return b.String()
}

func focusedContextWithinAuthorizedBounds(fc *FocusedContext, obs domain.ObservationSnapshot) bool {
	if fc == nil || !fc.Bounds.Valid() || fc.Bounds.Width <= 0 || fc.Bounds.Height <= 0 {
		return false
	}
	if len(obs.Layout.Tiles) > 0 {
		win := obs.ActiveWindow.Bounds
		for _, t := range obs.Layout.Tiles {
			disp := tileDesktopBounds(t)
			if !disp.Valid() {
				continue
			}
			authRect := disp
			if win.Valid() {
				inter := intersectRects(win, disp)
				if !inter.Valid() {
					continue
				}
				authRect = inter
			}
			if rectsIntersect(fc.Bounds, authRect) {
				return true
			}
		}
		return false
	}
	visibleBounds := visibleAXFilterBounds(obs)
	return visibleBounds.Valid() && visibleBounds.Width > 0 && visibleBounds.Height > 0 && rectsIntersect(fc.Bounds, visibleBounds)
}

func formatFocusedContext(fc *FocusedContext) string {
	if fc == nil {
		return ""
	}
	role := sanitizePromptField(fc.Role, 64)
	name := sanitizePromptField(fc.Name, 128)
	sel := sanitizePromptField(fc.SelectedText, 512)
	if role == "" && name == "" && sel == "" {
		return ""
	}
	var parts []string
	if role != "" || name != "" {
		if name != "" {
			parts = append(parts, fmt.Sprintf("[role=%q, name=%q]", role, name))
		} else {
			parts = append(parts, fmt.Sprintf("[role=%q]", role))
		}
	}
	if sel != "" {
		parts = append(parts, fmt.Sprintf("selected_text=%q", sel))
	}
	return strings.Join(parts, " ")
}

func filterAndCapAXElements(raw []grounding.Element, windowBounds domain.Rect, limit int) []grounding.Element {
	if limit <= 0 || len(raw) == 0 {
		return nil
	}
	type rankedElem struct {
		el    grounding.Element
		score int
	}
	ranked := make([]rankedElem, 0, min(len(raw), limit*2))
	for _, el := range raw {
		if el.Sensitive || !el.Enabled || !el.Bounds.Valid() {
			continue
		}
		if strings.TrimSpace(el.Role) == "" && strings.TrimSpace(el.Name) == "" {
			continue
		}
		if windowBounds.Valid() && !rectsIntersect(el.Bounds, windowBounds) {
			continue
		}
		score := 0
		if el.Focused {
			score += 100
		}
		if isInteractiveAXRole(el.Role) {
			score += 10
		}
		if strings.TrimSpace(el.Name) != "" {
			score += 2
		}
		ranked = append(ranked, rankedElem{el: el, score: score})
	}
	slices.SortStableFunc(ranked, func(a, b rankedElem) int {
		return b.score - a.score
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]grounding.Element, len(ranked))
	for i, r := range ranked {
		out[i] = r.el
	}
	return out
}

func isEditableFocusAXRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return false
	}
	if r == "tab" || r == "axtab" || r == "axtabgroup" || r == "tabitem" || r == "tabcontrol" || r == "systabcontrol32" {
		return false
	}
	for _, deny := range []string{
		"static", "button", "checkbox", "check box", "menuitem", "menu item",
		"menubar", "menu bar", "link", "slider", "switch",
		"toolbar", "scrollbar", "scroll bar",
	} {
		if strings.Contains(r, deny) {
			return false
		}
	}
	for _, tok := range []string{
		"textfield", "textarea", "searchfield", "combobox", "edit",
		"text", "gridcell", "cell", "document", "webarea",
		"renderwidget", "mozillawindowclass", "canvas", "sheet", "table", "grid",
	} {
		if strings.Contains(r, tok) {
			return true
		}
	}
	return false
}

func resolveHitAXElementWithIndex(
	rawAXEls []grounding.Element,
	targetPt domain.Point,
	stepBefore domain.ObservationSnapshot,
) (*grounding.Element, int) {
	if len(rawAXEls) == 0 || !targetPt.Valid() {
		return nil, -1
	}
	if hit, err := grounding.HitTest(targetPt, rawAXEls); err == nil && hit != nil {
		idx := findElementIndex(rawAXEls, *hit)
		return hit, idx
	}
	if stepBefore.Layout.EncodedSize.Valid() && len(stepBefore.Layout.Tiles) == 1 {
		var dispBounds domain.Rect
		if stepBefore.Layout.Tiles[0].LogicalBounds.Valid() {
			dispBounds = stepBefore.Layout.Tiles[0].LogicalBounds
		} else if stepBefore.Layout.Tiles[0].PhysicalBounds.Valid() {
			dispBounds = stepBefore.Layout.Tiles[0].PhysicalBounds
		}
		if dispBounds.Valid() {
			proj := grounding.ProjectElementsToFrame(
				rawAXEls,
				dispBounds,
				int(stepBefore.Layout.EncodedSize.Width),
				int(stepBefore.Layout.EncodedSize.Height),
			)
			if hit, err := grounding.HitTest(targetPt, proj); err == nil && hit != nil {
				for i, pe := range proj {
					if pe.ID == hit.ID && pe.Role == hit.Role && pe.Name == hit.Name && pe.ParentTitle == hit.ParentTitle && pe.Bounds == hit.Bounds {
						origEl := rawAXEls[i]
						return &origEl, i
					}
				}
			}
		}
	}
	return nil, -1
}

func resolveClickAXElement(
	elemID int,
	topAX []grounding.Element,
	rawAXEls []grounding.Element,
	targetPt domain.Point,
	stepBefore domain.ObservationSnapshot,
) *grounding.Element {
	if elemID >= 1 && elemID <= len(topAX) {
		cp := topAX[elemID-1]
		return &cp
	}
	el, _ := resolveHitAXElementWithIndex(rawAXEls, targetPt, stepBefore)
	return el
}

func formatUserPointerHint(ptr *domain.Point, elements []grounding.Element) string {
	if ptr == nil || !ptr.Valid() {
		return ""
	}
	bestIdx := -1
	bestArea := math.Inf(1)
	for i, el := range elements {
		if el.Sensitive || !el.Enabled || !el.Bounds.Valid() {
			continue
		}
		if !el.Bounds.Contains(*ptr) {
			continue
		}
		area := el.Bounds.Width * el.Bounds.Height
		if area < bestArea {
			bestArea = area
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		el := elements[bestIdx]
		role := truncateRunesEllipsis(sanitizePlannerText(telemetry.RedactString(el.Role)), 48)
		name := truncateRunesEllipsis(sanitizePlannerText(telemetry.RedactString(el.Name)), 96)
		return fmt.Sprintf("User cursor was pointing at (%.0f, %.0f) over [element_id=%d, role=%q, name=%q]", ptr.X, ptr.Y, bestIdx+1, role, name)
	}
	return fmt.Sprintf("User cursor was pointing at (%.0f, %.0f)", ptr.X, ptr.Y)
}
