//go:build !mas && !msstore

package runtimehost

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestCLIBridgeSanitizeBeforeTruncateAndUTF8(t *testing.T) {
	// Place a long Bearer token and a long sk-... key straddling the 320-rune truncation cut point
	// AND also straddling byte 512 (beyond telemetry.RedactString's internal cap).
	bearerSecret := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9." + strings.Repeat("AbCdEfGh1234", 40)
	skSecret := "sk-proj-" + strings.Repeat("9xYzAbCdEf", 35)
	prefix := strings.Repeat("x", 290)

	cases := []struct {
		name           string
		raw            string
		secret         string
		frag           string
		expectRedacted bool
	}{
		{
			name:           "bearer_straddles_320_and_512",
			raw:            prefix + " Bearer " + bearerSecret + " tail",
			secret:         bearerSecret,
			frag:           bearerSecret[:16],
			expectRedacted: true,
		},
		{
			name:           "sk_key_straddles_320",
			raw:            prefix + " invalid key " + skSecret + " denied",
			secret:         skSecret,
			frag:           skSecret[:16],
			expectRedacted: true,
		},
		{
			name:           "sk_key_truncated_mid_marker_still_safe",
			raw:            strings.Repeat("x", 300) + " invalid key " + skSecret + " denied",
			secret:         skSecret,
			frag:           skSecret[:16],
			expectRedacted: false,
		},
		{
			name:           "sk_key_beyond_512_bytes",
			raw:            strings.Repeat("y", 500) + " api_key=" + skSecret + " end",
			secret:         skSecret,
			frag:           skSecret[:16],
			expectRedacted: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := sanitizeAndTruncateBridgeText(tc.raw, maxBridgeErrorDetailRunes)
			if !utf8.ValidString(out) {
				t.Fatalf("output is not valid UTF-8: %q", out)
			}
			if len([]rune(out)) > maxBridgeErrorDetailRunes {
				t.Fatalf("output exceeded %d runes: got %d", maxBridgeErrorDetailRunes, len([]rune(out)))
			}
			if strings.Contains(out, tc.secret) || strings.Contains(out, tc.frag) {
				t.Fatalf("secret leaked in sanitized output: %q", out)
			}
			if tc.expectRedacted && !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("expected [REDACTED] marker in output, got %q", out)
			}
			// Even full-text helper must redact secrets beyond 512 bytes cleanly.
			full := sanitizeBridgeRawText(tc.raw)
			if strings.Contains(full, tc.secret) || strings.Contains(full, tc.frag) {
				t.Fatalf("secret leaked in full sanitized text: %q", full)
			}
			if !strings.Contains(full, "[REDACTED]") {
				t.Fatalf("expected [REDACTED] in full sanitized text, got %q", full)
			}
		})
	}

	// Verify multi-byte UTF-8 runes (CJK + emoji) are never split.
	cjk := strings.Repeat("中文测🚀", 120)
	trunc := sanitizeAndTruncateBridgeText(cjk, maxBridgeErrorDetailRunes)
	if !utf8.ValidString(trunc) {
		t.Fatalf("CJK/emoji truncation produced invalid UTF-8: %q", trunc)
	}
	if len([]rune(trunc)) > maxBridgeErrorDetailRunes {
		t.Fatalf("CJK/emoji truncation exceeded max runes: got %d", len([]rune(trunc)))
	}
}

