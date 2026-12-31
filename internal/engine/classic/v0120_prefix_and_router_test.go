package classic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0120PrefixCacheByteStabilityAndCachedReadTokens(t *testing.T) {
	img1 := makeSolidTestJPEG(t, 64, 48, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	img2 := makeSolidTestJPEG(t, 64, 48, color.RGBA{R: 40, G: 50, B: 60, A: 255})

	obs1 := domain.ObservationSnapshot{
		ObservationID: "obs-1",
		EncodedJPEG:   img1,
		ActiveWindow: domain.WindowIdentity{
			WindowID: "win-1",
			AppID:    "com.example.app",
			Title:    "Inbox — 12 unread",
			Bounds:   domain.Rect{X: 0, Y: 0, Width: 1280, Height: 720},
		},
	}
	obs2 := domain.ObservationSnapshot{
		ObservationID: "obs-2",
		EncodedJPEG:   img2,
		ActiveWindow: domain.WindowIdentity{
			WindowID: "win-2",
			AppID:    "com.example.app",
			Title:    "Settings — 1920x1080",
			Bounds:   domain.Rect{X: 10, Y: 20, Width: 1920, Height: 1080},
		},
	}

	sysPrompt := ImmutablePrefixSystemPrompt("\nStatic user instructions.")
	for _, needle := range []string{"obs-1", "Inbox", "Settings", "1280", "1920", "task_elapsed_ms", "Step:"} {
		if strings.Contains(sysPrompt, needle) {
			t.Fatalf("immutable system prompt leaked dynamic marker %q", needle)
		}
	}

	t.Run("openai_chat_byte_identical_prefix_and_cached_tokens", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		step := 0
		cli := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var decoded map[string]any
			if err := json.NewDecoder(r.Body).Decode(&decoded); err != nil {
				return nil, err
			}
			mu.Lock()
			bodies = append(bodies, decoded)
			step++
			cur := step
			mu.Unlock()
			if cur == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"{\"done\":false,\"summary\":\"click item\",\"action\":{\"kind\":\"wait\",\"wait_ms\":10}}"}}],"usage":{"prompt_tokens":1000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":640}}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"{\"done\":true,\"summary\":\"done\"}"}}],"usage":{"prompt_tokens":1200,"completion_tokens":10,"prompt_cache_hit_tokens":960}}`)),
			}, nil
		})}

		op, err := NewOpenAICompatPlanner(OpenAICompatConfig{
			Endpoint:   "https://api.openai.com/v1/chat/completions",
			Model:      "gpt-5.1",
			APIKey:     "sk-test",
			SendImage:  true,
			HTTPClient: cli,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer op.Close()

		mem := NewSharedPrefixMemory(sysPrompt, PrefixMemoryConfig{MaxInPrefixImages: 2, Protocol: "openai_compat"})
		mem.AppendTurn(PrefixTurn{Role: PrefixRoleUser, Kind: TurnKindGoalAnchor, Pinned: true, Text: "Goal: check settings"}, false)

		dec1, meta1, err := op.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest: PlanRequest{
				TaskID:           "t-stab",
				Prompt:           "check settings",
				StepSeq:          1,
				TaskElapsedMS:    150,
				FrameCapturedMS:  120,
				LastPlannerRTTMS: 0,
				Observation:      obs1,
			},
			SystemPrompt: sysPrompt,
			PrefixTurns:  mem.SnapshotTurns(),
			TargetKey:    op.TargetKey(),
			PrefixEpoch:  mem.PrefixEpoch(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if meta1.CachedReadTokens != 640 || !meta1.CacheUsageKnown {
			t.Fatalf("expected OpenAI Chat cached_tokens=640, got %+v", meta1)
		}

		histUser1 := BuildHistoricalUserText(1, "opened inbox")
		mem.AppendTurn(PrefixTurn{Role: PrefixRoleUser, Kind: TurnKindFastAct, Seq: 1, Text: histUser1, ImageJPEG: img1}, false)
		mem.AppendTurn(PrefixTurn{Role: PrefixRoleAssistant, Kind: TurnKindFastAct, Seq: 1, Text: dec1.Summary, Outcome: "verified", Verified: true, Protocol: buildAssistantProtocolPayload(op.TargetKey(), dec1, meta1)}, false)

		_, meta2, err := op.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest: PlanRequest{
				TaskID:           "t-stab",
				Prompt:           "check settings",
				StepSeq:          2,
				TaskElapsedMS:    4500,
				FrameCapturedMS:  4480,
				LastPlannerRTTMS: 320,
				Observation:      obs2,
			},
			SystemPrompt: sysPrompt,
			PrefixTurns:  mem.SnapshotTurns(),
			TargetKey:    op.TargetKey(),
			PrefixEpoch:  mem.PrefixEpoch(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if meta2.CachedReadTokens != 960 || !meta2.CacheUsageKnown {
			t.Fatalf("expected OpenAI Chat prompt_cache_hit_tokens=960, got %+v", meta2)
		}

		// Snapshot turn 2 again with completely different dynamic step/time/title/resolution and verify prefix byte identity.
		_, _, err = op.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest: PlanRequest{
				TaskID:           "t-stab",
				Prompt:           "check settings",
				StepSeq:          9,
				TaskElapsedMS:    99999,
				FrameCapturedMS:  99900,
				LastPlannerRTTMS: 888,
				Observation:      obs1,
			},
			SystemPrompt: sysPrompt,
			PrefixTurns:  mem.SnapshotTurns(),
			TargetKey:    op.TargetKey(),
			PrefixEpoch:  mem.PrefixEpoch(),
		})
		if err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(bodies) != 3 {
			t.Fatalf("expected 3 wire calls, got %d", len(bodies))
		}
		m1, _ := bodies[0]["messages"].([]any)
		m2, _ := bodies[1]["messages"].([]any)
		m3, _ := bodies[2]["messages"].([]any)
		if !bytes.Equal(mustJSONBytes(m1[0]), mustJSONBytes(m2[0])) || !bytes.Equal(mustJSONBytes(m2[0]), mustJSONBytes(m3[0])) {
			t.Fatalf("system prompt bytes drifted across steps")
		}
		// Call 1 merges GoalAnchor + tail user content; Call 2 merges GoalAnchor + HistoricalUser1,
		// so the first text block inside messages[1].content (the committed GoalAnchor) must be byte-identical.
		u1Parts, _ := m1[1].(map[string]any)["content"].([]any)
		u2Parts, _ := m2[1].(map[string]any)["content"].([]any)
		if len(u1Parts) == 0 || len(u2Parts) == 0 || !bytes.Equal(mustJSONBytes(u1Parts[0]), mustJSONBytes(u2Parts[0])) {
			t.Fatalf("committed goal anchor content drifted across step 1 -> 2: u1=%s u2=%s", mustJSONBytes(m1[1]), mustJSONBytes(m2[1]))
		}
		// All committed turns (indices 0..len(m2)-2) must be byte-identical between call 2 and call 3.
		if len(m2) != len(m3) || len(m2) < 4 {
			t.Fatalf("unexpected message counts m2=%d m3=%d", len(m2), len(m3))
		}
		for i := 0; i < len(m2)-1; i++ {
			if !bytes.Equal(mustJSONBytes(m2[i]), mustJSONBytes(m3[i])) {
				t.Fatalf("committed prefix message[%d] drifted across dynamic tail changes", i)
			}
		}
		tailJSON := string(mustJSONBytes(m2[len(m2)-1]))
		if !strings.Contains(tailJSON, "[MODE: FAST_ACT]\\n") {
			t.Fatalf("latest user turn missing immutable [MODE: FAST_ACT]\\n header: %s", tailJSON)
		}
		if !strings.Contains(tailJSON, "task_elapsed_ms=4500") || !strings.Contains(tailJSON, "1920x1080") {
			t.Fatalf("expected dynamic time/resolution strictly in uncommitted tail user turn: %s", tailJSON)
		}
	})

	t.Run("anthropic_byte_identical_prefix_and_cached_read_tokens", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		cli := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var decoded map[string]any
			if err := json.NewDecoder(r.Body).Decode(&decoded); err != nil {
				return nil, err
			}
			mu.Lock()
			bodies = append(bodies, decoded)
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"content":[{"type":"tool_use","id":"tu_1","name":"finish_task","input":{"summary":"done"}}],"usage":{"input_tokens":200,"output_tokens":15,"cache_read_input_tokens":1400,"cache_creation_input_tokens":100}}`)),
			}, nil
		})}

		ap, err := NewAnthropicCompatPlanner(AnthropicCompatConfig{
			Endpoint:   "https://api.anthropic.com/v1/messages",
			Model:      "claude-sonnet-4-5",
			APIKey:     "sk-ant-test",
			SendImage:  true,
			HTTPClient: cli,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ap.Close()

		mem := NewSharedPrefixMemory(sysPrompt, PrefixMemoryConfig{MaxInPrefixImages: 2, Protocol: "anthropic"})
		mem.AppendTurn(PrefixTurn{Role: PrefixRoleUser, Kind: TurnKindGoalAnchor, Pinned: true, Text: "Goal: verify cache"}, false)
		mem.AppendTurn(PrefixTurn{Role: PrefixRoleAssistant, Kind: TurnKindFastAct, Seq: 1, Text: "checked", Outcome: "verified", Verified: true}, false)

		_, meta1, err := ap.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest:  PlanRequest{TaskID: "t-ant", Prompt: "verify cache", StepSeq: 2, TaskElapsedMS: 1000, Observation: obs1},
			SystemPrompt: sysPrompt,
			PrefixTurns:  mem.SnapshotTurns(),
			TargetKey:    ap.TargetKey(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if meta1.CachedReadTokens != 1400 || meta1.CacheCreationTokens != 100 || !meta1.CacheUsageKnown || meta1.PromptTokens != 1700 {
			t.Fatalf("unexpected Anthropic cache metrics: %+v", meta1)
		}
		_, _, err = ap.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest:  PlanRequest{TaskID: "t-ant", Prompt: "verify cache", StepSeq: 7, TaskElapsedMS: 88000, Observation: obs2},
			SystemPrompt: sysPrompt,
			PrefixTurns:  mem.SnapshotTurns(),
			TargetKey:    ap.TargetKey(),
		})
		if err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		defer mu.Unlock()
		if !bytes.Equal(mustJSONBytes(bodies[0]["system"]), mustJSONBytes(bodies[1]["system"])) {
			t.Fatal("Anthropic system block bytes drifted")
		}
		if !bytes.Equal(mustJSONBytes(bodies[0]["tools"]), mustJSONBytes(bodies[1]["tools"])) {
			t.Fatal("Anthropic tools bytes drifted")
		}
		m1, _ := bodies[0]["messages"].([]any)
		m2, _ := bodies[1]["messages"].([]any)
		for i := 0; i < len(m1)-1; i++ {
			if !bytes.Equal(mustJSONBytes(m1[i]), mustJSONBytes(m2[i])) {
				t.Fatalf("Anthropic committed prefix message[%d] drifted", i)
			}
		}
		tail := string(mustJSONBytes(m2[len(m2)-1]))
		if !strings.Contains(tail, "[MODE: FAST_ACT]\\n") {
			t.Fatalf("Anthropic latest user turn missing [MODE: FAST_ACT]\\n header: %s", tail)
		}
	})
}

func mustJSONBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestV0120CooldownRouterRetryAfterNormalizationCapabilitiesAnd429Failover(t *testing.T) {
	t.Run("retry_after_int_and_http_date_clamped_to_10m_for_cooldown_5s_for_sleep", func(t *testing.T) {
		now := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
		h := http.Header{}
		h.Set("Retry-After", "45")
		if got := parseRetryAfterHeaderAt(h, now); got != 45*time.Second {
			t.Fatalf("expected 45s, got %v", got)
		}
		h.Set("Retry-After", "1800")
		if got := parseRetryAfterHeaderAt(h, now); got != maxCooldownRetryAfter {
			t.Fatalf("expected clamp to %v, got %v", maxCooldownRetryAfter, got)
		}
		h.Set("Retry-After", now.Add(3*time.Minute).UTC().Format(http.TimeFormat))
		if got := parseRetryAfterHeaderAt(h, now); got != 3*time.Minute {
			t.Fatalf("expected 3m from HTTP-date, got %v", got)
		}
		h.Set("Retry-After", now.Add(45*time.Minute).UTC().Format(http.TimeFormat))
		if got := parseRetryAfterHeaderAt(h, now); got != maxCooldownRetryAfter {
			t.Fatalf("expected HTTP-date clamped to %v, got %v", maxCooldownRetryAfter, got)
		}
		h.Set("Retry-After", now.Add(-10*time.Second).UTC().Format(http.TimeFormat))
		if got := parseRetryAfterHeaderAt(h, now); got != 0 {
			t.Fatalf("expected past HTTP-date -> 0, got %v", got)
		}

		var curNow time.Time = now
		reg := NewCooldownRegistry(30*time.Second, func() time.Time { return curNow })
		k := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://rl.example/v1", Model: "m1"}
		dur := reg.RecordFailureWithRetryAfter(k, 8*time.Minute)
		if dur != 8*time.Minute {
			t.Fatalf("expected cooldown duration 8m, got %v", dur)
		}
		if cooling, rem := reg.InCooldown(k); !cooling || rem != 8*time.Minute {
			t.Fatalf("expected 8m remaining cooldown, got cooling=%v rem=%v", cooling, rem)
		}
		if d := computeRetryBackoff(0, &PlannerHTTPError{Provider: "openai", StatusCode: 429, RetryAfter: 8 * time.Minute}); d != maxRetryAfterCap {
			t.Fatalf("expected inline sleep capped at %v, got %v", maxRetryAfterCap, d)
		}
	})

	t.Run("normalized_route_key_used_even_when_route_key_mismatches_or_is_empty", func(t *testing.T) {
		realKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://real.example/v1/", Model: "real-m"}
		wrongKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://wrong.example/v1", Model: "wrong-m"}
		prim := &fakePrefixPlanner{
			name: "prim-real",
			key:  realKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				return PlanDecision{}, PrefixCallMeta{Target: realKey}, &PlannerHTTPError{Provider: "openai", StatusCode: 503}
			},
		}
		fb := &fakePrefixPlanner{
			name: "fb-empty",
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				return PlanDecision{Done: true, Summary: "fb"}, PrefixCallMeta{}, nil
			},
		}
		r, err := NewCooldownRouter(CooldownRouterConfig{
			Primary:    PlannerRoute{Key: wrongKey, Planner: prim},
			Fallbacks:  []PlannerRoute{{Planner: fb}},
			MaxRetries: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		dec, meta, err := r.PlanWithPrefix(context.Background(), PrefixPlanRequest{TargetKey: realKey})
		if err != nil || !dec.Done {
			t.Fatalf("expected fallback success, got dec=%+v err=%v", dec, err)
		}
		if cooling, _ := r.Registry().InCooldown(realKey); !cooling {
			t.Fatal("expected normalized PrefixPlanner.TargetKey() marked in cooldown")
		}
		if cooling, _ := r.Registry().InCooldown(wrongKey); cooling {
			t.Fatal("raw mismatched rt.Key must NOT be recorded in cooldown")
		}
		if !dec.FallbackUsed || !meta.FallbackUsed || dec.ActualModel != "fb-empty" || meta.ActualModel != "fb-empty" {
			t.Fatalf("expected FallbackUsed=true and ActualModel=fb-empty, got dec=%+v meta=%+v", dec, meta)
		}
	})

	t.Run("429_immediately_fails_over_when_capable_fallback_exists_and_skips_incapable_fallbacks", func(t *testing.T) {
		primKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://p.example/v1", Model: "m-prim"}
		textOnlyKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://text.example/v1", Model: "m-text"}
		noToolsKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://notools.example/v1", Model: "m-notools"}
		goodKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://good.example/v1", Model: "m-good"}

		var primCalls, textCalls, noToolsCalls, goodCalls, sleepCalls atomic.Int32
		prim := &fakePrefixPlanner{
			name: "prim",
			key:  primKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				primCalls.Add(1)
				return PlanDecision{}, PrefixCallMeta{Target: primKey}, &PlannerHTTPError{Provider: "openai", StatusCode: 429, RetryAfter: 3 * time.Minute}
			},
		}
		textOnly := &fakePrefixPlanner{
			name: "text-only",
			key:  textOnlyKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				textCalls.Add(1)
				return PlanDecision{Done: true, Summary: "wrong-text-fb"}, PrefixCallMeta{Target: textOnlyKey}, nil
			},
		}
		noTools := &fakePrefixPlanner{
			name: "no-tools",
			key:  noToolsKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				noToolsCalls.Add(1)
				return PlanDecision{Done: true, Summary: "wrong-notools-fb"}, PrefixCallMeta{Target: noToolsKey}, nil
			},
		}
		good := &fakePrefixPlanner{
			name: "good",
			key:  goodKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				goodCalls.Add(1)
				return PlanDecision{Done: true, Summary: "good-fb"}, PrefixCallMeta{Target: goodKey}, nil
			},
		}

		r, err := NewCooldownRouter(CooldownRouterConfig{
			Primary: PlannerRoute{Key: primKey, Planner: prim},
			Fallbacks: []PlannerRoute{
				{Key: textOnlyKey, Planner: textOnly, CapabilitiesKnown: true, Capabilities: RouteCapabilities{Vision: false, Tools: true}},
				{Key: noToolsKey, Planner: noTools, CapabilitiesKnown: true, Capabilities: RouteCapabilities{Vision: true, Tools: false}},
				{Key: goodKey, Planner: good, CapabilitiesKnown: true, Capabilities: RouteCapabilities{Vision: true, Tools: true, MaxContext: 128000}},
			},
			MaxRetries: 5,
			Sleep: func(context.Context, time.Duration) error {
				sleepCalls.Add(1)
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		img := makeSolidTestJPEG(t, 32, 32, color.RGBA{R: 100, G: 100, B: 100, A: 255})
		dec, meta, err := r.PlanWithPrefix(context.Background(), PrefixPlanRequest{
			PlanRequest: PlanRequest{
				Prompt:       "find icon",
				RequireTools: true,
				Observation:  domain.ObservationSnapshot{EncodedJPEG: img},
			},
			TargetKey: primKey,
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if primCalls.Load() != 1 || sleepCalls.Load() != 0 {
			t.Fatalf("expected immediate 429 failover without sleep retries, primCalls=%d sleepCalls=%d", primCalls.Load(), sleepCalls.Load())
		}
		if textCalls.Load() != 0 || noToolsCalls.Load() != 0 || goodCalls.Load() != 1 {
			t.Fatalf("expected incapable fallbacks skipped, text=%d noTools=%d good=%d", textCalls.Load(), noToolsCalls.Load(), goodCalls.Load())
		}
		if cooling, rem := r.Registry().InCooldown(primKey); !cooling || rem < 2*time.Minute {
			t.Fatalf("expected primary cooled down for Retry-After (~3m), cooling=%v rem=%v", cooling, rem)
		}
		if !dec.FallbackUsed || dec.ActualModel != "m-good" || !dec.ActualTarget.Equal(goodKey) ||
			!meta.FallbackUsed || meta.ActualModel != "m-good" || !meta.ActualTarget.Equal(goodKey) {
			t.Fatalf("expected FallbackUsed/ActualModel/ActualTarget populated, dec=%+v meta=%+v", dec, meta)
		}
	})

	t.Run("429_without_fallback_retries_inline_at_most_once_even_with_max_retries_5", func(t *testing.T) {
		primKey := PlannerTargetKey{Protocol: "openai_compat", Endpoint: "https://solo.example/v1", Model: "m-solo"}
		var calls, sleeps atomic.Int32
		solo := &fakePrefixPlanner{
			name: "solo",
			key:  primKey,
			planFn: func(context.Context, PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
				calls.Add(1)
				return PlanDecision{}, PrefixCallMeta{Target: primKey}, &PlannerHTTPError{Provider: "openai", StatusCode: 429, RetryAfter: 2 * time.Minute}
			},
		}
		r, _ := NewCooldownRouter(CooldownRouterConfig{
			Primary:    PlannerRoute{Key: primKey, Planner: solo},
			MaxRetries: 5,
			Sleep: func(_ context.Context, d time.Duration) error {
				if d > maxRetryAfterCap {
					return errors.New("inline sleep exceeded 5s cap")
				}
				sleeps.Add(1)
				return nil
			},
		})
		if _, _, err := r.PlanWithPrefix(context.Background(), PrefixPlanRequest{TargetKey: primKey}); err == nil {
			t.Fatal("expected 429 error")
		}
		if calls.Load() != 2 || sleeps.Load() != 1 {
			t.Fatalf("expected at most 1 inline retry (2 calls, 1 sleep) on solo 429, got calls=%d sleeps=%d", calls.Load(), sleeps.Load())
		}
		if cooling, rem := r.Registry().InCooldown(primKey); !cooling || rem < 90*time.Second {
			t.Fatalf("expected solo 429 cooled down respecting Retry-After, cooling=%v rem=%v", cooling, rem)
		}
	})
}
