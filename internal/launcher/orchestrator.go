package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// Version is stamped at release build time via -ldflags "-X github.com/web-casa/divemakeup/internal/launcher.Version=...".
var Version = "0.12.0"

const (
	defaultControlHeartbeat = 5 * time.Second
	brokerDialTimeout       = 8 * time.Second
	execReadyTimeout        = 10 * time.Second
	gracefulExitTimeout     = 5 * time.Second
	defaultChildStopGrace   = 5 * time.Second
	supervisorExitTimeout   = 6 * time.Second
)

// SiblingBinaries stores verified, non-symlink canonical paths for the unified dive-launcher
// binary (legacy fields all alias Launcher for compatibility during ADR-0007 migration).
type SiblingBinaries struct {
	Dir        string
	Launcher   string
	Dive       string
	Broker     string
	Approval   string
	Supervisor string
	Runtime    string
	MCP        string
}

func sameLauncherDir(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

type boundedStderrCapture struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newBoundedStderrCapture(maxBytes int) *boundedStderrCapture {
	return &boundedStderrCapture{max: maxBytes}
}

func (b *boundedStderrCapture) Write(p []byte) (int, error) {
	b.mu.Lock()
	if rem := b.max - len(b.buf); rem > 0 {
		if len(p) <= rem {
			b.buf = append(b.buf, p...)
		} else {
			b.buf = append(b.buf, p[:rem]...)
		}
	}
	b.mu.Unlock()
	return len(p), nil
}

func (b *boundedStderrCapture) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// classifyBrokerExitCause translates dive-broker stderr diagnostics into a safe, secret-free
// structured reason token so dive UI displays accurate bilingual guidance instead of swallowing
// the failure cause (Audit P0-9).
func classifyBrokerExitCause(stderrText string) string {
	low := strings.ToLower(stderrText)
	switch {
	case strings.Contains(low, "macos_input_monitoring_required"):
		return "macos_input_monitoring_required"
	case strings.Contains(low, "macos_accessibility_required"):
		return "macos_accessibility_required"
	case strings.Contains(low, "os_execution_permission_required") || strings.Contains(low, "permission denied") || strings.Contains(low, "tap permission"):
		return "os_execution_permission_required"
	case strings.Contains(low, "store locked") || strings.Contains(low, "store_locked") || strings.Contains(low, "database is locked") || strings.Contains(low, "another instance"):
		return "store_locked"
	case strings.Contains(low, "reparse") || strings.Contains(low, "unsafe db path") || strings.Contains(low, "unsafe_db_path") || strings.Contains(low, "symlink"):
		return "unsafe_db_path"
	default:
		return ""
	}
}

func binName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func randHex12() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ResolveUnifiedBinary verifies that dive-launcher[.exe] inside binDir is a regular,
// non-symlink file whose canonical path stays inside binDir.
func ResolveUnifiedBinary(binDir string) (string, error) {
	if strings.TrimSpace(binDir) == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("launcher: resolve executable: %w", err)
		}
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
			exe = resolved
		}
		binDir = filepath.Dir(exe)
	}
	resolvedDir, err := filepath.EvalSymlinks(binDir)
	if err != nil {
		return "", fmt.Errorf("launcher: resolve binary directory: %w", err)
	}
	resolvedDir = filepath.Clean(resolvedDir)

	p := filepath.Join(resolvedDir, binName("dive-launcher"))
	fi, err := os.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("launcher: missing unified binary %s: %w", binName("dive-launcher"), err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("launcher: unified binary %s must be a regular non-symlink file", binName("dive-launcher"))
	}
	canon, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("launcher: canonicalize unified binary %s: %w", binName("dive-launcher"), err)
	}
	canon = filepath.Clean(canon)
	if !sameLauncherDir(filepath.Dir(canon), resolvedDir) {
		return "", fmt.Errorf("launcher: unified binary %s escapes trusted directory", binName("dive-launcher"))
	}
	return canon, nil
}

// DiscoverSiblingBinaries is deprecated in favor of ResolveUnifiedBinary (ADR-0007 unified single binary).
// It verifies dive-launcher[.exe] is a regular non-symlink file inside binDir and populates all
// legacy SiblingBinaries fields with that canonical path.
func DiscoverSiblingBinaries(binDir string) (SiblingBinaries, error) {
	launcherPath, err := ResolveUnifiedBinary(binDir)
	if err != nil {
		return SiblingBinaries{}, err
	}
	return SiblingBinaries{
		Dir:        filepath.Dir(launcherPath),
		Launcher:   launcherPath,
		Dive:       launcherPath,
		Broker:     launcherPath,
		Approval:   launcherPath,
		Supervisor: launcherPath,
		Runtime:    launcherPath,
		MCP:        launcherPath,
	}, nil
}

