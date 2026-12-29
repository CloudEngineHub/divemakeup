package classic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
)

func stripMarkdownFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		} else {
			// Handle single-line fenced JSON like ```{"done":true}``` (ZCode P2-4).
			s = strings.TrimPrefix(s, "```")
			s = strings.TrimPrefix(s, "json")
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func extractBalancedJSONObject(s string) string {
	for offset := 0; offset < len(s); {
		rel := strings.IndexByte(s[offset:], '{')
		if rel < 0 {
			return ""
		}
		start := offset + rel
		depth := 0
		inStr := false
		escaped := false
		matchedEnd := -1
		for i := start; i < len(s); i++ {
			ch := s[i]
			if inStr {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
				} else if ch == '"' {
					inStr = false
				}
				continue
			}
			switch ch {
			case '"':
				inStr = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					matchedEnd = i + 1
				}
			}
			if matchedEnd > 0 {
				break
			}
		}
		if matchedEnd < 0 {
			return ""
		}
		cand := s[start:matchedEnd]
		if json.Valid([]byte(cand)) {
			return cand
		}
		offset = start + 1
	}
	return ""
}

// extractPlannerJSON strips reasoning <think> blocks outside JSON string literals and markdown
// code fences, then extracts the balanced top-level JSON object when prose wraps the model output.
func extractPlannerJSON(raw string) string {
	s := strings.TrimSpace(stripMarkdownFence(strings.TrimSpace(config.StripThinkBlocksOutsideQuotes(raw))))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "{") && json.Valid([]byte(s)) {
		return s
	}
	if obj := extractBalancedJSONObject(s); obj != "" {
		return obj
	}
	return s
}

// isNormalized1000PlannerModel reports whether the VLM natively grounds 2D spatial coordinates
// on a normalized [0..1000] x [0..1000] grid (Google Gemini 2.x/3.x and Alibaba Qwen-VL / Qwen2.x / Qwen3.x).
// Newer Gemini 4 / Helium and Qwen 4 models natively honor explicit desktop pixel bounds.
func isNormalized1000PlannerModel(endpoint, model string) bool {
	_ = endpoint
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(m, '/'); idx >= 0 {
		m = m[idx+1:]
	}
	switch {
	case strings.HasPrefix(m, "gemini-2"),
		strings.HasPrefix(m, "gemini-3"),
		m == "gemini-flash-latest",
		m == "gemini-flash-lite-latest",
		m == "gemini-pro-latest":
		return true
	case strings.HasPrefix(m, "qwen-vl"),
		strings.HasPrefix(m, "qwen2"),
		strings.HasPrefix(m, "qwen3"):
		return true
	default:
		return false
	}
}

func resolveDesktopCoordinateBounds(req PlanRequest, activeImg []byte) (originX, originY, width, height float64, ok bool) {
	if req.InspectTransform != nil && req.InspectTransform.OutputWidth > 0 && req.InspectTransform.OutputHeight > 0 {
		return 0, 0, float64(req.InspectTransform.OutputWidth), float64(req.InspectTransform.OutputHeight), true
	}
	usePhys := domain.DesktopUsesPhysicalCoords(runtime.GOOS)
	if len(req.Observation.Layout.Tiles) > 0 {
		pick := req.Observation.Layout.Tiles[0]
		for _, t := range req.Observation.Layout.Tiles {
			if t.IsPrimaryActive {
				pick = t
				break
			}
		}
		if usePhys && pick.PhysicalBounds.Valid() {
			return pick.PhysicalBounds.X, pick.PhysicalBounds.Y, pick.PhysicalBounds.Width, pick.PhysicalBounds.Height, true
		}
		if pick.LogicalBounds.Valid() {
			return pick.LogicalBounds.X, pick.LogicalBounds.Y, pick.LogicalBounds.Width, pick.LogicalBounds.Height, true
		}
	}
	if len(activeImg) > 0 {
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(activeImg)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return 0, 0, float64(cfg.Width), float64(cfg.Height), true
		}
	}
	if req.Observation.ActiveWindow.Bounds.X == 0 && req.Observation.ActiveWindow.Bounds.Y == 0 && req.Observation.ActiveWindow.Bounds.Valid() {
		b := req.Observation.ActiveWindow.Bounds
		return 0, 0, b.Width, b.Height, true
	}
	return 0, 0, 0, 0, false
}

