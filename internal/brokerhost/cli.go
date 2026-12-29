package brokerhost

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/executor"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/store"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func runHardwareProbe(logger *slog.Logger, extraExcludePID int, probeFrames int) int {
	if probeFrames < 1 {
		probeFrames = 1
	}
	if probeFrames > 10 {
		probeFrames = 10
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(6+probeFrames*2)*time.Second)
	defer cancel()

	var excludePIDs []int
	if extraExcludePID > 0 {
		excludePIDs = []int{extraExcludePID}
	}
	obs := observe.New(observe.Options{
		ExcludePIDs:      excludePIDs,
		PortalTokenStore: newPortalTokenStore(),
	})
	defer obs.Close()
	rep := obs.Probe(ctx, "m0-probe", 1)
	if rep.Err != "" {
		rep.Err = telemetry.RedactString(rep.Err)
	}

	type warmFrameMetric struct {
		TotalMS            float64 `json:"total_ms"`
		BackendCaptureMS   float64 `json:"backend_capture_ms"`
		PrivacyComposeMS   float64 `json:"privacy_compose_ms"`
		EncodedBytes       int     `json:"encoded_bytes"`
		NonBlackPixelRatio float64 `json:"non_black_pixel_ratio"`
	}
	var warmFrameDurationsMS []float64
	var warmMetrics []warmFrameMetric
	if rep.Err == "" && probeFrames > 1 {
		warmFrameDurationsMS = make([]float64, 0, probeFrames-1)
		warmMetrics = make([]warmFrameMetric, 0, probeFrames-1)
		for i := 2; i <= probeFrames; i++ {
			wrep := obs.Probe(ctx, "m0-probe", uint64(i))
			elapsedMS := float64(wrep.CaptureDuration.Microseconds()) / 1000.0
			warmFrameDurationsMS = append(warmFrameDurationsMS, elapsedMS)
			warmMetrics = append(warmMetrics, warmFrameMetric{
				TotalMS:            elapsedMS,
				BackendCaptureMS:   wrep.BackendCaptureMS,
				PrivacyComposeMS:   wrep.PrivacyComposeMS,
				EncodedBytes:       wrep.EncodedBytes,
				NonBlackPixelRatio: wrep.NonBlackPixelRatio,
			})
			if wrep.Err != "" {
				rep.Err = telemetry.RedactString(wrep.Err)
				break
			}
		}
	}

	watcher := takeover.New(takeover.Options{})
	watchCtx, watchCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	watchErr := watcher.Start(watchCtx, func(_ ports.TakeoverSignal) {})
	var watchHealthy bool
	var beats uint64
	if watchErr == nil {
		// Verify sustained periodic heartbeats (not just the initial startup beat) before stopping.
		deadline := time.Now().Add(650 * time.Millisecond)
		for time.Now().Before(deadline) {
			if watcher.BeatCount() >= 2 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		watchHealthy = watcher.Healthy()
		beats = watcher.BeatCount()
	}
	watchCancel()
	watcher.Wait()

	type probeOutput struct {
		Observe              observe.ProbeReport `json:"observe"`
		WarmFrameDurationsMS []float64           `json:"warm_frame_durations_ms,omitempty"`
		WarmFrameMetrics     []warmFrameMetric   `json:"warm_frame_metrics,omitempty"`
		TakeoverHealthy      bool                `json:"takeover_healthy"`
		TakeoverBeats        uint64              `json:"takeover_beats"`
		TakeoverErr          string              `json:"takeover_err,omitempty"`
	}
	out := probeOutput{
		Observe:              rep,
		WarmFrameDurationsMS: warmFrameDurationsMS,
		WarmFrameMetrics:     warmMetrics,
		TakeoverHealthy:      watchHealthy,
		TakeoverBeats:        beats,
	}
	if watchErr != nil {
		out.TakeoverErr = telemetry.RedactString(watchErr.Error())
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		logger.Error("encode probe report failed", "err", err)
		return 1
	}
	// Fail-closed exit status: BOTH observation and sustained takeover monitoring MUST succeed.
	if rep.Err != "" || watchErr != nil || !watchHealthy || beats < 2 {
		return 1
	}
	return 0
}

func runServeDaemon(logger *slog.Logger, socketPath, sessionID, dbPath, ledgerPath, configPath string, stdinBootstrap bool, approvalTier broker.ApprovalTier) int {
	if _, err := parseApprovalTierFlag(string(approvalTier)); err != nil {
		logger.Error("fail-closed: invalid approval tier", "tier", approvalTier, "err", err)
		return 1
	}
	if isPrivilegedApprovalTier(approvalTier) && !stdinBootstrap {
		logger.Error("fail-closed: -approval-tier=relaxed_safe|full_auto is permitted only with -serve and -launcher-stdin-bootstrap=true")
		return 1
	}
	binDir, err := resolveBrokerBinDir()
	if err != nil {
		logger.Error("fail-closed: cannot resolve trusted sibling binary dir", "err", err)
		return 1
	}

	// Codex P0-03: Validate inherited launcher bootstrap + parent PID + exact dive-launcher basename
	// BEFORE opening SQLite, binding any IPC socket, or starting OS monitors!
	var boot ipc.LauncherBootstrap
	var bootSecret []byte
	if stdinBootstrap {
		var bErr error
		boot, bootSecret, bErr = ipc.ReadBootstrapFromReader(os.Stdin)
		if bErr != nil {
			logger.Error("fail-closed: read inherited launcher bootstrap failed", "err", bErr)
			return 1
		}
		defer clear(bootSecret)
		ppid, pErr := actualParentPID()
		if pErr != nil || ppid != boot.LauncherPID {
			logger.Error("fail-closed: bootstrap launcher PID does not match actual OS parent PID", "claimed", boot.LauncherPID, "ppid", ppid, "err", pErr)
			return 1
		}
		canonLauncher, lErr := filepath.EvalSymlinks(boot.LauncherBinary)
		if lErr != nil || filepath.Clean(filepath.Dir(canonLauncher)) != binDir {
			logger.Error("fail-closed: bootstrap launcher binary outside trusted sibling dir")
			return 1
		}
		base := filepath.Base(canonLauncher)
		if (runtime.GOOS == "windows" && !strings.EqualFold(base, "dive-launcher.exe")) ||
			(runtime.GOOS != "windows" && base != "dive-launcher") {
			logger.Error("fail-closed: bootstrap binary is not dive-launcher", "base", base)
			return 1
		}
	}

	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		logger.Error("fail-closed: cannot resolve user config directory for durable state", "err", err)
		return 1
	}
	var ownSocketDir string
	if socketPath == "" {
		// Codex P1-05: Always use a dedicated private subdir, never OS TempDir root.
		sDir, mErr := os.MkdirTemp("", "dv-b-")
		if mErr != nil {
			logger.Error("fail-closed: create private broker socket dir failed", "err", mErr)
			return 1
		}
		if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(sDir, "b.sock")) != nil {
			_ = os.RemoveAll(sDir)
			sDir, mErr = os.MkdirTemp("/tmp", "dv-b-")
			if mErr != nil {
				logger.Error("fail-closed: create fallback /tmp broker socket dir failed", "err", mErr)
				return 1
			}
		}
		ownSocketDir = sDir
		defer func() { _ = os.RemoveAll(ownSocketDir) }()
		socketPath = filepath.Join(sDir, "b.sock")
	}
	if dbPath == "" {
		dbPath = filepath.Join(cfgDir, "DiveMakeup", "state", "divemakeup.db")
	}
	if sessionID == "" {
		sessionID = fmt.Sprintf("broker-%d", time.Now().Unix())
	}

	// Pass empty instanceID so store.Open ALWAYS mints a unique CSPRNG fencing ID independent of sessionID (Codex P1-9, Pi P1-3).
	taskStore, err := store.Open(dbPath, "")
	if err != nil {
		logger.Error("fail-closed: open authoritative SQLite WAL store failed", "err", err)
		return 1
	}
	defer func() { _ = taskStore.Close() }()
	if recovered, rErr := taskStore.RecoverInterruptedTasks(context.Background()); rErr != nil {
		logger.Error("fail-closed: fenced recovery of interrupted tasks failed", "err", rErr)
		return 1
	} else if recovered > 0 {
		logger.Warn("recovered interrupted tasks from previous broker instance (paused for user resume)", "count", recovered)
	}

	sourceTag, err := mintRandomSourceTag()
	if err != nil {
		logger.Error("fail-closed: cannot mint CSPRNG source tag", "err", err)
		return 1
	}
	epochs := domain.NewEpochController()
	ledger := broker.NewInputLedger(sessionID, epochs.Current(), ledgerPath)
	rec := telemetry.NewRecorder(1024)
	portalTokenStore := newPortalTokenStore()
	obs := observe.New(observe.Options{PortalTokenStore: portalTokenStore})
	obs.SetAllowSensitiveCapture(approvalTier == broker.ApprovalTierFullAuto)
	defer obs.Close()
	// Dedicated observer with NO extra excluded PIDs so WindowLock sees Dive Makeup's own UI/approval
	// windows when they are foreground and rejects locking onto them via isSelfPID.
	lockObs := observe.New(observe.Options{PortalTokenStore: portalTokenStore})
	defer lockObs.Close()

	var (
		liveLang       atomic.Value
		liveSafetyMode atomic.Value
		liveDaemon     atomic.Pointer[broker.Daemon]
		cfgModMu       sync.Mutex
		lastCfgStamp   cfgFileStamp
		cfgEverExisted bool
		cfgStore       *config.Store
	)
	liveLang.Store("")
	liveSafetyMode.Store(safetyModeFromTier(approvalTier))
	if cs, csErr := config.NewStore(configPath); csErr == nil {
		cfgStore = cs
	}

	var excludeTracker brokerExcludeTracker
	syncExcludedPIDs := func(pids []int) {
		obs.SetExtraExcludePIDs(pids)
		if d := liveDaemon.Load(); d != nil {
			d.Broker().SetSelfPIDs(pids)
		}
	}
	if stdinBootstrap {
		excludeTracker.setLauncherAndUI(boot.LauncherPID, boot.UIPID, syncExcludedPIDs)
	}

	var watcher *takeover.Watcher
	var layoutMu sync.RWMutex
	var lastTiles []domain.DisplayTransform
	exec := executor.New(executor.Options{
		SourceTag: sourceTag,
		OnAutomationState: func(active bool) {
			if watcher != nil {
				watcher.SetAutomationActive(active)
			}
		},
		IsUserMouseButtonHeld: func() bool {
			return watcher != nil && watcher.IsMouseButtonHeld()
		},
	})
	prepExec, hasPrepExec := exec.(executor.PreparableExecutor)
	ctx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	maybePrepareWayland := func(mode string) {
		if !hasPrepExec || runtime.GOOS != "linux" || strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
			return
		}
		if strings.EqualFold(strings.TrimSpace(mode), "read_only") {
			return
		}
		go func() {
			prepCtx, prepCancel := context.WithTimeout(ctx, 30*time.Second)
			defer prepCancel()
			if pErr := prepExec.Prepare(prepCtx); pErr != nil {
				logger.Warn("wayland executor prepare deferred", "err", pErr)
			}
		}()
	}

	liveVerifier := func(ctx context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
		if d := liveDaemon.Load(); d != nil {
			if d.Broker().IsReadOnlyLocked() {
				obs.SetAllowSensitiveCapture(false)
				liveSafetyMode.Store("read_only")
			} else {
				t := d.Broker().ApprovalTier()
				obs.SetAllowSensitiveCapture(t == broker.ApprovalTierFullAuto)
				liveSafetyMode.Store(safetyModeFromTier(t))
			}
		}
		capReq := ports.CaptureRequest{
			SessionID: p.SessionID,
			Epoch:     p.Epoch,
			ShareMode: domain.ShareFollowActive,
		}
		if p.Action.DisplayID != "" {
			capReq.ShareMode = domain.SharePinnedDisplay
			capReq.AuthorizedDisplayIDs = []string{p.Action.DisplayID}
		}
		var (
			snap domain.ObservationSnapshot
			err  error
		)
		if actionHasTargetPoint(p.Action) {
			snap, err = obs.Capture(ctx, capReq)
		} else {
			// Structural non-pointer-patch actions (scroll, text, hotkey, press, open_url, open_app,
			// focus_window) use computeStructuralWindowDigest without touching raw screen pixels,
			// avoiding duplicate ScreenCaptureKit/DXGI stalls while enforcing 100% of target/privacy gates.
			snap, err = obs.CaptureMetadata(ctx, capReq)
		}
		if err != nil {
			return domain.ObservationSnapshot{}, err
		}
		if snap.ObservationID == "" {
			snap.ObservationID = fmt.Sprintf("obs-%d", time.Now().UnixNano())
		}
		if p.Action.Kind == domain.ActionFocusWindow && strings.TrimSpace(p.Action.TargetWindowID) != "" {
			if targetWin, lErr := obs.LookupWindow(ctx, p.Action.TargetWindowID); lErr == nil {
				snap.FocusTargetWindow = &targetWin
			}
		}
		if len(snap.Layout.Tiles) > 0 {
			tilesCopy := slices.Clone(snap.Layout.Tiles)
			layoutMu.Lock()
			lastTiles = tilesCopy
			layoutMu.Unlock()
		}
		snap.TargetRegionDigest = computeSnapshotTargetDigest(p, snap)
		return snap, nil
	}

	windowLockObserver := func(ctx context.Context) (domain.ObservationSnapshot, error) {
		win, err := lockObs.ActiveWindow(ctx, 0)
		if err != nil {
			return domain.ObservationSnapshot{}, err
		}
		return domain.ObservationSnapshot{
			SessionID:       sessionID,
			Epoch:           epochs.Current(),
			DisplayRevision: obs.DisplayRevision(),
			TargetRevision:  obs.TargetRevision(),
			CapturedAt:      time.Now(),
			ActiveWindow:    win,
		}, nil
	}

	brokerObserver := func(ctx context.Context, includeImage bool, _ int) (domain.ObservationSnapshot, error) {
		if d := liveDaemon.Load(); d != nil {
			if d.Broker().IsReadOnlyLocked() {
				obs.SetAllowSensitiveCapture(false)
			} else {
				obs.SetAllowSensitiveCapture(d.Broker().ApprovalTier() == broker.ApprovalTierFullAuto)
			}
		}
		capReq := ports.CaptureRequest{
			SessionID: sessionID,
			Epoch:     epochs.Current(),
			ShareMode: domain.ShareFollowActive,
		}
		if !includeImage {
			return obs.CaptureMetadata(ctx, capReq)
		}
		return obs.Capture(ctx, capReq)
	}

	var initialAccessPolicy *broker.AppDomainPolicy
	if cfgStore != nil {
		if loadRes, lErr := cfgStore.Load(); lErr == nil && !loadRes.ReadError && !loadRes.RecoveredFromCorrupt {
			if pol, pErr := broker.NewAppDomainPolicy(loadRes.Config.AccessControl); pErr == nil {
				initialAccessPolicy = pol
			} else {
				logger.Warn("initial access policy invalid; starting with empty policy", "err", pErr)
			}
		}
	}
	if initialAccessPolicy == nil {
		initialAccessPolicy, _ = broker.NewAppDomainPolicy(config.AccessControlConfig{})
	}

	daemon, err := broker.NewDaemon(broker.DaemonConfig{
		SocketPath:    socketPath,
		Store:         taskStore,
		AllowedBinDir: binDir,
		TicketDir:     filepath.Join(filepath.Dir(socketPath), "t"),
		BrokerConfig: broker.Config{
			SessionID:              sessionID,
			Epochs:                 epochs,
			Ledger:                 ledger,
			Executor:               exec,
			Verifier:               liveVerifier,
			WindowLockObserver:     windowLockObserver,
			ObserverFn:             brokerObserver,
			Observer:               obs,
			AccessPolicy:           initialAccessPolicy,
			PreDispatchSettleDelay: 35 * time.Millisecond, // Pi Shard 1 P1-1: single-capture JPEG patch verification active in production.
			PostApprovalFocusWait:  broker.DefaultPostApprovalFocusWait,
			Telemetry:              rec,
			RelaxedApproval:        approvalTier == broker.ApprovalTierRelaxedSafe || approvalTier == broker.ApprovalTierFullAuto,
			LockdownModeEnabled:    executor.DetectDarwinLockdownMode(),
			CurrentLangFn: func() string {
				if v, ok := liveLang.Load().(string); ok {
					return v
				}
				return ""
			},
			CurrentSafetyModeFn: func() string {
				if v, ok := liveSafetyMode.Load().(string); ok && v != "" {
					return v
				}
				return safetyModeFromTier(approvalTier)
			},
			OnSafetyModeChange: func(mode string) error {
				norm := strings.ToLower(strings.TrimSpace(mode))
				switch norm {
				case "full_auto", "relaxed_safe", "standard", "read_only":
				default:
					return broker.ErrInvalidApprovalTier
				}
				if cfgStore != nil {
					loadRes, loadErr := cfgStore.Load()
					if loadErr != nil {
						logger.Warn("safety mode change: load config failed", "mode", norm, "err", loadErr)
						return loadErr
					}
					cfg := loadRes.Config
					switch norm {
					case "full_auto":
						cfg.Execution.StartupMode = config.ExecutionModeAuto
						cfg.Execution.ApprovalTier = config.ApprovalPolicyFullAuto
					case "relaxed_safe":
						cfg.Execution.StartupMode = config.ExecutionModeAuto
						cfg.Execution.ApprovalTier = config.ApprovalPolicyRelaxedSafe
					case "standard":
						cfg.Execution.StartupMode = config.ExecutionModeApproval
						cfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
					case "read_only":
						cfg.Execution.StartupMode = config.ExecutionModeReadOnly
						if cfg.Execution.ApprovalTier == config.ApprovalPolicyFullAuto {
							cfg.Execution.ApprovalTier = config.ApprovalPolicyRelaxedSafe
						}
					}
					if saveErr := cfgStore.Save(cfg); saveErr != nil {
						logger.Warn("safety mode change: save config failed", "mode", norm, "err", saveErr)
						if norm == "read_only" {
							obs.SetAllowSensitiveCapture(false)
							liveSafetyMode.Store(norm)
						}
						return saveErr
					}
					cfgModMu.Lock()
					lastCfgStamp = cfgFileStamp{}
					cfgEverExisted = true
					cfgModMu.Unlock()
				}
				obs.SetAllowSensitiveCapture(norm == "full_auto")
				liveSafetyMode.Store(norm)
				maybePrepareWayland(norm)
				return nil
			},
		},
		OnApprovalStart: func(ttl time.Duration) {
			if watcher != nil {
				// Fail closed until cmd/dive-approval reports its real outer window bounds
				// right before showing the dialog.
				watcher.SetApprovalWindowRect(domain.Rect{})
				watcher.SetApprovalInProgress(ttl)
			}
		},
		OnApprovalBounds: func(logicalBounds domain.Rect) {
			if watcher == nil {
				return
			}
			var tiles []domain.DisplayTransform
			if domain.DesktopUsesPhysicalCoords(runtime.GOOS) {
				// Prefer live display enumeration on Windows so DPI/monitor changes take effect immediately;
				// fall back to last captured layout tiles if Displays fails.
				dCtx, dCancel := context.WithTimeout(ctx, 200*time.Millisecond)
				if displays, dErr := obs.Displays(dCtx); dErr == nil && len(displays) > 0 {
					tiles = displayTransformsFromInfo(displays)
				}
				dCancel()
				if len(tiles) == 0 {
					layoutMu.RLock()
					tiles = slices.Clone(lastTiles)
					layoutMu.RUnlock()
				}
			}
			if watcherRect := mapLogicalApprovalRectToWatcherSpace(logicalBounds, tiles, runtime.GOOS); watcherRect.Valid() {
				watcher.SetApprovalWindowRect(watcherRect)
			} else {
				watcher.SetApprovalWindowRect(domain.Rect{})
			}
		},
		OnApprovalPointerEdge: func(pressed bool) {
			if watcher != nil {
				watcher.NotifyApprovalWindowPointerEdge(pressed)
			}
		},
		OnApprovalFocusChallenge: func(cid string, epoch uint64, focused bool) {
			if watcher != nil {
				watcher.SetApprovalWindowFocusedForChallenge(cid, epoch, focused)
			}
		},
		OnApprovalEnd: func() {
			if watcher != nil {
				watcher.ClearApprovalInProgress()
			}
		},
		OnApprovalConnected: func(pid int) {
			// Codex P1-25: exclude isolated dive-approval alongside dive-launcher and dive UI.
			if pid > 0 {
				excludeTracker.setApprovalPID(pid, syncExcludedPIDs)
			}
		},
		OnApprovalDisconnect: func(pid int) {
			if watcher != nil {
				watcher.SetApprovalWindowFocused(false)
			}
			// Clear ONLY approvalPID when it matches the disconnecting peer; keep LauncherPID and UIPID excluded.
			excludeTracker.clearApprovalPIDIfMatch(pid, syncExcludedPIDs)
		},
		OnUIPIDUpdated: func(pid int) {
			if pid > 0 {
				excludeTracker.setUIPID(pid, syncExcludedPIDs)
			}
		},
		OnShutdown: func() {
			stopSig()
		},
	})
	if err != nil {
		logger.Error("failed to start broker daemon", "err", err)
		return 1
	}
	liveDaemon.Store(daemon)
	if runtime.GOOS == "linux" && obs.BackendName() == "linux-wayland-portal-pipewire" {
		daemon.Broker().SetAllowWaylandDesktopPseudoWindow(true)
	}
	if stdinBootstrap {
		daemon.Broker().SetSelfPIDs(excludeTracker.setLauncherAndUI(boot.LauncherPID, boot.UIPID, nil))
	}
	defer func() { _ = daemon.Close() }()
	if err := daemon.Broker().SetApprovalTier(approvalTier); err != nil {
		logger.Error("fail-closed: apply approval tier failed", "tier", approvalTier, "err", err)
		return 1
	}

	if stdinBootstrap {
		if err := daemon.RegisterLauncherBootstrap(boot, bootSecret); err != nil {
			logger.Error("fail-closed: register launcher bootstrap failed", "err", err)
			return 1
		}
		clear(bootSecret)
		logger.Info("registered sole verified RoleLauncher via inherited pipe", "launcher_pid", boot.LauncherPID)
		// Codex P1-16: Fail-closed initial connect watchdog so broker exits cleanly if launcher crashes before dialing.
		go func() {
			timer := time.NewTimer(30 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if !daemon.LauncherConnected() {
					logger.Error("fail-closed: RoleLauncher never authenticated within 30s; shutting down broker")
					stopSig()
				}
			}
		}()
	}

	// Fail-closed startup: Takeover monitor MUST start healthy before SafetyBroker unlocks writes.
	watcher = takeover.New(takeover.Options{
		ExpectedSourceTag: sourceTag,
		OnHealthChange: func(healthy bool) {
			daemon.Broker().SetTakeoverMonitorHealthy(healthy)
			if !healthy {
				logger.Warn("takeover monitor degraded; write execution locked fail-closed")
			}
		},
	})
	// Default to Opensky-style mouse coexistence mode in production daemon, then sync user config
	// (including GentleMouseDeadZonePx, live MouseTakeoverMode, language, and execution tier changes).
	watcher.SetMouseMode(takeover.MouseModeCoexist)
	if cfgStore != nil {
		cfgModMu.Lock()
		ok, stamp := applyBrokerConfigReload(logger, cfgStore, daemon.Broker(), obs, watcher, &liveLang, &liveSafetyMode, true, &cfgEverExisted)
		if ok {
			lastCfgStamp = stamp
		}
		cfgModMu.Unlock()
		go func() {
			ticker := time.NewTicker(1500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					fi, stErr := os.Lstat(cfgStore.Path())
					if stErr != nil {
						if errors.Is(stErr, os.ErrNotExist) {
							cfgModMu.Lock()
							wasExisting := cfgEverExisted
							hadStamp := lastCfgStamp.exists
							if wasExisting && hadStamp {
								lastCfgStamp = cfgFileStamp{}
							}
							cfgModMu.Unlock()
							if wasExisting && hadStamp {
								logger.Warn("broker config file disappeared after existing; locking fail-closed")
								lockBrokerFailClosed(daemon.Broker(), obs, &liveSafetyMode, logger)
							}
							continue
						}
						logger.Warn("broker config stat failed; locking fail-closed", "err", stErr)
						lockBrokerFailClosed(daemon.Broker(), obs, &liveSafetyMode, logger)
						cfgModMu.Lock()
						lastCfgStamp = cfgFileStamp{}
						cfgModMu.Unlock()
						continue
					}
					if fi.Mode()&os.ModeSymlink != 0 {
						logger.Warn("broker config path is a symlink; locking fail-closed")
						lockBrokerFailClosed(daemon.Broker(), obs, &liveSafetyMode, logger)
						cfgModMu.Lock()
						lastCfgStamp = cfgFileStamp{}
						cfgModMu.Unlock()
						continue
					}
					curStamp := cfgFileStamp{modTime: fi.ModTime(), size: fi.Size(), exists: true}
					cfgModMu.Lock()
					unchanged := lastCfgStamp.exists && lastCfgStamp.modTime.Equal(curStamp.modTime) && lastCfgStamp.size == curStamp.size
					if unchanged {
						cfgModMu.Unlock()
						continue
					}
					cfgEverExisted = true
					ok, postStamp := applyBrokerConfigReload(logger, cfgStore, daemon.Broker(), obs, watcher, &liveLang, &liveSafetyMode, true, &cfgEverExisted)
					if ok {
						if postStamp.exists {
							lastCfgStamp = postStamp
						} else {
							lastCfgStamp = curStamp
						}
					} else {
						lastCfgStamp = cfgFileStamp{}
					}
					cfgModMu.Unlock()
				}
			}
		}()
	}
	// Reset dead-zone baseline/window on EVERY monotonic epoch revocation (Pi Shard 1 P2-3).
	epochCh, unsubEpoch := epochs.Subscribe()
	defer unsubEpoch()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-epochCh:
				if !ok {
					return
				}
				watcher.ResetDeadZoneOnEpochChange()
			}
		}
	}()
	if err := watcher.Start(ctx, func(sig ports.TakeoverSignal) {
		if !shouldHandleTakeoverSignal(sig, daemon.Broker().HasActiveWork()) {
			return
		}
		timing := daemon.Broker().HandleTakeover(sig.Reason, sig.Detail)
		logger.Info("human takeover handled",
			"reason", sig.Reason,
			"detail", sig.Detail,
			"old_epoch", timing.OldEpoch,
			"new_epoch", timing.NewEpoch,
			"t0_to_t3", timing.T0ToT3,
		)
	}); err != nil {
		logger.Error("takeover watcher failed to start (fail-closed, staying locked)", "err", err)
		return 1
	}
	defer func() {
		stopSig()
		watcher.Wait()
	}()

	if !daemon.Broker().IsReadOnlyLocked() {
		mode, _ := liveSafetyMode.Load().(string)
		maybePrepareWayland(mode)
	}

	logger.Info("dive-broker serving authenticated local IPC",
		"socket", daemon.Server().SocketPath(),
		"session_id", sessionID,
		"approval_tier", daemon.Broker().ApprovalTier(),
		"sqlite_version", taskStore.SQLiteVersion(),
		"pid", os.Getpid(),
	)

	<-ctx.Done()
	timing := daemon.Broker().BeginDrainAndShutdown(domain.RevokeAppShutdownUpdate, "broker shutdown")
	if timing.CleanupErr != nil {
		logger.Error("shutdown ledger cleanup failed", "err", timing.CleanupErr)
		return 1
	}
	logger.Info("dive-broker stopped cleanly", "final_epoch", timing.NewEpoch)
	return 0
}