// InProcessUIStart carries ticket and control socket paths into an in-process UI runner
// so internal/launcher remains 100% zero-MyGo.
type InProcessUIStart struct {
	Args                  []string
	LauncherTicketPath    string
	LauncherTicketPointer string
	ControlSocketPath     string
}

// Config configures the zero-MyGo dive-launcher orchestrator (ADR-0004 & ADR-0007).
type Config struct {
	BinDir                   string
	LauncherBinary           string
	ConfigPath               string
	NotesDataDir             string
	RuntimeDir               string
	StateDir                 string
	IsolateStateInRuntimeDir bool
	SessionID                string
	RequireHealthyTakeover   bool
	PeerInspector            func(conn net.Conn) (ipc.PeerIdentity, error)
	Logger                   *slog.Logger
	InProcessUIRunner        func(ctx context.Context, start InProcessUIStart) error
	InProcessApproval        brokerhost.InProcessApprovalBridge
	OnExecutionReady         func(hb *brokerhost.HostedBroker)
	ApprovalFallbackBin      string
	Secrets                  config.SecretStore
}

// ExecutionStatus reports the sanitized state of the controlled-execution plane.
type ExecutionStatus struct {
	Mode         string
	BrokerReady  bool
	ApprovalPID  int
	ApprovalTier string
	Epoch        uint64
}

type managedProc struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error // written strictly before close(done)
}

func startManaged(cmd *exec.Cmd) (*managedProc, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	mp := &managedProc{
		cmd:  cmd,
		done: make(chan struct{}),
	}
	go func() {
		mp.waitErr = cmd.Wait()
		close(mp.done)
	}()
	return mp, nil
}

func (mp *managedProc) pid() int {
	if mp == nil || mp.cmd == nil || mp.cmd.Process == nil {
		return 0
	}
	return mp.cmd.Process.Pid
}

func (mp *managedProc) exited() bool {
	if mp == nil {
		return true
	}
	select {
	case <-mp.done:
		return true
	default:
		return false
	}
}

func (mp *managedProc) waitTimeout(d time.Duration) (bool, error) {
	if mp == nil {
		return true, nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-mp.done:
		return true, mp.waitErr
	case <-timer.C:
		return false, nil
	}
}

func (mp *managedProc) stopBounded(grace time.Duration) {
	if mp == nil || mp.cmd == nil || mp.cmd.Process == nil {
		return
	}
	if grace <= 0 {
		grace = defaultChildStopGrace
	}
	if exited, _ := mp.waitTimeout(25 * time.Millisecond); exited {
		return
	}
	if err := sendGracefulStop(mp.cmd.Process); err == nil {
		if exited, _ := mp.waitTimeout(grace); exited {
			return
		}
	}
	_ = mp.cmd.Process.Kill()
	_, _ = mp.waitTimeout(2 * time.Second)
}

