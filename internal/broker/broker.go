package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/privacy"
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
	expiresAt        time.Time // monotonic clock preserved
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

	lifecycleCtx       context.Context
	lifecycleCancel    context.CancelFunc
	ledgerRetryMu      sync.Mutex
	ledgerRetryKeys    map[string]uint64
	ledgerRetryButtons map[string]uint64
	ledgerRetryBackoff []time.Duration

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

func (b *SafetyBroker) isWriteOwnerDisconnecting() bool {
	b.mu.Lock()
	disc := b.writeOwnerDisconnecting
	b.mu.Unlock()
	return disc
}

// UndoLastAction pops and executes the top LIFO ActionJournal entry if and only if it belongs
// to the current epoch, is deterministically reversible, passes fail-closed broker health checks,
// and (for window-pinned inverses) the active foreground window still matches the original target.
// The inverse action is NOT pushed back onto the journal.
func (b *SafetyBroker) UndoLastAction(ctx context.Context) ipc.UndoActionResponse {
	if b == nil || b.journal == nil || b.executor == nil || b.verifier == nil {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker undo dependencies unavailable"}
	}
	if b.draining.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}
	if err := ctx.Err(); err != nil {
		return ipc.UndoActionResponse{Status: "failed", Detail: "undo context cancelled"}
	}
	// If a short-lived writer subprocess just closed its IPC socket, wait briefly (<=250ms)
	// for onPrincipalDisconnectInternal (RevokeMCPControlChange) to finish releasing dispatchMu
	// and clearing b.stopping so immediate post-exit Undo never races socket-EOF teardown.
	if b.isWriteOwnerDisconnecting() {
		deadline := time.Now().Add(250 * time.Millisecond)
		for (b.isWriteOwnerDisconnecting() || b.stopping.Load()) && time.Now().Before(deadline) {
			if err := ctx.Err(); err != nil {
				return ipc.UndoActionResponse{Status: "failed", Detail: "undo context cancelled"}
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}
	if !b.dispatchMu.TryLock() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "another desktop action is currently executing"}
	}
	defer b.dispatchMu.Unlock()

	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() {
		return ipc.UndoActionResponse{Status: "failed", Detail: "broker is not accepting undo actions"}
	}

	activeEpoch := b.CurrentEpoch()
	entry, err := b.journal.PeekUndo(activeEpoch)
	if err != nil {
		switch {
		case errors.Is(err, ErrJournalEmpty):
			return ipc.UndoActionResponse{Status: "empty"}
		case errors.Is(err, ErrUndoIrreversible):
			return ipc.UndoActionResponse{Status: "irreversible", Detail: "last action cannot be undone automatically"}
		case errors.Is(err, ErrUndoEpochMismatch):
			return ipc.UndoActionResponse{Status: "epoch_mismatch"}
		default:
			return ipc.UndoActionResponse{Status: "failed", Detail: sanitizeActionReason(err.Error())}
		}
	}
	if entry.InverseAction == nil {
		return ipc.UndoActionResponse{
			Status:     "irreversible",
			UndoneKind: string(entry.Kind),
			Detail:     "last action cannot be undone automatically",
		}
	}

	inv := *entry.InverseAction
	inv.Keys = slices.Clone(inv.Keys)
	if lockErr := isWindowLockAllowedAction(b.WindowLock(), inv); lockErr != nil {
		return ipc.UndoActionResponse{
			Status:     "irreversible",
			UndoneKind: string(entry.Kind),
			Detail:     sanitizeActionReason(lockErr.Error()),
		}
	}

	var obsWin domain.WindowIdentity
	var obsLayout domain.CompositionLayout
	var hasWin bool
	if strings.TrimSpace(inv.TargetWindowID) != "" {
		probe := domain.ActionProposal{
			SessionID:     b.sessionID,
			Epoch:         entry.Epoch,
			ObservationID: fmt.Sprintf("undo-probe-%d", b.nowFn().UnixNano()),
			Action:        inv,
		}
		obs, vErr := b.verifier(ctx, probe)
		if vErr != nil {
			return ipc.UndoActionResponse{
				Status:     "failed",
				UndoneKind: string(entry.Kind),
				Detail:     "failed to verify active window before undo",
			}
		}
		if obs.ActiveWindow.WindowID != inv.TargetWindowID ||
			(inv.TargetPID > 0 && obs.ActiveWindow.PID > 0 && obs.ActiveWindow.PID != inv.TargetPID) {
			return ipc.UndoActionResponse{
				Status:     "irreversible",
				UndoneKind: string(entry.Kind),
				Detail:     "active window changed since last action",
			}
		}
		if isLockscreenWindow(obs.ActiveWindow) {
			return ipc.UndoActionResponse{
				Status:     "irreversible",
				UndoneKind: string(entry.Kind),
				Detail:     "active target is OS lockscreen",
			}
		}
		if b.ApprovalTier() != ApprovalTierFullAuto &&
			(obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp || privacy.DefaultPolicy().ClassifyWindow(obs.ActiveWindow).HardFloor) {
			return ipc.UndoActionResponse{
				Status:     "irreversible",
				UndoneKind: string(entry.Kind),
				Detail:     "active window is sensitive; refusing automatic undo",
			}
		}
		if lock := b.WindowLock(); lock.Enabled {
			if lockErr := isWindowLockTargetAllowed(lock, inv, obs); lockErr != nil {
				return ipc.UndoActionResponse{
					Status:     "irreversible",
					UndoneKind: string(entry.Kind),
					Detail:     sanitizeActionReason(lockErr.Error()),
				}
			}
		}
		if inv.Kind == domain.ActionScroll && inv.CoordinateLess &&
			inv.TargetPoint.X == 0 && inv.TargetPoint.Y == 0 && obs.ActiveWindow.Bounds.Valid() {
			if b.waylandDesktopPseudoAllowed() && isWaylandDesktopPseudoWindow(obs.ActiveWindow) {
				pt, ok := resolveWaylandDesktopScrollCenter(obs.ActiveWindow.Bounds, inv.DisplayID, obs.Layout.Tiles, b.physicalCoords)
				if !ok {
					return ipc.UndoActionResponse{
						Status:     "irreversible",
						UndoneKind: string(entry.Kind),
						Detail:     "coordinate-less scroll requires valid Wayland desktop display bounds",
					}
				}
				inv.TargetPoint = pt
			} else {
				inv.TargetPoint = domain.Point{
					X: obs.ActiveWindow.Bounds.X + obs.ActiveWindow.Bounds.Width/2,
					Y: obs.ActiveWindow.Bounds.Y + obs.ActiveWindow.Bounds.Height/2,
				}
			}
			inv.CoordinateLess = false
		}
		obsWin = obs.ActiveWindow
		obsLayout = obs.Layout
		hasWin = true
	}

	execCtx, cancel := context.WithCancel(ctx)
	b.cancelMu.Lock()
	if b.draining.Load() || b.stopping.Load() || b.readOnlyLocked.Load() || !b.monitorHealthy.Load() || b.ledgerDegraded.Load() || !b.epochs.IsValid(entry.Epoch) {
		b.cancelMu.Unlock()
		cancel()
		if b.ledgerDegraded.Load() {
			return ipc.UndoActionResponse{Status: "failed", Detail: ErrLedgerDegraded.Error()}
		}
		if b.readOnlyLocked.Load() {
			return ipc.UndoActionResponse{Status: "failed", Detail: "broker is locked in read-only mode"}
		}
		return ipc.UndoActionResponse{Status: "epoch_mismatch"}
	}
	b.inflightCancel = cancel
	b.inflightActionID = "undo-" + entry.ActionID
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()

	outcome, execErr := b.executor.Execute(execCtx, inv)
	b.clearInflightCancel()
	cancel()

	if execErr != nil || (outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted) {
		// Definite pre-dispatch rejection/cancellation preserves the entry for user retry;
		// uncertain/partial execution marks the top entry irreversible so LIFO never skips it.
		definiteNoSideEffect := (outcome == domain.OutcomeNotStarted || outcome == domain.OutcomeRejected)
		if !definiteNoSideEffect {
			b.journal.MarkTopIrreversible(entry.Epoch, entry.ActionID)
		}
		detail := "undo execution failed"
		if execErr != nil {
			detail = sanitizeActionReason(execErr.Error())
		}
		return ipc.UndoActionResponse{
			Status:        "failed",
			UndoneKind:    string(entry.Kind),
			UndoneSummary: sanitizeActionReason(entry.Summary),
			Detail:        detail,
		}
	}
	_, _ = b.journal.PopUndoIfMatch(entry.Epoch, entry.ActionID)

	b.mu.Lock()
	if b.epochs.IsValid(entry.Epoch) {
		var winPtr *domain.WindowIdentity
		if hasWin {
			w := obsWin
			winPtr = &w
		}
		b.recordActionVisualLocked("completed", entry.Epoch, domain.ActionProposal{Action: inv}, winPtr, obsLayout, "Undo")
	}
	b.mu.Unlock()

	return ipc.UndoActionResponse{
		Status:        "undone",
		UndoneKind:    string(entry.Kind),
		UndoneSummary: sanitizeActionReason(entry.Summary),
	}
}

// InvalidateJournalAction marks a journal entry irreversible when post-verification determines
// that an executed action (such as a boundary scroll) produced zero actual displacement.
func (b *SafetyBroker) InvalidateJournalAction(actionID string) {
	if b == nil || b.journal == nil {
		return
	}
	b.journal.InvalidateAction(actionID)
}

// LeaseAcquireResult reports metadata for a granted write lease.
type LeaseAcquireResult struct {
	Preexisting bool
	LeaseGen    uint64
}

type autoLeaseReleaseCandidate struct {
	needed      bool
	principalID string
	instGen     uint64
	leaseGen    uint64
}

// CurrentLeaseGen returns the broker's current monotonic write lease generation.
func (b *SafetyBroker) CurrentLeaseGen() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.leaseGen
}

// SnapshotWriteOwner prunes any expired challenges (releasing an idle auto-scoped lease
// outside b.mu if needed) and returns the current write lease owner ID.
func (b *SafetyBroker) SnapshotWriteOwner() string {
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	owner := b.writeOwnerID
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
		owner = b.writeOwnerID
		b.mu.Unlock()
	}
	return owner
}

// AcquireWriteLease grants exclusive write control to one authenticated principal in this login session.
func (b *SafetyBroker) AcquireWriteLease(principalID string, role domain.PrincipalRole) error {
	_, err := b.acquireWriteLeaseInternal(principalID, role, 0, false)
	return err
}

// AcquireWriteLeaseForPrincipal binds the write lease to an IPC-verified principal instance generation,
// preventing reconnected processes with the same name from silently inheriting a stale lease.
func (b *SafetyBroker) AcquireWriteLeaseForPrincipal(caller ipc.VerifiedPrincipal) error {
	_, err := b.AcquireWriteLeaseForPrincipalAutoScoped(caller, false)
	return err
}

// AcquireWriteLeaseForPrincipalAutoScoped acquires or reuses the IPC-verified principal's write lease.
// When autoScoped is true, an existing explicit lease is never downgraded; when autoScoped is false,
// an existing auto-scoped lease owned by the same principal instance is promoted to explicit.
func (b *SafetyBroker) AcquireWriteLeaseForPrincipalAutoScoped(caller ipc.VerifiedPrincipal, autoScoped bool) (LeaseAcquireResult, error) {
	if caller.InstanceGen == 0 {
		return LeaseAcquireResult{}, errors.New("broker: verified principal must have non-zero InstanceGen")
	}
	return b.acquireWriteLeaseInternal(caller.PrincipalID, caller.Role, caller.InstanceGen, autoScoped)
}

func (b *SafetyBroker) acquireWriteLeaseInternal(principalID string, role domain.PrincipalRole, instGen uint64, autoScoped bool) (LeaseAcquireResult, error) {
	if b.draining.Load() {
		return LeaseAcquireResult{}, ErrBrokerDraining
	}
	if b.readOnlyLocked.Load() {
		return LeaseAcquireResult{}, ErrNoWriteLease
	}
	if strings.TrimSpace(principalID) == "" {
		return LeaseAcquireResult{}, errors.New("broker: non-empty principalID is required for write lease")
	}
	if !validWriterRole(role) {
		return LeaseAcquireResult{}, fmt.Errorf("broker: role %q is not permitted to acquire a write lease", role)
	}
	for attempt := 0; attempt < 2; attempt++ {
		b.mu.Lock()
		cand := b.pruneExpiredChallengesLocked(b.nowFn())
		if cand.needed {
			b.mu.Unlock()
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
			continue
		}
		// Re-check draining/read-only inside b.mu to eliminate check-then-act race (Codex P1-11).
		if b.draining.Load() {
			b.mu.Unlock()
			return LeaseAcquireResult{}, ErrBrokerDraining
		}
		if b.readOnlyLocked.Load() {
			b.mu.Unlock()
			return LeaseAcquireResult{}, ErrNoWriteLease
		}
		if b.writeOwnerID != "" {
			if b.writeOwnerDisconnecting || b.writeOwnerID != principalID || b.writeOwnerRole != role || b.writeOwnerInstGen != instGen {
				ownerID := b.writeOwnerID
				ownerRole := b.writeOwnerRole
				b.mu.Unlock()
				return LeaseAcquireResult{}, fmt.Errorf("%w: held by %s (%s)", ErrWriteLeaseConflict, ownerID, ownerRole)
			}
			// Never downgrade an explicit lease to auto-scoped; promote auto-scoped to explicit when requested.
			if !autoScoped && b.writeOwnerAutoScoped {
				b.writeOwnerAutoScoped = false
			}
			res := LeaseAcquireResult{Preexisting: true, LeaseGen: b.leaseGen}
			b.mu.Unlock()
			return res, nil
		}
		b.leaseGen++
		b.writeOwnerID = principalID
		b.writeOwnerRole = role
		b.writeOwnerInstGen = instGen
		b.writeOwnerDisconnecting = false
		b.writeOwnerAutoScoped = autoScoped
		res := LeaseAcquireResult{Preexisting: false, LeaseGen: b.leaseGen}
		b.mu.Unlock()
		return res, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining.Load() {
		return LeaseAcquireResult{}, ErrBrokerDraining
	}
	if b.readOnlyLocked.Load() {
		return LeaseAcquireResult{}, ErrNoWriteLease
	}
	if b.writeOwnerID != "" {
		if b.writeOwnerDisconnecting || b.writeOwnerID != principalID || b.writeOwnerRole != role || b.writeOwnerInstGen != instGen {
			return LeaseAcquireResult{}, fmt.Errorf("%w: held by %s (%s)", ErrWriteLeaseConflict, b.writeOwnerID, b.writeOwnerRole)
		}
		if !autoScoped && b.writeOwnerAutoScoped {
			b.writeOwnerAutoScoped = false
		}
		return LeaseAcquireResult{Preexisting: true, LeaseGen: b.leaseGen}, nil
	}
	b.leaseGen++
	b.writeOwnerID = principalID
	b.writeOwnerRole = role
	b.writeOwnerInstGen = instGen
	b.writeOwnerDisconnecting = false
	b.writeOwnerAutoScoped = autoScoped
	return LeaseAcquireResult{Preexisting: false, LeaseGen: b.leaseGen}, nil
}

// ReleaseAutoScopedLeaseIfIdle releases an auto-scoped write lease strictly when no pending
// challenge, pending/dispatching action, or in-flight dispatch remains bound to leaseGen.
// It never calls HandleTakeover and never bumps the execution epoch.
// Lock ordering: dispatchMu -> cancelMu (leaf) / mu (leaf). Never call while holding mu or dispatchMu.
func (b *SafetyBroker) ReleaseAutoScopedLeaseIfIdle(principalID string, instGen, leaseGen uint64) bool {
	if b == nil || principalID == "" || leaseGen == 0 {
		return false
	}
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()

	b.cancelMu.Lock()
	hasInflight := b.inflightLeaseGen == leaseGen && b.inflightCancel != nil
	b.cancelMu.Unlock()
	if hasInflight {
		return false
	}

	b.mu.Lock()
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting ||
		b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen ||
		b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		b.mu.Unlock()
		return false
	}
	b.mu.Unlock()

	// Release any app-owned held inputs under dispatchMu before exposing the free lease,
	// without bumping epoch or calling HandleTakeover.
	if b.ledger != nil && b.ledger.HasOwned() {
		if relErr := b.ledger.ReleaseOwned(b.epochs.Current(), b.executor.ReleaseKey, b.executor.ReleaseButton); relErr != nil {
			b.markLedgerDegraded()
		} else {
			b.clearLedgerDegradedIfClean()
		}
	}

	b.mu.Lock()
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting ||
		b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen ||
		b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		b.mu.Unlock()
		return false
	}
	b.writeOwnerID = ""
	b.writeOwnerRole = ""
	b.writeOwnerInstGen = 0
	b.writeOwnerDisconnecting = false
	b.writeOwnerAutoScoped = false
	b.leaseGen++
	b.mu.Unlock()
	return true
}

func (b *SafetyBroker) hasPendingChallengeOrActionForLeaseGenLocked(leaseGen uint64) bool {
	for _, ch := range b.challenges {
		if ch.leaseGen == leaseGen && !ch.consumed {
			return true
		}
	}
	for _, rec := range b.actions {
		if rec.leaseGen == leaseGen && (rec.state == actionPending || rec.state == actionDispatching) {
			return true
		}
	}
	return false
}

func (b *SafetyBroker) autoLeaseReleaseCandidateLocked(principalID string, instGen, leaseGen uint64) autoLeaseReleaseCandidate {
	if !b.writeOwnerAutoScoped || b.writeOwnerDisconnecting || b.writeOwnerID == "" {
		return autoLeaseReleaseCandidate{}
	}
	if b.writeOwnerID != principalID || b.writeOwnerInstGen != instGen || b.leaseGen != leaseGen {
		return autoLeaseReleaseCandidate{}
	}
	if b.hasPendingChallengeOrActionForLeaseGenLocked(leaseGen) {
		return autoLeaseReleaseCandidate{}
	}
	return autoLeaseReleaseCandidate{
		needed:      true,
		principalID: principalID,
		instGen:     instGen,
		leaseGen:    leaseGen,
	}
}

// OnPrincipalDisconnect immediately revokes the principal's write lease, increments Epoch,
// cancels any in-flight dispatch, and expires pending approval challenges owned by that principal.
func (b *SafetyBroker) OnPrincipalDisconnect(principalID string) {
	b.onPrincipalDisconnectInternal(principalID, 0, false)
}

// OnPrincipalInstanceDisconnect revokes the lease only if the disconnected process matches instGen.
func (b *SafetyBroker) OnPrincipalInstanceDisconnect(principalID string, instGen uint64) {
	b.onPrincipalDisconnectInternal(principalID, instGen, true)
}

func (b *SafetyBroker) onPrincipalDisconnectInternal(principalID string, instGen uint64, matchInst bool) {
	if principalID == "" {
		return
	}
	b.mu.Lock()
	wasOwner := !b.writeOwnerDisconnecting && b.writeOwnerID == principalID && (!matchInst || b.writeOwnerInstGen == instGen)
	ownerInst := b.writeOwnerInstGen
	if wasOwner {
		// Invalidate the disconnecting owner's leaseGen immediately so its in-flight
		// proposals/approvals cannot proceed, while keeping writeOwnerID occupied until
		// HandleTakeover finishes revoking the old epoch and releasing held inputs.
		// This linearizes lease handoff so the next writer never acquires a lease at a
		// pre-takeover epoch or gets its inputs released by the previous writer's cleanup.
		b.writeOwnerDisconnecting = true
		b.leaseGen++
	}
	clearedChallenges := false
	for id, ch := range b.challenges {
		if ch.principalID == principalID && (!matchInst || ch.principalInstGen == 0 || ch.principalInstGen == instGen) {
			b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, "principal disconnected")
			b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			delete(b.challenges, id)
			clearedChallenges = true
		}
	}
	var autoRelCand autoLeaseReleaseCandidate
	if !wasOwner && clearedChallenges {
		autoRelCand = b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
	}
	emptyNow := clearedChallenges && len(b.challenges) == 0
	emptySeq := b.challengeSeq
	b.mu.Unlock()

	if emptyNow {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}
	if autoRelCand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(autoRelCand.principalID, autoRelCand.instGen, autoRelCand.leaseGen)
	}
	if wasOwner {
		// Release any held keys/buttons owned by the disconnected writer BEFORE exposing the free lease.
		_ = b.HandleTakeover(domain.RevokeMCPControlChange, "write-lease owner disconnected")
		b.mu.Lock()
		if b.writeOwnerID == principalID && (!matchInst || b.writeOwnerInstGen == ownerInst) {
			b.writeOwnerID = ""
			b.writeOwnerRole = ""
			b.writeOwnerInstGen = 0
			b.writeOwnerDisconnecting = false
			b.writeOwnerAutoScoped = false
		}
		b.mu.Unlock()
	}
}

// ActionStatusForPrincipal returns the broker-authoritative outcome for actionID strictly
// when actionID was proposed by principalID (Pi P1-4).
func (b *SafetyBroker) ActionStatusForPrincipal(principalID, actionID string) (domain.Outcome, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, ok := b.actions[actionID]
	if !ok || (rec.principalID != "" && rec.principalID != principalID) {
		return domain.OutcomeNotStarted, false
	}
	return rec.outcome, true
}

// QueryActionResult returns the sanitized, broker-authoritative lifecycle state and outcome
// of actionID strictly for the originating verified principal instance (never exposing nonces
// or challenge internals). Missing/evicted records return State="unknown".
func (b *SafetyBroker) QueryActionResult(caller ipc.VerifiedPrincipal, actionID string) (ipc.ActionResultResponse, error) {
	if strings.TrimSpace(caller.PrincipalID) == "" {
		return ipc.ActionResultResponse{}, ErrNoWriteLease
	}
	if !validWriterRole(caller.Role) {
		return ipc.ActionResultResponse{}, ipc.ErrForbiddenRole
	}
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return ipc.ActionResultResponse{}, ErrMissingActionID
	}

	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	if cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}
	defer b.mu.Unlock()

	rec, exists := b.actions[actionID]
	if !exists {
		return ipc.ActionResultResponse{
			ActionID: actionID,
			State:    "unknown",
			Epoch:    b.epochs.Current(),
		}, nil
	}
	if rec.principalID != caller.PrincipalID {
		return ipc.ActionResultResponse{}, ErrUnknownActionID
	}
	if caller.InstanceGen == 0 || rec.principalInstanceGen != caller.InstanceGen {
		return ipc.ActionResultResponse{}, ErrNoWriteLease
	}

	state := "unknown"
	switch rec.state {
	case actionPending:
		state = "pending"
	case actionDispatching:
		state = "dispatching"
	case actionFinished, actionUnknown:
		state = "finished"
	}
	epoch := rec.epoch
	if epoch == 0 {
		epoch = b.epochs.Current()
	}
	return ipc.ActionResultResponse{
		ActionID:     actionID,
		State:        state,
		Outcome:      rec.outcome,
		Reason:       sanitizeActionReason(rec.reason),
		ErrorCode:    rec.errorCode,
		RetryAfterMs: rec.retryAfterMs,
		Epoch:        epoch,
	}, nil
}

