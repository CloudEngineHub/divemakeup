package grounding

import (
	"context"
	"errors"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0102ExtractSnapLabelCandidates(t *testing.T) {
	hasCand := func(cands []string, want string) bool {
		for _, c := range cands {
			if c == want {
				return true
			}
		}
		return false
	}

	zh := ExtractSnapLabelCandidates("点击 搜索 按钮")
	if !hasCand(zh, "搜索") {
		t.Fatalf("expected Chinese verb+role stripped candidate %q in %v", "搜索", zh)
	}

	zhCompact := ExtractSnapLabelCandidates("点击搜索按钮")
	if !hasCand(zhCompact, "搜索") {
		t.Fatalf("expected compact Chinese candidate %q in %v", "搜索", zhCompact)
	}

	enBtn := ExtractSnapLabelCandidates("Click Submit button")
	if !hasCand(enBtn, "Submit") {
		t.Fatalf("expected %q in %v", "Submit", enBtn)
	}

	enSearch := ExtractSnapLabelCandidates("type in Search box")
	if !hasCand(enSearch, "Search") {
		t.Fatalf("expected %q in %v", "Search", enSearch)
	}

	quoted := ExtractSnapLabelCandidates(`点击 "确定" 按钮`)
	if !hasCand(quoted, "确定") {
		t.Fatalf("expected quoted candidate %q in %v", "确定", quoted)
	}

	singleExact := ExtractSnapLabelCandidates("X")
	if !hasCand(singleExact, "X") {
		t.Fatalf("expected exact 1-rune candidate %q in %v", "X", singleExact)
	}

	singleQuoted := ExtractSnapLabelCandidates(`Click "X" button`)
	if !hasCand(singleQuoted, "X") {
		t.Fatalf("expected quoted 1-rune candidate %q in %v", "X", singleQuoted)
	}

	singleStripped := ExtractSnapLabelCandidates("Click a button")
	if hasCand(singleStripped, "a") {
		t.Fatalf("did not expect unquoted 1-rune stripped noise %q in %v", "a", singleStripped)
	}
}

func TestV0102SnapPointToUniqueLocalAX(t *testing.T) {
	submitBtn := Element{
		ID:      "btn-submit",
		Role:    "AXButton",
		Name:    "Submit",
		Bounds:  domain.Rect{X: 100, Y: 100, Width: 80, Height: 30},
		Enabled: true,
	}

	// 1. Unique nearby match within 80px snaps cleanly.
	got, ok := SnapPointToUniqueLocalAX(domain.Point{X: 145, Y: 160}, "Click Submit button", []Element{submitBtn}, 80, false)
	if !ok || got.ID != "btn-submit" {
		t.Fatalf("expected snap to btn-submit, got ok=%v el=%+v", ok, got)
	}

	// 2. Outside 80px does NOT snap.
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 300, Y: 300}, "Submit", []Element{submitBtn}, 80, false); ok {
		t.Fatal("expected outside radius to refuse snapping")
	}

	// 3. Two same-name elements within 80px refuse to snap.
	dupSubmit := Element{
		ID:      "btn-submit-2",
		Role:    "AXButton",
		Name:    "Submit",
		Bounds:  domain.Rect{X: 100, Y: 145, Width: 80, Height: 30},
		Enabled: true,
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 140, Y: 138}, "Submit", []Element{submitBtn, dupSubmit}, 80, false); ok {
		t.Fatal("expected duplicate same-name local controls to refuse snapping")
	}

	// 4. Sensitive matching element NEVER snaps.
	sensBtn := Element{
		ID:        "btn-sens",
		Role:      "AXSecureTextField",
		Name:      "Submit",
		Bounds:    domain.Rect{X: 100, Y: 100, Width: 80, Height: 30},
		Enabled:   true,
		Sensitive: true,
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 140, Y: 115}, "Submit", []Element{sensBtn}, 80, false); ok {
		t.Fatal("expected sensitive matching element to never snap")
	}

	// 5. Sensitive overlay covering matched center NEVER snaps.
	sensOverlay := Element{
		ID:        "overlay-sens",
		Role:      "AXGroup",
		Name:      "",
		Bounds:    domain.Rect{X: 120, Y: 105, Width: 40, Height: 20},
		Enabled:   true,
		Sensitive: true,
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 140, Y: 155}, "Submit", []Element{submitBtn, sensOverlay}, 80, false); ok {
		t.Fatal("expected sensitive overlay at target center to block snapping")
	}

	// 6. rawPt inside a DIFFERENT sibling button "Cancel" refuses to snap to "Submit".
	cancelBtn := Element{
		ID:      "btn-cancel",
		Role:    "AXButton",
		Name:    "Cancel",
		Bounds:  domain.Rect{X: 190, Y: 100, Width: 80, Height: 30},
		Enabled: true,
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 210, Y: 115}, "Submit", []Element{submitBtn, cancelBtn}, 80, false); ok {
		t.Fatal("expected rawPt inside sibling Cancel button to block snapping to Submit")
	}

	// 7. rawPt inside a larger parent form panel containing "Submit" DOES snap to "Submit".
	formPanel := Element{
		ID:      "panel-form",
		Role:    "AXGroup",
		Name:    "Login Form",
		Bounds:  domain.Rect{X: 50, Y: 50, Width: 300, Height: 200},
		Enabled: true,
	}
	got, ok = SnapPointToUniqueLocalAX(domain.Point{X: 140, Y: 150}, "Click Submit button", []Element{formPanel, submitBtn}, 80, false)
	if !ok || got.ID != "btn-submit" {
		t.Fatalf("expected rawPt inside containing form panel to snap to btn-submit, got ok=%v el=%+v", ok, got)
	}

	// 8. Giant container with matching name does NOT hijack a nearby click.
	hugePanel := Element{
		ID:      "panel-huge",
		Role:    "AXGroup",
		Name:    "Search",
		Bounds:  domain.Rect{X: 0, Y: 0, Width: 1200, Height: 800},
		Enabled: true,
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 100, Y: 100}, "Search", []Element{hugePanel}, 80, false); ok {
		t.Fatal("expected oversized container to not hijack local snap")
	}

	// 9. Chinese verb + role stripping snaps cleanly.
	zhSearch := Element{
		ID:      "zh-search",
		Role:    "AXButton",
		Name:    "搜索",
		Bounds:  domain.Rect{X: 200, Y: 200, Width: 60, Height: 30},
		Enabled: true,
	}
	got, ok = SnapPointToUniqueLocalAX(domain.Point{X: 230, Y: 250}, "点击 搜索 按钮", []Element{zhSearch}, 80, false)
	if !ok || got.ID != "zh-search" {
		t.Fatalf("expected Chinese snap to zh-search, got ok=%v el=%+v", ok, got)
	}

	// 10. preferWebContent selects [web] Search over browser chrome Omnibox.
	omnibox := Element{
		ID:           "chrome-omnibox",
		Role:         "AXTextField",
		Name:         "Search",
		Bounds:       domain.Rect{X: 200, Y: 60, Width: 240, Height: 28},
		Enabled:      true,
		InWebContent: false,
	}
	webSearch := Element{
		ID:           "web-search",
		Role:         "AXSearchField",
		Name:         "Search",
		Bounds:       domain.Rect{X: 200, Y: 110, Width: 240, Height: 32},
		Enabled:      true,
		InWebContent: true,
	}
	got, ok = SnapPointToUniqueLocalAX(domain.Point{X: 300, Y: 100}, "type in Search box", []Element{omnibox, webSearch}, 80, true)
	if !ok || got.ID != "web-search" {
		t.Fatalf("expected preferWebContent to snap to web-search, got ok=%v el=%+v", ok, got)
	}
	if _, ok := SnapPointToUniqueLocalAX(domain.Point{X: 300, Y: 100}, "type in Search box", []Element{omnibox, webSearch}, 80, false); ok {
		t.Fatal("expected ambiguous Search without preferWebContent to refuse snapping")
	}
}

