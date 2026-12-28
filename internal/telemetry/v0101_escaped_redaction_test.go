package telemetry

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
			wantKept:  []string{`"api_key":"[REDACTED]"`, `"ok":true`},
			exactWant: `{"api_key":"[REDACTED]","ok":true}`,
		},
		{
			name:      "escaped_json_api_key",
			in:        `{\"api_key\":\"sk-synth1234567890\",\"ok\":true}`,
			wantGone:  []string{"sk-synth1234567890"},
			wantKept:  []string{`\"api_key\":\"[REDACTED]\"`, `\"ok\":true`},
			exactWant: `{\"api_key\":\"[REDACTED]\",\"ok\":true}`,
		},
		{
			name:      "double_escaped_json_with_nested_escaped_quote",
			in:        `\\\"api_key\\\":\\\"pa\\\\\\\"ss\\\",\\\"ok\\\":true`,
			wantGone:  []string{`pa\\\\\\\"ss`, "pa\\", "ss\\\""},
			wantKept:  []string{`\\\"api_key\\\":\\\"[REDACTED]\\\"`, `\\\"ok\\\":true`},
			exactWant: `\\\"api_key\\\":\\\"[REDACTED]\\\",\\\"ok\\\":true`,
		},
		{
			name:      "escaped_json_authorization_bearer",
			in:        `{\"Authorization\":\"Bearer synth_tok_12345\",\"status\":\"ok\"}`,
			wantGone:  []string{"synth_tok_12345", "Bearer synth_tok_12345"},
			wantKept:  []string{`\"Authorization\":\"[REDACTED]\"`, `\"status\":\"ok\"`},
			exactWant: `{\"Authorization\":\"[REDACTED]\",\"status\":\"ok\"}`,
		},
		{
			name:      "escaped_json_nested_inside_outer_json_string",
			in:        `{"msg":"upstream={\"api_key\":\"sk-nested123456789\"}","safe":"yes"}`,
			wantGone:  []string{"sk-nested123456789"},
			wantKept:  []string{`\"api_key\":\"[REDACTED]\"`, `"safe":"yes"`},
			exactWant: `{"msg":"upstream={\"api_key\":\"[REDACTED]\"}","safe":"yes"}`,
		},
		{
			name:      "unicode_escaped_json_quotes",
			in:        `\u0022api_key\u0022:\u0022synth_val_123\u0022,\u0022ok\u0022:true`,
			wantGone:  []string{"synth_val_123"},
			wantKept:  []string{`\u0022api_key\u0022:\u0022[REDACTED]\u0022`, `\u0022ok\u0022:true`},
			exactWant: `\u0022api_key\u0022:\u0022[REDACTED]\u0022,\u0022ok\u0022:true`,
		},
		{
			name:      "url_encoded_quotes_key_value",
			in:        `api_key=%22synth_val_123%22&ok=1`,
			wantGone:  []string{"synth_val_123"},
			wantKept:  []string{`api_key=%22[REDACTED]%22`, `&ok=1`},
			exactWant: `api_key=%22[REDACTED]%22&ok=1`,
		},
		{
			name:      "url_encoded_quotes_around_prefix_token",
			in:        `param=%22sk-synth9876543210%22&ok=1`,
			wantGone:  []string{"sk-synth9876543210"},
			wantKept:  []string{`%22[REDACTED]%22`, `&ok=1`},
			exactWant: `param=%22[REDACTED]%22&ok=1`,
		},
		{
			name:      "unicode_escaped_quotes_around_prefix_token",
			in:        `\u0022sk-synth9876543210\u0022`,
			wantGone:  []string{"sk-synth9876543210"},
			exactWant: `\u0022[REDACTED]\u0022`,
		},
		{
			name:      "well_known_prefixes_bounded_before_escaped_delimiters",
			in:        `a=sk-synth12345678\",b=AIzaSySynthetic1234567\u0022,c=ghp_SynthToken1234567%22,d=xoxb-123456789012\n,e=AKIASYNTH00000001234}`,
			wantGone:  []string{"sk-synth12345678", "AIzaSySynthetic1234567", "ghp_SynthToken1234567", "xoxb-123456789012", "AKIASYNTH00000001234"},
			wantKept:  []string{`a=[REDACTED]\"`, `b=[REDACTED]\u0022`, `c=[REDACTED]%22`, `d=[REDACTED]\n`, `e=[REDACTED]}`},
			exactWant: `a=[REDACTED]\",b=[REDACTED]\u0022,c=[REDACTED]%22,d=[REDACTED]\n,e=[REDACTED]}`,
		},
		{
			name:      "github_token_variants_and_slack_variants",
			in:        `gho_SynthToken1234567,ghu_SynthToken1234567,ghs_SynthToken1234567,ghr_SynthToken1234567,xoxp-123456789012`,
			wantGone:  []string{"gho_", "ghu_", "ghs_", "ghr_", "xoxp-"},
			exactWant: `[REDACTED],[REDACTED],[REDACTED],[REDACTED],[REDACTED]`,
		},
		{
			name:      "escaped_bearer_and_basic_stop_cleanly",
			in:        `Bearer synth_tok_1\"|Bearer synth_tok_2\nnext|Basic c3ludGg6cGFzcw==\r\n|Basic c3ludGg6cGFzcw==\tcol|Bearer synth_tok_3\u0022|Bearer synth_tok_4%22`,
			wantGone:  []string{"synth_tok_1", "synth_tok_2", "synth_tok_3", "synth_tok_4", "c3ludGg6cGFzcw=="},
			wantKept:  []string{`[REDACTED]\"`, `[REDACTED]\nnext`, `[REDACTED]\r\n`, `[REDACTED]\tcol`, `[REDACTED]\u0022`, `[REDACTED]%22`},
			exactWant: `[REDACTED]\"|[REDACTED]\nnext|[REDACTED]\r\n|[REDACTED]\tcol|[REDACTED]\u0022|[REDACTED]%22`,
		},
		{
			name:      "escaped_newline_before_token_and_bearer",
			in:        `line1\nsk-synth123456789\nline2\tBearer synth_tok_999`,
			wantGone:  []string{"sk-synth123456789", "synth_tok_999"},
			wantKept:  []string{`line1\n[REDACTED]\nline2\t[REDACTED]`},
			exactWant: `line1\n[REDACTED]\nline2\t[REDACTED]`,
		},
		{
			name:      "cookie_stops_before_escaped_newline",
			in:        `Cookie: sid=synth_cookie\nX-Safe: ok`,
			wantGone:  []string{"synth_cookie"},
			wantKept:  []string{`\nX-Safe: ok`},
			exactWant: `[REDACTED]\nX-Safe: ok`,
		},
		{
			name:      "normal_words_and_non_secret_keys_preserved",
			in:        `{"author":"alice","tokenizer":"cl100k","max_tokens":1024,"desk-1234567890":"ok","task-1234567890":true,"mask-1234567890":1}`,
			exactWant: `{"author":"alice","tokenizer":"cl100k","max_tokens":1024,"desk-1234567890":"ok","task-1234567890":true,"mask-1234567890":1}`,
		},
		{
			name:      "unclosed_escaped_secret_fails_closed",
			in:        `{\"api_key\":\"sk-synthunclosed12345`,
			wantGone:  []string{"sk-synthunclosed12345"},
			exactWant: `{\"api_key\":\"[REDACTED]`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactPatterns(tc.in)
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

func TestV0101RedactPatternsPreservesValidJSONAndDoesNotTruncate(t *testing.T) {
	prefix := strings.Repeat("safe_word ", 80)
	raw := prefix + `{"api_key":"sk-synth1234567890","nested":"{\"Authorization\":\"Bearer synth_nested_tok\"}","count":3}`
	got := RedactPatterns(raw)
	if len(got) <= maxEventBytes {
		t.Fatalf("RedactPatterns must remain non-truncating, got len=%d", len(got))
	}
	if strings.Contains(got, "sk-synth1234567890") || strings.Contains(got, "synth_nested_tok") {
		t.Fatalf("secret leaked in long payload")
	}
	jsonPart := got[len(prefix):]
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonPart), &parsed); err != nil {
		t.Fatalf("redacted JSON is no longer valid: %v\njson=%s", err, jsonPart)
	}
	nested, ok := parsed["nested"].(string)
	if !ok {
		t.Fatalf("expected nested string field, got %T", parsed["nested"])
	}
	var inner map[string]any
	if err := json.Unmarshal([]byte(nested), &inner); err != nil {
		t.Fatalf("redacted nested JSON is no longer valid: %v\nnested=%s", err, nested)
	}
	if inner["Authorization"] != "[REDACTED]" {
		t.Fatalf("unexpected nested Authorization value: %v", inner["Authorization"])
	}
}
