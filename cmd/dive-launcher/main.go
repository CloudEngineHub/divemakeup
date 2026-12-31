package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/egoist/mygo"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/approvalui"
	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/launcher"
	"github.com/web-casa/divemakeup/internal/platform"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/supervisorhost"
	"github.com/web-casa/divemakeup/internal/telemetry"
	"github.com/web-casa/divemakeup/internal/ui"
)

type inProcessApprovalBridge struct {
	ctrl *approvalui.InProcessController
}

func (b inProcessApprovalBridge) ShowApproval(prompt broker.ApprovalPrompt) {
	if b.ctrl == nil {
		return
	}
	b.ctrl.ShowChallenge(ipc.ApprovalChallengePayload{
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
	})
}

func (b inProcessApprovalBridge) ClearChallenges() {
	if b.ctrl != nil {
		b.ctrl.ClearChallenges()
	}
}

func runInProcessUI(uiCtx context.Context, start launcher.InProcessUIStart, approvalCtrl *approvalui.InProcessController, logger *slog.Logger) error {
	uiFS := flag.NewFlagSet("dive-ui", flag.ContinueOnError)
	uiFS.SetOutput(platform.NewSafeStderrWriter(os.Stderr))
	uiLang := uiFS.String("lang", "", "Optional UI language override")
	uiConfig := uiFS.String("config", "", "Optional path to config.json")
	uiAfterTCC := uiFS.Bool("after-tcc-restart", false, "Resume macOS onboarding after Screen Recording TCC relaunch")
	uiProvider := uiFS.String("provider", "", "Optional provider override")
	uiSandbox := uiFS.String("sandbox", "", "Optional startup offline sandbox")
	if err := uiFS.Parse(start.Args); err != nil {
		return fmt.Errorf("parse in-process UI args: %w", err)
	}
	uiQuitCh := make(chan struct{})
	var quitOnce sync.Once
	closeQuit := func() { quitOnce.Do(func() { close(uiQuitCh) }) }
	defer closeQuit()

	opts := ui.DesktopAppOptions{
		ConfigPath:            *uiConfig,
		AfterTCCRestart:       *uiAfterTCC,
		ProviderOverride:      *uiProvider,
		SandboxID:             *uiSandbox,
		LauncherTicketPath:    start.LauncherTicketPath,
		LauncherTicketPointer: start.LauncherTicketPointer,
		OnReadyUI: func() {
			if approvalCtrl != nil {
				approvalCtrl.InitOnUIThread()
			}
			if uiCtx != nil {
				go func() {
					select {
					case <-uiCtx.Done():
						mygo.RunOnMain(func() { mygo.App.Quit() })
					case <-uiQuitCh:
					}
				}()
			}
		},
		OnBeforeQuit: func() {
			closeQuit()
			if approvalCtrl != nil {
				approvalCtrl.Shutdown()
			}
		},
		Logger: logger,
	}
	if *uiLang != "" {
		opts.Lang = ui.NormalizeLanguagePref(*uiLang)
		opts.LangExplicit = true
	}
	return ui.NewDesktopAppWithOptions(opts).Run()
}

func runInternalUISubprocess(args []string) int {
	uiFS := flag.NewFlagSet("dive-ui", flag.ContinueOnError)
	uiFS.SetOutput(platform.NewSafeStderrWriter(os.Stderr))
	launcherTicketFlag := uiFS.String("launcher-ticket", "", "Optional one-shot RoleUI launcher control ticket file (ADR-0004)")
	launcherTicketPtrFlag := uiFS.String("launcher-ticket-pointer", "", "Optional non-secret pointer file for dive-launcher RoleUI control ticket (ADR-0004)")
	uiLang := uiFS.String("lang", "", "Optional UI language override")
	uiConfig := uiFS.String("config", "", "Optional path to config.json")
	uiAfterTCC := uiFS.Bool("after-tcc-restart", false, "Resume macOS onboarding after Screen Recording TCC relaunch")
	uiProvider := uiFS.String("provider", "", "Optional provider override")
	uiSandbox := uiFS.String("sandbox", "", "Optional startup offline sandbox")
	smokeExitFlag := uiFS.Bool("smoke-exit", false, "Run offline ProviderMock smoke verification (zero network) and exit cleanly")
	markerFlag := uiFS.Bool("self-pollution-marker", false, "Render high-contrast self-pollution verification marker on Overlay")
	if err := uiFS.Parse(filterLaunchArgs(args)); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	logger := slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), &slog.HandlerOptions{Level: slog.LevelInfo}))
	opts := ui.DesktopAppOptions{
		ConfigPath:                *uiConfig,
		AfterTCCRestart:           *uiAfterTCC,
		ProviderOverride:          *uiProvider,
		SandboxID:                 *uiSandbox,
		EnableSelfPollutionMarker: *markerFlag,
		SmokeExit:                 *smokeExitFlag,
		LauncherTicketPath:        *launcherTicketFlag,
		LauncherTicketPointer:     *launcherTicketPtrFlag,
		Logger:                    logger,
	}
	if *uiLang != "" {
		opts.Lang = ui.NormalizeLanguagePref(*uiLang)
		opts.LangExplicit = true
	}
	if err := ui.NewDesktopAppWithOptions(opts).Run(); err != nil {
		logger.Error("dive internal UI exited with error", "err", err)
		return 1
	}
	return 0
}

