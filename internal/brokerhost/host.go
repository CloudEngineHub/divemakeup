package brokerhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/executor"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/notes"
	"github.com/web-casa/divemakeup/internal/platform"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/store"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// InProcessApprovalBridge dispatches approval challenges directly to an in-process UI
// without spawning an isolated dive-approval subprocess.
type InProcessApprovalBridge interface {
	ShowApproval(prompt broker.ApprovalPrompt)
	ClearChallenges()
}

// HostedConfig configures an embedded, zero-MyGo SafetyBroker host.
type HostedConfig struct {
	SocketPath                  string
	DBPath                      string
	NotesDataDir                string
	SessionID                   string
	LedgerSnapshotPath          string
	ConfigPath                  string
	ApprovalTier                string
	AllowedBinDir               string
	TicketDir                   string
	RuntimeDir                  string
	ExcludePIDs                 []int
	Logger                      *slog.Logger
	RequireHealthyTakeover      bool
	DisableLocalIPC             bool
	InProcessApproval           InProcessApprovalBridge
	OnApprovalChallengeFallback func(prompt broker.ApprovalPrompt)
	OnHardTakeover              func(reason domain.RevocationReason, detail string)
	OnTakeover                  func(reason domain.RevocationReason, detail string)
	OnSafetyModeChange          func(mode string) error
	CurrentLangFn               func() string
	CurrentSafetyModeFn         func() string
	MouseMode                   string
	Observer                    *observe.Observer
	ObserverFn                  func(ctx context.Context, includeImage bool, maxEdge int) (domain.ObservationSnapshot, error)
	AXSnapshotFn                func(ctx context.Context, pid int) (observe.AXSnapshot, error)
	Watcher                     *takeover.Watcher
	Executor                    broker.Executor
	Verifier                    broker.TargetVerifier
	NowFn                       func() time.Time
}

func resolveNotesDataDir(cfg HostedConfig, dbPath string) string {
	if d := strings.TrimSpace(cfg.NotesDataDir); d != "" {
		return d
	}
	if cp := strings.TrimSpace(cfg.ConfigPath); cp != "" {
		return filepath.Dir(cp)
	}
	dbClean := filepath.Clean(dbPath)
	dbDir := filepath.Dir(dbClean)
	if strings.EqualFold(filepath.Base(dbDir), "state") && strings.EqualFold(filepath.Base(dbClean), "divemakeup.db") {
		parent := filepath.Dir(dbDir)
		if parent != "" && parent != dbDir {
			return parent
		}
	}
	return dbDir
}

// HostedBroker owns the in-process SafetyBroker, durable SQLite WAL store, read-only observer,
// takeover watcher, optional authenticated local IPC daemon, and live policy reload loop.
type HostedBroker struct {
	cfg            HostedConfig
	logger         *slog.Logger
	broker         *broker.SafetyBroker
	daemon         *broker.Daemon
	store          *store.Store
	notesRepo      *notes.Repository
	epochs         *domain.EpochController
	watcher        *takeover.Watcher
	obs            *observe.Observer
	lockObs        *observe.Observer
	ownsObs        bool
	ownsLockObs    bool
	watcherStarted bool
	cfgStore       *config.Store
	allowedBinDir  string
	ticketDir      string
	ownSocketDir   string
	nowFn          func() time.Time

	liveLang       atomic.Value
	liveSafetyMode atomic.Value
	liveDaemon     atomic.Pointer[broker.Daemon]

	excludeTracker brokerExcludeTracker
	layoutMu       sync.RWMutex
	lastTiles      []domain.DisplayTransform

	cfgModMu       sync.Mutex
	lastCfgStamp   cfgFileStamp
	cfgEverExisted bool

	mu        sync.Mutex
	closed    bool
	closeErr  error
	closeOnce sync.Once
	closeDone chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	bgWG   sync.WaitGroup
}