func TestCLIBridgeErrorClassificationKinds(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want CLIBridgeErrorKind
	}{
		{"auth_401", errors.New("HTTP 401 unauthorized: auth expired"), CLIBridgeErrorAuth},
		{"quota_429", errors.New("429 too many requests: rate limit exceeded"), CLIBridgeErrorQuotaRateLimit},
		{"timeout_deadline", context.DeadlineExceeded, CLIBridgeErrorTimeout},
		{"vision_unsupported", ErrCLIVisionUnsupported, CLIBridgeErrorVisionUnsupported},
		{"protocol_truncated", ErrCLITruncatedTurn, CLIBridgeErrorProtocol},
		{"protocol_perm", ErrCLIPermissionViolation, CLIBridgeErrorProtocol},
		{"protocol_perm_text", errors.New("agent attempted forbidden tool/permission escalation"), CLIBridgeErrorProtocol},
		{"process_exit", errors.New("cli-bridge claude exited with error: exit status 2"), CLIBridgeErrorProcessExit},
		{"unavailable_not_found", ErrCLIBinaryNotFound, CLIBridgeErrorUnavailable},
		{"unavailable_tier2", ErrCLITier2NotOptedIn, CLIBridgeErrorUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cbe := classifyCLIBridgeError("codex", tc.err)
			if cbe == nil {
				t.Fatal("expected non-nil CLIBridgeError")
			}
			if cbe.Kind != tc.want {
				t.Fatalf("got kind=%q want=%q (detail=%q)", cbe.Kind, tc.want, cbe.SanitizedDetail)
			}
			if !errors.Is(cbe, tc.err) {
				t.Fatalf("expected Unwrap to preserve errors.Is for %v", tc.err)
			}
		})
	}
}

func buildBridgeErrorMockCLI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	code := `package main
import (
	"bufio"
	"fmt"
	"os"
	"strings"
)
func main() {
	args := strings.Join(os.Args[1:], " ")
	if strings.Contains(args, "--help") {
		fmt.Println("Usage: pi --mode rpc --no-tools --no-extensions --no-mcp --no-session --model <m>")
		return
	}
	if strings.Contains(args, "--version") {
		fmt.Println("pi 1.0.0 Authorization: Bearer " + strings.Repeat("Z", 120))
		return
	}
	// Consume the prompt JSON line before printing and exiting so fast parent stdin writes never hit broken pipe.
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	mode := filepathBase(os.Args[0])
	switch {
	case strings.Contains(mode, "pi-auth-leak"):
		bearer := "eyJhbGciOiJIUzI1NiJ9." + strings.Repeat("SECRETBEARER", 35)
		sk := "sk-live-" + strings.Repeat("SECRETSK", 30)
		fmt.Fprintf(os.Stderr, "%s Authorization: Bearer %s key=%s\n", strings.Repeat("e", 295), bearer, sk)
		fmt.Println(` + "`" + `{"type":"agent_end","success":false,"error":"HTTP 401 unauthorized: Bearer ` + "`" + ` + bearer + ` + "`" + `"}` + "`" + `)
	case strings.Contains(mode, "pi-quota-err"):
		fmt.Println(` + "`" + `{"type":"agent_end","success":false,"error":"429 rate limit exceeded, quota exhausted"}` + "`" + `)
	case strings.Contains(mode, "pi-eof-stderr"):
		sk := "sk-ant-" + strings.Repeat("EOFKEY", 45)
		fmt.Fprintf(os.Stderr, "%s invalid api key %s\n", strings.Repeat("s", 295), sk)
		// Exit without agent_end -> ErrCLITruncatedTurn + sanitized stderr.
	default:
		fmt.Println(` + "`" + `{"type":"agent_end","success":true,"status":"completed"}` + "`" + `)
	}
}
func filepathBase(p string) string {
	idx := strings.LastIndexAny(p, "/\\")
	if idx < 0 {
		return p
	}
	return p[idx+1:]
}
`
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	out := filepath.Join(dir, "mock"+ext)
	cmd := exec.Command("go", "build", "-o", out, src)
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mock failed: %v\n%s", err, string(raw))
	}
	return out
}

