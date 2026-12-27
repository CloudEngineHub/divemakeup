package config

import (
	"testing"
)

func TestV0101LlamaCppVisionFamiliesAndErrorClassifiers(t *testing.T) {
	visionModels := []string{
		"gemma-3-12b-it-Q4_K_M.gguf",
		"gemma3:12b",
		"Mistral-Small-3.1-24B-Instruct-2503-Q4_K_M",
		"Ministral-3-8B-Instruct",
		"SmolVLM2-2.2B-Instruct-Q8_0.gguf",
		"InternVL3-8B-Instruct",
		"moondream2-text-model-f16.gguf",
		"Molmo-7B-D-0924",
		"Phi-3.5-vision-instruct",
		"Phi-4-multimodal-instruct",
		"Llama-3.2-11B-Vision-Instruct",
		"Llama-3.2-90B-Vision-Instruct",
		"Llama-4-Scout-17B-16E-Instruct",
		"Ovis2-8B",
		"Aria-UI",
		"Janus-Pro-7B",
		"Kimi-VL-A3B-Instruct",
		"step-1v-8k",
		"QVQ-72B-Preview",
	}
	for _, m := range visionModels {
		caps := InferModelCapabilities(m, "")
		if !caps.Vision {
			t.Errorf("InferModelCapabilities(%q).Vision = false, want true", m)
		}
	}

	// Known text-only models (including narrow Gemma 3 1B / Mistral Small 3 2501 / Ministral 8B) remain non-vision.
	for _, m := range []string{"deepseek-v4-pro", "qwen3-coder-plus", "gemma-3-1b-it", "mistral-small-3-2501", "ministral-8b-instruct"} {
		if InferModelCapabilities(m, "").Vision {
			t.Errorf("InferModelCapabilities(%q).Vision = true, want false", m)
		}
	}

	// --mmproj classifier & HTTP status guard (never masks 401/403/404/429).
	mmprojCases := []struct {
		body string
		want bool
	}{
		{`{"error":{"message":"image input is not supported - hint: if this is unexpected, you may need to provide the mmproj"}}`, true},
		{`{"error":{"message":"Please provide the multimodal projector (--mmproj) file"}}`, true},
		{`{"error":{"message":"image input is not supported - hint: load projector"}}`, true},
		{`{"error":{"message":"invalid API key for alias my-mmproj-model"}}`, false},
		{`{"error":{"message":"image_url unsupported"}}`, false},
		{`{"error":{"message":"invalid think parameter for model qwen3-vision"}}`, false},
	}
	for _, tc := range mmprojCases {
		if got := IsLlamaCppMissingMMProjError([]byte(tc.body)); got != tc.want {
			t.Errorf("IsLlamaCppMissingMMProjError(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
	if IsLlamaCppMissingMMProjStatus(401) || IsLlamaCppMissingMMProjStatus(403) || IsLlamaCppMissingMMProjStatus(404) || IsLlamaCppMissingMMProjStatus(429) {
		t.Fatal("IsLlamaCppMissingMMProjStatus must not mask 401/403/404/429")
	}
	if !IsLlamaCppMissingMMProjStatus(400) || !IsLlamaCppMissingMMProjStatus(415) || !IsLlamaCppMissingMMProjStatus(422) || !IsLlamaCppMissingMMProjStatus(500) {
		t.Fatal("IsLlamaCppMissingMMProjStatus must accept 400/415/422/500")
	}

	// Explicit vision-unsupported classifier avoids false positives on model names or unrelated "image" errors.
	visCases := []struct {
		body string
		want bool
	}{
		{`{"error":{"message":"image_url unsupported"}}`, true},
		{`{"error":{"message":"input_image modality unsupported"}}`, true},
		{`{"error":{"message":"vision image unsupported"}}`, true},
		{`{"error":{"message":"image_url modality not supported"}}`, true},
		{`{"error":{"message":"Model does not support vision inputs"}}`, true},
		{`{"error":{"message":"Models served by server do not support vision"}}`, true},
		{`{"error":{"message":"At most 0 image(s) may be provided in one prompt."}}`, true},
		{`{"error":{"message":"multimodal input is not supported"}}`, true},
		{`{"error":{"message":"Model does not support images"}}`, true},
		{`{"error":{"message":"image input is not supported"}}`, true},
		{`{"error":{"message":"unsupported media_type"}}`, true},
		{`{"error":{"message":"unknown parameter think for model qwen3-vision"}}`, false},
		{`{"error":{"message":"image dimension exceeds 4096"}}`, false},
		{`{"error":{"message":"temperature is unsupported"}}`, false},
	}
	for _, tc := range visCases {
		if got := IsExplicitVisionUnsupportedError([]byte(tc.body)); got != tc.want {
			t.Errorf("IsExplicitVisionUnsupportedError(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
