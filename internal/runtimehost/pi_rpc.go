//go:build !mas && !msstore

package runtimehost

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/ipc"
)

type cliBridgeTaskIDContextKey struct{}

// WithCLIBridgeTaskID attaches a task identifier to ctx so warm task-scoped CLI bridge pools
// (such as pi --mode rpc) reuse subprocesses strictly within that task and isolate across tasks.
func WithCLIBridgeTaskID(ctx context.Context, taskID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, cliBridgeTaskIDContextKey{}, strings.TrimSpace(taskID))
}

func cliBridgeTaskIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(cliBridgeTaskIDContextKey{}).(string)
	return strings.TrimSpace(v)
}

// PiRPCBridge invokes official `pi --mode rpc --no-tools --no-extensions --no-mcp --no-session`
// over JSONL stdio with MinimalChildEnv, 0500 empty workdir, and process-group kill.
type PiRPCBridge struct {
	BinaryPath string
	Timeout    time.Duration
	Deduper    *FrameDeduper
	TaskID     string
	probeCache *cliProbeCache
	pool       *piProcessPool
}

type piProbeCaps struct {
	ResolvedPath    string
	Version         string
	HasNoExtensions bool
	HasNoMCP        bool
	HasNoSession    bool
	HasModel        bool
}

type piPoolKey struct {
	taskID  string
	modelID string
}

type piSession struct {
	key        piPoolKey
	resolved   string
	mtime      int64
	size       int64
	hasBinKey  bool
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	reader     *bufio.Reader
	stderr     *lockedStderrBuffer
	cleanupDir func()
	nextID     uint64
	inUse      bool
	lastUsed   time.Time

	stateMu        sync.Mutex
	activeTurn     bool
	closeRequested bool
	turnCh         chan lineReadResult
	turnDone       chan struct{}
	turnCancel     context.CancelFunc

	stopReadCh   chan struct{}
	stopReadOnce sync.Once
	readerDone   chan struct{}
	closedCh     chan struct{}

	dead      atomic.Bool
	killOnce  sync.Once
	closeOnce sync.Once
}