func TestBridgeManagerHandleTypedErrorKindAndRedaction(t *testing.T) {
	base := buildBridgeErrorMockCLI(t)
	dir := t.TempDir()

	authBin := makeModeBinary(t, base, dir, "pi-auth-leak")
	quotaBin := makeModeBinary(t, base, dir, "pi-quota-err")
	eofBin := makeModeBinary(t, base, dir, "pi-eof-stderr")

	// 1. Version probe must redact Bearer token before rune-safe 96-rune truncation.
	st := (&PiRPCBridge{BinaryPath: authBin, Timeout: 5 * time.Second}).Probe(context.Background())
	if strings.Contains(st.Version, "ZZZZZZ") || !utf8.ValidString(st.Version) || len([]rune(st.Version)) > maxBridgeVersionRunes {
		t.Fatalf("probeCLIVersion leaked secret or broke UTF-8: %q", st.Version)
	}

	// 2. Auth error with long Bearer + sk-... straddling truncation boundary through BridgeManager.Handle.
	mgr := NewBridgeManager()
	mgr.BinaryOverrides = map[string]string{"pi": authBin}
	resp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		Prompt:  "hello",
	})
	if resp.ErrorKind != string(CLIBridgeErrorAuth) {
		t.Fatalf("expected ErrorKind=%q, got %q (text=%q)", CLIBridgeErrorAuth, resp.ErrorKind, resp.ErrorText)
	}
	if !strings.Contains(resp.ErrorText, "[REDACTED]") ||
		strings.Contains(resp.ErrorText, "SECRETBEARER") ||
		strings.Contains(resp.ErrorText, "SECRETSK") ||
		!utf8.ValidString(resp.ErrorText) {
		t.Fatalf("auth error text leaked secret or invalid UTF-8: %q", resp.ErrorText)
	}

	// 3. Quota/rate limit through ExecuteTurn returns typed *CLIBridgeError.
	mgr.BinaryOverrides = map[string]string{"pi": quotaBin}
	turnResp, err := mgr.ExecuteTurn(context.Background(), CLIBridgeTurnRequest{
		AgentID: "pi",
		Prompt:  "hello",
	})
	if turnResp.ErrorKind != string(CLIBridgeErrorQuotaRateLimit) {
		t.Fatalf("expected ErrorKind=%q, got %+v", CLIBridgeErrorQuotaRateLimit, turnResp)
	}
	var cbe *CLIBridgeError
	if !errors.As(err, &cbe) || cbe.Kind != CLIBridgeErrorQuotaRateLimit || !cbe.Retryable {
		t.Fatalf("expected retryable *CLIBridgeError(quota_rate_limit), got %#v", err)
	}

	// 4. Truncated EOF with secret in stderr preserves ErrCLITruncatedTurn and redacts stderr.
	_, eofErr := (&PiRPCBridge{BinaryPath: eofBin, Timeout: 5 * time.Second}).Turn(context.Background(), "", "hello")
	if !errors.Is(eofErr, ErrCLITruncatedTurn) {
		t.Fatalf("expected ErrCLITruncatedTurn preserved via Unwrap, got %v", eofErr)
	}
	if strings.Contains(eofErr.Error(), "EOFKEY") || !utf8.ValidString(eofErr.Error()) {
		t.Fatalf("EOF error leaked stderr secret or invalid UTF-8: %q", eofErr.Error())
	}

	// 5. Probe failure through BridgeManager.Handle propagates ErrorKind on both agent and response.
	mgr.BinaryOverrides = map[string]string{"pi": filepath.Join(dir, "does-not-exist")}
	probeResp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{
		Action:  "probe",
		AgentID: "pi",
	})
	if probeResp.ErrorKind != string(CLIBridgeErrorUnavailable) ||
		len(probeResp.Agents) != 1 ||
		probeResp.Agents[0].ErrorKind != string(CLIBridgeErrorUnavailable) {
		t.Fatalf("expected unavailable ErrorKind on probe response & agent, got %+v", probeResp)
	}
}

func TestSanitizeBridgeRawTextStripsControlCharsBeforeRedaction(t *testing.T) {
	splitKey := "sk-\x00ABCDEFGH1234567890"
	splitBearer := "Authorization: Bearer \x01eyJhbGciOiJIUzI1NiJ9.payload.sig"
	splitEsc := "key=sk-\x1bXYZ123456789012345"

	gotKey := sanitizeBridgeRawText(splitKey)
	if strings.Contains(gotKey, "ABCDEFGH1234567890") {
		t.Fatalf("control-char split sk- key bypassed redaction: %q", gotKey)
	}
	gotBearer := sanitizeBridgeRawText(splitBearer)
	if strings.Contains(gotBearer, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("control-char split Bearer token bypassed redaction: %q", gotBearer)
	}
	gotEsc := sanitizeBridgeRawText(splitEsc)
	if strings.Contains(gotEsc, "XYZ123456789012345") {
		t.Fatalf("ESC split sk- key bypassed redaction: %q", gotEsc)
	}
}