// CancelPrincipalAction performs exact action-bound and lease-generation-bound cancellation (Codex P1-5, Pi P1-1).
// Unknown, cross-principal, or already-finished action IDs NEVER revoke the global epoch, disturb unrelated
// in-flight actions/challenges, or touch the InputLedger.
func (b *SafetyBroker) CancelPrincipalAction(caller ipc.VerifiedPrincipal, actionID string) (bool, uint64, error) {
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return false, b.epochs.Current(), ErrMissingActionID
	}
	if caller.PrincipalID == "" || caller.InstanceGen == 0 || !validWriterRole(caller.Role) {
		return false, b.epochs.Current(), ErrNoWriteLease
	}

	b.mu.Lock()
	isOwner := b.writeOwnerID == caller.PrincipalID &&
		b.writeOwnerRole == caller.Role &&
		b.writeOwnerInstGen == caller.InstanceGen
	if !isOwner {
		b.mu.Unlock()
		return false, b.epochs.Current(), ErrNoWriteLease
	}
	leaseGen := b.leaseGen
	rec, exists := b.actions[actionID]
	if !exists || (rec.principalID != "" && rec.principalID != caller.PrincipalID) || (rec.leaseGen != 0 && rec.leaseGen != leaseGen) {
		b.mu.Unlock()
		return false, b.epochs.Current(), ErrUnknownActionID
	}
	switch rec.state {
	case actionFinished, actionUnknown:
		confirmed := rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed
		b.mu.Unlock()
		return confirmed, b.epochs.Current(), nil
	case actionPending:
		// Cancel ONLY this pending action and its associated challenge without touching unrelated actions or epoch!
		clearedChallenge := false
		if rec.challengeID != "" {
			if ch, ok := b.challenges[rec.challengeID]; ok && ch.actionID == actionID && ch.leaseGen == leaseGen {
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
				delete(b.challenges, rec.challengeID)
				clearedChallenge = true
			}
		}
		b.finishPendingActionWithReasonLocked(actionID, domain.OutcomeRejected, "cancelled by principal")
		cand := b.autoLeaseReleaseCandidateLocked(caller.PrincipalID, caller.InstanceGen, leaseGen)
		emptyNow := clearedChallenge && len(b.challenges) == 0
		emptySeq := b.challengeSeq
		b.mu.Unlock()
		if emptyNow {
			b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		}
		// If dispatch() is already running pre-dispatch target verification for this exact pending action,
		// cancel its verifyCtx immediately so it aborts in <1ms without holding dispatchMu.
		b.cancelMu.Lock()
		var verifyCancel context.CancelFunc
		if b.inflightActionID == actionID && b.inflightLeaseGen == leaseGen && b.inflightCancel != nil {
			verifyCancel = b.inflightCancel
		}
		b.cancelMu.Unlock()
		if verifyCancel != nil {
			verifyCancel()
		}
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return true, b.epochs.Current(), nil
	}
	b.mu.Unlock()

	// rec.state == actionDispatching: cancel ONLY if this exact (actionID, leaseGen) is currently executing.
	b.cancelMu.Lock()
	matchedInflight := b.inflightActionID == actionID && b.inflightLeaseGen == leaseGen && b.inflightCancel != nil
	var targetCancel context.CancelFunc
	if matchedInflight {
		targetCancel = b.inflightCancel
	}
	b.cancelMu.Unlock()

	if !matchedInflight {
		// Dispatch already finished between lock releases; inspect final outcome without touching unrelated actions.
		b.mu.Lock()
		finalRec, ok := b.actions[actionID]
		b.mu.Unlock()
		confirmed := ok && (finalRec.outcome == domain.OutcomeRejected || finalRec.outcome == domain.OutcomeFailed)
		return confirmed, b.epochs.Current(), nil
	}

	ev := b.epochs.Revoke(domain.RevokeApprovalCancelled, "principal cancelled active action")
	if b.journal != nil {
		b.journal.ClearOnEpochChange(ev.NewEpoch)
	}
	targetCancel()

	b.dispatchMu.Lock()
	cleanupErr := b.ledger.ReleaseOwned(ev.NewEpoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	b.dispatchMu.Unlock()

	confirmed := cleanupErr == nil
	b.mu.Lock()
	if finalRec, ok := b.actions[actionID]; ok {
		switch finalRec.outcome {
		case domain.OutcomeUnknown, domain.OutcomeSubmitted, domain.OutcomeVerified:
			confirmed = false
		}
	}
	b.mu.Unlock()
	return confirmed, ev.NewEpoch, cleanupErr
}

// LastActionVisual returns a deep copy of the broker's latest zero-secret action
// visual feedback snapshot (or nil before any visual lifecycle event occurs).
func (b *SafetyBroker) LastActionVisual() *ipc.ActionVisualFeedback {
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(b.nowFn())
	snap := cloneActionVisual(b.lastActionVisual)
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
		snap = cloneActionVisual(b.lastActionVisual)
		b.mu.Unlock()
	}
	return snap
}

func isAllowedPreHoverKind(kind string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(kind))
	switch norm {
	case "move", "click", "double_click", "right_click", "drag", "scroll", "hotkey", "type", "focus_window", "open_url", "open_app":
		return norm, true
	default:
		return "", false
	}
}

// SetActionPreHover records a strictly read-only visual anticipation hint
// (Phase: "pre_hover", BadgeText: "Aiming") for the active epoch.
// It NEVER moves the OS cursor, acquires a write lease, touches InputLedger, or executes any action,
// and it ONLY updates ActionVisualFeedback when the current visual phase is "", "idle", or "pre_hover".
func (b *SafetyBroker) SetActionPreHover(epoch uint64, req ipc.ActionPreHoverRequest) (bool, error) {
	if b.draining.Load() {
		return false, ErrBrokerDraining
	}
	if epoch == 0 || req.Epoch == 0 || epoch != req.Epoch {
		return false, ErrStaleEpoch
	}
	if epoch != b.epochs.Current() || !b.epochs.IsValid(epoch) {
		return false, ErrStaleEpoch
	}
	kind, ok := isAllowedPreHoverKind(req.ActionKind)
	if !ok {
		return false, fmt.Errorf("%w: unsupported pre_hover action_kind %q", ErrUnsupportedAction, req.ActionKind)
	}
	if !finiteFloat(req.TargetX) || !finiteFloat(req.TargetY) ||
		math.Abs(req.TargetX) > maxCoordAbs || math.Abs(req.TargetY) > maxCoordAbs {
		return false, fmt.Errorf("%w: pre_hover target coordinates must be finite and in bounds", ErrUnsupportedAction)
	}
	var rectCopy *domain.Rect
	if req.TargetRect != nil {
		r := *req.TargetRect
		if !r.Valid() || math.Abs(r.X) > maxCoordAbs || math.Abs(r.Y) > maxCoordAbs ||
			r.Width > maxCoordAbs || r.Height > maxCoordAbs {
			return false, fmt.Errorf("%w: pre_hover target_rect invalid or out of bounds", ErrUnsupportedAction)
		}
		rectCopy = &r
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining.Load() {
		return false, ErrBrokerDraining
	}
	if epoch != b.epochs.Current() || !b.epochs.IsValid(epoch) {
		return false, ErrStaleEpoch
	}
	if b.hasActiveActionLocked() || len(b.challenges) > 0 {
		return false, nil
	}
	if b.lastActionVisual != nil && b.lastActionVisual.Epoch >= epoch {
		switch b.lastActionVisual.Phase {
		case "", "idle", "pre_hover", "completed", "denied":
		case "pending_approval", "executing", "takeover":
			return false, nil
		default:
			return false, nil
		}
	}
	b.actionVisualSeq++
	b.lastActionVisual = &ipc.ActionVisualFeedback{
		Seq:             b.actionVisualSeq,
		Epoch:           epoch,
		Phase:           "pre_hover",
		ActionKind:      kind,
		DisplayID:       sanitizeBadgeString(req.DisplayID, 128),
		TargetX:         req.TargetX,
		TargetY:         req.TargetY,
		TargetRect:      rectCopy,
		BadgeText:       "Aiming",
		UpdatedAtUnixMs: b.nowFn().UTC().UnixMilli(),
	}
	return true, nil
}

func cloneActionVisual(src *ipc.ActionVisualFeedback) *ipc.ActionVisualFeedback {
	if src == nil {
		return nil
	}
	cp := *src
	if src.TargetRect != nil {
		r := *src.TargetRect
		cp.TargetRect = &r
	}
	return &cp
}

func mapVisualActionKind(kind domain.ActionKind) string {
	switch kind {
	case domain.ActionMove:
		return "move"
	case domain.ActionClick:
		return "click"
	case domain.ActionDoubleClick:
		return "double_click"
	case domain.ActionRightClick:
		return "right_click"
	case domain.ActionDrag:
		return "drag"
	case domain.ActionScroll:
		return "scroll"
	case domain.ActionHotkey, domain.ActionPress:
		return "hotkey"
	case domain.ActionText:
		return "type"
	case domain.ActionFocusWindow:
		return "focus_window"
	case domain.ActionOpenURL:
		return "open_url"
	case domain.ActionOpenApp:
		return "open_app"
	default:
		return ""
	}
}

func sanitizeBadgeString(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	clean := strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if unicode.IsControl(r) ||
			unicode.Is(unicode.Cf, r) ||
			unicode.Is(unicode.Zl, r) ||
			unicode.Is(unicode.Zp, r) ||
			domain.IsInvisibleTextRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	trimmed := strings.TrimSpace(b.String())
	if trimmed == "" {
		return ""
	}
	var out strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxRunes {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}

func isNonPointerVisualAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionText, domain.ActionHotkey, domain.ActionPress, domain.ActionFocusWindow, domain.ActionOpenURL, domain.ActionOpenApp:
		return true
	default:
		return false
	}
}

const maxHotkeyBadgeRunes = 16

func sanitizeActionVisualBadge(proposal domain.ActionProposal) string {
	switch proposal.Action.Kind {
	case domain.ActionMove:
		return "Hover"
	case domain.ActionClick:
		return "Click"
	case domain.ActionDoubleClick:
		return "Double"
	case domain.ActionRightClick:
		return "Right"
	case domain.ActionDrag:
		return "Drag"
	case domain.ActionScroll:
		return "Scroll"
	case domain.ActionText:
		// Zero-secret invariant: NEVER read proposal.Action.Text.
		return "Typing"
	case domain.ActionFocusWindow:
		return "Focus"
	case domain.ActionOpenURL:
		// Zero-secret invariant: NEVER echo URL query params or tokens in visual badges.
		return "Open URL"
	case domain.ActionOpenApp:
		return "Open App"
	case domain.ActionHotkey, domain.ActionPress:
		fallback := "Hotkey"
		if proposal.Action.Kind == domain.ActionPress {
			fallback = "Key"
		}
		canon := domain.CanonicalizeActionKeys(proposal.Action.Keys, "")
		if len(canon) == 0 {
			return fallback
		}
		valid := make([]string, 0, len(canon))
		for _, tok := range canon {
			if !domain.IsKnownActionKeyToken(tok) {
				return fallback
			}
			valid = append(valid, strings.ToLower(tok))
		}
		full := strings.Join(valid, "+")
		if utf8.RuneCountInString(full) <= maxHotkeyBadgeRunes {
			return full
		}
		// Truncate strictly on token boundary (never mid-word).
		const ellipsis = "+…"
		ellipsisRunes := utf8.RuneCountInString(ellipsis)
		var out strings.Builder
		used := 0
		for i, tok := range valid {
			tokRunes := utf8.RuneCountInString(tok)
			sep := 0
			if i > 0 {
				sep = 1
			}
			if used+sep+tokRunes+ellipsisRunes > maxHotkeyBadgeRunes {
				break
			}
			if i > 0 {
				out.WriteByte('+')
			}
			out.WriteString(tok)
			used += sep + tokRunes
		}
		if out.Len() == 0 {
			return fallback
		}
		out.WriteString(ellipsis)
		return out.String()
	default:
		return ""
	}
}

func (b *SafetyBroker) resolveVisualDisplayID(proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout) string {
	lookup := proposal
	if isNonPointerVisualAction(proposal.Action.Kind) &&
		proposal.Action.TargetPoint.X == 0 && proposal.Action.TargetPoint.Y == 0 &&
		targetWin != nil && targetWin.Bounds.Valid() {
		cx := targetWin.Bounds.X + targetWin.Bounds.Width/2
		cy := targetWin.Bounds.Y + targetWin.Bounds.Height/2
		if finiteFloat(cx) && finiteFloat(cy) {
			lookup.Action.TargetPoint = domain.Point{X: cx, Y: cy}
		}
	}
	return sanitizeBadgeString(
		normalizedClickDisplayID(lookup, domain.ObservationSnapshot{Layout: layout}, b.physicalCoords),
		128,
	)
}

func (b *SafetyBroker) recordActionVisualLocked(phase string, epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout, badge string) {
	actionKind := mapVisualActionKind(proposal.Action.Kind)
	if phase != "takeover" && phase != "idle" && phase != "yielding" && actionKind == "" {
		return
	}
	b.actionVisualSeq++
	av := &ipc.ActionVisualFeedback{
		Seq:             b.actionVisualSeq,
		Epoch:           epoch,
		Phase:           phase,
		ActionKind:      actionKind,
		BadgeText:       sanitizeBadgeString(badge, 24),
		UpdatedAtUnixMs: b.nowFn().UTC().UnixMilli(),
	}
	if phase != "takeover" && phase != "idle" && phase != "yielding" {
		av.DisplayID = b.resolveVisualDisplayID(proposal, targetWin, layout)
		switch proposal.Action.Kind {
		case domain.ActionDrag:
			if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.FromX = proposal.Action.TargetPoint.X
				av.FromY = proposal.Action.TargetPoint.Y
			}
			if finiteFloat(proposal.Action.EndPoint.X) && finiteFloat(proposal.Action.EndPoint.Y) {
				av.TargetX = proposal.Action.EndPoint.X
				av.TargetY = proposal.Action.EndPoint.Y
			}
		case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionScroll:
			if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.TargetX = proposal.Action.TargetPoint.X
				av.TargetY = proposal.Action.TargetPoint.Y
			}
		case domain.ActionText, domain.ActionHotkey, domain.ActionPress, domain.ActionFocusWindow, domain.ActionOpenURL, domain.ActionOpenApp:
			if proposal.Action.TargetPoint.X == 0 && proposal.Action.TargetPoint.Y == 0 {
				if targetWin != nil && targetWin.Bounds.Valid() {
					cx := targetWin.Bounds.X + targetWin.Bounds.Width/2
					cy := targetWin.Bounds.Y + targetWin.Bounds.Height/2
					if finiteFloat(cx) && finiteFloat(cy) {
						av.TargetX = cx
						av.TargetY = cy
					}
				}
			} else if finiteFloat(proposal.Action.TargetPoint.X) && finiteFloat(proposal.Action.TargetPoint.Y) {
				av.TargetX = proposal.Action.TargetPoint.X
				av.TargetY = proposal.Action.TargetPoint.Y
			}
		}
		if targetWin != nil && targetWin.Bounds.Valid() {
			r := targetWin.Bounds
			av.TargetRect = &r
		}
	}
	b.lastActionVisual = av
}

func (b *SafetyBroker) recordActionVisualDeniedLocked(epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout) {
	b.recordActionVisualDeniedWithBadgeLocked(epoch, proposal, targetWin, layout, "Not approved")
}

const (
	postApprovalVerifyFailedBadge = "Target changed"
	postApprovalPatchMaxAttempts  = 5
	postApprovalMaxVerifyBudget   = 1800 * time.Millisecond
)

func (b *SafetyBroker) recordActionVisualDeniedWithBadgeLocked(epoch uint64, proposal domain.ActionProposal, targetWin *domain.WindowIdentity, layout domain.CompositionLayout, badge string) {
	if !b.epochs.IsValid(epoch) {
		return
	}
	if b.lastActionVisual != nil && (b.lastActionVisual.Epoch > epoch || b.lastActionVisual.Phase == "takeover") {
		return
	}
	if strings.TrimSpace(badge) == "" {
		badge = "Not approved"
	}
	b.recordActionVisualLocked("denied", epoch, proposal, targetWin, layout, badge)
}

// BeginHumanYield cooperatively pauses active input in coexist mode without blocking on dispatchMu,
// revoking the execution epoch, or clearing pending approval challenges.
func (b *SafetyBroker) BeginHumanYield(detail string) time.Duration {
	_ = detail
	curEp := b.epochs.Current()
	b.yieldEpoch.Store(curEp)
	b.yieldDispatchSeq.Store(b.dispatchSeq.Load())

	b.cancelMu.Lock()
	b.quiet.RecordYield(DefaultHumanYieldQuietPeriod)
	cancel := b.inflightCancel
	b.inflightCancel = nil
	b.inflightActionID = ""
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()

	if cancel != nil {
		cancel()
	}

	b.mu.Lock()
	if b.lastActionVisual == nil || b.lastActionVisual.Phase != "takeover" || b.lastActionVisual.Epoch < curEp {
		b.recordActionVisualLocked("yielding", curEp, domain.ActionProposal{}, nil, domain.CompositionLayout{}, "Yielding")
	}
	b.mu.Unlock()
	return DefaultHumanYieldQuietPeriod
}

// ReleaseYieldedInputs acquires dispatchMu and releases app-owned InputLedger holds after a yield.
// Skips promptly when stopping, draining, or when epoch/dispatch generation has moved past the yield.
func (b *SafetyBroker) ReleaseYieldedInputs() {
	if b.stopping.Load() || b.draining.Load() {
		return
	}
	b.dispatchMu.Lock()
	if b.stopping.Load() || b.draining.Load() ||
		b.epochs.Current() != b.yieldEpoch.Load() ||
		b.dispatchSeq.Load() != b.yieldDispatchSeq.Load() {
		b.dispatchMu.Unlock()
		return
	}
	cleanupErr := b.ledger.ReleaseOwned(b.epochs.Current(), b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	b.dispatchMu.Unlock()
}

// HandleHumanYield cooperatively pauses active input in coexist mode without revoking the
// execution epoch or clearing pending approval challenges.
func (b *SafetyBroker) HandleHumanYield(detail string) time.Duration {
	d := b.BeginHumanYield(detail)
	b.ReleaseYieldedInputs()
	return d
}

// HandleTakeover executes the measurable four-stage stop sequence (T0 -> T1 -> T2 -> T3):
//   - T0 -> T1: lock-free atomic stopping flag + epoch revocation + in-flight context cancel;
//   - T2: exclusive dispatchMu acquired (guaranteed no OS input can be submitted afterwards);
//   - T3: InputLedger releases ONLY app-owned inputs while holding dispatchMu.
func (b *SafetyBroker) HandleTakeover(reason domain.RevocationReason, detail string) StopTiming {
	t0 := b.nowFn()
	b.stopping.Store(true)
	ev := b.epochs.Revoke(reason, detail)
	canceledInflight := b.cancelInflight()
	t1 := b.nowFn()

	// Record human quiet period when physical takeover or Esc interrupt occurs.
	if reason == domain.RevokeHumanTakeover || reason == domain.RevokeEscPause || reason == domain.RevokeEscTerminate {
		b.quiet.RecordPointer()
		b.quiet.RecordKeyboard()
	}

	// Invalidate pending challenges, repeat-click history, session app approvals, and task user
	// intent on Esc pause/terminate or shutdown; clear window lock only on terminate/shutdown.
	b.mu.Lock()
	b.recentClicks = nil
	if reason == domain.RevokeEscPause || reason == domain.RevokeEscTerminate || reason == domain.RevokeAppShutdownUpdate {
		b.sessionAllowedApps = nil
		b.taskUserIntent = UserIntentFlags{}
	}
	if reason == domain.RevokeEscTerminate || reason == domain.RevokeAppShutdownUpdate {
		b.windowLock = LockedWindowScope{}
	}
	hadActiveWork := canceledInflight || len(b.challenges) > 0 || b.hasActiveActionLocked() ||
		(b.lastActionVisual != nil && (b.lastActionVisual.Phase == "executing" || b.lastActionVisual.Phase == "pending_approval"))
	if hadActiveWork {
		b.recordActionVisualLocked("takeover", ev.NewEpoch, domain.ActionProposal{}, nil, domain.CompositionLayout{}, "You took over")
	}
	clearedChallenges := len(b.challenges) > 0
	emptySeq := b.challengeSeq
	for id, ch := range b.challenges {
		b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, "broker takeover revoked")
		delete(b.challenges, id)
	}
	var autoRelCand autoLeaseReleaseCandidate
	if clearedChallenges {
		autoRelCand = b.autoLeaseReleaseCandidateLocked(b.writeOwnerID, b.writeOwnerInstGen, b.leaseGen)
	}
	b.mu.Unlock()
	if b.journal != nil {
		if reason == domain.RevokeMCPControlChange && !canceledInflight && !clearedChallenges {
			b.journal.AdvanceEpochOnCleanLeaseRelease(ev.OldEpoch, ev.NewEpoch)
		} else {
			b.journal.ClearOnEpochChange(ev.NewEpoch)
		}
	}
	if clearedChallenges {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}

	// Acquire serial OS execution lock so cleanup NEVER interleaves with any OS dispatch.
	b.dispatchMu.Lock()
	t2 := b.nowFn()
	cleanupErr := b.ledger.ReleaseOwned(ev.NewEpoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
	if cleanupErr != nil {
		b.markLedgerDegraded()
	} else {
		b.clearLedgerDegradedIfClean()
	}
	t3 := b.nowFn()
	b.stopping.Store(false)
	b.dispatchMu.Unlock()

	if autoRelCand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(autoRelCand.principalID, autoRelCand.instGen, autoRelCand.leaseGen)
	}

	d1 := t1.Sub(t0)
	d2 := t2.Sub(t0)
	d3 := t3.Sub(t0)

	tc := telemetry.TraceContext{
		SessionID: b.sessionID,
		Epoch:     ev.NewEpoch,
	}
	b.telemetry.RecordStage(tc, "t0_to_t1_ms", d1)
	b.telemetry.RecordStage(tc, "t0_to_t2_ms", d2)
	b.telemetry.RecordStage(tc, "t0_to_t3_ms", d3)

	return StopTiming{
		T0Observed: t0.UTC(),
		T1Revoked:  t1.UTC(),
		T2Stopped:  t2.UTC(),
		T3Cleaned:  t3.UTC(),
		T0ToT1:     d1,
		T0ToT2:     d2,
		T0ToT3:     d3,
		OldEpoch:   ev.OldEpoch,
		NewEpoch:   ev.NewEpoch,
		CleanupErr: cleanupErr,
	}
}

