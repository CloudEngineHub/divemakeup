package doubao

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/web-casa/divemakeup/internal/engine/realtime"
)

func TestV0102DoubaoUserTranscriptPartialFlag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		sendJSON := func(v any) {
			b, _ := json.Marshal(v)
			_ = c.Write(ctx, websocket.MessageText, b)
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			switch ev["type"] {
			case "session.create":
				sendJSON(map[string]any{"type": "session.created", "event_id": "e1", "session": map[string]any{"id": "dlg-p"}})
			case "input_audio_buffer.commit":
				sendJSON(map[string]any{"type": "input_audio_buffer.committed", "event_id": "e2"})
				sendJSON(map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": "圈一下"})
				sendJSON(map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": "右上角"})
				sendJSON(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "transcript": "圈一下右上角按钮"})
				sendJSON(map[string]any{"type": "response.done", "response": map[string]any{"id": "resp-p-1"}})
			case "session.close":
				sendJSON(map[string]any{"type": "session.closed"})
				return
			}
		}
	}))
	defer srv.Close()

	pol, secrets := buildDoubaoPolicy(t, true)
	p, err := NewProvider(Options{
		Secrets:        secrets,
		testDialURL:    wsURLForServer(srv),
		testHTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if err := p.Connect(context.Background(), pol); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer p.Close()

	if err := p.SubmitTurn(context.Background(), realtime.TurnInput{
		SessionID:  pol.SessionID(),
		Epoch:      1,
		TurnID:     "t-db-partial",
		AudioPCM16: [][]byte{make([]byte, 640)},
	}); err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}

	var got []realtime.Event
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-p.Events():
			if ev.Kind == realtime.EventUserTranscript {
				got = append(got, ev)
			}
			if ev.Kind == realtime.EventTurnComplete {
				goto verify
			}
		case <-deadline:
			t.Fatal("timed out waiting for Doubao turn completion")
		}
	}

verify:
	if len(got) != 3 {
		t.Fatalf("expected 3 EventUserTranscript events, got %d: %+v", len(got), got)
	}
	if !got[0].Partial || got[0].Text != "圈一下" {
		t.Fatalf("expected first delta partial='true' text='圈一下', got partial=%v text=%q", got[0].Partial, got[0].Text)
	}
	if !got[1].Partial || got[1].Text != "右上角" {
		t.Fatalf("expected second delta partial='true' text='右上角', got partial=%v text=%q", got[1].Partial, got[1].Text)
	}
	if got[2].Partial || got[2].Text != "圈一下右上角按钮" {
		t.Fatalf("expected completed partial='false' text='圈一下右上角按钮', got partial=%v text=%q", got[2].Partial, got[2].Text)
	}
}
