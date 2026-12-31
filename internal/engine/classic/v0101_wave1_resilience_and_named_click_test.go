package classic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
)

func TestV0101FlexibleToolArguments(t *testing.T) {
	t.Run("accepts null, empty, raw object, string, and up to 2 nested stringifications", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			want string
		}{
			{
				name: "null",
				raw:  `{"name":"desktop_action","arguments":null}`,
				want: `{}`,
			},
			{
				name: "empty string",
				raw:  `{"name":"desktop_action","arguments":""}`,
				want: `{}`,
			},
			{
				name: "whitespace string",
				raw:  `{"name":"desktop_action","arguments":"   "}`,
				want: `{}`,
			},
			{
				name: "string null",
				raw:  `{"name":"desktop_action","arguments":"null"}`,
				want: `{}`,
			},
			{
				name: "raw object compacted",
				raw:  `{"name":"desktop_action","arguments":{ "done" : false, "summary" : "click ok" }}`,
				want: `{"done":false,"summary":"click ok"}`,
			},
			{
				name: "standard json string",
				raw:  `{"name":"desktop_action","arguments":"{\"done\": false, \"summary\": \"ok\"}"}`,
				want: `{"done":false,"summary":"ok"}`,
			},
			{
				name: "double stringified json",
				raw:  `{"name":"desktop_action","arguments":"\"{\\\"done\\\":false,\\\"summary\\\":\\\"double\\\"}\""}`,
				want: `{"done":false,"summary":"double"}`,
			},
			{
				name: "triple nested json (2 nested stringifications inside wire string)",
				raw:  `{"name":"desktop_action","arguments":"\"\\\"{\\\\\\\"done\\\\\\\":false}\\\"\""}`,
				want: `{"done":false}`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var fn OpenAIToolCallFunctionWire
				if err := json.Unmarshal([]byte(tc.raw), &fn); err != nil {
					t.Fatalf("Unmarshal(%s) unexpected error: %v", tc.raw, err)
				}
				if string(fn.Arguments) != tc.want {
					t.Fatalf("got %q, want %q", string(fn.Arguments), tc.want)
				}

				// MarshalJSON MUST always emit a JSON string for OpenAI wire compatibility.
				reEncoded, err := json.Marshal(fn)
				if err != nil {
					t.Fatalf("Marshal failed: %v", err)
				}
				var check struct {
					Arguments json.RawMessage `json:"arguments"`
				}
				if err := json.Unmarshal(reEncoded, &check); err != nil {
					t.Fatalf("re-unmarshal failed: %v", err)
				}
				trimmed := strings.TrimSpace(string(check.Arguments))
				if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
					t.Fatalf("expected marshaled arguments to be a JSON string, got %s", trimmed)
				}
				var unquoted string
				if err := json.Unmarshal(check.Arguments, &unquoted); err != nil {
					t.Fatalf("expected valid JSON string: %v", err)
				}
				if unquoted != tc.want {
					t.Fatalf("round-tripped unquoted string = %q, want %q", unquoted, tc.want)
				}
			})
		}
	})

	t.Run("rejects malformed JSON, excessive nesting, and unsupported scalar/array types", func(t *testing.T) {
		bad := []struct {
			name string
			raw  string
		}{
			{"raw array", `{"name":"f","arguments":[1,2,3]}`},
			{"raw number", `{"name":"f","arguments":42}`},
			{"raw bool", `{"name":"f","arguments":true}`},
			{"raw malformed object", `{"name":"f","arguments":{bad}}`},
			{"string malformed object", `{"name":"f","arguments":"{bad"}`},
			{"string array", `{"name":"f","arguments":"[1,2]"}`},
			{"string number", `{"name":"f","arguments":"123"}`},
			{"string bool", `{"name":"f","arguments":"false"}`},
			{"string plain text", `{"name":"f","arguments":"not json"}`},
			{"3 nested stringifications", `{"name":"f","arguments":"\"\\\"\\\\\\\"{\\\\\\\\\\\\\\\"done\\\\\\\\\\\\\\\":false}\\\\\\\"\\\"\""}`},
		}
		for _, tc := range bad {
			t.Run(tc.name, func(t *testing.T) {
				var fn OpenAIToolCallFunctionWire
				if err := json.Unmarshal([]byte(tc.raw), &fn); err == nil {
					t.Fatalf("expected error for %s (%s), got %q", tc.name, tc.raw, string(fn.Arguments))
				}
			})
		}
	})
}

