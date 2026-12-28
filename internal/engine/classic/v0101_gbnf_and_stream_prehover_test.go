package classic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0101CompactVerbProtocolAllVerbsAndRejects(t *testing.T) {
	// Valid JSON must never be intercepted by compact @verb parser.
	jsonDec, err := ParsePlanJSON(`{"done":true,"thought":"@click 1,2","summary":"real json"}`)
	if err != nil || !jsonDec.Done || jsonDec.Summary != "real json" || jsonDec.Thought != "@click 1,2" {
		t.Fatalf("valid JSON intercepted or altered: dec=%+v err=%v", jsonDec, err)
	}
	// JSON with lead_ms decodes cleanly.
	leadDec, err := ParsePlanJSON(`{"done":false,"action":{"kind":"click","x":120,"y":240,"lead_ms":250}}`)
	if err != nil || leadDec.Action == nil || leadDec.Action.LeadMS != 250 {
		t.Fatalf("JSON lead_ms decode failed: dec=%+v err=%v", leadDec, err)
	}
	// Out-of-range lead_ms rejected.
	if _, err := ParsePlanJSON(`{"done":false,"action":{"kind":"click","x":120,"y":240,"lead_ms":1501}}`); !IsRecoverableSchemaError(err) {
		t.Fatalf("expected schema error for lead_ms > 1500, got %v", err)
	}

	// Single non-JSON prefix line followed by @verb line populates Thought.
	prefDec, err := ParsePlanJSON("Clicking submit button\n@click 100,200 lead_ms=180")
	if err != nil || prefDec.Action == nil || prefDec.Thought != "Clicking submit button" ||
		prefDec.Action.Kind != domain.ActionClick || prefDec.Action.TargetPoint != (domain.Point{X: 100, Y: 200}) ||
		prefDec.Action.LeadMS != 180 {
		t.Fatalf("prefix + @click failed: dec=%+v err=%v", prefDec, err)
	}

	// @click #id
	hashDec, err := ParsePlanJSON(`@click #7`)
	if err != nil || hashDec.TargetElementID != 7 || hashDec.Action == nil || hashDec.Action.Kind != domain.ActionClick {
		t.Fatalf("@click #7 failed: dec=%+v err=%v", hashDec, err)
	}
	// @double_click, @right_click, @move
	dcDec, err := ParsePlanJSON(`@double_click 50,60`)
	if err != nil || dcDec.Action == nil || dcDec.Action.Kind != domain.ActionDoubleClick || dcDec.Action.TargetPoint != (domain.Point{X: 50, Y: 60}) {
		t.Fatalf("@double_click failed: dec=%+v err=%v", dcDec, err)
	}
	rcDec, err := ParsePlanJSON(`@right_click 70,80`)
	if err != nil || rcDec.Action == nil || rcDec.Action.Kind != domain.ActionRightClick {
		t.Fatalf("@right_click failed: dec=%+v err=%v", rcDec, err)
	}
	mvDec, err := ParsePlanJSON(`@move 12.5,34.5`)
	if err != nil || mvDec.Action == nil || mvDec.Action.Kind != domain.ActionMove || mvDec.Action.TargetPoint != (domain.Point{X: 12.5, Y: 34.5}) {
		t.Fatalf("@move failed: dec=%+v err=%v", mvDec, err)
	}
	// @drag
	drDec, err := ParsePlanJSON(`@drag 10,20 -> 300,400`)
	if err != nil || drDec.Action == nil || drDec.Action.Kind != domain.ActionDrag ||
		drDec.Action.TargetPoint != (domain.Point{X: 10, Y: 20}) || drDec.Action.EndPoint != (domain.Point{X: 300, Y: 400}) {
		t.Fatalf("@drag failed: dec=%+v err=%v", drDec, err)
	}
	// @scroll without and with coordinates
	sc1, err := ParsePlanJSON(`@scroll 0,-120`)
	if err != nil || sc1.Action == nil || sc1.Action.Kind != domain.ActionScroll || !sc1.Action.CoordinateLess || sc1.Action.DeltaY != -120 {
		t.Fatalf("@scroll coordless failed: dec=%+v err=%v", sc1, err)
	}
	sc2, err := ParsePlanJSON(`@scroll 0,120 400,500`)
	if err != nil || sc2.Action == nil || sc2.Action.CoordinateLess || sc2.Action.TargetPoint != (domain.Point{X: 400, Y: 500}) {
		t.Fatalf("@scroll with xy failed: dec=%+v err=%v", sc2, err)
	}
	// @type (including JSON escapes and embedded braces)
	tyDec, err := ParsePlanJSON(`@type "{\"done\":true}"`)
	if err != nil || tyDec.Action == nil || tyDec.Action.Kind != domain.ActionText || tyDec.Action.Text != `{"done":true}` {
		t.Fatalf("@type failed: dec=%+v err=%v", tyDec, err)
	}
	// @key single and combo
	k1, err := ParsePlanJSON(`@key enter`)
	if err != nil || k1.Action == nil || k1.Action.Kind != domain.ActionPress || len(k1.Action.Keys) != 1 || k1.Action.Keys[0] != "enter" {
		t.Fatalf("@key single failed: dec=%+v err=%v", k1, err)
	}
	k2, err := ParsePlanJSON(`@key cmd+shift+s`)
	if err != nil || k2.Action == nil || k2.Action.Kind != domain.ActionHotkey || len(k2.Action.Keys) != 3 {
		t.Fatalf("@key combo failed: dec=%+v err=%v", k2, err)
	}
	// @open_url with optional app (cross-platform browser name; OS allowlist enforced).
	ouDec, err := ParsePlanJSON(`@open_url "https://example.com/path" app="Chrome"`)
	if err != nil || ouDec.Action == nil || ouDec.Action.Kind != domain.ActionOpenURL ||
		ouDec.Action.Text != "https://example.com/path" || ouDec.Action.App != "Chrome" {
		t.Fatalf("@open_url failed: dec=%+v err=%v", ouDec, err)
	}
	// @open_app
	oaDec, err := ParsePlanJSON(`@open_app "Calculator"`)
	if err != nil || oaDec.Action == nil || oaDec.Action.Kind != domain.ActionOpenApp || oaDec.Action.Text != "Calculator" {
		t.Fatalf("@open_app failed: dec=%+v err=%v", oaDec, err)
	}
	// @wait and @wait_until
	wtDec, err := ParsePlanJSON(`@wait 500`)
	if err != nil || wtDec.Action == nil || wtDec.Action.Kind != domain.ActionWait || wtDec.Action.WaitMS != 500 || wtDec.Action.BaseRisk != domain.RiskL0ReadOnly {
		t.Fatalf("@wait failed: dec=%+v err=%v", wtDec, err)
	}
	wuDec, err := ParsePlanJSON(`@wait_until 2500`)
	if err != nil || wuDec.Action == nil || wuDec.Action.Kind != domain.ActionWait || wuDec.Action.WaitUntilMS != 2500 || wuDec.Action.BaseRisk != domain.RiskL0ReadOnly {
		t.Fatalf("@wait_until failed: dec=%+v err=%v", wuDec, err)
	}
	// @done and @ask
	dnDec, err := ParsePlanJSON(`@done "Completed cleanly"`)
	if err != nil || !dnDec.Done || dnDec.Summary != "Completed cleanly" {
		t.Fatalf("@done failed: dec=%+v err=%v", dnDec, err)
	}
	asDec, err := ParsePlanJSON(`@ask "Which file should I open?"`)
	if err != nil || asDec.ClarifyQuestion != "Which file should I open?" {
		t.Fatalf("@ask failed: dec=%+v err=%v", asDec, err)
	}

	// Rejects.
	rejects := []string{
		`@click 10,20 lead_ms=1501`,
		`@click 10,20 lead_ms=-5`,
		`@click NaN,10`,
		`@click #0`,
		`@drag 10,20 30,40`,
		`@scroll 0,0`,
		`@open_url "javascript:alert(1)"`,
		`@open_url "https://example.com" app="not-a-browser"`,
		`@open_app ""`,
		`@type ""`,
		`@key cmd++s`,
		`@wait 5001`,
		`@wait -1`,
		`@ask "   "`,
		`@unknown 1,2`,
		"line1\n@click 1,2\nline3",
	}
	for _, raw := range rejects {
		if dec, err := ParsePlanJSON(raw); err == nil {
			t.Errorf("expected rejection for %q, got dec=%+v", raw, dec)
		} else if !IsRecoverableSchemaError(err) {
			t.Errorf("expected SchemaValidationError for %q, got %T: %v", raw, err, err)
		}
	}
}