func startPiSession(parentCtx context.Context, caps piProbeCaps, modelID string, key piPoolKey, binKey binaryProbeKey, hasBinKey bool) (*piSession, error) {
	workdir, cleanup, err := PrepareReadOnlyWorkdir()
	if err != nil {
		return nil, err
	}
	args := []string{"--mode", "rpc", "--no-tools", "--no-extensions", "--no-mcp"}
	if caps.HasNoSession {
		args = append(args, "--no-session")
	}
	if m := strings.TrimSpace(modelID); m != "" && caps.HasModel {
		args = append(args, "--model", m)
	}

	cmd := exec.CommandContext(parentCtx, caps.ResolvedPath, args...)
	configureIsolatedProcGroup(cmd)
	cmd.Dir = workdir
	cmd.Env = MinimalChildEnv(os.Environ())

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanup()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cleanup()
		return nil, err
	}
	stderr := &lockedStderrBuffer{max: 16 * 1024}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cleanup()
		return nil, err
	}
	s := &piSession{
		key:        key,
		resolved:   caps.ResolvedPath,
		mtime:      binKey.mtimeUnixNano,
		size:       binKey.sizeBytes,
		hasBinKey:  hasBinKey,
		cmd:        cmd,
		stdin:      stdin,
		reader:     bufio.NewReaderSize(stdout, 16*1024),
		stderr:     stderr,
		cleanupDir: cleanup,
		stopReadCh: make(chan struct{}),
		readerDone: make(chan struct{}),
		closedCh:   make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

const piAgentSettledDrainTimeout = 30 * time.Millisecond

type piRPCEvent struct {
	ID                    string `json:"id"`
	Type                  string `json:"type"`
	Status                string `json:"status"`
	StopReason            string `json:"stopReason"`
	Success               *bool  `json:"success"`
	Error                 string `json:"error"`
	WillRetry             bool   `json:"willRetry"`
	Aborted               bool   `json:"aborted"`
	Delta                 string `json:"delta"`
	Text                  string `json:"text"`
	AssistantMessageEvent struct {
		Type  string `json:"type"`
		Delta string `json:"delta"`
	} `json:"assistantMessageEvent"`
	Message struct {
		Role       string `json:"role"`
		StopReason string `json:"stopReason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	Data struct {
		Text        string `json:"text"`
		Reply       string `json:"reply"`
		Disposition string `json:"disposition"`
	} `json:"data"`
}

func isBenignIdlePiAgentSettled(line []byte) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil || len(fields) == 0 {
		return false
	}
	var evtType string
	rawType, ok := fields["type"]
	if !ok || json.Unmarshal(rawType, &evtType) != nil || evtType != "agent_settled" {
		return false
	}
	for k, rawVal := range fields {
		switch k {
		case "type":
		case "aborted":
			var aborted bool
			if err := json.Unmarshal(rawVal, &aborted); err != nil || aborted {
				return false
			}
		case "id":
			var id string
			if err := json.Unmarshal(rawVal, &id); err != nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validatePiTerminalEvent(evt piRPCEvent, stderr string) error {
	if evt.Success != nil && !*evt.Success {
		if strings.TrimSpace(evt.Error) != "" {
			return formatCLIBridgeErrorWithStderr("pi", fmt.Sprintf("cli-bridge pi %s error: %s", evt.Type, strings.TrimSpace(evt.Error)), stderr, nil)
		}
		return formatCLIBridgeErrorWithStderr("pi", fmt.Sprintf("cli-bridge pi %s reported failure", evt.Type), stderr, nil)
	}
	if strings.TrimSpace(evt.Error) != "" {
		return formatCLIBridgeErrorWithStderr("pi", fmt.Sprintf("cli-bridge pi %s error: %s", evt.Type, strings.TrimSpace(evt.Error)), stderr, nil)
	}
	switch strings.ToLower(strings.TrimSpace(evt.Status)) {
	case "", "ok", "completed", "complete", "done", "end_turn", "stop":
	default:
		return fmt.Errorf("cli-bridge pi %s ended with status %q", evt.Type, evt.Status)
	}
	stopReason := strings.ToLower(strings.TrimSpace(evt.StopReason))
	if stopReason == "" {
		stopReason = strings.ToLower(strings.TrimSpace(evt.Message.StopReason))
	}
	switch stopReason {
	case "", "stop", "end_turn", "completed":
	default:
		return fmt.Errorf("cli-bridge pi %s ended with stopReason %q", evt.Type, stopReason)
	}
	return nil
}

func (s *piSession) stderrText() string {
	if s == nil || s.stderr == nil {
		return ""
	}
	return s.stderr.String()
}

func (s *piSession) readLoop() {
	defer close(s.readerDone)
	for {
		line, err := readBoundedLine(s.reader, maxCLIOutputBytes)
		s.stateMu.Lock()
		ch := s.turnCh
		done := s.turnDone
		s.stateMu.Unlock()
		if err != nil {
			s.dead.Store(true)
			if ch != nil && done != nil {
				select {
				case ch <- lineReadResult{err: err}:
				case <-done:
				case <-s.stopReadCh:
				}
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		if ch == nil || done == nil {
			if isBenignIdlePiAgentSettled(line) {
				continue
			}
			// Unexpected unsolicited output while idle (or leftover frame from a prior turn):
			// mark dead so the next acquire discards this subprocess cleanly.
			s.dead.Store(true)
			return
		}
		select {
		case ch <- lineReadResult{line: line}:
		case <-done:
			if isBenignIdlePiAgentSettled(line) {
				continue
			}
			// Turn exited while this frame arrived: leftover frame; mark dead.
			s.dead.Store(true)
			return
		case <-s.stopReadCh:
			return
		}
	}
}

func (s *piSession) beginTurn(cancel context.CancelFunc) (<-chan lineReadResult, bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.dead.Load() || s.closeRequested {
		return nil, false
	}
	ch := make(chan lineReadResult)
	done := make(chan struct{})
	s.activeTurn = true
	s.turnCh = ch
	s.turnDone = done
	s.turnCancel = cancel
	return ch, true
}

func (s *piSession) endTurn() bool {
	s.stateMu.Lock()
	if s.turnDone != nil {
		close(s.turnDone)
		s.turnDone = nil
	}
	s.turnCh = nil
	s.turnCancel = nil
	s.activeTurn = false
	closeReq := s.closeRequested
	s.stateMu.Unlock()
	return closeReq
}

func (s *piSession) isCloseRequested() bool {
	s.stateMu.Lock()
	v := s.closeRequested
	s.stateMu.Unlock()
	return v
}

func (s *piSession) isDead() bool {
	return s.dead.Load() || s.isCloseRequested()
}

func (s *piSession) readLine(ctx context.Context, ch <-chan lineReadResult) ([]byte, error) {
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *piSession) matchesBinary(caps piProbeCaps, binKey binaryProbeKey, hasBinKey bool) bool {
	if s.resolved != caps.ResolvedPath {
		return false
	}
	if s.hasBinKey != hasBinKey {
		return false
	}
	if hasBinKey && (s.mtime != binKey.mtimeUnixNano || s.size != binKey.sizeBytes) {
		return false
	}
	return true
}

func (s *piSession) stopRead() {
	if s.stopReadCh != nil {
		s.stopReadOnce.Do(func() {
			close(s.stopReadCh)
		})
	}
}

func (s *piSession) killNow() {
	s.dead.Store(true)
	s.killOnce.Do(func() {
		killProcGroup(s.cmd)
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
	})
}

// requestClose kills the process group immediately to unblock any active read/write,
// and finalizes (Wait + cleanupDir) immediately only if no turn currently owns the session.
// When a turn is active, finalization is handed off to the owning turn's release/close path.
func (s *piSession) requestClose() {
	s.stateMu.Lock()
	s.closeRequested = true
	cancel := s.turnCancel
	active := s.activeTurn
	s.stateMu.Unlock()

	s.killNow()
	s.stopRead()
	if cancel != nil {
		cancel()
	}
	if !active {
		s.finalizeClose()
	}
}

// finalizeClose MUST only be called when no active turn is using s (or after requestClose sees !activeTurn).
// It waits for readLoop to finish BEFORE calling cmd.Wait() or cleanupDir().
func (s *piSession) finalizeClose() {
	s.closeOnce.Do(func() {
		s.killNow()
		s.stopRead()
		if s.readerDone != nil {
			<-s.readerDone
		}
		if s.cmd != nil {
			_ = s.cmd.Wait()
		}
		if s.cleanupDir != nil {
			s.cleanupDir()
		}
		if s.closedCh != nil {
			close(s.closedCh)
		}
	})
}

func (s *piSession) close() {
	s.requestClose()
}

type piProcessPool struct {
	poolCtx    context.Context
	poolCancel context.CancelFunc
	idleTTL    time.Duration
	nowFunc    func() time.Time

	mu            sync.Mutex
	closed        bool
	stopCh        chan struct{}
	reaperStarted bool
	reaperDone    chan struct{}
	sessions      map[piPoolKey]*piSession
	taskGen       map[string]uint64
}

const maxTrackedTaskGens = 512

func newPiProcessPool() *piProcessPool {
	ctx, cancel := context.WithCancel(context.Background())
	return &piProcessPool{
		poolCtx:    ctx,
		poolCancel: cancel,
		idleTTL:    defaultWarmPoolIdleTTL,
		nowFunc:    time.Now,
		stopCh:     make(chan struct{}),
		sessions:   make(map[piPoolKey]*piSession),
		taskGen:    make(map[string]uint64),
	}
}

func (p *piProcessPool) bumpTaskGenLocked(taskID string) {
	if taskID == "" {
		return
	}
	if p.taskGen == nil {
		p.taskGen = make(map[string]uint64)
	}
	if len(p.taskGen) >= maxTrackedTaskGens {
		if _, exists := p.taskGen[taskID]; !exists {
			// Keep map bounded without dropping active sessions; evict one arbitrary entry.
			for k := range p.taskGen {
				if k != taskID {
					delete(p.taskGen, k)
					break
				}
			}
		}
	}
	p.taskGen[taskID]++
}

func (p *piProcessPool) now() time.Time {
	if p != nil && p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *piProcessPool) ttl() time.Duration {
	if p != nil && p.idleTTL > 0 {
		return p.idleTTL
	}
	return defaultWarmPoolIdleTTL
}

func (p *piProcessPool) ensureReaperLocked() {
	if p.reaperStarted || p.closed {
		return
	}
	p.reaperStarted = true
	interval := p.ttl() / 3
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	done := make(chan struct{})
	p.reaperDone = done
	stopCh := p.stopCh
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-t.C:
				p.evictIdle()
			}
		}
	}()
}

func (p *piProcessPool) collectIdleLocked() []*piSession {
	now := p.now()
	ttl := p.ttl()
	var evicted []*piSession
	for k, s := range p.sessions {
		if !s.inUse && (s.isDead() || now.Sub(s.lastUsed) >= ttl) {
			delete(p.sessions, k)
			evicted = append(evicted, s)
		}
	}
	return evicted
}

func (p *piProcessPool) evictIdle() {
	if p == nil {
		return
	}
	p.mu.Lock()
	evicted := p.collectIdleLocked()
	p.mu.Unlock()
	for _, s := range evicted {
		s.close()
	}
}

// acquire returns (session, pooled, reused, error). When pooled is false, caller must close session after turn.
func (p *piProcessPool) acquire(caps piProbeCaps, key piPoolKey, binKey binaryProbeKey, hasBinKey, forceFresh bool) (*piSession, bool, bool, error) {
	p.mu.Lock()
	evicted := p.collectIdleLocked()
	if p.closed {
		p.mu.Unlock()
		for _, s := range evicted {
			s.close()
		}
		return nil, false, false, errors.New("cli-bridge: pi pool closed")
	}
	genAtStart := p.taskGen[key.taskID]
	if existing, ok := p.sessions[key]; ok {
		if !existing.inUse {
			if !forceFresh && !existing.isDead() && existing.matchesBinary(caps, binKey, hasBinKey) {
				existing.inUse = true
				existing.lastUsed = p.now()
				p.mu.Unlock()
				for _, s := range evicted {
					s.close()
				}
				return existing, true, true, nil
			}
			delete(p.sessions, key)
			evicted = append(evicted, existing)
		} else {
			// Same (taskID, modelID) already has an active turn; isolate this call ephemerally
			// so concurrent callers never interleave stdin/stdout frames.
			p.mu.Unlock()
			for _, s := range evicted {
				s.close()
			}
			return nil, false, false, nil
		}
	}
	p.mu.Unlock()
	for _, s := range evicted {
		s.close()
	}

	sess, err := startPiSession(p.poolCtx, caps, key.modelID, key, binKey, hasBinKey)
	if err != nil {
		return nil, false, false, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		sess.close()
		return nil, false, false, errors.New("cli-bridge: pi pool closed")
	}
	if p.taskGen[key.taskID] != genAtStart {
		p.mu.Unlock()
		sess.close()
		return nil, false, false, fmt.Errorf("cli-bridge: pi task closed: %w", context.Canceled)
	}
	if _, occupied := p.sessions[key]; occupied {
		p.mu.Unlock()
		return sess, false, false, nil
	}
	sess.inUse = true
	sess.lastUsed = p.now()
	p.sessions[key] = sess
	p.ensureReaperLocked()
	p.mu.Unlock()
	return sess, true, false, nil
}

func (p *piProcessPool) release(key piPoolKey, sess *piSession, healthy bool) {
	if p == nil || sess == nil {
		return
	}
	p.mu.Lock()
	keep := healthy && !p.closed && !sess.isDead() && p.sessions[key] == sess
	if keep {
		sess.inUse = false
		sess.lastUsed = p.now()
		p.mu.Unlock()
		return
	}
	if p.sessions[key] == sess {
		delete(p.sessions, key)
	}
	p.mu.Unlock()
	sess.finalizeClose()
}

func (p *piProcessPool) closeTask(taskID string) {
	if p == nil {
		return
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	var toClose []*piSession
	p.mu.Lock()
	p.bumpTaskGenLocked(taskID)
	for k, s := range p.sessions {
		if k.taskID == taskID {
			delete(p.sessions, k)
			toClose = append(toClose, s)
		}
	}
	p.mu.Unlock()
	for _, s := range toClose {
		s.requestClose()
	}
	for _, s := range toClose {
		waitSessionClosed(s.closedCh)
	}
}

func (p *piProcessPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		done := p.reaperDone
		p.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	p.closed = true
	close(p.stopCh)
	toClose := make([]*piSession, 0, len(p.sessions))
	for k, s := range p.sessions {
		delete(p.sessions, k)
		toClose = append(toClose, s)
	}
	done := p.reaperDone
	p.mu.Unlock()

	p.poolCancel()
	for _, s := range toClose {
		s.requestClose()
	}
	for _, s := range toClose {
		waitSessionClosed(s.closedCh)
	}
	if done != nil {
		<-done
	}
}

func (b *PiRPCBridge) probeCLI(ctx context.Context) (piProbeCaps, error) {
	caps, _, _, err := b.probeCLIWithKey(ctx)
	return caps, err
}

func (b *PiRPCBridge) probeCLIWithKey(ctx context.Context) (piProbeCaps, binaryProbeKey, bool, error) {
	resolved, key, keyOK, err := resolveBinaryProbeKey("pi", b.BinaryPath, "pi")
	if err != nil {
		return piProbeCaps{}, binaryProbeKey{}, false, err
	}
	if b.probeCache != nil && keyOK {
		if cached, cErr, hit := b.probeCache.getCaps(key); hit {
			if cErr != nil {
				return piProbeCaps{}, key, true, cErr
			}
			if caps, ok := cached.(piProbeCaps); ok {
				return caps, key, true, nil
			}
		}
	}
	helpText, helpErr := runBoundedProbeCommand(ctx, resolved, []string{"--help"}, nil, defaultProbeLimit)
	if isUncacheableProbeError(ctx, helpErr) {
		if helpErr == nil {
			helpErr = ctx.Err()
		}
		return piProbeCaps{}, key, keyOK, helpErr
	}
	if helpErr != nil || strings.TrimSpace(helpText) == "" {
		return piProbeCaps{}, key, keyOK, ErrCLIToolLockUnsupported
	}
	if !hasHelpToken(helpText, "--mode") ||
		!hasHelpToken(helpText, "--no-tools") ||
		!hasHelpToken(helpText, "--no-extensions") ||
		!hasHelpToken(helpText, "--no-mcp") {
		if b.probeCache != nil && keyOK {
			b.probeCache.setCaps(ctx, key, nil, ErrCLIToolLockUnsupported)
		}
		return piProbeCaps{}, key, keyOK, ErrCLIToolLockUnsupported
	}
	caps := piProbeCaps{
		ResolvedPath:    resolved,
		Version:         probeCLIVersion(ctx, resolved),
		HasNoExtensions: true,
		HasNoMCP:        true,
		HasNoSession:    hasHelpToken(helpText, "--no-session"),
		HasModel:        hasHelpToken(helpText, "--model"),
	}
	if b.probeCache != nil && keyOK {
		b.probeCache.setCaps(ctx, key, caps, nil)
	}
	return caps, key, keyOK, nil
}

func (b *PiRPCBridge) Probe(ctx context.Context) ipc.CLIBridgeAgentStatus {
	st := ipc.CLIBridgeAgentStatus{
		ID:             "pi",
		DisplayName:    "Pi Coding Agent (RPC)",
		Tier:           1,
		SupportsVision: true,
		AuthHint:       "Configure Pi auth in terminal first",
	}
	caps, err := b.probeCLI(ctx)
	if err != nil {
		st.Installed = !errors.Is(err, ErrCLIBinaryNotFound)
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	st.Installed = true
	st.Version = caps.Version
	st.ReadOnlyVerified = true
	return st
}

func (b *PiRPCBridge) Turn(ctx context.Context, modelID, prompt string) (string, error) {
	return b.TurnWithImage(ctx, modelID, prompt, nil, "")
}

// TurnWithImage runs a single read-only Pi RPC turn with an optional verified PNG attachment.
// If the child explicitly reports images are unsupported, it retries once in text-only mode
// with a clear omission note rather than failing the task.
func (b *PiRPCBridge) TurnWithImage(ctx context.Context, modelID, prompt string, imagePNG []byte, imageSHA256 string) (string, error) {
	if err := validateModelID(modelID); err != nil {
		return "", err
	}
	if len(imagePNG) > ipc.MaxCLIBridgeImageBytes {
		return "", fmt.Errorf("cli-bridge pi: image exceeds %d bytes limit", ipc.MaxCLIBridgeImageBytes)
	}
	if len(imagePNG) > 0 {
		if _, err := verifyImageDigest(imagePNG, imageSHA256); err != nil {
			return "", err
		}
	}
	caps, binKey, hasBinKey, err := b.probeCLIWithKey(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(modelID) != "" && !caps.HasModel {
		return "", fmt.Errorf("%w: pi", ErrCLIModelUnsupported)
	}
	if len(imagePNG) > 0 && b.probeCache != nil && hasBinKey {
		if _, negHit := b.probeCache.getVisionUnsupported("pi", modelID, binKey); negHit {
			fallbackPrompt := prompt + "\nScreenshot omitted: Pi CLI model reported images are not supported (fell back to text-only mode).\n"
			return b.runTurn(ctx, caps, binKey, hasBinKey, modelID, fallbackPrompt, nil)
		}
	}
	reply, err := b.runTurn(ctx, caps, binKey, hasBinKey, modelID, prompt, imagePNG)
	if err != nil && len(imagePNG) > 0 &&
		!errors.Is(err, ErrCLIPermissionViolation) &&
		!errors.Is(err, ErrCLIOutputTooLarge) &&
		!errors.Is(err, ErrCLITruncatedTurn) &&
		!errors.Is(err, ErrCLIModelUnsupported) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) &&
		isImageUnsupportedError(err.Error()) &&
		ctx.Err() == nil {
		if b.probeCache != nil && hasBinKey {
			b.probeCache.setVisionUnsupported(ctx, "pi", modelID, binKey, err.Error(), defaultVisionUnsupportedTTL)
		}
		fallbackPrompt := prompt + "\nScreenshot omitted: Pi CLI model reported images are not supported (fell back to text-only mode).\n"
		return b.runTurn(ctx, caps, binKey, hasBinKey, modelID, fallbackPrompt, nil)
	}
	return reply, err
}

func (b *PiRPCBridge) effectiveTaskID(ctx context.Context) string {
	if t := strings.TrimSpace(b.TaskID); t != "" {
		return t
	}
	return cliBridgeTaskIDFromContext(ctx)
}

func (b *PiRPCBridge) runTurn(ctx context.Context, caps piProbeCaps, binKey binaryProbeKey, hasBinKey bool, modelID, prompt string, imagePNG []byte) (string, error) {
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	turnCtx, cancelTurn := context.WithTimeout(ctx, timeout)
	defer cancelTurn()

	taskID := b.effectiveTaskID(ctx)
	normModel := strings.TrimSpace(modelID)

	if b.pool != nil && taskID != "" {
		poolKey := piPoolKey{taskID: taskID, modelID: normModel}
		for attempt := 0; attempt < 2; attempt++ {
			sess, pooled, reused, err := b.pool.acquire(caps, poolKey, binKey, hasBinKey, attempt > 0)
			if err != nil {
				return "", err
			}
			if sess == nil {
				// Same (taskID, modelID) already has an active turn; isolate ephemerally.
				break
			}
			reply, gotContent, reusable, turnErr := sess.runTurnWithContext(turnCtx, prompt, imagePNG)
			if pooled {
				b.pool.release(poolKey, sess, reusable && turnErr == nil)
			} else {
				sess.close()
			}
			if turnErr != nil && attempt == 0 && reused && !gotContent && !sess.isCloseRequested() && isCLITransportError(turnErr) && turnCtx.Err() == nil {
				continue
			}
			return reply, turnErr
		}
	}

	sess, err := startPiSession(turnCtx, caps, normModel, piPoolKey{taskID: taskID, modelID: normModel}, binKey, hasBinKey)
	if err != nil {
		return "", err
	}
	defer sess.close()
	reply, _, _, err := sess.runTurnWithContext(turnCtx, prompt, imagePNG)
	return reply, err
}

func (s *piSession) runTurnWithContext(ctx context.Context, prompt string, imagePNG []byte) (string, bool, bool, error) {
	perCallCtx, cancelPerCall := context.WithCancel(ctx)
	defer cancelPerCall()
	lineCh, ok := s.beginTurn(cancelPerCall)
	if !ok {
		if ctx.Err() != nil {
			return "", false, false, ctx.Err()
		}
		return "", false, false, ErrCLITruncatedTurn
	}
	defer s.endTurn()

	if s.stderr != nil {
		s.stderr.Reset()
	}

	var killedByCtx atomic.Bool
	stopWatch := context.AfterFunc(perCallCtx, func() {
		killedByCtx.Store(true)
		s.killNow()
	})
	defer stopWatch()

	s.nextID++
	reqID := fmt.Sprintf("%d", s.nextID)

	payload := map[string]any{
		"id":      reqID,
		"type":    "prompt",
		"message": prompt,
	}
	if len(imagePNG) > 0 {
		payload["images"] = []map[string]any{
			{
				"type":     "image",
				"mimeType": "image/png",
				"data":     base64.StdEncoding.EncodeToString(imagePNG),
			},
		}
	}
	if err := writeJSONLine(s.stdin, payload); err != nil {
		if ctx.Err() != nil {
			return "", false, false, ctx.Err()
		}
		if killedByCtx.Load() && perCallCtx.Err() != nil {
			return "", false, false, perCallCtx.Err()
		}
		return "", false, false, fmt.Errorf("%w: %w", errCLITransportWrite, err)
	}

	var reply strings.Builder
	var gotContent bool
	var sawTurnEnd bool
	for {
		line, err := s.readLine(perCallCtx, lineCh)
		if err != nil {
			if ctx.Err() != nil {
				return "", gotContent, false, ctx.Err()
			}
			if killedByCtx.Load() && perCallCtx.Err() != nil {
				return "", gotContent, false, perCallCtx.Err()
			}
			if errors.Is(err, io.EOF) {
				if sawTurnEnd {
					return strings.TrimSpace(reply.String()), gotContent, false, nil
				}
				if errText := s.stderrText(); strings.TrimSpace(errText) != "" {
					return "", gotContent, false, formatCLIBridgeErrorWithStderr("pi", ErrCLITruncatedTurn.Error(), errText, ErrCLITruncatedTurn)
				}
				return "", gotContent, false, ErrCLITruncatedTurn
			}
			return "", gotContent, false, err
		}
		if len(line) == 0 {
			continue
		}
		var evt piRPCEvent
		if err := json.Unmarshal(line, &evt); err != nil {
			continue
		}
		switch evt.Type {
		case "tool_execution_start", "tool_execution_update", "tool_execution_end", "tool_call", "extension_ui_request":
			s.killNow()
			return "", gotContent, false, ErrCLIPermissionViolation
		case "response":
			if evt.ID != reqID {
				// Strictly ignore stale/unrelated response events.
				continue
			}
			if evt.Success != nil && !*evt.Success {
				if strings.TrimSpace(evt.Error) != "" {
					return "", gotContent, false, formatCLIBridgeErrorWithStderr("pi", fmt.Sprintf("cli-bridge pi error: %s", strings.TrimSpace(evt.Error)), s.stderrText(), nil)
				}
				return "", gotContent, false, formatCLIBridgeErrorWithStderr("pi", "cli-bridge pi returned error response", s.stderrText(), nil)
			}
			if evt.Success != nil && *evt.Success {
				if strings.EqualFold(strings.TrimSpace(evt.Data.Disposition), "handled") {
					// No agent run starts when disposition is "handled"; do NOT wait for agent_settled.
					return strings.TrimSpace(reply.String()), true, true, nil
				}
				if t := strings.TrimSpace(evt.Data.Text); t != "" {
					// Returning early before draining up to agent_end/turn_end leaves unread frames
					// on the stream; mark reusable=false so the pooled session is discarded.
					return t, true, false, nil
				}
				if t := strings.TrimSpace(evt.Data.Reply); t != "" {
					return t, true, false, nil
				}
			}
			continue
		}
		if evt.ID != "" && evt.ID != reqID {
			continue
		}
		switch evt.Type {
		case "message_update":
			if evt.AssistantMessageEvent.Type == "text_delta" && evt.AssistantMessageEvent.Delta != "" {
				if reply.Len()+len(evt.AssistantMessageEvent.Delta) > maxCLIOutputBytes {
					s.killNow()
					return "", gotContent, false, ErrCLIOutputTooLarge
				}
				gotContent = true
				reply.WriteString(evt.AssistantMessageEvent.Delta)
			}
		case "text_delta":
			chunk := evt.Delta
			if chunk == "" {
				chunk = evt.Text
			}
			if chunk != "" {
				if reply.Len()+len(chunk) > maxCLIOutputBytes {
					s.killNow()
					return "", gotContent, false, ErrCLIOutputTooLarge
				}
				gotContent = true
				reply.WriteString(chunk)
			}
		case "message_end":
			if reply.Len() == 0 && evt.Message.Role == "assistant" {
				for _, c := range evt.Message.Content {
					if c.Type == "text" {
						if reply.Len()+len(c.Text) > maxCLIOutputBytes {
							s.killNow()
							return "", gotContent, false, ErrCLIOutputTooLarge
						}
						if c.Text != "" {
							gotContent = true
						}
						reply.WriteString(c.Text)
					}
				}
			}
		case "turn_end":
			if err := validatePiTerminalEvent(evt, s.stderrText()); err != nil {
				return "", gotContent, false, err
			}
			if reply.Len() == 0 && evt.Message.Role == "assistant" {
				for _, c := range evt.Message.Content {
					if c.Type == "text" {
						if reply.Len()+len(c.Text) > maxCLIOutputBytes {
							s.killNow()
							return "", gotContent, false, ErrCLIOutputTooLarge
						}
						if c.Text != "" {
							gotContent = true
						}
						reply.WriteString(c.Text)
					}
				}
			}
			sawTurnEnd = true
			continue
		case "agent_end":
			if err := validatePiTerminalEvent(evt, s.stderrText()); err != nil {
				return "", gotContent, false, err
			}
			if evt.WillRetry {
				sawTurnEnd = false
				continue
			}
			return s.drainUntilAgentSettled(ctx, perCallCtx, lineCh, reqID, strings.TrimSpace(reply.String()), gotContent)
		case "agent_settled":
			if evt.Aborted {
				return "", gotContent, false, formatCLIBridgeErrorWithStderr("pi", "cli-bridge pi agent_settled aborted", s.stderrText(), nil)
			}
			return strings.TrimSpace(reply.String()), gotContent, true, nil
		}
	}
}

func (s *piSession) drainUntilAgentSettled(ctx, perCallCtx context.Context, lineCh <-chan lineReadResult, reqID, reply string, gotContent bool) (string, bool, bool, error) {
	drainTimer := time.NewTimer(piAgentSettledDrainTimeout)
	defer drainTimer.Stop()
	for {
		select {
		case <-perCallCtx.Done():
			if ctx.Err() != nil {
				return "", gotContent, false, ctx.Err()
			}
			return "", gotContent, false, perCallCtx.Err()
		case <-drainTimer.C:
			return reply, gotContent, true, nil
		case res := <-lineCh:
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return reply, gotContent, false, nil
				}
				return "", gotContent, false, res.err
			}
			if len(res.line) == 0 {
				continue
			}
			var drainEvt piRPCEvent
			if err := json.Unmarshal(res.line, &drainEvt); err != nil {
				continue
			}
			switch drainEvt.Type {
			case "tool_execution_start", "tool_execution_update", "tool_execution_end", "tool_call", "extension_ui_request":
				s.killNow()
				return "", gotContent, false, ErrCLIPermissionViolation
			case "agent_settled":
				if drainEvt.ID != "" && drainEvt.ID != reqID {
					continue
				}
				if drainEvt.Aborted {
					return "", gotContent, false, formatCLIBridgeErrorWithStderr("pi", "cli-bridge pi agent_settled aborted", s.stderrText(), nil)
				}
				return reply, gotContent, true, nil
			}
		}
	}
}
