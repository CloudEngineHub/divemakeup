package custom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
)

func TestV0101CustomTutorStripsThinkBlocksAndSurfacesMMProjError(t *testing.T) {
	// 1. <think>...</think> reasoning draft is stripped before transcript and TTS.
	thinkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "<think>checking button coordinates</think>Click the blue Save button."}},
			},
		})
	}))
	defer thinkSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.Provider.CustomProtocol = config.CustomProtocolOpenAI
	cfg.Provider.CustomBaseURL = thinkSrv.URL + "/v1"
	cfg.Provider.CustomModel = "qwen3-vl-4b"
	pol, err := config.BuildSessionPolicy(config.SessionPolicyInput{
		Config:          cfg,
		SessionID:       "sess-think-1",
		Epoch:           1,
		PinnedDisplayID: "disp-1",
	})
	if err != nil {
		t.Fatalf("BuildSessionPolicy: %v", err)
	}
	prov, err := NewProvider(Options{Secrets: config.NewMemorySecretStore()})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	defer func() { _ = prov.Close() }()
	if err := prov.Connect(context.Background(), pol); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	obs := &domain.ObservationSnapshot{
		ObservationID:   "obs-t1",
		DisplayRevision: 1,
		TargetRevision:  1,
		Layout:          domain.CompositionLayout{EncodedSize: domain.Size{Width: 640, Height: 480}, Tiles: []domain.DisplayTransform{{DisplayID: "disp-1"}}},
		EncodedJPEG:     []byte{0xff, 0xd8, 0xff, 0xd9},
	}
	if err := prov.SubmitTurn(context.Background(), realtime.TurnInput{SessionID: pol.SessionID(), Epoch: 1, TurnID: "t1", Text: "Where?", Observation: obs}); err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}
	var gotText string
	deadline := time.After(3 * time.Second)
loop1:
	for {
		select {
		case ev := <-prov.Events():
			if ev.Kind == realtime.EventTranscriptDone {
				gotText = ev.Text
				break loop1
			}
			if ev.Kind == realtime.EventError {
				t.Fatalf("unexpected error: %v", ev.Err)
			}
		case <-deadline:
			t.Fatal("timed out waiting for EventTranscriptDone")
		}
	}
	if gotText != "Click the blue Save button." || strings.Contains(gotText, "<think>") {
		t.Fatalf("expected stripped transcript, got %q", gotText)
	}

	// 2. llama.cpp missing --mmproj error surfaces cleanly.
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"image input is not supported - hint: if this is unexpected, you may need to provide the mmproj"}}`))
	}))
	defer mmSrv.Close()

	mmCfg := config.DefaultConfig()
	mmCfg.Provider.Active = config.ProviderCustom
	mmCfg.Provider.CustomProtocol = config.CustomProtocolOpenAI
	mmCfg.Provider.CustomBaseURL = mmSrv.URL + "/v1"
	mmCfg.Provider.CustomModel = "qwen3-vl-4b"
	mmPol, err := config.BuildSessionPolicy(config.SessionPolicyInput{
		Config:          mmCfg,
		SessionID:       "sess-mmproj-1",
		Epoch:           1,
		PinnedDisplayID: "disp-1",
	})
	if err != nil {
		t.Fatalf("BuildSessionPolicy(mm): %v", err)
	}
	mmProv, err := NewProvider(Options{Secrets: config.NewMemorySecretStore()})
	if err != nil {
		t.Fatalf("NewProvider(mm): %v", err)
	}
	defer func() { _ = mmProv.Close() }()
	if err := mmProv.Connect(context.Background(), mmPol); err != nil {
		t.Fatalf("Connect(mm): %v", err)
	}
	if err := mmProv.SubmitTurn(context.Background(), realtime.TurnInput{SessionID: mmPol.SessionID(), Epoch: 1, TurnID: "t2", Text: "Look", Observation: obs}); err != nil {
		t.Fatalf("SubmitTurn(mm): %v", err)
	}
	deadline2 := time.After(3 * time.Second)
	for {
		select {
		case ev := <-mmProv.Events():
			if ev.Kind == realtime.EventError {
				if ev.Err == nil || !strings.Contains(ev.Err.Error(), "--mmproj") {
					t.Fatalf("expected --mmproj error, got %v", ev.Err)
				}
				return
			}
		case <-deadline2:
			t.Fatal("timed out waiting for EventError")
		}
	}
}
