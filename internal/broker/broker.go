package broker

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

const (
	defaultApprovalTTL          = 45 * time.Second
	defaultMaxObservationAge    = 5 * time.Second
	defaultMaxPendingChallenges = 32
	defaultMaxTrackedActions    = 4096
	maxActionKeys               = 8
	maxActionTextBytes          = 4096
	maxScrollDelta              = 10000.0
	maxCoordAbs                 = 1_000_000.0

	// DefaultPostApprovalFocusWait is the bounded one-shot wait for the target window to regain
	// OS focus after the isolated approval window dismisses (v0.5.1 Batch 1.1).
	DefaultPostApprovalFocusWait = 400 * time.Millisecond
	// MaxPostApprovalFocusWait is the hard upper bound on post-approval target focus recovery.
	MaxPostApprovalFocusWait = 400 * time.Millisecond
	postApprovalPollInterval = 25 * time.Millisecond
)

var (
	ErrNoWriteLease                 = errors.New("broker: principal does not hold active write lease")
	ErrWriteLeaseConflict           = errors.New("broker: another principal already holds the write lease")
	ErrStaleEpoch                   = errors.New("broker: stale execution epoch")
	ErrMonitorUnhealthy             = errors.New("broker: takeover monitor unhealthy (fail-closed)")
	ErrQuietPeriodActive            = errors.New("broker: human quiet period active")
	ErrApprovalRoleRequired         = errors.New("broker: only isolated RoleApproval may submit approval decisions")
	ErrApprovalSinkMissing          = errors.New("broker: isolated approval sink not configured (fail-closed)")
	ErrInvalidApproval              = errors.New("broker: approval challenge invalid, expired, policy-changed, or already consumed")
	ErrTargetVerification           = errors.New("broker: pre-dispatch target verification failed")
	ErrDuplicateActionID            = errors.New("broker: duplicate action ID already processed or pending")
	ErrMissingActionID              = errors.New("broker: action ID is required")
	ErrUnknownActionID              = errors.New("broker: unknown action ID")
	ErrUnsupportedAction            = errors.New("broker: unsupported or malformed desktop action")
	ErrHumanManualRequired          = errors.New("broker: irreversible L3 action must be completed manually by the user")
	ErrDeadlineExpired              = errors.New("broker: proposal deadline expired")
	ErrTooManyPending               = errors.New("broker: too many pending approval challenges")
	ErrActionCapacity               = errors.New("broker: tracked action deduplication capacity exceeded")
	ErrLedgerDegraded               = errors.New("broker: input ledger degraded after persistence/release failure (fail-closed)")
	ErrBrokerDraining               = errors.New("broker: safety broker is draining for shutdown (latched fail-closed)")
	ErrWindowLockActionOutsideScope = errors.New("window_lock_action_outside_scope")
	ErrWindowLockFocusDrifted       = errors.New("window_lock_focus_drifted")
	ErrDictationFallbackCard        = errors.New("broker: dictation safe insert blocked; use fallback card")
)

// Compile-time check that SafetyBroker satisfies ports.ActionProposer without leaking secrets.
var _ ports.ActionProposer = (*SafetyBroker)(nil)

// LockedWindowScope records SafetyBroker's authoritative single-window execution lock.
// AppLabel is strictly derived from AppID — NEVER raw window titles.
type LockedWindowScope struct {
	Enabled              bool
	WindowID             string
	PID                  int
	ProcessStartUnixNano int64
	AppLabel             string
}

// ExecProgress carries conservative typing progress reported by interruptible executors.
type ExecProgress struct {
	DispatchedRunes     int
	ProgressUnconfirmed bool
}

// Executor is the private OS input sink owned exclusively by SafetyBroker.
// No Runtime, Tutor, UI, or MCP component can obtain this interface.
type Executor interface {
	Execute(ctx context.Context, act domain.Action) (domain.Outcome, error)
	ReleaseKey(key string) error
	ReleaseButton(button string) error
}

// ProgressExecutor is an optional extension of Executor reporting conservative typing progress
// when interrupted mid-chunk.
type ProgressExecutor interface {
	Executor
	ExecuteWithProgress(ctx context.Context, act domain.Action) (domain.Outcome, ExecProgress, error)
}

// TargetVerifier performs fresh observation right before OS input submission (and again after approval)
// to verify window instance identity, absence of occluding modals, local visual digest, and UIPI bounds.
type TargetVerifier func(ctx context.Context, proposal domain.ActionProposal) (domain.ObservationSnapshot, error)

// PatchSampler optionally captures a fresh RGBA frame of the target display so SafetyBroker can
// execute VerifyTargetPatchStable right before pointer dispatch (Codex P0-2).
type PatchSampler func(ctx context.Context, proposal domain.ActionProposal) (*image.RGBA, error)