func rescaleNormalized1000Action(act *domain.Action, elemID int, ox, oy, w, h float64) {
	if act == nil || elemID != 0 || act.CoordinateLess || w <= 0 || h <= 0 {
		return
	}
	hasPoint := act.Kind == domain.ActionClick || act.Kind == domain.ActionDoubleClick ||
		act.Kind == domain.ActionRightClick || act.Kind == domain.ActionMove ||
		act.Kind == domain.ActionDrag || act.Kind == domain.ActionScroll
	if !hasPoint {
		return
	}
	mapPt := func(pt domain.Point) domain.Point {
		if !pt.Valid() || pt.X < 0 || pt.Y < 0 || pt.X > 1000 || pt.Y > 1000 {
			return pt
		}
		x := math.Round(ox + (pt.X/1000.0)*w)
		y := math.Round(oy + (pt.Y/1000.0)*h)
		if x >= ox+w {
			x = ox + w - 1
		}
		if y >= oy+h {
			y = oy + h - 1
		}
		return domain.Point{X: x, Y: y}
	}
	act.TargetPoint = mapPt(act.TargetPoint)
	if act.Kind == domain.ActionDrag {
		act.EndPoint = mapPt(act.EndPoint)
		for i := range act.Waypoints {
			act.Waypoints[i] = mapPt(act.Waypoints[i])
		}
	}
}