// ProposeVerified is the authoritative IPC ingress entry point. It overwrites caller identity fields
// with the OS/HMAC-verified principal and verifies lease instance generation before proposing.
func (b *SafetyBroker) ProposeVerified(ctx context.Context, caller ipc.VerifiedPrincipal, proposal domain.ActionProposal) (domain.ActionResult, error) {
	if caller.PrincipalID == "" || !validWriterRole(caller.Role) || caller.InstanceGen == 0 {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	proposal.PrincipalID = caller.PrincipalID
	proposal.PrincipalRole = caller.Role
	return b.proposeInternal(ctx, proposal, caller.InstanceGen, true)
}

// Propose validates lease ownership, epoch validity, monitor health, quiet period,
// target state, and fail-closed risk policy. High-risk actions pause and deliver an
// immutable ApprovalPrompt solely to ApprovalSink (never leaking ChallengeNonce to callers).
func (b *SafetyBroker) Propose(ctx context.Context, proposal domain.ActionProposal) (domain.ActionResult, error) {
	return b.proposeInternal(ctx, proposal, 0, false)
}

func (b *SafetyBroker) proposeInternal(ctx context.Context, rawProposal domain.ActionProposal, callerInstGen uint64, checkInstGen bool) (domain.ActionResult, error) {
	// Deep-clone on entry so caller mutations can NEVER alter validated/pending actions.
	proposal := cloneProposal(rawProposal)

	// Guard raw key payload bounds BEFORE canonicalizing "+"-joined combos at the trusted broker boundary (Codex P1-9).
	if len(proposal.Action.Keys) > maxActionKeys {
		err := fmt.Errorf("%w: too many keys (%d)", ErrUnsupportedAction, len(proposal.Action.Keys))
		return b.rejected(proposal, err.Error()), err
	}
	for _, rawKey := range proposal.Action.Keys {
		if len(rawKey) > maxInputTokenLen {
			err := fmt.Errorf("%w: oversized key token", ErrUnsupportedAction)
			return b.rejected(proposal, err.Error()), err
		}
	}
	// Capture desktop launcher allowlist verdict BEFORE CanonicalizeActionKeysStrict aliases
	// "super"/"meta" to "cmd" or deduplicates repeated modifiers like ["cmd","command","space"].
	rawDesktopAllowed := isDesktopAllowedAction(proposal.Action)
	if len(proposal.Action.Keys) > 0 {
		canonKeys, err := domain.CanonicalizeActionKeysStrict(proposal.Action.Keys, "")
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Keys = canonKeys
	}

	if proposal.Action.Kind != domain.ActionOpenURL && strings.TrimSpace(proposal.Action.App) != "" {
		err := fmt.Errorf("%w: app field is only valid for open_url", ErrUnsupportedAction)
		return b.rejected(proposal, err.Error()), err
	}
	if proposal.Action.DisableBrowserInheritance &&
		(proposal.Action.Kind != domain.ActionOpenURL || strings.TrimSpace(proposal.Action.App) != "") {
		err := fmt.Errorf("%w: disable_browser_inheritance is only valid for open_url with empty app", ErrUnsupportedAction)
		return b.rejected(proposal, err.Error()), err
	}
	if proposal.Action.Kind == domain.ActionOpenURL {
		cleanURL, err := domain.ValidateOpenURLTarget(proposal.Action.Text)
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Text = cleanURL
		if strings.TrimSpace(proposal.Action.App) != "" {
			cleanBrowser, err := domain.ValidateOpenURLBrowserTarget(proposal.Action.App, runtime.GOOS)
			if err != nil {
				wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
				return b.rejected(proposal, wrap.Error()), wrap
			}
			proposal.Action.App = cleanBrowser
		}
	} else if proposal.Action.Kind == domain.ActionOpenApp {
		cleanApp, _, err := domain.ValidateOpenAppTarget(proposal.Action.Text)
		if err != nil {
			wrap := fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
			return b.rejected(proposal, wrap.Error()), wrap
		}
		proposal.Action.Text = cleanApp
	}

	if err := validateActionSyntax(proposal.Action); err != nil {
		return b.rejected(proposal, err.Error()), err
	}
	serverRisk, serverIrrev, err := minimumRisk(proposal.Action)
	if err != nil {
		return b.rejected(proposal, err.Error()), err
	}
	baseRisk := serverRisk
	if proposal.Action.BaseRisk > baseRisk {
		baseRisk = proposal.Action.BaseRisk
	}
	if baseRisk > domain.RiskL3HighRisk {
		baseRisk = domain.RiskL3HighRisk
	}
	irreversible := serverIrrev || proposal.Action.Irreversible

	// Fast pre-flight checks before reserving ActionID or calling external Verifier/Decider.
	if err := b.checkGlobalGates(proposal); err != nil {
		return b.rejectedWithError(proposal, err.Error(), err), err
	}
	// Enforce single-window lock action restrictions across ALL safety modes (incl. full_auto & relaxed_safe).
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return b.rejectedWithError(proposal, err.Error(), err), err
	}
	// Pre-flight unified cross-agent App & Domain Access Policy check for open_app / open_url
	// across ALL safety modes (incl. relaxed_safe & full_auto) and ALL writer roles (RoleMCP & RoleRuntime).
	if proposal.Action.Kind == domain.ActionOpenApp || proposal.Action.Kind == domain.ActionOpenURL {
		if preVerdict := b.evaluateAccessPolicyForAction(proposal.Action, nil); preVerdict.Denied {
			return b.rejected(proposal, ErrAccessDeniedByPolicy.Error()), ErrAccessDeniedByPolicy
		}
	}
	if proposal.SessionID != b.sessionID {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	if proposal.PrincipalID == "" || !validWriterRole(proposal.PrincipalRole) {
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	if strings.TrimSpace(proposal.ActionID) == "" {
		return b.rejected(proposal, ErrMissingActionID.Error()), ErrMissingActionID
	}

	// Atomically verify lease ownership, policy revision, and reserve ActionID under state lock.
	b.mu.Lock()
	if cand := b.pruneExpiredChallengesLocked(b.nowFn()); cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}

	if b.writeOwnerID == "" ||
		b.writeOwnerDisconnecting ||
		proposal.PrincipalID != b.writeOwnerID ||
		proposal.PrincipalRole != b.writeOwnerRole ||
		(checkInstGen && b.writeOwnerInstGen != callerInstGen) ||
		(!checkInstGen && b.writeOwnerInstGen != 0) {
		b.mu.Unlock()
		return b.rejectedWithError(proposal, ErrNoWriteLease.Error(), ErrNoWriteLease), ErrNoWriteLease
	}
	policyRev := b.policyRevision.Load()
	if proposal.PolicyRevision != 0 && proposal.PolicyRevision != policyRev {
		b.mu.Unlock()
		return b.rejectedWithError(proposal, ErrInvalidApproval.Error(), ErrInvalidApproval), ErrInvalidApproval
	}
	if _, exists := b.actions[proposal.ActionID]; exists {
		b.mu.Unlock()
		return b.rejected(proposal, ErrDuplicateActionID.Error()), ErrDuplicateActionID
	}
	if b.retryGuard != nil {
		if err := b.retryGuard.CheckRetryAllowed(proposal.ActionID); err != nil {
			b.mu.Unlock()
			return b.rejected(proposal, err.Error()), err
		}
	}
	if !b.ensureActionCapacityLocked() {
		b.mu.Unlock()
		return b.rejected(proposal, ErrActionCapacity.Error()), ErrActionCapacity
	}
	leaseGen := b.leaseGen
	var recInstGen uint64
	if checkInstGen {
		recInstGen = callerInstGen
	}
	b.actions[proposal.ActionID] = actionRecord{
		state:                actionPending,
		outcome:              domain.OutcomeNotStarted,
		epoch:                proposal.Epoch,
		irreversible:         irreversible,
		principalID:          proposal.PrincipalID,
		principalInstanceGen: recInstGen,
		leaseGen:             leaseGen,
		recordedAt:           b.nowFn(),
	}
	b.mu.Unlock()

	failReserved := func(reason string, retErr error) (domain.ActionResult, error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, reason, code, retryMs)
		b.mu.Unlock()
		return b.rejectedWithCode(proposal, reason, code, retryMs), retErr
	}

	// Authoritative ObserveFirstGuard pre-check for RoleMCP (fast-fail before screen capture).
	requireObserveToken := proposal.PrincipalRole == domain.RoleMCP && proposal.Action.Kind != domain.ActionRelease
	if requireObserveToken {
		if err := b.observeTokens.Peek(proposal.ObservationID, proposal.PrincipalID, proposal.PrincipalRole, proposal.SessionID, proposal.Epoch); err != nil {
			return failReserved(err.Error(), err)
		}
	}

	// Perform live observation & risk evaluation WITHOUT holding b.mu or b.dispatchMu.
	obs, err := b.verifyTargetWithOpts(ctx, proposal, nil, false, false, &rawDesktopAllowed)
	if err != nil {
		return failReserved(err.Error(), err)
	}
	if requireObserveToken {
		if err := b.observeTokens.ConsumeWithWindow(proposal.ObservationID, proposal.PrincipalID, proposal.PrincipalRole, proposal.SessionID, proposal.Epoch, obs.DisplayRevision, obs.TargetRevision, obs.ActiveWindow, proposal.Action.Kind); err != nil {
			return failReserved(err.Error(), err)
		}
	}
	// Stamp broker-authoritative verified target PID BEFORE mintChallenge so the approval digest
	// and OS executor share the exact verified process identity (v0.5.1 Batch 1.2 & Batch 3.2).
	targetWin := resolvedTargetWindow(proposal, obs)
	proposal.Action.TargetPID = targetWin.PID

	// Zero-TOCTOU foreground browser inheritance (1 A): when open_url omits App, inheritance is
	// not explicitly disabled, and single-window lock is inactive, inherit the broker-verified
	// foreground browser BEFORE floor classification and approval digest minting so both the
	// approval UI and executor bind the exact same browser.
	inheritedForegroundBrowser := false
	if proposal.Action.Kind == domain.ActionOpenURL &&
		strings.TrimSpace(proposal.Action.App) == "" &&
		!proposal.Action.DisableBrowserInheritance {
		if !b.WindowLock().Enabled {
			if fgBrowser, ok := domain.CanonicalBrowserForWindow(targetWin, runtime.GOOS); ok {
				proposal.Action.App = fgBrowser
				inheritedForegroundBrowser = true
			}
		}
	}

	// Semantic anti-replay: reject blind full-string retries after an interrupted ActionText until a
	// newer TargetRevision or fresh post-interruption observation arrives.
	if proposal.Action.Kind == domain.ActionText && b.retryGuard != nil {
		if err := b.retryGuard.CheckTextRetryAllowed(targetWin.WindowID, proposal.Action.Text, proposal.Epoch, obs.TargetRevision, obs.ObservationID, obs.CapturedAt); err != nil {
			return failReserved(err.Error(), err)
		}
	}

	// Resolve explicit coordinate-less ActionScroll ONCE into a concrete verified TargetPoint
	// before approval summary, approval digest, patch verification, and OS execution (Codex P0-2).
	if proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
		if b.waylandDesktopPseudoAllowed() && isWaylandDesktopPseudoWindow(targetWin) {
			pt, ok := resolveWaylandDesktopScrollCenter(targetWin.Bounds, proposal.Action.DisplayID, obs.Layout.Tiles, b.physicalCoords)
			if !ok {
				return failReserved("coordinate-less scroll requires valid Wayland desktop display bounds", ErrTargetVerification)
			}
			proposal.Action.TargetPoint = pt
			proposal.Action.CoordinateLess = false
		} else {
			if !targetWin.Bounds.Valid() {
				return failReserved("coordinate-less scroll requires valid active window bounds", ErrTargetVerification)
			}
			proposal.Action.TargetPoint = domain.Point{
				X: targetWin.Bounds.X + targetWin.Bounds.Width/2,
				Y: targetWin.Bounds.Y + targetWin.Bounds.Height/2,
			}
			proposal.Action.CoordinateLess = false
		}
	}

	riskEval := decision.EvaluateRiskFailClosed(
		ctx,
		b.decider,
		&obs,
		baseRisk,
		decision.Question{
			Name:         "risk",
			Kind:         decision.KindPredicate,
			Instructions: "Does this desktop action involve sensitive credentials, payment, deletion, or unexpected UI state?",
		},
		0.70,
		0.60,
	)

	// Conservative policy: irreversible L3 actions are handed back to the human user directly.
	if b.conservativeMode.Load() && irreversible && riskEval.EffectiveRisk >= domain.RiskL3HighRisk {
		return failReserved(ErrHumanManualRequired.Error(), ErrHumanManualRequired)
	}

	// Capture owned deep-copied baseline RGBA patch at proposal time for pointer actions (Pi Shard 1 P1-1 & P2-1).
	// Uses explicit PatchSampler when provided, or decodes obs.EncodedJPEG from the single authoritative
	// verifier observation so production dive-broker runs true single-capture identity + patch drift verification!
	var beforeFrame *image.RGBA
	if isPointerPatchAction(proposal.Action.Kind) {
		if b.patchSampler != nil {
			frame, pErr := b.patchSampler(ctx, proposal)
			if pErr != nil || frame == nil {
				if pErr == nil {
					pErr = fmt.Errorf("%w: baseline patch frame unavailable", ErrTargetVerification)
				}
				return failReserved(pErr.Error(), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			beforeFrame = cloneRGBA(frame)
		} else if len(obs.EncodedJPEG) > 0 {
			beforeFrame = decodePatchJPEG(obs.EncodedJPEG)
		}
	}

	// Authoritative unified cross-agent App & Domain Access Policy check across ALL safety modes
	// (Deny ALWAYS wins over Allow, AllowSession, RelaxedSafe, and FullAuto; Allow NEVER bypasses L3 floors).
	accessVerdict := b.evaluateAccessPolicyForAction(proposal.Action, &targetWin)
	if accessVerdict.Denied {
		return failReserved(ErrAccessDeniedByPolicy.Error(), ErrAccessDeniedByPolicy)
	}

	// Phase 3 (v0.3.2): Deterministic 8-language/foreground/web-taint hard-floor enforcement (non-bypassable).
	if b.webTaint != nil {
		b.webTaint.ObserveWindow(obs.ActiveWindow)
	}
	tier := ApprovalTierStandard
	if b.approvalPolicy != nil {
		tier = b.approvalPolicy.Tier()
	}
	webTainted := b.webTaint != nil && b.webTaint.IsTainted()
	var verifiedTarget VerifiedTarget
	if tier != ApprovalTierFullAuto {
		verifiedTarget = b.inspectVerifiedTarget(ctx, proposal.Action, targetWin)
	}
	var userIntent UserIntentFlags
	if proposal.PrincipalRole != domain.RoleMCP {
		b.mu.Lock()
		userIntent = b.taskUserIntent
		b.mu.Unlock()
	}
	floorVerdict := EvaluateActionFloorWithIntent(proposal.Action, targetWin, webTainted, tier, userIntent)
	labelPayOrSensitive := false
	if tier != ApprovalTierFullAuto {
		if proposal.Action.Kind == domain.ActionText && verifiedTarget.TargetControlSensitive {
			floorVerdict = ActionFloorVerdict{
				HardFloor:       true,
				NeedsHand:       true,
				FloorCategory:   "password_field",
				EffectiveRisk:   domain.RiskL3HighRisk,
				RequireApproval: true,
				Reason:          "typing into password or sensitive input field requires physical approval",
			}
		} else if (proposal.Action.Kind == domain.ActionClick ||
			proposal.Action.Kind == domain.ActionDoubleClick ||
			proposal.Action.Kind == domain.ActionRightClick ||
			isKeyboardActivationAction(proposal.Action)) && verifiedTarget.UnderCursorLabel != "" {
			labelVerdict := ClassifyTargetLabelFloor(proposal.Action, verifiedTarget.UnderCursorLabel, targetWin, tier, webTainted)
			if labelVerdict.HardFloor {
				isLabelPayOrSens := labelVerdict.FloorCategory == "pay" ||
					labelVerdict.FloorCategory == "payment" ||
					labelVerdict.FloorCategory == "password_field" ||
					labelVerdict.FloorCategory == "credential" ||
					labelVerdict.FloorCategory == "admin"
				if isLabelPayOrSens {
					labelPayOrSensitive = true
				}
				if !floorVerdict.HardFloor || isLabelPayOrSens || labelVerdict.EffectiveRisk > floorVerdict.EffectiveRisk {
					floorVerdict = labelVerdict
				}
			}
		}
	}
	isSessionAllowedCategory := false
	switch floorVerdict.FloorCategory {
	case "", "unnamed_click", "chat_send", "send", "delete", "app_switcher":
		isSessionAllowedCategory = true
	}
	if floorVerdict.RequireApproval &&
		!webTainted &&
		!irreversible &&
		baseRisk < domain.RiskL3HighRisk &&
		!privacy.DefaultPolicy().ClassifyWindow(obs.ActiveWindow).Matched &&
		!privacy.DefaultPolicy().ClassifyWindow(targetWin).Matched &&
		!verifiedTarget.TargetControlSensitive &&
		!labelPayOrSensitive &&
		!actionHasPayOrCurrency(proposal.Action, tier) &&
		isSessionAllowedCategory &&
		b.isSessionAllowedApp(targetWin.AppID) {
		floorVerdict.HardFloor = false
		floorVerdict.RequireApproval = false
		floorVerdict.NeedsHand = false
		if floorVerdict.EffectiveRisk >= domain.RiskL3HighRisk && baseRisk < domain.RiskL3HighRisk {
			floorVerdict.EffectiveRisk = domain.RiskL2Interactive
		}
		floorVerdict.Reason = "session_allowed_app"
	}
	if floorVerdict.EffectiveRisk > riskEval.EffectiveRisk {
		riskEval.EffectiveRisk = floorVerdict.EffectiveRisk
		riskEval.Reason = floorVerdict.Reason
	}

	skipConservativeL2 := accessVerdict.Allowed && !accessVerdict.UnverifiedBrowserOrigin && !floorVerdict.HardFloor && tier != ApprovalTierStrict
	if skipConservativeL2 && (!webTainted || proposal.Action.Kind == domain.ActionOpenURL) {
		floorVerdict.RequireApproval = false
	}
	if accessVerdict.UnverifiedBrowserOrigin && !floorVerdict.HardFloor {
		riskEval.Reason = "browser origin unverified while domain deny rules are active"
	}
	deciderEscalatedL3 := riskEval.EffectiveRisk >= domain.RiskL3HighRisk && riskEval.EffectiveRisk > baseRisk
	sessionAllowedBypass := floorVerdict.Reason == "session_allowed_app" &&
		!deciderEscalatedL3 &&
		baseRisk < domain.RiskL3HighRisk
	// For high-risk shell ActionOpenApp, minimumRisk itself lifts serverRisk to L3 solely for the
	// shell prompt floor; compare against the non-shell broker-authoritative baseRisk so explicit
	// AllowTerminal intent can still relax open_app("Terminal") without permitting client L3 hints.
	nonShellBaseRisk := baseRisk
	if proposal.Action.Kind == domain.ActionOpenApp && floorVerdict.Reason == "relaxed_safe_explicit_user_intent_terminal" && !irreversible {
		if _, highRiskShell, appErr := domain.ValidateOpenAppTarget(proposal.Action.Text); appErr == nil && highRiskShell {
			nonShellBaseRisk = domain.RiskL1LowImpact
			if proposal.Action.BaseRisk > nonShellBaseRisk {
				nonShellBaseRisk = proposal.Action.BaseRisk
			}
		}
	}
	openAppIntentBypass := floorVerdict.Reason == "relaxed_safe_explicit_user_intent_terminal" &&
		proposal.Action.Kind == domain.ActionOpenApp &&
		!irreversible &&
		nonShellBaseRisk < domain.RiskL3HighRisk &&
		riskEval.EffectiveRisk == baseRisk
	needsApproval := accessVerdict.UnverifiedBrowserOrigin || floorVerdict.HardFloor || floorVerdict.RequireApproval ||
		(tier != ApprovalTierFullAuto && !sessionAllowedBypass && !openAppIntentBypass && (riskEval.EffectiveRisk >= domain.RiskL3HighRisk ||
			(b.conservativeMode.Load() && !skipConservativeL2 && riskEval.EffectiveRisk >= domain.RiskL2Interactive)))

	if needsApproval {
		if b.approvalSink == nil {
			return failReserved(ErrApprovalSinkMissing.Error(), ErrApprovalSinkMissing)
		}
		if err := b.checkGlobalGates(proposal); err != nil {
			return failReserved(err.Error(), err)
		}

		target := approvalTarget{
			Window:                     targetWin,
			DisplayRevision:            obs.DisplayRevision,
			TargetRevision:             obs.TargetRevision,
			RegionDigest:               obs.TargetRegionDigest,
			BeforeFrame:                beforeFrame,
			Layout:                     cloneLayout(obs.Layout),
			DesktopActionAllowed:       &rawDesktopAllowed,
			InheritedForegroundBrowser: inheritedForegroundBrowser,
			TargetControlSensitive:     verifiedTarget.TargetControlSensitive,
		}
		prompt, err := b.mintChallenge(proposal, target, obs.Layout, policyRev, leaseGen, riskEval.EffectiveRisk, floorVerdict.NeedsHand, irreversible)
		if err != nil {
			return failReserved(err.Error(), err)
		}
		// Deliver full challenge (including ChallengeNonce) ONLY to the isolated approval sink.
		b.approvalSink(prompt)

		// Proposer receives ChallengeID only — NEVER ChallengeNonce or mutable challenge pointers.
		return domain.ActionResult{
			ActionID:         proposal.ActionID,
			Epoch:            proposal.Epoch,
			Outcome:          domain.OutcomeNotStarted,
			ApprovalRequired: true,
			ChallengeID:      prompt.ChallengeID,
			Reason:           riskEval.Reason,
		}, nil
	}

	directTarget := approvalTarget{
		Window:                     targetWin,
		DisplayRevision:            obs.DisplayRevision,
		TargetRevision:             obs.TargetRevision,
		RegionDigest:               obs.TargetRegionDigest,
		BeforeFrame:                beforeFrame,
		Layout:                     cloneLayout(obs.Layout),
		DesktopActionAllowed:       &rawDesktopAllowed,
		InheritedForegroundBrowser: inheritedForegroundBrowser,
		TargetControlSensitive:     verifiedTarget.TargetControlSensitive,
	}
	res, err := b.dispatch(ctx, proposal, &directTarget, policyRev, leaseGen, irreversible, false, false, time.Time{})
	var esc *repeatClickEscalationError
	if errors.As(err, &esc) {
		return b.escalateRepeatClickChallenge(ctx, proposal, esc.obs, beforeFrame, policyRev, leaseGen, irreversible, failReserved)
	}
	return res, err
}

func (b *SafetyBroker) escalateRepeatClickChallenge(
	ctx context.Context,
	proposal domain.ActionProposal,
	escObs domain.ObservationSnapshot,
	beforeFrame *image.RGBA,
	policyRev, leaseGen uint64,
	irreversible bool,
	failReserved func(string, error) (domain.ActionResult, error),
) (domain.ActionResult, error) {
	if b.approvalSink == nil {
		return failReserved(ErrApprovalSinkMissing.Error(), ErrApprovalSinkMissing)
	}
	if err := b.checkGlobalGates(proposal); err != nil {
		return failReserved(err.Error(), err)
	}
	escWin := resolvedTargetWindow(proposal, escObs)
	escFrame := beforeFrame
	if isPointerPatchAction(proposal.Action.Kind) {
		if b.patchSampler != nil {
			frame, pErr := b.patchSampler(ctx, proposal)
			if pErr != nil || frame == nil {
				if pErr == nil {
					pErr = fmt.Errorf("%w: escalation baseline patch frame unavailable", ErrTargetVerification)
				}
				return failReserved(pErr.Error(), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			escFrame = cloneRGBA(frame)
		} else if len(escObs.EncodedJPEG) > 0 {
			escFrame = decodePatchJPEG(escObs.EncodedJPEG)
		}
	}
	escTarget := approvalTarget{
		Window:          escWin,
		DisplayRevision: escObs.DisplayRevision,
		TargetRevision:  escObs.TargetRevision,
		RegionDigest:    escObs.TargetRegionDigest,
		BeforeFrame:     escFrame,
		Layout:          cloneLayout(escObs.Layout),
	}
	prompt, err := b.mintChallenge(proposal, escTarget, escObs.Layout, policyRev, leaseGen, domain.RiskL3HighRisk, true, irreversible)
	if err != nil {
		return failReserved(err.Error(), err)
	}
	b.approvalSink(prompt)
	return domain.ActionResult{
		ActionID:         proposal.ActionID,
		Epoch:            proposal.Epoch,
		Outcome:          domain.OutcomeNotStarted,
		ApprovalRequired: true,
		ChallengeID:      prompt.ChallengeID,
		Reason:           repeatClickEscalateReason,
	}, nil
}

// SubmitApproval processes an approval response strictly from an IPC-verified RoleApproval process,
// re-verifies full action digest, deadline, quiet period, policy revision, lease, and live target
// instance identity after approval, and consumes the challenge at most once.
//
// Note on quiet period vs approval window clicks: the OS takeover watcher MUST exclude pointer/click
// events targeting the approval window itself so clicking "Approve Action" does not trip QuietPeriod.
// Any physical user input on target desktop windows during review WILL trip QuietPeriod and reject.
func (b *SafetyBroker) SubmitApproval(ctx context.Context, approver ipc.VerifiedPrincipal, sub ApprovalSubmission) (domain.ActionResult, error) {
	if approver.PrincipalID == "" || approver.Role != domain.RoleApproval {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrApprovalRoleRequired.Error()}, ErrApprovalRoleRequired
	}
	if b.draining.Load() {
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrBrokerDraining.Error()}, ErrBrokerDraining
	}

	reqMode := strings.ToLower(strings.TrimSpace(sub.SetSafetyMode))
	isRejectOnly := !sub.Approved && reqMode == ""
	isReadOnly := reqMode == "read_only"

	b.mu.Lock()
	now := b.nowFn()
	ch, ok := b.challenges[sub.ChallengeID]
	if !ok || ch.consumed || len(sub.ChallengeNonce) != len(ch.challengeNonce) ||
		subtle.ConstantTimeCompare([]byte(sub.ChallengeNonce), []byte(ch.challengeNonce)) != 1 {
		b.mu.Unlock()
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrInvalidApproval.Error(), ErrorCode: domain.ErrCodeApprovalExpired}, ErrInvalidApproval
	}
	if !isRejectOnly && !isReadOnly && (b.stopping.Load() || !b.monitorHealthy.Load()) {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) {
			ch.consumed = true
			delete(b.challenges, sub.ChallengeID)
			emptyNow := len(b.challenges) == 0
			emptySeq := b.challengeSeq
			rec, hasRec := b.actions[ch.actionID]
			if hasRec && rec.state == actionPending && rec.challengeID == ch.challengeID {
				b.finishPendingActionWithCodeLocked(ch.actionID, domain.OutcomeRejected, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0)
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			}
			cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
			b.mu.Unlock()
			if emptyNow {
				b.notifyChallengesEmptyIfStillEmpty(emptySeq)
			}
			if cand.needed {
				b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
			}
			return b.rejectedWithCode(ch.proposal, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0), ErrInvalidApproval
		}
		b.mu.Unlock()
		return domain.ActionResult{Outcome: domain.OutcomeRejected, Reason: ErrMonitorUnhealthy.Error()}, ErrMonitorUnhealthy
	}
	// Consume single-use challenge immediately regardless of outcome to prevent replay.
	ch.consumed = true
	delete(b.challenges, sub.ChallengeID)
	emptyNow := len(b.challenges) == 0
	emptySeq := b.challengeSeq

	rec, hasRec := b.actions[ch.actionID]
	if !hasRec || rec.state != actionPending || rec.challengeID != ch.challengeID {
		cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
		b.mu.Unlock()
		if emptyNow {
			b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		}
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejectedWithCode(ch.proposal, ErrInvalidApproval.Error(), domain.ErrCodeApprovalExpired, 0), ErrInvalidApproval
	}
	b.mu.Unlock()
	if emptyNow {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
	}

	failApprovedWithCode := func(reason, code string, retryMs int64, retErr error) (domain.ActionResult, error) {
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(ch.actionID, domain.OutcomeRejected, reason, code, retryMs)
		b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
		cand := b.autoLeaseReleaseCandidateLocked(ch.principalID, ch.principalInstGen, ch.leaseGen)
		b.mu.Unlock()
		if cand.needed {
			b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		}
		return b.rejectedWithCode(ch.proposal, reason, code, retryMs), retErr
	}
	failApproved := func(reason string, retErr error) (domain.ActionResult, error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		return failApprovedWithCode(reason, code, retryMs, retErr)
	}

	// Recompute and verify full binding digest over immutable stored proposal and target.
	recomputedDigest, err := computeApprovalDigest(ch.sessionID, ch.epoch, ch.principalID, ch.principalRole, ch.actionID, ch.proposal.ObservationID, ch.policyRevision, ch.target, ch.proposal.Action)
	if err != nil || subtle.ConstantTimeCompare([]byte(recomputedDigest), []byte(ch.actionDigest)) != 1 {
		return failApproved("approval digest mismatch", ErrInvalidApproval)
	}

	if sub.Epoch != ch.epoch {
		return failApproved(ErrInvalidApproval.Error(), ErrInvalidApproval)
	}
	now = b.nowFn()
	if !isRejectOnly {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) {
			return failApproved(ErrInvalidApproval.Error(), ErrInvalidApproval)
		}
		if ch.policyRevision != b.policyRevision.Load() {
			return failApproved("policy revision changed during approval", ErrInvalidApproval)
		}
	}

	activePolicyRev := ch.policyRevision
	origin := sub.Origin
	if origin == "" {
		origin = OriginPhysicalPointer
	}
	b.mu.Lock()
	onModeChange := b.onSafetyModeChange
	b.mu.Unlock()

	if reqMode == "read_only" {
		var modeErr error
		if onModeChange != nil {
			modeErr = onModeChange("read_only")
		}
		b.SetReadOnlyLocked(true)
		b.mu.Lock()
		b.writeOwnerID = ""
		b.writeOwnerRole = ""
		b.writeOwnerInstGen = 0
		b.writeOwnerDisconnecting = false
		b.writeOwnerAutoScoped = false
		b.leaseGen++
		b.mu.Unlock()
		if modeErr != nil {
			return failApprovedWithCode(fmt.Sprintf("switched to read-only mode (persist failed: %v)", modeErr), domain.ErrCodeReadOnlyMode, 0, modeErr)
		}
		return failApprovedWithCode("switched to read-only mode in approval window", domain.ErrCodeReadOnlyMode, 0, nil)
	}
	if !sub.Approved && reqMode == "" {
		return failApprovedWithCode("rejected by user in approval window", domain.ErrCodeApprovalDenied, 0, nil)
	}
	// Pi P1-1: Enforce needsHand voice-approval ban authoritatively inside SafetyBroker
	// BEFORE applying any tier change or dispatching.
	if err := ValidateApprovalOrigin(ActionFloorVerdict{NeedsHand: ch.needsHand}, origin); err != nil {
		return failApproved(err.Error(), err)
	}
	if err := b.checkGlobalGates(ch.proposal); err != nil {
		return failApproved(err.Error(), err)
	}

	// Confirm the original proposer still holds the exact same write lease generation.
	b.mu.Lock()
	leaseValid := b.writeOwnerID == ch.principalID &&
		b.writeOwnerRole == ch.principalRole &&
		b.leaseGen == ch.leaseGen
	b.mu.Unlock()
	if !leaseValid {
		return failApproved(ErrNoWriteLease.Error(), ErrNoWriteLease)
	}

	switch reqMode {
	case "":
		// Keep active tier and ch.policyRevision unchanged.
	case "full_auto", "relaxed_safe", "standard":
		var nextTier ApprovalTier
		switch reqMode {
		case "full_auto":
			nextTier = ApprovalTierFullAuto
		case "relaxed_safe":
			nextTier = ApprovalTierRelaxedSafe
		case "standard":
			nextTier = ApprovalTierStandard
		}
		if b.draining.Load() {
			return failApproved(ErrBrokerDraining.Error(), ErrBrokerDraining)
		}
		if onModeChange != nil {
			if mErr := onModeChange(reqMode); mErr != nil {
				return failApproved("failed to persist safety mode change", mErr)
			}
		}
		if err := b.SetApprovalTier(nextTier); err != nil {
			return failApproved(err.Error(), err)
		}
		activePolicyRev = b.policyRevision.Load()
		if !sub.Approved {
			return failApprovedWithCode("rejected by user in approval window", domain.ErrCodeApprovalDenied, 0, nil)
		}
	default:
		return failApproved(ErrInvalidApprovalTier.Error(), ErrInvalidApprovalTier)
	}

	// Pre-dispatch re-verification happens INSIDE dispatchMu right before OS Execute (Pi P0-1)
	// with strict post-approval observation freshness bound to approvedAt from b.nowFn() (Codex P1-4).
	l3HumanApproved := ch.effectiveRisk >= domain.RiskL3HighRisk && (origin == OriginPhysicalPointer || origin == OriginKeyboardShortcut)
	res, err := b.dispatch(ctx, ch.proposal, &ch.target, activePolicyRev, ch.leaseGen, ch.irreversible, true, l3HumanApproved, now)
	var esc *repeatClickEscalationError
	if errors.As(err, &esc) {
		return b.escalateRepeatClickChallenge(ctx, ch.proposal, esc.obs, ch.target.BeforeFrame, activePolicyRev, ch.leaseGen, ch.irreversible, failApproved)
	}
	if err == nil && (res.Outcome == domain.OutcomeSubmitted || res.Outcome == domain.OutcomeVerified) &&
		sub.Approved && sub.AllowAppForSession && ch.target.Window.AppID != "" &&
		!privacy.DefaultPolicy().ClassifyWindow(ch.target.Window).Matched &&
		!ch.target.TargetControlSensitive && !ch.irreversible && !actionHasPayOrCurrency(ch.proposal.Action, b.ApprovalTier()) {
		if key := canonicalAppKey(ch.target.Window.AppID); key != "" {
			b.mu.Lock()
			if !b.draining.Load() && b.epochs.IsValid(ch.epoch) {
				if b.sessionAllowedApps == nil {
					b.sessionAllowedApps = make(map[string]bool)
				}
				b.sessionAllowedApps[key] = true
			}
			b.mu.Unlock()
		}
	}
	b.ReleaseAutoScopedLeaseIfIdle(ch.principalID, ch.principalInstGen, ch.leaseGen)
	return res, err
}