// filterLaunchArgs strips legacy macOS LaunchServices process serial number flags (-psn_*)
// so standard flag parsing never aborts .app launches (Audit P2-5).
func filterLaunchArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "-psn_") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// dive-launcher is the unified single-binary entry point for Dive Makeup (ADR-0007).
//   - GUI mode runs the MyGo desktop UI, in-process SafetyBroker host, and reusable hidden
//     in-process approval window in one process, spawning only lightweight --internal-supervisor.
//   - --mcp-stdio runs zero-flag MCP over stdio with lazy --internal-approval fallback.
//   - --internal-supervisor, --internal-approval, and --internal-ui dispatch directly before launcher flag parsing.
func main() {
	platform.IgnoreSIGPIPE()
	observe.SyncDarwinSandboxEnv()
	if len(os.Args) >= 2 && (os.Args[1] == "--internal-supervisor" || os.Args[1] == "-internal-supervisor") {
		os.Exit(supervisorhost.RunCLI(os.Args[2:]))
	}
	if len(os.Args) >= 2 && (os.Args[1] == "--internal-approval" || os.Args[1] == "-internal-approval") {
		os.Exit(approvalui.RunStandaloneCLI(os.Args[2:]))
	}
	if len(os.Args) >= 2 && (os.Args[1] == "--internal-ui" || os.Args[1] == "-internal-ui") {
		os.Exit(runInternalUISubprocess(os.Args[2:]))
	}
	os.Exit(run())
}