// Orchestrator coordinates the unified single-binary Dive Makeup runtime (ADR-0004 & ADR-0007):
//   - Default startup runs ONLY read-only Tutor UI (in-process via InProcessUIRunner or StartTutorUI fallback).
//   - Explicit user consent starts brokerhost.HostedBroker in-process alongside a lightweight
//     self-spawned `--internal-supervisor` crash-recovery watchdog (NOT in Windows Job Object).
//   - Headless `--mcp-stdio` runs mcphost.RunStdioWithBackend in-process and lazily spawns
//     `--internal-approval` ONLY when an actual approval challenge arrives and InProcessApproval == nil.
//   - All Enable/Disable/Close lifecycle transitions are strictly serialized under opMu + generation.
type Orchestrator struct {
	cfg           Config
	bins          SiblingBinaries
	launcherBin   string
	runtimeDir    string
	ownRuntimeDir bool
	stateDir      string
	notesDataDir  string
	controlSocket string
	brokerSocket  string
	dbPath        string
	logger        *slog.Logger
	guard         *ChildGuard
	controlAuth   *ipc.Authenticator
	controlSrv    *ipc.Server
	localLLM      *LocalLLMManager
	localSTT      *LocalSTTManager
	pkce          *pkceHost
	cliBridgeHostState
	ticketSeq      atomic.Uint64
	uiPrincipalSeq atomic.Uint64
	runtimeInstSeq atomic.Uint64

	// opMu strictly serializes EnableExecution / DisableExecution / Close transactions (Codex P1-07).
	opMu sync.Mutex
	// tierMu serializes set_approval_tier hot-switches against the live broker and pendingTier.
	// Lock ordering: opMu -> tierMu -> mu (never hold mu while acquiring tierMu or doing IPC).
	tierMu sync.Mutex
	// fallbackApprovalMu serializes lazy on-demand spawning of `--internal-approval` for headless sessions.
	// Lock ordering: opMu -> fallbackApprovalMu -> mu (never hold mu while acquiring fallbackApprovalMu).
	fallbackApprovalMu sync.Mutex

	mu                       sync.Mutex
	closed                   bool
	closeCompleted           bool
	mode                     string // "tutor" | "starting" | "controlled_exec" | "stopping" | "failed"
	approvalTier             string
	pendingTier              string
	autoStarting             bool
	autoStartCancel          context.CancelFunc
	autoStartWG              sync.WaitGroup
	transitionGen            uint64
	configPath               string
	activeSession            string
	uiProc                   *managedProc
	uiPID                    int
	hostedBroker             *brokerhost.HostedBroker
	lastHostedBroker         *brokerhost.HostedBroker
	fallbackApprovalProc     *managedProc
	fallbackApprovalCancel   context.CancelFunc
	supervisorProc           *managedProc
	mcpProcs                 map[*managedProc]struct{}
	activeExecJob            *activeExecJob
	lastExecTask             execTaskSnapshot
	lastErr                  string
	lastErrCode              string
	secrets                  config.SecretStore
	tccResetRunner           func(ctx context.Context, args []string) error
	durableUnfinishedTasksFn func(ctx context.Context) ([]string, error)
	afterTaskSetupHook       func()
}

type activeExecJob struct {
	jobID              string
	ownerID            string
	sourceResumeTaskID string
	gen                uint64
	cancelFn           context.CancelFunc
	cancelCh           chan struct{}
	cancelOnce         sync.Once
	cancelFlag         atomic.Bool
	done               chan struct{}
	doneOnce           sync.Once
}

func (j *activeExecJob) markCancelled() {
	j.cancelFlag.Store(true)
	j.cancelOnce.Do(func() {
		if j.cancelFn != nil {
			j.cancelFn()
		}
		close(j.cancelCh)
	})
}

func (j *activeExecJob) markDone() {
	j.doneOnce.Do(func() { close(j.done) })
}

type execTaskSnapshot struct {
	taskID           string
	jobID            string
	ownerID          string
	state            string
	stage            string
	stepCount        int
	maxSteps         int
	summary          string
	clarifyQuestion  string
	detail           string
	canResume        bool
	resumableTaskID  string
	costNanoUSD      int64
	costTokens       int64
	costPricedReqs   int64
	costUnpricedReqs int64
	updatedAtUnixMs  int64
}

func (s execTaskSnapshot) toPayload() *ipc.ExecTaskStatusPayload {
	return &ipc.ExecTaskStatusPayload{
		TaskID:           s.taskID,
		JobID:            s.jobID,
		State:            s.state,
		Stage:            s.stage,
		StepCount:        s.stepCount,
		MaxSteps:         s.maxSteps,
		Summary:          s.summary,
		ClarifyQuestion:  s.clarifyQuestion,
		Detail:           s.detail,
		CanResume:        s.canResume,
		ResumableTaskID:  s.resumableTaskID,
		CostNanoUSD:      s.costNanoUSD,
		CostTokens:       s.costTokens,
		CostPricedReqs:   s.costPricedReqs,
		CostUnpricedReqs: s.costUnpricedReqs,
		UpdatedAtUnixMs:  s.updatedAtUnixMs,
	}
}