func (b *SafetyBroker) checkGlobalGates(proposal domain.ActionProposal) error {
	if b.draining.Load() {
		return ErrBrokerDraining
	}
	if b.ledgerDegraded.Load() && proposal.Action.Kind != domain.ActionRelease {
		return ErrLedgerDegraded
	}
	if b.readOnlyLocked.Load() {
		return ErrNoWriteLease
	}
	if b.stopping.Load() {
		return ErrStaleEpoch
	}
	if !b.monitorHealthy.Load() {
		return ErrMonitorUnhealthy
	}
	if !b.epochs.IsValid(proposal.Epoch) {
		return ErrStaleEpoch
	}
	if !proposal.Deadline.IsZero() && !b.nowFn().Before(proposal.Deadline) {
		return ErrDeadlineExpired
	}
	if active, _ := b.quiet.Active(); active {
		return ErrQuietPeriodActive
	}
	return nil
}

func (b *SafetyBroker) verifyTarget(ctx context.Context, proposal domain.ActionProposal, expected *approvalTarget) (domain.ObservationSnapshot, error) {
	return b.verifyTargetWithOpts(ctx, proposal, expected, false, false, nil)
}

func (b *SafetyBroker) verifyTargetWithOpts(
	ctx context.Context,
	proposal domain.ActionProposal,
	expected *approvalTarget,
	fromApproval bool,
	deferPixelDigestToPatch bool,
	desktopAllowedOverride *bool,
) (domain.ObservationSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: %v", ErrTargetVerification, err)
	}
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return domain.ObservationSnapshot{}, err
	}
	obs, err := b.verifier(ctx, proposal)
	if err != nil {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: %v", ErrTargetVerification, err)
	}
	if obs.SessionID != b.sessionID || obs.Epoch != proposal.Epoch {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: observation session/epoch mismatch", ErrTargetVerification)
	}
	if strings.TrimSpace(obs.ObservationID) == "" {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: missing observation ID", ErrTargetVerification)
	}
	if obs.CapturedAt.IsZero() {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: missing observation capture timestamp", ErrTargetVerification)
	}
	age := b.nowFn().Sub(obs.CapturedAt)
	if age > b.maxObservationAge || age < -b.maxObservationAge {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: stale observation snapshot (%v)", ErrTargetVerification, age)
	}
	if obs.SelfPolluted {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: capture self-polluted by own overlay", ErrTargetVerification)
	}
	fullAuto := b.ApprovalTier() == ApprovalTierFullAuto
	if isLockscreenWindow(obs.ActiveWindow) {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: active target is OS lockscreen", ErrTargetVerification)
	}
	if !fullAuto {
		if obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: active target is secure input or sensitive app", ErrTargetVerification)
		}
		if obs.TopModalWindow != nil && obs.TopModalWindow.IsModal {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: unexpected modal window occluding target", ErrTargetVerification)
		}
	}
	if proposal.Action.Kind == domain.ActionFocusWindow {
		// Dedicated ActionFocusWindow verification branch (v0.5.1 Batch 3.2):
		// validates exact target WindowID + PID + ProcessStartUnixNano + non-sensitive + non-elevated
		// without requiring the target window to ALREADY be foreground.
		targetWin := resolvedTargetWindow(proposal, obs)
		if targetWin.WindowID == "" || targetWin.PID <= 0 || targetWin.ProcessStartUnixNano <= 0 {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: incomplete focus target window identity", ErrTargetVerification)
		}
		if isLockscreenWindow(targetWin) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target is OS lockscreen", ErrTargetVerification)
		}
		if !fullAuto && (targetWin.IsSecureInput || targetWin.SensitiveApp) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target is secure input or sensitive app", ErrTargetVerification)
		}
		if targetWin.Integrity == domain.IntegrityUnknown || targetWin.Integrity >= domain.IntegrityHigh {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: unknown or elevated UIPI focus target cannot be driven", ErrTargetVerification)
		}
		if targetWin.WindowID != proposal.Action.TargetWindowID {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window does not match requested target window", ErrTargetVerification)
		}
		if err := isWindowLockTargetAllowed(b.WindowLock(), proposal.Action, obs); err != nil {
			return domain.ObservationSnapshot{}, err
		}
		if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
		}
		if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
		}
		if expected != nil {
			if !expected.Window.SameInstance(targetWin) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window instance changed before dispatch", ErrTargetVerification)
			}
			if obs.DisplayRevision != expected.DisplayRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
			}
			if fromApproval {
				if obs.TargetRevision < expected.TargetRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if expected.Window.Bounds.Valid() && targetWin.Bounds != expected.Window.Bounds {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: focus target window bounds changed before dispatch", ErrTargetVerification)
				}
			} else if obs.TargetRevision != expected.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
			}
		}
		return obs, nil
	}
	isWaylandDesktop := false
	if obs.ActiveWindow.WindowID == "" || obs.ActiveWindow.PID <= 0 || obs.ActiveWindow.ProcessStartUnixNano <= 0 {
		if isDesktopPseudoWindow(obs.ActiveWindow) {
			// Explicit minimal-privilege rule for macOS Stage Manager / empty-desktop pseudo-target:
			// permit ONLY non-pointer desktop-launching actions when lockscreen, secure input,
			// sensitive app, occluding modal (even in full_auto), and single-window lock are all clear.
			if isLockscreenWindow(obs.ActiveWindow) ||
				obs.ActiveWindow.IsSecureInput ||
				obs.ActiveWindow.SensitiveApp ||
				obs.TopModalWindow != nil {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: desktop target blocked by security or modal state", ErrTargetVerification)
			}
			if b.WindowLock().Enabled {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window drifted outside locked scope", ErrWindowLockFocusDrifted)
			}
			desktopOK := isDesktopAllowedAction(proposal.Action)
			if desktopAllowedOverride != nil {
				desktopOK = *desktopAllowedOverride
			} else if expected != nil && expected.DesktopActionAllowed != nil {
				desktopOK = *expected.DesktopActionAllowed
			}
			if !desktopOK {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: action %q is not permitted on desktop target", ErrTargetVerification, proposal.Action.Kind)
			}
			if proposal.Action.TargetWindowID != "" && proposal.Action.TargetWindowID != "desktop" {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window does not match requested target window", ErrTargetVerification)
			}
			if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
			}
			if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
			}
			if d := strings.TrimSpace(proposal.Action.DisplayID); d != "" && len(obs.Layout.Tiles) > 0 {
				if err := obs.Layout.Validate(); err != nil {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: invalid composition layout: %v", ErrTargetVerification, err)
				}
				foundDisplay := false
				for _, tile := range obs.Layout.Tiles {
					if tile.DisplayID == d {
						foundDisplay = true
						break
					}
				}
				if !foundDisplay {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: display %q not in authorized layout", ErrTargetVerification, d)
				}
			}
			if expected != nil {
				if !isDesktopPseudoWindow(expected.Window) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
				}
				if obs.DisplayRevision != expected.DisplayRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if fromApproval {
					if obs.TargetRevision < expected.TargetRevision {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
					}
				} else if obs.TargetRevision != expected.TargetRevision {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision drifted before dispatch", ErrTargetVerification)
				}
				if !deferPixelDigestToPatch && obs.TargetRegionDigest != expected.RegionDigest {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
				}
			}
			return obs, nil
		}
		if b.waylandDesktopPseudoAllowed() && isWaylandDesktopIdentity(obs.ActiveWindow) {
			// Linux Wayland compositors do not expose active window PID/HWND metadata over standard
			// protocols, so observe reports a synthetic "wayland-desktop" pseudo-window with PID 0.
			// Keep secure-input, sensitive-app, integrity, bounds, occluding modal, and windowLock
			// fail-closed with explicit error messages.
			if obs.ActiveWindow.IsSecureInput || obs.ActiveWindow.SensitiveApp || obs.ActiveWindow.Integrity != domain.IntegrityMedium {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: sensitive or locked Wayland desktop state cannot be driven", ErrTargetVerification)
			}
			if !obs.ActiveWindow.Bounds.Valid() {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: Wayland desktop target has invalid bounds", ErrTargetVerification)
			}
			if obs.TopModalWindow != nil {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: desktop target blocked by security or modal state", ErrTargetVerification)
			}
			if b.WindowLock().Enabled {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window drifted outside locked scope", ErrWindowLockFocusDrifted)
			}
			isWaylandDesktop = true
		} else {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: incomplete active window identity", ErrTargetVerification)
		}
	}
	if obs.ActiveWindow.Integrity == domain.IntegrityUnknown || obs.ActiveWindow.Integrity >= domain.IntegrityHigh {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: unknown or elevated UIPI window cannot be driven", ErrTargetVerification)
	}
	if !isWaylandDesktop {
		if err := isWindowLockTargetAllowed(b.WindowLock(), proposal.Action, obs); err != nil {
			return domain.ObservationSnapshot{}, err
		}
	}
	if proposal.Action.TargetWindowID != "" && obs.ActiveWindow.WindowID != proposal.Action.TargetWindowID {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: active window does not match requested target window", ErrTargetVerification)
	}
	if proposal.DisplayRevision != 0 && obs.DisplayRevision != proposal.DisplayRevision {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: display topology revision changed", ErrTargetVerification)
	}
	if proposal.TargetRevision != 0 && obs.TargetRevision != proposal.TargetRevision {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window revision changed", ErrTargetVerification)
	}
	if d := strings.TrimSpace(proposal.Action.DisplayID); d != "" && len(obs.Layout.Tiles) > 0 {
		if err := obs.Layout.Validate(); err != nil {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: invalid composition layout: %v", ErrTargetVerification, err)
		}
		foundDisplay := false
		for _, tile := range obs.Layout.Tiles {
			if tile.DisplayID == d {
				foundDisplay = true
				if proposal.Action.TileRect.Valid() && tile.TileRect != proposal.Action.TileRect {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: action tile rect does not match layout", ErrTargetVerification)
				}
				if isDisplayBoundPointerAction(proposal.Action) && !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, b.physicalCoords) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside declared display %q bounds", ErrTargetVerification, d)
				}
				if proposal.Action.Kind == domain.ActionDrag {
					if !tile.ContainsDesktopPoint(proposal.Action.EndPoint, b.physicalCoords) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside declared display %q bounds", ErrTargetVerification, d)
					}
					for wi, wp := range proposal.Action.Waypoints {
						if !tile.ContainsDesktopPoint(wp, b.physicalCoords) {
							return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside declared display %q bounds", ErrTargetVerification, wi, d)
						}
					}
				}
				break
			}
		}
		if !foundDisplay {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: display %q not in authorized layout", ErrTargetVerification, d)
		}
	}
	// Bind pointer target coordinates strictly inside verified ActiveWindow bounds (when populated)
	// including ActionScroll so neither clicks nor scroll wheels can spill onto background windows (Pi P0-1 & P1-2).
	if obs.ActiveWindow.Bounds.Valid() {
		switch proposal.Action.Kind {
		case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag, domain.ActionScroll:
			if expected == nil && proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
				// Validated and resolved immediately in Propose to obs.ActiveWindow.Bounds center.
			} else if !obs.ActiveWindow.Bounds.Contains(proposal.Action.TargetPoint) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside verified active window bounds", ErrTargetVerification)
			} else if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, proposal.Action.TargetPoint, b.physicalCoords) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target point outside active Wayland displays", ErrTargetVerification)
			}
			if proposal.Action.Kind == domain.ActionDrag {
				if !obs.ActiveWindow.Bounds.Contains(proposal.Action.EndPoint) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside verified active window bounds", ErrTargetVerification)
				}
				if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, proposal.Action.EndPoint, b.physicalCoords) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag end point outside active Wayland displays", ErrTargetVerification)
				}
				for wi, wp := range proposal.Action.Waypoints {
					if !obs.ActiveWindow.Bounds.Contains(wp) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside verified active window bounds", ErrTargetVerification, wi)
					}
					if isWaylandDesktop && len(obs.Layout.Tiles) > 0 && !anyDisplayTileContainsPoint(obs.Layout.Tiles, wp, b.physicalCoords) {
						return domain.ObservationSnapshot{}, fmt.Errorf("%w: drag waypoint[%d] outside active Wayland displays", ErrTargetVerification, wi)
					}
				}
			}
		}
	} else if expected == nil && proposal.Action.Kind == domain.ActionScroll && proposal.Action.CoordinateLess {
		return domain.ObservationSnapshot{}, fmt.Errorf("%w: coordinate-less scroll requires valid active window bounds", ErrTargetVerification)
	}
	if expected != nil {
		if isWaylandDesktop {
			if !b.waylandDesktopPseudoAllowed() || !isWaylandDesktopPseudoWindow(expected.Window) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
			}
		} else if !expected.Window.SameInstance(obs.ActiveWindow) {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window instance changed before dispatch", ErrTargetVerification)
		}
		if obs.DisplayRevision != expected.DisplayRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
		if fromApproval {
			if obs.TargetRevision < expected.TargetRevision {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
			}
			if expected.Window.Bounds.Valid() && obs.ActiveWindow.Bounds != expected.Window.Bounds {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: target window bounds changed before dispatch", ErrTargetVerification)
			}
		} else if obs.TargetRevision != expected.TargetRevision {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
		if !deferPixelDigestToPatch && obs.TargetRegionDigest != expected.RegionDigest {
			return domain.ObservationSnapshot{}, fmt.Errorf("%w: target display/revision/visual digest drifted before dispatch", ErrTargetVerification)
		}
	}
	return obs, nil
}