type scriptedSideEffectProposer struct {
	results []domain.ActionResult
	errs    []error
	actions []domain.Action
	onCall  func(idx int)
}

func (p *scriptedSideEffectProposer) Propose(_ context.Context, prop domain.ActionProposal) (domain.ActionResult, error) {
	idx := len(p.actions)
	p.actions = append(p.actions, prop.Action)
	if p.onCall != nil {
		p.onCall(idx)
	}
	var res domain.ActionResult
	var err error
	if idx < len(p.results) {
		res = p.results[idx]
	} else {
		res = domain.ActionResult{Outcome: domain.OutcomeVerified}
	}
	if idx < len(p.errs) {
		err = p.errs[idx]
	}
	return res, err
}

func TestV0101RejectPrematureDoneAfterFailedSideEffect(t *testing.T) {
	t.Run("rejects done immediately after failed side-effect, redacts secret, then accepts recovery", func(t *testing.T) {
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{
				{Outcome: domain.OutcomeRejected, Reason: "visual drift"},
				{Outcome: domain.OutcomeVerified},
			},
			errs: []error{
				errors.New("local target patch drifted; api_key=sk-supersecret1234567890"),
				nil,
			},
		}

		var advisories []string
		call := 0
		planner := funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			call++
			advisories = append(advisories, req.AdvisoryHint)
			switch call {
			case 1:
				return PlanDecision{
					Summary: "click save",
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 100, Y: 100},
						Summary:     "Click Save",
						BaseRisk:    domain.RiskL1LowImpact,
					},
				}, nil
			case 2:
				return PlanDecision{Done: true, Summary: "all done"}, nil
			case 3:
				return PlanDecision{
					Summary: "retry click save",
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 120, Y: 100},
						Summary:     "Retry Save",
						BaseRisk:    domain.RiskL1LowImpact,
					},
				}, nil
			default:
				return PlanDecision{Done: true, Summary: "saved after retry"}, nil
			}
		}}

		eng, err := NewEngine(Config{
			SessionID:             "sess-premature-done-1",
			ShareMode:             domain.ShareFollowActive,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			Observer:              &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}}},
			Proposer:              prop,
			Planner:               planner,
			MaxSteps:              5,
			UnchangedScreenLimit:  10,
			PostScrollSettleDelay: -1,
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-premature-done", "save the document", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted || res.Summary != "saved after retry" {
			t.Fatalf("expected completion after retry, got status=%s summary=%q detail=%q", res.Status, res.Summary, res.Detail)
		}
		if call != 4 {
			t.Fatalf("expected 4 planner calls (fail -> premature done rejected -> retry -> done), got %d", call)
		}
		if len(prop.actions) != 2 {
			t.Fatalf("expected 2 dispatched actions, got %d", len(prop.actions))
		}
		if res.Checkpoint.DoneRejections != 1 {
			t.Fatalf("expected DoneRejections=1, got %d", res.Checkpoint.DoneRejections)
		}
		if !strings.Contains(advisories[2], "Previous side-effect action failed and was not completed (") {
			t.Fatalf("expected factual premature-done advisory on turn 3, got %q", advisories[2])
		}
		if strings.Contains(advisories[2], "sk-supersecret1234567890") {
			t.Fatalf("secret leaked into advisory: %q", advisories[2])
		}
	})

	t.Run("resets failed side-effect flag on goal update", func(t *testing.T) {
		var eng *Engine
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{
				{Outcome: domain.OutcomeRejected, Reason: "visual drift"},
			},
			errs: []error{
				errors.New("local target patch drifted"),
			},
			onCall: func(idx int) {
				// Simulate user steering to a new goal right after the failed action,
				// before turn 2 calls syncGoalUpdate() and the planner.
				if idx == 0 && eng != nil {
					eng.Steer("new goal already satisfied")
				}
			},
		}
		call := 0
		planner := funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			call++
			if call == 1 {
				return PlanDecision{
					Summary: "click save",
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 100, Y: 100},
						Summary:     "Click Save",
						BaseRisk:    domain.RiskL1LowImpact,
					},
				}, nil
			}
			return PlanDecision{Done: true, Summary: "done for new goal"}, nil
		}}
		var err error
		eng, err = NewEngine(Config{
			SessionID:        "sess-premature-done-goal-reset",
			ShareMode:        domain.ShareFollowActive,
			ConversationMode: config.PlannerConversationSingleTurn,
			ReflectMode:      config.PlannerReflectOff,
			Observer:         &v078Obs{frames: [][]byte{{1}, {2}, {3}}},
			Proposer:         prop,
			Planner:          planner,
			MaxSteps:         5,
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-goal-reset", "old goal", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted {
			t.Fatalf("expected RunCompleted, got %s (%s)", res.Status, res.Detail)
		}
		if res.Checkpoint.DoneRejections != 0 {
			t.Fatalf("expected DoneRejections=0 after goal update reset, got %d", res.Checkpoint.DoneRejections)
		}
		if call != 2 {
			t.Fatalf("expected 2 planner calls, got %d", call)
		}
	})

	t.Run("pauses with RunPausedClarification after 3 consecutive done claims following failed side-effect", func(t *testing.T) {
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{
				{Outcome: domain.OutcomeRejected, Reason: "visual drift"},
			},
			errs: []error{
				errors.New("local target patch drifted"),
			},
		}
		call := 0
		planner := funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			call++
			if call == 1 {
				return PlanDecision{
					Summary: "click save",
					Action: &domain.Action{
						Kind:        domain.ActionClick,
						TargetPoint: domain.Point{X: 100, Y: 100},
						Summary:     "Click Save",
						BaseRisk:    domain.RiskL1LowImpact,
					},
				}, nil
			}
			return PlanDecision{Done: true, Summary: fmt.Sprintf("premature done %d", call)}, nil
		}}
		eng, err := NewEngine(Config{
			SessionID:             "sess-premature-done-3x",
			ShareMode:             domain.ShareFollowActive,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			Observer:              &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}}},
			Proposer:              prop,
			Planner:               planner,
			MaxSteps:              5,
			UnchangedScreenLimit:  10,
			PostScrollSettleDelay: -1,
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-premature-done-3x", "save the document", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunPausedClarification {
			t.Fatalf("expected RunPausedClarification (NOT RunCompleted), got status=%s summary=%q detail=%q", res.Status, res.Summary, res.Detail)
		}
		if call != 4 {
			t.Fatalf("expected 4 planner calls (1 fail + 3 done claims), got %d", call)
		}
		if !res.Checkpoint.SafeToResume || res.Checkpoint.HasAmbiguousPending {
			t.Fatalf("expected safe non-ambiguous checkpoint, got %+v", res.Checkpoint)
		}
	})

	t.Run("scroll is side-effect and soft-unchanged scroll blocks immediate done", func(t *testing.T) {
		if !isSideEffectActionKind(domain.ActionScroll) {
			t.Fatal("expected ActionScroll to be classified as side-effect action")
		}
		prop := &scriptedSideEffectProposer{
			results: []domain.ActionResult{
				{Outcome: domain.OutcomeSubmitted},
				{Outcome: domain.OutcomeVerified},
			},
		}
		call := 0
		planner := funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
			call++
			switch call {
			case 1:
				return PlanDecision{
					Summary: "scroll down",
					Action: &domain.Action{
						Kind:           domain.ActionScroll,
						DeltaY:         -240,
						CoordinateLess: true,
						Summary:        "Scroll down",
						BaseRisk:       domain.RiskL1LowImpact,
					},
				}, nil
			case 2:
				return PlanDecision{Done: true, Summary: "done after soft-unchanged scroll"}, nil
			case 3:
				return PlanDecision{
					Summary: "retry scroll down",
					Action: &domain.Action{
						Kind:           domain.ActionScroll,
						DeltaY:         -480,
						CoordinateLess: true,
						Summary:        "Retry scroll down",
						BaseRisk:       domain.RiskL1LowImpact,
					},
				}, nil
			default:
				return PlanDecision{Done: true, Summary: "completed"}, nil
			}
		}}
		scrollCalls := 0
		eng, err := NewEngine(Config{
			SessionID:             "sess-scroll-soft-unchanged",
			ShareMode:             domain.ShareFollowActive,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			Observer:              &v078Obs{frames: [][]byte{{1}, {2}, {3}, {4}, {5}}},
			Proposer:              prop,
			Planner:               planner,
			MaxSteps:              5,
			UnchangedScreenLimit:  10,
			PostScrollSettleDelay: -1,
			PostVerifierEx: func(_ context.Context, _, _ domain.ObservationSnapshot, act domain.Action) PostVerifyResult {
				if act.Kind == domain.ActionScroll {
					scrollCalls++
					if scrollCalls == 1 {
						return PostVerifyResult{OK: true, SoftUnchanged: true, Detail: "scroll did not shift viewport"}
					}
					return PostVerifyResult{OK: true, Detail: "scroll shifted viewport"}
				}
				return PostVerifyResult{OK: true}
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-scroll-soft-unchanged", "scroll to bottom", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted || call != 4 || res.Checkpoint.DoneRejections != 1 {
			t.Fatalf("expected scroll soft-unchanged to reject immediate done once, got status=%s call=%d doneRejections=%d",
				res.Status, call, res.Checkpoint.DoneRejections)
		}
	})
}

