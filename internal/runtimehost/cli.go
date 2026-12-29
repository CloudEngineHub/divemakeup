package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/dsl"
	"github.com/web-casa/divemakeup/internal/engine/classic"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func runClassicTask(
	logger *slog.Logger,
	configPath, ticketFile, taskID, prompt, followupPrompt, provider, endpoint, model, apiKeyEnv, shareModeStr, displayIDsCSV string,
	excludePIDs []int,
	maxSteps int,
	approvalWait time.Duration,
	resumeCheckpointFile, uiLang string,
	userPointer *domain.Point,
	redInk *domain.RedInkAnnotation,
	prefixOpts classicPrefixCLIOpts,
) int {
	shareMode, err := parseShareMode(shareModeStr)
	if err != nil {
		logger.Error("fail-closed share mode validation failed", "err", err)
		return 1
	}
	authDisplays := normalizeAuthorizedDisplayIDs(strings.Split(displayIDsCSV, ","))
	if (shareMode == domain.SharePinnedDisplay || shareMode == domain.ShareExplicitDisplays) && len(authDisplays) == 0 {
		logger.Error("fail-closed: -classic-display-ids is required for pinned_display/explicit_displays")
		return 1
	}

	var (
		resumeCP        classic.CheckpointState
		hasResumeCP     bool
		effectivePrompt = prompt
	)
	if strings.TrimSpace(resumeCheckpointFile) != "" {
		loadedCP, cpErr := prepareClassicResumeCheckpoint(resumeCheckpointFile, followupPrompt)
		if cpErr != nil {
			logger.Error("fail-closed: classic resume checkpoint rejected", "err", cpErr)
			return 1
		}
		if strings.TrimSpace(followupPrompt) != "" {
			logger.Info("applied sanitized followup_prompt to validated checkpoint resume context")
		}
		resumeCP = loadedCP
		effectivePrompt = resumeCP.Prompt
		hasResumeCP = true
	} else if strings.TrimSpace(effectivePrompt) == "" {
		logger.Error("fail-closed: classic prompt is required when not resuming a checkpoint")
		return 1
	}

	ticket, secret, err := ipc.ConsumeTicketFile(ticketFile)
	if err != nil {
		logger.Error("consume runtime IPC ticket failed", "err", err)
		return 1
	}
	if ticket.Role != domain.RoleRuntime {
		clear(secret)
		logger.Error("fail-closed: classic runtime requires RoleRuntime ticket", "role", ticket.Role)
		return 1
	}

	runTimeout := 3 * time.Minute
	if approvalWait > 0 {
		if maxSteps <= 0 {
			runTimeout += approvalWait
		} else if approvalWait >= maxRunTimeout {
			runTimeout = maxRunTimeout
		} else if rem := maxRunTimeout - runTimeout; int64(maxSteps) >= int64(rem/approvalWait) {
			runTimeout = maxRunTimeout
		} else {
			runTimeout += time.Duration(maxSteps) * approvalWait
		}
		if runTimeout > maxRunTimeout {
			runTimeout = maxRunTimeout
		}
	}
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 10*time.Second)
	client, err := ipc.Dial(dialCtx, ticket.SocketPath, ticket.PrincipalID, secret)
	dialCancel()
	clear(secret)
	if err != nil {
		logger.Error("dial broker IPC failed", "err", err)
		return 1
	}
	defer func() { _ = client.Close() }()
	// Keep the authenticated IPC session alive during interactive OS keychain prompts
	// without acquiring a write lease or starting the execution timeout yet (Issue #41).
	hbCtx, hbCancel := context.WithCancel(context.Background())
	defer hbCancel()
	client.StartHeartbeat(hbCtx, 5*time.Second)

	req := TaskRequest{
		ConfigPath:           configPath,
		Lang:                 uiLang,
		Prompt:               prompt,
		FollowupPrompt:       followupPrompt,
		TaskID:               taskID,
		PrincipalID:          ticket.PrincipalID,
		PrincipalRole:        ticket.Role,
		ShareMode:            shareMode,
		AuthorizedDisplayIDs: authDisplays,
		MaxSteps:             maxSteps,
		ApprovalWait:         approvalWait,
		ConversationMode:     prefixOpts.ConversationMode,
		ReflectMode:          prefixOpts.ReflectMode,
		MaxPrefixImages:      prefixOpts.MaxPrefixImages,
		ExcludePIDs:          excludePIDs,
		UserPointer:          userPointer,
		RedInk:               redInk,
		Provider:             provider,
		Endpoint:             endpoint,
		Model:                model,
		APIKeyEnv:            apiKeyEnv,
		Logger:               logger,
	}

	prep, pErr := prepareClassicTask(logger, req)
	if pErr != nil {
		logger.Error("prepare classic task failed", "err", pErr)
		return 1
	}
	defer prep.cleanup()

	if settle := postCredentialPromptSettleDelay(prep.credElapsed); settle > 0 {
		logger.Info("waiting for OS credential prompt quiet period before acquiring write lease", "settle_ms", settle.Milliseconds())
		timer := time.NewTimer(settle)
		select {
		case <-hbCtx.Done():
			timer.Stop()
			return 1
		case <-timer.C:
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()

	var lease ipc.LeaseResponse
	if err := client.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{}, &lease); err != nil {
		logger.Error("acquire write lease failed", "err", err)
		return 1
	}
	var activeLeaseEpoch atomic.Uint64
	activeLeaseEpoch.Store(lease.Epoch)
	var preHoverInFlight atomic.Bool

	if strings.TrimSpace(taskID) == "" {
		taskID = fmt.Sprintf("task_rt_%d", time.Now().UnixNano())
	}
	// Fail-closed task creation & fenced ClaimTask (Codex P1-3, ZCode P2-3).
	if err := client.Call(ctx, ipc.MsgTaskCreate, ipc.TaskCreateRequest{
		ID:     taskID,
		Title:  taskID,
		Prompt: effectivePrompt,
	}, nil); err != nil {
		logger.Error("fail-closed: durable task creation failed", "task_id", taskID, "err", err)
		return 1
	}
	var claim ipc.TaskClaimResponse
	if err := client.Call(ctx, ipc.MsgTaskClaim, ipc.TaskClaimRequest{TaskID: taskID}, &claim); err != nil {
		logger.Error("fail-closed: fenced task claim failed", "task_id", taskID, "err", err)
		return 1
	}

	// Authoritative broker epoch validation before capture, propose, and post-verification (Codex P1-7).
	epochCheck := func(expected uint64) bool {
		checkCtx, checkCancel := context.WithTimeout(ctx, 3*time.Second)
		defer checkCancel()
		var st ipc.BrokerStatusResponse
		if err := client.Call(checkCtx, ipc.MsgBrokerStatus, nil, &st); err != nil {
			return false
		}
		return st.MonitorHealthy && st.Epoch == expected
	}

	var progressMu sync.Mutex
	req.TaskID = taskID
	req.SessionID = lease.SessionID
	req.Epoch = lease.Epoch
	req.Proposer = &ipcActionProposer{client: client}
	req.Steps = &ipcStepPersistence{client: client, claimGen: claim.ClaimGen}
	req.EpochCheck = epochCheck
	req.WaitApproval = func(wctx context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
		return waitApprovalActionResult(wctx, client, actionID, expectedEpoch, approvalWait)
	}
	req.OnProgress = func(stage string, step int, detail string) {
		emitProgressLine(os.Stderr, &progressMu, stage, step, detail)
	}
	req.OnStreamPreHover = func(kind string, x, y float64, elemID int) {
		ep := activeLeaseEpoch.Load()
		if ep == 0 || (x == 0 && y == 0 && elemID > 0) {
			return
		}
		if !preHoverInFlight.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer preHoverInFlight.Store(false)
			preCtx, preCancel := context.WithTimeout(hbCtx, 150*time.Millisecond)
			defer preCancel()
			_ = client.Call(preCtx, ipc.MsgActionPreHover, ipc.ActionPreHoverRequest{
				Epoch:      ep,
				ActionKind: kind,
				TargetX:    x,
				TargetY:    y,
			}, nil)
		}()
	}

	res, runErr := executeClassicTaskWithPrepared(ctx, logger, req, prep, resumeCP, hasResumeCP, effectivePrompt)
	if runErr != nil && res.TaskID == "" && res.Status == "" {
		logger.Error("classic run failed before start", "err", runErr)
		return 1
	}

	// Codex P1-4: On RunPausedApproval, keep the authenticated IPC connection + write lease + heartbeat
	// ALIVE until the approval window finishes or times out so pending challenges are NOT deleted by EOF!
	if res.Status == classic.RunPausedApproval && approvalWait > 0 {
		logger.Info("awaiting user decision in isolated approval window", "challenge_id", res.ChallengeID, "timeout", approvalWait)
		waitCtx, waitCancel := context.WithTimeout(ctx, approvalWait)
		tick := time.NewTicker(500 * time.Millisecond)
		for {
			select {
			case <-waitCtx.Done():
				goto doneApprovalWait
			case <-tick.C:
				var st ipc.BrokerStatusResponse
				if err := client.Call(waitCtx, ipc.MsgBrokerStatus, nil, &st); err != nil || st.Epoch != lease.Epoch {
					goto doneApprovalWait
				}
			}
		}
	doneApprovalWait:
		tick.Stop()
		waitCancel()
	}

	// Persist terminal or paused task status using fenced claim_gen (Codex P1-3).
	finalStatus := "paused"
	if res.Status == classic.RunCompleted {
		finalStatus = "completed"
	} else if res.Status == classic.RunFailed {
		finalStatus = "failed"
	}
	_ = client.Call(ctx, ipc.MsgTaskUpdateStatus, ipc.TaskStatusUpdateRequest{
		TaskID:        taskID,
		ClaimGen:      claim.ClaimGen,
		Status:        finalStatus,
		SpokenSummary: res.Summary,
		ResumeNote:    res.Detail,
	}, nil)

	// Synchronously release the write lease BEFORE emitting RunResult JSON on stdout so
	// SafetyBroker clears writeOwnerID (HasActiveWork()==false) and re-stamps ActionJournal
	// entries before the UI displays task completion or accepts immediate follow-up/Undo clicks.
	if res.Status != classic.RunPausedApproval {
		relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = client.Call(relCtx, ipc.MsgLeaseRelease, ipc.LeaseRequest{}, nil)
		relCancel()
	}

	_ = json.NewEncoder(os.Stdout).Encode(res)
	if runErr != nil {
		logger.Error("classic run ended with error", "status", res.Status, "err", runErr)
		return 1
	}
	return 0
}