func TestV0101OpenAIGrammarFallbackAndMMProjGuard(t *testing.T) {
	var (
		mu       sync.Mutex
		sawGram  []bool
		callNums atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNums.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, hasG := body["grammar"]
		mu.Lock()
		sawGram = append(sawGram, hasG)
		mu.Unlock()
		if n == 1 {
			if !hasG {
				t.Errorf("call 1 expected grammar attached")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported field grammar"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"done\":true,\"summary\":\"ok\"}"}}]}`))
	}))
	defer srv.Close()

	// Derive port from httptest URL and enable embedded mode on that exact port.
	var port int
	_, _ = fmt.Sscanf(strings.TrimPrefix(srv.URL, "http://127.0.0.1:"), "%d", &port)
	localCfg := config.LocalLLMConfig{
		Enabled:     true,
		RuntimeMode: config.LocalRuntimeEmbedded,
		Port:        port,
	}
	p, err := NewOpenAICompatPlanner(OpenAICompatConfig{
		Endpoint: srv.URL + "/v1/chat/completions",
		Model:    "qwen3-vl-4b",
		LocalLLM: localCfg,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatPlanner: %v", err)
	}

	// First turn: sends grammar, gets 400, latches grammarUnsupported, retries without grammar.
	dec, err := p.Plan(context.Background(), PlanRequest{TaskID: "t1", Prompt: "ok", StepSeq: 1})
	if err != nil || !dec.Done {
		t.Fatalf("turn 1 expected success, dec=%+v err=%v", dec, err)
	}
	// Second turn: must NOT attach grammar anymore.
	dec2, err := p.Plan(context.Background(), PlanRequest{TaskID: "t1", Prompt: "ok2", StepSeq: 2})
	if err != nil || !dec2.Done {
		t.Fatalf("turn 2 expected success, dec=%+v err=%v", dec2, err)
	}
	mu.Lock()
	got := append([]bool(nil), sawGram...)
	mu.Unlock()
	if len(got) != 3 || !got[0] || got[1] || got[2] {
		t.Fatalf("unexpected grammar sequence: got=%v want=[true false false]", got)
	}

	// Missing --mmproj must NOT latch grammarUnsupported.
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"image input is not supported - provide mmproj"}}`))
	}))
	defer mmSrv.Close()
	var mmPort int
	_, _ = fmt.Sscanf(strings.TrimPrefix(mmSrv.URL, "http://127.0.0.1:"), "%d", &mmPort)
	mp, err := NewOpenAICompatPlanner(OpenAICompatConfig{
		Endpoint:  mmSrv.URL + "/v1/chat/completions",
		Model:     "custom-vlm",
		SendImage: true,
		LocalLLM:  config.LocalLLMConfig{Enabled: true, RuntimeMode: config.LocalRuntimeEmbedded, Port: mmPort},
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatPlanner mmproj: %v", err)
	}
	_, err = mp.Plan(context.Background(), PlanRequest{
		TaskID:      "t-mm",
		Prompt:      "click",
		StepSeq:     1,
		Observation: testSafeObsV079(),
	})
	if err == nil || !strings.Contains(err.Error(), "--mmproj") {
		t.Fatalf("expected --mmproj error, got %v", err)
	}
	if mp.grammarUnsupported.Load() {
		t.Fatal("missing --mmproj error must NOT latch grammarUnsupported")
	}
}