// Start initializes and starts a HostedBroker. On failure all acquired resources are released.
func Start(ctx context.Context, cfg HostedConfig) (*HostedBroker, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), nil))
	}

	rawTier := strings.TrimSpace(cfg.ApprovalTier)
	if rawTier == "" {
		rawTier = string(broker.ApprovalTierStandard)
	}
	parsedTier, err := parseApprovalTierFlag(rawTier)
	if err != nil {
		return nil, fmt.Errorf("brokerhost: invalid approval tier %q: %w", rawTier, err)
	}

	allowedBinDir := strings.TrimSpace(cfg.AllowedBinDir)
	if allowedBinDir == "" {
		resolved, rErr := resolveBrokerBinDir()
		if rErr != nil {
			return nil, fmt.Errorf("brokerhost: resolve allowed binary dir: %w", rErr)
		}
		allowedBinDir = resolved
	} else {
		if resolved, rErr := filepath.EvalSymlinks(allowedBinDir); rErr == nil && resolved != "" {
			allowedBinDir = resolved
		}
		allowedBinDir = filepath.Clean(allowedBinDir)
	}

	hostCtx, cancel := context.WithCancel(ctx)
	h := &HostedBroker{
		cfg:           cfg,
		logger:        logger,
		allowedBinDir: allowedBinDir,
		nowFn:         cfg.NowFn,
		closeDone:     make(chan struct{}),
		ctx:           hostCtx,
		cancel:        cancel,
	}
	if h.nowFn == nil {
		h.nowFn = time.Now
	}

	success := false
	defer func() {
		if !success {
			_ = h.Close(context.Background())
		}
	}()

	socketPath := strings.TrimSpace(cfg.SocketPath)
	if !cfg.DisableLocalIPC && socketPath == "" {
		if rt := strings.TrimSpace(cfg.RuntimeDir); rt != "" {
			candidate := filepath.Join(rt, "b.sock")
			if runtime.GOOS == "windows" || ipc.ValidateSocketPath(candidate) == nil {
				socketPath = candidate
			}
		}
		if socketPath == "" {
			sDir, mErr := os.MkdirTemp("", "dv-b-")
			if mErr != nil {
				return nil, fmt.Errorf("brokerhost: create private socket dir: %w", mErr)
			}
			if runtime.GOOS != "windows" && ipc.ValidateSocketPath(filepath.Join(sDir, "b.sock")) != nil {
				_ = os.RemoveAll(sDir)
				sDir, mErr = os.MkdirTemp("/tmp", "dv-b-")
				if mErr != nil {
					return nil, fmt.Errorf("brokerhost: create fallback /tmp socket dir: %w", mErr)
				}
			}
			h.ownSocketDir = sDir
			socketPath = filepath.Join(sDir, "b.sock")
		}
	}

	ticketDir := strings.TrimSpace(cfg.TicketDir)
	if ticketDir == "" {
		if rt := strings.TrimSpace(cfg.RuntimeDir); rt != "" {
			ticketDir = filepath.Join(rt, "t")
		} else if socketPath != "" {
			ticketDir = filepath.Join(filepath.Dir(socketPath), "t")
		}
	}
	h.ticketDir = ticketDir

	dbPath := strings.TrimSpace(cfg.DBPath)
	if dbPath == "" {
		cfgDir, dErr := os.UserConfigDir()
		if dErr != nil || cfgDir == "" {
			return nil, fmt.Errorf("brokerhost: resolve user config dir for durable state: %w", dErr)
		}
		dbPath = filepath.Join(cfgDir, "DiveMakeup", "state", "divemakeup.db")
	}
	sessionID := strings.TrimSpace(cfg.SessionID)
	if sessionID == "" {
		sessionID = fmt.Sprintf("broker-%d", h.nowFn().Unix())
	}

	// Pass empty instanceID so store.Open ALWAYS mints a unique CSPRNG fencing ID independent of sessionID.
	taskStore, err := store.Open(dbPath, "")
	if err != nil {
		return nil, fmt.Errorf("brokerhost: open SQLite WAL store: %w", err)
	}
	h.store = taskStore
	if recovered, rErr := taskStore.RecoverInterruptedTasks(hostCtx); rErr != nil {
		return nil, fmt.Errorf("brokerhost: recover interrupted tasks: %w", rErr)
	} else if recovered > 0 {
		logger.Warn("recovered interrupted tasks from previous broker instance (paused for user resume)", "count", recovered)
	}

	sourceTag, err := mintRandomSourceTag()
	if err != nil {
		return nil, err
	}

	h.epochs = domain.NewEpochController()
	ledger := broker.NewInputLedger(sessionID, h.epochs.Current(), cfg.LedgerSnapshotPath)
	rec := telemetry.NewRecorder(1024)
	portalTokenStore := newPortalTokenStore()

	if cfg.Observer != nil {
		h.obs = cfg.Observer
		h.lockObs = cfg.Observer
	} else {
		h.obs = observe.New(observe.Options{PortalTokenStore: portalTokenStore})
		h.ownsObs = true
		// Dedicated observer with NO extra excluded PIDs so WindowLock sees Dive Makeup's own
		// UI/approval windows when foreground and rejects locking onto them via isSelfPID.
		h.lockObs = observe.New(observe.Options{PortalTokenStore: portalTokenStore})
		h.ownsLockObs = true
	}
	h.obs.SetAllowSensitiveCapture(parsedTier == broker.ApprovalTierFullAuto)

	h.liveLang.Store("")
	h.liveSafetyMode.Store(safetyModeFromTier(parsedTier))
	if cs, csErr := config.NewStore(cfg.ConfigPath); csErr == nil {
		h.cfgStore = cs
	}

	syncExcludedPIDs := func(pids []int) {
		if h.obs != nil {
			h.obs.SetExtraExcludePIDs(pids)
		}
		if h.broker != nil {
			h.broker.SetSelfPIDs(pids)
		} else if d := h.liveDaemon.Load(); d != nil {
			d.Broker().SetSelfPIDs(pids)
		}
	}
	if len(cfg.ExcludePIDs) > 0 {
		h.excludeTracker.setExtraPIDs(cfg.ExcludePIDs, syncExcludedPIDs)
	}

	exec := cfg.Executor
	if exec == nil {
		exec = executor.New(executor.Options{
			SourceTag: sourceTag,
			OnAutomationState: func(active bool) {
				if h.watcher != nil {
					h.watcher.SetAutomationActive(active)
				}
			},
			IsUserMouseButtonHeld: func() bool {
				return h.watcher != nil && h.watcher.IsMouseButtonHeld()
			},
		})
	}
	prepExec, hasPrepExec := exec.(executor.PreparableExecutor)
	maybePrepareWayland := func(mode string) {
		if !hasPrepExec || runtime.GOOS != "linux" || strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
			return
		}
		if strings.EqualFold(strings.TrimSpace(mode), "read_only") {
			return
		}
		h.bgWG.Add(1)
		go func() {
			defer h.bgWG.Done()
			prepCtx, prepCancel := context.WithTimeout(h.ctx, 30*time.Second)
			defer prepCancel()
			if pErr := prepExec.Prepare(prepCtx); pErr != nil && h.ctx.Err() == nil {
				logger.Warn("wayland executor prepare deferred", "err", pErr)
			}
		}()
	}

	syncSensitiveFromBroker := func() {
		if h.broker == nil {
			return
		}
		if h.broker.IsReadOnlyLocked() {
			h.obs.SetAllowSensitiveCapture(false)
			h.liveSafetyMode.Store("read_only")
		} else {
			t := h.broker.ApprovalTier()
			h.obs.SetAllowSensitiveCapture(t == broker.ApprovalTierFullAuto)
			h.liveSafetyMode.Store(safetyModeFromTier(t))
		}
	}

	verifier := cfg.Verifier
	if verifier == nil {
		verifier = func(vCtx context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			syncSensitiveFromBroker()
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
				cErr error
			)
			if actionHasTargetPoint(p.Action) {
				snap, cErr = h.obs.Capture(vCtx, capReq)
			} else {
				snap, cErr = h.obs.CaptureMetadata(vCtx, capReq)
			}
			if cErr != nil {
				return domain.ObservationSnapshot{}, cErr
			}
			if snap.ObservationID == "" {
				snap.ObservationID = fmt.Sprintf("obs-%d", h.nowFn().UnixNano())
			}
			if p.Action.Kind == domain.ActionFocusWindow && strings.TrimSpace(p.Action.TargetWindowID) != "" {
				if targetWin, lErr := h.obs.LookupWindow(vCtx, p.Action.TargetWindowID); lErr == nil {
					snap.FocusTargetWindow = &targetWin
				}
			}
			if len(snap.Layout.Tiles) > 0 {
				tilesCopy := slices.Clone(snap.Layout.Tiles)
				h.layoutMu.Lock()
				h.lastTiles = tilesCopy
				h.layoutMu.Unlock()
			}
			snap.TargetRegionDigest = computeSnapshotTargetDigest(p, snap)
			return snap, nil
		}
	}

	windowLockObserver := func(lCtx context.Context) (domain.ObservationSnapshot, error) {
		win, lErr := h.lockObs.ActiveWindow(lCtx, 0)
		if lErr != nil {
			return domain.ObservationSnapshot{}, lErr
		}
		return domain.ObservationSnapshot{
			SessionID:       sessionID,
			Epoch:           h.epochs.Current(),
			DisplayRevision: h.obs.DisplayRevision(),
			TargetRevision:  h.obs.TargetRevision(),
			CapturedAt:      h.nowFn(),
			ActiveWindow:    win,
		}, nil
	}

	brokerObserver := cfg.ObserverFn
	if brokerObserver == nil {
		brokerObserver = func(oCtx context.Context, includeImage bool, _ int) (domain.ObservationSnapshot, error) {
			syncSensitiveFromBroker()
			capReq := ports.CaptureRequest{
				SessionID: sessionID,
				Epoch:     h.epochs.Current(),
				ShareMode: domain.ShareFollowActive,
			}
			if !includeImage {
				return h.obs.CaptureMetadata(oCtx, capReq)
			}
			return h.obs.Capture(oCtx, capReq)
		}
	}

	var initialAccessPolicy *broker.AppDomainPolicy
	if h.cfgStore != nil {
		if loadRes, lErr := h.cfgStore.Load(); lErr == nil && !loadRes.ReadError && !loadRes.RecoveredFromCorrupt {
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

	currentLangFn := func() string {
		if cfg.CurrentLangFn != nil {
			if v := cfg.CurrentLangFn(); v != "" {
				return v
			}
		}
		if v, ok := h.liveLang.Load().(string); ok {
			return v
		}
		return ""
	}
	currentSafetyModeFn := func() string {
		if cfg.CurrentSafetyModeFn != nil {
			if v := cfg.CurrentSafetyModeFn(); v != "" {
				return v
			}
		}
		if v, ok := h.liveSafetyMode.Load().(string); ok && v != "" {
			return v
		}
		return safetyModeFromTier(parsedTier)
	}
	onSafetyModeChange := func(mode string) error {
		norm := strings.ToLower(strings.TrimSpace(mode))
		switch norm {
		case "full_auto", "relaxed_safe", "standard", "read_only":
		default:
			return broker.ErrInvalidApprovalTier
		}
		if h.cfgStore != nil {
			loadRes, loadErr := h.cfgStore.Load()
			if loadErr != nil {
				logger.Warn("safety mode change: load config failed", "mode", norm, "err", loadErr)
				if norm == "read_only" {
					h.obs.SetAllowSensitiveCapture(false)
					h.liveSafetyMode.Store(norm)
				}
				return loadErr
			}
			nextCfg := loadRes.Config
			switch norm {
			case "full_auto":
				nextCfg.Execution.StartupMode = config.ExecutionModeAuto
				nextCfg.Execution.ApprovalTier = config.ApprovalPolicyFullAuto
			case "relaxed_safe":
				nextCfg.Execution.StartupMode = config.ExecutionModeAuto
				nextCfg.Execution.ApprovalTier = config.ApprovalPolicyRelaxedSafe
			case "standard":
				nextCfg.Execution.StartupMode = config.ExecutionModeApproval
				nextCfg.Execution.ApprovalTier = config.ApprovalPolicyStandard
			case "read_only":
				nextCfg.Execution.StartupMode = config.ExecutionModeReadOnly
				if nextCfg.Execution.ApprovalTier == config.ApprovalPolicyFullAuto {
					nextCfg.Execution.ApprovalTier = config.ApprovalPolicyRelaxedSafe
				}
			}
			if saveErr := h.cfgStore.Save(nextCfg); saveErr != nil {
				logger.Warn("safety mode change: save config failed", "mode", norm, "err", saveErr)
				if norm == "read_only" {
					h.obs.SetAllowSensitiveCapture(false)
					h.liveSafetyMode.Store(norm)
				}
				return saveErr
			}
			h.cfgModMu.Lock()
			h.lastCfgStamp = cfgFileStamp{}
			h.cfgEverExisted = true
			h.cfgModMu.Unlock()
		}
		h.obs.SetAllowSensitiveCapture(norm == "full_auto")
		h.liveSafetyMode.Store(norm)
		maybePrepareWayland(norm)
		if cfg.OnSafetyModeChange != nil {
			return cfg.OnSafetyModeChange(norm)
		}
		return nil
	}

	bcfg := broker.Config{
		SessionID:              sessionID,
		Epochs:                 h.epochs,
		Ledger:                 ledger,
		Executor:               exec,
		Verifier:               verifier,
		WindowLockObserver:     windowLockObserver,
		ObserverFn:             brokerObserver,
		Observer:               h.obs,
		AXSnapshotFn:           cfg.AXSnapshotFn,
		AccessPolicy:           initialAccessPolicy,
		PreDispatchSettleDelay: 35 * time.Millisecond,
		PostApprovalFocusWait:  broker.DefaultPostApprovalFocusWait,
		Telemetry:              rec,
		RelaxedApproval:        isPrivilegedApprovalTier(parsedTier),
		LockdownModeEnabled:    executor.DetectDarwinLockdownMode(),
		CurrentLangFn:          currentLangFn,
		CurrentSafetyModeFn:    currentSafetyModeFn,
		OnSafetyModeChange:     onSafetyModeChange,
		NowFn:                  h.nowFn,
	}

	onApprovalStart := func(ttl time.Duration) {
		if h.watcher != nil {
			// Fail closed until real outer approval window bounds are reported.
			h.watcher.SetApprovalWindowRect(domain.Rect{})
			h.watcher.SetApprovalInProgress(ttl)
		}
	}
	onApprovalEnd := func() {
		if h.watcher != nil {
			h.watcher.ClearApprovalInProgress()
		}
	}
	onChallengesEmpty := func() {
		if cfg.InProcessApproval != nil {
			cfg.InProcessApproval.ClearChallenges()
		}
	}

	if notesRepo, nErr := notes.NewRepository(resolveNotesDataDir(cfg, dbPath)); nErr == nil {
		h.notesRepo = notesRepo
	} else {
		logger.Warn("meeting notes repository unavailable; meeting_notes data clear disabled", "err", nErr)
	}

	if cfg.DisableLocalIPC {
		bcfg.OnChallengesEmpty = func() {
			onApprovalEnd()
			onChallengesEmpty()
		}
		bcfg.ApprovalSink = func(prompt broker.ApprovalPrompt) {
			ttl := time.Until(prompt.ExpiresAt)
			if ttl <= 0 {
				ttl = 45 * time.Second
			}
			switch {
			case cfg.InProcessApproval != nil:
				onApprovalStart(ttl)
				cfg.InProcessApproval.ShowApproval(prompt)
			case cfg.OnApprovalChallengeFallback != nil:
				onApprovalStart(ttl)
				cfg.OnApprovalChallengeFallback(prompt)
			default:
				if h.broker != nil {
					h.broker.FailPendingChallenges("no approval handler configured")
				}
			}
		}
		sb, bErr := broker.NewSafetyBroker(bcfg)
		if bErr != nil {
			return nil, fmt.Errorf("brokerhost: create SafetyBroker: %w", bErr)
		}
		h.broker = sb
	} else {
		var daemonApprovalSink func(broker.ApprovalPrompt)
		if cfg.InProcessApproval != nil || cfg.OnApprovalChallengeFallback != nil {
			daemonApprovalSink = func(prompt broker.ApprovalPrompt) {
				switch {
				case cfg.InProcessApproval != nil:
					cfg.InProcessApproval.ShowApproval(prompt)
				case cfg.OnApprovalChallengeFallback != nil:
					cfg.OnApprovalChallengeFallback(prompt)
				}
			}
		}
		daemon, dErr := broker.NewDaemon(broker.DaemonConfig{
			SocketPath:             socketPath,
			Store:                  h.store,
			AllowedBinDir:          h.allowedBinDir,
			TicketDir:              h.ticketDir,
			BrokerConfig:           bcfg,
			ApprovalSink:           daemonApprovalSink,
			OnChallengesEmpty:      onChallengesEmpty,
			InProcessApprovalReady: cfg.InProcessApproval != nil,
			OnApprovalStart: func(ttl time.Duration) {
				onApprovalStart(ttl)
			},
			OnApprovalBounds: func(logicalBounds domain.Rect) {
				h.SetApprovalWindowLogicalBounds(logicalBounds)
			},
			OnApprovalPointerEdge: func(pressed bool) {
				h.NotifyApprovalPointerEdge(pressed)
			},
			OnApprovalFocusChallenge: func(challengeID string, epoch uint64, focused bool) {
				h.SetApprovalWindowFocusedForChallenge(challengeID, epoch, focused)
			},
			OnApprovalEnd: onApprovalEnd,
			OnApprovalConnected: func(pid int) {
				if pid > 0 {
					h.SetApprovalPID(pid)
				}
			},
			OnApprovalDisconnect: func(pid int) {
				h.SetApprovalWindowFocused(false)
				h.ClearApprovalPIDIfMatch(pid)
			},
			OnUIPIDUpdated: func(pid int) {
				if pid > 0 {
					h.SetUIPID(pid)
				}
			},
			OnShutdown: func() {
				h.cancel()
			},
		})
		if dErr != nil {
			return nil, fmt.Errorf("brokerhost: start broker daemon: %w", dErr)
		}
		if h.notesRepo != nil {
			daemon.SetNotesClearer(h.notesRepo)
		}
		h.daemon = daemon
		h.liveDaemon.Store(daemon)
		h.broker = daemon.Broker()
	}

	if runtime.GOOS == "linux" && h.obs.BackendName() == "linux-wayland-portal-pipewire" {
		h.broker.SetAllowWaylandDesktopPseudoWindow(true)
	}
	if len(cfg.ExcludePIDs) > 0 {
		h.broker.SetSelfPIDs(h.excludeTracker.setExtraPIDs(cfg.ExcludePIDs, nil))
	}
	if err := h.broker.SetApprovalTier(parsedTier); err != nil {
		return nil, fmt.Errorf("brokerhost: apply approval tier: %w", err)
	}

	if cfg.Watcher != nil {
		h.watcher = cfg.Watcher
	} else {
		h.watcher = takeover.New(takeover.Options{
			ExpectedSourceTag: sourceTag,
			NowFn:             cfg.NowFn,
			OnHealthChange: func(healthy bool) {
				h.broker.SetTakeoverMonitorHealthy(healthy)
				if !healthy {
					logger.Warn("takeover monitor degraded; write execution locked fail-closed")
				}
			},
		})
	}

	initialMouseMode := takeover.ParseMouseMode(cfg.MouseMode)
	h.watcher.SetMouseMode(initialMouseMode)

	if h.cfgStore != nil {
		h.cfgModMu.Lock()
		ok, stamp := applyBrokerConfigReload(logger, h.cfgStore, h.broker, h.obs, h.watcher, &h.liveLang, &h.liveSafetyMode, true, &h.cfgEverExisted)
		if ok {
			h.lastCfgStamp = stamp
		}
		existed := h.cfgEverExisted
		h.cfgModMu.Unlock()
		if !existed && strings.TrimSpace(cfg.MouseMode) != "" {
			h.watcher.SetMouseMode(initialMouseMode)
		}
		h.startConfigPollLoop()
	}

	epochCh, unsubEpoch := h.epochs.Subscribe()
	h.bgWG.Add(1)
	go func() {
		defer h.bgWG.Done()
		defer unsubEpoch()
		for {
			select {
			case <-h.ctx.Done():
				return
			case _, ok := <-epochCh:
				if !ok {
					return
				}
				if h.watcher != nil {
					h.watcher.ResetDeadZoneOnEpochChange()
				}
			}
		}
	}()

	yieldReleaseCh := make(chan struct{}, 1)
	h.bgWG.Add(1)
	go func() {
		defer h.bgWG.Done()
		for {
			select {
			case <-h.ctx.Done():
				return
			case <-yieldReleaseCh:
				if h.ctx.Err() != nil {
					return
				}
				h.broker.ReleaseYieldedInputs()
			}
		}
	}()

	startErr := h.watcher.Start(h.ctx, func(sig ports.TakeoverSignal) {
		dispatchTakeoverSignal(logger, h.broker, h.watcher, yieldReleaseCh, cfg.OnHardTakeover, cfg.OnTakeover, sig)
	})
	if startErr != nil {
		h.broker.SetTakeoverMonitorHealthy(false)
		if cfg.RequireHealthyTakeover {
			return nil, fmt.Errorf("brokerhost: takeover watcher failed to start (fail-closed): %w", startErr)
		}
		logger.Warn("takeover watcher failed to start; write execution stays locked fail-closed", "err", startErr)
	} else {
		h.watcherStarted = true
		if cfg.Watcher != nil && h.watcher.Healthy() {
			h.broker.SetTakeoverMonitorHealthy(true)
		}
	}

	if !h.broker.IsReadOnlyLocked() {
		mode, _ := h.liveSafetyMode.Load().(string)
		maybePrepareWayland(mode)
	}

	success = true
	return h, nil
}

func (h *HostedBroker) startConfigPollLoop() {
	h.bgWG.Add(1)
	go func() {
		defer h.bgWG.Done()
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-h.ctx.Done():
				return
			case <-ticker.C:
				fi, stErr := os.Lstat(h.cfgStore.Path())
				if stErr != nil {
					if errors.Is(stErr, os.ErrNotExist) {
						h.cfgModMu.Lock()
						wasExisting := h.cfgEverExisted
						hadStamp := h.lastCfgStamp.exists
						if wasExisting && hadStamp {
							h.lastCfgStamp = cfgFileStamp{}
						}
						h.cfgModMu.Unlock()
						if wasExisting && hadStamp {
							h.logger.Warn("broker config file disappeared after existing; locking fail-closed")
							lockBrokerFailClosed(h.broker, h.obs, &h.liveSafetyMode, h.logger)
						}
						continue
					}
					h.logger.Warn("broker config stat failed; locking fail-closed", "err", stErr)
					lockBrokerFailClosed(h.broker, h.obs, &h.liveSafetyMode, h.logger)
					h.cfgModMu.Lock()
					h.lastCfgStamp = cfgFileStamp{}
					h.cfgModMu.Unlock()
					continue
				}
				if fi.Mode()&os.ModeSymlink != 0 {
					h.logger.Warn("broker config path is a symlink; locking fail-closed")
					lockBrokerFailClosed(h.broker, h.obs, &h.liveSafetyMode, h.logger)
					h.cfgModMu.Lock()
					h.lastCfgStamp = cfgFileStamp{}
					h.cfgModMu.Unlock()
					continue
				}
				curStamp := cfgFileStamp{modTime: fi.ModTime(), size: fi.Size(), exists: true}
				h.cfgModMu.Lock()
				unchanged := h.lastCfgStamp.exists && h.lastCfgStamp.modTime.Equal(curStamp.modTime) && h.lastCfgStamp.size == curStamp.size
				if unchanged {
					h.cfgModMu.Unlock()
					continue
				}
				h.cfgEverExisted = true
				ok, postStamp := applyBrokerConfigReload(h.logger, h.cfgStore, h.broker, h.obs, h.watcher, &h.liveLang, &h.liveSafetyMode, true, &h.cfgEverExisted)
				if ok {
					if postStamp.exists {
						h.lastCfgStamp = postStamp
					} else {
						h.lastCfgStamp = curStamp
					}
				} else {
					h.lastCfgStamp = cfgFileStamp{}
				}
				h.cfgModMu.Unlock()
			}
		}
	}()
}