func rescaleNormalized1000Decision(dec *PlanDecision, req PlanRequest, activeImg []byte) error {
	if dec == nil {
		return nil
	}
	tiles := req.Observation.Layout.Tiles
	if req.InspectTransform == nil && len(tiles) > 0 && (len(tiles) > 1 || tiles[0].RotationDegrees != 0) {
		var fw, fh float64
		if req.Observation.Layout.EncodedSize.Valid() {
			fw = req.Observation.Layout.EncodedSize.Width
			fh = req.Observation.Layout.EncodedSize.Height
		} else if len(activeImg) > 0 {
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(activeImg)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
				fw, fh = float64(cfg.Width), float64(cfg.Height)
			}
		}
		if fw <= 0 || fh <= 0 {
			return errors.New("multi-display layout frame size unavailable for normalized coordinate mapping")
		}
		usePhys := domain.DesktopUsesPhysicalCoords(runtime.GOOS)
		mapViaLayout := func(pt domain.Point) (domain.Point, string, error) {
			if !pt.Valid() || pt.X < 0 || pt.Y < 0 || pt.X > 1000 || pt.Y > 1000 {
				return domain.Point{}, "", fmt.Errorf("normalized point (%.1f,%.1f) out of [0..1000] bounds", pt.X, pt.Y)
			}
			px := min(max(math.Round((pt.X/1000.0)*fw), 0), fw-1)
			py := min(max(math.Round((pt.Y/1000.0)*fh), 0), fh-1)
			mapped, err := req.Observation.Layout.MapModelPoint(domain.Point{X: px, Y: py})
			if err != nil {
				return domain.Point{}, "", fmt.Errorf("normalized point (%.1f,%.1f) -> composite (%.0f,%.0f) outside layout tiles: %w", pt.X, pt.Y, px, py, err)
			}
			if usePhys {
				return mapped.DesktopPhysical, mapped.DisplayID, nil
			}
			return mapped.DesktopLogical, mapped.DisplayID, nil
		}
		rescaleActionViaLayout := func(act *domain.Action, elemID int) error {
			if act == nil || elemID != 0 || act.CoordinateLess {
				return nil
			}
			hasPoint := act.Kind == domain.ActionClick || act.Kind == domain.ActionDoubleClick ||
				act.Kind == domain.ActionRightClick || act.Kind == domain.ActionMove ||
				act.Kind == domain.ActionDrag || act.Kind == domain.ActionScroll
			if !hasPoint {
				return nil
			}
			mappedPt, dispID, err := mapViaLayout(act.TargetPoint)
			if err != nil {
				return err
			}
			var mappedEnd domain.Point
			var mappedWPs []domain.Point
			if act.Kind == domain.ActionDrag {
				mappedEnd, _, err = mapViaLayout(act.EndPoint)
				if err != nil {
					return fmt.Errorf("drag end_point: %w", err)
				}
				if len(act.Waypoints) > 0 {
					mappedWPs = make([]domain.Point, len(act.Waypoints))
					for i, wp := range act.Waypoints {
						mwp, _, wpErr := mapViaLayout(wp)
						if wpErr != nil {
							return fmt.Errorf("drag waypoint[%d]: %w", i, wpErr)
						}
						mappedWPs[i] = mwp
					}
				}
			}
			act.TargetPoint = mappedPt
			if act.DisplayID == "" && dispID != "" {
				act.DisplayID = dispID
			}
			if act.Kind == domain.ActionDrag {
				act.EndPoint = mappedEnd
				if len(mappedWPs) > 0 {
					act.Waypoints = mappedWPs
				}
			}
			return nil
		}
		if len(dec.Actions) > 0 {
			for i := range dec.Actions {
				eid := 0
				if i < len(dec.ActionElementIDs) {
					eid = dec.ActionElementIDs[i]
				}
				if err := rescaleActionViaLayout(&dec.Actions[i], eid); err != nil {
					return err
				}
			}
			firstCopy := dec.Actions[0]
			dec.Action = &firstCopy
		} else if dec.Action != nil {
			if err := rescaleActionViaLayout(dec.Action, dec.TargetElementID); err != nil {
				return err
			}
		}
	} else if ox, oy, w, h, ok := resolveDesktopCoordinateBounds(req, activeImg); ok && (w != 1000 || h != 1000 || ox != 0 || oy != 0) {
		if len(dec.Actions) > 0 {
			for i := range dec.Actions {
				eid := 0
				if i < len(dec.ActionElementIDs) {
					eid = dec.ActionElementIDs[i]
				}
				rescaleNormalized1000Action(&dec.Actions[i], eid, ox, oy, w, h)
			}
			firstCopy := dec.Actions[0]
			dec.Action = &firstCopy
		} else if dec.Action != nil {
			rescaleNormalized1000Action(dec.Action, dec.TargetElementID, ox, oy, w, h)
		}
	}
	if dec.InspectROI != nil && req.InspectTransform == nil && len(req.Observation.EncodedJPEG) > 0 {
		roi := dec.InspectROI
		if roi.Valid() && roi.X >= 0 && roi.Y >= 0 && roi.X+roi.Width <= 1000 && roi.Y+roi.Height <= 1000 {
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(req.Observation.EncodedJPEG)); err == nil && cfg.Width > 0 && cfg.Height > 0 && (cfg.Width != 1000 || cfg.Height != 1000) {
				fw, fh := float64(cfg.Width), float64(cfg.Height)
				nx := math.Floor((roi.X / 1000.0) * fw)
				ny := math.Floor((roi.Y / 1000.0) * fh)
				nw := math.Ceil((roi.Width / 1000.0) * fw)
				nh := math.Ceil((roi.Height / 1000.0) * fh)
				if nx+nw > fw {
					nw = fw - nx
				}
				if ny+nh > fh {
					nh = fh - ny
				}
				if nw >= 16 && nh >= 16 {
					*dec.InspectROI = domain.Rect{X: nx, Y: ny, Width: nw, Height: nh}
				}
			}
		}
	}
	return nil
}

var (
	rePartialActionObject = regexp.MustCompile(`"action"\s*:\s*\{`)
	rePartialDoneTrue     = regexp.MustCompile(`"done"\s*:\s*true\b`)
	rePartialKind         = regexp.MustCompile(`"kind"\s*:\s*"(move|click|double_click|right_click|drag|scroll)"`)
	rePartialElemID       = regexp.MustCompile(`"element_id"\s*:\s*([1-9][0-9]*)\s*[,}]`)
	rePartialX            = regexp.MustCompile(`"x"\s*:\s*(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*[,}\s]`)
	rePartialY            = regexp.MustCompile(`"y"\s*:\s*(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*[,}\s]`)
	rePartialVerbHash     = regexp.MustCompile(`^@click\s+#([1-9][0-9]*)\s`)
	rePartialVerbXY       = regexp.MustCompile(`^@(click|double_click|right_click|move)\s+(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*,\s*(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s`)
	rePartialVerbDrag     = regexp.MustCompile(`^@drag\s+(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*,\s*(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*->`)
	rePartialVerbScroll   = regexp.MustCompile(`^@scroll\s+-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?\s*,\s*-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?\s+(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s*,\s*(-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?)\s`)
)