// HasPendingChallenge reports whether an unconsumed, non-expired pending challenge exists
// matching challengeID and epoch.
func (b *SafetyBroker) HasPendingChallenge(challengeID string, epoch uint64) bool {
	if strings.TrimSpace(challengeID) == "" || epoch == 0 {
		return false
	}
	now := b.nowFn()
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(now)
	ch, ok := b.challenges[challengeID]
	valid := ok && !ch.consumed && ch.epoch == epoch && !now.After(ch.expiresAt)
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return valid
}

// PendingChallengeCount returns the number of unconsumed, non-expired, valid-epoch pending challenges.
func (b *SafetyBroker) PendingChallengeCount() int {
	now := b.nowFn()
	b.mu.Lock()
	cand := b.pruneExpiredChallengesLocked(now)
	count := 0
	for _, ch := range b.challenges {
		if !ch.consumed && b.epochs.IsValid(ch.epoch) && !now.After(ch.expiresAt) {
			count++
		}
	}
	b.mu.Unlock()
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return count
}

func (b *SafetyBroker) notifyChallengesEmptyIfStillEmpty(seq uint64) {
	if b.onChallengesEmpty == nil {
		return
	}
	b.mu.Lock()
	stillEmpty := len(b.challenges) == 0 && b.challengeSeq == seq
	cb := b.onChallengesEmpty
	b.mu.Unlock()
	if stillEmpty && cb != nil {
		cb()
	}
}

// FailPendingChallenges immediately rejects all pending approval challenges (e.g., when the isolated
// RoleApproval IPC channel drops) so pending actions fail closed without waiting for TTL expiry.
func (b *SafetyBroker) FailPendingChallenges(reason string) int {
	b.mu.Lock()
	count := len(b.challenges)
	emptySeq := b.challengeSeq
	autoOwnerID := b.writeOwnerID
	autoInstGen := b.writeOwnerInstGen
	autoLeaseGen := b.leaseGen
	touchedAuto := false
	for id, ch := range b.challenges {
		if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
			ch.principalID == autoOwnerID && ch.principalInstGen == autoInstGen && ch.leaseGen == autoLeaseGen {
			touchedAuto = true
		}
		b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, reason)
		b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
		delete(b.challenges, id)
	}
	var cand autoLeaseReleaseCandidate
	if touchedAuto {
		cand = b.autoLeaseReleaseCandidateLocked(autoOwnerID, autoInstGen, autoLeaseGen)
	}
	b.mu.Unlock()
	if count > 0 {
		b.notifyChallengesEmptyIfStillEmpty(emptySeq)
		b.telemetry.Log(telemetry.TraceContext{SessionID: b.sessionID, Epoch: b.epochs.Current()}, "approval_challenges_failed_closed", map[string]string{
			"reason": reason,
			"count":  fmt.Sprintf("%d", count),
		})
	}
	if cand.needed {
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
	}
	return count
}