func TestV0102ResolveTargetPreferWebContent(t *testing.T) {
	omnibox := Element{
		ID:           "chrome-omnibox",
		Role:         "AXTextField",
		Name:         "Search",
		Bounds:       domain.Rect{X: 120, Y: 40, Width: 400, Height: 28},
		Enabled:      true,
		InWebContent: false,
	}
	webSearch := Element{
		ID:           "web-search",
		Role:         "AXSearchField",
		Name:         "Search",
		Bounds:       domain.Rect{X: 220, Y: 280, Width: 300, Height: 36},
		Enabled:      true,
		InWebContent: true,
	}

	// ModeAXThenVLM with PreferWebContent=true uniquely selects [web] Search.
	res, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Search",
		PreferWebContent: true,
		Elements:         []Element{omnibox, webSearch},
	})
	if err != nil {
		t.Fatalf("expected PreferWebContent resolution to succeed, got %v", err)
	}
	if res.Source != "ax_exact" || res.MatchedElement == nil || res.MatchedElement.ID != "web-search" {
		t.Fatalf("expected web-search ax_exact match, got %+v", res)
	}

	// ModeAXThenVLM with PreferWebContent=true and TWO web matches fails through (no source).
	webSearch2 := webSearch
	webSearch2.ID = "web-search-2"
	webSearch2.Bounds.Y = 360
	if _, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Search",
		PreferWebContent: true,
		Elements:         []Element{omnibox, webSearch, webSearch2},
	}); !errors.Is(err, ErrNoGroundingSource) {
		t.Fatalf("expected ErrNoGroundingSource with 2 web matches, got %v", err)
	}

	// ModeAXOnly MUST stay strictly fail-closed even when PreferWebContent=true.
	if _, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXOnly,
		Target:           "Search",
		PreferWebContent: true,
		Elements:         []Element{omnibox, webSearch},
	}); !errors.Is(err, ErrAXTargetAmbiguous) {
		t.Fatalf("expected ModeAXOnly to remain fail-closed (ErrAXTargetAmbiguous), got %v", err)
	}

	// ModeAXThenVLM unwraps verb/role target phrases ("Click Search button" -> "Search").
	unwrappedRes, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Click Search button",
		PreferWebContent: true,
		Elements:         []Element{omnibox, webSearch},
	})
	if err != nil || unwrappedRes.Source != "ax_exact" || unwrappedRes.MatchedElement == nil || unwrappedRes.MatchedElement.ID != "web-search" {
		t.Fatalf("expected ModeAXThenVLM to unwrap Click Search button -> web-search, got res=%+v err=%v", unwrappedRes, err)
	}

	// ModeAXOnly must NOT unwrap verb/role phrases.
	if _, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:     ModeAXOnly,
		Target:   "Click Search button",
		Elements: []Element{webSearch},
	}); !errors.Is(err, ErrAXTargetNotFound) {
		t.Fatalf("expected ModeAXOnly to refuse unwrapped verb/role phrase (ErrAXTargetNotFound), got %v", err)
	}

	// narrowedByWebPref distance guard: far RawPoint in browser toolbar whitespace returns "raw"
	// instead of jumping across the screen to the distant [web] element.
	farToolbarPt := domain.Point{X: 250, Y: 55} // > DefaultLocalAXSnapRadiusPx (80px) above webSearch (Y=280)
	farRes, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Search",
		PreferWebContent: true,
		RawPoint:         &farToolbarPt,
		Elements:         []Element{omnibox, webSearch},
	})
	if err != nil || farRes.Source != "raw" || farRes.Point != farToolbarPt {
		t.Fatalf("expected far RawPoint with narrowedByWebPref to return raw %+v, got res=%+v err=%v", farToolbarPt, farRes, err)
	}

	// Nearby RawPoint (<= DefaultLocalAXSnapRadiusPx) still snaps to the uniquely matched [web] element.
	nearPt := domain.Point{X: 300, Y: 240} // 40px above webSearch (Y=280)
	nearRes, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Search",
		PreferWebContent: true,
		RawPoint:         &nearPt,
		Elements:         []Element{omnibox, webSearch},
	})
	if err != nil || nearRes.Source != "ax_exact" || nearRes.MatchedElement == nil || nearRes.MatchedElement.ID != "web-search" {
		t.Fatalf("expected nearby RawPoint with narrowedByWebPref to snap to web-search, got res=%+v err=%v", nearRes, err)
	}

	// Far RawPoint over a sensitive element still fails closed.
	sensToolbar := Element{
		ID:        "sens-tb",
		Role:      "AXSecureTextField",
		Name:      "Password",
		Bounds:    domain.Rect{X: 200, Y: 40, Width: 120, Height: 30},
		Enabled:   true,
		Sensitive: true,
	}
	if _, err := ResolveTarget(context.Background(), nil, ResolveRequest{
		Mode:             ModeAXThenVLM,
		Target:           "Search",
		PreferWebContent: true,
		RawPoint:         &farToolbarPt,
		Elements:         []Element{omnibox, webSearch, sensToolbar},
	}); !errors.Is(err, ErrHitTestSensitiveTarget) {
		t.Fatalf("expected sensitive far RawPoint to fail closed, got %v", err)
	}
}
