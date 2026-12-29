package brokerhost

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
	"github.com/web-casa/divemakeup/internal/ports"
)

type stubApprovalBridge struct {
	mu      sync.Mutex
	prompts []broker.ApprovalPrompt
	clears  int
	notify  chan broker.ApprovalPrompt
}

func (s *stubApprovalBridge) ShowApproval(prompt broker.ApprovalPrompt) {
	s.mu.Lock()
	s.prompts = append(s.prompts, prompt)
	s.mu.Unlock()
	if s.notify != nil {
		select {
		case s.notify <- prompt:
		default:
		}
	}
}

func (s *stubApprovalBridge) ClearChallenges() {
	s.mu.Lock()
	s.clears++
	s.mu.Unlock()
}

func TestHostedBrokerInProcessApprovalFlow(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.json")
	dbPath := filepath.Join(tmp, "state.db")

	now := time.Now()
	nowFn := func() time.Time { return now }

	bridge := &stubApprovalBridge{notify: make(chan broker.ApprovalPrompt, 2)}
	var execCount int
	var execMu sync.Mutex
	exec := &countingExecutor{onExec: func() {
		execMu.Lock()
		execCount++
		execMu.Unlock()
	}}

	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{NowFn: nowFn})

	h, err := Start(context.Background(), HostedConfig{
		DBPath:                 dbPath,
		SessionID:              "sess-inproc",
		ConfigPath:             cfgPath,
		ApprovalTier:           string(broker.ApprovalTierStrict),
		ExcludePIDs:            []int{os.Getpid()},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        true,
		RequireHealthyTakeover: false,
		InProcessApproval:      bridge,
		MouseMode:              "coexist",
		Observer:               obs,
		Watcher:                w,
		Executor:               exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-target",
					PID:                  os.Getpid() + 1000,
					ProcessStartUnixNano: 12345,
					AppID:                "com.example.editor",
					Title:                "Notes",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() {
		if err := h.Close(context.Background()); err != nil {
			t.Errorf("Close failed: %v", err)
		}
	})

	if h.Daemon() != nil {
		t.Fatal("expected nil Daemon when DisableLocalIPC=true")
	}
	if h.Broker() == nil || h.Store() == nil || h.Epochs() == nil || h.Watcher() == nil || h.Observer() == nil {
		t.Fatal("expected all hosted accessors to be non-nil")
	}
	if !h.VerifyApprovalReady() {
		t.Fatal("expected VerifyApprovalReady() == true with InProcessApproval")
	}
	if _, err := h.SetApprovalTier("never"); !errors.Is(err, broker.ErrInvalidApprovalTier) {
		t.Fatalf("expected ErrInvalidApprovalTier for 'never', got %v", err)
	}
	if got, err := h.SetApprovalTier("standard"); err != nil || got != "standard" {
		t.Fatalf("SetApprovalTier(standard) = (%q, %v), want (standard, nil)", got, err)
	}
	if h.Watcher().MouseMode() != takeover.MouseModeCoexist {
		t.Fatalf("expected default MouseModeCoexist, got %v", h.Watcher().MouseMode())
	}
	h.SetMouseMode("strict")
	if h.Watcher().MouseMode() != takeover.MouseModeStrict {
		t.Fatalf("expected MouseModeStrict after SetMouseMode, got %v", h.Watcher().MouseMode())
	}
	h.SetMouseMode("coexist")
	h.SetApprovalWindowLogicalBounds(domain.Rect{X: 100, Y: 100, Width: 420, Height: 260})
	h.NotifyApprovalPointerEdge(true)
	h.NotifyApprovalPointerEdge(false)

	// Mark monitor healthy explicitly in headless unit test (OS EventTap/hook unavailable in CI).
	h.Broker().SetTakeoverMonitorHealthy(true)
	if err := h.Broker().AcquireWriteLease("rt-inproc", domain.RoleRuntime); err != nil {
		t.Fatalf("AcquireWriteLease: %v", err)
	}
	propRes, err := h.Broker().Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-inproc",
		Epoch:         h.Epochs().Current(),
		PrincipalID:   "rt-inproc",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-1",
		ObservationID: "obs-1",
		Action: domain.Action{
			Kind:        domain.ActionClick,
			TargetPoint: domain.Point{X: 120, Y: 140},
			BaseRisk:    domain.RiskL2Interactive,
		},
	})
	if err != nil {
		t.Fatalf("Propose failed: %v", err)
	}
	if !propRes.ApprovalRequired {
		t.Fatalf("expected ApprovalRequired=true, got %+v", propRes)
	}

	var prompt broker.ApprovalPrompt
	select {
	case prompt = <-bridge.notify:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for InProcessApproval.ShowApproval")
	}

	// Wrong nonce must be rejected by SafetyBroker without authorizing the action.
	if _, err := h.SubmitApprovalInProcess(context.Background(), broker.ApprovalSubmission{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: "wrong-nonce",
		Epoch:          prompt.Epoch,
		Approved:       true,
	}); !errors.Is(err, broker.ErrInvalidApproval) {
		t.Fatalf("expected ErrInvalidApproval for wrong nonce, got %v", err)
	}

	// Valid nonce approves the pending challenge exactly once.
	appRes, err := h.SubmitApprovalInProcess(context.Background(), broker.ApprovalSubmission{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
		Approved:       true,
		Origin:         broker.OriginPhysicalPointer,
	})
	if err != nil || appRes.Outcome != domain.OutcomeVerified {
		t.Fatalf("SubmitApprovalInProcess failed: res=%+v err=%v", appRes, err)
	}
	// Replay of the same single-use nonce must fail closed.
	if _, err := h.SubmitApprovalInProcess(context.Background(), broker.ApprovalSubmission{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
		Approved:       true,
		Origin:         broker.OriginPhysicalPointer,
	}); !errors.Is(err, broker.ErrInvalidApproval) {
		t.Fatalf("expected ErrInvalidApproval on nonce replay, got %v", err)
	}
	execMu.Lock()
	gotExec := execCount
	execMu.Unlock()
	if gotExec != 1 {
		t.Fatalf("expected 1 executed action, got %d", gotExec)
	}
	bridge.mu.Lock()
	clears := bridge.clears
	bridge.mu.Unlock()
	if clears < 1 {
		t.Fatalf("expected ClearChallenges to be called when challenges emptied, got %d", clears)
	}

	// Save valid config and verify ReloadPolicyConfig updates broker state.
	st, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Execution = config.ExecutionConfig{StartupMode: config.ExecutionModeReadOnly, ApprovalTier: config.ApprovalPolicyStrict}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := h.ReloadPolicyConfig(); err != nil {
		t.Fatalf("ReloadPolicyConfig failed: %v", err)
	}
	if !h.Broker().IsReadOnlyLocked() {
		t.Fatal("expected broker locked read_only after ReloadPolicyConfig")
	}
}

func shortBrokerHostRuntimeDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dv-bh-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	if runtime.GOOS != "windows" && len(filepath.Join(dir, "broker.sock")) > 90 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "dv-bh-")
		if err != nil {
			t.Fatalf("MkdirTemp(/tmp): %v", err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestHostedBrokerDaemonAndProvisionPeer(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	launcherBin := filepath.Join(binDir, "dive-launcher"+ext)
	if err := os.WriteFile(launcherBin, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}
	badBin := filepath.Join(binDir, "evil"+ext)
	if err := os.WriteFile(badBin, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{})

	h, err := Start(context.Background(), HostedConfig{
		RuntimeDir:             shortBrokerHostRuntimeDir(t),
		DBPath:                 filepath.Join(tmp, "state.db"),
		SessionID:              "sess-ipc",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		AllowedBinDir:          binDir,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        false,
		RequireHealthyTakeover: false,
		Observer:               obs,
		Watcher:                w,
		Executor:               smokeNoopExecutor{},
		Verifier:               smokeVerifier,
	})
	if err != nil {
		t.Fatalf("Start with local IPC failed: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	if h.Daemon() == nil || h.Daemon().Server() == nil {
		t.Fatal("expected non-nil Daemon and IPC Server")
	}
	if h.VerifyApprovalReady() {
		t.Fatal("expected VerifyApprovalReady() == false without connected RoleApproval peer")
	}
	if _, err := h.ProvisionPeer(context.Background(), domain.RoleLauncher, os.Getpid(), launcherBin); !errors.Is(err, ipc.ErrForbiddenRole) {
		t.Fatalf("expected ErrForbiddenRole for RoleLauncher provisioning, got %v", err)
	}
	if _, err := h.ProvisionPeer(context.Background(), domain.RoleMCP, os.Getpid(), badBin); err == nil {
		t.Fatal("expected untrusted executable name to be rejected")
	}
	resp, err := h.ProvisionPeer(context.Background(), domain.RoleMCP, os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionPeer(dive-launcher, RoleMCP) failed: %v", err)
	}
	if resp.PrincipalID == "" || resp.TicketPath == "" {
		t.Fatalf("unexpected ProvisionPeer response: %+v", resp)
	}
	if _, err := os.Stat(resp.TicketPath); err != nil {
		t.Fatalf("ticket file not written: %v", err)
	}
	// Closing twice must be idempotent.
	if err := h.Close(context.Background()); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := h.Close(context.Background()); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

func TestHostedBrokerDaemonWithInProcessApproval(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	launcherBin := filepath.Join(binDir, "dive-launcher"+ext)
	if err := os.WriteFile(launcherBin, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	nowFn := func() time.Time { return now }
	bridge := &stubApprovalBridge{notify: make(chan broker.ApprovalPrompt, 2)}
	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{NowFn: nowFn})

	h, err := Start(context.Background(), HostedConfig{
		RuntimeDir:             shortBrokerHostRuntimeDir(t),
		DBPath:                 filepath.Join(tmp, "state.db"),
		SessionID:              "sess-ipc-inproc",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		ApprovalTier:           string(broker.ApprovalTierStrict),
		AllowedBinDir:          binDir,
		ExcludePIDs:            []int{os.Getpid()},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        false,
		RequireHealthyTakeover: false,
		InProcessApproval:      bridge,
		MouseMode:              "coexist",
		Observer:               obs,
		Watcher:                w,
		Executor:               smokeNoopExecutor{},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-target",
					PID:                  os.Getpid() + 1000,
					ProcessStartUnixNano: 12345,
					AppID:                "com.example.editor",
					Title:                "Notes",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatalf("Start with local IPC + InProcessApproval failed: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	if !h.VerifyApprovalReady() {
		t.Fatal("expected VerifyApprovalReady() == true with InProcessApproval + local IPC")
	}
	if _, err := h.ProvisionPeer(context.Background(), domain.RoleApproval, os.Getpid(), launcherBin); !errors.Is(err, ipc.ErrApprovalAlreadyOpen) {
		t.Fatalf("expected ErrApprovalAlreadyOpen for external RoleApproval when in-process approval is active, got %v", err)
	}
	resp, err := h.ProvisionPeer(context.Background(), domain.RoleMCP, os.Getpid(), launcherBin)
	if err != nil {
		t.Fatalf("ProvisionPeer(dive-launcher, RoleMCP) failed: %v", err)
	}
	if resp.PrincipalID == "" || resp.TicketPath == "" {
		t.Fatalf("unexpected ProvisionPeer response: %+v", resp)
	}

	h.Broker().SetTakeoverMonitorHealthy(true)
	if err := h.Broker().AcquireWriteLease("rt-inproc-ipc", domain.RoleRuntime); err != nil {
		t.Fatalf("AcquireWriteLease: %v", err)
	}
	propRes, err := h.Broker().Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-ipc-inproc",
		Epoch:         h.Epochs().Current(),
		PrincipalID:   "rt-inproc-ipc",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-ipc-1",
		ObservationID: "obs-ipc-1",
		Action: domain.Action{
			Kind:        domain.ActionClick,
			TargetPoint: domain.Point{X: 120, Y: 140},
			BaseRisk:    domain.RiskL2Interactive,
		},
	})
	if err != nil || !propRes.ApprovalRequired {
		t.Fatalf("expected ApprovalRequired=true, got res=%+v err=%v", propRes, err)
	}
	var prompt broker.ApprovalPrompt
	select {
	case prompt = <-bridge.notify:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for InProcessApproval.ShowApproval over combined daemon mode")
	}
	appRes, err := h.SubmitApprovalInProcess(context.Background(), broker.ApprovalSubmission{
		ChallengeID:    prompt.ChallengeID,
		ChallengeNonce: prompt.ChallengeNonce,
		Epoch:          prompt.Epoch,
		Approved:       true,
		Origin:         broker.OriginKeyboardShortcut,
	})
	if err != nil || appRes.Outcome != domain.OutcomeVerified {
		t.Fatalf("SubmitApprovalInProcess(keyboard_shortcut) failed: res=%+v err=%v", appRes, err)
	}
	bridge.mu.Lock()
	clears := bridge.clears
	bridge.mu.Unlock()
	if clears < 1 {
		t.Fatalf("expected ClearChallenges to be called when challenges emptied, got %d", clears)
	}

	if _, err := os.Stat(resp.TicketPath); err != nil {
		t.Fatalf("ticket file not written: %v", err)
	}
}

func TestRunCLISmokeAndInvalidTier(t *testing.T) {
	if code := RunCLI([]string{"-smoke=true"}); code != 0 {
		t.Fatalf("RunCLI(-smoke=true) = %d, want 0", code)
	}
	if code := RunCLI([]string{"-approval-tier=never"}); code != 1 {
		t.Fatalf("RunCLI(-approval-tier=never) = %d, want 1", code)
	}
	if code := RunCLI([]string{"-serve=true", "-approval-tier=full_auto"}); code != 1 {
		t.Fatalf("RunCLI(full_auto without stdin bootstrap) = %d, want 1", code)
	}
	if code := RunCLI([]string{"-h"}); code != 0 {
		t.Fatalf("RunCLI(-h) = %d, want 0", code)
	}
}

type countingExecutor struct {
	onExec func()
}

func (c *countingExecutor) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	if c.onExec != nil {
		c.onExec()
	}
	return domain.OutcomeVerified, nil
}
func (c *countingExecutor) ReleaseKey(string) error    { return nil }
func (c *countingExecutor) ReleaseButton(string) error { return nil }

type blockingHostExecutor struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingHostExecutor) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return domain.OutcomeVerified, nil
}
func (b *blockingHostExecutor) ReleaseKey(string) error    { return nil }
func (b *blockingHostExecutor) ReleaseButton(string) error { return nil }

func TestHostedBrokerBlockedExecutorBeginYieldAndEsc(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now()
	nowFn := func() time.Time { return now }
	exec := &blockingHostExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{NowFn: nowFn})

	h, err := Start(context.Background(), HostedConfig{
		DBPath:                 filepath.Join(tmp, "state.db"),
		SessionID:              "sess-yield-esc",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		ApprovalTier:           string(broker.ApprovalTierRelaxedSafe),
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        true,
		RequireHealthyTakeover: false,
		MouseMode:              "coexist",
		Observer:               obs,
		Watcher:                w,
		Executor:               exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-host-blk",
					PID:                  os.Getpid() + 2000,
					ProcessStartUnixNano: 55555,
					AppID:                "com.example.editor",
					Title:                "Editor",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = h.Close(closeCtx)
	})

	h.Broker().SetTakeoverMonitorHealthy(true)
	if err := h.Broker().AcquireWriteLease("rt-blk", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	epochBefore := h.Epochs().Current()

	propDone := make(chan struct{})
	go func() {
		defer close(propDone)
		_, _ = h.Broker().Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-yield-esc",
			Epoch:         epochBefore,
			PrincipalID:   "rt-blk",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      "act-host-blk",
			ObservationID: "obs-host-blk",
			Action: domain.Action{
				Kind:        domain.ActionClick,
				TargetPoint: domain.Point{X: 100, Y: 100},
				BaseRisk:    domain.RiskL2Interactive,
			},
		})
	}()

	select {
	case <-exec.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked executor to start")
	}

	yieldStart := time.Now()
	h.Broker().BeginHumanYield("mouse moved")
	if d := time.Since(yieldStart); d >= 50*time.Millisecond {
		t.Fatalf("BeginHumanYield blocked for %v while executor stayed blocked", d)
	}
	if h.Epochs().Current() != epochBefore {
		t.Fatalf("BeginHumanYield revoked epoch: before=%d after=%d", epochBefore, h.Epochs().Current())
	}

	escDone := make(chan struct{})
	go func() {
		defer close(escDone)
		_ = h.Broker().HandleTakeover(domain.RevokeEscTerminate, "esc")
	}()
	deadline := time.Now().Add(50 * time.Millisecond)
	for h.Epochs().Current() == epochBefore && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if h.Epochs().Current() == epochBefore {
		t.Fatal("Esc did not revoke epoch within 50ms while executor stayed blocked")
	}

	close(exec.release)
	select {
	case <-propDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Propose goroutine")
	}
	select {
	case <-escDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for HandleTakeover goroutine")
	}
}

