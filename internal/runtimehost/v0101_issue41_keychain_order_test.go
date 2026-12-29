package runtimehost

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/store"
)

type blockingSecretReader struct {
	delay     time.Duration
	secret    []byte
	onBlocked func()
}

func (r *blockingSecretReader) Get(key config.SecretKey) ([]byte, error) {
	if r.onBlocked != nil {
		r.onBlocked()
	}
	if r.delay > 0 {
		time.Sleep(r.delay)
	}
	if key == config.SecretKeyOpenAIAPIKey {
		return append([]byte(nil), r.secret...), nil
	}
	return nil, config.ErrSecretNotFound
}

func (r *blockingSecretReader) Has(key config.SecretKey) (bool, error) {
	return key == config.SecretKeyOpenAIAPIKey, nil
}

type noopRuntimeExecutor struct{}

func (noopRuntimeExecutor) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	return domain.OutcomeVerified, nil
}
func (noopRuntimeExecutor) ReleaseKey(_ string) error    { return nil }
func (noopRuntimeExecutor) ReleaseButton(_ string) error { return nil }

func TestV0101Issue41PostCredentialPromptSettleDelay(t *testing.T) {
	if d := postCredentialPromptSettleDelay(5 * time.Millisecond); d != 0 {
		t.Fatalf("fast keychain read should not sleep, got %v", d)
	}
	if d := postCredentialPromptSettleDelay(149 * time.Millisecond); d != 0 {
		t.Fatalf("sub-threshold read should not sleep, got %v", d)
	}
	if d := postCredentialPromptSettleDelay(150 * time.Millisecond); d < 850*time.Millisecond {
		t.Fatalf("interactive prompt delay must clear 800ms QuietPeriodGuard, got %v", d)
	}
}

func TestV0101Issue41KeychainTakeoverBeforeLeaseAcquiresFreshEpoch(t *testing.T) {
	dir, err := os.MkdirTemp("", "dm41-*")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(dir, "b.sock")) != nil {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "dm41-*")
		if err != nil {
			t.Fatalf("mkdtemp(/tmp): %v", err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	cfgPath := filepath.Join(dir, "config.json")
	cs, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderOpenAI
	cfg.Provider.OpenAIModel = "gpt-5.4"
	if err := cs.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	st, err := store.Open(filepath.Join(dir, "state.db"), "sess-issue41")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	quiet := broker.NewQuietPeriodGuard(broker.DefaultQuietPeriodConfig())
	sock := filepath.Join(dir, "b.sock")
	peer := ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: "/bin/dive-runtime"}
	daemon, err := broker.NewDaemon(broker.DaemonConfig{
		SocketPath: sock,
		Store:      st,
		BrokerConfig: broker.Config{
			SessionID: "sess-issue41",
			Quiet:     quiet,
			Executor:  noopRuntimeExecutor{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     "sess-issue41",
					Epoch:         p.Epoch,
					CapturedAt:    time.Now(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "win-41",
						PID:                  100,
						ProcessStartUnixNano: 1,
						Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
						Integrity:            domain.IntegrityMedium,
					},
				}, nil
			},
		},
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) { return peer, nil },
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	daemon.Broker().SetTakeoverMonitorHealthy(true)
	initialEpoch := daemon.Broker().CurrentEpoch()
	t.Cleanup(func() { _ = daemon.Close() })

	secret, err := daemon.Authenticator().RegisterPrincipal("rt-issue41", domain.RoleRuntime, peer)
	if err != nil {
		t.Fatalf("RegisterPrincipal: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, sock, "rt-issue41", secret)
	if err != nil {
		t.Fatalf("ipc.Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// 1. Resolve credentials BEFORE MsgLeaseAcquire; simulate SecurityAgent Allow click
	// triggering HandleTakeover(RevokeHumanTakeover) while Keychain read is blocked.
	credStart := time.Now()
	reader := &blockingSecretReader{
		delay:  180 * time.Millisecond,
		secret: []byte("sk-test-issue41-key"),
		onBlocked: func() {
			daemon.Broker().HandleTakeover(domain.RevokeHumanTakeover, "SecurityAgent Allow click")
		},
	}
	resolved, _, err := resolveClassicPlannerSettings(classicPlannerResolveOpts{
		ConfigPath: cfgPath,
		Secrets:    reader,
	})
	if err != nil {
		t.Fatalf("resolveClassicPlannerSettings: %v", err)
	}
	defer config.ZeroBytes(resolved.APIKey)

	if settle := postCredentialPromptSettleDelay(time.Since(credStart)); settle > 0 {
		time.Sleep(settle)
	}

	// 2. Acquire write lease AFTER credential prompt & quiet settle.
	var lease ipc.LeaseResponse
	if err := client.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{}, &lease); err != nil {
		t.Fatalf("MsgLeaseAcquire: %v", err)
	}
	if lease.Epoch <= initialEpoch {
		t.Fatalf("expected fresh post-takeover epoch > %d, got %d", initialEpoch, lease.Epoch)
	}

	// Verify broker epoch is still valid and QuietPeriod has expired.
	var stResp ipc.BrokerStatusResponse
	if err := client.Call(ctx, ipc.MsgBrokerStatus, nil, &stResp); err != nil {
		t.Fatalf("MsgBrokerStatus: %v", err)
	}
	if stResp.Epoch != lease.Epoch || !stResp.MonitorHealthy {
		t.Fatalf("unexpected broker status after lease acquire: %+v (lease epoch %d)", stResp, lease.Epoch)
	}
	if active, rem := quiet.Active(); active {
		t.Fatalf("expected quiet period cleared after post-prompt settle, remaining=%v", rem)
	}
}
