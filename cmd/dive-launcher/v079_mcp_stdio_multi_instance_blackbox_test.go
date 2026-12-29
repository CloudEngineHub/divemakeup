package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/mcphost"
	"github.com/web-casa/divemakeup/internal/runtimehost"
	"github.com/web-casa/divemakeup/internal/store"
)

func TestMain(m *testing.M) {
	switch os.Getenv("DIVEMAKEUP_BB_HELPER") {
	case "mcp":
		os.Exit(mcphost.RunCLI([]string{"-ticket-pointer", os.Getenv("DIVEMAKEUP_BB_TICKET_PTR")}))
	case "runtime":
		os.Exit(runtimehost.RunCLI([]string{"-ticket-file", os.Getenv("DIVEMAKEUP_BB_TICKET_FILE"), "-proposal-file", "-"}))
	}
	os.Exit(m.Run())
}

// TestConcurrentMCPStdioSubprocessesBlackBox verifies ADR-0007 unified single-binary & AGENTS.md §6.4:
//  1. Part A builds ONLY `./cmd/dive-launcher` and spawns 3 concurrent `dive-launcher --mcp-stdio`
//     subprocesses WITHOUT `--accept-execution-consent`, sharing a single user HOME/data/config
//     directory (without --data-dir). Every instance must open its isolated `<runtimeDir>/state`
//     SQLite WAL store and bind its AF_UNIX socket concurrently with zero `SQLITE_BUSY` /
//     `database is locked` collisions (and complete full MCP JSON-RPC `initialize` + `tools/list`
//     + `divemakeup_propose_action` whenever OS input monitoring is available).
//  2. Part B unconditionally spawns 3 concurrent `mcphost.RunCLI` subprocesses over real AF_UNIX
//     IPC + one-shot 0600 tickets against 3 live `broker.NewDaemon` + SQLite stores, verifying
//     `serverInfo.version == "0.11.0"`, `tools/list` contains `divemakeup_propose_action`, 1-call
//     `divemakeup_propose_action` with ONLY `{"kind": "move", "x": 100, "y": 100}` succeeds
//     end-to-end, AND `dive-launcher --internal-supervisor -recover-ledger` executes cleanly.
func TestConcurrentMCPStdioSubprocessesBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping single-binary subprocess black-box test in -short mode")
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	binDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	launcherBin := filepath.Join(binDir, "dive-launcher"+ext)
	buildCtx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	cmd := exec.CommandContext(buildCtx, "go", "build", "-o", launcherBin, "./cmd/dive-launcher")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	out, bErr := cmd.CombinedOutput()
	cancel()
	if bErr != nil {
		t.Fatalf("build ./cmd/dive-launcher failed: %v\n%s", bErr, string(out))
	}

	const instances = 3

	t.Run("PartA_ConcurrentLauncherMCPStdioZeroFlagIsolation", func(t *testing.T) {
		sharedHome := t.TempDir()
		sharedData := filepath.Join(sharedHome, "data")
		sharedCfg := filepath.Join(sharedHome, "config")
		sharedRuntimeBase := filepath.Join(sharedHome, "run")
		for _, d := range []string{sharedData, sharedCfg, sharedRuntimeBase} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}

		var startBarrier sync.WaitGroup
		startBarrier.Add(1)
		var wg sync.WaitGroup
		errs := make(chan error, instances)

		for idx := 0; idx < instances; idx++ {
			wg.Add(1)
			go func(instanceID int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
				defer cancel()

				cmd := exec.CommandContext(ctx, launcherBin, "--mcp-stdio")
				cmd.Dir = sharedHome
				cmd.Env = append(
					os.Environ(),
					"HOME="+sharedHome,
					"USERPROFILE="+sharedHome,
					"XDG_DATA_HOME="+sharedData,
					"XDG_CONFIG_HOME="+sharedCfg,
					"XDG_RUNTIME_DIR="+sharedRuntimeBase,
					"APPDATA="+sharedCfg,
					"LOCALAPPDATA="+sharedData,
				)
				stdin, err := cmd.StdinPipe()
				if err != nil {
					errs <- fmt.Errorf("instance %d stdin pipe: %w", instanceID, err)
					return
				}
				stdout, err := cmd.StdoutPipe()
				if err != nil {
					errs <- fmt.Errorf("instance %d stdout pipe: %w", instanceID, err)
					return
				}
				var stderr syncBuffer
				cmd.Stderr = &stderr

				startBarrier.Wait()
				if err := cmd.Start(); err != nil {
					errs <- fmt.Errorf("instance %d start: %w", instanceID, err)
					return
				}

				var waitOnce sync.Once
				waitCmd := func() {
					waitOnce.Do(func() {
						_ = stdin.Close()
						done := make(chan error, 1)
						go func() { done <- cmd.Wait() }()
						select {
						case <-done:
						case <-time.After(8 * time.Second):
							_ = cmd.Process.Kill()
							<-done
						}
					})
				}
				defer waitCmd()

				if err := verifyMCPStdioRoundTrip(stdin, stdout, instanceID); err != nil {
					waitCmd()
					errText := stderr.String()
					lowerErr := strings.ToLower(errText)
					if strings.Contains(lowerErr, "database is locked") || strings.Contains(lowerErr, "sqlite_busy") || strings.Contains(lowerErr, "store locked") {
						errs <- fmt.Errorf("instance %d hit SQLite lock contention: %s", instanceID, errText)
						return
					}
					if strings.Contains(lowerErr, "--accept-execution-consent") {
						errs <- fmt.Errorf("instance %d unexpectedly demanded legacy --accept-execution-consent: %s", instanceID, errText)
						return
					}
					// On headless CI runners without `/dev/input` `input` group or macOS TCC Accessibility,
					// in-process brokerhost must still get completely past SQLite store.Open + AF_UNIX bind
					// before failing closed exclusively on OS input permissions at takeover watcher startup.
					isHeadlessInputGate := strings.Contains(errText, "linux_input_monitoring_required") ||
						strings.Contains(errText, "macos_accessibility_required") ||
						strings.Contains(errText, "SetWindowsHookEx")
					reachedPostSQLiteBootstrap := strings.Contains(errText, "brokerhost: takeover watcher failed to start")
					if isHeadlessInputGate && reachedPostSQLiteBootstrap {
						return
					}
					errs <- fmt.Errorf("instance %d failed: %w (stderr=%s)", instanceID, err, errText)
					return
				}
				lowerErr := strings.ToLower(stderr.String())
				if strings.Contains(lowerErr, "database is locked") || strings.Contains(lowerErr, "sqlite_busy") || strings.Contains(lowerErr, "store locked") {
					errs <- fmt.Errorf("instance %d hit SQLite lock contention in stderr: %s", instanceID, stderr.String())
				}
			}(idx)
		}

		startBarrier.Done()
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})

	t.Run("PartB_ConcurrentMCPOneCallProposeAndInternalSupervisor", func(t *testing.T) {
		selfExe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		resolvedSelfExe := v0710CanonicalPath(t, selfExe)
		resolvedBinDir := filepath.Dir(resolvedSelfExe)
		sampleJPEG := makeV0710TestJPEG(t, 160, 120)

		// Verify unified binary --internal-supervisor executes cleanly before normal flag parsing.
		supDir := t.TempDir()
		supSnap := filepath.Join(supDir, "missing-ledger.json")
		supCtx, supCancel := context.WithTimeout(context.Background(), 15*time.Second)
		supCmd := exec.CommandContext(supCtx, launcherBin, "--internal-supervisor", "-ledger-snapshot", supSnap, "-session-id", "bb-sup-check", "-recover-ledger")
		supOut, supErr := supCmd.CombinedOutput()
		supCancel()
		if supErr != nil {
			t.Fatalf("dive-launcher --internal-supervisor failed: %v\n%s", supErr, string(supOut))
		}

		var startBarrier sync.WaitGroup
		startBarrier.Add(1)
		var wg sync.WaitGroup
		errs := make(chan error, instances)

		for idx := 0; idx < instances; idx++ {
			wg.Add(1)
			go func(instanceID int) {
				defer wg.Done()
				rtDir, mkErr := os.MkdirTemp("", "dv-mcp-bb-")
				if mkErr != nil {
					errs <- fmt.Errorf("instance %d mktemp: %w", instanceID, mkErr)
					return
				}
				defer func() { _ = os.RemoveAll(rtDir) }()
				if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(rtDir, "b.sock")) != nil {
					_ = os.RemoveAll(rtDir)
					var fbErr error
					rtDir, fbErr = os.MkdirTemp("/tmp", "dv-mcp-bb-")
					if fbErr != nil {
						errs <- fmt.Errorf("instance %d fallback mktemp: %w", instanceID, fbErr)
						return
					}
					defer func() { _ = os.RemoveAll(rtDir) }()
				}

				dbPath := filepath.Join(rtDir, "state", "divemakeup.db")
				st, stErr := store.Open(dbPath, "")
				if stErr != nil {
					errs <- fmt.Errorf("instance %d store.Open: %w", instanceID, stErr)
					return
				}
				defer func() { _ = st.Close() }()

				sessionID := fmt.Sprintf("bb-mcp-%d", instanceID)
				epochs := domain.NewEpochController()
				sockPath := filepath.Join(rtDir, "b.sock")
				daemon, dErr := broker.NewDaemon(broker.DaemonConfig{
					SocketPath:    sockPath,
					Store:         st,
					AllowedBinDir: resolvedBinDir,
					TicketDir:     filepath.Join(rtDir, "t"),
					BrokerConfig: broker.Config{
						SessionID: sessionID,
						Epochs:    epochs,
						Ledger:    broker.NewInputLedger(sessionID, epochs.Current(), filepath.Join(rtDir, "state", "ledger.json")),
						Executor:  noopBrokerExecutor{},
						Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
							return domain.ObservationSnapshot{
								ObservationID:   p.ObservationID,
								SessionID:       sessionID,
								Epoch:           epochs.Current(),
								DisplayRevision: 1,
								TargetRevision:  1,
								CapturedAt:      time.Now(),
								EncodedJPEG:     sampleJPEG,
								ActiveWindow: domain.WindowIdentity{
									WindowID:             fmt.Sprintf("win-bb-%d", instanceID),
									PID:                  4200 + instanceID,
									ProcessStartUnixNano: 1234567,
									AppID:                "com.example.App",
									Title:                "BB Workspace",
									Integrity:            domain.IntegrityMedium,
									Bounds:               domain.Rect{X: 0, Y: 0, Width: 1280, Height: 800},
								},
							}, nil
						},
					},
				})
				if dErr != nil {
					errs <- fmt.Errorf("instance %d broker.NewDaemon: %w", instanceID, dErr)
					return
				}
				defer func() { _ = daemon.Close() }()
				daemon.Broker().SetTakeoverMonitorHealthy(true)

				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				ptrPath := filepath.Join(rtDir, fmt.Sprintf("mcp-ptr-%d.ptr", instanceID))
				cmd := exec.CommandContext(ctx, resolvedSelfExe)
				cmd.Env = append(os.Environ(), "DIVEMAKEUP_BB_HELPER=mcp", "DIVEMAKEUP_BB_TICKET_PTR="+ptrPath)
				stdin, err := cmd.StdinPipe()
				if err != nil {
					errs <- fmt.Errorf("instance %d stdin pipe: %w", instanceID, err)
					return
				}
				stdout, err := cmd.StdoutPipe()
				if err != nil {
					errs <- fmt.Errorf("instance %d stdout pipe: %w", instanceID, err)
					return
				}
				var stderr syncBuffer
				cmd.Stderr = &stderr

				startBarrier.Wait()
				if err := cmd.Start(); err != nil {
					errs <- fmt.Errorf("instance %d start mcphost helper: %w", instanceID, err)
					return
				}
				defer func() {
					_ = stdin.Close()
					done := make(chan error, 1)
					go func() { done <- cmd.Wait() }()
					select {
					case <-done:
					case <-time.After(6 * time.Second):
						_ = cmd.Process.Kill()
					}
				}()

				principalID := fmt.Sprintf("mcp-bb-%d", instanceID)
				secret, regErr := daemon.Authenticator().RegisterPrincipalWithTTL(principalID, domain.RoleMCP, ipc.PeerIdentity{
					PID:        cmd.Process.Pid,
					BinaryPath: resolvedSelfExe,
				}, ipc.DefaultTicketTTL)
				if regErr != nil {
					errs <- fmt.Errorf("instance %d register MCP principal: %w", instanceID, regErr)
					return
				}
				ticketPath := filepath.Join(rtDir, fmt.Sprintf("mcp-%d.ticket", instanceID))
				if wErr := ipc.WriteTicketFileExclusive(ticketPath, ipc.Ticket{
					PrincipalID:     principalID,
					Role:            domain.RoleMCP,
					SocketPath:      sockPath,
					SecretHex:       hex.EncodeToString(secret),
					ExpiresAtUnixMs: time.Now().Add(ipc.DefaultTicketTTL).UTC().UnixMilli(),
				}); wErr != nil {
					clear(secret)
					errs <- fmt.Errorf("instance %d write ticket: %w", instanceID, wErr)
					return
				}
				clear(secret)
				if pErr := ipc.WriteTicketPointerExclusive(ptrPath, ticketPath); pErr != nil {
					errs <- fmt.Errorf("instance %d write pointer: %w", instanceID, pErr)
					return
				}

				if err := verifyMCPStdioAndOneCallPropose(stdin, stdout, instanceID); err != nil {
					errs <- fmt.Errorf("instance %d MCP round-trip failed: %w (stderr=%s)", instanceID, err, stderr.String())
				}
			}(idx)
		}

		startBarrier.Done()
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})
}

