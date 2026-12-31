package uiclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestWaveA6LauncherMethodsAndMeetingNotesClear(t *testing.T) {
	dir, err := os.MkdirTemp("", "dv-uic-a6-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: "/test/dive"}
	auth := ipc.NewAuthenticator(30 * time.Second)
	sec, err := auth.RegisterPrincipal("ui-a6", domain.RoleUI, peer)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	var gotActions []ipc.UserIntentRequest
	var gotClearScope string
	sock := filepath.Join(dir, "a6.sock")
	srv, err := ipc.NewServer(ipc.ServerConfig{
		SocketPath:    sock,
		Authenticator: auth,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
		Handler: func(_ context.Context, _ ipc.VerifiedPrincipal, msgType string, payload []byte) (any, error) {
			switch msgType {
			case ipc.MsgUserIntent:
				var req ipc.UserIntentRequest
				if err := json.Unmarshal(payload, &req); err != nil {
					return nil, err
				}
				gotActions = append(gotActions, req)
				switch req.Action {
				case "insert_text_at_cursor":
					return ipc.UserIntentResponse{
						Mode:        "controlled_exec",
						BrokerReady: true,
						DictationInsert: &ipc.DictationInsertResultPayload{
							Status:        "inserted",
							ActionID:      "dict-1",
							InsertedRunes: len([]rune(req.InsertText)),
						},
					}, nil
				case "openrouter_pkce_start":
					return ipc.UserIntentResponse{
						Mode: "tutor",
						PKCE: &ipc.PKCEStatusPayload{
							Status:  "waiting",
							AuthURL: "https://openrouter.ai/auth?code_challenge=abc&state=xyz",
						},
					}, nil
				case "openrouter_pkce_poll":
					return ipc.UserIntentResponse{
						Mode: "tutor",
						PKCE: &ipc.PKCEStatusPayload{
							Status: "authorized",
						},
					}, nil
				case "openrouter_pkce_cancel":
					return ipc.UserIntentResponse{
						Mode: "tutor",
						PKCE: &ipc.PKCEStatusPayload{
							Status: "cancelled",
						},
					}, nil
				}
				return ipc.UserIntentResponse{Mode: "tutor"}, nil
			case ipc.MsgDataClear:
				var req ipc.DataClearRequest
				if err := json.Unmarshal(payload, &req); err != nil {
					return nil, err
				}
				if !req.UserConfirmed {
					t.Fatal("expected UserConfirmed == true on wire")
				}
				gotClearScope = req.Scope
				return ipc.DataClearResponse{Scope: req.Scope, DeletedCount: 3}, nil
			default:
				return nil, ipc.ErrForbiddenRole
			}
		},
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ticketPath := filepath.Join(dir, "ui.ticket")
	if err := ipc.WriteTicketFileExclusive(ticketPath, ipc.Ticket{
		PrincipalID:     "ui-a6",
		Role:            domain.RoleUI,
		SocketPath:      sock,
		SecretHex:       hex.EncodeToString(sec),
		ExpiresAtUnixMs: time.Now().Add(30 * time.Second).UnixMilli(),
	}); err != nil {
		t.Fatalf("write ticket: %v", err)
	}
	lc, err := DialLauncherTicket(context.Background(), ticketPath)
	if err != nil {
		t.Fatalf("dial launcher: %v", err)
	}
	defer func() { _ = lc.Close() }()

	ctx := context.Background()

	// Empty dictation text rejected client-side.
	if res, err := lc.InsertTextAtCursor(ctx, "   ", false); err == nil || res.ErrorCode != domain.ErrCodeDictationFallbackCard {
		t.Fatalf("expected empty insert rejection, got res=%+v err=%v", res, err)
	}

	// Valid dictation text preserves spacing and allowMultiline.
	ins, err := lc.InsertTextAtCursor(ctx, "hello\nworld ", true)
	if err != nil {
		t.Fatalf("InsertTextAtCursor: %v", err)
	}
	if ins.Status != "inserted" || ins.ActionID != "dict-1" || ins.InsertedRunes != len([]rune("hello\nworld ")) {
		t.Fatalf("unexpected insert result: %+v", ins)
	}

	pkceStart, err := lc.StartOpenRouterPKCE(ctx)
	if err != nil || pkceStart.Status != "waiting" || pkceStart.AuthURL == "" {
		t.Fatalf("StartOpenRouterPKCE: st=%+v err=%v", pkceStart, err)
	}
	pkcePoll, err := lc.PollOpenRouterPKCE(ctx)
	if err != nil || pkcePoll.Status != "authorized" {
		t.Fatalf("PollOpenRouterPKCE: st=%+v err=%v", pkcePoll, err)
	}
	pkceCancel, err := lc.CancelOpenRouterPKCE(ctx)
	if err != nil || pkceCancel.Status != "cancelled" {
		t.Fatalf("CancelOpenRouterPKCE: st=%+v err=%v", pkceCancel, err)
	}

	if len(gotActions) != 4 ||
		gotActions[0].Action != "insert_text_at_cursor" || !gotActions[0].AllowMultiline || gotActions[0].InsertText != "hello\nworld " ||
		gotActions[1].Action != "openrouter_pkce_start" ||
		gotActions[2].Action != "openrouter_pkce_poll" ||
		gotActions[3].Action != "openrouter_pkce_cancel" {
		t.Fatalf("unexpected actions received: %+v", gotActions)
	}

	// BrokerReadClient ClearDataScope("meeting_notes") requires explicit confirmation.
	bcAuthSec, err := auth.RegisterPrincipal("ui-a6-bc", domain.RoleUI, peer)
	if err != nil {
		t.Fatalf("register bc: %v", err)
	}
	bcTicket := filepath.Join(dir, "bc.ticket")
	if err := ipc.WriteTicketFileExclusive(bcTicket, ipc.Ticket{
		PrincipalID:     "ui-a6-bc",
		Role:            domain.RoleUI,
		SocketPath:      sock,
		SecretHex:       hex.EncodeToString(bcAuthSec),
		ExpiresAtUnixMs: time.Now().Add(30 * time.Second).UnixMilli(),
	}); err != nil {
		t.Fatalf("write bc ticket: %v", err)
	}
	bc, err := DialBrokerTicket(ctx, bcTicket)
	if err != nil {
		t.Fatalf("dial broker: %v", err)
	}
	defer func() { _ = bc.Close() }()

	if _, err := bc.ClearDataScope(ctx, "meeting_notes", false); err == nil {
		t.Fatal("expected ClearDataScope(meeting_notes, false) to fail")
	}
	deleted, err := bc.ClearDataScope(ctx, "meeting_notes", true)
	if err != nil || deleted != 3 || gotClearScope != "meeting_notes" {
		t.Fatalf("ClearDataScope(meeting_notes, true): deleted=%d scope=%q err=%v", deleted, gotClearScope, err)
	}
	if _, err := bc.ClearDataScope(ctx, "unknown_scope", true); err == nil {
		t.Fatal("expected unknown scope rejection")
	}

	// CLIBridgeProbe default timeout is 8s, preserving shorter caller deadlines.
	if defaultCLIBridgeProbeTimeout != 8*time.Second {
		t.Fatalf("defaultCLIBridgeProbeTimeout = %v, want 8s", defaultCLIBridgeProbeTimeout)
	}
	shortCtx, shortCancel := context.WithTimeout(ctx, 5*time.Second)
	defer shortCancel()
	wantDL, _ := shortCtx.Deadline()
	gotCtx, gotCancel := ensureContextTimeout(shortCtx, defaultCLIBridgeProbeTimeout)
	defer gotCancel()
	if gotDL, ok := gotCtx.Deadline(); !ok || !gotDL.Equal(wantDL) {
		t.Fatalf("caller deadline modified: got=%v want=%v", gotDL, wantDL)
	}
}