// ApprovalPrompt is an immutable value delivered exclusively to the isolated cmd/dive-approval process.
// It is NEVER returned to the proposing Runtime, UI, or MCP caller.
type ApprovalPrompt struct {
	ChallengeID          string
	ChallengeNonce       string
	SessionID            string
	Epoch                uint64
	PrincipalID          string
	PrincipalRole        domain.PrincipalRole
	ActionID             string
	ActionDigest         string
	ActionKind           domain.ActionKind
	ActionTarget         string
	ProposerNote         string
	TargetWindowID       string
	TargetAppID          string
	TargetTitle          string
	TargetX              float64
	TargetY              float64
	HasTarget            bool
	PolicyRevision       uint64
	EffectiveRisk        domain.ActionRisk
	NeedsHand            bool
	TypedEcho            string
	SensitiveRedacted    bool
	RequireScrollConfirm bool
	Summary              string
	Lang                 string
	CurrentSafetyMode    string
	ExpiresAt            time.Time
}

// ApprovalSubmission is returned ONLY by the isolated cmd/dive-approval process over authenticated IPC.
type ApprovalSubmission struct {
	ChallengeID        string
	ChallengeNonce     string
	Epoch              uint64
	Approved           bool
	SetSafetyMode      string         // Optional atomic mode switch: "full_auto" | "relaxed_safe" | "standard" | "read_only".
	Origin             ApprovalOrigin // Defaults to OriginPhysicalPointer for RoleApproval; OriginVoice rejected for needsHand.
	AllowAppForSession bool
	SubmittedAt        time.Time
}

// StopTiming captures the measurable four-stage emergency stop metrics (T0 -> T1 -> T2 -> T3).
type StopTiming struct {
	T0Observed time.Time
	T1Revoked  time.Time
	T2Stopped  time.Time
	T3Cleaned  time.Time
	T0ToT1     time.Duration
	T0ToT2     time.Duration
	T0ToT3     time.Duration
	OldEpoch   uint64
	NewEpoch   uint64
	CleanupErr error
}

type actionState uint8

const (
	actionPending actionState = iota + 1
	actionDispatching
	actionFinished
	actionUnknown
)

const (
	repeatClickGuardRadiusPx  = 12.0
	repeatClickHistoryCap     = 16
	repeatClickHistoryTTL     = 15 * time.Second
	repeatClickEscalateReason = "repeat_click_target_changed_or_stale"
)

type repeatClickEscalationError struct {
	obs domain.ObservationSnapshot
}

func (e *repeatClickEscalationError) Error() string {
	return repeatClickEscalateReason
}

// lastClickRecord tracks the most recently committed or indeterminate ActionClick inside
// SafetyBroker (guarded by b.mu; cleared on HandleTakeover, epoch change, or session reset).
type lastClickRecord struct {
	SessionID      string
	Epoch          uint64
	DisplayID      string
	TargetWindowID string
	X              float64
	Y              float64
	RegionDigest   string
	DispatchedAt   time.Time
	Outcome        domain.Outcome
}

type actionRecord struct {
	state                actionState
	outcome              domain.Outcome
	reason               string
	errorCode            string
	retryAfterMs         int64
	epoch                uint64
	irreversible         bool
	principalID          string
	principalRole        domain.PrincipalRole
	principalInstanceGen uint64
	leaseGen             uint64
	challengeID          string
	recordedAt           time.Time
}

func sanitizeActionReason(reason string) string {
	return truncateUTF8Runes(telemetry.RedactString(strings.TrimSpace(reason)), 256, 512)
}

type approvalTarget struct {
	Window                     domain.WindowIdentity
	DisplayRevision            uint64
	TargetRevision             uint64
	RegionDigest               string
	BeforeFrame                *image.RGBA
	Layout                     domain.CompositionLayout
	DesktopActionAllowed       *bool
	InheritedForegroundBrowser bool
	TargetControlSensitive     bool
}

type pendingChallenge struct {
	challengeID      string
	challengeNonce   string
	sessionID        string
	epoch            uint64
	leaseGen         uint64
	principalID      string
	principalInstGen uint64
	principalRole    domain.PrincipalRole
	actionID         string
	actionDigest     string
	policyRevision   uint64
	effectiveRisk    domain.ActionRisk
	needsHand        bool
	irreversible     bool
	target           approvalTarget
	createdAt        time.Time // monotonic clock preserved
	proposalDeadline time.Time
	expiresAt        time.Time // monotonic clock preserved
	prolongedOnce    bool
	proposal         domain.ActionProposal
	consumed         bool
}