func TestV0101SSEStreamPreHoverMidStreamAndJSONFallback(t *testing.T) {
	type preHoverEvent struct {
		kind   string
		x, y   float64
		elemID int
	}
	evCh := make(chan preHoverEvent, 4)
	releaseTail := make(chan struct{})
	var sawStream atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if st, ok := body["stream"].(bool); ok && st {
			sawStream.Store(true)
		}
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		chunks := []string{
			`{"choices":[{"delta":{"content":"{\"done\":false,\"action\":{\"kind\":\"click\","}}]}`,
			`{"choices":[{"delta":{"content":"\"x\":320,\"y\":240,"}}]}`,
		}
		for _, ch := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ch)
			fl.Flush()
		}
		// Hold the stream open until the test confirms OnStreamPreHover fired mid-stream!
		select {
		case <-releaseTail:
		case <-time.After(3 * time.Second):
		}
		tail := []string{
			`{"choices":[{"delta":{"content":"\"summary\":\"Save\"}}"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`,
		}
		for _, ch := range tail {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ch)
			fl.Flush()
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer srv.Close()

	p, err := NewOpenAICompatPlanner(OpenAICompatConfig{
		Endpoint:             srv.URL + "/v1/chat/completions",
		Model:                "gpt-4o-mini",
		EnableStreamPreHover: true,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatPlanner: %v", err)
	}

	var calls atomic.Int32
	doneCh := make(chan struct {
		dec PlanDecision
		err error
	}, 1)
	go func() {
		dec, pErr := p.Plan(context.Background(), PlanRequest{
			TaskID:  "t-sse",
			Prompt:  "click save",
			StepSeq: 1,
			OnStreamPreHover: func(kind string, x, y float64, elemID int) {
				calls.Add(1)
				evCh <- preHoverEvent{kind: kind, x: x, y: y, elemID: elemID}
			},
		})
		doneCh <- struct {
			dec PlanDecision
			err error
		}{dec: dec, err: pErr}
	}()

	// PreHover MUST fire before releaseTail closes!
	select {
	case ev := <-evCh:
		if ev.kind != "click" || ev.x != 320 || ev.y != 240 || ev.elemID != 0 {
			t.Fatalf("unexpected pre_hover event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		close(releaseTail)
		t.Fatal("OnStreamPreHover did not fire mid-stream before tail chunks")
	}
	close(releaseTail)

	res := <-doneCh
	if res.err != nil || res.dec.Action == nil || res.dec.Action.Kind != domain.ActionClick ||
		res.dec.Action.TargetPoint != (domain.Point{X: 320, Y: 240}) {
		t.Fatalf("unexpected final streamed decision: dec=%+v err=%v", res.dec, res.err)
	}
	if !sawStream.Load() {
		t.Fatal("expected stream=true on wire when EnableStreamPreHover and OnStreamPreHover are set")
	}
	time.Sleep(25 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("expected OnStreamPreHover called exactly once, got %d", calls.Load())
	}

	// JSON fallback when server ignores stream=true and responds with application/json.
	jsonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"done\":true,\"summary\":\"json-fallback\"}"}}]}`))
	}))
	defer jsonSrv.Close()
	jp, err := NewOpenAICompatPlanner(OpenAICompatConfig{
		Endpoint:             jsonSrv.URL + "/v1/chat/completions",
		Model:                "gpt-4o-mini",
		EnableStreamPreHover: true,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatPlanner json fallback: %v", err)
	}
	jdec, err := jp.Plan(context.Background(), PlanRequest{
		TaskID:           "t-json-fb",
		Prompt:           "done",
		StepSeq:          1,
		OnStreamPreHover: func(string, float64, float64, int) {},
	})
	if err != nil || !jdec.Done || jdec.Summary != "json-fallback" {
		t.Fatalf("JSON fallback failed: dec=%+v err=%v", jdec, err)
	}

	// Partial extraction edge cases (@verb, <think> guard, inspect_roi/done suppression).
	if k, x, y, id, ok := extractPartialPreHover("Aiming at save\n@click 150,250 "); !ok || k != "click" || x != 150 || y != 250 || id != 0 {
		t.Fatalf("extractPartialPreHover @click failed: %q %v %v %d %v", k, x, y, id, ok)
	}
	if _, _, _, _, ok := extractPartialPreHover(`<think>{"action":{"kind":"click","x":1,"y":2}}`); ok {
		t.Fatal("extractPartialPreHover must ignore unclosed <think> block")
	}
	if _, _, _, _, ok := extractPartialPreHover(`{"done":false,"inspect_roi":{"x":10,"y":20,`); ok {
		t.Fatal("extractPartialPreHover must ignore inspect_roi coordinates")
	}
	if _, _, _, _, ok := extractPartialPreHover(`{"done":true,"action":{"kind":"click","x":10,"y":20,`); ok {
		t.Fatal("extractPartialPreHover must ignore done=true payloads")
	}
}

func TestV0101StreamPreHoverCropUnprojectionAndSensitiveSuppression(t *testing.T) {
	// 2x inspect crop unprojection via Engine.Run.
	t.Run("unprojects 2x inspect crop coordinates", func(t *testing.T) {
		baseJPEG := makeMotionTargetJPEG(t, 400, 300, 90, 80, 40, 40)
		win := domain.WindowIdentity{WindowID: "crop-win", AppID: "app", Title: "Editor", PID: 12, Integrity: domain.IntegrityMedium}
		obs := &motionTestObserver{
			frames: []domain.ObservationSnapshot{
				{
					ObservationID: "o1",
					ActiveWindow:  win,
					EncodedJPEG:   baseJPEG,
					Layout: domain.CompositionLayout{
						EncodedSize: domain.Size{Width: 400, Height: 300},
					},
				},
				{
					ObservationID: "o2",
					ActiveWindow:  win,
					EncodedJPEG:   baseJPEG,
					Layout: domain.CompositionLayout{
						EncodedSize: domain.Size{Width: 400, Height: 300},
					},
				},
			},
		}
		var (
			mu     sync.Mutex
			events [][2]float64
		)
		call := 0
		eng, err := NewEngine(Config{
			SessionID:             "sess-prehover-crop",
			ShareMode:             domain.ShareFollowActive,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			Observer:              obs,
			Proposer:              &motionTestProposer{},
			InterStepSettleDelay:  -1,
			PostScrollSettleDelay: -1,
			OnStreamPreHover: func(kind string, x, y float64, elemID int) {
				mu.Lock()
				events = append(events, [2]float64{x, y})
				mu.Unlock()
			},
			Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
				call++
				switch call {
				case 1:
					return PlanDecision{InspectROI: &domain.Rect{X: 40, Y: 40, Width: 100, Height: 80}}, nil
				case 2:
					if req.InspectTransform == nil {
						t.Fatal("expected InspectTransform on turn 2")
					}
					if req.OnStreamPreHover == nil {
						t.Fatal("expected OnStreamPreHover on non-sensitive frame")
					}
					// Center of 2x crop (200x160): (100, 80) -> full-frame (90, 80).
					req.OnStreamPreHover("click", 100, 80, 0)
					return PlanDecision{Done: true, Summary: "done"}, nil
				default:
					return PlanDecision{Done: true, Summary: "done"}, nil
				}
			}},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-prehover-crop", "click icon", 1)
		if err != nil || res.Status != RunCompleted {
			t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
		}
		mu.Lock()
		got := append([][2]float64(nil), events...)
		mu.Unlock()
		if len(got) != 1 || got[0][0] != 90 || got[0][1] != 80 {
			t.Fatalf("expected unprojected pre_hover (90, 80), got %v", got)
		}
	})

	// Sensitive observation suppresses OnStreamPreHover entirely.
	t.Run("suppresses pre_hover on sensitive observation", func(t *testing.T) {
		winSens := domain.WindowIdentity{WindowID: "sens-win", AppID: "app", Title: "Vault", PID: 13, Integrity: domain.IntegrityMedium, SensitiveApp: true}
		obs := &motionTestObserver{
			frames: []domain.ObservationSnapshot{
				{
					ObservationID: "os1",
					ActiveWindow:  winSens,
					EncodedJPEG:   makeMotionTargetJPEG(t, 400, 300, 200, 150, 40, 40),
					Layout: domain.CompositionLayout{
						EncodedSize: domain.Size{Width: 400, Height: 300},
					},
				},
			},
		}
		var cbCalled atomic.Bool
		var sawNilHook atomic.Bool
		eng, err := NewEngine(Config{
			SessionID:             "sess-prehover-sens",
			ShareMode:             domain.ShareFollowActive,
			AllowSensitiveTargets: true,
			ConversationMode:      config.PlannerConversationSingleTurn,
			ReflectMode:           config.PlannerReflectOff,
			Observer:              obs,
			Proposer:              &motionTestProposer{},
			OnStreamPreHover: func(string, float64, float64, int) {
				cbCalled.Store(true)
			},
			Planner: funcPlanner{fn: func(_ context.Context, req PlanRequest) (PlanDecision, error) {
				sawNilHook.Store(req.OnStreamPreHover == nil)
				if req.OnStreamPreHover != nil {
					req.OnStreamPreHover("click", 200, 150, 0)
				}
				return PlanDecision{Done: true, Summary: "done"}, nil
			}},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		res, err := eng.Run(context.Background(), "t-prehover-sens", "check", 1)
		if err != nil || res.Status != RunCompleted {
			t.Fatalf("status=%s err=%v detail=%s", res.Status, err, res.Detail)
		}
		if !sawNilHook.Load() || cbCalled.Load() {
			t.Fatalf("expected OnStreamPreHover suppressed on sensitive observation (sawNil=%v called=%v)", sawNilHook.Load(), cbCalled.Load())
		}
	})
}