func TestV0101MatchNamedControlClickCommand(t *testing.T) {
	accept := []struct {
		goal      string
		wantLabel string
		wantKind  domain.ActionKind
	}{
		// EN
		{"click Save", "Save", domain.ActionClick},
		{"please press Cancel.", "Cancel", domain.ActionClick},
		{"tap OK", "OK", domain.ActionClick},
		{"click \"Export\"", "Export", domain.ActionClick},
		{"double click README.md", "README.md", domain.ActionDoubleClick},
		{"double-click README.md", "README.md", domain.ActionDoubleClick},
		{"click Standard", "Standard", domain.ActionClick},
		// ZH-CN / ZH-TW
		{"点保存", "保存", domain.ActionClick},
		{"点击确定", "确定", domain.ActionClick},
		{"点击取消", "取消", domain.ActionClick},
		{"按确认", "确认", domain.ActionClick},
		{"双击文件", "文件", domain.ActionDoubleClick},
		{"點儲存", "儲存", domain.ActionClick},
		{"點擊確定", "確定", domain.ActionClick},
		// JA
		{"「保存」をクリック", "保存", domain.ActionClick},
		{"保存をクリック", "保存", domain.ActionClick},
		{"キャンセルを押す", "キャンセル", domain.ActionClick},
		{"ダブルクリック README.md", "README.md", domain.ActionDoubleClick},
		{"「ファイル」をダブルクリック", "ファイル", domain.ActionDoubleClick},
		// DE
		{"Auf Speichern klicken", "Speichern", domain.ActionClick},
		{"Speichern klicken", "Speichern", domain.ActionClick},
		{"Doppelklick auf Datei", "Datei", domain.ActionDoubleClick},
		// KO
		{"저장 클릭", "저장", domain.ActionClick},
		{"확인 누르기", "확인", domain.ActionClick},
		{"더블클릭 README.md", "README.md", domain.ActionDoubleClick},
		// ES
		{"haz clic en Guardar", "Guardar", domain.ActionClick},
		{"clic en Cancelar", "Cancelar", domain.ActionClick},
		{"doble clic en README.md", "README.md", domain.ActionDoubleClick},
		// FR
		{"clique sur Enregistrer", "Enregistrer", domain.ActionClick},
		{"cliquez sur Annuler", "Annuler", domain.ActionClick},
		{"double-clique sur README.md", "README.md", domain.ActionDoubleClick},
	}
	for _, tc := range accept {
		gotLabel, gotKind, ok := MatchNamedControlClickCommand(tc.goal)
		if !ok || gotLabel != tc.wantLabel || gotKind != tc.wantKind {
			t.Errorf("MatchNamedControlClickCommand(%q) = (%q, %q, %v), want (%q, %q, true)",
				tc.goal, gotLabel, gotKind, ok, tc.wantLabel, tc.wantKind)
		}
	}

	longLabel := strings.Repeat("a", 41)
	reject := []string{
		"",
		"click ",
		"点",
		"click Save?",
		"点保存？",
		// Compound multi-step
		"click Save and then close",
		"click Save and close",
		"点保存然后关闭",
		"点保存再提交",
		"点保存并退出",
		"click Save, close",
		"点保存，输入内容",
		// URLs & bare domains
		"click https://example.com",
		"click http://example.com/login",
		"click google.com",
		"click sub.example.org",
		"click www.example.com",
		// > 40 runes
		"click " + longLabel,
		// Numeric-only badge targets
		"click 2",
		"点 2",
		"点击2",
		"press 3",
		"「2」をクリック",
		"2 클릭",
		"clic en 5",
		// Show numbers / hover / deferred click-it / existing micro-commands
		"show numbers",
		"显示数字",
		"hover over Save",
		"point at Cancel",
		"click it",
		"点它",
		"scroll down",
		"open Safari",
		"打开 https://example.com",
	}
	for _, g := range reject {
		if label, kind, ok := MatchNamedControlClickCommand(g); ok {
			t.Errorf("MatchNamedControlClickCommand(%q) MUST reject, got (%q, %q)", g, label, kind)
		}
	}
}