func (b *SafetyBroker) dispatch(ctx context.Context, proposal domain.ActionProposal, expected *approvalTarget, policyRev, leaseGen uint64, irreversible bool, fromApproval bool, l3HumanApproved bool, approvedAt time.Time) (domain.ActionResult, error) {
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()
	b.dispatchSeq.Add(1)

	var visualTargetWin *domain.WindowIdentity
	var visualLayout domain.CompositionLayout
	if expected != nil {
		tw := expected.Window
		visualTargetWin = &tw
		visualLayout = expected.Layout
	}
	denyVisualIfPendingLocked := func(targetChanged bool) {
		if targetChanged {
			b.recordActionVisualDeniedWithBadgeLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout, postApprovalVerifyFailedBadge)
			return
		}
		if b.lastActionVisual != nil && b.lastActionVisual.Epoch == proposal.Epoch &&
			(b.lastActionVisual.Phase == "pending_approval" || b.lastActionVisual.Phase == "executing") {
			b.recordActionVisualDeniedLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout)
		}
	}
	denyVisualIfPending := func() {
		b.mu.Lock()
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
	}

	// Keep inflightCancel continuously owned from pre-dispatch verification all the way through
	// executor.Execute (zero unprotected gap for CancelAction; Pi Shard A P1-4, Codex Shard A P1-3).
	var activeVerifyCancel context.CancelFunc
	releaseVerifyCancel := func() {
		if activeVerifyCancel != nil {
			b.clearInflightCancel()
			activeVerifyCancel()
			activeVerifyCancel = nil
		}
	}
	failDispatch := func(reason string, retErr error) (domain.ActionResult, error) {
		releaseVerifyCancel()
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		targetChanged := fromApproval &&
			errors.Is(retErr, ErrTargetVerification) &&
			!errors.Is(retErr, context.Canceled) &&
			!errors.Is(retErr, context.DeadlineExceeded)
		b.mu.Lock()
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, reason, code, retryMs)
		denyVisualIfPendingLocked(targetChanged)
		b.mu.Unlock()
		b.telemetry.Log(telemetry.TraceContext{SessionID: b.sessionID, Epoch: b.epochs.Current(), ActionID: proposal.ActionID}, "action_dispatch_rejected", map[string]string{
			"note": sanitizeActionReason(reason),
		})
		return b.rejectedWithCode(proposal, reason, code, retryMs), retErr
	}

	// Unified pre-dispatch checks inside serial OS execution boundary.
	if err := b.checkGlobalGates(proposal); err != nil {
		return failDispatch(err.Error(), err)
	}
	if err := isWindowLockAllowedAction(b.WindowLock(), proposal.Action); err != nil {
		return failDispatch(err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return failDispatch("context cancelled", err)
	}
	if policyRev != b.policyRevision.Load() {
		return failDispatch("policy revision changed before dispatch", ErrInvalidApproval)
	}

	// v0.5.1 Batch 1.1: One-shot, non-renewable bounded focus recovery wait strictly AFTER isolated
	// approval dismissal so the OS has <=400ms to restore foreground focus to expected.Window without
	// ever weakening takeover/watcher.go or injecting any OS events during the wait.
	if fromApproval && expected != nil && b.postApprovalFocusWait > 0 && proposal.Action.Kind != domain.ActionRelease {
		if err := b.waitForPostApprovalFocus(ctx, proposal, expected, policyRev, leaseGen); err != nil {
			return failDispatch(fmt.Sprintf("post-approval focus recovery failed: %v", err), err)
		}
	}

	// Authoritative pre-dispatch target verification INSIDE dispatchMu right before OS submission
	// (closes Decision-latency & approval-to-dispatch TOCTOU windows — Pi P0-1, Codex P0-2, Codex P1-4).
	var verifiedObs domain.ObservationSnapshot
	var hasVerifiedObs bool
	if proposal.Action.Kind != domain.ActionRelease {
		usePatchVerify := expected != nil && expected.BeforeFrame != nil && isPointerPatchAction(proposal.Action.Kind)
		settleDelay := b.preDispatchSettleDelay
		if fromApproval && settleDelay > 0 && settleDelay < 90*time.Millisecond {
			settleDelay = 90 * time.Millisecond
		}
		// Check strict post-approval observation freshness: when fromApproval is true, obs MUST be
		// captured strictly at or after approvedAt (zero pre-approval cache reuse; Codex P1-4).
		verifyFresh := func(sctx context.Context) (domain.ObservationSnapshot, error) {
			obs, err := b.verifyTargetWithOpts(sctx, proposal, expected, fromApproval, usePatchVerify, nil)
			if err != nil {
				return domain.ObservationSnapshot{}, err
			}
			if fromApproval && !approvedAt.IsZero() && obs.CapturedAt.Before(approvedAt) {
				return domain.ObservationSnapshot{}, fmt.Errorf("%w: post-approval observation predates approval acceptance", ErrTargetVerification)
			}
			// Guard inherited foreground browser against focus drift into a different browser
			// between proposal/approval and OS dispatch so URLs never leak to the wrong browser.
			if proposal.Action.Kind == domain.ActionOpenURL && expected != nil && expected.InheritedForegroundBrowser && strings.TrimSpace(proposal.Action.App) != "" {
				freshTarget := resolvedTargetWindow(proposal, obs)
				if freshBrowser, ok := domain.CanonicalBrowserForWindow(freshTarget, runtime.GOOS); ok && !domain.SameBrowserFamily(freshBrowser, proposal.Action.App) {
					return domain.ObservationSnapshot{}, fmt.Errorf("%w: target browser focus drifted before dispatch", ErrTargetVerification)
				}
			}
			// Authoritative repeatClickGuard inside dispatchMu right after obs validation.
			// Never wait for approval while holding dispatchMu; return escalation error to unlock first.
			if b.shouldEscalateRepeatClick(proposal, obs, l3HumanApproved) {
				return domain.ObservationSnapshot{}, &repeatClickEscalationError{obs: obs}
			}
			verifiedObs = obs
			hasVerifiedObs = true
			return obs, nil
		}

		// Register cancelable verification context on ALL write paths (pointer & non-pointer) so
		// HandleTakeover aborts settle or slow capture in <1ms and bounded by MaxPreDispatchSampleTimeout.
		// After isolated human approval, allow bounded multi-frame patch re-samples so compositor
		// window-close animations (e.g. KDE KWin / Mutter fade-out) clear without weakening TOCTOU checks.
		maxPatchAttempts := 1
		verifyBudget := MaxPreDispatchSampleTimeout + settleDelay
		if fromApproval && usePatchVerify {
			maxPatchAttempts = postApprovalPatchMaxAttempts
			verifyBudget = time.Duration(postApprovalPatchMaxAttempts) * (settleDelay + MaxPreDispatchSampleTimeout)
			if verifyBudget > postApprovalMaxVerifyBudget {
				verifyBudget = postApprovalMaxVerifyBudget
			}
		}
		isQuietInterrupt := func() bool {
			if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
				return false
			}
			active, _ := b.quiet.Active()
			return active
		}
		verifyCtx, verifyCancel := context.WithTimeout(ctx, verifyBudget)
		b.cancelMu.Lock()
		if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) || policyRev != b.policyRevision.Load() {
			revChanged := !b.draining.Load() && !b.stopping.Load() && b.monitorHealthy.Load() && b.epochs.IsValid(proposal.Epoch) && policyRev != b.policyRevision.Load()
			b.cancelMu.Unlock()
			verifyCancel()
			if revChanged {
				return failDispatch("policy revision changed before dispatch", ErrInvalidApproval)
			}
			return failDispatch(ErrStaleEpoch.Error(), ErrStaleEpoch)
		}
		if active, _ := b.quiet.Active(); active {
			b.cancelMu.Unlock()
			verifyCancel()
			return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
		}
		b.inflightCancel = verifyCancel
		b.inflightActionID = proposal.ActionID
		b.inflightLeaseGen = leaseGen
		b.inflightIsVerify = true
		b.cancelMu.Unlock()
		activeVerifyCancel = verifyCancel

		if usePatchVerify {
			var verifyErr error
			var targetPt image.Point
			if len(expected.Layout.Tiles) > 0 {
				fb := expected.BeforeFrame.Bounds()
				mappedPt, mOK := mapDesktopPointToFramePixel(proposal, expected.Layout, fb, b.physicalCoords)
				if !mOK {
					err := fmt.Errorf("%w: target point outside composition layout or frame bounds", ErrTargetVerification)
					return failDispatch(err.Error(), err)
				}
				px := min(max(int(math.Round(mappedPt.X)), fb.Min.X), fb.Max.X-1)
				py := min(max(int(math.Round(mappedPt.Y)), fb.Min.Y), fb.Max.Y-1)
				targetPt = image.Pt(px, py)
			} else {
				targetPt = image.Pt(int(math.Round(proposal.Action.TargetPoint.X)), int(math.Round(proposal.Action.TargetPoint.Y)))
			}
			var (
				matched        bool
				changedRatio   float64
				mismatchDetail string
				pErr           error
				lastVerifyErr  error
			)
			for attempt := 0; attempt < maxPatchAttempts; attempt++ {
				// Per-attempt mutex-guarded error capture prevents data races if a slow sampler
				// ignores context cancellation and finishes after sampleCtx.Done() returns (Pi P2-2).
				var attemptErrMu sync.Mutex
				var attemptErr error
				var attemptEmptyFrame atomic.Bool
				setAttemptErr := func(err error) {
					attemptErrMu.Lock()
					attemptErr = err
					attemptErrMu.Unlock()
				}
				matched, _, changedRatio, mismatchDetail, pErr = verifyTargetPatchStableWithOpts(
					verifyCtx,
					expected.BeforeFrame,
					func(sctx context.Context) (*image.RGBA, bool) {
						afterObs, err := verifyFresh(sctx)
						if err != nil {
							setAttemptErr(err)
							return nil, false
						}
						if b.patchSampler != nil {
							afterFrame, sErr := b.patchSampler(sctx, proposal)
							if sErr != nil {
								setAttemptErr(sErr)
								return nil, false
							}
							if afterFrame == nil {
								attemptEmptyFrame.Store(true)
								return nil, false
							}
							return cloneRGBA(afterFrame), true
						}
						decoded := decodePatchJPEG(afterObs.EncodedJPEG)
						if decoded == nil {
							setAttemptErr(fmt.Errorf("%w: post-settle patch frame unavailable", ErrTargetVerification))
							return nil, false
						}
						return decoded, true
					},
					targetPt,
					DefaultPatchChannelDelta,
					settleDelay,
					b.waylandDesktopPseudoAllowed(),
				)
				attemptErrMu.Lock()
				lastVerifyErr = attemptErr
				attemptErrMu.Unlock()
				if matched || lastVerifyErr != nil || attemptEmptyFrame.Load() || pErr != nil || verifyCtx.Err() != nil {
					break
				}
				if strings.HasPrefix(mismatchDetail, "bounds mismatch") {
					break
				}
			}
			verifyErr = lastVerifyErr

			var esc *repeatClickEscalationError
			if errors.As(verifyErr, &esc) {
				releaseVerifyCancel()
				return domain.ActionResult{}, esc
			}
			if ctxErr := verifyCtx.Err(); ctxErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				if policyRev != b.policyRevision.Load() {
					return failDispatch("policy revision changed before execute", ErrInvalidApproval)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch patch verify cancelled/expired: %v", ctxErr), fmt.Errorf("%w: %v", ErrTargetVerification, ctxErr))
			}
			if pErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch patch verify aborted: %v", pErr), fmt.Errorf("%w: %v", ErrTargetVerification, pErr))
			}
			if verifyErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification failed: %v", verifyErr), verifyErr)
			}
			if !matched {
				var err error
				if mismatchDetail != "" {
					err = fmt.Errorf("%w: local target patch %s", ErrTargetVerification, mismatchDetail)
				} else {
					err = fmt.Errorf("%w: local target patch drifted (%.2f%% changed)", ErrTargetVerification, changedRatio*100)
				}
				return failDispatch(err.Error(), err)
			}
		} else {
			_, err := verifyFresh(verifyCtx)
			var esc *repeatClickEscalationError
			if errors.As(err, &esc) {
				releaseVerifyCancel()
				return domain.ActionResult{}, esc
			}
			// Fail closed even if a slow verifier ignored verifyCtx cancellation and returned late (Codex A P1-3).
			if ctxErr := verifyCtx.Err(); ctxErr != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				if policyRev != b.policyRevision.Load() {
					return failDispatch("policy revision changed before execute", ErrInvalidApproval)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification cancelled/expired: %v", ctxErr), fmt.Errorf("%w: %v", ErrTargetVerification, ctxErr))
			}
			if err != nil {
				if isQuietInterrupt() {
					return failDispatch(ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
				}
				return failDispatch(fmt.Sprintf("pre-dispatch target verification failed: %v", err), err)
			}
		}
	}

	if hasVerifiedObs {
		tw := resolvedTargetWindow(proposal, verifiedObs)
		visualTargetWin = &tw
		visualLayout = verifiedObs.Layout
	}
	if b.evaluateAccessPolicyForAction(proposal.Action, visualTargetWin).Denied {
		return failDispatch(ErrAccessDeniedByPolicy.Error(), ErrAccessDeniedByPolicy)
	}

	b.mu.Lock()
	leaseValid := b.writeOwnerID == proposal.PrincipalID &&
		b.writeOwnerRole == proposal.PrincipalRole &&
		b.leaseGen == leaseGen
	rec, hasRec := b.actions[proposal.ActionID]
	if !leaseValid {
		code, retryMs := b.classifyError(ErrNoWriteLease)
		b.finishPendingActionWithCodeLocked(proposal.ActionID, domain.OutcomeRejected, ErrNoWriteLease.Error(), code, retryMs)
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
		releaseVerifyCancel()
		return b.rejectedWithCode(proposal, ErrNoWriteLease.Error(), code, retryMs), ErrNoWriteLease
	}
	if !hasRec || rec.state != actionPending {
		denyVisualIfPendingLocked(false)
		b.mu.Unlock()
		releaseVerifyCancel()
		return b.rejected(proposal, ErrDuplicateActionID.Error()), ErrDuplicateActionID
	}
	recInstGen := rec.principalInstanceGen
	rec.state = actionDispatching
	b.actions[proposal.ActionID] = rec
	b.mu.Unlock()

	finishActionWithCode := func(outcome domain.Outcome, reason, code string, retryMs int64) {
		b.mu.Lock()
		state := actionFinished
		if outcome == domain.OutcomeUnknown {
			state = actionUnknown
		}
		b.actions[proposal.ActionID] = actionRecord{
			state:                state,
			outcome:              outcome,
			reason:               sanitizeActionReason(reason),
			errorCode:            code,
			retryAfterMs:         retryMs,
			epoch:                proposal.Epoch,
			irreversible:         irreversible,
			principalID:          proposal.PrincipalID,
			principalInstanceGen: recInstGen,
			leaseGen:             leaseGen,
			recordedAt:           b.nowFn(),
		}
		b.mu.Unlock()
	}
	finishAction := func(outcome domain.Outcome, reason string, retErr error) {
		code, retryMs := b.classifyErrorWithReason(reason, retErr)
		finishActionWithCode(outcome, reason, code, retryMs)
	}

	// Special-case ActionRelease: execute exclusively via InputLedger ownership release.
	// Never fall through to ordinary Execute if ReleaseOwned fails.
	if proposal.Action.Kind == domain.ActionRelease {
		submittedAt := b.nowFn().UTC()
		relErr := b.ledger.ReleaseOwned(proposal.Epoch, b.executor.ReleaseKey, b.executor.ReleaseButton)
		completedAt := b.nowFn().UTC()
		if relErr != nil {
			b.markLedgerDegraded()
			code, retryMs := b.classifyError(relErr)
			finishActionWithCode(domain.OutcomeFailed, relErr.Error(), code, retryMs)
			return domain.ActionResult{
				ActionID:     proposal.ActionID,
				Epoch:        proposal.Epoch,
				Outcome:      domain.OutcomeFailed,
				Reason:       relErr.Error(),
				ErrorCode:    code,
				RetryAfterMs: retryMs,
				SubmittedAt:  submittedAt,
				CompletedAt:  completedAt,
			}, relErr
		}
		b.clearLedgerDegradedIfClean()
		finishActionWithCode(domain.OutcomeVerified, "", "", 0)
		return domain.ActionResult{
			ActionID:    proposal.ActionID,
			Epoch:       proposal.Epoch,
			Outcome:     domain.OutcomeVerified,
			SubmittedAt: submittedAt,
			CompletedAt: completedAt,
		}, nil
	}

	// For hold actions, persist pending intents BEFORE OS submission (fail-closed on persistence failure).
	type pendingHold struct {
		name string
		gen  uint64
	}
	var keyHolds []pendingHold
	var btnHold *pendingHold

	rollbackPendingHolds := func() {
		for _, kh := range keyHolds {
			_ = b.ledger.CancelPendingKey(proposal.Epoch, kh.name, kh.gen)
		}
		if btnHold != nil {
			_ = b.ledger.CancelPendingButton(proposal.Epoch, btnHold.name, btnHold.gen)
		}
	}

	if proposal.Action.Hold {
		if b.ledgerDegraded.Load() {
			denyVisualIfPending()
			finishAction(domain.OutcomeRejected, ErrLedgerDegraded.Error(), ErrLedgerDegraded)
			return b.rejectedWithError(proposal, ErrLedgerDegraded.Error(), ErrLedgerDegraded), ErrLedgerDegraded
		}
		for _, k := range proposal.Action.Keys {
			gen, err := b.ledger.BeginKeyHold(proposal.Epoch, k)
			if err != nil {
				rollbackPendingHolds()
				b.markLedgerDegraded()
				denyVisualIfPending()
				reason := fmt.Sprintf("ledger persistence failed: %v", err)
				finishAction(domain.OutcomeFailed, reason, err)
				return b.rejectedWithError(proposal, reason, err), err
			}
			keyHolds = append(keyHolds, pendingHold{name: k, gen: gen})
		}
		holdBtn := effectiveHoldMouseButton(proposal.Action)
		if holdBtn != "" {
			proposal.Action.MouseButton = holdBtn
			gen, err := b.ledger.BeginButtonHold(proposal.Epoch, holdBtn)
			if err != nil {
				rollbackPendingHolds()
				b.markLedgerDegraded()
				denyVisualIfPending()
				reason := fmt.Sprintf("ledger persistence failed: %v", err)
				finishAction(domain.OutcomeFailed, reason, err)
				return b.rejectedWithError(proposal, reason, err), err
			}
			btnHold = &pendingHold{name: holdBtn, gen: gen}
		}
	}

	// Final atomic revocation & cancel handoff under cancelMu (Pi P1-1, Pi Shard A P1-4 + ZCode F):
	// HandleTakeover / CancelAction / SetTakeoverMonitorHealthy(false) revokes epoch BEFORE
	// acquiring cancelMu, while activeVerifyCancel remains registered until atomically swapped
	// to execCtx's cancel — leaving ZERO unprotected window between verify and Execute.
	if err := ctx.Err(); err != nil {
		releaseVerifyCancel()
		rollbackPendingHolds()
		denyVisualIfPending()
		finishAction(domain.OutcomeRejected, "context cancelled", err)
		return b.rejectedWithError(proposal, "context cancelled", err), err
	}
	execCtx, cancel := context.WithCancel(ctx)
	b.cancelMu.Lock()
	quietNow, _ := b.quiet.Active()
	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) || policyRev != b.policyRevision.Load() || quietNow {
		drainingNow := b.draining.Load()
		staleNow := b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch)
		quietAbort := !drainingNow && !staleNow && policyRev == b.policyRevision.Load() && quietNow
		b.inflightCancel = nil
		b.inflightActionID = ""
		b.inflightLeaseGen = 0
		b.inflightIsVerify = false
		b.cancelMu.Unlock()
		if activeVerifyCancel != nil {
			activeVerifyCancel()
			activeVerifyCancel = nil
		}
		cancel()
		rollbackPendingHolds()
		denyVisualIfPending()
		if drainingNow {
			finishAction(domain.OutcomeRejected, ErrBrokerDraining.Error(), ErrBrokerDraining)
			return b.rejectedWithError(proposal, ErrBrokerDraining.Error(), ErrBrokerDraining), ErrBrokerDraining
		}
		if staleNow {
			finishAction(domain.OutcomeRejected, ErrStaleEpoch.Error(), ErrStaleEpoch)
			return b.rejectedWithError(proposal, ErrStaleEpoch.Error(), ErrStaleEpoch), ErrStaleEpoch
		}
		if quietAbort {
			finishAction(domain.OutcomeRejected, ErrQuietPeriodActive.Error(), ErrQuietPeriodActive)
			return b.rejectedWithError(proposal, ErrQuietPeriodActive.Error(), ErrQuietPeriodActive), ErrQuietPeriodActive
		}
		finishAction(domain.OutcomeRejected, "policy revision changed before execute", ErrInvalidApproval)
		return b.rejectedWithError(proposal, "policy revision changed before execute", ErrInvalidApproval), ErrInvalidApproval
	}
	b.inflightCancel = cancel
	b.inflightActionID = proposal.ActionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
	if activeVerifyCancel != nil {
		activeVerifyCancel()
		activeVerifyCancel = nil
	}

	b.mu.Lock()
	b.recordActionVisualLocked("executing", proposal.Epoch, proposal, visualTargetWin, visualLayout, sanitizeActionVisualBadge(proposal))
	b.mu.Unlock()

	submittedAtMono := b.nowFn()
	submittedAt := submittedAtMono.UTC()
	var (
		outcome domain.Outcome
		prog    ExecProgress
		err     error
	)
	if pe, ok := b.executor.(ProgressExecutor); ok {
		outcome, prog, err = pe.ExecuteWithProgress(execCtx, proposal.Action)
	} else {
		outcome, err = b.executor.Execute(execCtx, proposal.Action)
	}
	completedAtMono := b.nowFn()
	completedAt := completedAtMono.UTC()
	b.clearInflightCancel()
	cancel()

	rawOutcome := outcome
	if err != nil && outcome == domain.OutcomeNotStarted {
		outcome = domain.OutcomeFailed
	}
	if proposal.Action.Kind == domain.ActionText {
		if outcome == domain.OutcomeUnknown || (prog.DispatchedRunes > 0 && outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted) {
			prog.ProgressUnconfirmed = true
		}
		if err != nil && rawOutcome != domain.OutcomeNotStarted && outcome != domain.OutcomeVerified && outcome != domain.OutcomeSubmitted {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, ErrWindowLockFocusDrifted) ||
				strings.Contains(err.Error(), "takeover") ||
				strings.Contains(err.Error(), "window_lock_focus_drifted") ||
				strings.Contains(err.Error(), "windows_protected_band_or_secure_desktop") {
				prog.ProgressUnconfirmed = true
			}
		}
	}

	b.mu.Lock()
	if b.epochs.IsValid(proposal.Epoch) &&
		(b.lastActionVisual == nil || (b.lastActionVisual.Epoch == proposal.Epoch && b.lastActionVisual.Phase != "takeover")) {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			b.recordActionVisualLocked("completed", proposal.Epoch, proposal, visualTargetWin, visualLayout, sanitizeActionVisualBadge(proposal))
		case domain.OutcomeRejected:
			b.recordActionVisualDeniedLocked(proposal.Epoch, proposal, visualTargetWin, visualLayout)
		default:
			b.recordActionVisualLocked("denied", proposal.Epoch, proposal, visualTargetWin, visualLayout, "Failed")
		}
	}
	b.mu.Unlock()

	if hasVerifiedObs {
		b.recordClickOutcome(proposal, verifiedObs, submittedAtMono, outcome)
	}
	if b.journal != nil && b.epochs.IsValid(proposal.Epoch) {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			var resolvedWin domain.WindowIdentity
			if visualTargetWin != nil {
				resolvedWin = *visualTargetWin
			} else {
				resolvedWin = domain.WindowIdentity{
					WindowID: proposal.Action.TargetWindowID,
					PID:      proposal.Action.TargetPID,
				}
			}
			ctrlSensitive := expected != nil && expected.TargetControlSensitive
			isPureHoverMove := proposal.Action.Kind == domain.ActionMove &&
				!proposal.Action.Hold &&
				proposal.Action.MouseButton == "" &&
				len(proposal.Action.Keys) == 0
			if !isPureHoverMove {
				b.journal.Record(buildJournalEntry(proposal, resolvedWin, ctrlSensitive, runtime.GOOS, completedAtMono))
			}
		case domain.OutcomeUnknown:
			// Uncertain dispatch may have partially delivered OS input; push an irreversible barrier
			// so Undo never skips over it to revert an older action underneath.
			b.journal.Record(JournalEntry{
				ActionID:   proposal.ActionID,
				Epoch:      proposal.Epoch,
				Kind:       proposal.Action.Kind,
				Summary:    journalSummaryForAction(proposal.Action),
				Reversible: false,
				RecordedAt: completedAtMono,
			})
		}
	}

	// Reconcile pending hold states based strictly on actual executor outcome.
	if proposal.Action.Hold {
		switch outcome {
		case domain.OutcomeVerified, domain.OutcomeSubmitted:
			for _, kh := range keyHolds {
				if pErr := b.ledger.ConfirmKeyHold(proposal.Epoch, kh.name, kh.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
			if btnHold != nil {
				if pErr := b.ledger.ConfirmButtonHold(proposal.Epoch, btnHold.name, btnHold.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
		case domain.OutcomeUnknown:
			for _, kh := range keyHolds {
				if pErr := b.ledger.MarkKeyUnknown(proposal.Epoch, kh.name, kh.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
			if btnHold != nil {
				if pErr := b.ledger.MarkButtonUnknown(proposal.Epoch, btnHold.name, btnHold.gen); pErr != nil {
					b.markLedgerDegraded()
					err = errors.Join(err, pErr)
				}
			}
		default:
			// Action did not press OS input — cancel pending holds so we NEVER release user-held keys.
			rollbackPendingHolds()
		}
	}

	if b.retryGuard != nil {
		b.retryGuard.MarkDispatched(proposal.ActionID, outcome)
		if proposal.Action.Kind == domain.ActionText && (outcome == domain.OutcomeUnknown || prog.ProgressUnconfirmed) {
			winID := proposal.Action.TargetWindowID
			targetRev := proposal.TargetRevision
			obsID := proposal.ObservationID
			if hasVerifiedObs {
				winID = resolvedTargetWindow(proposal, verifiedObs).WindowID
				targetRev = verifiedObs.TargetRevision
				obsID = verifiedObs.ObservationID
			}
			b.retryGuard.MarkTextInterrupted(winID, proposal.Action.Text, proposal.Epoch, targetRev, obsID, completedAtMono)
		}
	}
	var finalReason string
	if err != nil {
		finalReason = err.Error()
	}
	finalCode, finalRetryMs := b.classifyError(err)
	finishActionWithCode(outcome, finalReason, finalCode, finalRetryMs)

	res := domain.ActionResult{
		ActionID:            proposal.ActionID,
		Epoch:               proposal.Epoch,
		Outcome:             outcome,
		ErrorCode:           finalCode,
		RetryAfterMs:        finalRetryMs,
		SubmittedAt:         submittedAt,
		CompletedAt:         completedAt,
		DispatchedRunes:     prog.DispatchedRunes,
		ProgressUnconfirmed: prog.ProgressUnconfirmed,
	}
	if err != nil {
		res.Reason = finalReason
	}
	return res, err
}

// effectiveHoldMouseButton returns the canonical OS mouse button name for hold ledger tracking
// so empty MouseButton values on Click/DoubleClick/Drag always record and release "left" and
// RightClick always records and releases "right".
func effectiveHoldMouseButton(act domain.Action) string {
	btn := strings.ToLower(strings.TrimSpace(act.MouseButton))
	switch act.Kind {
	case domain.ActionRightClick:
		return "right"
	case domain.ActionDrag:
		return "left"
	case domain.ActionClick, domain.ActionDoubleClick:
		if btn == "" {
			return "left"
		}
		return btn
	default:
		return btn
	}
}

func (b *SafetyBroker) mintChallenge(
	proposal domain.ActionProposal,
	target approvalTarget,
	layout domain.CompositionLayout,
	policyRev, leaseGen uint64,
	risk domain.ActionRisk,
	needsHand bool,
	irreversible bool,
) (ApprovalPrompt, error) {
	idBytes := make([]byte, 12)
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return ApprovalPrompt{}, err
	}
	if _, err := rand.Read(nonceBytes); err != nil {
		return ApprovalPrompt{}, err
	}

	digest, err := computeApprovalDigest(
		proposal.SessionID,
		proposal.Epoch,
		proposal.PrincipalID,
		proposal.PrincipalRole,
		proposal.ActionID,
		proposal.ObservationID,
		policyRev,
		target,
		proposal.Action,
	)
	if err != nil {
		return ApprovalPrompt{}, err
	}

	now := b.nowFn()
	expiresAt := now.Add(b.approvalTTL)
	if !proposal.Deadline.IsZero() && proposal.Deadline.Before(expiresAt) {
		expiresAt = proposal.Deadline
	}

	ch := &pendingChallenge{
		challengeID:    hex.EncodeToString(idBytes),
		challengeNonce: hex.EncodeToString(nonceBytes),
		sessionID:      proposal.SessionID,
		epoch:          proposal.Epoch,
		leaseGen:       leaseGen,
		principalID:    proposal.PrincipalID,
		principalRole:  proposal.PrincipalRole,
		actionID:       proposal.ActionID,
		actionDigest:   digest,
		policyRevision: policyRev,
		effectiveRisk:  risk,
		needsHand:      needsHand,
		irreversible:   irreversible,
		target:         target,
		expiresAt:      expiresAt,
		proposal:       cloneProposal(proposal),
	}

	b.mu.Lock()
	if cand := b.pruneExpiredChallengesLocked(now); cand.needed {
		b.mu.Unlock()
		b.ReleaseAutoScopedLeaseIfIdle(cand.principalID, cand.instGen, cand.leaseGen)
		b.mu.Lock()
	}

	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrStaleEpoch
	}
	if policyRev != b.policyRevision.Load() {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrInvalidApproval
	}
	if b.writeOwnerID != proposal.PrincipalID || b.writeOwnerRole != proposal.PrincipalRole || b.leaseGen != leaseGen {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrNoWriteLease
	}
	// Single active interactive challenge at a time prevents silent overwrite in Approval UI (Codex P1-20).
	if len(b.challenges) >= 1 || len(b.challenges) >= b.maxPendingChallenges {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrTooManyPending
	}
	rec, exists := b.actions[proposal.ActionID]
	if !exists || rec.state != actionPending {
		b.mu.Unlock()
		return ApprovalPrompt{}, ErrDuplicateActionID
	}
	ch.principalInstGen = rec.principalInstanceGen
	rec.challengeID = ch.challengeID
	b.actions[proposal.ActionID] = rec
	b.challenges[ch.challengeID] = ch
	b.challengeSeq++
	b.recordActionVisualLocked("pending_approval", ch.epoch, ch.proposal, &target.Window, target.Layout, "Pending")

	langFn := b.currentLangFn
	modeFn := b.currentSafetyModeFn
	activeTier := ApprovalTierStandard
	if b.approvalPolicy != nil {
		activeTier = b.approvalPolicy.Tier()
	}
	b.mu.Unlock()

	sensitiveTarget := target.TargetControlSensitive || target.Window.IsSecureInput || target.Window.SensitiveApp || privacy.DefaultPolicy().ClassifyWindow(target.Window).HardFloor
	typedEcho := ch.proposal.Action.Text
	if sensitiveTarget {
		typedEcho = "<redacted>"
	}
	reqScroll := len(typedEcho) > 240
	targetX, targetY, hasTarget := approvalPromptTargetPoint(ch.proposal.Action, layout, b.physicalCoords)
	var lang string
	if langFn != nil {
		lang = strings.TrimSpace(langFn())
	}
	currentSafetyMode := safetyModeFromApprovalTier(activeTier)
	if modeFn != nil {
		if m := strings.TrimSpace(modeFn()); m != "" {
			currentSafetyMode = m
		}
	}
	proposerNote := ""
	if note := strings.TrimSpace(telemetry.RedactString(ch.proposal.Action.Summary)); note != "" {
		proposerNote = truncateUTF8Runes(note, 120, 360)
	}

	return ApprovalPrompt{
		ChallengeID:          ch.challengeID,
		ChallengeNonce:       ch.challengeNonce,
		SessionID:            ch.sessionID,
		Epoch:                ch.epoch,
		PrincipalID:          ch.principalID,
		PrincipalRole:        ch.principalRole,
		ActionID:             ch.actionID,
		ActionDigest:         ch.actionDigest,
		ActionKind:           ch.proposal.Action.Kind,
		ActionTarget:         formatApprovalActionTarget(ch.proposal.Action),
		ProposerNote:         proposerNote,
		TargetWindowID:       target.Window.WindowID,
		TargetAppID:          target.Window.AppID,
		TargetTitle:          target.Window.Title,
		TargetX:              targetX,
		TargetY:              targetY,
		HasTarget:            hasTarget,
		PolicyRevision:       ch.policyRevision,
		EffectiveRisk:        ch.effectiveRisk,
		NeedsHand:            ch.needsHand,
		TypedEcho:            typedEcho,
		SensitiveRedacted:    sensitiveTarget,
		RequireScrollConfirm: reqScroll,
		Summary:              canonicalApprovalSummary(ch.proposal.Action, target.Window),
		Lang:                 lang,
		CurrentSafetyMode:    currentSafetyMode,
		ExpiresAt:            expiresAt.UTC(),
	}, nil
}

func isLockscreenWindow(win domain.WindowIdentity) bool {
	return domain.IsOSLockscreenWindow(win)
}

func isDesktopPseudoWindow(win domain.WindowIdentity) bool {
	return win.WindowID == "desktop" &&
		win.PID == 0 &&
		win.ProcessStartUnixNano == 0 &&
		win.Integrity == domain.IntegrityMedium
}

func isWaylandDesktopIdentity(win domain.WindowIdentity) bool {
	return win.WindowID == "wayland-desktop" &&
		win.AppID == "wayland-compositor" &&
		win.PID == 0 &&
		win.ProcessStartUnixNano == 0
}

func isWaylandDesktopPseudoWindow(win domain.WindowIdentity) bool {
	return isWaylandDesktopIdentity(win) &&
		win.Integrity == domain.IntegrityMedium &&
		win.Bounds.Valid()
}

func tileDesktopBounds(tile domain.DisplayTransform, physicalSpace bool) domain.Rect {
	if physicalSpace {
		if tile.PhysicalBounds.Valid() {
			return tile.PhysicalBounds
		}
		return tile.LogicalBounds
	}
	if tile.LogicalBounds.Valid() {
		return tile.LogicalBounds
	}
	return tile.PhysicalBounds
}

func anyDisplayTileContainsPoint(tiles []domain.DisplayTransform, pt domain.Point, physicalSpace bool) bool {
	for _, tile := range tiles {
		if tile.ContainsDesktopPoint(pt, physicalSpace) {
			return true
		}
	}
	return false
}

func resolveWaylandDesktopScrollCenter(winBounds domain.Rect, displayID string, tiles []domain.DisplayTransform, physicalSpace bool) (domain.Point, bool) {
	displayID = strings.TrimSpace(displayID)
	if displayID != "" {
		for _, tile := range tiles {
			if strings.TrimSpace(tile.DisplayID) == displayID {
				if r := tileDesktopBounds(tile, physicalSpace); r.Valid() {
					return domain.Point{X: r.X + r.Width/2, Y: r.Y + r.Height/2}, true
				}
			}
		}
		return domain.Point{}, false
	}
	if len(tiles) > 0 {
		var firstValid domain.Rect
		for _, tile := range tiles {
			r := tileDesktopBounds(tile, physicalSpace)
			if !r.Valid() {
				continue
			}
			if tile.IsPrimaryActive {
				return domain.Point{X: r.X + r.Width/2, Y: r.Y + r.Height/2}, true
			}
			if !firstValid.Valid() {
				firstValid = r
			}
		}
		if firstValid.Valid() {
			return domain.Point{X: firstValid.X + firstValid.Width/2, Y: firstValid.Y + firstValid.Height/2}, true
		}
		return domain.Point{}, false
	}
	if winBounds.Valid() {
		return domain.Point{X: winBounds.X + winBounds.Width/2, Y: winBounds.Y + winBounds.Height/2}, true
	}
	return domain.Point{}, false
}

func isDesktopAllowedAction(act domain.Action) bool {
	switch act.Kind {
	case domain.ActionOpenApp, domain.ActionOpenURL:
		return true
	case domain.ActionHotkey:
		return isDesktopLauncherHotkey(act)
	default:
		return false
	}
}

// isDesktopLauncherHotkey restricts ActionHotkey on the "desktop" (PID == 0) pseudo-target
// strictly to non-held canonical 2-key global OS launcher shortcuts.
func isDesktopLauncherHotkey(act domain.Action) bool {
	if act.Hold || len(act.Keys) != 2 {
		return false
	}
	k0 := strings.ToLower(strings.TrimSpace(act.Keys[0]))
	k1 := strings.ToLower(strings.TrimSpace(act.Keys[1]))
	if k0 == "" || k1 == "" || k0 == k1 {
		return false
	}

	const (
		modNone = iota
		modCmd
		modSuperWin
		modCtrl
		modAlt
	)
	var modKind int
	var prim string
	for _, k := range [2]string{k0, k1} {
		switch k {
		case "cmd", "command":
			if modKind != modNone {
				return false
			}
			modKind = modCmd
		case "meta", "super", "win", "windows":
			if modKind != modNone {
				return false
			}
			modKind = modSuperWin
		case "ctrl", "control":
			if modKind != modNone {
				return false
			}
			modKind = modCtrl
		case "alt", "option":
			if modKind != modNone {
				return false
			}
			modKind = modAlt
		case "space", "f2", "r", "s":
			if prim != "" {
				return false
			}
			prim = k
		default:
			return false
		}
	}
	if modKind == modNone || prim == "" {
		return false
	}
	switch prim {
	case "space":
		return modKind == modCmd || modKind == modSuperWin || modKind == modCtrl || modKind == modAlt
	case "f2":
		return modKind == modAlt
	case "r", "s":
		return runtime.GOOS != "darwin" && modKind == modSuperWin
	default:
		return false
	}
}

// LockdownModeEnabled reports the read-only host macOS Lockdown Mode diagnostic flag.
func (b *SafetyBroker) LockdownModeEnabled() bool {
	if b == nil {
		return false
	}
	return b.lockdownModeEnabled
}

func mapDesktopPointToFramePixel(p domain.ActionProposal, layout domain.CompositionLayout, bounds image.Rectangle, physicalSpace bool) (domain.Point, bool) {
	pt := p.Action.TargetPoint
	if !pt.Valid() || bounds.Empty() || layout.Validate() != nil {
		return domain.Point{}, false
	}
	inImage := func(mapped domain.Point) bool {
		return mapped.X >= float64(bounds.Min.X) && mapped.X < float64(bounds.Max.X) &&
			mapped.Y >= float64(bounds.Min.Y) && mapped.Y < float64(bounds.Max.Y)
	}
	if d := strings.TrimSpace(p.Action.DisplayID); d != "" {
		for _, tile := range layout.Tiles {
			if tile.DisplayID != d {
				continue
			}
			if !tile.ContainsDesktopPoint(pt, physicalSpace) {
				return domain.Point{}, false
			}
			mapped, err := layout.MapDesktopPointToModel(d, pt, physicalSpace)
			if err == nil && inImage(mapped) {
				return mapped, true
			}
			return domain.Point{}, false
		}
		return domain.Point{}, false
	}
	for _, tile := range layout.Tiles {
		if !tile.ContainsDesktopPoint(pt, physicalSpace) {
			continue
		}
		mapped, err := layout.MapDesktopPointToModel(tile.DisplayID, pt, physicalSpace)
		if err == nil && inImage(mapped) {
			return mapped, true
		}
	}
	return domain.Point{}, false
}

func safetyModeFromApprovalTier(tier ApprovalTier) string {
	switch tier {
	case ApprovalTierFullAuto:
		return "full_auto"
	case ApprovalTierRelaxedSafe:
		return "relaxed_safe"
	default:
		return "standard"
	}
}

func formatApprovalActionTarget(act domain.Action) string {
	var out string
	switch act.Kind {
	case domain.ActionOpenApp:
		out = strings.TrimSpace(act.Text)
	case domain.ActionOpenURL:
		if u, err := url.Parse(strings.TrimSpace(act.Text)); err == nil && u.Scheme != "" && u.Host != "" {
			if u.Path == "" || u.Path == "/" {
				out = u.Scheme + "://" + u.Host
			} else {
				out = u.Scheme + "://" + u.Host + "/*"
			}
		} else {
			out = "invalid-url"
		}
		if app := strings.TrimSpace(act.App); app != "" {
			out = fmt.Sprintf("%s (%s)", out, app)
		}
	case domain.ActionHotkey, domain.ActionPress:
		out = strings.Join(act.Keys, "+")
	case domain.ActionFocusWindow:
		out = strings.TrimSpace(act.TargetWindowID)
	case domain.ActionDrag:
		out = fmt.Sprintf("(%.0f, %.0f) -> (%.0f, %.0f)", act.TargetPoint.X, act.TargetPoint.Y, act.EndPoint.X, act.EndPoint.Y)
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		out = fmt.Sprintf("(%.0f, %.0f)", act.TargetPoint.X, act.TargetPoint.Y)
	}
	if act.Hold {
		if out != "" {
			out += " [HOLD]"
		} else {
			out = "[HOLD]"
		}
	}
	return out
}

// canonicalApprovalSummary generates a broker-authoritative action description from verified
// action parameters and target window identity so untrusted proposers cannot spoof approval copy (Codex P1-21).
func canonicalApprovalSummary(act domain.Action, target domain.WindowIdentity) string {
	appName := strings.TrimSpace(target.AppID)
	if appName == "" {
		appName = "active window"
	}
	var base string
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionMove:
		base = fmt.Sprintf("%s at (%.0f, %.0f) in %s", act.Kind, act.TargetPoint.X, act.TargetPoint.Y, appName)
	case domain.ActionDrag:
		base = fmt.Sprintf("drag (%.0f, %.0f)->(%.0f, %.0f) in %s", act.TargetPoint.X, act.TargetPoint.Y, act.EndPoint.X, act.EndPoint.Y, appName)
	case domain.ActionScroll:
		base = fmt.Sprintf("scroll (dx=%.0f, dy=%.0f) at (%.0f, %.0f) in %s", act.DeltaX, act.DeltaY, act.TargetPoint.X, act.TargetPoint.Y, appName)
	case domain.ActionHotkey, domain.ActionPress:
		base = fmt.Sprintf("%s [%s] in %s", act.Kind, strings.Join(act.Keys, "+"), appName)
	case domain.ActionText:
		// Never display raw typed text (could contain sensitive strings); display byte length only.
		base = fmt.Sprintf("type text (%d bytes) in %s", len(act.Text), appName)
	case domain.ActionOpenURL:
		// Never display path tokens, query params, fragments, or embedded tokens in approval summaries.
		redactedURL := "invalid-url"
		if u, err := url.Parse(act.Text); err == nil && u.Scheme != "" && u.Host != "" {
			if u.Path == "" || u.Path == "/" {
				redactedURL = u.Scheme + "://" + u.Host
			} else {
				redactedURL = u.Scheme + "://" + u.Host + "/*"
			}
		}
		if app := strings.TrimSpace(act.App); app != "" {
			base = fmt.Sprintf("open_url %s in %q", redactedURL, app)
		} else {
			base = fmt.Sprintf("open_url %s", redactedURL)
		}
	case domain.ActionOpenApp:
		base = fmt.Sprintf("open_app %q", act.Text)
	default:
		base = fmt.Sprintf("%s in %s", act.Kind, appName)
	}
	if act.Hold {
		base += " [HOLD]"
	}
	if note := strings.TrimSpace(telemetry.RedactString(act.Summary)); note != "" {
		note = truncateUTF8Runes(note, 80, 240)
		base += fmt.Sprintf(" (proposer note: %s)", note)
	}
	return base
}

// truncateUTF8Runes sanitizes invalid UTF-8 sequences and truncates safely at a UTF-8 rune
// boundary while enforcing a hard byte ceiling against oversized multi-byte inputs (v0.5.1 Batch 1.6).
func truncateUTF8Runes(s string, maxRunes, maxBytes int) string {
	clean := strings.ToValidUTF8(s, "")
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	runes := 0
	lastGood := 0
	truncated := false
	for idx, r := range clean {
		rLen := utf8.RuneLen(r)
		if runes+1 > maxRunes || idx+rLen > maxBytes {
			truncated = true
			break
		}
		runes++
		lastGood = idx + rLen
	}
	if !truncated {
		return clean
	}
	return clean[:lastGood] + "..."
}

// isTransientFocusMismatchErr identifies strictly transient focus-handoff errors right after the
// approval window dismisses (foreground briefly empty or still switching back to expected.Window).
// Hard security violations (sensitive app, secure input, elevated UIPI, self-pollution, or visual drift)
// NEVER retry and fail closed immediately.
func isTransientFocusMismatchErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "incomplete active window identity") ||
		strings.Contains(msg, "target window instance changed before dispatch") ||
		strings.Contains(msg, "active window does not match requested target window") ||
		strings.Contains(msg, "window_lock_focus_drifted")
}