// SafetyBroker is the single trusted login-session arbiter that owns:
//  1. Exclusive write-control lease arbitration across Desktop & MCP clients;
//  2. Monotonic Epoch revocation & takeover monitor health fail-closed gating;
//  3. Challenge-nonce single-use approval verification (isolated from UI/Runtime);
//  4. Serial OS action scheduling, pre-dispatch target verification, and InputLedger ownership.
type SafetyBroker struct {
	sessionID              string
	epochs                 *domain.EpochController
	ledger                 *InputLedger
	quiet                  *QuietPeriodGuard
	decider                decision.Engine
	executor               Executor
	verifier               TargetVerifier
	patchSampler           PatchSampler
	axSnapshotFn           func(ctx context.Context, pid int) (observe.AXSnapshot, error)
	axRunner               *observe.BoundedAXRunner
	journal                *ActionJournal
	windowLockObserver     func(ctx context.Context) (domain.ObservationSnapshot, error)
	observerFn             func(ctx context.Context, includeImage bool, maxEdge int) (domain.ObservationSnapshot, error)
	observer               any
	preDispatchSettleDelay time.Duration
	postApprovalFocusWait  time.Duration
	approvalSink           func(ApprovalPrompt)
	onChallengesEmpty      func()
	currentLangFn          func() string
	currentSafetyModeFn    func() string
	onSafetyModeChange     func(mode string) error
	telemetry              *telemetry.Recorder
	approvalTTL            time.Duration
	maxObservationAge      time.Duration
	maxPendingChallenges   int
	maxTrackedActions      int
	nowFn                  func() time.Time
	physicalCoords         bool
	lockdownModeEnabled    bool

	policyRevision     atomic.Uint64
	monitorHealthy     atomic.Bool
	conservativeMode   atomic.Bool
	readOnlyLocked     atomic.Bool
	stopping           atomic.Bool
	draining           atomic.Bool
	ledgerDegraded     atomic.Bool
	ledgerDegradedGen  atomic.Uint64
	ledgerRetryRunning atomic.Bool
	dispatchSeq        atomic.Uint64
	yieldEpoch         atomic.Uint64
	yieldDispatchSeq   atomic.Uint64

	lifecycleCtx                 context.Context
	lifecycleCancel              context.CancelFunc
	ledgerRetryMu                sync.Mutex
	ledgerRetryKeys              map[string]uint64
	ledgerRetryButtons           map[string]uint64
	ledgerRetryBackoff           []time.Duration
	ledgerSustainedRetryInterval time.Duration

	// Lock ordering: dispatchMu -> cancelMu (leaf) / mu (leaf) / ledgerRetryMu (leaf).
	// Never acquire dispatchMu while holding mu, cancelMu, or ledgerRetryMu.
	dispatchMu sync.Mutex

	cancelMu         sync.Mutex
	inflightCancel   context.CancelFunc
	inflightActionID string
	inflightLeaseGen uint64
	inflightIsVerify bool

	mu                        sync.Mutex
	writeOwnerID              string
	writeOwnerRole            domain.PrincipalRole
	writeOwnerInstGen         uint64
	writeOwnerDisconnecting   bool
	writeOwnerAutoScoped      bool
	leaseGen                  uint64
	challengeSeq              uint64
	challenges                map[string]*pendingChallenge
	actions                   map[string]actionRecord
	approvalPolicy            *ApprovalPolicyController
	accessPolicy              *AppDomainPolicy
	webTaint                  *WebTaintTracker
	retryGuard                *DispatchedNoRetryGuard
	observeTokens             *ObserveTokenStore
	windowLock                LockedWindowScope
	selfPIDs                  []int
	allowWaylandDesktopPseudo bool
	recentClicks              []lastClickRecord
	sessionAllowedApps        map[string]bool
	taskUserIntent            UserIntentFlags
	actionVisualSeq           uint64
	lastActionVisual          *ipc.ActionVisualFeedback
}

// Config configures the sole trusted SafetyBroker instance.
// Zero values are strictly fail-closed:
//   - Conservative approval is ENABLED by default (set RelaxedApproval=true to relax L2 interactive prompts).
//   - Takeover monitor starts UNHEALTHY by default until SetTakeoverMonitorHealthy(true) is called.
//   - Verifier and Executor are mandatory.
type Config struct {
	SessionID              string
	Epochs                 *domain.EpochController
	Ledger                 *InputLedger
	Quiet                  *QuietPeriodGuard
	Decider                decision.Engine
	Executor               Executor
	Verifier               TargetVerifier
	PatchSampler           PatchSampler
	AXSnapshotFn           func(ctx context.Context, pid int) (observe.AXSnapshot, error)
	WindowLockObserver     func(ctx context.Context) (domain.ObservationSnapshot, error)
	ObserverFn             func(ctx context.Context, includeImage bool, maxEdge int) (domain.ObservationSnapshot, error)
	Observer               any
	AccessPolicy           *AppDomainPolicy
	SelfPIDs               []int
	PreDispatchSettleDelay time.Duration // Clamped <= MaxPreDispatchSettleDelay (150ms); waits BEFORE final sample (Codex P0-2).
	PostApprovalFocusWait  time.Duration // Clamped <= MaxPostApprovalFocusWait (400ms); bounded one-shot focus recovery after approval dismissal.
	ApprovalSink           func(ApprovalPrompt)
	OnChallengesEmpty      func() // Invoked whenever pending approval challenges become empty (Codex P1-22).
	CurrentLangFn          func() string
	CurrentSafetyModeFn    func() string
	OnSafetyModeChange     func(mode string) error
	Telemetry              *telemetry.Recorder
	ApprovalTTL            time.Duration
	MaxObservationAge      time.Duration
	MaxPendingChallenges   int
	MaxTrackedActions      int
	RelaxedApproval        bool
	LockdownModeEnabled    bool
	NowFn                  func() time.Time
}

