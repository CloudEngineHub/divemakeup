package grounding

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/domain"
)

// DefaultLocalAXSnapRadiusPx bounds local unique-name snapping around a VLM-predicted point.
const DefaultLocalAXSnapRadiusPx = 80.0

type snapVerb struct {
	token string
	cjk   bool
}

// Ordered longest-first so multi-word verbs strip before shorter prefixes.
var leadingSnapVerbs = []snapVerb{
	{token: "double-click on"},
	{token: "double click on"},
	{token: "right-click on"},
	{token: "right click on"},
	{token: "double-click"},
	{token: "double click"},
	{token: "right-click"},
	{token: "right click"},
	{token: "click on"},
	{token: "tap on"},
	{token: "press on"},
	{token: "focus on"},
	{token: "type into"},
	{token: "type in"},
	{token: "select"},
	{token: "focus"},
	{token: "click"},
	{token: "press"},
	{token: "tap"},
	{token: "右键点击", cjk: true},
	{token: "点一下", cjk: true},
	{token: "输入到", cjk: true},
	{token: "点击", cjk: true},
	{token: "双击", cjk: true},
	{token: "右键", cjk: true},
	{token: "选择", cjk: true},
	{token: "聚焦", cjk: true},
	{token: "在", cjk: true},
}

// Ordered longest-first so multi-word role suffixes strip before shorter stems.
var trailingSnapRoles = []snapVerb{
	{token: "search box"},
	{token: "search bar"},
	{token: "text field"},
	{token: "textfield"},
	{token: "button"},
	{token: "field"},
	{token: "input"},
	{token: "icon"},
	{token: "link"},
	{token: "btn"},
	{token: "box"},
	{token: "tab"},
	{token: "输入框", cjk: true},
	{token: "搜索框", cjk: true},
	{token: "文本框", cjk: true},
	{token: "标签页", cjk: true},
	{token: "按钮", cjk: true},
	{token: "图标", cjk: true},
	{token: "链接", cjk: true},
}

var quotePairs = [][2]string{
	{`"`, `"`},
	{`'`, `'`},
	{`“`, `”`},
	{`「`, `」`},
	{`『`, `』`},
}