func (b *SafetyBroker) waitForPostApprovalFocus(
	ctx context.Context,
	proposal domain.ActionProposal,
	expected *approvalTarget,
	policyRev, leaseGen uint64,
) error {
	waitCtx, waitCancel := context.WithTimeout(ctx, b.postApprovalFocusWait)
	b.cancelMu.Lock()
	if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
		b.cancelMu.Unlock()
		waitCancel()
		return ErrStaleEpoch
	}
	if active, _ := b.quiet.Active(); active {
		b.cancelMu.Unlock()
		waitCancel()
		return ErrQuietPeriodActive
	}
	b.inflightCancel = waitCancel
	b.inflightActionID = proposal.ActionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = true
	b.cancelMu.Unlock()
	defer func() {
		b.clearInflightCancel()
		waitCancel()
	}()

	isQuietNow := func() bool {
		if b.draining.Load() || b.stopping.Load() || !b.monitorHealthy.Load() || !b.epochs.IsValid(proposal.Epoch) {
			return false
		}
		active, _ := b.quiet.Active()
		return active
	}

	deferPixelDigest := expected != nil && expected.BeforeFrame != nil && isPointerPatchAction(proposal.Action.Kind)
	var lastErr error
	for {
		if err := b.checkGlobalGates(proposal); err != nil {
			return err
		}
		if policyRev != b.policyRevision.Load() {
			return ErrInvalidApproval
		}
		if err := waitCtx.Err(); err != nil {
			if isQuietNow() {
				return ErrQuietPeriodActive
			}
			if policyRev != b.policyRevision.Load() {
				return ErrInvalidApproval
			}
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("%w: %v", ErrTargetVerification, err)
		}
		_, err := b.verifyTargetWithOpts(waitCtx, proposal, expected, true, deferPixelDigest, nil)
		if err == nil {
			return nil
		}
		if isQuietNow() {
			return ErrQuietPeriodActive
		}
		if !isTransientFocusMismatchErr(err) {
			return err
		}
		lastErr = err
		timer := time.NewTimer(postApprovalPollInterval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if isQuietNow() {
				return ErrQuietPeriodActive
			}
			if policyRev != b.policyRevision.Load() {
				return ErrInvalidApproval
			}
			return lastErr
		case <-timer.C:
		}
	}
}

func (b *SafetyBroker) markLedgerDegraded() {
	var snapKeys, snapButtons map[string]uint64
	if b.ledger != nil {
		snapKeys, snapButtons = b.ledger.PendingTargets()
	}
	b.ledgerRetryMu.Lock()
	b.ledgerRetryKeys = snapKeys
	b.ledgerRetryButtons = snapButtons
	b.ledgerDegradedGen.Add(1)
	b.ledgerDegraded.Store(true)
	b.ledgerRetryMu.Unlock()
	b.scheduleLedgerRetry()
}

func (b *SafetyBroker) clearLedgerDegradedIfClean() {
	if b.ledger != nil && b.ledger.HasOwned() {
		return
	}
	b.ledgerRetryMu.Lock()
	b.ledgerRetryKeys = nil
	b.ledgerRetryButtons = nil
	b.ledgerDegraded.Store(false)
	b.ledgerRetryMu.Unlock()
}

func cloneTargetGenMap(src map[string]uint64) map[string]uint64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]uint64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (b *SafetyBroker) scheduleLedgerRetry() {
	if b.draining.Load() || b.lifecycleCtx == nil || b.lifecycleCtx.Err() != nil {
		return
	}
	if !b.ledgerRetryRunning.CompareAndSwap(false, true) {
		return
	}
	go b.runLedgerRetry()
}

func (b *SafetyBroker) runLedgerRetry() {
	for {
		genAtStart := b.ledgerDegradedGen.Load()
		backoffs := b.ledgerRetryBackoff
		if len(backoffs) == 0 {
			backoffs = []time.Duration{
				50 * time.Millisecond,
				200 * time.Millisecond,
				800 * time.Millisecond,
				2 * time.Second,
			}
		}
		cleared := false
		aborted := false
		for _, delay := range backoffs {
			if b.draining.Load() || b.lifecycleCtx.Err() != nil || !b.ledgerDegraded.Load() {
				aborted = true
				break
			}
			timer := time.NewTimer(delay)
			select {
			case <-b.lifecycleCtx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				aborted = true
			case <-timer.C:
			}
			if aborted {
				break
			}

			b.dispatchMu.Lock()
			if b.draining.Load() || b.lifecycleCtx.Err() != nil || !b.ledgerDegraded.Load() {
				b.dispatchMu.Unlock()
				aborted = true
				break
			}
			genBefore := b.ledgerDegradedGen.Load()
			b.ledgerRetryMu.Lock()
			snapKeys := cloneTargetGenMap(b.ledgerRetryKeys)
			snapButtons := cloneTargetGenMap(b.ledgerRetryButtons)
			b.ledgerRetryMu.Unlock()

			var retryErr error
			if len(snapKeys) == 0 && len(snapButtons) == 0 {
				retryErr = b.ledger.Persist()
			} else {
				retryErr = b.ledger.ReleaseTargetsIfGeneration(
					b.epochs.Current(),
					snapKeys,
					snapButtons,
					b.executor.ReleaseKey,
					b.executor.ReleaseButton,
				)
			}
			if retryErr == nil && !b.ledger.HasOwned() {
				b.ledgerRetryMu.Lock()
				if b.ledgerDegradedGen.Load() == genBefore {
					b.ledgerRetryKeys = nil
					b.ledgerRetryButtons = nil
					b.ledgerDegraded.Store(false)
					cleared = true
				}
				b.ledgerRetryMu.Unlock()
				if cleared {
					b.dispatchMu.Unlock()
					break
				}
			}
			b.dispatchMu.Unlock()
		}

		b.ledgerRetryRunning.Store(false)
		if !cleared && !aborted &&
			!b.draining.Load() && b.lifecycleCtx.Err() == nil &&
			b.ledgerDegraded.Load() && b.ledgerDegradedGen.Load() != genAtStart &&
			b.ledgerRetryRunning.CompareAndSwap(false, true) {
			continue
		}
		return
	}
}

func (b *SafetyBroker) pruneExpiredChallengesLocked(now time.Time) autoLeaseReleaseCandidate {
	hadAny := len(b.challenges) > 0
	autoOwnerID := b.writeOwnerID
	autoInstGen := b.writeOwnerInstGen
	autoLeaseGen := b.leaseGen
	touchedAuto := false
	for id, ch := range b.challenges {
		if now.After(ch.expiresAt) || !b.epochs.IsValid(ch.epoch) || ch.policyRevision != b.policyRevision.Load() {
			reason := "approval challenge expired"
			if !b.epochs.IsValid(ch.epoch) {
				reason = "execution epoch revoked"
			} else if ch.policyRevision != b.policyRevision.Load() {
				reason = "policy revision changed"
			}
			if b.writeOwnerAutoScoped && !b.writeOwnerDisconnecting &&
				ch.principalID == autoOwnerID && ch.principalInstGen == autoInstGen && ch.leaseGen == autoLeaseGen {
				touchedAuto = true
			}
			b.finishPendingActionWithReasonLocked(ch.actionID, domain.OutcomeRejected, reason)
			if now.After(ch.expiresAt) || ch.policyRevision != b.policyRevision.Load() {
				b.recordActionVisualDeniedLocked(ch.epoch, ch.proposal, &ch.target.Window, ch.target.Layout)
			}
			delete(b.challenges, id)
		}
	}
	if hadAny && len(b.challenges) == 0 && b.onChallengesEmpty != nil {
		seq := b.challengeSeq
		go b.notifyChallengesEmptyIfStillEmpty(seq)
	}
	if touchedAuto {
		return b.autoLeaseReleaseCandidateLocked(autoOwnerID, autoInstGen, autoLeaseGen)
	}
	return autoLeaseReleaseCandidate{}
}

func (b *SafetyBroker) finishPendingActionLocked(actionID string, outcome domain.Outcome) {
	b.finishPendingActionWithReasonLocked(actionID, outcome, "")
}

func (b *SafetyBroker) finishPendingActionWithReasonLocked(actionID string, outcome domain.Outcome, reason string) {
	b.finishPendingActionWithCodeLocked(actionID, outcome, reason, classifyBrokerReason(reason), 0)
}

func (b *SafetyBroker) finishPendingActionWithCodeLocked(actionID string, outcome domain.Outcome, reason, errorCode string, retryAfterMs int64) {
	if rec, ok := b.actions[actionID]; ok && rec.state == actionPending {
		rec.state = actionFinished
		rec.outcome = outcome
		rec.reason = sanitizeActionReason(reason)
		if errorCode == "" || errorCode == domain.ErrCodeApprovalExpired {
			if reasonCode := classifyBrokerReason(reason); reasonCode != "" {
				errorCode = reasonCode
			}
		}
		if retryAfterMs < 0 {
			retryAfterMs = 0
		}
		rec.errorCode = errorCode
		rec.retryAfterMs = retryAfterMs
		b.actions[actionID] = rec
	}
}

func (b *SafetyBroker) ensureActionCapacityLocked() bool {
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	activeLeaseGen := uint64(0)
	if b.writeOwnerID != "" && !b.writeOwnerDisconnecting {
		activeLeaseGen = b.leaseGen
	}
	// Pass 1: evict finished non-irreversible Rejected/Failed records from inactive lease generations first,
	// retaining active-lease finished records for MsgActionResult polling.
	for id, rec := range b.actions {
		if rec.leaseGen != activeLeaseGen && rec.state == actionFinished && !rec.irreversible &&
			(rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed) {
			delete(b.actions, id)
			if len(b.actions) < b.maxTrackedActions {
				return true
			}
		}
	}
	// Pass 2: evict oldest finished non-irreversible OutcomeVerified/OutcomeSubmitted records from
	// inactive lease generations before touching the active lease generation.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.leaseGen != activeLeaseGen && rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeVerified || rec.outcome == domain.OutcomeSubmitted) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	// Pass 3: fallback to oldest finished non-irreversible Rejected/Failed records in the active lease generation.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeRejected || rec.outcome == domain.OutcomeFailed) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	if len(b.actions) < b.maxTrackedActions {
		return true
	}
	// Pass 4: evict oldest finished non-irreversible OutcomeVerified/OutcomeSubmitted records so
	// long-running single-lease brokers do not suffer permanent capacity DoS (ZCode #10), while
	// NEVER evicting pending, dispatching, OutcomeUnknown, or irreversible records.
	for len(b.actions) >= b.maxTrackedActions {
		oldestID := ""
		var oldestAt time.Time
		for id, rec := range b.actions {
			if rec.state == actionFinished && !rec.irreversible &&
				(rec.outcome == domain.OutcomeVerified || rec.outcome == domain.OutcomeSubmitted) {
				if oldestID == "" || rec.recordedAt.Before(oldestAt) {
					oldestID = id
					oldestAt = rec.recordedAt
				}
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.actions, oldestID)
	}
	return len(b.actions) < b.maxTrackedActions
}

func (b *SafetyBroker) setInflightCancel(actionID string, leaseGen uint64, cancel context.CancelFunc) {
	b.cancelMu.Lock()
	b.inflightCancel = cancel
	b.inflightActionID = actionID
	b.inflightLeaseGen = leaseGen
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
}

func (b *SafetyBroker) clearInflightCancel() {
	b.cancelMu.Lock()
	b.inflightCancel = nil
	b.inflightActionID = ""
	b.inflightLeaseGen = 0
	b.inflightIsVerify = false
	b.cancelMu.Unlock()
}

// HasActiveWork reports whether SafetyBroker currently holds any active or pending action,
// pending approval challenge, active write lease, or owned InputLedger entry.
func (b *SafetyBroker) HasActiveWork() bool {
	if b == nil {
		return false
	}
	b.cancelMu.Lock()
	hasInflight := b.inflightCancel != nil
	b.cancelMu.Unlock()
	if hasInflight {
		return true
	}
	b.mu.Lock()
	active := b.writeOwnerID != "" || len(b.challenges) > 0 || b.hasActiveActionLocked()
	b.mu.Unlock()
	if active {
		return true
	}
	return b.ledger != nil && b.ledger.HasOwned()
}

func (b *SafetyBroker) hasActiveActionLocked() bool {
	for _, rec := range b.actions {
		if rec.state == actionPending || rec.state == actionDispatching {
			return true
		}
	}
	return false
}

func (b *SafetyBroker) cancelInflight() bool {
	b.cancelMu.Lock()
	cancel := b.inflightCancel
	b.cancelMu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func (b *SafetyBroker) rejected(proposal domain.ActionProposal, reason string) domain.ActionResult {
	return b.rejectedWithCode(proposal, reason, classifyBrokerReason(reason), 0)
}

func (b *SafetyBroker) rejectedWithError(proposal domain.ActionProposal, reason string, err error) domain.ActionResult {
	code, retryMs := b.classifyErrorWithReason(reason, err)
	return b.rejectedWithCode(proposal, reason, code, retryMs)
}

func (b *SafetyBroker) classifyErrorWithReason(reason string, err error) (code string, retryAfterMs int64) {
	if errors.Is(err, ErrInvalidApproval) {
		if reasonCode := classifyBrokerReason(reason); reasonCode != "" {
			return reasonCode, 0
		}
	}
	code, retryMs := b.classifyError(err)
	if code == "" {
		code = classifyBrokerReason(reason)
	}
	return code, retryMs
}

func (b *SafetyBroker) rejectedWithCode(proposal domain.ActionProposal, reason, code string, retryAfterMs int64) domain.ActionResult {
	if retryAfterMs < 0 {
		retryAfterMs = 0
	}
	return domain.ActionResult{
		ActionID:     proposal.ActionID,
		Epoch:        proposal.Epoch,
		Outcome:      domain.OutcomeRejected,
		Reason:       reason,
		ErrorCode:    code,
		RetryAfterMs: retryAfterMs,
	}
}

func (b *SafetyBroker) classifyError(err error) (code string, retryAfterMs int64) {
	if err == nil {
		return "", 0
	}
	if errors.Is(err, ErrNoWriteLease) && b != nil && b.readOnlyLocked.Load() {
		return domain.ErrCodeReadOnlyMode, 0
	}
	var quietRem time.Duration
	if errors.Is(err, ErrQuietPeriodActive) && b != nil {
		quietRem = b.QuietRemaining()
	}
	return classifyBrokerError(err, quietRem)
}

func classifyBrokerError(err error, quietRem time.Duration) (code string, retryAfterMs int64) {
	if err == nil {
		return "", 0
	}
	var re *ipc.RemoteError
	if errors.As(err, &re) && re != nil && re.Code != "" {
		retryMs := re.RetryAfterMs
		if retryMs < 0 {
			retryMs = 0
		}
		return re.Code, retryMs
	}
	switch {
	case errors.Is(err, ErrQuietPeriodActive):
		var ms int64
		if quietRem > 0 {
			ms = quietRem.Milliseconds()
			if ms <= 0 {
				ms = 1
			}
		}
		return domain.ErrCodeTakeoverQuietPeriod, ms
	case errors.Is(err, ErrObserveTokenUnknown),
		errors.Is(err, ErrObserveTokenUsed),
		errors.Is(err, ErrObserveTokenExpired),
		errors.Is(err, ErrObserveTokenStale),
		errors.Is(err, ErrStaleEpoch),
		errors.Is(err, ErrDeadlineExpired):
		return domain.ErrCodeObservationStale, 0
	case errors.Is(err, ErrWindowLockActionOutsideScope),
		errors.Is(err, ErrWindowLockFocusDrifted):
		return domain.ErrCodeTargetOutsideBounds, 0
	case errors.Is(err, ErrTargetVerification):
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "outside") || strings.Contains(msg, "out of bounds") || strings.Contains(msg, "not in authorized layout") {
			return domain.ErrCodeTargetOutsideBounds, 0
		}
		return domain.ErrCodeObservationStale, 0
	case errors.Is(err, ErrWriteLeaseConflict):
		return domain.ErrCodeWriteLeaseBusy, 0
	case errors.Is(err, ErrApprovalSinkMissing),
		errors.Is(err, ipc.ErrApprovalUnavailable):
		return domain.ErrCodeApprovalChannelUnavail, 0
	case errors.Is(err, ErrInvalidApproval):
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "policy revision changed") || strings.Contains(msg, "epoch revoked") {
			return domain.ErrCodeObservationStale, 0
		}
		return domain.ErrCodeApprovalExpired, 0
	case errors.Is(err, ErrObserveTokenRedacted),
		errors.Is(err, privacy.ErrCaptureBlockedSensitive),
		errors.Is(err, privacy.ErrSelfPollutedCapture):
		return domain.ErrCodeSensitiveSurfaceRedacted, 0
	case errors.Is(err, ErrLedgerDegraded):
		return domain.ErrCodeLedgerDegraded, 0
	default:
		return "", 0
	}
}