// NewSafetyBroker creates a strictly fail-closed SafetyBroker.
func NewSafetyBroker(cfg Config) (*SafetyBroker, error) {
	if strings.TrimSpace(cfg.SessionID) == "" {
		return nil, errors.New("broker: non-empty SessionID is required")
	}
	if cfg.Executor == nil {
		return nil, errors.New("broker: executor is required")
	}
	if cfg.Verifier == nil {
		return nil, errors.New("broker: target verifier is required (fail-closed)")
	}
	if cfg.Epochs == nil {
		cfg.Epochs = domain.NewEpochController()
	}
	if cfg.Ledger == nil {
		cfg.Ledger = NewInputLedger(cfg.SessionID, cfg.Epochs.Current(), "")
	}
	if cfg.Quiet == nil {
		cfg.Quiet = NewQuietPeriodGuard(DefaultQuietPeriodConfig())
	}
	if cfg.Decider == nil {
		cfg.Decider = decision.NewLocalDecider()
	}
	if cfg.Telemetry == nil {
		cfg.Telemetry = telemetry.NewRecorder(1024)
	}
	if cfg.ApprovalTTL <= 0 {
		cfg.ApprovalTTL = defaultApprovalTTL
	}
	if cfg.MaxObservationAge <= 0 {
		cfg.MaxObservationAge = defaultMaxObservationAge
	}
	if cfg.MaxPendingChallenges <= 0 {
		cfg.MaxPendingChallenges = defaultMaxPendingChallenges
	}
	if cfg.MaxTrackedActions <= 0 {
		cfg.MaxTrackedActions = defaultMaxTrackedActions
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	settleDelay := cfg.PreDispatchSettleDelay
	if settleDelay < 0 {
		settleDelay = 0
	}
	if settleDelay > MaxPreDispatchSettleDelay {
		settleDelay = MaxPreDispatchSettleDelay
	}
	focusWait := cfg.PostApprovalFocusWait
	if focusWait < 0 {
		focusWait = 0
	}
	if focusWait > MaxPostApprovalFocusWait {
		focusWait = MaxPostApprovalFocusWait
	}

	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())

	b := &SafetyBroker{
		sessionID:              cfg.SessionID,
		lifecycleCtx:           lifecycleCtx,
		lifecycleCancel:        lifecycleCancel,
		epochs:                 cfg.Epochs,
		ledger:                 cfg.Ledger,
		quiet:                  cfg.Quiet,
		decider:                cfg.Decider,
		executor:               cfg.Executor,
		verifier:               cfg.Verifier,
		patchSampler:           cfg.PatchSampler,
		axSnapshotFn:           cfg.AXSnapshotFn,
		axRunner:               observe.NewBoundedAXRunner(2, 250*time.Millisecond),
		journal:                NewActionJournal(defaultMaxJournalEntries),
		windowLockObserver:     cfg.WindowLockObserver,
		observerFn:             cfg.ObserverFn,
		observer:               cfg.Observer,
		preDispatchSettleDelay: settleDelay,
		postApprovalFocusWait:  focusWait,
		approvalSink:           cfg.ApprovalSink,
		onChallengesEmpty:      cfg.OnChallengesEmpty,
		currentLangFn:          cfg.CurrentLangFn,
		currentSafetyModeFn:    cfg.CurrentSafetyModeFn,
		onSafetyModeChange:     cfg.OnSafetyModeChange,
		telemetry:              cfg.Telemetry,
		approvalTTL:            cfg.ApprovalTTL,
		maxObservationAge:      cfg.MaxObservationAge,
		maxPendingChallenges:   cfg.MaxPendingChallenges,
		maxTrackedActions:      cfg.MaxTrackedActions,
		nowFn:                  nowFn,
		physicalCoords:         domain.DesktopUsesPhysicalCoords(runtime.GOOS),
		lockdownModeEnabled:    cfg.LockdownModeEnabled,
		challenges:             make(map[string]*pendingChallenge),
		actions:                make(map[string]actionRecord),
		approvalPolicy:         NewApprovalPolicyController(),
		accessPolicy:           cfg.AccessPolicy,
		webTaint:               &WebTaintTracker{},
		retryGuard:             NewDispatchedNoRetryGuard(),
		observeTokens:          NewObserveTokenStore(ObserveTokenTTL, MaxActiveObserveTokens, nowFn),
	}
	if len(cfg.SelfPIDs) > 0 {
		b.SetSelfPIDs(cfg.SelfPIDs)
	}
	if cfg.RelaxedApproval {
		_ = b.approvalPolicy.SetTier(ApprovalTierRelaxedSafe)
	}
	b.policyRevision.Store(1)
	b.monitorHealthy.Store(false) // Fail-closed until takeover monitor reports healthy.
	b.conservativeMode.Store(!cfg.RelaxedApproval)
	return b, nil
}