func verifyMCPStdioRoundTrip(stdin io.Writer, stdout io.Reader, instanceID int) error {
	return verifyMCPStdioImpl(stdin, stdout, instanceID, false)
}

func verifyMCPStdioAndOneCallPropose(stdin io.Writer, stdout io.Reader, instanceID int) error {
	return verifyMCPStdioImpl(stdin, stdout, instanceID, true)
}

func verifyMCPStdioImpl(stdin io.Writer, stdout io.Reader, instanceID int, runOneCallPropose bool) error {
	reader := bufio.NewReaderSize(stdout, 256*1024)
	sendLine := func(msg string) error {
		_, wErr := io.WriteString(stdin, msg+"\n")
		return wErr
	}
	readJSONLine := func() (map[string]any, error) {
		for {
			line, rErr := reader.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var obj map[string]any
				if jErr := json.Unmarshal(bytes.TrimSpace(line), &obj); jErr == nil {
					return obj, nil
				}
			}
			if rErr != nil {
				return nil, rErr
			}
		}
	}

	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"blackbox-pool","version":"1.0.0"}}}`
	if err := sendLine(initReq); err != nil {
		return fmt.Errorf("write initialize: %w", err)
	}
	initResp, err := readJSONLine()
	if err != nil {
		return fmt.Errorf("read initialize response: %w", err)
	}
	resObj, _ := initResp["result"].(map[string]any)
	srvInfo, _ := resObj["serverInfo"].(map[string]any)
	gotVer, _ := srvInfo["version"].(string)
	if gotVer != "0.11.1" {
		return fmt.Errorf("instance %d expected serverInfo.version=0.11.1, got %q (resp=%v)", instanceID, gotVer, initResp)
	}

	if err := sendLine(`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`); err != nil {
		return fmt.Errorf("write initialized: %w", err)
	}
	if err := sendLine(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`); err != nil {
		return fmt.Errorf("write tools/list: %w", err)
	}
	toolsResp, err := readJSONLine()
	if err != nil {
		return fmt.Errorf("read tools/list response: %w", err)
	}
	toolsRes, _ := toolsResp["result"].(map[string]any)
	toolsSlice, _ := toolsRes["tools"].([]any)
	if len(toolsSlice) == 0 {
		return fmt.Errorf("instance %d expected non-empty tools list, got %v", instanceID, toolsResp)
	}
	foundPropose := false
	for _, entry := range toolsSlice {
		if m, ok := entry.(map[string]any); ok && m["name"] == "divemakeup_propose_action" {
			foundPropose = true
			break
		}
	}
	if !foundPropose {
		return fmt.Errorf("instance %d tools/list missing divemakeup_propose_action: %v", instanceID, toolsResp)
	}

	if !runOneCallPropose {
		return nil
	}

	// Verify v0.11.0 1-call divemakeup_propose_action omitting action_id, session_id, epoch, and observation_id.
	if err := sendLine(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"divemakeup_propose_action","arguments":{"kind":"move","x":100,"y":100}}}`); err != nil {
		return fmt.Errorf("write 1-call tools/call: %w", err)
	}
	callResp, err := readJSONLine()
	if err != nil {
		return fmt.Errorf("read 1-call tools/call response: %w", err)
	}
	if rpcErr, ok := callResp["error"]; ok && rpcErr != nil {
		return fmt.Errorf("instance %d 1-call propose_action RPC error: %v", instanceID, rpcErr)
	}
	callRes, _ := callResp["result"].(map[string]any)
	if isErr, _ := callRes["isError"].(bool); isErr {
		return fmt.Errorf("instance %d 1-call propose_action returned tool error: %v", instanceID, callResp)
	}
	sc, _ := callRes["structuredContent"].(map[string]any)
	if sc == nil {
		if content, ok := callRes["content"].([]any); ok && len(content) > 0 {
			if first, ok := content[0].(map[string]any); ok {
				if txt, ok := first["text"].(string); ok {
					_ = json.Unmarshal([]byte(txt), &sc)
				}
			}
		}
	}
	outcome, _ := sc["outcome"].(string)
	actionID, _ := sc["action_id"].(string)
	if actionID == "" || (outcome != "verified" && outcome != "submitted") {
		return fmt.Errorf("instance %d unexpected 1-call propose_action result: action_id=%q outcome=%q resp=%v", instanceID, actionID, outcome, callResp)
	}
	return nil
}

type noopBrokerExecutor struct{}

func (noopBrokerExecutor) Execute(_ context.Context, _ domain.Action) (domain.Outcome, error) {
	return domain.OutcomeSubmitted, nil
}

func (noopBrokerExecutor) ReleaseKey(_ string) error { return nil }

func (noopBrokerExecutor) ReleaseButton(_ string) error { return nil }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
