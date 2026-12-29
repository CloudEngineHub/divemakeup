package runtimehost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// CLIBridgeErrorKind classifies official CLI bridge failures into stable, non-secret categories.
type CLIBridgeErrorKind string

const (
	CLIBridgeErrorAuth              CLIBridgeErrorKind = "auth"
	CLIBridgeErrorQuotaRateLimit    CLIBridgeErrorKind = "quota_rate_limit"
	CLIBridgeErrorTimeout           CLIBridgeErrorKind = "timeout"
	CLIBridgeErrorVisionUnsupported CLIBridgeErrorKind = "vision_unsupported"
	CLIBridgeErrorProtocol          CLIBridgeErrorKind = "protocol"
	CLIBridgeErrorProcessExit       CLIBridgeErrorKind = "process_exit"
	CLIBridgeErrorUnavailable       CLIBridgeErrorKind = "unavailable"
)

const (
	maxBridgeErrorDetailRunes = 320
	maxBridgeVersionRunes     = 96
)

// CLIBridgeError is a typed, sanitized error returned by CLI bridge probes and turns.
// SanitizedDetail is always redacted over the full raw text before UTF-8 rune-safe truncation.
type CLIBridgeError struct {
	Kind            CLIBridgeErrorKind `json:"kind"`
	Provider        string             `json:"provider,omitempty"`
	Retryable       bool               `json:"retryable,omitempty"`
	StatusCode      int                `json:"status_code,omitempty"`
	SanitizedDetail string             `json:"sanitized_detail,omitempty"`
	cause           error
}

func (e *CLIBridgeError) Error() string {
	if e == nil {
		return ""
	}
	if e.SanitizedDetail != "" {
		return e.SanitizedDetail
	}
	if e.Provider != "" {
		return fmt.Sprintf("cli-bridge %s: %s error", e.Provider, e.Kind)
	}
	return fmt.Sprintf("cli-bridge: %s error", e.Kind)
}