// IsDraining reports whether the broker has latched permanent shutdown draining.
func (b *SafetyBroker) IsDraining() bool {
	return b.draining.Load()
}

// StopLedgerRetry cancels any background degraded-ledger retry goroutines tied to this broker.
func (b *SafetyBroker) StopLedgerRetry() {
	if b != nil && b.lifecycleCancel != nil {
		b.lifecycleCancel()
	}
}

// BeginDrainAndShutdown permanently latches draining=true so NO new write leases, proposals,
// approvals, or peer provisioning can ever succeed, clears active leases/challenges/window lock,
// revokes epoch, cancels in-flight dispatch, and releases app-owned InputLedger state (Codex P1).
func (b *SafetyBroker) BeginDrainAndShutdown(reason domain.RevocationReason, detail string) StopTiming {
	b.draining.Store(true)
	b.StopLedgerRetry()
	b.mu.Lock()
	b.writeOwnerID = ""
	b.writeOwnerRole = ""
	b.writeOwnerInstGen = 0
	b.writeOwnerDisconnecting = false
	b.writeOwnerAutoScoped = false
	b.windowLock = LockedWindowScope{}
	b.sessionAllowedApps = nil
	b.leaseGen++
	b.mu.Unlock()
	return b.HandleTakeover(reason, detail)
}

// SetSelfPIDs registers Dive Makeup's own process PIDs (launcher, UI, approval) so window locking
// fails closed if the foreground window belongs to Dive Makeup itself.
func (b *SafetyBroker) SetSelfPIDs(pids []int) {
	cleaned := make([]int, 0, len(pids))
	for _, pid := range pids {
		if pid > 0 && !slices.Contains(cleaned, pid) {
			cleaned = append(cleaned, pid)
		}
	}
	b.mu.Lock()
	b.selfPIDs = cleaned
	b.mu.Unlock()
}

func (b *SafetyBroker) isSelfPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.selfPIDs, pid)
}

// SetAllowWaylandDesktopPseudoWindow controls whether SafetyBroker accepts the synthetic
// "wayland-desktop" pseudo-window reported by Linux Wayland XDG Portal backends.
// Defaults to false (fail-closed) on macOS, Windows, and X11.
func (b *SafetyBroker) SetAllowWaylandDesktopPseudoWindow(allow bool) {
	b.mu.Lock()
	b.allowWaylandDesktopPseudo = allow
	b.mu.Unlock()
}

func (b *SafetyBroker) waylandDesktopPseudoAllowed() bool {
	b.mu.Lock()
	allowed := b.allowWaylandDesktopPseudo
	b.mu.Unlock()
	return allowed
}

// WindowLock returns a snapshot copy of SafetyBroker's authoritative single-window lock.
func (b *SafetyBroker) WindowLock() LockedWindowScope {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.windowLock
}

// ClearWindowLock immediately clears SafetyBroker's single-window scope lock
// and bumps policyRevision when a lock was active so pending approvals cannot bypass lock changes.
func (b *SafetyBroker) ClearWindowLock() {
	b.mu.Lock()
	wasEnabled := b.windowLock.Enabled
	b.windowLock = LockedWindowScope{}
	b.mu.Unlock()
	if wasEnabled {
		b.BumpPolicyRevision()
	}
}