func TestHostedBrokerOnHardTakeoverVsCoexistYield(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now()
	nowFn := func() time.Time { return now }
	obs := observe.New(observe.Options{})
	t.Cleanup(func() { _ = obs.Close() })
	w := takeover.New(takeover.Options{NowFn: nowFn})

	h, err := Start(context.Background(), HostedConfig{
		DBPath:                 filepath.Join(tmp, "state.db"),
		SessionID:              "sess-hard-cb",
		ConfigPath:             filepath.Join(tmp, "config.json"),
		ApprovalTier:           string(broker.ApprovalTierStandard),
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		DisableLocalIPC:        true,
		RequireHealthyTakeover: false,
		MouseMode:              "coexist",
		Observer:               obs,
		Watcher:                w,
		Executor:               smokeNoopExecutor{},
		Verifier:               smokeVerifier,
		NowFn:                  nowFn,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	// Delegate focus setter cleanly.
	h.SetApprovalWindowFocused(true)
	h.SetApprovalWindowFocused(false)

	var hardReasons []domain.RevocationReason
	var allReasons []domain.RevocationReason
	onHard := func(r domain.RevocationReason, _ string) {
		hardReasons = append(hardReasons, r)
	}
	onAll := func(r domain.RevocationReason, _ string) {
		allReasons = append(allReasons, r)
	}
	yieldCh := make(chan struct{}, 2)

	// Acquire a write lease so HasActiveWork() returns true for human yield/takeover checks.
	h.Broker().SetTakeoverMonitorHealthy(true)
	if err := h.Broker().AcquireWriteLease("rt-hard-cb", domain.RoleRuntime); err != nil {
		t.Fatalf("AcquireWriteLease: %v", err)
	}

	// 1. Coexist soft yield (RevokeHumanTakeover in MouseModeCoexist) must NOT fire OnHardTakeover.
	epochBeforeYield := h.Epochs().Current()
	dispatchTakeoverSignal(h.logger, h.Broker(), h.Watcher(), yieldCh, onHard, onAll, ports.TakeoverSignal{
		Reason: domain.RevokeHumanTakeover,
		Detail: "mouse click in coexist",
	})
	if len(hardReasons) != 0 {
		t.Fatalf("coexist soft yield must NOT fire OnHardTakeover, got %v", hardReasons)
	}
	if len(allReasons) != 1 || allReasons[0] != domain.RevokeHumanTakeover {
		t.Fatalf("expected OnTakeover to record RevokeHumanTakeover, got %v", allReasons)
	}
	if h.Epochs().Current() != epochBeforeYield {
		t.Fatalf("coexist soft yield must NOT revoke epoch: before=%d after=%d", epochBeforeYield, h.Epochs().Current())
	}

	// 2. RevokeEscPause MUST fire OnHardTakeover and revoke epoch.
	dispatchTakeoverSignal(h.logger, h.Broker(), h.Watcher(), yieldCh, onHard, onAll, ports.TakeoverSignal{
		Reason: domain.RevokeEscPause,
		Detail: "first Escape",
	})
	if len(hardReasons) != 1 || hardReasons[0] != domain.RevokeEscPause {
		t.Fatalf("expected OnHardTakeover=[RevokeEscPause], got %v", hardReasons)
	}
	if h.Epochs().Current() == epochBeforeYield {
		t.Fatal("RevokeEscPause must revoke epoch")
	}

	// 3. RevokeEscTerminate MUST fire OnHardTakeover and revoke epoch again.
	epochBeforeTerm := h.Epochs().Current()
	dispatchTakeoverSignal(h.logger, h.Broker(), h.Watcher(), yieldCh, onHard, onAll, ports.TakeoverSignal{
		Reason: domain.RevokeEscTerminate,
		Detail: "double Escape",
	})
	if len(hardReasons) != 2 || hardReasons[1] != domain.RevokeEscTerminate {
		t.Fatalf("expected OnHardTakeover=[RevokeEscPause, RevokeEscTerminate], got %v", hardReasons)
	}
	if h.Epochs().Current() == epochBeforeTerm {
		t.Fatal("RevokeEscTerminate must revoke epoch")
	}

	// 4. RevokeHumanTakeover in MouseModeStrict MUST fire OnHardTakeover.
	h.SetMouseMode("strict")
	epochBeforeStrict := h.Epochs().Current()
	dispatchTakeoverSignal(h.logger, h.Broker(), h.Watcher(), yieldCh, onHard, onAll, ports.TakeoverSignal{
		Reason: domain.RevokeHumanTakeover,
		Detail: "strict key",
	})
	if len(hardReasons) != 3 || hardReasons[2] != domain.RevokeHumanTakeover {
		t.Fatalf("expected OnHardTakeover to fire for strict RevokeHumanTakeover, got %v", hardReasons)
	}
	if h.Epochs().Current() == epochBeforeStrict {
		t.Fatal("strict RevokeHumanTakeover must revoke epoch")
	}
}
