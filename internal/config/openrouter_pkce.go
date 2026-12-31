package config

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// OpenRouterAuthURL is the official OpenRouter OAuth PKCE authorization endpoint.
	OpenRouterAuthURL = "https://openrouter.ai/auth"
	// OpenRouterKeyExchangeURL is the official OpenRouter OAuth PKCE key exchange endpoint.
	OpenRouterKeyExchangeURL = "https://openrouter.ai/api/v1/auth/keys"

	pkceVerifierRandomBytes  = 32
	pkceStateRandomBytes     = 24
	maxPKCECodeBytes         = 1024
	maxPKCEExchangeBodyBytes = 64 << 10
	maxOpenRouterAPIKeyBytes = 2048
	defaultPKCEHTTPTimeout   = 15 * time.Second
)

var (
	// ErrInvalidPKCECallbackURL reports a disallowed OAuth callback URL.
	ErrInvalidPKCECallbackURL = errors.New("config: invalid openrouter pkce callback url")
	// ErrInvalidPKCEState reports an OAuth state mismatch or missing state parameter.
	ErrInvalidPKCEState = errors.New("config: openrouter pkce state mismatch")
	// ErrInvalidPKCECode reports a missing, oversized, or malformed authorization code.
	ErrInvalidPKCECode = errors.New("config: invalid openrouter pkce authorization code")
	// ErrInvalidPKCEVerifier reports a malformed PKCE code verifier.
	ErrInvalidPKCEVerifier = errors.New("config: invalid openrouter pkce verifier")
	// ErrOpenRouterKeyExchangeFailed reports a sanitized key exchange failure without secret leakage.
	ErrOpenRouterKeyExchangeFailed = errors.New("config: openrouter pkce key exchange failed")
)

// PKCESession holds ephemeral RFC 7636 S256 parameters for an OpenRouter OAuth login flow.
// State and CodeVerifier must never be persisted to config.json or written to logs.
type PKCESession struct {
	State         string
	CodeVerifier  string
	CodeChallenge string
	CallbackURL   string
	AuthURL       string
}

// ZeroStringBytes overwrites b with zeros to limit ephemeral secret lifetime in memory.
func ZeroStringBytes(b []byte) {
	clear(b)
}

func validateOpenRouterCallbackURL(raw string) (string, error) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", ErrInvalidPKCECallbackURL
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", ErrInvalidPKCECallbackURL
	}
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrInvalidPKCECallbackURL
	}
	host := u.Hostname()
	if host == "" {
		return "", ErrInvalidPKCECallbackURL
	}
	switch u.Scheme {
	case "http":
		portStr := u.Port()
		if host != "127.0.0.1" || portStr == "" || u.Path != "/callback" || u.EscapedPath() != "/callback" {
			return "", ErrInvalidPKCECallbackURL
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return "", ErrInvalidPKCECallbackURL
		}
	case "https":
		// Remote HTTPS callback allowed without userinfo, query, or fragment.
	default:
		return "", ErrInvalidPKCECallbackURL
	}
	return u.String(), nil
}

// NewOpenRouterPKCESession creates a fresh RFC 7636 S256 OpenRouter authorization session.
// callbackURL may be empty (manual copy/paste flow), http://127.0.0.1:<port>/callback, or a
// clean https:// URL without userinfo, query parameters, or fragment.
func NewOpenRouterPKCESession(callbackURL string) (*PKCESession, error) {
	cb, err := validateOpenRouterCallbackURL(callbackURL)
	if err != nil {
		return nil, err
	}

	var verifierRand [pkceVerifierRandomBytes]byte
	if _, err := rand.Read(verifierRand[:]); err != nil {
		return nil, errors.New("config: generate openrouter pkce verifier entropy failed")
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierRand[:])
	ZeroStringBytes(verifierRand[:])

	verifierBytes := []byte(verifier)
	sum := sha256.Sum256(verifierBytes)
	ZeroStringBytes(verifierBytes)
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	ZeroStringBytes(sum[:])

	var stateRand [pkceStateRandomBytes]byte
	if _, err := rand.Read(stateRand[:]); err != nil {
		return nil, errors.New("config: generate openrouter pkce state entropy failed")
	}
	state := hex.EncodeToString(stateRand[:])
	ZeroStringBytes(stateRand[:])

	q := url.Values{}
	if cb != "" {
		q.Set("callback_url", cb)
	}
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)

	return &PKCESession{
		State:         state,
		CodeVerifier:  verifier,
		CodeChallenge: challenge,
		CallbackURL:   cb,
		AuthURL:       OpenRouterAuthURL + "?" + q.Encode(),
	}, nil
}

func isValidOpaqueToken(s string, minLen, maxLen int) bool {
	if len(s) < minLen || len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch <= 0x20 || ch >= 0x7f {
			return false
		}
	}
	return true
}

// VerifyPKCECallback verifies OAuth state using constant-time comparison and validates the
// authorization code without echoing sensitive values in errors.
func VerifyPKCECallback(expectedState, gotState, gotCode string) (string, error) {
	if expectedState == "" || gotState == "" {
		return "", ErrInvalidPKCEState
	}
	if subtle.ConstantTimeCompare([]byte(expectedState), []byte(gotState)) != 1 {
		return "", ErrInvalidPKCEState
	}
	code := strings.TrimSpace(gotCode)
	if !isValidOpaqueToken(code, 1, maxPKCECodeBytes) {
		return "", ErrInvalidPKCECode
	}
	return code, nil
}

// ExchangeOpenRouterPKCECode exchanges a verified authorization code and RFC 7636 verifier
// for an OpenRouter API key strictly against OpenRouterKeyExchangeURL with redirects disabled.
// Returned errors never include code, verifier, response body, or API key contents.
func ExchangeOpenRouterPKCECode(ctx context.Context, client *http.Client, code, verifier string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanCode := strings.TrimSpace(code)
	if !isValidOpaqueToken(cleanCode, 1, maxPKCECodeBytes) {
		return "", ErrInvalidPKCECode
	}
	cleanVerifier := strings.TrimSpace(verifier)
	if !isValidOpaqueToken(cleanVerifier, 43, 128) {
		return "", ErrInvalidPKCEVerifier
	}

	reqBody := struct {
		Code                string `json:"code"`
		CodeVerifier        string `json:"code_verifier"`
		CodeChallengeMethod string `json:"code_challenge_method"`
	}{
		Code:                cleanCode,
		CodeVerifier:        cleanVerifier,
		CodeChallengeMethod: "S256",
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	defer ZeroStringBytes(payload)

	var hc http.Client
	if client != nil {
		hc = *client
	} else {
		hc.Timeout = defaultPKCEHTTPTimeout
	}
	hc.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, OpenRouterKeyExchangeURL, bytes.NewReader(payload))
	if err != nil {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPKCEExchangeBodyBytes+1))
	defer ZeroStringBytes(body)
	if err != nil || len(body) > maxPKCEExchangeBodyBytes {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", ErrOpenRouterKeyExchangeFailed
	}

	var parsed struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	if !isValidOpaqueToken(parsed.Key, 1, maxOpenRouterAPIKeyBytes) {
		return "", ErrOpenRouterKeyExchangeFailed
	}
	return parsed.Key, nil
}
