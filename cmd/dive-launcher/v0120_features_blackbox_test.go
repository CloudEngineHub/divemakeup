package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/notes"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
)

func TestV0120BlackBoxVersionAndConcurrentMCPNotBlockedByDesktopMutex(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping v0.12.0 black-box test in -short mode")
	}

	tmpDir := t.TempDir()
	binName := "dive-launcher"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmpDir, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	buildCmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build dive-launcher: %v\n%s", err, string(out))
	}

	// 1. --version outputs Dive Makeup 0.12.0.
	verOut, err := exec.Command(binPath, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("--version failed: %v\n%s", err, string(verOut))
	}
	if !strings.Contains(string(verOut), "Dive Makeup 0.12.0") {
		t.Fatalf("expected 'Dive Makeup 0.12.0', got %q", strings.TrimSpace(string(verOut)))
	}

	// 2. Confirm held desktop GUI single-instance mutex NEVER blocks --mcp-stdio from reaching
	//    the MCP/execution plane (on headless Linux without /dev/input/event*, execution plane
	//    fails closed on takeover watcher AFTER passing the mutex check — never exiting 0 early!).
	releaseMutex, alreadyRunning, err := acquireDesktopGUIMutex()
	if err != nil {
		t.Fatalf("acquireDesktopGUIMutex: %v", err)
	}
	if alreadyRunning {
		t.Log("desktop mutex already held on host; verifying concurrent --mcp-stdio anyway")
	} else {
		defer releaseMutex()
	}

	cfgDir := filepath.Join(tmpDir, "cfg")
	cfgPath := filepath.Join(cfgDir, "config.json")
	cfgStore, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	defCfg := config.DefaultConfig()
	defCfg.Execution.StartupMode = config.ExecutionModeApproval
	defCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
	if err := cfgStore.Save(defCfg); err != nil {
		t.Fatalf("cfgStore.Save: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 1; i <= 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dataDir := filepath.Join(tmpDir, "mcp-data-"+string(rune('0'+idx)))
			cmd := exec.CommandContext(ctx, binPath, "--mcp-stdio", "-config", cfgPath, "-data-dir", dataDir)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				errs <- err
				return
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				errs <- err
				return
			}
			var stderrBuf syncBuffer
			cmd.Stderr = &stderrBuf
			if err := cmd.Start(); err != nil {
				errs <- err
				return
			}
			defer func() {
				_ = stdin.Close()
				_ = cmd.Wait()
			}()

			initMsg := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"bb-v0120","version":"1.0"}}}` + "\n"
			if _, err := stdin.Write([]byte(initMsg)); err != nil {
				// On headless Linux CI without input-group access, --mcp-stdio exits cleanly with
				// linux_input_monitoring_required instead of exiting 0 on the desktop GUI mutex.
				_ = stdin.Close()
				_ = cmd.Wait()
				se := stderrBuf.String()
				if strings.Contains(se, "another Dive Makeup desktop instance is already running") {
					errs <- &verMismatchErr{idx: idx, got: "blocked_by_desktop_mutex"}
					return
				}
				if strings.Contains(se, "linux_input_monitoring_required") {
					return
				}
				errs <- err
				return
			}
			dec := json.NewDecoder(stdout)
			var resp map[string]any
			if err := dec.Decode(&resp); err != nil {
				_ = stdin.Close()
				_ = cmd.Wait()
				se := stderrBuf.String()
				if strings.Contains(se, "another Dive Makeup desktop instance is already running") {
					errs <- &verMismatchErr{idx: idx, got: "blocked_by_desktop_mutex"}
					return
				}
				if strings.Contains(se, "linux_input_monitoring_required") {
					return
				}
				errs <- &verMismatchErr{idx: idx, got: "decode_err:" + err.Error() + " stderr=" + se}
				return
			}
			resObj, _ := resp["result"].(map[string]any)
			srvInfo, _ := resObj["serverInfo"].(map[string]any)
			ver, _ := srvInfo["version"].(string)
			if ver != "0.12.0" {
				errs <- &verMismatchErr{idx: idx, got: ver}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent --mcp-stdio failed under held desktop mutex: %v", e)
	}
}

type verMismatchErr struct {
	idx int
	got string
}

func (e *verMismatchErr) Error() string {
	return "instance serverInfo.version mismatch: got " + e.got + ", want 0.12.0"
}

func TestV0120BlackBoxDictationFloorNotesClearAndApprovalTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping v0.12.0 broker/IPC black-box test in -short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	rtDir, err := os.MkdirTemp("", "dv-bb-v0120-")
	if err != nil {
		t.Fatalf("mktemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()
	if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(rtDir, "b.sock")) != nil {
		_ = os.RemoveAll(rtDir)
		rtDir, err = os.MkdirTemp("/tmp", "dv-bb-v0120-")
		if err != nil {
			t.Fatalf("fallback mktemp: %v", err)
		}
		defer func() { _ = os.RemoveAll(rtDir) }()
	}

	dbPath := filepath.Join(rtDir, "state", "divemakeup.db")
	notesRepo, err := notes.NewRepository(rtDir)
	if err != nil {
		t.Fatalf("notes.NewRepository: %v", err)
	}
	entry, err := notesRepo.Save(notes.Note{
		Title:      "BlackBox Sync",
		Timestamp:  time.Now().UTC(),
		Transcript: "Verify meeting_notes clear scope",
	})
	if err != nil {
		t.Fatalf("notesRepo.Save: %v", err)
	}

	var sensitive atomic.Bool
	sensitive.Store(true)
	var execCount atomic.Int32
	nowMu := sync.Mutex{}
	curNow := time.Now()
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	sessionID := "v0120-bb-sess"
	epochs := domain.NewEpochController()
	hb, err := brokerhost.Start(ctx, brokerhost.HostedConfig{
		DBPath:          dbPath,
		SessionID:       sessionID,
		ApprovalTier:    "full_auto",
		DisableLocalIPC: true,
		Watcher:         takeover.New(takeover.Options{}),
		NowFn:           nowFn,
		Executor:        &countingNoopExec{count: &execCount},
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID:   p.ObservationID,
				SessionID:       sessionID,
				Epoch:           epochs.Current(),
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-bb",
					PID:                  7777,
					ProcessStartUnixNano: 12345,
					AppID:                "com.example.App",
					Title:                "Vault",
					SensitiveApp:         sensitive.Load(),
					IsSecureInput:        sensitive.Load(),
					Integrity:            domain.IntegrityMedium,
					Bounds:               domain.Rect{X: 0, Y: 0, Width: 1024, Height: 768},
				},
			}, nil
		},
		ObserverFn: func(_ context.Context, _ bool, _ int) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID:   "obs-bb",
				SessionID:       sessionID,
				Epoch:           epochs.Current(),
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-bb",
					PID:                  7777,
					ProcessStartUnixNano: 12345,
					AppID:                "com.example.App",
					Title:                "Vault",
					SensitiveApp:         sensitive.Load(),
					IsSecureInput:        sensitive.Load(),
					Integrity:            domain.IntegrityMedium,
					Bounds:               domain.Rect{X: 0, Y: 0, Width: 1024, Height: 768},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("brokerhost.Start: %v", err)
	}
	defer func() { _ = hb.Close(ctx) }()
	sb := hb.Broker()
	sb.SetTakeoverMonitorHealthy(true)

	// 1. Even under FullAuto, DictationSafeInsert on sensitive/secure window MUST fail closed.
	vp := ipc.VerifiedPrincipal{PrincipalID: "bb-rt", Role: domain.RoleRuntime, InstanceGen: 1}
	lease, err := sb.AcquireWriteLeaseForPrincipalAutoScoped(vp, true)
	if err != nil {
		t.Fatalf("AcquireWriteLeaseForPrincipalAutoScoped: %v", err)
	}
	res, err := sb.ProposeVerified(ctx, vp, domain.ActionProposal{
		ActionID:            "dict-bb-sens",
		SessionID:           sessionID,
		Epoch:               sb.CurrentEpoch(),
		ObservationID:       "obs-bb-sens",
		DictationSafeInsert: true,
		Action:              domain.Action{Kind: domain.ActionText, Text: "secret dictation"},
	})
	sb.ReleaseAutoScopedLeaseForPrincipal(vp, lease.LeaseGen)
	if err == nil || res.Outcome != domain.OutcomeRejected || res.ErrorCode != domain.ErrCodeDictationFallbackCard {
		t.Fatalf("expected DictationSafeInsert fail-closed under FullAuto, got res=%+v err=%v", res, err)
	}
	if execCount.Load() != 0 {
		t.Fatalf("executor must not run on blocked dictation, count=%d", execCount.Load())
	}

	// 2. HostedBroker ClearMeetingNotes removes archived note file and returns 1.
	deleted, err := hb.ClearMeetingNotes()
	if err != nil || deleted != 1 {
		t.Fatalf("ClearMeetingNotes() = (%d, %v), want (1, nil)", deleted, err)
	}
	if _, err := os.Stat(entry.Path); !os.IsNotExist(err) {
		t.Fatalf("expected note removed, stat err=%v", err)
	}

	// 3. Approval timeout reclaims auto-scoped lease cleanly once deadline passes.
	sensitive.Store(false)
	if err := sb.SetApprovalTier(broker.ApprovalTierStrict); err != nil {
		t.Fatalf("SetApprovalTier(Strict): %v", err)
	}
	lease2, err := sb.AcquireWriteLeaseForPrincipalAutoScoped(vp, true)
	if err != nil {
		t.Fatalf("AcquireWriteLeaseForPrincipalAutoScoped #2: %v", err)
	}
	propRes, err := sb.ProposeVerified(ctx, vp, domain.ActionProposal{
		ActionID:      "appr-timeout-bb",
		SessionID:     sessionID,
		Epoch:         sb.CurrentEpoch(),
		ObservationID: "obs-bb-appr",
		Action:        domain.Action{Kind: domain.ActionText, Text: "needs approval"},
	})
	if err != nil || !propRes.ApprovalRequired || propRes.ChallengeID == "" {
		t.Fatalf("expected approval challenge under Strict, got res=%+v err=%v", propRes, err)
	}
	nowMu.Lock()
	curNow = curNow.Add(60 * time.Second)
	nowMu.Unlock()
	if sb.PendingChallengeCount() != 0 {
		t.Fatalf("expected challenge pruned after TTL, count=%d", sb.PendingChallengeCount())
	}
	sb.ReleaseAutoScopedLeaseForPrincipal(vp, lease2.LeaseGen)
	if owner := sb.SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released after timeout, owner=%q", owner)
	}
}

type countingNoopExec struct {
	count *atomic.Int32
}

func (e *countingNoopExec) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	e.count.Add(1)
	return domain.OutcomeSubmitted, nil
}

func (e *countingNoopExec) ReleaseKey(_ string) error { return nil }

func (e *countingNoopExec) ReleaseButton(_ string) error { return nil }