// RunCLI runs the dive-runtime command-line entrypoint with the provided args slice
// (excluding argv[0]), returning a process exit code.
func RunCLI(args []string) int {
	ignoreSIGPIPE()
	fs := flag.NewFlagSet("dive-runtime", flag.ContinueOnError)
	configPath := fs.String("config", "", "Optional path to Dive Makeup config.json (defaults to OS user config path; supplies L3 Planner & L1 Decision)")
	ticketFile := fs.String("ticket-file", "", "Optional one-shot 0600 IPC ticket file to submit a proposal or run Classic task")
	proposalFile := fs.String("proposal-file", "", "Path to JSON proposal file (or '-' for stdin; avoids argv exposure)")
	proposalJSON := fs.String("proposal-json", "", "Removed (fail-closed): inline JSON proposal is rejected; use -proposal-file or stdin")
	classicPrompt := fs.String("classic-prompt", "", "Removed (fail-closed): inline prompt is rejected; use -classic-prompt-file or -classic-prompt-stdin")
	classicPromptFile := fs.String("classic-prompt-file", "", "Preferred safe path to Classic Engine task goal text file (avoids argv exposure)")
	classicPromptStdin := fs.Bool("classic-prompt-stdin", false, "Preferred safe path: read Classic Engine task goal from stdin")
	readonlyBridge := fs.Bool("readonly-bridge", false, "Run strictly isolated read-only CLI bridge IPC server (MsgCLIBridge only)")
	bridgeSocket := fs.String("bridge-socket", "", "AF_UNIX socket path for -readonly-bridge mode")
	bridgeTicket := fs.String("bridge-ticket", "", "One-shot 0600 RoleUI ticket path for -readonly-bridge mode")
	bridgePeerPID := fs.Int("bridge-peer-pid", 0, "Expected launcher peer PID for -readonly-bridge OS peer check (defaults to parent PID)")
	bridgePeerBin := fs.String("bridge-peer-bin", "", "Expected launcher peer binary path for -readonly-bridge OS peer check")
	classicTaskID := fs.String("classic-task-id", "", "Optional explicit task ID for Classic Engine mode")
	classicProvider := fs.String("classic-provider", "openai", classicProviderFlagHelp)
	classicEndpoint := fs.String("classic-endpoint", "", "HTTPS or loopback model endpoint for Classic Engine")
	classicModel := fs.String("classic-model", "", "Model ID for Classic Engine")
	classicKeyEnv := fs.String("classic-api-key-env", "", "Environment variable name holding API key (never pass secret on CLI)")
	classicShareMode := fs.String("classic-share-mode", "follow_active", "Share mode: follow_active, pinned_display, or explicit_displays")
	classicDisplayIDs := fs.String("classic-display-ids", "", "Comma-separated authorized display IDs for pinned/explicit share modes")
	classicExcludePID := fs.Int("classic-exclude-pid", 0, "Optional companion GUI PID to exclude from Classic capture")
	classicExcludePIDs := fs.String("classic-exclude-pids", "", "Optional comma-separated companion PIDs to exclude from Classic capture")
	stdinBootstrap := fs.Bool("stdin-bootstrap", false, "Read bounded JSON {\"ticket_path\":\"...\",\"prompt\":\"...\"} once from stdin (mutually exclusive with -ticket-file, -classic-prompt-stdin, -proposal-file -)")
	classicMaxSteps := fs.Int("classic-max-steps", 15, "Maximum discrete Classic Engine iterations")
	classicApprovalWait := fs.Duration("classic-approval-wait", defaultApprovalWait, "Keep IPC lease alive while awaiting isolated approval decision")
	classicResumeCheckpoint := fs.String("classic-resume-checkpoint", "", "Optional CheckpointState JSON file for fail-closed Classic Engine resume")
	classicUILang := fs.String("classic-ui-lang", "", "Optional explicit UI output language code (e.g. en, zh, zh-TW, ja, de, ko, es, fr); falls back to config ui.language when empty")
	classicConversationMode := fs.String("classic-conversation-mode", "", "Classic planner conversation mode: prefix_cache or single_turn (empty uses config planner.conversation_mode)")
	classicReflectMode := fs.String("classic-reflect-mode", "", "Classic planner reflection mode: smart, always, or off (empty uses config planner.reflect_mode)")
	classicMaxPrefixImages := fs.Int("classic-max-prefix-images", 0, "Max screenshots retained in multi-turn prefix (1..6; 0 uses config planner.max_in_prefix_images)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	logger := slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), nil))

	if *proposalJSON != "" {
		logger.Error("fail-closed: -proposal-json is deprecated and rejected because inline argv exposes payloads; migrate to -proposal-file <path> or -proposal-file - (stdin)")
		return 1
	}
	if *classicPrompt != "" {
		logger.Error("fail-closed: -classic-prompt is rejected because inline argv exposes task goals in process listings; migrate to -classic-prompt-file <path> or -classic-prompt-stdin")
		return 1
	}
	if *stdinBootstrap {
		if *ticketFile != "" || *classicPromptStdin || strings.TrimSpace(*proposalFile) != "" || strings.TrimSpace(*classicPromptFile) != "" {
			logger.Error("fail-closed: -stdin-bootstrap is mutually exclusive with -ticket-file, -classic-prompt-stdin, -classic-prompt-file, and -proposal-file")
			return 1
		}
		excludePIDs, pErr := parseExcludePIDs(*classicExcludePID, *classicExcludePIDs)
		if pErr != nil {
			logger.Error("parse exclude PIDs failed", "err", pErr)
			return 1
		}
		boot, bErr := readStdinBootstrapForMode(os.Stdin, strings.TrimSpace(*classicResumeCheckpoint) != "")
		if bErr != nil {
			logger.Error("read stdin bootstrap failed", "err", bErr)
			return 1
		}
		redInk, riErr := extractBootstrapRedInk(boot)
		if riErr != nil {
			logger.Error("fail-closed: invalid stdin bootstrap red_ink", "err", riErr)
			return 1
		}
		effectiveMaxSteps := *classicMaxSteps
		if boot.MaxSteps > 0 {
			effectiveMaxSteps = boot.MaxSteps
		}
		prefixOpts := classicPrefixCLIOpts{
			ConversationMode: *classicConversationMode,
			ReflectMode:      *classicReflectMode,
			MaxPrefixImages:  *classicMaxPrefixImages,
		}
		return runClassicTask(logger, *configPath, boot.TicketPath, *classicTaskID, boot.Prompt, boot.FollowupPrompt, *classicProvider, *classicEndpoint, *classicModel, *classicKeyEnv, *classicShareMode, *classicDisplayIDs, excludePIDs, effectiveMaxSteps, *classicApprovalWait, *classicResumeCheckpoint, *classicUILang, extractBootstrapUserPointer(boot), redInk, prefixOpts)
	}

	if *readonlyBridge {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := RunReadOnlyBridgeServer(ctx, *bridgeSocket, *bridgeTicket, *bridgePeerPID, *bridgePeerBin, logger); err != nil {
			logger.Error("readonly CLI bridge server failed", "err", err)
			return 1
		}
		return 0
	}

	if *ticketFile != "" && (strings.TrimSpace(*classicPromptFile) != "" || *classicPromptStdin || strings.TrimSpace(*classicResumeCheckpoint) != "") {
		excludePIDs, pErr := parseExcludePIDs(*classicExcludePID, *classicExcludePIDs)
		if pErr != nil {
			logger.Error("parse exclude PIDs failed", "err", pErr)
			return 1
		}
		resolvedPrompt, promptErr := loadClassicPrompt(*classicPromptFile, *classicPromptStdin)
		if promptErr != nil {
			logger.Error("load classic prompt failed", "err", promptErr)
			return 1
		}
		if strings.TrimSpace(resolvedPrompt) == "" && strings.TrimSpace(*classicResumeCheckpoint) == "" {
			logger.Error("load classic prompt failed: empty task goal")
			return 1
		}
		prefixOpts := classicPrefixCLIOpts{
			ConversationMode: *classicConversationMode,
			ReflectMode:      *classicReflectMode,
			MaxPrefixImages:  *classicMaxPrefixImages,
		}
		return runClassicTask(logger, *configPath, *ticketFile, *classicTaskID, resolvedPrompt, "", *classicProvider, *classicEndpoint, *classicModel, *classicKeyEnv, *classicShareMode, *classicDisplayIDs, excludePIDs, *classicMaxSteps, *classicApprovalWait, *classicResumeCheckpoint, *classicUILang, nil, nil, prefixOpts)
	}

	if *ticketFile != "" {
		var rawProp []byte
		switch {
		case *proposalFile == "-":
			var err error
			rawProp, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if err != nil {
				logger.Error("read proposal from stdin failed", "err", err)
				return 1
			}
		case *proposalFile != "":
			var err error
			rawProp, err = os.ReadFile(*proposalFile)
			if err != nil {
				logger.Error("read proposal file failed", "err", err)
				return 1
			}
		default:
			logger.Error("-proposal-file (or -classic-prompt-file/-classic-prompt-stdin) is required when -ticket-file is set")
			return 1
		}
		var prop domain.ActionProposal
		if err := json.Unmarshal(rawProp, &prop); err != nil {
			logger.Error("invalid proposal JSON", "err", err)
			return 1
		}
		ticket, secret, err := ipc.ConsumeTicketFile(*ticketFile)
		if err != nil {
			logger.Error("consume runtime IPC ticket failed", "err", err)
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client, err := ipc.Dial(ctx, ticket.SocketPath, ticket.PrincipalID, secret)
		clear(secret)
		if err != nil {
			logger.Error("dial broker IPC failed", "err", err)
			return 1
		}
		defer func() { _ = client.Close() }()

		var leaseResp ipc.LeaseResponse
		if err := client.Call(ctx, ipc.MsgLeaseAcquire, ipc.LeaseRequest{SessionID: prop.SessionID}, &leaseResp); err != nil {
			logger.Error("acquire write lease failed", "err", err)
			return 1
		}
		if prop.Epoch == 0 {
			prop.Epoch = leaseResp.Epoch
		}
		var propResp ipc.ProposalResponse
		if err := client.Call(ctx, ipc.MsgActionProposal, ipc.ProposalRequest{Proposal: prop}, &propResp); err != nil {
			relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = client.Call(relCtx, ipc.MsgLeaseRelease, ipc.LeaseRequest{}, nil)
			relCancel()
			logger.Error("proposal rejected", "err", err)
			return 1
		}
		if propResp.Result.ChallengeID == "" {
			relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = client.Call(relCtx, ipc.MsgLeaseRelease, ipc.LeaseRequest{}, nil)
			relCancel()
		}
		_ = json.NewEncoder(os.Stdout).Encode(propResp.Result)
		return 0
	}

	epochs := domain.NewEpochController()
	sm := control.NewStateMachine(epochs.Current())
	budget := control.NewSessionBudget(control.DefaultQwenLimits())
	decider := decision.NewLocalDecider()
	parser := dsl.NewStreamingCommandParser(dsl.ModeTutorOnly)
	rec := telemetry.NewRecorder(256)

	cmds, err := parser.Feed("circle 640,360,40 blue id demo_btn\n")
	if err != nil {
		logger.Error("dsl parse failed", "err", err)
		return 1
	}
	if err := budget.AllowPaidRequest(); err != nil {
		logger.Error("session budget check failed", "err", err)
		return 1
	}
	obs := &domain.ObservationSnapshot{
		ObservationID: "init",
		SessionID:     "runtime-smoke",
		Epoch:         epochs.Current(),
		CapturedAt:    time.Now(),
		ActiveWindow: domain.WindowIdentity{
			WindowID:             "smoke-win",
			PID:                  os.Getpid(),
			ProcessStartUnixNano: 1,
			Integrity:            domain.IntegrityMedium,
		},
	}
	answers, err := decider.Decide(context.Background(), obs, []decision.Question{
		{Name: "risk", Kind: decision.KindPredicate, Instructions: "baseline check"},
	})
	if err != nil {
		logger.Error("baseline decision failed", "err", err)
		return 1
	}
	if ans, ok := answers["risk"]; !ok || ans.Refusal != "" || ans.Err != nil {
		logger.Error("baseline decision returned invalid answer", "ok", ok)
		return 1
	}
	rec.Log(telemetry.TraceContext{SessionID: "runtime-smoke", Epoch: epochs.Current()}, "runtime_ready", map[string]string{
		"control": string(sm.Snapshot().Control),
	})
	fmt.Fprintf(os.Stderr, "dive-runtime ok: epoch=%d parsed_annotations=%d\n", epochs.Current(), len(cmds))
	return 0
}

func loadClassicPrompt(filePath string, fromStdin bool) (string, error) {
	const maxPromptBytes = 1 << 20
	if fromStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxPromptBytes+1))
		if err != nil {
			return "", err
		}
		if len(raw) > maxPromptBytes {
			return "", fmt.Errorf("classic prompt from stdin exceeds %d bytes", maxPromptBytes)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	if strings.TrimSpace(filePath) != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return "", err
		}
		if len(raw) > maxPromptBytes {
			return "", fmt.Errorf("classic prompt file exceeds %d bytes", maxPromptBytes)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return "", nil
}
