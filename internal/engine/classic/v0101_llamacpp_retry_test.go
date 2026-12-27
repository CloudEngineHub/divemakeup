package classic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
)

func TestV0101LlamaCppMissingMMProjFailsFastWithoutStrippingImage(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"image input is not supported - hint: if this is unexpected, you may need to provide the mmproj"}}`))
		}))
		defer srv.Close()

		p, err := NewOpenAICompatPlanner(OpenAICompatConfig{
			Endpoint:  srv.URL + "/v1/chat/completions",
			Model:     "custom-vlm",
			SendImage: true,
		})
		if err != nil {
			t.Fatalf("NewOpenAICompatPlanner: %v", err)
		}
		_, err = p.Plan(context.Background(), PlanRequest{
			TaskID:      "t-mmproj",
			Prompt:      "click ok",
			StepSeq:     1,
			Observation: testSafeObsV079(),
		})
		if err == nil || !strings.Contains(err.Error(), "--mmproj") {
			t.Fatalf("status=%d expected actionable --mmproj error, got %v", status, err)
		}
		if calls.Load() != 1 {
			t.Fatalf("status=%d must not silently strip images and retry, got %d calls", status, calls.Load())
		}
	}
}

func TestV0101ThinkingFieldRetryPreservesScreenshot(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rawBody, _ := json.Marshal(body)
		if !strings.Contains(string(rawBody), "image_url") {
			t.Errorf("attempt %d unexpectedly stripped image_url screenshot!", n)
		}
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			// Unrelated 400 mentioning model name containing "vision" and rejecting "think" field.
			_, _ = w.Write([]byte(`{"error":{"message":"unknown parameter think for model qwen3-vision"}}`))
			return
		}
		if _, hasThink := body["think"]; hasThink {
			t.Errorf("retry should have stripped injected think parameter")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"done\":true,\"summary\":\"ok\"}"}}]}`))
	}))
	defer srv.Close()

	p, err := NewOpenAICompatPlanner(OpenAICompatConfig{
		Endpoint:  srv.URL + "/v1/chat/completions",
		Model:     "qwen3-vision",
		SendImage: true,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatPlanner: %v", err)
	}
	dec, err := p.Plan(context.Background(), PlanRequest{
		TaskID:      "t-think-keep-img",
		Prompt:      "describe",
		StepSeq:     1,
		Observation: testSafeObsV079(),
	})
	if err != nil || !dec.Done {
		t.Fatalf("expected success with screenshot preserved, dec=%+v err=%v", dec, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 calls (initial + 1 thinking-stripped retry with image), got %d", calls.Load())
	}
	_ = config.ErrLlamaCppMMProjMissingMsg
}