// ExtractSnapLabelCandidates parses a raw target or short action summary into deduplicated,
// normalized label candidates ordered from exact/quoted text to verb/role-stripped forms.
func ExtractSnapLabelCandidates(raw string) []string {
	exact, stripped := extractSnapLabelTiers(raw)
	if len(exact) == 0 && len(stripped) == 0 {
		return nil
	}
	out := make([]string, 0, len(exact)+len(stripped))
	seen := make(map[string]struct{}, len(exact)+len(stripped))
	for _, c := range exact {
		key := strings.ToLower(c)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, c)
		}
	}
	for _, c := range stripped {
		key := strings.ToLower(c)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func extractSnapLabelTiers(raw string) (exact, stripped []string) {
	norm := normalizeSnapLabel(raw)
	if norm == "" {
		return nil, nil
	}
	seenExact := make(map[string]struct{})
	seenStripped := make(map[string]struct{})
	addExact := func(s string) {
		s = normalizeSnapLabel(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seenExact[key]; ok {
			return
		}
		seenExact[key] = struct{}{}
		exact = append(exact, s)
	}
	addStripped := func(s string, allowSingleRune bool) {
		s = normalizeSnapLabel(s)
		if s == "" {
			return
		}
		if !allowSingleRune && utf8.RuneCountInString(s) < 2 {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seenExact[key]; ok {
			return
		}
		if _, ok := seenStripped[key]; ok {
			return
		}
		seenStripped[key] = struct{}{}
		stripped = append(stripped, s)
	}

	// Tier 0: Exact trimmed label (allows 1-rune literals such as "X" or "+").
	addExact(norm)
	if unquoted, ok := stripOuterQuotes(norm); ok && unquoted != "" {
		addExact(unquoted)
	}

	// Extract explicitly quoted substring inside a short action phrase (e.g. Click "X" button).
	for _, q := range extractBalancedQuotedSegments(norm) {
		if utf8.RuneCountInString(q) >= 1 {
			addStripped(q, true)
		}
	}

	// Tier 1: Strip leading action verb, optional "the ", optional trailing role noun, and outer quotes.
	afterVerb := stripLeadingSnapVerb(norm)
	if afterVerb != norm {
		if uq, ok := stripOuterQuotes(afterVerb); ok {
			addStripped(uq, true)
		} else {
			addStripped(afterVerb, false)
		}
		if afterThe := stripLeadingArticle(afterVerb); afterThe != afterVerb {
			addStripped(afterThe, false)
		}
	}

	// Strip trailing role noun from both the verb-stripped form and the original norm.
	for _, base := range []string{stripLeadingArticle(afterVerb), afterVerb, norm} {
		afterRole := stripTrailingSnapRole(base)
		if afterRole != base {
			if uq, ok := stripOuterQuotes(afterRole); ok {
				addStripped(uq, true)
			} else {
				addStripped(afterRole, false)
			}
			if afterThe := stripLeadingArticle(afterRole); afterThe != afterRole {
				addStripped(afterThe, false)
			}
		}
	}
	return exact, stripped
}

func normalizeSnapLabel(raw string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
}

func stripOuterQuotes(s string) (string, bool) {
	cur := normalizeSnapLabel(s)
	stripped := false
	for {
		matched := false
		for _, qp := range quotePairs {
			if strings.HasPrefix(cur, qp[0]) && strings.HasSuffix(cur, qp[1]) && len(cur) > len(qp[0])+len(qp[1]) {
				inner := normalizeSnapLabel(cur[len(qp[0]) : len(cur)-len(qp[1])])
				if inner != "" {
					cur = inner
					matched = true
					stripped = true
					break
				}
			}
		}
		if !matched {
			break
		}
	}
	return cur, stripped
}

func extractBalancedQuotedSegments(s string) []string {
	var out []string
	for _, qp := range quotePairs {
		rest := s
		for {
			start := strings.Index(rest, qp[0])
			if start < 0 {
				break
			}
			after := rest[start+len(qp[0]):]
			end := strings.Index(after, qp[1])
			if end < 0 {
				break
			}
			seg := normalizeSnapLabel(after[:end])
			if seg != "" {
				out = append(out, seg)
			}
			rest = after[end+len(qp[1]):]
		}
	}
	return out
}

func stripLeadingArticle(s string) string {
	if len(s) > 4 && strings.EqualFold(s[:4], "the ") {
		return normalizeSnapLabel(s[4:])
	}
	return s
}

func stripLeadingSnapVerb(s string) string {
	lower := strings.ToLower(s)
	for _, v := range leadingSnapVerbs {
		if v.cjk {
			if strings.HasPrefix(s, v.token) {
				rem := normalizeSnapLabel(s[len(v.token):])
				if rem != "" {
					return rem
				}
			}
			continue
		}
		if len(lower) > len(v.token) && strings.HasPrefix(lower, v.token) && isSpaceByte(s[len(v.token)]) {
			rem := normalizeSnapLabel(s[len(v.token):])
			if rem != "" {
				return rem
			}
		}
	}
	return s
}

func stripTrailingSnapRole(s string) string {
	lower := strings.ToLower(s)
	for _, r := range trailingSnapRoles {
		if r.cjk {
			if strings.HasSuffix(s, r.token) {
				rem := normalizeSnapLabel(s[:len(s)-len(r.token)])
				if rem != "" {
					return rem
				}
			}
			continue
		}
		if len(lower) > len(r.token) && strings.HasSuffix(lower, r.token) && isSpaceByte(s[len(s)-len(r.token)-1]) {
			rem := normalizeSnapLabel(s[:len(s)-len(r.token)])
			if rem != "" {
				return rem
			}
		}
	}
	return s
}

func distToRect(pt domain.Point, r domain.Rect) float64 {
	dx := 0.0
	if pt.X < r.X {
		dx = r.X - pt.X
	} else if pt.X > r.X+r.Width {
		dx = pt.X - (r.X + r.Width)
	}
	dy := 0.0
	if pt.Y < r.Y {
		dy = r.Y - pt.Y
	} else if pt.Y > r.Y+r.Height {
		dy = pt.Y - (r.Y + r.Height)
	}
	return math.Hypot(dx, dy)
}

func distToCenter(pt domain.Point, r domain.Rect) float64 {
	cx := r.X + r.Width/2
	cy := r.Y + r.Height/2
	return math.Hypot(pt.X-cx, pt.Y-cy)
}

func matchLocalElementsByCandidates(local []Element, candidates []string) []Element {
	if len(local) == 0 || len(candidates) == 0 {
		return nil
	}
	var matches []Element
	for _, el := range local {
		normName := normalizeSnapLabel(el.Name)
		for _, cand := range candidates {
			if strings.EqualFold(normName, cand) {
				matches = append(matches, el)
				break
			}
		}
	}
	return matches
}

// SnapPointToUniqueLocalAX snaps a nearby raw/VLM point to the center of a uniquely named,
// enabled, non-sensitive AX element within radiusPx (defaulting to DefaultLocalAXSnapRadiusPx).
// Fails closed whenever multiple local candidates match, the target or raw point hits a sensitive
// element, or rawPt lies inside a different enabled named non-ancestor control.
func SnapPointToUniqueLocalAX(
	rawPt domain.Point,
	targetOrSummary string,
	elements []Element,
	radiusPx float64,
	preferWebContent bool,
) (Element, bool) {
	if !isFinitePoint(rawPt) || len(elements) == 0 {
		return Element{}, false
	}
	if radiusPx <= 0 || math.IsNaN(radiusPx) || math.IsInf(radiusPx, 0) {
		radiusPx = DefaultLocalAXSnapRadiusPx
	}
	exactCands, strippedCands := extractSnapLabelTiers(targetOrSummary)
	if len(exactCands) == 0 && len(strippedCands) == 0 {
		return Element{}, false
	}

	var local []Element
	for _, el := range elements {
		if el.Sensitive || !el.Enabled || !el.Bounds.Valid() {
			continue
		}
		if normalizeSnapLabel(el.Name) == "" {
			continue
		}
		inRadius := distToCenter(rawPt, el.Bounds) <= radiusPx ||
			(distToRect(rawPt, el.Bounds) <= radiusPx &&
				el.Bounds.Width <= radiusPx*6 &&
				el.Bounds.Height <= radiusPx*3)
		if inRadius {
			local = append(local, el)
		}
	}
	if len(local) == 0 {
		return Element{}, false
	}

	matches := matchLocalElementsByCandidates(local, exactCands)
	if len(matches) == 0 {
		matches = matchLocalElementsByCandidates(local, strippedCands)
	}
	if preferWebContent && len(matches) > 1 {
		var webMatches []Element
		for _, m := range matches {
			if m.InWebContent {
				webMatches = append(webMatches, m)
			}
		}
		if len(webMatches) > 0 {
			matches = webMatches
		}
	}
	if len(matches) != 1 {
		return Element{}, false
	}
	chosen := matches[0]

	// P1-6 Coverage Guard: refuse to jump off a sensitive element or a different sibling control.
	hit, hitErr := HitTest(rawPt, elements)
	if hitErr != nil {
		return Element{}, false
	}
	if hit != nil && hit.Enabled && normalizeSnapLabel(hit.Name) != "" &&
		(hit.ID != chosen.ID || hit.Bounds != chosen.Bounds) &&
		!hit.Bounds.Contains(chosen.Center()) {
		return Element{}, false
	}

	// Sensitive Center Guard: never snap onto a sensitive overlay overlapping chosen.Center().
	if _, err := HitTest(chosen.Center(), elements); err != nil {
		return Element{}, false
	}
	return chosen, true
}
