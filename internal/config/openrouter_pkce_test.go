package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestOpenRouterPKCESessionValidationAndS256(t *testing.T) {
	sess, err := NewOpenRouterPKCESession("http://127.0.0.1:43123/callback")
	if err != nil {
		t.Fatalf("NewOpenRouterPKCESession(loopback): %v", err)
	}
	if len(sess.CodeVerifier) != 43 || len(sess.State) != 48 {
		t.Fatalf("unexpected verifier/state lengths: %d/%d", len(sess.CodeVerifier), len(sess.State))
	}
	sum := sha256.Sum256([]byte(sess.CodeVerifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if sess.CodeChallenge != wantChallenge {
		t.Fatalf("CodeChallenge mismatch: got %q want %q", sess.CodeChallenge, wantChallenge)
	}
	u, err := url.Parse(sess.AuthURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	if u.Scheme != "https" || u.Host != "openrouter.ai" || u.Path != "/auth" {
		t.Fatalf("unexpected AuthURL target: %s", sess.AuthURL)
	}
	q := u.Query()
	if q.Get("callback_url") != "http://127.0.0.1:43123/callback" ||
		q.Get("code_challenge") != wantChallenge ||
		q.Get("code_challenge_method") != "S256" ||
		q.Get("state") != sess.State {
		t.Fatalf("unexpected AuthURL query: %v", q)
	}

	// Empty callbackURL allowed for manual copy/paste mode; HTTPS callback allowed.
	manual, err := NewOpenRouterPKCESession("")
	if err != nil {
		t.Fatalf("manual PKCE session failed: %v", err)
	}
	if strings.Contains(manual.AuthURL, "callback_url=") {
		t.Fatalf("manual AuthURL should omit callback_url: %s", manual.AuthURL)
	}
	if _, err := NewOpenRouterPKCESession("https://dive.makeup/oauth/openrouter"); err != nil {
		t.Fatalf("https callback URL rejected: %v", err)
	}

	badCallbacks := []string{
		"http://example.com/callback",
		"http://localhost:8080/callback",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:0/callback",
		"http://127.0.0.1:99999/callback",
		"http://127.0.0.1:8080/other",
		"http://127.0.0.1:8080/callback/../evil",
		"http://127.0.0.1:8080/%63allback",
		"http://127.0.0.1:8080/callback?next=https://evil.test",
		"http://user@127.0.0.1:8080/callback",
		"https://dive.makeup/oauth/openrouter?foo=bar",
		"https://dive.makeup/oauth/openrouter#frag",
		"https://user:pass@dive.makeup/oauth/openrouter",
		"ftp://dive.makeup/callback",
		"https://dive.makeup/cb\n",
	}
	for _, cb := range badCallbacks {
		if _, err := NewOpenRouterPKCESession(cb); !errors.Is(err, ErrInvalidPKCECallbackURL) {
			t.Fatalf("callback %q got err=%v, want ErrInvalidPKCECallbackURL", cb, err)
		}
	}
}

func TestVerifyPKCECallback(t *testing.T) {
	code, err := VerifyPKCECallback("expected-state-123", "expected-state-123", "  auth-code-abc  ")
	if err != nil || code != "auth-code-abc" {
		t.Fatalf("valid callback got code=%q err=%v", code, err)
	}

	secretState := "CANARY_STATE_9988"
	if _, err := VerifyPKCECallback(secretState, "wrong-state", "auth-code"); !errors.Is(err, ErrInvalidPKCEState) || strings.Contains(err.Error(), secretState) {
		t.Fatalf("expected sanitized ErrInvalidPKCEState, got %v", err)
	}
	if _, err := VerifyPKCECallback("", "", "auth-code"); !errors.Is(err, ErrInvalidPKCEState) {
		t.Fatalf("expected ErrInvalidPKCEState for empty state, got %v", err)
	}

	badCodes := []string{
		"",
		"   ",
		"has space",
		"has\nnewline",
		strings.Repeat("x", maxPKCECodeBytes+1),
	}
	for _, bc := range badCodes {
		if _, err := VerifyPKCECallback("s", "s", bc); !errors.Is(err, ErrInvalidPKCECode) || (bc != "" && strings.Contains(err.Error(), bc)) {
			t.Fatalf("bad code len=%d got err=%v, want sanitized ErrInvalidPKCECode", len(bc), err)
		}
	}
}

func TestExchangeOpenRouterPKCECodeAndZeroing(t *testing.T) {
	sess, err := NewOpenRouterPKCESession("http://127.0.0.1:43124/callback")
	if err != nil {
		t.Fatalf("NewOpenRouterPKCESession: %v", err)
	}

	const (
		canaryCode = "CANARY_AUTH_CODE_777"
		canaryKey  = "sk-or-v1-CANARY_KEY_SECRET_123456"
	)
	origCheckRedirectCalled := false
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			origCheckRedirectCalled = true
			return nil
		},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.URL.String() != OpenRouterKeyExchangeURL {
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
			}
			var body map[string]string
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode request body: %v", err)
			}
			if body["code"] != canaryCode || body["code_verifier"] != sess.CodeVerifier || body["code_challenge_method"] != "S256" {
				t.Fatalf("unexpected exchange payload: %v", body)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"key":"` + canaryKey + `"}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	gotKey, err := ExchangeOpenRouterPKCECode(context.Background(), client, canaryCode, sess.CodeVerifier)
	if err != nil || gotKey != canaryKey {
		t.Fatalf("ExchangeOpenRouterPKCECode got key=%q err=%v", gotKey, err)
	}
	if origCheckRedirectCalled {
		t.Fatal("caller's CheckRedirect should not have been called")
	}

	// Redirect (302) must NOT be followed and must not mutate client.CheckRedirect.
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://evil.example/steal"}},
			Body:       io.NopCloser(strings.NewReader(`redirect secret`)),
		}, nil
	})
	if _, err := ExchangeOpenRouterPKCECode(context.Background(), client, canaryCode, sess.CodeVerifier); !errors.Is(err, ErrOpenRouterKeyExchangeFailed) {
		t.Fatalf("expected ErrOpenRouterKeyExchangeFailed on 302, got %v", err)
	}
	if client.CheckRedirect(nil, nil) != nil {
		t.Fatal("ExchangeOpenRouterPKCECode mutated caller's http.Client.CheckRedirect")
	}

	// Error status / malformed / oversized / whitespace key must never leak secrets.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http_401", http.StatusUnauthorized, `{"error":"` + canaryKey + `"}`},
		{"bad_json", http.StatusOK, `{not-json ` + canaryKey},
		{"empty_key", http.StatusOK, `{"key":""}`},
		{"whitespace_key", http.StatusOK, `{"key":"sk bad key"}`},
		{"oversized", http.StatusOK, strings.Repeat("a", maxPKCEExchangeBodyBytes+10)},
	} {
		client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: tc.status,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
				Header:     make(http.Header),
			}, nil
		})
		_, err := ExchangeOpenRouterPKCECode(context.Background(), client, canaryCode, sess.CodeVerifier)
		if !errors.Is(err, ErrOpenRouterKeyExchangeFailed) {
			t.Fatalf("%s: got %v want ErrOpenRouterKeyExchangeFailed", tc.name, err)
		}
		for _, leak := range []string{canaryCode, sess.CodeVerifier, canaryKey} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("%s: leaked sensitive value in error %q", tc.name, err.Error())
			}
		}
	}

	// Invalid verifier rejected before network call.
	client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("transport should not be called for invalid verifier")
		return nil, nil
	})
	if _, err := ExchangeOpenRouterPKCECode(context.Background(), client, canaryCode, "short"); !errors.Is(err, ErrInvalidPKCEVerifier) {
		t.Fatalf("expected ErrInvalidPKCEVerifier, got %v", err)
	}

	buf := []byte("sensitive-bytes")
	ZeroStringBytes(buf)
	if !bytes.Equal(buf, make([]byte, len("sensitive-bytes"))) {
		t.Fatalf("ZeroStringBytes did not zero buffer: %v", buf)
	}
}
