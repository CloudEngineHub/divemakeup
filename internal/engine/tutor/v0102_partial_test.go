package tutor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
)

func TestV0102UserPartialTranscriptRouting(t *testing.T) {
	t.Run("routes partial and final separately when both callbacks set", func(t *testing.T) {
		pol := testPolicy(t, domain.SharePinnedDisplay, SandboxFlyerDisplayID, false)
		var mu sync.Mutex
		var partials, finals []string
		doneCh := make(chan struct{}, 1)

		prov := newStubProvider(func(_ context.Context, in realtime.TurnInput, emit func(realtime.Event)) error {
			emit(realtime.Event{
				Kind:      realtime.EventUserTranscript,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
				Text:      "hel",
				Partial:   true,
			})
			emit(realtime.Event{
				Kind:      realtime.EventUserTranscript,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
				Text:      "hello world",
				Partial:   false,
			})
			emit(realtime.Event{
				Kind:      realtime.EventUserTranscript,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
				Text:      "",
				Partial:   true,
			})
			emit(realtime.Event{
				Kind:      realtime.EventTurnComplete,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
			})
			return nil
		})

		eng, err := NewTutorEngine(Options{
			Policy:   pol,
			Provider: prov,
			Callbacks: Callbacks{
				OnUserPartialTranscript: func(_ uint64, _, text string) {
					mu.Lock()
					partials = append(partials, text)
					mu.Unlock()
				},
				OnUserTranscript: func(_ uint64, _, text string) {
					mu.Lock()
					finals = append(finals, text)
					mu.Unlock()
				},
				OnTurnComplete: func(_ uint64, _ string) {
					select {
					case doneCh <- struct{}{}:
					default:
					}
				},
			},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := eng.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer eng.Close()

		if _, err := eng.SubmitTurn(context.Background(), TurnRequest{Text: "hi"}); err != nil {
			t.Fatalf("SubmitTurn: %v", err)
		}
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for turn complete")
		}

		mu.Lock()
		defer mu.Unlock()
		if len(partials) != 1 || partials[0] != "hel" {
			t.Fatalf("expected partials=[hel], got %v", partials)
		}
		if len(finals) != 1 || finals[0] != "hello world" {
			t.Fatalf("expected finals=[hello world], got %v", finals)
		}
	})

	t.Run("falls back to OnUserTranscript when OnUserPartialTranscript is nil", func(t *testing.T) {
		pol := testPolicy(t, domain.SharePinnedDisplay, SandboxFlyerDisplayID, false)
		var mu sync.Mutex
		var finals []string
		doneCh := make(chan struct{}, 1)

		prov := newStubProvider(func(_ context.Context, in realtime.TurnInput, emit func(realtime.Event)) error {
			emit(realtime.Event{
				Kind:      realtime.EventUserTranscript,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
				Text:      "partial chunk",
				Partial:   true,
			})
			emit(realtime.Event{
				Kind:      realtime.EventUserTranscript,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
				Text:      "final chunk",
				Partial:   false,
			})
			emit(realtime.Event{
				Kind:      realtime.EventTurnComplete,
				SessionID: in.SessionID,
				Epoch:     in.Epoch,
				TurnID:    in.TurnID,
			})
			return nil
		})

		eng, err := NewTutorEngine(Options{
			Policy:   pol,
			Provider: prov,
			Callbacks: Callbacks{
				OnUserTranscript: func(_ uint64, _, text string) {
					mu.Lock()
					finals = append(finals, text)
					mu.Unlock()
				},
				OnTurnComplete: func(_ uint64, _ string) {
					select {
					case doneCh <- struct{}{}:
					default:
					}
				},
			},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := eng.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer eng.Close()

		if _, err := eng.SubmitTurn(context.Background(), TurnRequest{Text: "hi"}); err != nil {
			t.Fatalf("SubmitTurn: %v", err)
		}
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for turn complete")
		}

		mu.Lock()
		defer mu.Unlock()
		if len(finals) != 2 || finals[0] != "partial chunk" || finals[1] != "final chunk" {
			t.Fatalf("expected fallback finals=[partial chunk, final chunk], got %v", finals)
		}
	})
}