// SetWindowLock enables or clears SafetyBroker's single-window execution lock.
// When enabled=true, the locked target is derived strictly from a fresh broker-side observation
// (NEVER from client-supplied window IDs) and fails closed on missing active windows or Dive Makeup PIDs.
func (b *SafetyBroker) SetWindowLock(ctx context.Context, enabled bool) (ipc.SetWindowLockResponse, error) {
	if !enabled {
		b.ClearWindowLock()
		return ipc.SetWindowLockResponse{WindowLockEnabled: false}, nil
	}
	if b.draining.Load() {
		return ipc.SetWindowLockResponse{}, ErrBrokerDraining
	}
	if err := ctx.Err(); err != nil {
		return ipc.SetWindowLockResponse{}, err
	}

	var snap domain.ObservationSnapshot
	var err error
	if b.windowLockObserver != nil {
		snap, err = b.windowLockObserver(ctx)
	} else {
		probe := domain.ActionProposal{
			SessionID:     b.sessionID,
			Epoch:         b.epochs.Current(),
			ObservationID: fmt.Sprintf("lock-probe-%d", b.nowFn().UnixNano()),
			Action:        domain.Action{Kind: domain.ActionRelease},
		}
		snap, err = b.verifier(ctx, probe)
	}
	if err != nil {
		return ipc.SetWindowLockResponse{}, fmt.Errorf("%w: cannot observe active window to lock: %v", ErrTargetVerification, err)
	}
	win := snap.ActiveWindow
	if strings.TrimSpace(win.WindowID) == "" || win.PID <= 0 || isLockscreenWindow(win) {
		return ipc.SetWindowLockResponse{}, fmt.Errorf("%w: no eligible active window to lock", ErrTargetVerification)
	}
	if b.isSelfPID(win.PID) {
		return ipc.SetWindowLockResponse{}, fmt.Errorf("%w: cannot lock onto Dive Makeup's own window", ErrWindowLockActionOutsideScope)
	}
	if b.draining.Load() {
		return ipc.SetWindowLockResponse{}, ErrBrokerDraining
	}

	lock := LockedWindowScope{
		Enabled:              true,
		WindowID:             strings.TrimSpace(win.WindowID),
		PID:                  win.PID,
		ProcessStartUnixNano: win.ProcessStartUnixNano,
		// App name ONLY — NEVER copy raw window Title to avoid leaking sensitive titles over status IPC.
		AppLabel: sanitizeBadgeString(win.AppID, 128),
	}
	b.mu.Lock()
	changed := !b.windowLock.Enabled ||
		b.windowLock.WindowID != lock.WindowID ||
		b.windowLock.PID != lock.PID ||
		b.windowLock.ProcessStartUnixNano != lock.ProcessStartUnixNano
	b.windowLock = lock
	b.mu.Unlock()
	if changed {
		b.BumpPolicyRevision()
	}
	return ipc.SetWindowLockResponse{
		WindowLockEnabled: true,
		LockedWindowID:    lock.WindowID,
		LockedAppLabel:    lock.AppLabel,
	}, nil
}

func isWindowLockEscapeHotkey(act domain.Action) bool {
	if act.Kind != domain.ActionHotkey && act.Kind != domain.ActionPress {
		return false
	}
	// Reject bare tap of win/lwin/rwin/super/meta/cmd that opens Start Menu / Overview.
	if len(act.Keys) == 1 {
		switch strings.ToLower(strings.TrimSpace(act.Keys[0])) {
		case "win", "lwin", "rwin", "super", "meta", "cmd", "command", "metaleft", "metaright", "lcmd", "rcmd":
			return true
		}
	}
	mods, primaries := domain.PolicyKeyParts(act.Keys, runtime.GOOS)
	hasWinMod := mods["win"]
	for _, pk := range primaries {
		if pk == "lwin" || pk == "rwin" {
			hasWinMod = true
		}
	}
	// Standalone held/single modifiers without other primaries can escape scope via OS gestures/menus.
	if len(primaries) == 0 && (mods["cmd"] || hasWinMod || (act.Hold && mods["alt"])) {
		return true
	}
	for _, pk := range primaries {
		if pk == "f3" || pk == "f11" {
			return true
		}
		if pk == "tab" && (mods["cmd"] || mods["alt"] || hasWinMod) {
			return true
		}
		if pk == "space" && (mods["cmd"] || mods["alt"] || hasWinMod) {
			return true
		}
		if pk == "h" && mods["cmd"] {
			return true
		}
		if pk == "escape" && (mods["alt"] || mods["ctrl"]) {
			return true
		}
		if pk == "f4" && mods["alt"] {
			return true
		}
	}
	return false
}

func isWindowLockAllowedAction(locked LockedWindowScope, act domain.Action) error {
	if !locked.Enabled || act.Kind == domain.ActionRelease {
		return nil
	}
	if act.Kind == domain.ActionOpenApp {
		return fmt.Errorf("%w: open_app is blocked while single-window lock is active", ErrWindowLockActionOutsideScope)
	}
	if act.Kind == domain.ActionOpenURL {
		return fmt.Errorf("%w: open_url is blocked while single-window lock is active", ErrWindowLockActionOutsideScope)
	}
	if tid := strings.TrimSpace(act.TargetWindowID); tid != "" && tid != locked.WindowID {
		return fmt.Errorf("%w: target window %q does not match locked window %q", ErrWindowLockActionOutsideScope, tid, locked.WindowID)
	}
	if isWindowLockEscapeHotkey(act) {
		return fmt.Errorf("%w: focus-escaping hotkey is blocked while single-window lock is active", ErrWindowLockActionOutsideScope)
	}
	return nil
}

