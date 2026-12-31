package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/mcphost"
	"github.com/web-casa/divemakeup/internal/mcpserver"
	"github.com/web-casa/divemakeup/internal/platform"
)

// StartTutorUI spawns the read-only UI executable as a subprocess fallback (used only when
// Config.InProcessUIRunner is nil) and delivers its RoleUI control ticket via a pointer file.
func (o *Orchestrator) StartTutorUI(uiArgs []string) (*managedProc, error) {
	if cfgFromArgs := extractConfigPathFromArgs(uiArgs); cfgFromArgs != "" {
		o.mu.Lock()
		if o.configPath == "" {
			o.configPath = cfgFromArgs
		}
		o.mu.Unlock()
	}
	uiExe := o.launcherExePath()
	if strings.TrimSpace(o.cfg.LauncherBinary) == "" && strings.TrimSpace(o.cfg.BinDir) != "" {
		resolved, err := ResolveUnifiedBinary(o.bins.Dir)
		if err != nil {
			return nil, err
		}
		uiExe = resolved
	} else {
		fi, err := os.Lstat(uiExe)
		if err != nil {
			return nil, fmt.Errorf("launcher: stat UI executable: %w", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil, errors.New("launcher: UI executable must be a regular non-symlink file")
		}
	}
	ptrPath := filepath.Join(o.runtimeDir, fmt.Sprintf("ui-%d.ptr", o.ticketSeq.Add(1)))
	args := make([]string, 0, len(uiArgs)+3)
	args = append(args, "--internal-ui", "-launcher-ticket-pointer", ptrPath)
	args = append(args, uiArgs...)

	cmd := exec.Command(uiExe, args...)
	env := replaceOrAppendEnv(os.Environ(), config.LocalLLMTokenFileEnv, o.localLLM.TokenFilePath())
	if desktopHint := resolveLinuxDesktopFileHint(env); desktopHint != "" {
		env = replaceOrAppendEnv(env, "BAMF_DESKTOP_FILE_HINT", desktopHint)
	}
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = platform.NewSafeStderrWriter(os.Stderr)
	mp, err := startManaged(cmd)
	if err != nil {
		return nil, fmt.Errorf("launcher: start dive UI: %w", err)
	}
	pid := mp.pid()
	if err := o.guard.Attach(pid); err != nil {
		mp.stopBounded(2 * time.Second)
		return nil, fmt.Errorf("launcher: attach dive UI to process guard failed: %w", err)
	}

	ticketPath, err := o.ProvisionControlUITicket(pid, uiExe)
	if err != nil {
		mp.stopBounded(2 * time.Second)
		return nil, err
	}
	if err := ipc.WriteTicketPointerExclusive(ptrPath, ticketPath); err != nil {
		_ = os.Remove(ticketPath)
		mp.stopBounded(2 * time.Second)
		return nil, err
	}

	o.mu.Lock()
	o.uiProc = mp
	o.uiPID = pid
	o.mu.Unlock()
	o.logger.Info("launched read-only Tutor UI (dive)", "pid", pid)
	return mp, nil
}

// RunUI starts cmd/dive in read-only Tutor mode, optionally enables controlled execution if
// initialConsent is explicitly true, and waits until either cmd/dive exits or ctx is cancelled.
func (o *Orchestrator) RunUI(ctx context.Context, uiArgs []string, initialConsent bool) error {
	return o.RunUIWithOptions(ctx, uiArgs, initialConsent, "")
}

// RunUIWithOptions starts the read-only Tutor UI (in-process via Config.InProcessUIRunner on the
// calling/OS main thread when configured, or via StartTutorUI subprocess fallback otherwise),
// validating and storing initialTier even when initialConsent is false. When initialConsent is true
// on a build that supports controlled execution, autoStarting and initialTier are published BEFORE
// starting the UI so its first Status() call observes "starting" immediately.
func (o *Orchestrator) RunUIWithOptions(ctx context.Context, uiArgs []string, initialConsent bool, initialTier string) error {
	if cfgFromArgs := extractConfigPathFromArgs(uiArgs); cfgFromArgs != "" {
		o.mu.Lock()
		if o.configPath == "" {
			o.configPath = cfgFromArgs
		}
		o.mu.Unlock()
	}

	tier := string(config.ApprovalPolicyStandard)
	tierOK := true
	if strings.TrimSpace(initialTier) != "" {
		normTier, normErr := normalizeExecApprovalTier(initialTier)
		if normErr != nil {
			o.logger.Warn("invalid initial approval tier; staying in read-only tutor mode", "err", normErr)
			tierOK = false
		} else {
			tier = normTier
		}
	}

	shouldAutoStart := initialConsent && tierOK && !buildflags.DisableControlledExecution
	var (
		autoCtx    context.Context
		autoCancel context.CancelFunc
	)
	o.mu.Lock()
	if !o.closed {
		o.approvalTier = tier
		if shouldAutoStart {
			autoCtx, autoCancel = context.WithCancel(ctx)
			o.autoStarting = true
			o.autoStartCancel = autoCancel
		}
	} else {
		shouldAutoStart = false
	}
	o.mu.Unlock()

	launchAutoStart := func() {
		if !shouldAutoStart {
			return
		}
		o.mu.Lock()
		if o.closed || o.autoStartCancel == nil {
			o.autoStarting = false
			o.autoStartCancel = nil
			o.mu.Unlock()
			if autoCancel != nil {
				autoCancel()
			}
			return
		}
		o.autoStartWG.Add(1)
		o.mu.Unlock()
		go func() {
			defer o.autoStartWG.Done()
			defer func() {
				autoCancel()
				o.mu.Lock()
				o.autoStarting = false
				o.autoStartCancel = nil
				o.mu.Unlock()
			}()
			if _, err := o.EnableExecutionWithTier(autoCtx, true, tier); err != nil {
				o.logger.Warn("initial execution plane startup failed; staying in read-only tutor mode", "err", err)
			}
		}()
	}

	if o.cfg.InProcessUIRunner != nil {
		ticketPath, err := o.ProvisionControlUITicket(os.Getpid(), o.launcherExePath())
		if err != nil {
			if autoCancel != nil {
				o.mu.Lock()
				o.autoStarting = false
				o.autoStartCancel = nil
				o.mu.Unlock()
				autoCancel()
			}
			return err
		}
		o.mu.Lock()
		o.uiPID = os.Getpid()
		o.mu.Unlock()

		launchAutoStart()

		uiErr := o.cfg.InProcessUIRunner(ctx, InProcessUIStart{
			Args:               uiArgs,
			LauncherTicketPath: ticketPath,
			ControlSocketPath:  o.controlSocket,
		})
		_ = os.Remove(ticketPath)
		closeErr := o.Close(context.Background())
		if uiErr != nil {
			return uiErr
		}
		return closeErr
	}

	uiProc, err := o.StartTutorUI(uiArgs)
	if err != nil {
		if autoCancel != nil {
			o.mu.Lock()
			o.autoStarting = false
			o.autoStartCancel = nil
			o.mu.Unlock()
			autoCancel()
		}
		return err
	}
	launchAutoStart()
	select {
	case <-ctx.Done():
		return o.Close(context.Background())
	case <-uiProc.done:
		waitErr := uiProc.waitErr
		closeErr := o.Close(context.Background())
		if waitErr != nil {
			return waitErr
		}
		return closeErr
	}
}

// EnableExecution starts the controlled-execution plane (dive-broker via inherited stdin pipe
// bootstrap, dive-supervisor outside Windows Job Object, and persistent cmd/dive-approval)
// ONLY when consentAck is explicitly true (ADR-0004 fail-closed, serialized under opMu — Codex P1-07).
func (o *Orchestrator) EnableExecution(ctx context.Context, consentAck bool) (ExecutionStatus, error) {
	if buildflags.DisableControlledExecution {
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: controlled execution is disabled on this build")
	}
	if !consentAck {
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: explicit user consent required to enable controlled execution")
	}

	o.opMu.Lock()
	defer o.opMu.Unlock()
	o.mu.Lock()
	tier := o.approvalTier
	o.mu.Unlock()
	if strings.TrimSpace(tier) == "" {
		tier = string(config.ApprovalPolicyStandard)
	}
	return o.enableExecutionLocked(ctx, tier)
}

// EnableExecutionWithTier starts the controlled-execution plane with an explicitly validated
// approval tier ("relaxed_safe", "standard", or "strict").
func (o *Orchestrator) EnableExecutionWithTier(ctx context.Context, consentAck bool, tier string) (ExecutionStatus, error) {
	if buildflags.DisableControlledExecution {
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: controlled execution is disabled on this build")
	}
	if !consentAck {
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: explicit user consent required to enable controlled execution")
	}
	normTier, err := normalizeExecApprovalTier(tier)
	if err != nil {
		return ExecutionStatus{Mode: "tutor"}, err
	}

	o.opMu.Lock()
	defer o.opMu.Unlock()
	return o.enableExecutionLocked(ctx, normTier)
}

func (o *Orchestrator) enableExecutionLocked(ctx context.Context, tier string) (ExecutionStatus, error) {
	if buildflags.DisableControlledExecution {
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: controlled execution is disabled on this build")
	}
	normTier, err := normalizeExecApprovalTier(tier)
	if err != nil {
		return ExecutionStatus{Mode: "tutor"}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionStatus{Mode: "tutor"}, err
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: orchestrator closed")
	}
	if o.mode == "failed" {
		errMsg := o.lastErr
		o.mu.Unlock()
		return ExecutionStatus{Mode: "failed"}, fmt.Errorf("launcher: execution plane locked after unconfirmed cleanup (%s)", errMsg)
	}
	if o.mode == "controlled_exec" && o.hostedBroker != nil {
		hb := o.hostedBroker
		appPID := o.approvalPIDLocked()
		activeTier := o.approvalTier
		if activeTier == "" {
			activeTier = string(config.ApprovalPolicyStandard)
		}
		o.mu.Unlock()
		// Always push/confirm normTier against the live broker because the approval UI may mutate
		// the broker mode externally (e.g. standard -> full_auto -> read_only) without updating o.approvalTier.
		o.tierMu.Lock()
		confirmedTier, swErr := o.setLiveBrokerTier(ctx, hb, normTier)
		o.tierMu.Unlock()
		if swErr != nil {
			return ExecutionStatus{
				Mode:         "controlled_exec",
				BrokerReady:  true,
				ApprovalPID:  appPID,
				ApprovalTier: activeTier,
				Epoch:        hb.Epochs().Current(),
			}, swErr
		}
		return ExecutionStatus{
			Mode:         "controlled_exec",
			BrokerReady:  true,
			ApprovalPID:  appPID,
			ApprovalTier: confirmedTier,
			Epoch:        hb.Epochs().Current(),
		}, nil
	}
	o.transitionGen++
	myGen := o.transitionGen
	o.mode = "starting"
	o.autoStarting = false
	o.lastErrCode = ""
	brokerCustomCfg := strings.TrimSpace(o.configPath)
	o.mu.Unlock()

	launcherBin := o.launcherExePath()
	fi, err := os.Lstat(launcherBin)
	if err != nil {
		errCode := classifyBrokerExitCause(err.Error())
		o.setModeIfGen(myGen, "tutor", "", errCode)
		return ExecutionStatus{Mode: "tutor"}, fmt.Errorf("launcher: stat unified binary: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		o.setModeIfGen(myGen, "tutor", "", "")
		return ExecutionStatus{Mode: "tutor"}, errors.New("launcher: unified binary must be a regular non-symlink file")
	}
	if resolved, rErr := filepath.EvalSymlinks(launcherBin); rErr == nil && resolved != "" {
		launcherBin = filepath.Clean(resolved)
	}

	// Fresh unpredictable session ID + session-scoped ledger file so old supervisors can NEVER
	// interfere with or delete a newer session's ledger snapshot (Codex P1-14).
	sessSuffix, err := randHex12()
	if err != nil {
		o.setModeIfGen(myGen, "tutor", "", "")
		return ExecutionStatus{Mode: "tutor"}, fmt.Errorf("launcher: CSPRNG session ID: %w", err)
	}
	sessionID := "dive-" + sessSuffix
	if strings.TrimSpace(o.cfg.SessionID) != "" {
		sessionID = o.cfg.SessionID + "-" + sessSuffix[:8]
	}
	ledgerPath := filepath.Join(o.stateDir, fmt.Sprintf("ledger-%s.json", sessionID))

	// Wait for any prior HostedBroker shutdown to release its SQLite flock before reopening the DB.
	o.mu.Lock()
	prevHB := o.lastHostedBroker
	o.mu.Unlock()
	if prevHB != nil {
		waitCtx, waitCancel := context.WithTimeout(ctx, gracefulExitTimeout)
		select {
		case <-prevHB.CloseDone():
			waitCancel()
			o.mu.Lock()
			if o.lastHostedBroker == prevHB {
				o.lastHostedBroker = nil
			}
			o.mu.Unlock()
		case <-waitCtx.Done():
			waitCancel()
			o.setModeIfGen(myGen, "tutor", "", "")
			return ExecutionStatus{Mode: "tutor"}, fmt.Errorf("launcher: previous brokerhost shutdown still in progress: %w", waitCtx.Err())
		}
	}

	// Clean any stale broker socket or tickets before starting fresh broker.
	_ = os.Remove(o.brokerSocket)
	_ = os.RemoveAll(filepath.Join(o.runtimeDir, "t"))

	fbCtx, fbCancel := context.WithCancel(context.Background())
	o.mu.Lock()
	o.fallbackApprovalCancel = fbCancel
	o.mu.Unlock()

	var (
		hb      *brokerhost.HostedBroker
		supMP   *managedProc
		hbRef   atomic.Pointer[brokerhost.HostedBroker]
		errCode string
	)
	rollbackLocal := func(cause error) (ExecutionStatus, error) {
		fbCancel()
		o.fallbackApprovalMu.Lock()
		o.mu.Lock()
		appMP := o.fallbackApprovalProc
		o.fallbackApprovalProc = nil
		if o.fallbackApprovalCancel != nil {
			o.fallbackApprovalCancel = nil
		}
		o.mu.Unlock()
		o.fallbackApprovalMu.Unlock()
		if appMP != nil {
			appMP.stopBounded(defaultChildStopGrace)
		}
		if hb != nil {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), gracefulExitTimeout)
			if closeErr := hb.Close(closeCtx); closeErr != nil {
				o.mu.Lock()
				o.lastHostedBroker = hb
				o.mu.Unlock()
			}
			closeCancel()
		}
		if supMP != nil {
			if exited, _ := supMP.waitTimeout(2 * time.Second); !exited {
				supMP.stopBounded(defaultChildStopGrace)
			}
		}
		_ = os.RemoveAll(filepath.Join(o.runtimeDir, "t"))
		_ = os.Remove(o.brokerSocket)
		if cause != nil {
			if detected := classifyBrokerExitCause(cause.Error()); detected != "" {
				errCode = detected
			}
		}
		if errCode != "" && cause != nil && !strings.Contains(strings.ToLower(cause.Error()), errCode) {
			cause = fmt.Errorf("%w (%s)", cause, errCode)
		}
		o.setModeIfGen(myGen, "tutor", "", errCode)
		return ExecutionStatus{Mode: "tutor"}, cause
	}

	var fallbackSink func(broker.ApprovalPrompt)
	if o.cfg.InProcessApproval == nil {
		fallbackSink = func(prompt broker.ApprovalPrompt) {
			liveHB := hbRef.Load()
			if liveHB == nil {
				return
			}
			go o.dispatchFallbackApprovalChallenge(fbCtx, myGen, liveHB, launcherBin, prompt)
		}
	}

	// 1. Start in-process HostedBroker (SQLite WAL store, observer, takeover watcher, IPC daemon).
	hb, err = brokerhost.Start(context.Background(), brokerhost.HostedConfig{
		SocketPath:                  o.brokerSocket,
		DBPath:                      o.dbPath,
		NotesDataDir:                o.notesDataDir,
		SessionID:                   sessionID,
		LedgerSnapshotPath:          ledgerPath,
		ConfigPath:                  brokerCustomCfg,
		ApprovalTier:                normTier,
		AllowedBinDir:               filepath.Dir(launcherBin),
		TicketDir:                   filepath.Join(o.runtimeDir, "t"),
		RuntimeDir:                  o.runtimeDir,
		ExcludePIDs:                 []int{os.Getpid()},
		RequireHealthyTakeover:      o.cfg.RequireHealthyTakeover,
		InProcessApproval:           o.cfg.InProcessApproval,
		OnApprovalChallengeFallback: fallbackSink,
		OnHardTakeover:              o.cancelActiveExecJobOnHardTakeover,
		CurrentLangFn:               o.configuredUILang,
		Logger:                      o.logger,
	})
	if err != nil {
		return rollbackLocal(fmt.Errorf("launcher: start in-process brokerhost: %w", err))
	}
	hbRef.Store(hb)
	hb.SetUIPID(os.Getpid())

	// 2. Spawn lightweight crash-recovery watchdog via unified binary (NOT in Windows Job Object!).
	supCmd := exec.Command(launcherBin,
		"--internal-supervisor",
		"-ledger-snapshot", ledgerPath,
		"-session-id", sessionID,
		"-ticket-stdin",
	)
	configureBackgroundCmd(supCmd)
	supCmd.Stderr = platform.NewSafeStderrWriter(os.Stderr)
	supStdin, err := supCmd.StdinPipe()
	if err != nil {
		return rollbackLocal(fmt.Errorf("launcher: supervisor stdin pipe: %w", err))
	}
	supMP, err = startManaged(supCmd)
	if err != nil {
		_ = supStdin.Close()
		return rollbackLocal(fmt.Errorf("launcher: start --internal-supervisor: %w", err))
	}

	provCtx, provCancel := context.WithTimeout(ctx, 5*time.Second)
	supProv, err := hb.ProvisionPeer(provCtx, domain.RoleSupervisor, supMP.pid(), launcherBin)
	provCancel()
	if err != nil {
		_ = supStdin.Close()
		return rollbackLocal(fmt.Errorf("launcher: provision supervisor peer: %w", err))
	}
	_, wErr := io.WriteString(supStdin, supProv.TicketPath+"\n")
	cErr := supStdin.Close()
	if wErr != nil || cErr != nil {
		return rollbackLocal(fmt.Errorf("launcher: deliver supervisor ticket path: %w", errors.Join(wErr, cErr)))
	}

	// 3. Wait until in-process approval (when configured), takeover monitor health (when required),
	//    and the supervisor watchdog are ready. Headless fallback approval spawns lazily on demand.
	readyCtx, readyCancel := context.WithTimeout(ctx, execReadyTimeout)
	defer readyCancel()
	if err := o.waitForHostedExecutionReady(readyCtx, hb, supMP); err != nil {
		return rollbackLocal(err)
	}

	// Apply any approval tier changes requested while startup was in flight before exposing controlled_exec.
	appliedTier := string(hb.Broker().ApprovalTier())
	if appliedTier == "" {
		appliedTier = normTier
	}
	const maxPendingTierApplies = 16
	var committed bool
	for range maxPendingTierApplies {
		o.mu.Lock()
		pending := o.pendingTier
		if pending == "" {
			o.activeSession = sessionID
			o.hostedBroker = hb
			o.supervisorProc = supMP
			o.approvalTier = appliedTier
			o.pendingTier = ""
			o.lastErr = ""
			o.lastErrCode = ""
			o.mode = "controlled_exec"
			o.mu.Unlock()
			committed = true
			break
		}
		o.pendingTier = ""
		o.mu.Unlock()

		if pending == appliedTier {
			continue
		}
		o.tierMu.Lock()
		confirmedTier, swErr := o.setLiveBrokerTier(ctx, hb, pending)
		o.tierMu.Unlock()
		if swErr != nil {
			return rollbackLocal(fmt.Errorf("launcher: apply pending approval tier %q: %w", pending, swErr))
		}
		appliedTier = confirmedTier
	}
	if !committed {
		return rollbackLocal(errors.New("launcher: exceeded pending approval tier updates during startup"))
	}

	if o.cfg.OnExecutionReady != nil {
		o.cfg.OnExecutionReady(hb)
	}

	go o.watchHostedExecution(myGen, hb, supMP)

	appPID := 0
	if o.cfg.InProcessApproval != nil {
		appPID = os.Getpid()
	}
	epoch := hb.Epochs().Current()
	o.logger.Info("controlled execution plane ready (in-process brokerhost)",
		"session", sessionID,
		"supervisor_pid", supMP.pid(),
		"approval_tier", appliedTier,
		"inprocess_approval", o.cfg.InProcessApproval != nil,
		"epoch", epoch,
	)
	return ExecutionStatus{
		Mode:         "controlled_exec",
		BrokerReady:  true,
		ApprovalPID:  appPID,
		ApprovalTier: appliedTier,
		Epoch:        epoch,
	}, nil
}