func stripClosedThinkPrefix(s string) (string, bool) {
	cur := s
	for {
		trimmed := strings.TrimLeft(cur, " \t\r\n")
		low := strings.ToLower(trimmed)
		if !strings.HasPrefix(low, "<think>") {
			return trimmed, true
		}
		endIdx := strings.Index(low[len("<think>"):], "</think>")
		if endIdx < 0 {
			return "", false
		}
		cur = trimmed[len("<think>")+endIdx+len("</think>"):]
	}
}

// extractPartialPreHover inspects incomplete streaming planner text and extracts a single
// complete pointer target for read-only pre_hover visual anticipation.
func extractPartialPreHover(partial string) (kind string, x, y float64, elemID int, ok bool) {
	trimmed, ready := stripClosedThinkPrefix(partial)
	if !ready || trimmed == "" {
		return "", 0, 0, 0, false
	}
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			trimmed = strings.TrimLeft(trimmed[nl+1:], " \t\r\n")
		} else {
			return "", 0, 0, 0, false
		}
	}
	if strings.HasPrefix(trimmed, "{") || strings.Contains(trimmed, `"action"`) {
		if rePartialDoneTrue.MatchString(trimmed) {
			return "", 0, 0, 0, false
		}
		scope := trimmed
		if loc := rePartialActionObject.FindStringIndex(trimmed); loc != nil {
			scope = trimmed[loc[1]:]
		} else if strings.Contains(trimmed, `"inspect_roi"`) {
			return "", 0, 0, 0, false
		}
		km := rePartialKind.FindStringSubmatch(scope)
		if km == nil {
			return "", 0, 0, 0, false
		}
		kind = km[1]
		if em := rePartialElemID.FindStringSubmatch(scope); em != nil {
			id, err := strconv.Atoi(em[1])
			if err == nil && id > 0 {
				return kind, 0, 0, id, true
			}
		}
		xm := rePartialX.FindStringSubmatch(scope)
		ym := rePartialY.FindStringSubmatch(scope)
		if xm != nil && ym != nil {
			xv, errX := strconv.ParseFloat(xm[1], 64)
			yv, errY := strconv.ParseFloat(ym[1], 64)
			if errX == nil && errY == nil && isFiniteFloat(xv) && isFiniteFloat(yv) {
				return kind, xv, yv, 0, true
			}
		}
		return "", 0, 0, 0, false
	}

	// Compact @verb streaming check (first line or second line after a single non-JSON prefix line).
	cmdLine := trimmed
	if !strings.HasPrefix(cmdLine, "@") {
		nl := strings.IndexByte(cmdLine, '\n')
		if nl < 0 {
			return "", 0, 0, 0, false
		}
		second := strings.TrimLeft(cmdLine[nl+1:], " \t\r")
		if !strings.HasPrefix(second, "@") {
			return "", 0, 0, 0, false
		}
		cmdLine = second
	}
	if m := rePartialVerbHash.FindStringSubmatch(cmdLine); m != nil {
		id, err := strconv.Atoi(m[1])
		if err == nil && id > 0 {
			return "click", 0, 0, id, true
		}
	}
	if m := rePartialVerbXY.FindStringSubmatch(cmdLine); m != nil {
		xv, errX := strconv.ParseFloat(m[2], 64)
		yv, errY := strconv.ParseFloat(m[3], 64)
		if errX == nil && errY == nil && isFiniteFloat(xv) && isFiniteFloat(yv) {
			return m[1], xv, yv, 0, true
		}
	}
	if m := rePartialVerbDrag.FindStringSubmatch(cmdLine); m != nil {
		xv, errX := strconv.ParseFloat(m[1], 64)
		yv, errY := strconv.ParseFloat(m[2], 64)
		if errX == nil && errY == nil && isFiniteFloat(xv) && isFiniteFloat(yv) {
			return "drag", xv, yv, 0, true
		}
	}
	if m := rePartialVerbScroll.FindStringSubmatch(cmdLine); m != nil {
		xv, errX := strconv.ParseFloat(m[1], 64)
		yv, errY := strconv.ParseFloat(m[2], 64)
		if errX == nil && errY == nil && isFiniteFloat(xv) && isFiniteFloat(yv) {
			return "scroll", xv, yv, 0, true
		}
	}
	return "", 0, 0, 0, false
}