func isWindowLockTargetAllowed(locked LockedWindowScope, act domain.Action, obs domain.ObservationSnapshot) error {
	if !locked.Enabled || act.Kind == domain.ActionRelease {
		return nil
	}
	win := resolvedTargetWindow(domain.ActionProposal{Action: act}, obs)
	winID := strings.TrimSpace(win.WindowID)
	sameProc := locked.PID > 0 &&
		win.PID == locked.PID &&
		(locked.ProcessStartUnixNano == 0 || win.ProcessStartUnixNano == locked.ProcessStartUnixNano)
	// Require exact locked WindowID; allow same-PID fallback strictly for un-ID'd transient popups/menus.
	if sameProc && (winID == locked.WindowID || winID == "") {
		return nil
	}
	return fmt.Errorf("%w: active window drifted outside locked scope", ErrWindowLockFocusDrifted)
}

// CurrentEpoch returns the active monotonic epoch.
func (b *SafetyBroker) CurrentEpoch() uint64 {
	return b.epochs.Current()
}

// IsTakeoverMonitorHealthy reports whether the broker's takeover monitor health flag is active.
func (b *SafetyBroker) IsTakeoverMonitorHealthy() bool {
	return b.monitorHealthy.Load()
}

// PolicyRevision returns the current policy version.
func (b *SafetyBroker) PolicyRevision() uint64 {
	return b.policyRevision.Load()
}

// BumpPolicyRevision increments the policy version, cancels any in-flight verification context,
// and automatically invalidates all older pending approvals.
func (b *SafetyBroker) BumpPolicyRevision() uint64 {
	rev := b.policyRevision.Add(1)
	b.cancelMu.Lock()
	var verifyCancel context.CancelFunc
	if b.inflightIsVerify {
		verifyCancel = b.inflightCancel
	}
	b.cancelMu.Unlock()
	if verifyCancel != nil {
		verifyCancel()
	}
	b.mu.Lock()
	var touchedAuto bool
	autoOwnerID := b.writeOwnerID
	autoInstGen := b.writeOwnerInstGen
	autoLeaseGen := b.leaseGen
	clearedChallenges := false
	for id, ch := range b.challenges {
		if ch.policyRevision != rev {
			if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
				ch.principalID == autoOwnerID && ch.principalInstGen == autoInstGen && ch.leaseGen == autoLeaseGen {
				touchedAuto = true
			}
			b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, "policy revision changed")
			b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			delete(b.challenges, id)
			clearedChallenges = true
		}
	}
	var cand autoLeaseReleaseCandidate
	if touchedAuto {
		cand = b.autoLeaseReleaseCandidateLocked(autoOwnerID, autoInstGen, autoLeaseGen)
	}
	emptyNow := clearedChallenges && len(b.challenges) == 0
	emptySeq := b.challengeSeq
	b.mu.Unlock()
	if emptyNow {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return rev
}

// SetConservativeMode toggles conservative approval policy (L2 interactive actions require approval).
func (b *SafetyBroker) SetConservativeMode(enabled bool) {
	prev := b.conservativeMode.Swap(enabled)
	if prev != enabled {
		b.BumpPolicyRevision()
	}
}

// SetTakeoverMonitorHealthy updates monitor health. Any transition to unhealthy
// immediately fails closed by revoking the current epoch, canceling in-flight dispatch,
// and releasing app-owned InputLedger keys/buttons (Codex P1-15).
func (b *SafetyBroker) SetTakeoverMonitorHealthy(healthy bool) {
	prev := b.monitorHealthy.Swap(healthy)
	if prev && !healthy {
		_ = b.HandleTakeover(domain.RevokeHealthUnhealthy, "takeover monitor became unhealthy")
	}
}

// SetObserver installs an optional observer implementation (e.g. supporting CaptureLockedWindow
// for zero-neighbor-pixel single-window capture under WindowLock).
func (b *SafetyBroker) SetObserver(obs any) {
	b.mu.Lock()
	b.observer = obs
	b.mu.Unlock()
}

func (b *SafetyBroker) observerObject() any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.observer
}

// SetAccessPolicy installs or replaces the unified cross-agent App & Domain Access Policy
// and bumps policyRevision so pending approval challenges cannot bypass updated deny rules.
func (b *SafetyBroker) SetAccessPolicy(pol *AppDomainPolicy) {
	b.mu.Lock()
	b.accessPolicy = pol
	b.mu.Unlock()
	b.BumpPolicyRevision()
}

// AccessPolicy returns the installed unified cross-agent App & Domain Access Policy (or nil).
func (b *SafetyBroker) AccessPolicy() *AppDomainPolicy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.accessPolicy
}

// ApprovalTier returns the active approval tier (defaulting to ApprovalTierStandard if unset).
func (b *SafetyBroker) ApprovalTier() ApprovalTier {
	b.mu.Lock()
	pol := b.approvalPolicy
	b.mu.Unlock()
	if pol == nil {
		return ApprovalTierStandard
	}
	return pol.Tier()
}

// SetReadOnlyLocked toggles the broker's authoritative read-only execution lock.
// When locked, AcquireWriteLease and Propose fail closed with ErrNoWriteLease.
func (b *SafetyBroker) SetReadOnlyLocked(locked bool) {
	b.readOnlyLocked.Store(locked)
}