func validateFallbackApprovalBinary(approvalBin, launcherBin string) (string, error) {
	approvalBin = strings.TrimSpace(approvalBin)
	if approvalBin == "" {
		return "", errors.New("empty approval binary path")
	}
	resolvedApproval, err := filepath.EvalSymlinks(approvalBin)
	if err != nil {
		return "", fmt.Errorf("resolve approval binary symlinks: %w", err)
	}
	resolvedApproval = filepath.Clean(resolvedApproval)
	fi, err := os.Stat(resolvedApproval)
	if err != nil {
		return "", fmt.Errorf("stat approval binary: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("approval binary is not a regular file")
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
		return "", errors.New("approval binary is not executable")
	}
	base := filepath.Base(resolvedApproval)
	var validBase bool
	if runtime.GOOS == "windows" {
		validBase = strings.EqualFold(base, "dive-launcher.exe") || strings.EqualFold(base, "dive-approval.exe")
	} else {
		validBase = base == "dive-launcher" || base == "dive-approval"
	}
	if !validBase {
		return "", fmt.Errorf("unexpected approval binary basename %q", base)
	}
	if trimmedLauncher := strings.TrimSpace(launcherBin); trimmedLauncher != "" {
		resolvedLauncher, err := filepath.EvalSymlinks(trimmedLauncher)
		if err != nil {
			return "", fmt.Errorf("resolve launcher binary symlinks: %w", err)
		}
		if !sameLauncherDir(filepath.Dir(resolvedApproval), filepath.Dir(filepath.Clean(resolvedLauncher))) {
			return "", errors.New("approval binary directory does not match launcher directory")
		}
	}
	return resolvedApproval, nil
}

func (o *Orchestrator) dispatchFallbackApprovalChallenge(
	ctx context.Context,
	gen uint64,
	hb *brokerhost.HostedBroker,
	launcherBin string,
	prompt broker.ApprovalPrompt,
) {
	o.fallbackApprovalMu.Lock()
	defer o.fallbackApprovalMu.Unlock()

	o.mu.Lock()
	stale := o.closed || o.transitionGen != gen || hb.Broker().IsDraining()
	appMP := o.fallbackApprovalProc
	o.mu.Unlock()
	if stale || ctx.Err() != nil {
		return
	}

	srv := hb.Daemon()
	if srv == nil || srv.Server() == nil {
		hb.Broker().FailPendingChallenges("ipc server unavailable for fallback approval")
		return
	}

	if appMP == nil || appMP.exited() || !srv.Server().ApprovalConnected() {
		if appMP != nil && !appMP.exited() {
			appMP.stopBounded(1 * time.Second)
		}
		approvalBin := strings.TrimSpace(o.cfg.ApprovalFallbackBin)
		if approvalBin == "" {
			approvalBin = launcherBin
		}
		resolvedApproval, err := validateFallbackApprovalBinary(approvalBin, launcherBin)
		if err != nil {
			o.logger.Warn("launcher: rejected untrusted fallback approval binary", "err", err)
			hb.Broker().FailPendingChallenges("untrusted fallback approval binary")
			return
		}
		approvalBin = resolvedApproval
		appCmd := exec.Command(approvalBin, "--internal-approval", "-ticket-stdin")
		if uiLang := o.configuredUILang(); uiLang != "" {
			appCmd.Env = replaceOrAppendEnv(os.Environ(), "DIVE_LANG", uiLang)
		}
		appCmd.Stderr = platform.NewSafeStderrWriter(os.Stderr)
		appStdin, err := appCmd.StdinPipe()
		if err != nil {
			hb.Broker().FailPendingChallenges("fallback approval stdin pipe failed")
			return
		}
		newMP, err := startManaged(appCmd)
		if err != nil {
			_ = appStdin.Close()
			o.logger.Warn("launcher: start fallback --internal-approval failed", "err", err)
			hb.Broker().FailPendingChallenges("fallback approval UI start failed")
			return
		}
		if err := o.guard.Attach(newMP.pid()); err != nil {
			_ = appStdin.Close()
			newMP.stopBounded(1 * time.Second)
			hb.Broker().FailPendingChallenges("fallback approval guard attach failed")
			return
		}
		provCtx, provCancel := context.WithTimeout(ctx, 5*time.Second)
		appProv, err := hb.ProvisionPeer(provCtx, domain.RoleApproval, newMP.pid(), approvalBin)
		provCancel()
		if err != nil {
			_ = appStdin.Close()
			newMP.stopBounded(1 * time.Second)
			hb.Broker().FailPendingChallenges("fallback approval peer provisioning failed")
			return
		}
		_, wErr := io.WriteString(appStdin, appProv.TicketPath+"\n")
		cErr := appStdin.Close()
		if wErr != nil || cErr != nil {
			newMP.stopBounded(1 * time.Second)
			hb.Broker().FailPendingChallenges("fallback approval ticket delivery failed")
			return
		}
		o.mu.Lock()
		o.fallbackApprovalProc = newMP
		o.mu.Unlock()
		appMP = newMP

		waitCtx, waitCancel := context.WithTimeout(ctx, execReadyTimeout)
		defer waitCancel()
		for !srv.Server().ApprovalConnected() {
			select {
			case <-appMP.done:
				o.mu.Lock()
				if o.fallbackApprovalProc == appMP {
					o.fallbackApprovalProc = nil
				}
				o.mu.Unlock()
				hb.Broker().FailPendingChallenges("fallback approval UI exited before connecting")
				return
			case <-waitCtx.Done():
				appMP.stopBounded(1 * time.Second)
				o.mu.Lock()
				if o.fallbackApprovalProc == appMP {
					o.fallbackApprovalProc = nil
				}
				o.mu.Unlock()
				hb.Broker().FailPendingChallenges("fallback approval UI connection timed out")
				return
			case <-time.After(40 * time.Millisecond):
			}
		}
	}

	payload := ipc.ApprovalChallengePayload{
		ChallengeID:          prompt.ChallengeID,
		ChallengeNonce:       prompt.ChallengeNonce,
		SessionID:            prompt.SessionID,
		Epoch:                prompt.Epoch,
		PrincipalID:          prompt.PrincipalID,
		PrincipalRole:        prompt.PrincipalRole,
		ActionID:             prompt.ActionID,
		ActionDigest:         prompt.ActionDigest,
		ActionKind:           prompt.ActionKind,
		ActionTarget:         prompt.ActionTarget,
		ProposerNote:         prompt.ProposerNote,
		TargetWindowID:       prompt.TargetWindowID,
		TargetAppID:          prompt.TargetAppID,
		TargetTitle:          prompt.TargetTitle,
		TargetX:              prompt.TargetX,
		TargetY:              prompt.TargetY,
		HasTarget:            prompt.HasTarget,
		PolicyRevision:       prompt.PolicyRevision,
		EffectiveRisk:        prompt.EffectiveRisk,
		NeedsHand:            prompt.NeedsHand,
		TypedEcho:            prompt.TypedEcho,
		SensitiveRedacted:    prompt.SensitiveRedacted,
		RequireScrollConfirm: prompt.RequireScrollConfirm,
		Summary:              prompt.Summary,
		Lang:                 prompt.Lang,
		CurrentSafetyMode:    prompt.CurrentSafetyMode,
		ExpiresAtUnix:        prompt.ExpiresAt.UTC().UnixMilli(),
	}
	if err := srv.Server().PushApprovalChallenge(payload); err != nil {
		hb.Broker().FailPendingChallenges("approval push delivery failed")
	}
}

func (o *Orchestrator) setModeIfGen(gen uint64, mode, errMsg, errCode string) {
	o.mu.Lock()
	if o.transitionGen == gen {
		if o.pendingTier != "" {
			o.approvalTier = o.pendingTier
			o.pendingTier = ""
		}
		o.mode = mode
		o.lastErr = errMsg
		o.lastErrCode = errCode
	}
	o.mu.Unlock()
}

func (o *Orchestrator) reconcileBrokerTier(hb *brokerhost.HostedBroker) {
	if hb == nil || hb.Broker() == nil {
		return
	}
	if actualTier, normErr := normalizeExecApprovalTier(string(hb.Broker().ApprovalTier())); normErr == nil {
		o.mu.Lock()
		if o.hostedBroker == hb {
			o.approvalTier = actualTier
		}
		o.mu.Unlock()
	}
}

func (o *Orchestrator) setLiveBrokerTier(_ context.Context, hb *brokerhost.HostedBroker, tier string) (string, error) {
	o.mu.Lock()
	reqUIPID := o.uiPID
	o.mu.Unlock()
	confirmedRaw, err := hb.SetApprovalTier(tier)
	if err != nil {
		o.reconcileBrokerTier(hb)
		return "", fmt.Errorf("launcher: update broker approval tier: %w", err)
	}
	if reqUIPID > 0 {
		hb.SetUIPID(reqUIPID)
	}
	confirmedTier, normErr := normalizeExecApprovalTier(confirmedRaw)
	if normErr != nil {
		o.reconcileBrokerTier(hb)
		return "", fmt.Errorf("launcher: broker returned invalid approval tier confirmation: %w", normErr)
	}
	o.mu.Lock()
	if o.hostedBroker == hb {
		o.approvalTier = confirmedTier
	}
	o.mu.Unlock()
	return confirmedTier, nil
}

func (o *Orchestrator) watchHostedExecution(gen uint64, _ *brokerhost.HostedBroker, supMP *managedProc) {
	if supMP == nil {
		return
	}
	<-supMP.done
	exitErr := supMP.waitErr
	o.mu.Lock()
	stillCurrent := o.transitionGen == gen && o.mode == "controlled_exec" && !o.closed
	o.mu.Unlock()
	if !stillCurrent {
		return
	}
	const reason = "supervisor watchdog exited unexpectedly"
	o.logger.Warn("critical controlled-execution watchdog terminated; revoking execution plane fail-closed", "reason", reason, "err", exitErr)
	_ = o.disableExecutionIfGen(context.Background(), gen, reason)
}

func (o *Orchestrator) waitForHostedExecutionReady(ctx context.Context, hb *brokerhost.HostedBroker, supMP *managedProc) error {
	var supDone <-chan struct{}
	if supMP != nil {
		supDone = supMP.done
	}
	for {
		if supDone != nil {
			select {
			case <-supDone:
				return fmt.Errorf("launcher: --internal-supervisor exited before ready: %v", supMP.waitErr)
			default:
			}
		}
		approvalOK := o.cfg.InProcessApproval == nil || hb.VerifyApprovalReady()
		monitorOK := !o.cfg.RequireHealthyTakeover || (hb.Broker().IsTakeoverMonitorHealthy() && hb.Watcher() != nil && hb.Watcher().Healthy())
		supOK := supMP == nil || hb.Daemon() == nil || hb.Daemon().SupervisorConnected()
		if !hb.Broker().IsDraining() && approvalOK && monitorOK && supOK {
			return nil
		}
		select {
		case <-supDone:
			return fmt.Errorf("launcher: --internal-supervisor exited before ready: %v", supMP.waitErr)
		case <-ctx.Done():
			return fmt.Errorf("launcher: timed out waiting for execution readiness: %w (approval=%v monitor=%v supervisor=%v draining=%v)",
				ctx.Err(), approvalOK, monitorOK, supOK, hb.Broker().IsDraining())
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// DisableExecution performs serialized, ordered cross-platform shutdown of the controlled-execution plane:
// active tasks/MCP -> OnExecutionReady(nil) -> fallback approval UI -> HostedBroker close -> supervisor recovery.
func (o *Orchestrator) DisableExecution(ctx context.Context, reason string) error {
	o.opMu.Lock()
	defer o.opMu.Unlock()
	return o.disableExecutionLocked(ctx, 0, reason)
}

func (o *Orchestrator) disableExecutionIfGen(ctx context.Context, expectedGen uint64, reason string) error {
	o.opMu.Lock()
	defer o.opMu.Unlock()
	return o.disableExecutionLocked(ctx, expectedGen, reason)
}

func (o *Orchestrator) disableExecutionLocked(ctx context.Context, expectedGen uint64, reason string) error {
	o.mu.Lock()
	if expectedGen != 0 && o.transitionGen != expectedGen {
		o.mu.Unlock()
		return nil
	}
	o.transitionGen++
	myGen := o.transitionGen
	autoCancel := o.autoStartCancel
	o.autoStartCancel = nil
	o.autoStarting = false
	fbCancel := o.fallbackApprovalCancel
	o.fallbackApprovalCancel = nil
	hb := o.hostedBroker
	supMP := o.supervisorProc
	activeJob := o.activeExecJob
	if activeJob != nil {
		activeJob.markCancelled()
		if o.lastExecTask.jobID == activeJob.jobID {
			o.lastExecTask.state = "cancelled"
			o.lastExecTask.stage = ""
			o.lastExecTask.canResume = false
			o.lastExecTask.resumableTaskID = ""
			o.lastExecTask.summary = "Task cancelled"
			o.lastExecTask.detail = sanitizeLauncherText(reason, 240)
			o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
		}
	}
	mcps := make([]*managedProc, 0, len(o.mcpProcs))
	for mp := range o.mcpProcs {
		mcps = append(mcps, mp)
	}
	hadExec := hb != nil || supMP != nil || o.fallbackApprovalProc != nil
	if hb != nil {
		o.lastHostedBroker = hb
	}
	prevHB := o.lastHostedBroker
	o.hostedBroker = nil
	o.supervisorProc = nil
	o.mcpProcs = make(map[*managedProc]struct{})
	if hadExec {
		o.mode = "stopping"
	} else if o.mode != "failed" {
		o.mode = "tutor"
	}
	o.mu.Unlock()

	if autoCancel != nil {
		autoCancel()
	}
	if fbCancel != nil {
		fbCancel()
	}

	// Drain any in-flight fallback approval spawn and capture the live subprocess if any.
	o.fallbackApprovalMu.Lock()
	o.mu.Lock()
	appMP := o.fallbackApprovalProc
	o.fallbackApprovalProc = nil
	o.mu.Unlock()
	o.fallbackApprovalMu.Unlock()

	// 1. Wait for any active in-process runtime task and stop tracked MCP procs.
	if activeJob != nil {
		timer := time.NewTimer(defaultChildStopGrace + 2*time.Second)
		select {
		case <-activeJob.done:
		case <-timer.C:
		}
		timer.Stop()
	}
	for _, mp := range mcps {
		mp.stopBounded(defaultChildStopGrace)
	}

	// 2. Notify UI to clear in-process approval/broker callbacks before shutting down HostedBroker.
	if hadExec && o.cfg.OnExecutionReady != nil {
		o.cfg.OnExecutionReady(nil)
	}

	// 3. Stop any lazily spawned fallback approval UI process.
	if appMP != nil {
		appMP.stopBounded(defaultChildStopGrace)
	}

	// 4. Close HostedBroker cleanly (drains broker, releases InputLedger, stops watcher & IPC, closes SQLite).
	var errs []error
	brokerCleaned := (hb == nil)
	if hb != nil {
		closeCtx, closeCancel := context.WithTimeout(ctx, gracefulExitTimeout)
		if closeErr := hb.Close(closeCtx); closeErr != nil {
			errs = append(errs, fmt.Errorf("brokerhost close failed: %w", closeErr))
		} else {
			brokerCleaned = true
			o.mu.Lock()
			if o.lastHostedBroker == hb {
				o.lastHostedBroker = nil
			}
			o.mu.Unlock()
		}
		closeCancel()
	} else if prevHB != nil {
		waitCtx, waitCancel := context.WithTimeout(ctx, gracefulExitTimeout)
		select {
		case <-prevHB.CloseDone():
			o.mu.Lock()
			if o.lastHostedBroker == prevHB {
				o.lastHostedBroker = nil
			}
			o.mu.Unlock()
		case <-waitCtx.Done():
			errs = append(errs, fmt.Errorf("previous brokerhost shutdown still in progress: %w", waitCtx.Err()))
		}
		waitCancel()
	}

	// 5. Wait for crash-recovery watchdog to complete ledger inspection/release cleanly.
	if supMP != nil {
		exited, supErr := supMP.waitTimeout(supervisorExitTimeout)
		if !exited {
			errs = append(errs, errors.New("--internal-supervisor did not confirm clean exit"))
			supMP.stopBounded(1 * time.Second)
		} else if supErr != nil {
			errs = append(errs, fmt.Errorf("--internal-supervisor recovery failed: %w", supErr))
		} else if !brokerCleaned {
			brokerCleaned = true
			errs = nil
		}
	}

	_ = os.RemoveAll(filepath.Join(o.runtimeDir, "t"))
	_ = os.Remove(o.brokerSocket)

	joined := errors.Join(errs...)
	if joined != nil || !brokerCleaned {
		msg := "cleanup unconfirmed"
		if joined != nil {
			msg = joined.Error()
		}
		o.setModeIfGen(myGen, "failed", msg, "")
		if joined == nil {
			joined = errors.New("launcher: controlled execution cleanup unconfirmed")
		}
		return joined
	}

	o.setModeIfGen(myGen, "tutor", "", "")
	return nil
}

// RunMCPStdio starts the in-process execution plane and serves MCP over stdio using the
// default "standard" approval tier. The consentAck parameter is retained for signature
// compatibility and ignored (zero-flag out-of-the-box MCP stdio per ADR-0007).
func (o *Orchestrator) RunMCPStdio(ctx context.Context, consentAck bool) error {
	return o.RunMCPStdioWithTier(ctx, consentAck, string(config.ApprovalPolicyStandard))
}

// RunMCPStdioWithTier starts the in-process execution plane with a validated approval tier
// and serves the official MCP stdio transport over a provisioned RoleMCP IPC backend.
// The consentAck parameter is retained for signature compatibility and ignored (ADR-0007).
func (o *Orchestrator) RunMCPStdioWithTier(ctx context.Context, _ bool, tier string) error {
	normTier, err := normalizeExecApprovalTier(tier)
	if err != nil {
		return err
	}
	if _, err := o.EnableExecutionWithTier(ctx, true, normTier); err != nil {
		return fmt.Errorf("launcher: start execution plane for MCP stdio: %w", err)
	}
	defer func() { _ = o.DisableExecution(context.Background(), "mcp stdio session ended") }()

	hb := o.HostedBroker()
	if hb == nil {
		return errors.New("launcher: in-process broker host unavailable")
	}

	launcherBin := o.launcherExePath()
	if resolved, rErr := filepath.EvalSymlinks(launcherBin); rErr == nil && resolved != "" {
		launcherBin = filepath.Clean(resolved)
	}
	prov, err := hb.ProvisionPeer(ctx, domain.RoleMCP, os.Getpid(), launcherBin)
	if err != nil {
		return fmt.Errorf("launcher: provision RoleMCP peer: %w", err)
	}
	ticket, secret, err := ipc.ConsumeTicketFile(prov.TicketPath)
	if err != nil {
		return fmt.Errorf("launcher: consume RoleMCP ticket: %w", err)
	}
	defer clear(secret)
	if ticket.Role != domain.RoleMCP {
		return fmt.Errorf("launcher: unexpected ticket role %q for MCP stdio", ticket.Role)
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := ipc.Dial(dialCtx, ticket.SocketPath, ticket.PrincipalID, secret)
	dialCancel()
	if err != nil {
		return fmt.Errorf("launcher: dial in-process broker for MCP stdio: %w", err)
	}

	backend, err := mcpserver.NewIPCBackend(ctx, client, defaultControlHeartbeat)
	if err != nil {
		_ = client.Close()
		return fmt.Errorf("launcher: init MCP IPC backend: %w", err)
	}
	defer func() { _ = backend.Close() }()

	return mcphost.RunStdioWithBackend(ctx, backend)
}

// Close shuts down the controlled-execution plane, UI child, control server, Win32 Job Object,
// and private runtime directory cleanly (serialized under opMu — Codex P1-07).
func (o *Orchestrator) Close(ctx context.Context) error {
	o.mu.Lock()
	o.closed = true
	o.autoStarting = false
	autoCancel := o.autoStartCancel
	o.autoStartCancel = nil
	o.mu.Unlock()
	if autoCancel != nil {
		autoCancel()
	}
	// Wait for any async auto-start goroutine BEFORE acquiring opMu so EnableExecutionWithTier cannot deadlock.
	o.autoStartWG.Wait()

	o.opMu.Lock()
	defer o.opMu.Unlock()

	o.mu.Lock()
	if o.closeCompleted {
		o.mu.Unlock()
		return nil
	}
	o.closeCompleted = true
	uiMP := o.uiProc
	o.uiProc = nil
	o.mu.Unlock()

	errExec := o.disableExecutionLocked(ctx, 0, "launcher shutdown")
	if o.pkce != nil {
		o.pkce.Close()
	}
	o.closeCLIBridge()
	var errLocal error
	if o.localLLM != nil {
		errLocal = o.localLLM.Close(ctx)
	}
	var errSTT error
	if o.localSTT != nil {
		errSTT = o.localSTT.Close(ctx)
	}
	if uiMP != nil {
		uiMP.stopBounded(2 * time.Second)
	}
	var errSrv error
	if o.controlSrv != nil {
		errSrv = o.controlSrv.Close()
	}
	var errGuard error
	if o.guard != nil {
		errGuard = o.guard.Close()
	}
	if o.ownRuntimeDir {
		_ = os.RemoveAll(o.runtimeDir)
	}
	return errors.Join(errExec, errLocal, errSTT, errSrv, errGuard)
}
