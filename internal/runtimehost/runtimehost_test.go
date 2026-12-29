package runtimehost

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/classic"
	"github.com/web-casa/divemakeup/internal/ports"
)

func makeTestJPEG(t *testing.T, w, h int, c color.Color, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

type fakeRHObserver struct {
	obs domain.ObservationSnapshot
}

func (f *fakeRHObserver) Displays(context.Context) ([]domain.DisplayInfo, error) {
	return []domain.DisplayInfo{{ID: "d1", LogicalBounds: domain.Rect{Width: 1280, Height: 720}, PhysicalBounds: domain.Rect{Width: 1280, Height: 720}, ScaleFactor: 1}}, nil
}

func (f *fakeRHObserver) ActiveWindow(context.Context, int) (domain.WindowIdentity, error) {
	return f.obs.ActiveWindow, nil
}

func (f *fakeRHObserver) Capture(context.Context, ports.CaptureRequest) (domain.ObservationSnapshot, error) {
	return f.obs, nil
}

type fakeRHProposer struct {
	mu    sync.Mutex
	calls int
}

type emptyRHSecrets struct{}

func (emptyRHSecrets) Get(config.SecretKey) ([]byte, error) { return nil, config.ErrSecretNotFound }
func (emptyRHSecrets) Has(config.SecretKey) (bool, error)   { return false, nil }

func (p *fakeRHProposer) Propose(_ context.Context, prop domain.ActionProposal) (domain.ActionResult, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return domain.ActionResult{ActionID: prop.ActionID, Epoch: prop.Epoch, Outcome: domain.OutcomeSubmitted}, nil
}

func TestRunClassicTaskValidationAndExecution(t *testing.T) {
	if _, err := RunClassicTask(context.Background(), TaskRequest{Prompt: "hi"}); err == nil {
		t.Fatal("expected error when Proposer is nil")
	}
	if _, err := RunClassicTask(context.Background(), TaskRequest{
		Proposer:  &fakeRHProposer{},
		Prompt:    "hi",
		ShareMode: domain.SharePinnedDisplay,
	}); err == nil {
		t.Fatal("expected error when pinned_display lacks AuthorizedDisplayIDs")
	}
	if _, err := RunClassicTask(context.Background(), TaskRequest{
		Proposer: &fakeRHProposer{},
	}); err == nil {
		t.Fatal("expected error when prompt and ResumeCheckpointPath are both empty")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"done\":true,\"summary\":\"all done\"}"}}]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("new config store: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Planner.Enabled = true
	cfg.Planner.Protocol = config.CustomProtocolOpenAI
	cfg.Planner.BaseURL = srv.URL + "/v1"
	cfg.Planner.Model = "local-test"
	if err := store.Save(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	var stages []string
	var savedRaw json.RawMessage
	ckptPath := filepath.Join(dir, "ckpt.json")
	res, err := RunClassicTask(context.Background(), TaskRequest{
		ConfigPath: cfgPath,
		Secrets:    emptyRHSecrets{},
		Prompt:     "verify done",
		TaskID:     "task-rh-1",
		SessionID:  "sess-rh-1",
		Epoch:      7,
		Proposer:   &fakeRHProposer{},
		Observer: &fakeRHObserver{
			obs: domain.ObservationSnapshot{
				ObservationID: "obs-1",
				SessionID:     "sess-rh-1",
				Epoch:         7,
				CapturedAt:    time.Now(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-1",
					PID:                  os.Getpid(),
					ProcessStartUnixNano: 1,
					AppID:                "com.example.test",
					Title:                "Test",
					Bounds:               domain.Rect{Width: 1280, Height: 720},
					Integrity:            domain.IntegrityMedium,
				},
			},
		},
		OnProgress: func(stage string, _ int, _ string) {
			stages = append(stages, stage)
		},
		CheckpointPath: ckptPath,
		SaveCheckpointFn: func(raw json.RawMessage) error {
			savedRaw = append([]byte(nil), raw...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunClassicTask failed: %v", err)
	}
	if res.Status != classic.RunCompleted || res.TaskID != "task-rh-1" {
		t.Fatalf("unexpected task result: %+v", res)
	}
	if len(stages) == 0 {
		t.Fatal("expected OnProgress callback to be invoked")
	}
	if len(savedRaw) == 0 {
		t.Fatal("expected SaveCheckpointFn to be invoked")
	}
	diskRaw, err := os.ReadFile(ckptPath)
	if err != nil || len(diskRaw) == 0 {
		t.Fatalf("expected checkpoint written to %s, err=%v", ckptPath, err)
	}
	var cp classic.CheckpointState
	if err := json.Unmarshal(diskRaw, &cp); err != nil || cp.TaskID != "task-rh-1" {
		t.Fatalf("unexpected checkpoint JSON: %s err=%v", string(diskRaw), err)
	}
}

func TestRunCLIFlagValidationAndSmoke(t *testing.T) {
	if code := RunCLI([]string{"-proposal-json", "{}"}); code != 1 {
		t.Fatalf("expected exit 1 for -proposal-json, got %d", code)
	}
	if code := RunCLI([]string{"-classic-prompt", "secret"}); code != 1 {
		t.Fatalf("expected exit 1 for -classic-prompt, got %d", code)
	}
	if code := RunCLI([]string{"-no-such-flag"}); code != 2 {
		t.Fatalf("expected exit 2 for unknown flag, got %d", code)
	}
	if code := RunCLI(nil); code != 0 {
		t.Fatalf("expected exit 0 for smoke mode, got %d", code)
	}
}

func TestBridgeManagerExportedMethodsDirect(t *testing.T) {
	if !CLIBridgeSupportedOnBuild() {
		return
	}
	mgr := NewBridgeManager()
	defer mgr.Close()
	agents := mgr.Discover(false)
	if len(agents) == 0 {
		t.Fatal("expected Discover to return agent catalog entries")
	}
	if mgr.CancelTag("") {
		t.Fatal("expected CancelTag empty to return false")
	}
	if _, err := mgr.Probe(context.Background(), "codex", "--bad model", false); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("expected invalid model error from Probe, got %v", err)
	}
}