type namedClickTestObs struct {
	win domain.WindowIdentity
	seq int
}

func (o *namedClickTestObs) Displays(context.Context) ([]domain.DisplayInfo, error) { return nil, nil }
func (o *namedClickTestObs) ActiveWindow(context.Context, int) (domain.WindowIdentity, error) {
	return o.win, nil
}
func (o *namedClickTestObs) Capture(_ context.Context, _ ports.CaptureRequest) (domain.ObservationSnapshot, error) {
	o.seq++
	return domain.ObservationSnapshot{
		ObservationID: fmt.Sprintf("obs-%d", o.seq),
		ActiveWindow:  o.win,
		EncodedJPEG:   []byte{byte(o.seq)},
		Layout: domain.CompositionLayout{
			EncodedSize: domain.Size{Width: 1280, Height: 720},
		},
	}, nil
}

func TestV0101TryRunAXNamedClickFastPath(t *testing.T) {
	makeEngine := func(els []grounding.Element, truncated bool, sensitiveWin bool, plannerCalls *int, prop *v078Proposer) *Engine {
		obs := &namedClickTestObs{
			win: domain.WindowIdentity{
				WindowID:     "win-1",
				PID:          42,
				Title:        "Editor",
				Bounds:       domain.Rect{X: 0, Y: 0, Width: 1280, Height: 720},
				Integrity:    domain.IntegrityMedium,
				SensitiveApp: sensitiveWin,
			},
		}
		eng, err := NewEngine(Config{
			SessionID: "sess-named-click",
			ShareMode: domain.ShareFollowActive,
			Observer:  obs,
			Proposer:  prop,
			Planner: funcPlanner{fn: func(context.Context, PlanRequest) (PlanDecision, error) {
				*plannerCalls++
				return PlanDecision{Done: true, Summary: "planner fallback"}, nil
			}},
			AXSnapshotFn: func(context.Context, int) ([]grounding.Element, bool) {
				return els, truncated
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		return eng
	}

	t.Run("unique match dispatches 0-token click and records transcript", func(t *testing.T) {
		prop := &v078Proposer{}
		plannerCalls := 0
		eng := makeEngine([]grounding.Element{
			{ID: "b1", Role: "AXButton", Name: " Save ", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
			{ID: "b2", Role: "AXButton", Name: "Cancel", Bounds: domain.Rect{X: 200, Y: 200, Width: 80, Height: 30}, Enabled: true},
		}, false, false, &plannerCalls, prop)

		res, err := eng.Run(context.Background(), "t-nc-1", "click save", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted {
			t.Fatalf("expected RunCompleted, got %s (%s)", res.Status, res.Detail)
		}
		if plannerCalls != 0 {
			t.Fatalf("expected 0 planner calls, got %d", plannerCalls)
		}
		if len(prop.actions) != 1 {
			t.Fatalf("expected 1 dispatched action, got %d", len(prop.actions))
		}
		act := prop.actions[0]
		if act.Kind != domain.ActionClick || act.TargetPoint.X != 140 || act.TargetPoint.Y != 215 {
			t.Fatalf("unexpected action: %+v", act)
		}
		if len(res.Transcript) != 1 || !res.Transcript[0].Verified {
			t.Fatalf("expected 1 verified transcript entry, got %+v", res.Transcript)
		}
	})

	t.Run("0 matches falls through to planner", func(t *testing.T) {
		prop := &v078Proposer{}
		plannerCalls := 0
		eng := makeEngine([]grounding.Element{
			{ID: "b1", Role: "AXButton", Name: "Cancel", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
		}, false, false, &plannerCalls, prop)

		res, err := eng.Run(context.Background(), "t-nc-0", "click Save", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted || plannerCalls != 1 || len(prop.actions) != 0 {
			t.Fatalf("expected planner fallback, got status=%s plannerCalls=%d actions=%d", res.Status, plannerCalls, len(prop.actions))
		}
	})

	t.Run("2 matches falls through to planner", func(t *testing.T) {
		prop := &v078Proposer{}
		plannerCalls := 0
		eng := makeEngine([]grounding.Element{
			{ID: "b1", Role: "AXButton", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
			{ID: "b2", Role: "AXButton", Name: "save", Bounds: domain.Rect{X: 300, Y: 200, Width: 80, Height: 30}, Enabled: true},
		}, false, false, &plannerCalls, prop)

		res, err := eng.Run(context.Background(), "t-nc-2", "click Save", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted || plannerCalls != 1 || len(prop.actions) != 0 {
			t.Fatalf("expected planner fallback for ambiguous match, got status=%s plannerCalls=%d actions=%d", res.Status, plannerCalls, len(prop.actions))
		}
	})

	t.Run("password and sensitive window are blocked", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			els          []grounding.Element
			sensitiveWin bool
			truncated    bool
		}{
			{
				name: "sensitive element",
				els: []grounding.Element{
					{ID: "p1", Role: "AXTextField", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true, Sensitive: true},
				},
			},
			{
				name: "password role",
				els: []grounding.Element{
					{ID: "p2", Role: "AXSecureTextField", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
				},
			},
			{
				name: "disabled control",
				els: []grounding.Element{
					{ID: "p3", Role: "AXButton", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: false},
				},
			},
			{
				name: "sensitive window",
				els: []grounding.Element{
					{ID: "b1", Role: "AXButton", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
				},
				sensitiveWin: true,
			},
			{
				name: "truncated snapshot",
				els: []grounding.Element{
					{ID: "b1", Role: "AXButton", Name: "Save", Bounds: domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}, Enabled: true},
				},
				truncated: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				prop := &v078Proposer{}
				plannerCalls := 0
				eng := makeEngine(tc.els, tc.truncated, tc.sensitiveWin, &plannerCalls, prop)
				res, err := eng.Run(context.Background(), "t-nc-block-"+tc.name, "click Save", 1)
				if tc.sensitiveWin {
					if err == nil || res.Status != RunPausedPrivacy || len(prop.actions) != 0 || plannerCalls != 0 {
						t.Fatalf("%s: expected privacy pause (0 actions, 0 planner calls), got status=%s actions=%d plannerCalls=%d err=%v",
							tc.name, res.Status, len(prop.actions), plannerCalls, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("Run error: %v", err)
				}
				if len(prop.actions) != 0 || plannerCalls != 1 {
					t.Fatalf("%s: expected blocked fast-path (0 actions, 1 planner call), got status=%s actions=%d plannerCalls=%d",
						tc.name, res.Status, len(prop.actions), plannerCalls)
				}
			})
		}
	})

	t.Run("double-click fast-path dispatches ActionDoubleClick", func(t *testing.T) {
		prop := &v078Proposer{}
		plannerCalls := 0
		eng := makeEngine([]grounding.Element{
			{ID: "f1", Role: "AXButton", Name: "README.md", Bounds: domain.Rect{X: 50, Y: 60, Width: 120, Height: 24}, Enabled: true},
		}, false, false, &plannerCalls, prop)

		res, err := eng.Run(context.Background(), "t-nc-dbl", "double-click README.md", 1)
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if res.Status != RunCompleted || plannerCalls != 0 || len(prop.actions) != 1 {
			t.Fatalf("expected 0-token double-click, got status=%s plannerCalls=%d actions=%d", res.Status, plannerCalls, len(prop.actions))
		}
		if prop.actions[0].Kind != domain.ActionDoubleClick {
			t.Fatalf("expected ActionDoubleClick, got %s", prop.actions[0].Kind)
		}
		if got := fmt.Sprintf("%.0f,%.0f", prop.actions[0].TargetPoint.X, prop.actions[0].TargetPoint.Y); got != "110,72" {
			t.Fatalf("unexpected center point: %s", got)
		}
	})
}
