package arena

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestV0101EscapedJSONAndEncodedQuoteRedaction(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantGone  []string
		wantKept  []string
		exactWant string
	}{
		{
			name:      "plain_json_preserves_structure",
			in:        `{"api_key":"sk-synth1234567890","ok":true}`,
			wantGone:  []string{"sk-synth1234567890"},
			exactWant: `{"api_key":"[REDACTED]","ok":true}`,
		},
		{
			name:      "escaped_json_api_key",
			in:        `{\"api_key\":\"sk-synth1234567890\",\"ok\":true}`,
			wantGone:  []string{"sk-synth1234567890"},
			exactWant: `{\"api_key\":\"[REDACTED]\",\"ok\":true}`,
		},
		{
			name:      "double_escaped_json_with_nested_escaped_quote",
			in:        `\\\"api_key\\\":\\\"pa\\\\\\\"ss\\\",\\\"ok\\\":true`,
			wantGone:  []string{`pa\\\\\\\"ss`, "pa\\", "ss\\\""},
			exactWant: `\\\"api_key\\\":\\\"[REDACTED]\\\",\\\"ok\\\":true`,
		},
		{
			name:      "escaped_json_authorization_bearer",
			in:        `{\"Authorization\":\"Bearer synth_tok_12345\",\"status\":\"ok\"}`,
			wantGone:  []string{"synth_tok_12345"},
			exactWant: `{\"Authorization\":\"[REDACTED]\",\"status\":\"ok\"}`,
		},
		{
			name:      "unicode_escaped_json_quotes",
			in:        `\u0022api_key\u0022:\u0022synth_val_123\u0022,\u0022ok\u0022:true`,
			wantGone:  []string{"synth_val_123"},
			exactWant: `\u0022api_key\u0022:\u0022[REDACTED]\u0022,\u0022ok\u0022:true`,
		},
		{
			name:      "url_encoded_quotes_key_value",
			in:        `api_key=%22synth_val_123%22&ok=1`,
			wantGone:  []string{"synth_val_123"},
			exactWant: `api_key=%22[REDACTED]%22&ok=1`,
		},
		{
			name:      "url_encoded_quotes_around_prefix_token",
			in:        `param=%22sk-synth9876543210%22&ok=1`,
			wantGone:  []string{"sk-synth9876543210"},
			exactWant: `param=%22[REDACTED]%22&ok=1`,
		},
		{
			name:      "well_known_prefixes_bounded_before_escaped_delimiters",
			in:        `a=sk-synth12345678\",b=AIzaSySynthetic1234567\u0022,c=ghp_SynthToken1234567%22,d=xoxb-123456789012\n,e=AKIASYNTH00000001234}`,
			wantGone:  []string{"sk-synth12345678", "AIzaSySynthetic1234567", "ghp_SynthToken1234567", "xoxb-123456789012", "AKIASYNTH00000001234"},
			exactWant: `a=[REDACTED]\",b=[REDACTED]\u0022,c=[REDACTED]%22,d=[REDACTED]\n,e=[REDACTED]}`,
		},
		{
			name:      "escaped_bearer_and_basic_stop_cleanly",
			in:        `Bearer synth_tok_1\"|Bearer synth_tok_2\nnext|Basic c3ludGg6cGFzcw==\r\n|Basic c3ludGg6cGFzcw==\tcol|Bearer synth_tok_3\u0022|Bearer synth_tok_4%22`,
			wantGone:  []string{"synth_tok_1", "synth_tok_2", "synth_tok_3", "synth_tok_4", "c3ludGg6cGFzcw=="},
			exactWant: `Bearer [REDACTED]\"|Bearer [REDACTED]\nnext|Basic [REDACTED]\r\n|Basic [REDACTED]\tcol|Bearer [REDACTED]\u0022|Bearer [REDACTED]%22`,
		},
		{
			name:      "authorization_header_stops_before_escaped_delimiters",
			in:        `Authorization: Bearer synth_tok_123\"|Authorization: Basic c3ludGg6cGFzcw==\nnext|Authorization: Bearer synth_tok_456\u0022|Authorization: Bearer synth_tok_789%22`,
			wantGone:  []string{"synth_tok_123", "synth_tok_456", "synth_tok_789", "c3ludGg6cGFzcw=="},
			exactWant: `Authorization: [REDACTED]\"|Authorization: [REDACTED]\nnext|Authorization: [REDACTED]\u0022|Authorization: [REDACTED]%22`,
		},
		{
			name:      "normal_words_preserved",
			in:        `basic auth mode; bearer of news; desk-1234567890; task-1234567890; mask-1234567890; author=alice; tokenizer=cl100k`,
			exactWant: `basic auth mode; bearer of news; desk-1234567890; task-1234567890; mask-1234567890; author=alice; tokenizer=cl100k`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSecrets(tc.in)
			for _, leak := range tc.wantGone {
				if strings.Contains(got, leak) {
					t.Fatalf("secret substring %q leaked in output: %q", leak, got)
				}
			}
			for _, keep := range tc.wantKept {
				if !strings.Contains(got, keep) {
					t.Fatalf("expected preserved substring %q in output: %q", keep, got)
				}
			}
			if tc.exactWant != "" && got != tc.exactWant {
				t.Fatalf("unexpected output:\n got: %s\nwant: %s", got, tc.exactWant)
			}
		})
	}
}

func TestV0101RedactSecretsPreservesValidJSON(t *testing.T) {
	raw := `{"api_key":"sk-synth1234567890","payload":"{\"x-api-key\":\"synth_xkey_9999\"}","ok":true}`
	got := RedactSecrets(raw)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("redacted JSON invalid: %v\njson=%s", err, got)
	}
	payload, ok := parsed["payload"].(string)
	if !ok {
		t.Fatalf("expected payload string, got %T", parsed["payload"])
	}
	var inner map[string]any
	if err := json.Unmarshal([]byte(payload), &inner); err != nil {
		t.Fatalf("redacted inner JSON invalid: %v\ninner=%s", err, payload)
	}
	if inner["x-api-key"] != "[REDACTED]" {
		t.Fatalf("unexpected inner x-api-key: %v", inner["x-api-key"])
	}
}