func (e *CLIBridgeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// sanitizeBridgeRawText validates UTF-8, collapses control characters/whitespace FIRST (so a
// secret split by NUL/ESC/control bytes cannot evade regex matching), and THEN runs FULL-TEXT
// credential redaction before callers truncate (AGENTS.md §3.10).
func sanitizeBridgeRawText(raw string) string {
	valid := strings.ToValidUTF8(strings.TrimSpace(raw), "")
	if valid == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(valid))
	for _, r := range valid {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	normalized := strings.Join(strings.Fields(b.String()), " ")
	if normalized == "" {
		return ""
	}
	return strings.Join(strings.Fields(telemetry.RedactPatterns(normalized)), " ")
}

func truncateBridgeRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

func sanitizeAndTruncateBridgeText(raw string, maxRunes int) string {
	return truncateBridgeRunes(sanitizeBridgeRawText(raw), maxRunes)
}

func newCLIBridgeError(kind CLIBridgeErrorKind, provider string, statusCode int, retryable bool, detail string, cause error) *CLIBridgeError {
	return &CLIBridgeError{
		Kind:            kind,
		Provider:        strings.TrimSpace(provider),
		Retryable:       retryable,
		StatusCode:      statusCode,
		SanitizedDetail: sanitizeAndTruncateBridgeText(detail, maxBridgeErrorDetailRunes),
		cause:           cause,
	}
}

func isImageUnsupportedError(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	hasModality := false
	for _, kw := range []string{"image", "vision", "multimodal", "attachment", "mime"} {
		if strings.Contains(low, kw) {
			hasModality = true
			break
		}
	}
	if !hasModality {
		return false
	}
	for _, kw := range []string{
		"not support", "unsupported", "doesn't support", "does not support",
		"cannot accept", "cannot process", "not allowed", "unknown field",
		"unexpected field", "unrecognized", "invalid", "no vision",
		"text-only", "text only",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func classifyBridgeText(detail string) (kind CLIBridgeErrorKind, statusCode int, retryable bool, matched bool) {
	low := strings.ToLower(detail)
	switch {
	case strings.Contains(low, "rate limit"),
		strings.Contains(low, "rate_limit"),
		strings.Contains(low, "ratelimit"),
		strings.Contains(low, "quota"),
		strings.Contains(low, "too many requests"),
		strings.Contains(low, "usage limit"),
		strings.Contains(low, "insufficient_quota"),
		strings.Contains(low, "billing"),
		strings.Contains(low, "credit"),
		strings.Contains(low, "exhausted"),
		strings.Contains(low, "overloaded"),
		strings.Contains(low, "429"),
		strings.Contains(low, "529"):
		code := 0
		if strings.Contains(low, "429") {
			code = 429
		} else if strings.Contains(low, "529") {
			code = 529
		}
		return CLIBridgeErrorQuotaRateLimit, code, true, true
	case strings.Contains(low, "forbidden tool/permission"):
		return CLIBridgeErrorProtocol, 0, false, true
	case strings.Contains(low, "auth expired"),
		strings.Contains(low, "unauthorized"),
		strings.Contains(low, "unauthenticated"),
		strings.Contains(low, "not logged in"),
		strings.Contains(low, "login required"),
		strings.Contains(low, "sign in"),
		strings.Contains(low, "invalid api key"),
		strings.Contains(low, "authentication"),
		strings.Contains(low, "token expired"),
		strings.Contains(low, "session expired"),
		strings.Contains(low, "forbidden"),
		strings.Contains(low, "401"),
		strings.Contains(low, "403"):
		code := 0
		if strings.Contains(low, "401") {
			code = 401
		} else if strings.Contains(low, "403") {
			code = 403
		}
		return CLIBridgeErrorAuth, code, false, true
	case strings.Contains(low, "timed out"),
		strings.Contains(low, "timeout"),
		strings.Contains(low, "deadline exceeded"),
		strings.Contains(low, "context deadline"):
		return CLIBridgeErrorTimeout, 0, true, true
	case isImageUnsupportedError(low):
		return CLIBridgeErrorVisionUnsupported, 0, false, true
	case strings.Contains(low, "malformed"),
		strings.Contains(low, "invalid json"),
		strings.Contains(low, "json-rpc"),
		strings.Contains(low, "parse error"),
		strings.Contains(low, "truncated"),
		strings.Contains(low, "exceeded safety bound"):
		return CLIBridgeErrorProtocol, 0, false, true
	case strings.Contains(low, "exited with error"),
		strings.Contains(low, "exit status"),
		strings.Contains(low, "signal:"),
		strings.Contains(low, "broken pipe"),
		strings.Contains(low, "eof"):
		return CLIBridgeErrorProcessExit, 0, false, true
	case strings.Contains(low, "not found"),
		strings.Contains(low, "opt-in"),
		strings.Contains(low, "discontinued"),
		strings.Contains(low, "does not support mandatory"),
		strings.Contains(low, "lacks verifiable"),
		strings.Contains(low, "does not support --model"),
		strings.Contains(low, "disabled in store builds"),
		strings.Contains(low, "unsupported"),
		strings.Contains(low, "unavailable"),
		strings.Contains(low, "closed"):
		return CLIBridgeErrorUnavailable, 0, false, true
	default:
		return "", 0, false, false
	}
}

func classifyCLIBridgeError(provider string, err error) *CLIBridgeError {
	if err == nil {
		return nil
	}
	var existing *CLIBridgeError
	if errors.As(err, &existing) && existing != nil {
		prov := existing.Provider
		if prov == "" {
			prov = strings.TrimSpace(provider)
		}
		detail := existing.SanitizedDetail
		if detail == "" {
			detail = err.Error()
		}
		return &CLIBridgeError{
			Kind:            existing.Kind,
			Provider:        prov,
			Retryable:       existing.Retryable,
			StatusCode:      existing.StatusCode,
			SanitizedDetail: sanitizeAndTruncateBridgeText(detail, maxBridgeErrorDetailRunes),
			cause:           existing.cause,
		}
	}
	fullSanitized := sanitizeBridgeRawText(err.Error())
	// Sentinel checks first where semantics are unambiguous.
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return newCLIBridgeError(CLIBridgeErrorTimeout, provider, 0, true, fullSanitized, err)
	case errors.Is(err, context.Canceled):
		return newCLIBridgeError(CLIBridgeErrorProcessExit, provider, 0, false, fullSanitized, err)
	case errors.Is(err, ErrCLIBridgeUnsupportedOnStore):
		return newCLIBridgeError(CLIBridgeErrorUnavailable, provider, 0, false, fullSanitized, err)
	}
	if kind, ok := classifyBuildSpecificBridgeSentinel(err); ok {
		return newCLIBridgeError(kind, provider, 0, false, fullSanitized, err)
	}
	if kind, code, retryable, ok := classifyBridgeText(fullSanitized); ok {
		return newCLIBridgeError(kind, provider, code, retryable, fullSanitized, err)
	}
	return newCLIBridgeError(CLIBridgeErrorProcessExit, provider, 0, false, fullSanitized, err)
}

func classifyCLIBridgeMessage(provider, raw string) *CLIBridgeError {
	fullSanitized := sanitizeBridgeRawText(raw)
	if fullSanitized == "" {
		return nil
	}
	if kind, code, retryable, ok := classifyBridgeText(fullSanitized); ok {
		return newCLIBridgeError(kind, provider, code, retryable, fullSanitized, nil)
	}
	return newCLIBridgeError(CLIBridgeErrorProcessExit, provider, 0, false, fullSanitized, nil)
}

func formatCLIBridgeErrorWithStderr(provider, headline, rawStderr string, cause error) *CLIBridgeError {
	sanitizedHeadline := sanitizeBridgeRawText(headline)
	sanitizedStderr := sanitizeBridgeRawText(rawStderr)
	combined := sanitizedHeadline
	if sanitizedStderr != "" {
		if combined != "" {
			combined = combined + ": " + sanitizedStderr
		} else {
			combined = sanitizedStderr
		}
	}
	if kind, code, retryable, ok := classifyBridgeText(combined); ok {
		return newCLIBridgeError(kind, provider, code, retryable, combined, cause)
	}
	return newCLIBridgeError(CLIBridgeErrorProcessExit, provider, 0, false, combined, cause)
}

func applyBridgeErrorToStatus(st *ipc.CLIBridgeAgentStatus, err error) {
	if st == nil || err == nil {
		return
	}
	cbe := classifyCLIBridgeError(st.ID, err)
	st.ErrorKind = string(cbe.Kind)
	st.ErrorText = cbe.Error()
}

// CLIBridgeProbeResponse reports probe results for one official CLI bridge agent.
// Defined in runtimehost because internal/ipc exposes CLIBridgeRequest/CLIBridgeResponse only.
type CLIBridgeProbeResponse struct {
	SupportedOnBuild bool                     `json:"supported_on_build"`
	Agent            ipc.CLIBridgeAgentStatus `json:"agent"`
	ErrorKind        string                   `json:"error_kind,omitempty"`
	ErrorText        string                   `json:"error_text,omitempty"`
}

// CLIBridgeTurnRequest carries a single bounded read-only CLI bridge turn request.
type CLIBridgeTurnRequest struct {
	AgentID          string `json:"agent_id"`
	ModelID          string `json:"model_id,omitempty"`
	Prompt           string `json:"prompt"`
	ImagePNG         []byte `json:"image_png,omitempty"`
	ImageSHA256      string `json:"image_sha256,omitempty"`
	AllowTier2OptIn  bool   `json:"allow_tier2_opt_in,omitempty"`
	PrivacyCertified bool   `json:"privacy_certified,omitempty"`
	RequestTag       string `json:"request_tag,omitempty"`
}

// CLIBridgeTurnResponse returns sanitized results for one CLI bridge turn.
type CLIBridgeTurnResponse struct {
	SupportedOnBuild bool   `json:"supported_on_build"`
	ReplyText        string `json:"reply_text,omitempty"`
	ModelUsed        string `json:"model_used,omitempty"`
	RequestTag       string `json:"request_tag,omitempty"`
	ErrorKind        string `json:"error_kind,omitempty"`
	ErrorText        string `json:"error_text,omitempty"`
}