// RunCLI executes the dive-broker CLI entrypoint using an isolated FlagSet so embedded callers
// do not mutate flag.CommandLine or exit the process directly.
func RunCLI(args []string) int {
	platform.IgnoreSIGPIPE()
	safeStderr := platform.NewSafeStderrWriter(os.Stderr)
	fs := flag.NewFlagSet("dive-broker", flag.ContinueOnError)
	fs.SetOutput(safeStderr)

	smoke := fs.Bool("smoke", true, "Run M0 headless SafetyBroker smoke self-check")
	probe := fs.Bool("probe", false, "Run real-OS read-only observe & takeover probe (macOS/Windows)")
	serve := fs.Bool("serve", false, "Run M1.5 authenticated local IPC SafetyBroker daemon")
	socketPath := fs.String("socket", "", "Owner-only short AF_UNIX socket path (<=96 bytes) for -serve mode")
	dbPath := fs.String("db", "", "Owner-only SQLite WAL database path for -serve mode")
	sessionID := fs.String("session", "", "Explicit broker session ID for -serve mode")
	stdinBootstrap := fs.Bool("launcher-stdin-bootstrap", false, "Read sole RoleLauncher bootstrap secret once from inherited stdin pipe")
	approvalTier := fs.String("approval-tier", string(broker.ApprovalTierStandard), "Initial approval tier for -serve mode (standard, strict, or relaxed_safe/full_auto with -launcher-stdin-bootstrap)")
	excludePID := fs.Int("exclude-pid", 0, "Optional external GUI PID to exclude during -probe capture self-pollution verification")
	probeFrames := fs.Int("probe-frames", 1, "Number of captures (1..10) to run within one warm Observer during -probe")
	ledgerPath := fs.String("ledger-snapshot", "", "Optional path to persist InputLedger crash-recovery snapshot")
	configFlag := fs.String("config", "", "Optional path to config.json")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	logger := slog.New(slog.NewTextHandler(safeStderr, nil))
	parsedTier, tierErr := parseApprovalTierFlag(*approvalTier)
	if tierErr != nil {
		logger.Error("fail-closed: invalid -approval-tier value", "tier", *approvalTier, "err", tierErr)
		return 1
	}
	if isPrivilegedApprovalTier(parsedTier) && (!*serve || !*stdinBootstrap) {
		logger.Error("fail-closed: -approval-tier=relaxed_safe|full_auto is permitted only with -serve and -launcher-stdin-bootstrap=true")
		return 1
	}
	if *probe {
		return runHardwareProbe(logger, *excludePID, *probeFrames)
	}
	if *serve {
		return runServeDaemon(logger, *socketPath, *sessionID, *dbPath, *ledgerPath, *configFlag, *stdinBootstrap, parsedTier)
	}

	epochs := domain.NewEpochController()
	ledger := broker.NewInputLedger("m0-broker", epochs.Current(), *ledgerPath)
	auth := ipc.NewAuthenticator(30 * time.Second)
	rec := telemetry.NewRecorder(256)

	sb, err := broker.NewSafetyBroker(broker.Config{
		SessionID: "m0-broker",
		Epochs:    epochs,
		Ledger:    ledger,
		Executor:  smokeNoopExecutor{},
		Verifier:  smokeVerifier,
		Telemetry: rec,
	})
	if err != nil {
		logger.Error("failed to initialize safety broker", "err", err)
		return 1
	}

	if *smoke {
		sb.SetTakeoverMonitorHealthy(true)
		exePath, err := os.Executable()
		if err != nil || exePath == "" {
			exePath = "dive-broker"
		}
		if _, err := auth.RegisterPrincipal("smoke-runtime", domain.RoleRuntime, ipc.PeerIdentity{
			BinaryPath: exePath,
			PID:        os.Getpid(),
		}); err != nil {
			logger.Error("register smoke principal failed", "err", err)
			return 1
		}
		timing := sb.HandleTakeover(domain.RevokeEscPause, "m0 smoke check")
		if timing.CleanupErr != nil {
			logger.Error("takeover cleanup failed", "err", timing.CleanupErr)
			return 1
		}
		_, _ = fmt.Fprintf(safeStderr, "dive-broker ok: epoch=%d t0_to_t1=%v t0_to_t2=%v t0_to_t3=%v\n",
			timing.NewEpoch, timing.T0ToT1, timing.T0ToT2, timing.T0ToT3)
	}
	return 0
}