// CloseDone returns a channel that is closed once the broker host has completed ordered
// shutdown: draining the broker, stopping IPC/watcher/background goroutines, closing observers
// and the SQLite store (releasing its LOCK_EX flock), and removing any owned socket directory.
func (h *HostedBroker) CloseDone() <-chan struct{} {
	if h == nil || h.closeDone == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return h.closeDone
}

// Close initiates ordered shutdown of the broker host and waits until shutdown completes or
// ctx expires. Safe to call multiple times concurrently. If ctx expires before shutdown finishes,
// shutdown continues cleanly in the background and closes CloseDone() only after all goroutines
// have exited and the SQLite store lock is released.
func (h *HostedBroker) Close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.closeOnce.Do(func() {
		if h.closeDone == nil {
			h.closeDone = make(chan struct{})
		}
		h.mu.Lock()
		h.closed = true
		h.mu.Unlock()
		go h.runShutdown()
	})
	select {
	case <-h.closeDone:
		h.mu.Lock()
		err := h.closeErr
		h.mu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *HostedBroker) runShutdown() {
	var errs []error
	// (1) Begin broker drain and revoke active leases/epochs.
	if h.broker != nil {
		timing := h.broker.BeginDrainAndShutdown(domain.RevokeAppShutdownUpdate, "brokerhost close")
		if timing.CleanupErr != nil {
			errs = append(errs, timing.CleanupErr)
		}
	}
	// (2) Cancel host context so background loops and takeover watcher begin unwinding.
	if h.cancel != nil {
		h.cancel()
	}
	// (3) Close IPC daemon listener and active connections FIRST to wake any blocked handlers.
	if h.daemon != nil {
		if err := h.daemon.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	// (4) Wait for takeover watcher and all background goroutines to exit cleanly.
	if h.watcherStarted && h.watcher != nil {
		h.watcher.Wait()
	}
	h.bgWG.Wait()
	// (5) Only after all goroutines have exited, close observers, release SQLite flock,
	// and remove our unique per-instance socket subdirectory.
	if h.ownsLockObs && h.lockObs != nil {
		h.lockObs.Close()
	}
	if h.ownsObs && h.obs != nil {
		h.obs.Close()
	}
	if h.store != nil {
		if err := h.store.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if h.ownSocketDir != "" {
		if err := os.RemoveAll(h.ownSocketDir); err != nil {
			errs = append(errs, err)
		}
	}
	// (6) Publish final error and signal CloseDone().
	joined := errors.Join(errs...)
	h.mu.Lock()
	h.closeErr = joined
	h.mu.Unlock()
	close(h.closeDone)
}

// Broker returns the hosted SafetyBroker instance.
func (h *HostedBroker) Broker() *broker.SafetyBroker { return h.broker }

// Daemon returns the local IPC Daemon, or nil when DisableLocalIPC is true.
func (h *HostedBroker) Daemon() *broker.Daemon { return h.daemon }

// Store returns the authoritative SQLite WAL store.
func (h *HostedBroker) Store() *store.Store { return h.store }

// Epochs returns the monotonic EpochController shared by the broker.
func (h *HostedBroker) Epochs() *domain.EpochController { return h.epochs }

// Watcher returns the OS takeover watcher.
func (h *HostedBroker) Watcher() *takeover.Watcher { return h.watcher }

// Observer returns the primary read-only observer.
func (h *HostedBroker) Observer() *observe.Observer { return h.obs }

func (h *HostedBroker) syncExcludedPIDs(pids []int) {
	if h.obs != nil {
		h.obs.SetExtraExcludePIDs(pids)
	}
	if h.broker != nil {
		h.broker.SetSelfPIDs(pids)
	}
}

// SetUIPID adds or updates the Dive Makeup UI process ID in capture exclusion and self-PID lists.
func (h *HostedBroker) SetUIPID(pid int) {
	if h == nil || pid <= 0 {
		return
	}
	h.excludeTracker.setUIPID(pid, h.syncExcludedPIDs)
}

// SetApprovalPID records the active isolated approval subprocess PID in exclusion and self-PID lists.
func (h *HostedBroker) SetApprovalPID(pid int) {
	if h == nil {
		return
	}
	h.excludeTracker.setApprovalPID(pid, h.syncExcludedPIDs)
}

// ClearApprovalPIDIfMatch removes approvalPID only when it matches pid (or when pid <= 0).
func (h *HostedBroker) ClearApprovalPIDIfMatch(pid int) {
	if h == nil {
		return
	}
	h.excludeTracker.clearApprovalPIDIfMatch(pid, h.syncExcludedPIDs)
}

// SetApprovalTier validates and applies tier (rejecting "never" and unknown values fail-closed),
// updates sensitive capture policy and live safety mode, and returns the effective tier name.
func (h *HostedBroker) SetApprovalTier(tier string) (string, error) {
	if h.broker == nil {
		return "", errors.New("brokerhost: broker not initialized")
	}
	if h.broker.IsDraining() {
		return "", broker.ErrBrokerDraining
	}
	parsed, err := parseApprovalTierFlag(tier)
	if err != nil {
		return "", err
	}
	if err := h.broker.SetApprovalTier(parsed); err != nil {
		return "", err
	}
	if h.obs != nil {
		h.obs.SetAllowSensitiveCapture(parsed == broker.ApprovalTierFullAuto)
	}
	h.liveSafetyMode.Store(safetyModeFromTier(parsed))
	return string(h.broker.ApprovalTier()), nil
}

// ProvisionPeer authenticates and writes a one-shot ticket for a trusted sibling binary or
// unified dive-launcher peer when local IPC is enabled.
func (h *HostedBroker) ProvisionPeer(ctx context.Context, role domain.PrincipalRole, pid int, binPath string) (ipc.ProvisionPeerResponse, error) {
	if err := ctx.Err(); err != nil {
		return ipc.ProvisionPeerResponse{}, err
	}
	if h.daemon == nil || h.daemon.Server() == nil {
		return ipc.ProvisionPeerResponse{}, errors.New("brokerhost: local IPC daemon disabled")
	}
	return h.daemon.ProvisionPeer(ipc.ProvisionPeerRequest{
		Role:       role,
		PID:        pid,
		BinaryPath: binPath,
	})
}

// SubmitApprovalInProcess submits an approval decision from the trusted in-process approval UI
// through SafetyBroker.SubmitApproval without bypassing any challenge, digest, origin, or lease check.
func (h *HostedBroker) SubmitApprovalInProcess(ctx context.Context, sub broker.ApprovalSubmission) (domain.ActionResult, error) {
	if h.broker == nil {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: "broker not initialized"}, errors.New("brokerhost: broker not initialized")
	}
	if sub.SubmittedAt.IsZero() {
		sub.SubmittedAt = h.nowFn().UTC()
	}
	approver := ipc.VerifiedPrincipal{
		PrincipalID: "inprocess-approval",
		Role:        domain.RoleApproval,
		Peer:        ipc.PeerIdentity{PID: os.Getpid()},
		InstanceGen: 1,
	}
	return h.broker.SubmitApproval(ctx, approver, sub)
}

// ProlongApprovalInProcess notifies SafetyBroker that the in-process approval UI actually
// rendered a pending challenge so the authoritative MarkShown expiry floor is applied.
func (h *HostedBroker) ProlongApprovalInProcess(req ipc.ApprovalMarkShownRequest) (ipc.ApprovalMarkShownResponse, error) {
	if h == nil || h.broker == nil {
		return ipc.ApprovalMarkShownResponse{}, errors.New("brokerhost: broker not initialized")
	}
	approver := ipc.VerifiedPrincipal{
		PrincipalID: "inprocess-approval",
		Role:        domain.RoleApproval,
		Peer:        ipc.PeerIdentity{PID: os.Getpid()},
		InstanceGen: 1,
	}
	return h.broker.ProlongChallengeForApproval(approver, req)
}

// ClearMeetingNotes removes all locally archived meeting/co-pilot notes under the hosted state dir.
func (h *HostedBroker) ClearMeetingNotes() (int, error) {
	if h == nil || h.notesRepo == nil {
		return 0, errors.New("brokerhost: meeting notes repository unavailable")
	}
	return h.notesRepo.ClearAll()
}

// SetApprovalWindowLogicalBounds maps logical approval window bounds (screen DIPs) into the OS
// takeover watcher coordinate space, failing closed to a zero rect when bounds are invalid.
func (h *HostedBroker) SetApprovalWindowLogicalBounds(rect domain.Rect) {
	if h.watcher == nil {
		return
	}
	var tiles []domain.DisplayTransform
	if domain.DesktopUsesPhysicalCoords(runtime.GOOS) && h.obs != nil {
		dCtx, dCancel := context.WithTimeout(h.ctx, 200*time.Millisecond)
		if displays, dErr := h.obs.Displays(dCtx); dErr == nil && len(displays) > 0 {
			tiles = displayTransformsFromInfo(displays)
		}
		dCancel()
		if len(tiles) == 0 {
			h.layoutMu.RLock()
			tiles = slices.Clone(h.lastTiles)
			h.layoutMu.RUnlock()
		}
	}
	if watcherRect := mapLogicalApprovalRectToWatcherSpace(rect, tiles, runtime.GOOS); watcherRect.Valid() {
		h.watcher.SetApprovalWindowRect(watcherRect)
	} else {
		h.watcher.SetApprovalWindowRect(domain.Rect{})
	}
}

func dispatchTakeoverSignal(
	logger *slog.Logger,
	b *broker.SafetyBroker,
	w *takeover.Watcher,
	yieldReleaseCh chan<- struct{},
	onHardTakeover func(reason domain.RevocationReason, detail string),
	onTakeover func(reason domain.RevocationReason, detail string),
	sig ports.TakeoverSignal,
) {
	if !shouldHandleTakeoverSignal(sig, b.HasActiveWork()) {
		return
	}
	if sig.Reason == domain.RevokeHumanTakeover && w != nil && w.MouseMode() == takeover.MouseModeCoexist {
		quietFor := b.BeginHumanYield(sig.Detail)
		if yieldReleaseCh != nil {
			select {
			case yieldReleaseCh <- struct{}{}:
			default:
			}
		}
		if logger != nil {
			logger.Info("human yield handled (coexist mode)",
				"reason", sig.Reason,
				"detail", sig.Detail,
				"quiet_for", quietFor,
			)
		}
		if onTakeover != nil {
			onTakeover(sig.Reason, sig.Detail)
		}
		return
	}
	timing := b.HandleTakeover(sig.Reason, sig.Detail)
	if logger != nil {
		logger.Info("human takeover handled",
			"reason", sig.Reason,
			"detail", sig.Detail,
			"old_epoch", timing.OldEpoch,
			"new_epoch", timing.NewEpoch,
			"t0_to_t3", timing.T0ToT3,
		)
	}
	if onHardTakeover != nil {
		onHardTakeover(sig.Reason, sig.Detail)
	}
	if onTakeover != nil {
		onTakeover(sig.Reason, sig.Detail)
	}
}

// SetApprovalWindowFocused forwards focus state of the trusted approval window so approval
// shortcut keys (Cmd/Ctrl/Shift+Enter) do not self-trigger human takeover while Esc and all
// other keys remain armed.
func (h *HostedBroker) SetApprovalWindowFocused(focused bool) {
	if h != nil && h.watcher != nil {
		h.watcher.SetApprovalWindowFocused(focused)
	}
}

// SetApprovalWindowFocusedForChallenge forwards focus ownership for a specific (challengeID, epoch)
// so stale blur reports from a prior challenge cannot clear focus for a newer active challenge.
func (h *HostedBroker) SetApprovalWindowFocusedForChallenge(cid string, epoch uint64, focused bool) {
	if h != nil && h.watcher != nil {
		h.watcher.SetApprovalWindowFocusedForChallenge(cid, epoch, focused)
	}
}

// NotifyApprovalPointerEdge forwards pointer press/release edges from the approval window
// to the takeover watcher so approval interactions do not trip takeover.
func (h *HostedBroker) NotifyApprovalPointerEdge(pressed bool) {
	if h.watcher != nil {
		h.watcher.NotifyApprovalWindowPointerEdge(pressed)
	}
}

// ReloadPolicyConfig forces an immediate fail-closed policy reload from ConfigPath.
func (h *HostedBroker) ReloadPolicyConfig() error {
	if h.cfgStore == nil {
		return errors.New("brokerhost: config store unavailable")
	}
	h.cfgModMu.Lock()
	defer h.cfgModMu.Unlock()
	ok, stamp := applyBrokerConfigReload(h.logger, h.cfgStore, h.broker, h.obs, h.watcher, &h.liveLang, &h.liveSafetyMode, true, &h.cfgEverExisted)
	if !ok {
		h.lastCfgStamp = cfgFileStamp{}
		return errors.New("brokerhost: policy config reload failed (locked fail-closed)")
	}
	h.lastCfgStamp = stamp
	return nil
}

// SetMouseMode updates the takeover watcher's mouse handling mode ("coexist" default, "strict" opt-in).
func (h *HostedBroker) SetMouseMode(mode string) {
	if h.watcher != nil {
		h.watcher.SetMouseMode(takeover.ParseMouseMode(mode))
	}
}

// VerifyApprovalReady reports whether an approval UI channel is active (either in-process or
// via a connected RoleApproval IPC peer).
func (h *HostedBroker) VerifyApprovalReady() bool {
	if h.cfg.InProcessApproval != nil {
		return true
	}
	if h.daemon != nil && h.daemon.Server() != nil {
		return h.daemon.Server().ApprovalConnected()
	}
	return false
}