// IsReadOnlyLocked reports whether the broker is locked in read-only mode.
func (b *SafetyBroker) IsReadOnlyLocked() bool {
	return b.readOnlyLocked.Load()
}

// SetPolicyState atomically updates the approval tier, conservative mode, and read-only lock
// under a single lock acquisition so locking to read_only + standard never transiently unlocks
// write execution, then bumps policyRevision so pending or in-flight verifications cannot bypass
// the updated policy.
func (b *SafetyBroker) SetPolicyState(tier ApprovalTier, readOnlyLocked bool) error {
	if b.draining.Load() {
		return ErrBrokerDraining
	}
	b.mu.Lock()
	if b.draining.Load() {
		b.mu.Unlock()
		return ErrBrokerDraining
	}
	if b.approvalPolicy == nil {
		b.approvalPolicy = NewApprovalPolicyController()
	}
	if err := b.approvalPolicy.SetTier(tier); err != nil {
		b.mu.Unlock()
		return err
	}
	b.conservativeMode.Store(tier != ApprovalTierRelaxedSafe && tier != ApprovalTierFullAuto)
	b.readOnlyLocked.Store(readOnlyLocked)
	b.mu.Unlock()
	b.BumpPolicyRevision()
	return nil
}

// SetApprovalTier updates the active approval tier (rejecting forbidden "never" tier fail-closed
// and rejecting updates while draining), clears any read-only lock, and bumps policyRevision so
// pending or in-flight verifications cannot bypass the updated policy.
func (b *SafetyBroker) SetApprovalTier(tier ApprovalTier) error {
	return b.SetPolicyState(tier, false)
}

// QuietRemaining returns the remaining human quiet period duration (including cooperative yields).
func (b *SafetyBroker) QuietRemaining() time.Duration {
	if b == nil || b.quiet == nil {
		return 0
	}
	return b.quiet.Remaining()
}

// SetTaskUserIntent computes and stores explicit user intent flags from the active user prompt.
// An empty prompt clears the flags. Callers MUST NEVER expose this method to RoleMCP.
func (b *SafetyBroker) SetTaskUserIntent(prompt string) {
	flags := ExtractExplicitUserIntent(prompt)
	b.mu.Lock()
	b.taskUserIntent = flags
	b.mu.Unlock()
}

func canonicalAppKey(appID string) string {
	return strings.ToLower(strings.TrimSpace(appID))
}

func (b *SafetyBroker) isSessionAllowedApp(appID string) bool {
	key := canonicalAppKey(appID)
	if key == "" {
		return false
	}
	b.mu.Lock()
	allowed := b.sessionAllowedApps[key]
	b.mu.Unlock()
	return allowed
}

// ClearSessionAllowedApps revokes all per-session app approvals.
func (b *SafetyBroker) ClearSessionAllowedApps() {
	b.mu.Lock()
	b.sessionAllowedApps = nil
	b.mu.Unlock()
}

// ResetHumanSessionTaint clears web taint and task user intent for a human session reset when no
// RoleMCP principal actively holds the write lease. It never clears retryGuard (textInterrupts),
// recentClicks, or windowLock.
func (b *SafetyBroker) ResetHumanSessionTaint() bool {
	b.mu.Lock()
	if b.writeOwnerID != "" && b.writeOwnerRole == domain.RoleMCP {
		b.mu.Unlock()
		return false
	}
	if b.webTaint != nil {
		b.webTaint.Reset()
	}
	b.taskUserIntent = UserIntentFlags{}
	b.mu.Unlock()
	return true
}

// ResetTransientSessionGuards clears session web taint, task user intent, session-allowed apps,
// repeat-click history, and interrupted-typing guards on explicit RoleLauncher session reset
// WITHOUT clearing windowLock.
func (b *SafetyBroker) ResetTransientSessionGuards() {
	if b.webTaint != nil {
		b.webTaint.Reset()
	}
	if b.retryGuard != nil {
		b.retryGuard.ResetTextInterrupts()
	}
	b.mu.Lock()
	b.recentClicks = nil
	b.taskUserIntent = UserIntentFlags{}
	b.sessionAllowedApps = nil
	b.mu.Unlock()
}

// ResetWebTaint clears session web taint, repeat-click history, interrupted-typing guards,
// and single-window lock on explicit fresh user session reset.
func (b *SafetyBroker) ResetWebTaint() {
	b.ResetTransientSessionGuards()
	b.mu.Lock()
	b.windowLock = LockedWindowScope{}
	b.mu.Unlock()
}

// LockdownModeEnabled reports the read-only host macOS Lockdown Mode diagnostic flag.
func (b *SafetyBroker) LockdownModeEnabled() bool {
	if b == nil {
		return false
	}
	return b.lockdownModeEnabled
}