func sanitizeLauncherText(raw string, maxBytes int) string {
	clean := telemetry.RedactString(strings.ToValidUTF8(strings.TrimSpace(raw), ""))
	var b strings.Builder
	for _, r := range clean {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	norm := strings.Join(strings.Fields(b.String()), " ")
	if maxBytes <= 0 || len(norm) <= maxBytes {
		return norm
	}
	cut := 0
	for idx, r := range norm {
		if idx+len(string(r)) > maxBytes {
			break
		}
		cut = idx + len(string(r))
	}
	return norm[:cut]
}

// New creates an Orchestrator, resolves the unified dive-launcher executable without requiring
// 6 sibling binaries, provisions a short owner-only 0700 runtime directory (guaranteed <= 96-byte
// AF_UNIX socket paths on macOS & Windows), and prepares the local RoleUI control server.
func New(cfg Config) (*Orchestrator, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), nil))
	}
	launcherBin := strings.TrimSpace(cfg.LauncherBinary)
	if launcherBin == "" {
		if strings.TrimSpace(cfg.BinDir) != "" {
			resolved, rErr := ResolveUnifiedBinary(cfg.BinDir)
			if rErr != nil {
				return nil, rErr
			}
			launcherBin = resolved
		} else {
			exe, exeErr := os.Executable()
			if exeErr != nil {
				return nil, fmt.Errorf("launcher: resolve own executable: %w", exeErr)
			}
			launcherBin = exe
		}
	}
	if resolved, rErr := filepath.EvalSymlinks(launcherBin); rErr == nil && resolved != "" {
		launcherBin = resolved
	}
	launcherBin = filepath.Clean(launcherBin)

	localLLMBinDir := filepath.Dir(launcherBin)
	if strings.TrimSpace(cfg.BinDir) != "" {
		if resolvedDir, rErr := filepath.EvalSymlinks(cfg.BinDir); rErr == nil && resolvedDir != "" {
			localLLMBinDir = filepath.Clean(resolvedDir)
		} else {
			localLLMBinDir = filepath.Clean(cfg.BinDir)
		}
	}
	bins := SiblingBinaries{
		Dir:        localLLMBinDir,
		Launcher:   launcherBin,
		Dive:       launcherBin,
		Broker:     launcherBin,
		Approval:   launcherBin,
		Supervisor: launcherBin,
		Runtime:    launcherBin,
		MCP:        launcherBin,
	}

	rtDir := strings.TrimSpace(cfg.RuntimeDir)
	ownRT := false
	if rtDir == "" {
		var mErr error
		rtDir, mErr = createShortRuntimeDir()
		if mErr != nil {
			return nil, mErr
		}
		ownRT = true
	} else {
		if err := os.MkdirAll(rtDir, 0o700); err != nil {
			return nil, fmt.Errorf("launcher: mkdir runtime dir: %w", err)
		}
	}
	_ = os.Chmod(rtDir, 0o700)

	controlSock := filepath.Join(rtDir, "l.sock")
	brokerSock := filepath.Join(rtDir, "b.sock")
	if err := ipc.ValidateSocketPath(controlSock); err != nil {
		if ownRT {
			_ = os.RemoveAll(rtDir)
		}
		return nil, fmt.Errorf("launcher: control socket path invalid: %w", err)
	}
	if err := ipc.ValidateSocketPath(brokerSock); err != nil {
		if ownRT {
			_ = os.RemoveAll(rtDir)
		}
		return nil, fmt.Errorf("launcher: broker socket path invalid: %w", err)
	}

	// Codex P2-06: Never fall back durable StateDir to ephemeral runtimeDir unless explicitly
	// requested for isolated concurrent --mcp-stdio sessions.
	// On Windows, let dive-broker's store.Open create/harden stateDir ACLs rather than pre-creating with default ACLs.
	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" && cfg.IsolateStateInRuntimeDir {
		stateDir = filepath.Join(rtDir, "state")
	}
	if stateDir == "" {
		cfgDir, uErr := os.UserConfigDir()
		if uErr != nil || strings.TrimSpace(cfgDir) == "" {
			if ownRT {
				_ = os.RemoveAll(rtDir)
			}
			return nil, fmt.Errorf("launcher: cannot resolve durable user config directory: %w", uErr)
		}
		stateDir = filepath.Join(cfgDir, "DiveMakeup", "state")
	}
	if runtime.GOOS != "windows" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			if ownRT {
				_ = os.RemoveAll(rtDir)
			}
			return nil, fmt.Errorf("launcher: mkdir state dir: %w", err)
		}
	}

	guard, err := newChildGuard()
	if err != nil {
		if ownRT {
			_ = os.RemoveAll(rtDir)
		}
		return nil, err
	}

	notesDataDir := strings.TrimSpace(cfg.NotesDataDir)
	if notesDataDir == "" {
		if cp := strings.TrimSpace(cfg.ConfigPath); cp != "" {
			notesDataDir = filepath.Dir(cp)
		} else if !cfg.IsolateStateInRuntimeDir && strings.TrimSpace(cfg.StateDir) == "" {
			if defCfgPath, defErr := config.DefaultConfigPath(); defErr == nil && strings.TrimSpace(defCfgPath) != "" {
				notesDataDir = filepath.Dir(defCfgPath)
			}
		}
	}

	o := &Orchestrator{
		cfg:           cfg,
		configPath:    strings.TrimSpace(cfg.ConfigPath),
		bins:          bins,
		launcherBin:   launcherBin,
		runtimeDir:    rtDir,
		ownRuntimeDir: ownRT,
		stateDir:      stateDir,
		notesDataDir:  notesDataDir,
		controlSocket: controlSock,
		brokerSocket:  brokerSock,
		dbPath:        filepath.Join(stateDir, "divemakeup.db"),
		logger:        logger,
		guard:         guard,
		controlAuth:   ipc.NewAuthenticator(30 * time.Second),
		localLLM:      NewLocalLLMManager(localLLMBinDir, filepath.Join(stateDir, "local-llm"), guard, logger),
		localSTT:      NewLocalSTTManager(filepath.Join(stateDir, "local-stt"), guard, logger),
		pkce:          newPKCEHost(logger),
		secrets:       cfg.Secrets,
		mode:          "tutor",
		approvalTier:  string(config.ApprovalPolicyStandard),
		mcpProcs:      make(map[*managedProc]struct{}),
	}
	o.localLLM.SetLauncherBinary(launcherBin)

	srv, err := ipc.NewServer(ipc.ServerConfig{
		SocketPath:    controlSock,
		Authenticator: o.controlAuth,
		PeerInspector: cfg.PeerInspector,
		Handler:       o.handleControlIPC,
		OnDisconnect: func(vp ipc.VerifiedPrincipal) {
			o.controlAuth.RevokePrincipal(vp.PrincipalID)
			if vp.Role == domain.RoleUI {
				o.handleControlUIDisconnect(vp.PrincipalID)
			}
		},
	})
	if err != nil {
		_ = guard.Close()
		if ownRT {
			_ = os.RemoveAll(rtDir)
		}
		return nil, fmt.Errorf("launcher: start control IPC server: %w", err)
	}
	o.controlSrv = srv
	return o, nil
}

