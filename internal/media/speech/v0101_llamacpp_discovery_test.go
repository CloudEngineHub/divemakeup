package speech

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestV0101FetchModelsParsesServerModalitiesAndOverridesHeuristic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				// Architecture input_modalities -> vision=true even for opaque alias.
				{"id": "custom-alias-arch", "architecture": map[string]any{"input_modalities": []string{"text", "image"}}},
				// Modalities array -> vision=true.
				{"id": "custom-alias-mod-arr", "modalities": []string{"text", "image"}},
				// Modalities object -> vision=true.
				{"id": "custom-alias-mod-obj", "modalities": map[string]any{"vision": true}},
				// Capabilities array -> vision=true.
				{"id": "custom-alias-cap-arr", "capabilities": []string{"completion", "vision"}},
				// Capabilities object -> vision=true.
				{"id": "custom-alias-cap-obj", "capabilities": map[string]any{"multimodal": true}},
				// Explicit text-only server declaration overrides heuristic name containing "vision".
				{"id": "fake-vision-textonly", "architecture": map[string]any{"input_modalities": []string{"text"}}},
				// Explicit vision:false overrides heuristic.
				{"id": "fake-llava-disabled", "vision": false},
			},
		})
	}))
	defer srv.Close()

	models, err := FetchModels(context.Background(), DiscoverOptions{
		BaseURL: srv.URL + "/v1",
	})
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	byID := make(map[string]DiscoveredModel, len(models))
	for _, m := range models {
		byID[m.ID] = m
	}
	for _, id := range []string{
		"custom-alias-arch",
		"custom-alias-mod-arr",
		"custom-alias-mod-obj",
		"custom-alias-cap-arr",
		"custom-alias-cap-obj",
	} {
		if !byID[id].VisionCapable {
			t.Errorf("model %q: VisionCapable = false, want true", id)
		}
	}
	for _, id := range []string{"fake-vision-textonly", "fake-llava-disabled"} {
		if byID[id].VisionCapable {
			t.Errorf("model %q: VisionCapable = true, want false (server metadata must override heuristic)", id)
		}
	}

	// Grounding VisionOnly=true keeps all 5 server-advertised vision aliases and drops both text-only ones.
	visOnly, err := FetchModels(context.Background(), DiscoverOptions{
		BaseURL:    srv.URL + "/v1",
		VisionOnly: true,
	})
	if err != nil {
		t.Fatalf("FetchModels(VisionOnly): %v", err)
	}
	if len(visOnly) != 5 {
		t.Fatalf("VisionOnly returned %d models (%+v), want 5", len(visOnly), visOnly)
	}
}

func TestV0101FetchModelsLlamaCppPropsFallback(t *testing.T) {
	var sawPropsAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			// Single opaque alias with zero modality metadata in /v1/models.
			_, _ = w.Write([]byte(`{"data":[{"id":"default"}]}`))
		case "/props":
			sawPropsAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model_path":"/models/my-custom-vlm.gguf","modalities":{"vision":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	models, err := FetchModels(context.Background(), DiscoverOptions{
		BaseURL:     srv.URL + "/v1",
		APIKeyBytes: []byte("local-tok"),
		VisionOnly:  true,
	})
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "default" || !models[0].VisionCapable {
		t.Fatalf("expected llama.cpp /props fallback to detect vision=true for alias 'default', got %+v", models)
	}
	if sawPropsAuth != "Bearer local-tok" {
		t.Fatalf("expected /props to carry Authorization header, got %q", sawPropsAuth)
	}

	// Multi-model router mode matches normalized stem without .gguf / quantization suffix.
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"my-opaque-vlm"},{"id":"other-text-only"}]}`))
		case "/props":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model_path":"/models/my-opaque-vlm-Q4_K_M.gguf","modalities":{"vision":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()
	rModels, err := FetchModels(context.Background(), DiscoverOptions{
		BaseURL:    routerSrv.URL + "/v1",
		VisionOnly: true,
	})
	if err != nil {
		t.Fatalf("FetchModels(router): %v", err)
	}
	if len(rModels) != 1 || rModels[0].ID != "my-opaque-vlm" || !rModels[0].VisionCapable {
		t.Fatalf("expected normalized stem match for multi-model /props, got %+v", rModels)
	}
}
