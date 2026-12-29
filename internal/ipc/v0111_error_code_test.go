package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestResponseMACHMACProtectsErrorCodeAndRetryAfterMs(t *testing.T) {
	auth := NewAuthenticator(30 * time.Second)
	peer := PeerIdentity{PID: 1001, BinaryPath: "/usr/local/bin/dive-mcp"}
	secret, err := auth.RegisterPrincipal("mcp-hmac", domain.RoleMCP, peer)
	if err != nil {
		t.Fatalf("RegisterPrincipal: %v", err)
	}

	const (
		principalID  = "mcp-hmac"
		reqID        = "r-abc-1"
		reqNonceHex  = "00112233445566778899aabbccddeeff"
		msgType      = MsgActionProposal
		errMsg       = "broker: human quiet period active"
		errCode      = domain.ErrCodeTakeoverQuietPeriod
		retryAfterMs = int64(1450)
	)

	sig, err := auth.SignResponse(principalID, reqID, reqNonceHex, msgType, false, errMsg, errCode, retryAfterMs, nil)
	if err != nil {
		t.Fatalf("SignResponse: %v", err)
	}

	// Exact values verify cleanly.
	if err := VerifyResponseMAC(secret, principalID, reqID, reqNonceHex, msgType, false, errMsg, errCode, retryAfterMs, nil, sig); err != nil {
		t.Fatalf("VerifyResponseMAC rejected authentic response: %v", err)
	}

	// Tampering with ErrorCode MUST fail verification.
	if err := VerifyResponseMAC(secret, principalID, reqID, reqNonceHex, msgType, false, errMsg, domain.ErrCodeWriteLeaseBusy, retryAfterMs, nil, sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature after ErrorCode tamper, got %v", err)
	}
	if err := VerifyResponseMAC(secret, principalID, reqID, reqNonceHex, msgType, false, errMsg, "", retryAfterMs, nil, sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature after stripping ErrorCode, got %v", err)
	}

	// Tampering with RetryAfterMs MUST fail verification.
	if err := VerifyResponseMAC(secret, principalID, reqID, reqNonceHex, msgType, false, errMsg, errCode, retryAfterMs+1, nil, sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature after RetryAfterMs tamper, got %v", err)
	}
	if err := VerifyResponseMAC(secret, principalID, reqID, reqNonceHex, msgType, false, errMsg, errCode, 0, nil, sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature after zeroing RetryAfterMs, got %v", err)
	}
}

func TestRemoteErrorRoundTripAndTamperRejection(t *testing.T) {
	dir := shortTestDir(t)
	sockPath := filepath.Join(dir, "err.sock")

	auth := NewAuthenticator(30 * time.Second)
	selfPeer, err := CurrentPeerIdentity()
	if err != nil {
		t.Fatalf("CurrentPeerIdentity: %v", err)
	}
	secret, err := auth.RegisterPrincipal("mcp-re", domain.RoleMCP, selfPeer)
	if err != nil {
		t.Fatalf("RegisterPrincipal: %v", err)
	}

	srv, err := NewServer(ServerConfig{
		SocketPath:    sockPath,
		Authenticator: auth,
		Handler: func(_ context.Context, _ VerifiedPrincipal, msgType string, _ []byte) (any, error) {
			if msgType == MsgLeaseAcquire {
				return nil, &RemoteError{
					Message:      "broker: human quiet period active",
					Code:         domain.ErrCodeTakeoverQuietPeriod,
					RetryAfterMs: 820,
				}
			}
			return nil, errors.New("plain error")
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cli, err := Dial(ctx, sockPath, "mcp-re", secret)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()

	err = cli.Call(ctx, MsgLeaseAcquire, LeaseRequest{}, nil)
	if err == nil {
		t.Fatal("expected RemoteError")
	}
	if err.Error() != "broker: human quiet period active" {
		t.Fatalf("expected backward-compatible .Error() text, got %q", err.Error())
	}
	code, retryMs, ok := ErrorCodeOf(err)
	if !ok || code != domain.ErrCodeTakeoverQuietPeriod || retryMs != 820 {
		t.Fatalf("unexpected ErrorCodeOf result: code=%q retryMs=%d ok=%v", code, retryMs, ok)
	}
	var re *RemoteError
	if !errors.As(err, &re) || re.Code != domain.ErrCodeTakeoverQuietPeriod || re.RetryAfterMs != 820 {
		t.Fatalf("errors.As(*RemoteError) failed: %+v", re)
	}

	// Plain uncoded error still returns *RemoteError with empty Code (ErrorCodeOf ok=false).
	err2 := cli.Call(ctx, MsgBrokerStatus, nil, nil)
	if err2 == nil || err2.Error() != "plain error" {
		t.Fatalf("expected plain error text, got %v", err2)
	}
	if code2, retry2, ok2 := ErrorCodeOf(err2); ok2 || code2 != "" || retry2 != 0 {
		t.Fatalf("expected no error code for plain error, got code=%q retry=%d ok=%v", code2, retry2, ok2)
	}

	// Rogue peer forging ErrorCode/RetryAfterMs on an otherwise valid signed frame MUST be stripped.
	rawSock := filepath.Join(dir, "tamper.sock")
	ln, err := net.Listen("unix", rawSock)
	if err != nil {
		t.Fatalf("listen tamper sock: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		req, rErr := readFrame(conn)
		if rErr != nil {
			return
		}
		// Sign with empty ErrorCode/RetryAfterMs, then tamper both on the wire.
		sig, sErr := auth.SignResponse("mcp-re", req.RequestID, req.Envelope.NonceHex, req.Envelope.MessageType, false, "real msg", "", 0, nil)
		if sErr != nil {
			return
		}
		_ = writeFrame(conn, WireMessage{
			Kind:           "response",
			RequestID:      req.RequestID,
			OK:             false,
			Error:          "real msg",
			ErrorCode:      domain.ErrCodeTakeoverQuietPeriod,
			RetryAfterMs:   9999,
			ResponseSigHex: sig,
		})
	}()

	cli2, err := Dial(ctx, rawSock, "mcp-re", secret)
	if err != nil {
		t.Fatalf("dial tamper sock: %v", err)
	}
	defer func() { _ = cli2.Close() }()
	var dummy json.RawMessage
	tErr := cli2.Call(ctx, MsgBrokerStatus, nil, &dummy)
	if tErr == nil {
		t.Fatal("expected tampered frame error")
	}
	if tErr.Error() != "ipc: server response authentication failed" {
		t.Fatalf("expected auth failure on tampered ErrorCode/RetryAfterMs, got %q", tErr.Error())
	}
	if c, r, ok := ErrorCodeOf(tErr); ok || c != "" || r != 0 {
		t.Fatalf("tampered ErrorCode/RetryAfterMs leaked to caller: code=%q retry=%d ok=%v", c, r, ok)
	}
}