// run encapsulates the launcher lifecycle so all deferred cleanups ALWAYS execute before process exit (Codex P2-05).
func run() int {
	fs := flag.NewFlagSet("dive-launcher", flag.ContinueOnError)
	langFlag := fs.String("lang", "", "Optional UI language override: zh or en (empty follows saved config)")
	configFlag := fs.String("config", "", "Optional path to config.json")
	dataDirFlag := fs.String("data-dir", "", "Optional per-instance state directory override (defaults to DIVE_DATA_DIR or OS user config dir)")
	afterTCCFlag := fs.Bool("after-tcc-restart", false, "Resume macOS onboarding after Screen Recording TCC relaunch")
	providerFlag := fs.String("provider", "", "Optional provider override: mock, qwen, or gemini")
	sandboxFlag := fs.String("sandbox", "", "Optional startup offline sandbox: flyer_annotate, guide_finder, or mock_form")
	acceptExec := fs.Bool("accept-execution-consent", false, "Legacy compatibility flag (no longer required for --mcp-stdio under ADR-0007)")
	readonlyFlag := fs.Bool("readonly", false, "Force read-only Tutor mode on startup (overrides saved execution mode)")
	mcpStdio := fs.Bool("mcp-stdio", false, "Provision a fresh RoleMCP session and serve official MCP over stdio (zero-flag out of the box)")
	printMCPConfig := fs.Bool("print-mcp-config", false, "Print ready-to-paste Claude Desktop / Cursor / Antigravity / Codex / OpenCode MCP config and exit")
	mcpHostFlag := fs.String("mcp-host", "", "Optional MCP host format for --print-mcp-config: default, antigravity, agy, claude, cursor, codex, opencode, or all")
	doctorFlag := fs.Bool("doctor", false, "Run read-only offline diagnostics and exit")
	jsonFlag := fs.Bool("json", false, "Emit machine-readable JSON output for --doctor, --bench, --check-update, --skills-list, or --skills-validate")
	skillsListFlag := fs.Bool("skills-list", false, "List discovered Desktop Skills (built-in, user, workspace) and exit")
	skillsValidateFlag := fs.String("skills-validate", "", "Validate a Desktop Skill file or directory against dive_desktop v1 schema and exit")
	policyListFlag := fs.Bool("policy-list", false, "List unified app and domain access policy rules from config.json and exit")
	policyAllowAppFlag := fs.String("policy-allow-app", "", "Persist an allow rule for an app in config.json and exit")
	policyDenyAppFlag := fs.String("policy-deny-app", "", "Persist a deny rule for an app in config.json and exit")
	policyAllowDomainFlag := fs.String("policy-allow-domain", "", "Persist an allow rule for a domain in config.json and exit")
	policyDenyDomainFlag := fs.String("policy-deny-domain", "", "Persist a deny rule for a domain in config.json and exit")
	policyIncludeSubdomainsFlag := fs.Bool("policy-include-subdomains", false, "Apply --policy-allow-domain / --policy-deny-domain to subdomains as well")
	policyRemoveAppFlag := fs.String("policy-remove-app", "", "Remove an app access policy rule from config.json and exit")
	policyRemoveDomainFlag := fs.String("policy-remove-domain", "", "Remove a domain access policy rule from config.json and exit")
	benchFlag := fs.Bool("bench", false, "Run deterministic local latency and precision benchmark and exit")
	checkUpdateFlag := fs.Bool("check-update", false, "Opt-in read-only GitHub Release check (<=3s, zero telemetry, no auto-download)")
	evalFlag := fs.Bool("eval", false, "Run deterministic offline evaluation suite in-process and exit")
	replayTurnsFlag := fs.String("replay-turns", "", "Run offline zero-network turn-decision replay against a JSONL log/fixture file and exit")
	replayStyleFlag := fs.String("replay-style", "", "Optional turn_style override for --replay-turns (tutor_patient or concise_fast)")
	versionFlag := fs.Bool("version", false, "Print Dive Makeup version and exit")
	reapPGIDFlag := fs.Int("internal-reap-pgid", 0, "Internal parent-death guardian for managed local inference child")
	restoreCursorsFlag := fs.Bool("restore-system-cursors", false, "Restore Windows system cursors via SPI_SETCURSORS and exit")
	setKeyFlag := fs.String("set-key", "", "Store an API key for <provider> read strictly from stdin (never argv): printf '%s' \"$API_KEY\" | dive-launcher --set-key <provider>")
	if err := fs.Parse(filterLaunchArgs(os.Args[1:])); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	setKeySpecified := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "set-key" {
			setKeySpecified = true
		}
	})
	if setKeySpecified {
		return runSetKeyCLI(*setKeyFlag, fs.NArg(), *configFlag, os.Stdin, os.Stderr, inProcessSetKeyRunner(*setKeyFlag, *configFlag))
	}

	if handled, code := handleRestoreSystemCursorsArgs(*restoreCursorsFlag, os.Stderr); handled {
		return code
	}

	if *reapPGIDFlag > 0 {
		return launcher.RunChildPGIDReaper(*reapPGIDFlag)
	}

	if *versionFlag {
		fmt.Printf("Dive Makeup %s\n", launcher.Version)
		return 0
	}

	if *skillsListFlag {
		return runSkillsListCLI(*jsonFlag)
	}

	if validatePath := strings.TrimSpace(*skillsValidateFlag); validatePath != "" {
		return runSkillsValidateCLI(validatePath, *jsonFlag)
	}

	policyOpts := policyCLIOptions{
		List:              *policyListFlag,
		AllowApp:          *policyAllowAppFlag,
		DenyApp:           *policyDenyAppFlag,
		AllowDomain:       *policyAllowDomainFlag,
		DenyDomain:        *policyDenyDomainFlag,
		RemoveApp:         *policyRemoveAppFlag,
		RemoveDomain:      *policyRemoveDomainFlag,
		IncludeSubdomains: *policyIncludeSubdomainsFlag,
		AsJSON:            *jsonFlag,
		ConfigPath:        *configFlag,
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "policy-allow-app":
			policyOpts.AllowAppSet = true
		case "policy-deny-app":
			policyOpts.DenyAppSet = true
		case "policy-allow-domain":
			policyOpts.AllowDomainSet = true
		case "policy-deny-domain":
			policyOpts.DenyDomainSet = true
		case "policy-remove-app":
			policyOpts.RemoveAppSet = true
		case "policy-remove-domain":
			policyOpts.RemoveDomainSet = true
		}
	})
	if policyOpts.anySpecified() {
		return runPolicyCLI(policyOpts, os.Stdout, os.Stderr)
	}

	if *benchFlag {
		rep := launcher.RunDeterministicBench()
		if *jsonFlag {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
		} else {
			fmt.Printf("Dive Makeup %s bench: samples=%d dsl_p50=%.3fms dsl_p95=%.3fms canvas_err=%.3fpx stall=%.2f%%\n",
				rep.Version, rep.SampleCount, rep.DSLParseP50Ms, rep.DSLParseP95Ms, rep.CanvasZeroDOMClickErrorPx, rep.SpeechDrawStallRatePct)
		}
		return 0
	}

	if path := strings.TrimSpace(*replayTurnsFlag); path != "" {
		style := config.TurnStyle(strings.TrimSpace(*replayStyleFlag))
		if style != "" && style != config.TurnStyleTutorPatient && style != config.TurnStyleConciseFast {
			fmt.Fprintf(os.Stderr, "dive-launcher: invalid --replay-style %q (want tutor_patient or concise_fast)\n", style)
			return 2
		}
		rep, err := tutor.ReplayDecisionsFile(path, style)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dive-launcher: replay failed: %v\n", err)
			return 1
		}
		if *jsonFlag {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
		} else {
			fmt.Printf("Dive Makeup %s replay (%s): cases=%d matched=%d flipped=%d accuracy=%.2f%% flip_rate=%.2f%%\n",
				launcher.Version, rep.ReplayLayer, rep.TotalCases, rep.MatchedCases, rep.FlippedCases, rep.Accuracy*100, rep.FlipRate*100)
		}
		return 0
	}

	if *checkUpdateFlag {
		res := launcher.CheckLatestReleaseOptIn(context.Background(), launcher.Version, true, "")
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}

	if *doctorFlag && *jsonFlag {
		rep := launcher.RunDoctorReport()
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		if !rep.AllOK {
			return 1
		}
		return 0
	}

	if *doctorFlag {
		diagCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rep := ui.RunDoctor(diagCtx, *configFlag)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		if !rep.Healthy {
			return 1
		}
		return 0
	}

	if *evalFlag {
		evalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rep := ui.RunOfflineEval(evalCtx)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		if !rep.AllPassed {
			return 1
		}
		return 0
	}

	if *printMCPConfig {
		exe, _ := os.Executable()
		snippet, err := launcher.MCPConfigForHost(exe, *mcpHostFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dive-launcher: format mcp config failed: %v\n", err)
			return 1
		}
		fmt.Print(snippet)
		return 0
	}

	if *mcpStdio && *readonlyFlag {
		fmt.Fprintln(os.Stderr, "dive-launcher: fail-closed: cannot combine --mcp-stdio with --readonly")
		return 2
	}

	logger := slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	explicitConfig := strings.TrimSpace(*configFlag) != ""
	loadedCfg := config.DefaultConfig()
	cfgLoadReadOnly := false
	if cfgStore, sErr := config.NewStore(*configFlag); sErr != nil {
		logger.Warn("failed to resolve config store; forcing read-only tutor startup", "err", sErr)
		cfgLoadReadOnly = true
		loadedCfg.Execution.StartupMode = config.ExecutionModeReadOnly
		loadedCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
	} else if loadRes, lErr := cfgStore.Load(); lErr != nil {
		logger.Warn("failed to load config; forcing read-only tutor startup", "err", lErr)
		cfgLoadReadOnly = true
		loadedCfg.Execution.StartupMode = config.ExecutionModeReadOnly
		loadedCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
	} else if loadRes.RecoveredFromCorrupt {
		reason := telemetry.RedactString(strings.TrimSpace(loadRes.RecoveryReason))
		logger.Warn("config was corrupt and quarantined; forcing read-only startup with standard approval tier", "reason", reason)
		cfgLoadReadOnly = true
		loadedCfg.Execution.StartupMode = config.ExecutionModeReadOnly
		loadedCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
	} else if explicitConfig && loadRes.CreatedDefault {
		logger.Warn("explicit config file does not exist; forcing read-only startup with standard approval tier")
		cfgLoadReadOnly = true
		loadedCfg.Execution.StartupMode = config.ExecutionModeReadOnly
		loadedCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
	} else {
		loadedCfg = loadRes.Config
	}

	initialTier := string(loadedCfg.Execution.EffectiveApprovalTier())
	if cfgLoadReadOnly {
		initialTier = string(config.ApprovalPolicyStandard)
	}

	if *mcpStdio && cfgLoadReadOnly {
		logger.Error("refusing --mcp-stdio with missing, unreadable, or corrupt configuration")
		return 1
	}

	stateDir := strings.TrimSpace(*dataDirFlag)
	if stateDir == "" {
		stateDir = strings.TrimSpace(os.Getenv("DIVE_DATA_DIR"))
	}

	orchCfg := launcher.Config{
		ConfigPath:               *configFlag,
		StateDir:                 stateDir,
		IsolateStateInRuntimeDir: *mcpStdio && stateDir == "",
		RequireHealthyTakeover:   true,
		Logger:                   logger,
	}

	var liveBroker atomic.Pointer[brokerhost.HostedBroker]
	var approvalCtrl *approvalui.InProcessController
	if !*mcpStdio {
		orchCfg.Secrets = mygoadapter.NewSecretStore(config.DefaultServiceID)
		releaseMutex, alreadyRunning, mutexErr := acquireDesktopGUIMutex()
		if mutexErr != nil {
			logger.Warn("failed to acquire desktop single-instance mutex; continuing", "err", mutexErr)
		} else if alreadyRunning {
			logger.Info("another Dive Makeup desktop instance is already running for this user; exiting")
			return 0
		} else {
			defer releaseMutex()
		}
		approvalCtrl = approvalui.NewInProcessController(approvalui.InProcessCallbacks{
			SubmitDecision: func(callCtx context.Context, dec approvalui.InProcessDecision) error {
				hb := liveBroker.Load()
				if hb == nil {
					return errors.New("broker not initialized")
				}
				_, err := hb.SubmitApprovalInProcess(callCtx, broker.ApprovalSubmission{
					ChallengeID:        dec.ChallengeID,
					ChallengeNonce:     dec.ChallengeNonce,
					Epoch:              dec.Epoch,
					Approved:           dec.Approved,
					SetSafetyMode:      dec.SetSafetyMode,
					Origin:             broker.ApprovalOrigin(dec.Origin),
					AllowAppForSession: dec.AllowAppForSession,
					SubmittedAt:        dec.SubmittedAt,
				})
				return err
			},
			MarkShown: func(_ context.Context, req ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error) {
				hb := liveBroker.Load()
				if hb == nil {
					return ipc.ApprovalMarkShownResponse{}, errors.New("broker not initialized")
				}
				return hb.ProlongApprovalInProcess(req)
			},
			ReportWindowBounds: func(_ string, _ uint64, rect domain.Rect) {
				if hb := liveBroker.Load(); hb != nil {
					hb.SetApprovalWindowLogicalBounds(rect)
				}
			},
			ReportPointerEdge: func(pressed bool) {
				if hb := liveBroker.Load(); hb != nil {
					hb.NotifyApprovalPointerEdge(pressed)
				}
			},
			ReportWindowFocusedChallenge: func(challengeID string, epoch uint64, focused bool) {
				if hb := liveBroker.Load(); hb != nil {
					hb.SetApprovalWindowFocusedForChallenge(challengeID, epoch, focused)
				}
			},
		}, logger)
		orchCfg.InProcessApproval = inProcessApprovalBridge{ctrl: approvalCtrl}
		orchCfg.OnExecutionReady = func(hb *brokerhost.HostedBroker) {
			liveBroker.Store(hb)
		}
		orchCfg.InProcessUIRunner = func(uiCtx context.Context, start launcher.InProcessUIStart) error {
			return runInProcessUI(uiCtx, start, approvalCtrl, logger)
		}
	}

	orch, err := launcher.New(orchCfg)
	if err != nil {
		logger.Error("failed to initialize dive-launcher orchestrator", "err", err)
		return 1
	}
	defer func() { _ = orch.Close(context.Background()) }()

	if *mcpStdio {
		if err := orch.RunMCPStdioWithTier(ctx, true, initialTier); err != nil {
			logger.Error("mcp stdio session exited with error", "err", err)
			return 1
		}
		return 0
	}

	var uiArgs []string
	if *langFlag != "" {
		uiArgs = append(uiArgs, "-lang", *langFlag)
	}
	if *configFlag != "" {
		uiArgs = append(uiArgs, "-config", *configFlag)
	}
	if *afterTCCFlag {
		uiArgs = append(uiArgs, "-after-tcc-restart")
	}
	if *providerFlag != "" {
		uiArgs = append(uiArgs, "-provider", *providerFlag)
	}
	if *sandboxFlag != "" {
		uiArgs = append(uiArgs, "-sandbox", *sandboxFlag)
	}

	startExec := false
	if !buildflags.DisableControlledExecution && !*readonlyFlag && !cfgLoadReadOnly {
		if *acceptExec || loadedCfg.Execution.EffectiveStartupMode() != config.ExecutionModeReadOnly {
			startExec = true
		}
	}

	if err := orch.RunUIWithOptions(ctx, uiArgs, startExec, initialTier); err != nil {
		logger.Error("dive-launcher exited with error", "err", err)
		return 1
	}
	return 0
}