// Binaries returns the verified sibling executable paths.
func (o *Orchestrator) Binaries() SiblingBinaries { return o.bins }

// ControlSocketPath returns dive-launcher's local RoleUI control socket path.
func (o *Orchestrator) ControlSocketPath() string { return o.controlSocket }

func (o *Orchestrator) launcherExePath() string {
	if p := strings.TrimSpace(o.launcherBin); p != "" {
		return p
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
			return filepath.Clean(resolved)
		}
		return filepath.Clean(exe)
	}
	return ""
}

// BrokerSocketPath returns the short socket path used when dive-broker is active.
func (o *Orchestrator) BrokerSocketPath() string { return o.brokerSocket }

// HostedBroker returns the active in-process HostedBroker, or nil when controlled execution is inactive.
func (o *Orchestrator) HostedBroker() *brokerhost.HostedBroker {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hostedBroker
}

// SetSecretStore attaches or replaces the OS SecretStore used for zero-secret PKCE key persistence.
func (o *Orchestrator) SetSecretStore(s config.SecretStore) {
	o.mu.Lock()
	o.secrets = s
	o.mu.Unlock()
}

func (o *Orchestrator) secretStore() config.SecretStore {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.secrets
}

// SubmitApprovalInProcess submits an approval decision directly to the active in-process broker.
func (o *Orchestrator) SubmitApprovalInProcess(ctx context.Context, sub broker.ApprovalSubmission) (domain.ActionResult, error) {
	hb := o.HostedBroker()
	if hb == nil {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: "broker is not active"}, errors.New("launcher: broker is not active")
	}
	return hb.SubmitApprovalInProcess(ctx, sub)
}

func (o *Orchestrator) approvalPIDLocked() int {
	if o.fallbackApprovalProc != nil {
		if pid := o.fallbackApprovalProc.pid(); pid > 0 {
			return pid
		}
	}
	if o.cfg.InProcessApproval != nil && o.hostedBroker != nil && o.mode == "controlled_exec" {
		return os.Getpid()
	}
	return 0
}

// Mode reports the current launcher mode ("tutor", "starting", "controlled_exec", "stopping", or "failed").
func (o *Orchestrator) Mode() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.mode
}

func extractConfigPathFromArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "-config" || a == "--config" {
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1])
			}
			return ""
		}
		if strings.HasPrefix(a, "-config=") {
			return strings.TrimSpace(strings.TrimPrefix(a, "-config="))
		}
		if strings.HasPrefix(a, "--config=") {
			return strings.TrimSpace(strings.TrimPrefix(a, "--config="))
		}
	}
	return ""
}

func formatExcludePIDsArg(pids ...int) string {
	out := make([]string, 0, len(pids))
	seen := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, exists := seen[pid]; exists {
			continue
		}
		seen[pid] = struct{}{}
		out = append(out, strconv.Itoa(pid))
	}
	return strings.Join(out, ",")
}

func normalizeExecApprovalTier(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(config.ApprovalPolicyFullAuto):
		return string(config.ApprovalPolicyFullAuto), nil
	case string(config.ApprovalPolicyRelaxedSafe):
		return string(config.ApprovalPolicyRelaxedSafe), nil
	case string(config.ApprovalPolicyStandard):
		return string(config.ApprovalPolicyStandard), nil
	case string(config.ApprovalPolicyStrict):
		return string(config.ApprovalPolicyStrict), nil
	default:
		return "", fmt.Errorf("launcher: unsupported approval tier %q (allowed: full_auto, relaxed_safe, standard, strict)", raw)
	}
}

func (o *Orchestrator) configuredUILang() string {
	o.mu.Lock()
	cfgPath := strings.TrimSpace(o.configPath)
	o.mu.Unlock()
	cs, err := config.NewStore(cfgPath)
	if err != nil {
		return ""
	}
	res, err := cs.Load()
	if err != nil {
		return ""
	}
	norm := config.NormalizeLanguageCode(res.Config.UI.Language)
	if norm == "" || norm == "system" || norm == "auto" {
		return ""
	}
	return norm
}

func (o *Orchestrator) configuredPlannerRuntimeArgs() (conversationMode, reflectMode string, maxPrefixImages int) {
	conversationMode = config.PlannerConversationPrefixCache
	reflectMode = config.PlannerReflectSmart
	maxPrefixImages = config.DefaultPlannerMaxInPrefixImages

	o.mu.Lock()
	cfgPath := strings.TrimSpace(o.configPath)
	o.mu.Unlock()
	cs, err := config.NewStore(cfgPath)
	if err != nil {
		return conversationMode, reflectMode, maxPrefixImages
	}
	if _, statErr := os.Stat(cs.Path()); statErr != nil {
		return conversationMode, reflectMode, maxPrefixImages
	}
	res, err := cs.Load()
	if err != nil {
		return conversationMode, reflectMode, maxPrefixImages
	}
	return res.Config.Planner.EffectiveConversationMode(),
		res.Config.Planner.EffectiveReflectMode(),
		res.Config.Planner.EffectiveMaxInPrefixImages()
}

func buildExecTaskArgs(
	params execTaskLaunchParams,
	customConfigPath, uiLang, conversationMode, reflectMode string,
	maxPrefixImages int,
	exclCSV string,
) []string {
	args := []string{
		"-stdin-bootstrap",
		"-classic-task-id", params.taskID,
		"-classic-share-mode", params.shareMode,
		"-classic-max-steps", strconv.Itoa(params.maxSteps),
	}
	if strings.TrimSpace(conversationMode) != "" {
		args = append(args, "-classic-conversation-mode", strings.TrimSpace(conversationMode))
	}
	if strings.TrimSpace(reflectMode) != "" {
		args = append(args, "-classic-reflect-mode", strings.TrimSpace(reflectMode))
	}
	if maxPrefixImages > 0 {
		args = append(args, "-classic-max-prefix-images", strconv.Itoa(maxPrefixImages))
	}
	if params.resumeCheckpointPath != "" {
		args = append(args, "-classic-resume-checkpoint", params.resumeCheckpointPath)
	}
	if customConfigPath != "" {
		args = append(args, "-config", customConfigPath)
	}
	if strings.TrimSpace(uiLang) != "" {
		args = append(args, "-classic-ui-lang", strings.TrimSpace(uiLang))
	}
	if len(params.displayIDs) > 0 {
		args = append(args, "-classic-display-ids", strings.Join(params.displayIDs, ","))
	}
	if exclCSV != "" {
		args = append(args, "-classic-exclude-pids", exclCSV)
	}
	return args
}

func (o *Orchestrator) currentMode() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.mode
}
