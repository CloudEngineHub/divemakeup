package config

import (
	"strings"
	"testing"
)

func TestV0101LlamaCppActionGBNFSchemaKeys(t *testing.T) {
	if !strings.HasPrefix(LlamaCppActionGBNF, "root ::=") {
		t.Fatalf("LlamaCppActionGBNF must start with root ::= rule")
	}
	requiredTokens := []string{
		`\"done\"`,
		`\"summary\"`,
		`\"thought\"`,
		`\"working_memory\"`,
		`\"recall_step\"`,
		`\"clarify_question\"`,
		`\"inspect_roi\"`,
		`\"action\"`,
		`\"actions\"`,
		`\"kind\"`,
		`\"element_id\"`,
		`\"x\"`,
		`\"y\"`,
		`\"end_x\"`,
		`\"end_y\"`,
		`\"waypoints\"`,
		`\"delta_x\"`,
		`\"delta_y\"`,
		`\"wait_ms\"`,
		`\"wait_until_ms\"`,
		`\"lead_ms\"`,
		`\"hold\"`,
		`\"text\"`,
		`\"app\"`,
		`\"keys\"`,
		`\"mouse_button\"`,
		`\"target_window_id\"`,
		`\"click\"`,
		`\"double_click\"`,
		`\"right_click\"`,
		`\"drag\"`,
		`\"scroll\"`,
		`\"open_url\"`,
		`\"open_app\"`,
		`\"wait\"`,
		"nonneg-int ::=",
		"number ::=",
		"string ::=",
		"ws ::=",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(LlamaCppActionGBNF, tok) {
			t.Errorf("LlamaCppActionGBNF missing token %s", tok)
		}
	}
}

func TestV0101ShouldAttachLlamaCppGBNF(t *testing.T) {
	embeddedEnabled := LocalLLMConfig{
		Enabled:     true,
		RuntimeMode: LocalRuntimeEmbedded,
		Port:        18492,
	}
	ollamaEnabled := LocalLLMConfig{
		Enabled:     true,
		RuntimeMode: LocalRuntimeOllama,
	}
	customOllamaOn8080 := LocalLLMConfig{
		Enabled:       true,
		RuntimeMode:   LocalRuntimeOllama,
		OllamaBaseURL: "http://127.0.0.1:8080/v1",
	}

	cases := []struct {
		name     string
		cfg      LocalLLMConfig
		endpoint string
		want     bool
	}{
		{
			name:     "embedded_enabled_matches_configured_port",
			cfg:      embeddedEnabled,
			endpoint: "http://127.0.0.1:18492/v1/chat/completions",
			want:     true,
		},
		{
			name:     "embedded_enabled_custom_port",
			cfg:      LocalLLMConfig{Enabled: true, RuntimeMode: LocalRuntimeEmbedded, Port: 19001},
			endpoint: "http://localhost:19001/v1/chat/completions",
			want:     true,
		},
		{
			name:     "embedded_disabled_does_not_attach_18492",
			cfg:      LocalLLMConfig{Enabled: false, RuntimeMode: LocalRuntimeEmbedded, Port: 18492},
			endpoint: "http://127.0.0.1:18492/v1/chat/completions",
			want:     false,
		},
		{
			name:     "loopback_8080_default_llamacpp",
			cfg:      LocalLLMConfig{},
			endpoint: "http://127.0.0.1:8080/v1/chat/completions",
			want:     true,
		},
		{
			name:     "loopback_8081_ipv6_default_llamacpp",
			cfg:      LocalLLMConfig{},
			endpoint: "http://[::1]:8081/v1/chat/completions",
			want:     true,
		},
		{
			name:     "ollama_11434_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "http://127.0.0.1:11434/v1/chat/completions",
			want:     false,
		},
		{
			name:     "ollama_mode_even_on_18492_rejected",
			cfg:      ollamaEnabled,
			endpoint: "http://127.0.0.1:18492/v1/chat/completions",
			want:     false,
		},
		{
			name:     "ollama_custom_8080_rejected",
			cfg:      customOllamaOn8080,
			endpoint: "http://127.0.0.1:8080/v1/chat/completions",
			want:     false,
		},
		{
			name:     "lmstudio_1234_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "http://127.0.0.1:1234/v1/chat/completions",
			want:     false,
		},
		{
			name:     "lemonade_13305_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "http://127.0.0.1:13305/v1/chat/completions",
			want:     false,
		},
		{
			name:     "omlx_8000_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "http://127.0.0.1:8000/v1/chat/completions",
			want:     false,
		},
		{
			name:     "cloud_openai_rejected",
			cfg:      embeddedEnabled,
			endpoint: "https://api.openai.com/v1/chat/completions",
			want:     false,
		},
		{
			name:     "lan_8080_rejected",
			cfg:      embeddedEnabled,
			endpoint: "http://192.168.1.50:8080/v1/chat/completions",
			want:     false,
		},
		{
			name:     "opencode_loopback_proxy_rejected",
			cfg:      embeddedEnabled,
			endpoint: "http://127.0.0.1:8080/zen/go/v1/chat/completions",
			want:     false,
		},
		{
			name:     "https_loopback_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "https://127.0.0.1:8080/v1/chat/completions",
			want:     false,
		},
		{
			name:     "userinfo_loopback_rejected",
			cfg:      LocalLLMConfig{},
			endpoint: "http://user:pass@127.0.0.1:8080/v1/chat/completions",
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldAttachLlamaCppGBNF(tc.cfg, tc.endpoint); got != tc.want {
				t.Fatalf("ShouldAttachLlamaCppGBNF(%+v, %q) = %v, want %v", tc.cfg, tc.endpoint, got, tc.want)
			}
		})
	}
}