func classifyBrokerReason(reason string) string {
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "rejected by user in approval window"):
		return domain.ErrCodeApprovalDenied
	case strings.HasPrefix(lower, "switched to read-only mode"):
		return domain.ErrCodeReadOnlyMode
	case strings.Contains(lower, "approval challenge expired"):
		return domain.ErrCodeApprovalExpired
	case strings.Contains(lower, "approval push delivery failed"),
		strings.Contains(lower, "approval subscriber disconnected"),
		strings.Contains(lower, "ipc server unavailable"):
		return domain.ErrCodeApprovalChannelUnavail
	case strings.Contains(lower, "policy revision changed"),
		strings.Contains(lower, "epoch revoked"),
		strings.Contains(lower, "broker takeover revoked"):
		return domain.ErrCodeObservationStale
	default:
		return ""
	}
}

func isDisplayBoundPointerAction(act domain.Action) bool {
	switch act.Kind {
	case domain.ActionMove, domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag:
		return act.TargetPoint.Valid()
	case domain.ActionScroll:
		return !act.CoordinateLess && act.TargetPoint.Valid()
	default:
		return false
	}
}

func normalizedClickDisplayID(proposal domain.ActionProposal, obs domain.ObservationSnapshot, physicalCoords bool) string {
	pt := proposal.Action.TargetPoint
	declared := strings.TrimSpace(proposal.Action.DisplayID)
	if len(obs.Layout.Tiles) > 0 {
		// Resolve ownership strictly against the tile containing TargetPoint in the platform's
		// authoritative coordinate space (physical on Windows, logical on macOS/Linux) so empty
		// vs explicit DisplayID calls on mixed-DPI displays cannot bypass repeatClickGuard.
		if declared != "" {
			for _, tile := range obs.Layout.Tiles {
				if strings.TrimSpace(tile.DisplayID) == declared && tile.ContainsDesktopPoint(pt, physicalCoords) {
					return declared
				}
			}
		}
		for _, tile := range obs.Layout.Tiles {
			if tile.ContainsDesktopPoint(pt, physicalCoords) {
				return strings.TrimSpace(tile.DisplayID)
			}
		}
		if declared != "" {
			return declared
		}
		if len(obs.Layout.Tiles) == 1 {
			return strings.TrimSpace(obs.Layout.Tiles[0].DisplayID)
		}
		return ""
	}
	return declared
}

func approvalPromptTargetPoint(act domain.Action, layout domain.CompositionLayout, physicalCoords bool) (float64, float64, bool) {
	switch act.Kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
		domain.ActionDrag, domain.ActionScroll, domain.ActionMove:
		if !act.TargetPoint.Valid() {
			return 0, 0, false
		}
		pt := act.TargetPoint
		if physicalCoords && len(layout.Tiles) > 0 {
			declared := strings.TrimSpace(act.DisplayID)
			var matched *domain.DisplayTransform
			if declared != "" {
				for i := range layout.Tiles {
					if strings.TrimSpace(layout.Tiles[i].DisplayID) == declared && layout.Tiles[i].ContainsDesktopPoint(pt, true) {
						matched = &layout.Tiles[i]
						break
					}
				}
			}
			if matched == nil {
				for i := range layout.Tiles {
					if layout.Tiles[i].ContainsDesktopPoint(pt, true) {
						matched = &layout.Tiles[i]
						break
					}
				}
			}
			if matched != nil {
				if matched.LogicalBounds.Valid() && matched.PhysicalBounds.Valid() {
					lx := matched.LogicalBounds.X + (pt.X-matched.PhysicalBounds.X)*(matched.LogicalBounds.Width/matched.PhysicalBounds.Width)
					ly := matched.LogicalBounds.Y + (pt.Y-matched.PhysicalBounds.Y)*(matched.LogicalBounds.Height/matched.PhysicalBounds.Height)
					lp := domain.Point{X: lx, Y: ly}
					if lp.Valid() {
						return lp.X, lp.Y, true
					}
				} else if matched.ScaleFactor > 0 && !math.IsNaN(matched.ScaleFactor) && !math.IsInf(matched.ScaleFactor, 0) {
					lp := domain.Point{X: pt.X / matched.ScaleFactor, Y: pt.Y / matched.ScaleFactor}
					if lp.Valid() {
						return lp.X, lp.Y, true
					}
				}
			}
		}
		return pt.X, pt.Y, true
	}
	return 0, 0, false
}

func isRepeatClickGuardAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick:
		return true
	default:
		return false
	}
}

func (b *SafetyBroker) pruneExpiredClicksLocked(now time.Time) {
	if len(b.recentClicks) == 0 {
		return
	}
	dst := b.recentClicks[:0]
	for _, rec := range b.recentClicks {
		if rec.DispatchedAt.IsZero() {
			continue
		}
		if now.Sub(rec.DispatchedAt) > repeatClickHistoryTTL {
			continue
		}
		dst = append(dst, rec)
	}
	clear(b.recentClicks[len(dst):])
	b.recentClicks = dst
}

// shouldEscalateRepeatClick checks whether a click action (ActionClick, ActionDoubleClick, or
// ActionRightClick) repeats within 12px of any recent committed/unknown click within TTL in the
// same (SessionID, Epoch, DisplayID, TargetWindowID) while either the broker-authoritative visual
// digest changed OR the observation is not strictly newer than the previous dispatch.
// L3 physically-pointer-approved actions are exempt.
// Caller must hold dispatchMu (lock order: dispatchMu -> mu).
func (b *SafetyBroker) shouldEscalateRepeatClick(proposal domain.ActionProposal, obs domain.ObservationSnapshot, l3HumanApproved bool) bool {
	tier := b.ApprovalTier()
	if tier == ApprovalTierFullAuto || !isRepeatClickGuardAction(proposal.Action.Kind) || l3HumanApproved {
		return false
	}
	winID := resolvedTargetWindow(proposal, obs).WindowID
	displayID := normalizedClickDisplayID(proposal, obs, b.physicalCoords)
	now := b.nowFn()

	b.mu.Lock()
	b.pruneExpiredClicksLocked(now)
	var matched *lastClickRecord
	for i := len(b.recentClicks) - 1; i >= 0; i-- {
		rec := &b.recentClicks[i]
		if rec.SessionID != proposal.SessionID || rec.Epoch != proposal.Epoch {
			continue
		}
		if rec.TargetWindowID != winID || rec.DisplayID != displayID {
			continue
		}
		if rec.Outcome != domain.OutcomeSubmitted && rec.Outcome != domain.OutcomeVerified && rec.Outcome != domain.OutcomeUnknown {
			continue
		}
		if math.Hypot(proposal.Action.TargetPoint.X-rec.X, proposal.Action.TargetPoint.Y-rec.Y) > repeatClickGuardRadiusPx {
			continue
		}
		cp := *rec
		matched = &cp
		break
	}
	b.mu.Unlock()
	if matched == nil {
		return false
	}
	if !obs.CapturedAt.After(matched.DispatchedAt) {
		return true
	}
	if obs.TargetRegionDigest == matched.RegionDigest {
		return false
	}
	if tier == ApprovalTierRelaxedSafe &&
		proposal.ObservedTargetGrid != "" &&
		proposal.ObservedAtUnixNano > matched.DispatchedAt.UTC().UnixNano() &&
		proposal.ObservedAtUnixNano <= obs.CapturedAt.Add(50*time.Millisecond).UTC().UnixNano() &&
		proposal.ObservedAtUnixNano <= now.Add(500*time.Millisecond).UTC().UnixNano() &&
		!obs.ActiveWindow.SensitiveApp && !obs.ActiveWindow.IsSecureInput && len(obs.SensitiveRects) == 0 {
		if liveGrid := computeProposalObservedGrid(proposal, obs, b.physicalCoords); liveGrid != "" &&
			privacy.ObservedTargetGridMatches(proposal.ObservedTargetGrid, liveGrid) {
			return false
		}
	}
	return true
}

func computeProposalObservedGrid(proposal domain.ActionProposal, obs domain.ObservationSnapshot, physicalCoords bool) string {
	if len(obs.EncodedJPEG) == 0 || !proposal.Action.TargetPoint.Valid() {
		return ""
	}
	img := decodePatchJPEG(obs.EncodedJPEG)
	if img == nil {
		return ""
	}
	bounds := img.Bounds()
	var targetPx domain.Point
	displayID := strings.TrimSpace(proposal.Action.DisplayID)
	if len(obs.Layout.Tiles) > 0 {
		if obs.Layout.Validate() != nil {
			return ""
		}
		found := false
		if displayID != "" {
			for _, tile := range obs.Layout.Tiles {
				if strings.TrimSpace(tile.DisplayID) != displayID {
					continue
				}
				if !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, physicalCoords) {
					return ""
				}
				mapped, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, proposal.Action.TargetPoint, physicalCoords)
				if err != nil {
					return ""
				}
				targetPx = mapped
				displayID = strings.TrimSpace(tile.DisplayID)
				found = true
				break
			}
		} else {
			for _, tile := range obs.Layout.Tiles {
				if !tile.ContainsDesktopPoint(proposal.Action.TargetPoint, physicalCoords) {
					continue
				}
				mapped, err := obs.Layout.MapDesktopPointToModel(tile.DisplayID, proposal.Action.TargetPoint, physicalCoords)
				if err != nil {
					return ""
				}
				targetPx = mapped
				displayID = strings.TrimSpace(tile.DisplayID)
				found = true
				break
			}
		}
		if !found {
			return ""
		}
	} else {
		targetPx = proposal.Action.TargetPoint
	}
	if targetPx.X < float64(bounds.Min.X) || targetPx.X >= float64(bounds.Max.X) ||
		targetPx.Y < float64(bounds.Min.Y) || targetPx.Y >= float64(bounds.Max.Y) {
		return ""
	}
	return privacy.ComputeObservedTargetGrid(img, displayID, resolvedTargetWindow(proposal, obs), targetPx, 48)
}

// recordClickOutcome conservatively updates the bounded recentClicks ring only for submitted,
// verified, or unknown click/double-click/right-click outcomes. Failed/rejected/cancelled attempts
// never overwrite prior records. Caller must hold dispatchMu (lock order: dispatchMu -> mu).
func (b *SafetyBroker) recordClickOutcome(proposal domain.ActionProposal, obs domain.ObservationSnapshot, dispatchedAt time.Time, outcome domain.Outcome) {
	if !isRepeatClickGuardAction(proposal.Action.Kind) {
		return
	}
	if outcome != domain.OutcomeSubmitted && outcome != domain.OutcomeVerified && outcome != domain.OutcomeUnknown {
		return
	}
	rec := lastClickRecord{
		SessionID:      proposal.SessionID,
		Epoch:          proposal.Epoch,
		DisplayID:      normalizedClickDisplayID(proposal, obs, b.physicalCoords),
		TargetWindowID: resolvedTargetWindow(proposal, obs).WindowID,
		X:              proposal.Action.TargetPoint.X,
		Y:              proposal.Action.TargetPoint.Y,
		RegionDigest:   obs.TargetRegionDigest,
		DispatchedAt:   dispatchedAt,
		Outcome:        outcome,
	}
	b.mu.Lock()
	b.pruneExpiredClicksLocked(b.nowFn())
	// Replace an existing entry at the exact same scope and coordinate so repeated taps on one
	// unchanged control do not evict records of other controls.
	dst := b.recentClicks[:0]
	for _, existing := range b.recentClicks {
		if existing.SessionID == rec.SessionID &&
			existing.Epoch == rec.Epoch &&
			existing.DisplayID == rec.DisplayID &&
			existing.TargetWindowID == rec.TargetWindowID &&
			existing.X == rec.X &&
			existing.Y == rec.Y {
			continue
		}
		dst = append(dst, existing)
	}
	clear(b.recentClicks[len(dst):])
	b.recentClicks = dst
	if len(b.recentClicks) >= repeatClickHistoryCap {
		drop := len(b.recentClicks) - repeatClickHistoryCap + 1
		copy(b.recentClicks, b.recentClicks[drop:])
		clear(b.recentClicks[len(b.recentClicks)-drop:])
		b.recentClicks = b.recentClicks[:len(b.recentClicks)-drop]
	}
	b.recentClicks = append(b.recentClicks, rec)
	b.mu.Unlock()
}

func isPointerPatchAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick, domain.ActionDrag:
		return true
	default:
		return false
	}
}

func validWriterRole(role domain.PrincipalRole) bool {
	switch role {
	case domain.RoleRuntime, domain.RoleMCP:
		return true
	default:
		// RoleUI (read-only cmd/dive), RoleApproval, and RoleSupervisor NEVER hold write leases (ADR-0003).
		return false
	}
}

func cloneLayout(l domain.CompositionLayout) domain.CompositionLayout {
	l.Tiles = slices.Clone(l.Tiles)
	return l
}

func cloneProposal(p domain.ActionProposal) domain.ActionProposal {
	p.Action.Keys = slices.Clone(p.Action.Keys)
	p.Action.Waypoints = slices.Clone(p.Action.Waypoints)
	return p
}

func finiteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func resolvedTargetWindow(proposal domain.ActionProposal, obs domain.ObservationSnapshot) domain.WindowIdentity {
	if proposal.Action.Kind == domain.ActionFocusWindow && obs.FocusTargetWindow != nil {
		return *obs.FocusTargetWindow
	}
	return obs.ActiveWindow
}

func validateActionSyntax(a domain.Action) error {
	if a.TargetPID != 0 {
		return fmt.Errorf("%w: proposer must not set target_pid", ErrUnsupportedAction)
	}
	if a.CoordinateLess {
		if a.Kind != domain.ActionScroll || a.TargetPoint.X != 0 || a.TargetPoint.Y != 0 {
			return fmt.Errorf("%w: coordinate_less is only valid for ActionScroll with zero target_point", ErrUnsupportedAction)
		}
	}
	if a.Kind == domain.ActionFocusWindow && strings.TrimSpace(a.TargetWindowID) == "" {
		return fmt.Errorf("%w: focus_window requires target_window_id", ErrUnsupportedAction)
	}
	if strings.TrimSpace(a.App) != "" {
		if a.Kind != domain.ActionOpenURL {
			return fmt.Errorf("%w: app field is only valid for open_url", ErrUnsupportedAction)
		}
		if _, err := domain.ValidateOpenURLBrowserTarget(a.App, runtime.GOOS); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.DisableBrowserInheritance {
		if a.Kind != domain.ActionOpenURL || strings.TrimSpace(a.App) != "" {
			return fmt.Errorf("%w: disable_browser_inheritance is only valid for open_url with empty app", ErrUnsupportedAction)
		}
	}
	if a.Kind == domain.ActionOpenURL {
		if _, err := domain.ValidateOpenURLTarget(a.Text); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.Kind == domain.ActionOpenApp {
		if _, _, err := domain.ValidateOpenAppTarget(a.Text); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
	}
	if a.WaitUntilMS != 0 {
		if a.Kind != domain.ActionWait || a.WaitUntilMS < 0 || a.WaitUntilMS > 86_400_000 {
			return fmt.Errorf("%w: wait_until_ms is only valid (0..86400000) for wait", ErrUnsupportedAction)
		}
	}
	if a.LeadMS < 0 || a.LeadMS > domain.MaxActionLeadMS {
		return fmt.Errorf("%w: lead_ms must be in 0..%d", ErrUnsupportedAction, domain.MaxActionLeadMS)
	}
	if a.Hold {
		switch a.Kind {
		case domain.ActionMove, domain.ActionClick, domain.ActionDrag, domain.ActionPress, domain.ActionHotkey:
		default:
			return fmt.Errorf("%w: hold=true is only valid for move, click, drag, press, or hotkey", ErrUnsupportedAction)
		}
	}
	if len(a.Waypoints) > 0 {
		if a.Kind != domain.ActionDrag {
			return fmt.Errorf("%w: waypoints are only valid for drag", ErrUnsupportedAction)
		}
		if len(a.Waypoints) > domain.MaxActionWaypoints {
			return fmt.Errorf("%w: too many waypoints (%d)", ErrUnsupportedAction, len(a.Waypoints))
		}
		for i, wp := range a.Waypoints {
			if !finiteFloat(wp.X) || !finiteFloat(wp.Y) {
				return fmt.Errorf("%w: non-finite waypoint[%d]", ErrUnsupportedAction, i)
			}
			if math.Abs(wp.X) > maxCoordAbs || math.Abs(wp.Y) > maxCoordAbs {
				return fmt.Errorf("%w: waypoint[%d] coordinate out of bounds", ErrUnsupportedAction, i)
			}
		}
	}
	if !finiteFloat(a.TargetPoint.X) || !finiteFloat(a.TargetPoint.Y) ||
		!finiteFloat(a.EndPoint.X) || !finiteFloat(a.EndPoint.Y) ||
		!finiteFloat(a.DeltaX) || !finiteFloat(a.DeltaY) {
		return fmt.Errorf("%w: non-finite numeric parameter", ErrUnsupportedAction)
	}
	if math.Abs(a.TargetPoint.X) > maxCoordAbs || math.Abs(a.TargetPoint.Y) > maxCoordAbs ||
		math.Abs(a.EndPoint.X) > maxCoordAbs || math.Abs(a.EndPoint.Y) > maxCoordAbs {
		return fmt.Errorf("%w: coordinate out of bounds", ErrUnsupportedAction)
	}
	if math.Abs(a.DeltaX) > maxScrollDelta || math.Abs(a.DeltaY) > maxScrollDelta {
		return fmt.Errorf("%w: scroll delta out of bounds", ErrUnsupportedAction)
	}
	if len(a.Keys) > maxActionKeys {
		return fmt.Errorf("%w: too many keys (%d)", ErrUnsupportedAction, len(a.Keys))
	}
	for _, k := range a.Keys {
		if !ValidKeyToken(k) {
			return fmt.Errorf("%w: invalid key token %q", ErrUnsupportedAction, k)
		}
	}
	if a.MouseButton != "" && !ValidMouseButton(a.MouseButton) {
		return fmt.Errorf("%w: invalid mouse button %q", ErrUnsupportedAction, a.MouseButton)
	}
	if a.Kind == domain.ActionDrag && a.MouseButton != "" && a.MouseButton != "left" {
		return fmt.Errorf("%w: drag only supports left mouse button (got %q)", ErrUnsupportedAction, a.MouseButton)
	}
	if len(a.Text) > maxActionTextBytes || !utf8.ValidString(a.Text) {
		return fmt.Errorf("%w: invalid text payload", ErrUnsupportedAction)
	}
	return nil
}

// minimumRisk computes the broker-authoritative risk floor and irreversibility baseline
// independent of client-declared hints.
func minimumRisk(a domain.Action) (domain.ActionRisk, bool, error) {
	switch a.Kind {
	case domain.ActionMove:
		if a.Hold || len(a.Keys) != 0 || a.MouseButton != "" {
			return domain.RiskL2Interactive, false, nil
		}
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionScroll, domain.ActionRelease, domain.ActionOpenURL:
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionOpenApp:
		_, highRiskShell, err := domain.ValidateOpenAppTarget(a.Text)
		if err != nil {
			return domain.RiskL3HighRisk, true, fmt.Errorf("%w: %v", ErrUnsupportedAction, err)
		}
		if highRiskShell {
			// Escalate to L3 isolated physical-pointer approval (irreversible=false so conservative mode prompts instead of outright rejecting).
			return domain.RiskL3HighRisk, false, nil
		}
		return domain.RiskL1LowImpact, false, nil
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionRightClick,
		domain.ActionDrag, domain.ActionText, domain.ActionPress,
		domain.ActionHotkey, domain.ActionFocusWindow:
		return domain.RiskL2Interactive, false, nil
	default:
		return domain.RiskL3HighRisk, true, fmt.Errorf("%w: unknown kind %q", ErrUnsupportedAction, a.Kind)
	}
}

type approvalDigestEnvelope struct {
	SessionID           string               `json:"session_id"`
	Epoch               uint64               `json:"epoch"`
	PrincipalID         string               `json:"principal_id"`
	PrincipalRole       domain.PrincipalRole `json:"principal_role"`
	ActionID            string               `json:"action_id"`
	ObservationID       string               `json:"observation_id"`
	PolicyRevision      uint64               `json:"policy_revision"`
	TargetWindowID      string               `json:"target_window_id"`
	TargetPID           int                  `json:"target_pid"`
	TargetProcStartNano int64                `json:"target_proc_start_nano"`
	DisplayRevision     uint64               `json:"display_revision"`
	TargetRevision      uint64               `json:"target_revision"`
	TargetRegionDigest  string               `json:"target_region_digest"`
	Action              domain.Action        `json:"action"`
}

func computeApprovalDigest(
	sessionID string,
	epoch uint64,
	principalID string,
	principalRole domain.PrincipalRole,
	actionID string,
	observationID string,
	policyRev uint64,
	target approvalTarget,
	act domain.Action,
) (string, error) {
	env := approvalDigestEnvelope{
		SessionID:           sessionID,
		Epoch:               epoch,
		PrincipalID:         principalID,
		PrincipalRole:       principalRole,
		ActionID:            actionID,
		ObservationID:       observationID,
		PolicyRevision:      policyRev,
		TargetWindowID:      target.Window.WindowID,
		TargetPID:           target.Window.PID,
		TargetProcStartNano: target.Window.ProcessStartUnixNano,
		DisplayRevision:     target.DisplayRevision,
		TargetRevision:      target.TargetRevision,
		TargetRegionDigest:  target.RegionDigest,
		Action:              act,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
