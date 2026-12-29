//go:build !mas && !msstore

package runtimehost

import (
	"bufio"
	"bytes"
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

// CodexAppServerBridge invokes official `codex app-server` over stdio JSON-RPC 2.0
// with mandatory read-only sandbox flags, MinimalChildEnv, 0500 empty workdir, and process-group kill.
type CodexAppServerBridge struct {
	BinaryPath string
	Timeout    time.Duration
	Deduper    *FrameDeduper
	probeCache *cliProbeCache
	pool       *codexProcessPool
}

type codexProbeCaps struct {
	ResolvedPath string
	Version      string
	StdioFlags   []string
}

type codexPoolKey struct {
	resolvedPath  string
	mtimeUnixNano int64
	sizeBytes     int64
	hasBinKey     bool
}

type codexProcessPool struct {
	poolCtx    context.Context
	poolCancel context.CancelFunc
	idleTTL    time.Duration
	nowFunc    func() time.Time

	mu            sync.Mutex
	closed        bool
	stopCh        chan struct{}
	reaperStarted bool
	reaperDone    chan struct{}
	idle          map[codexPoolKey][]*codexSession
	all           map[*codexSession]struct{}
}

func newCodexProcessPool() *codexProcessPool {
	ctx, cancel := context.WithCancel(context.Background())
	return &codexProcessPool{
		poolCtx:    ctx,
		poolCancel: cancel,
		idleTTL:    defaultWarmPoolIdleTTL,
		nowFunc:    time.Now,
		stopCh:     make(chan struct{}),
		idle:       make(map[codexPoolKey][]*codexSession),
		all:        make(map[*codexSession]struct{}),
	}
}

func (p *codexProcessPool) now() time.Time {
	if p != nil && p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *codexProcessPool) ttl() time.Duration {
	if p != nil && p.idleTTL > 0 {
		return p.idleTTL
	}
	return defaultWarmPoolIdleTTL
}

func (p *codexProcessPool) ensureReaperLocked() {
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

func (p *codexProcessPool) collectIdleLocked() []*codexSession {
	now := p.now()
	ttl := p.ttl()
	var evicted []*codexSession
	for k, list := range p.idle {
		kept := list[:0]
		for _, s := range list {
			if s.isDead() || now.Sub(s.lastUsed) >= ttl {
				delete(p.all, s)
				evicted = append(evicted, s)
				continue
			}
			kept = append(kept, s)
		}
		if len(kept) == 0 {
			delete(p.idle, k)
		} else {
			p.idle[k] = kept
		}
	}
	return evicted
}

func (p *codexProcessPool) evictIdle() {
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

func (p *codexProcessPool) acquire(caps codexProbeCaps, key codexPoolKey, forceFresh bool) (*codexSession, bool, error) {
	p.mu.Lock()
	evicted := p.collectIdleLocked()
	if p.closed {
		p.mu.Unlock()
		for _, s := range evicted {
			s.close()
		}
		return nil, false, errors.New("cli-bridge: codex pool closed")
	}
	if !forceFresh {
		for {
			list := p.idle[key]
			if len(list) == 0 {
				break
			}
			s := list[len(list)-1]
			if len(list) == 1 {
				delete(p.idle, key)
			} else {
				p.idle[key] = list[:len(list)-1]
			}
			if s.isDead() {
				delete(p.all, s)
				evicted = append(evicted, s)
				continue
			}
			p.mu.Unlock()
			for _, ev := range evicted {
				ev.close()
			}
			return s, true, nil
		}
	}
	p.mu.Unlock()
	for _, ev := range evicted {
		ev.close()
	}

	// Derive pooled subprocess context strictly from poolCtx (NEVER Turn 1's per-request ctx).
	sess, err := startCodexSessionWithContext(p.poolCtx, caps)
	if err != nil {
		return nil, false, err
	}
	sess.key = key
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		sess.close()
		return nil, false, errors.New("cli-bridge: codex pool closed")
	}
	p.all[sess] = struct{}{}
	p.ensureReaperLocked()
	p.mu.Unlock()
	return sess, false, nil
}

func (p *codexProcessPool) release(sess *codexSession, healthy bool) {
	if p == nil || sess == nil {
		return
	}
	p.mu.Lock()
	if !healthy || p.closed || sess.isDead() {
		delete(p.all, sess)
		p.mu.Unlock()
		sess.finalizeClose()
		return
	}
	sess.lastUsed = p.now()
	p.idle[sess.key] = append(p.idle[sess.key], sess)
	p.mu.Unlock()
}

func (p *codexProcessPool) Close() {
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
	toClose := make([]*codexSession, 0, len(p.all))
	for s := range p.all {
		delete(p.all, s)
		toClose = append(toClose, s)
	}
	clear(p.idle)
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

func codexReadOnlyArgsWithFlags(stdioFlags []string) []string {
	args := make([]string, 0, 1+len(stdioFlags)+8)
	args = append(args, "app-server")
	args = append(args, stdioFlags...)
	args = append(args,
		"-c", `sandbox_mode="read-only"`,
		"-c", `web_search="disabled"`,
		"-c", `features.shell_tool=false`,
		"-c", `features.apps=false`,
	)
	return args
}

func (b *CodexAppServerBridge) probeCLI(ctx context.Context) (codexProbeCaps, error) {
	caps, _, _, err := b.probeCLIWithKey(ctx)
	return caps, err
}

func (b *CodexAppServerBridge) probeCLIWithKey(ctx context.Context) (codexProbeCaps, binaryProbeKey, bool, error) {
	resolved, key, keyOK, err := resolveBinaryProbeKey("codex", b.BinaryPath, "codex")
	if err != nil {
		return codexProbeCaps{}, binaryProbeKey{}, false, err
	}
	if b.probeCache != nil && keyOK {
		if cached, cErr, hit := b.probeCache.getCaps(key); hit {
			if cErr != nil {
				return codexProbeCaps{}, key, true, cErr
			}
			if caps, ok := cached.(codexProbeCaps); ok {
				return caps, key, true, nil
			}
		}
	}
	version := probeCLIVersion(ctx, resolved)
	if isUncacheableProbeError(ctx, nil) {
		return codexProbeCaps{}, key, keyOK, ctx.Err()
	}
	helpText, helpErr := runBoundedProbeCommand(ctx, resolved, []string{"app-server", "--help"}, nil, defaultProbeLimit)
	if isUncacheableProbeError(ctx, helpErr) {
		if helpErr == nil {
			helpErr = ctx.Err()
		}
		return codexProbeCaps{}, key, keyOK, helpErr
	}
	if helpErr != nil || strings.TrimSpace(helpText) == "" {
		if b.probeCache != nil && keyOK {
			b.probeCache.setCaps(ctx, key, nil, ErrCLIToolLockUnsupported)
		}
		return codexProbeCaps{}, key, keyOK, ErrCLIToolLockUnsupported
	}
	low := strings.ToLower(helpText)
	if !strings.Contains(low, "app-server") && !strings.Contains(low, "stdio") && !strings.Contains(low, "listen") {
		if b.probeCache != nil && keyOK {
			b.probeCache.setCaps(ctx, key, nil, ErrCLIToolLockUnsupported)
		}
		return codexProbeCaps{}, key, keyOK, ErrCLIToolLockUnsupported
	}
	var stdioFlags []string
	switch {
	case strings.Contains(helpText, "--stdio"):
		stdioFlags = []string{"--stdio"}
	case strings.Contains(helpText, "--listen"):
		stdioFlags = []string{"--listen", "stdio://"}
	default:
		// Plain `codex app-server` default stdio transport.
		stdioFlags = nil
	}
	caps := codexProbeCaps{
		ResolvedPath: resolved,
		Version:      version,
		StdioFlags:   stdioFlags,
	}
	if b.probeCache != nil && keyOK {
		b.probeCache.setCaps(ctx, key, caps, nil)
	}
	return caps, key, keyOK, nil
}

type jsonRPCEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func rawIDMatches(raw json.RawMessage, want int) bool {
	if len(raw) == 0 {
		return false
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n == want
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s == fmt.Sprintf("%d", want)
	}
	return false
}

func isNullOrEmptyRawID(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

func isCodexForbiddenMethod(method string) bool {
	low := strings.ToLower(method)
	for _, kw := range []string{"approval", "exec", "command", "shell", "patch", "filechange", "tool", "write"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

type codexSession struct {
	key            codexPoolKey
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	reader         *bufio.Reader
	stderr         *lockedStderrBuffer
	cleanup        func()
	nextID         int
	initialized    bool
	activeThreadID string
	lastUsed       time.Time
	cancel         context.CancelFunc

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

func startCodexSessionWithContext(parentCtx context.Context, caps codexProbeCaps) (*codexSession, error) {
	workdir, cleanupWorkdir, err := PrepareReadOnlyWorkdir()
	if err != nil {
		return nil, err
	}
	args := codexReadOnlyArgsWithFlags(caps.StdioFlags)
	cmd := exec.CommandContext(parentCtx, caps.ResolvedPath, args...)
	configureIsolatedProcGroup(cmd)
	cmd.Dir = workdir
	cmd.Env = MinimalChildEnv(os.Environ())

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanupWorkdir()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cleanupWorkdir()
		return nil, err
	}
	stderr := &lockedStderrBuffer{max: 16 * 1024}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cleanupWorkdir()
		return nil, err
	}
	s := &codexSession{
		cmd:        cmd,
		stdin:      stdin,
		reader:     bufio.NewReaderSize(stdout, 16*1024),
		stderr:     stderr,
		cleanup:    cleanupWorkdir,
		stopReadCh: make(chan struct{}),
		readerDone: make(chan struct{}),
		closedCh:   make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

func (s *codexSession) readLoop() {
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
			// Unexpected unsolicited frame while idle (or leftover frame from a prior turn):
			// mark dead so next acquire discards this subprocess cleanly.
			s.dead.Store(true)
			return
		}
		select {
		case ch <- lineReadResult{line: line}:
		case <-done:
			s.dead.Store(true)
			return
		case <-s.stopReadCh:
			return
		}
	}
}

func (s *codexSession) beginTurn(cancel context.CancelFunc) (<-chan lineReadResult, bool) {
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

func (s *codexSession) endTurn() bool {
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

func (s *codexSession) isCloseRequested() bool {
	s.stateMu.Lock()
	v := s.closeRequested
	s.stateMu.Unlock()
	return v
}

func (s *codexSession) isDead() bool {
	return s.dead.Load() || s.isCloseRequested()
}

func (s *codexSession) readLine(ctx context.Context, ch <-chan lineReadResult) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *CodexAppServerBridge) startSession(ctx context.Context, caps codexProbeCaps) (*codexSession, error) {
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	sess, err := startCodexSessionWithContext(rctx, caps)
	if err != nil {
		cancel()
		return nil, err
	}
	sess.cancel = cancel
	return sess, nil
}

func (s *codexSession) stderrText() string {
	if s == nil || s.stderr == nil {
		return ""
	}
	return s.stderr.String()
}

func (s *codexSession) stopRead() {
	if s.stopReadCh != nil {
		s.stopReadOnce.Do(func() {
			close(s.stopReadCh)
		})
	}
}

func (s *codexSession) killNow() {
	s.dead.Store(true)
	s.killOnce.Do(func() {
		killProcGroup(s.cmd)
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
	})
}

func (s *codexSession) requestClose() {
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

func (s *codexSession) finalizeClose() {
	s.closeOnce.Do(func() {
		s.killNow()
		s.stopRead()
		if s.cancel != nil {
			s.cancel()
		}
		if s.readerDone != nil {
			<-s.readerDone
		}
		if s.cmd != nil {
			_ = s.cmd.Wait()
		}
		if s.cleanup != nil {
			s.cleanup()
		}
		if s.closedCh != nil {
			close(s.closedCh)
		}
	})
}

func (s *codexSession) close() {
	s.requestClose()
}

func (s *codexSession) rejectAndKill(rawID json.RawMessage) error {
	if !isNullOrEmptyRawID(rawID) {
		_ = writeJSONLine(s.stdin, map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"error": map[string]any{
				"code":    -32601,
				"message": "read-only client forbids tool or approval requests",
			},
		})
	}
	s.killNow()
	return ErrCLIPermissionViolation
}

func (s *codexSession) call(ctx context.Context, lineCh <-chan lineReadResult, method string, params any) (json.RawMessage, error) {
	s.nextID++
	reqID := s.nextID
	if err := writeJSONLine(s.stdin, map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  method,
		"params":  params,
	}); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", errCLITransportWrite, err)
	}
	for {
		line, err := s.readLine(ctx, lineCh)
		if err != nil {
			return nil, err
		}
		if len(line) == 0 {
			continue
		}
		var env jsonRPCEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.Method != "" && !isNullOrEmptyRawID(env.ID) {
			return nil, s.rejectAndKill(env.ID)
		}
		if env.Method != "" && isCodexForbiddenMethod(env.Method) && strings.Contains(strings.ToLower(env.Method), "requestapproval") {
			return nil, s.rejectAndKill(nil)
		}
		if rawIDMatches(env.ID, reqID) {
			if env.Error != nil {
				headline := fmt.Sprintf("cli-bridge codex %s error (%d): %s", method, env.Error.Code, env.Error.Message)
				return nil, formatCLIBridgeErrorWithStderr("codex", headline, s.stderrText(), nil)
			}
			return env.Result, nil
		}
	}
}

func (s *codexSession) initialize(ctx context.Context, lineCh <-chan lineReadResult) error {
	if s.initialized {
		return nil
	}
	if _, err := s.call(ctx, lineCh, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "dive-makeup",
			"version": "0.11.1",
		},
	}); err != nil {
		return err
	}
	if err := writeJSONLine(s.stdin, map[string]any{
		"jsonrpc": "2.0",
		"method":  "initialized",
	}); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", errCLITransportWrite, err)
	}
	s.initialized = true
	return nil
}

func parseCodexModelList(raw json.RawMessage) []string {
	var out []string
	var resp struct {
		Data []struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		} `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil
	}
	for _, d := range resp.Data {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			id = strings.TrimSpace(d.Model)
		}
		if id != "" {
			out = append(out, id)
		}
	}
	for _, m := range resp.Models {
		var str string
		if err := json.Unmarshal(m, &str); err == nil && strings.TrimSpace(str) != "" {
			out = append(out, strings.TrimSpace(str))
			continue
		}
		var obj struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		}
		if err := json.Unmarshal(m, &obj); err == nil {
			id := strings.TrimSpace(obj.ID)
			if id == "" {
				id = strings.TrimSpace(obj.Model)
			}
			if id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}

func (s *codexSession) runTurn(ctx context.Context, lineCh <-chan lineReadResult, modelID, prompt string, imagePNG []byte) (string, bool, error) {
	// Always clear per-request thread state and stderr on each turn so pooled processes never
	// carry thread affinity or stale stderr across CUA tasks/requests.
	s.activeThreadID = ""
	defer func() { s.activeThreadID = "" }()
	if s.stderr != nil {
		s.stderr.Reset()
	}

	threadParams := map[string]any{
		"sandbox":        "read-only",
		"approvalPolicy": "never",
	}
	if m := strings.TrimSpace(modelID); m != "" {
		threadParams["model"] = m
	}
	var threadID string
	threadRes, err := s.call(ctx, lineCh, "thread/start", threadParams)
	if err != nil {
		return "", false, err
	}
	var tr struct {
		ThreadID string `json:"threadId"`
		Thread   struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(threadRes, &tr) == nil {
		threadID = strings.TrimSpace(tr.ThreadID)
		if threadID == "" {
			threadID = strings.TrimSpace(tr.Thread.ID)
		}
	}
	s.activeThreadID = threadID

	input := []map[string]any{
		{"type": "text", "text": prompt},
	}
	if len(imagePNG) > 0 {
		input = append(input, map[string]any{
			"type": "image",
			"url":  "data:image/png;base64," + base64.StdEncoding.EncodeToString(imagePNG),
		})
	}
	turnParams := map[string]any{"input": input}
	if threadID != "" {
		turnParams["threadId"] = threadID
	}
	if m := strings.TrimSpace(modelID); m != "" {
		turnParams["model"] = m
	}

	turnRes, err := s.call(ctx, lineCh, "turn/start", turnParams)
	if err != nil {
		return "", false, err
	}
	var direct struct {
		Status string `json:"status"`
		Text   string `json:"text"`
		Reply  string `json:"reply"`
		Output string `json:"output"`
		Turn   struct {
			Status string `json:"status"`
		} `json:"turn"`
	}
	if json.Unmarshal(turnRes, &direct) == nil {
		status := strings.ToLower(strings.TrimSpace(direct.Turn.Status))
		if status == "" {
			status = strings.ToLower(strings.TrimSpace(direct.Status))
		}
		switch status {
		case "completed":
			if t := strings.TrimSpace(direct.Text); t != "" {
				return t, true, nil
			}
			if t := strings.TrimSpace(direct.Reply); t != "" {
				return t, true, nil
			}
			if t := strings.TrimSpace(direct.Output); t != "" {
				return t, true, nil
			}
			return "", false, nil
		case "error", "failed", "cancelled", "canceled", "incomplete":
			return "", false, fmt.Errorf("cli-bridge codex turn/start ended with status %q", status)
		}
	}

	// Stream notifications until explicit terminal turn/completed arrives.
	var reply strings.Builder
	var gotContent bool
	for {
		line, err := s.readLine(ctx, lineCh)
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return "", gotContent, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				if errText := s.stderrText(); strings.TrimSpace(errText) != "" {
					return "", gotContent, formatCLIBridgeErrorWithStderr("codex", ErrCLITruncatedTurn.Error(), errText, ErrCLITruncatedTurn)
				}
				return "", gotContent, ErrCLITruncatedTurn
			}
			return "", gotContent, err
		}
		if len(line) == 0 {
			continue
		}
		var env jsonRPCEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.Method != "" && !isNullOrEmptyRawID(env.ID) {
			return "", gotContent, s.rejectAndKill(env.ID)
		}
		switch env.Method {
		case "item/agentMessage/delta", "agent_message_delta":
			var p struct {
				Delta string `json:"delta"`
				Text  string `json:"text"`
			}
			if json.Unmarshal(env.Params, &p) == nil {
				chunk := p.Delta
				if chunk == "" {
					chunk = p.Text
				}
				if chunk != "" {
					if reply.Len()+len(chunk) > maxCLIOutputBytes {
						s.killNow()
						return "", gotContent, ErrCLIOutputTooLarge
					}
					gotContent = true
					reply.WriteString(chunk)
				}
			}
		case "item/completed":
			if reply.Len() == 0 {
				var p struct {
					Item struct {
						Type    string `json:"type"`
						Text    string `json:"text"`
						Content []struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
					} `json:"item"`
				}
				if json.Unmarshal(env.Params, &p) == nil {
					if strings.TrimSpace(p.Item.Text) != "" {
						gotContent = true
						reply.WriteString(p.Item.Text)
					} else {
						for _, c := range p.Item.Content {
							if c.Type == "text" || c.Type == "output_text" {
								if c.Text != "" {
									gotContent = true
								}
								reply.WriteString(c.Text)
							}
						}
					}
				}
			}
		case "turn/completed":
			var p struct {
				Status string `json:"status"`
				Turn   struct {
					Status string `json:"status"`
					Error  *struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"turn"`
				Text  string `json:"text"`
				Reply string `json:"reply"`
			}
			if err := json.Unmarshal(env.Params, &p); err != nil {
				return "", gotContent, ErrCLITruncatedTurn
			}
			if p.Turn.Error != nil && p.Turn.Error.Message != "" {
				return "", gotContent, formatCLIBridgeErrorWithStderr("codex", fmt.Sprintf("cli-bridge codex turn failed: %s", p.Turn.Error.Message), s.stderrText(), nil)
			}
			status := strings.ToLower(strings.TrimSpace(p.Turn.Status))
			if status == "" {
				status = strings.ToLower(strings.TrimSpace(p.Status))
			}
			switch status {
			case "completed":
			case "error", "failed", "cancelled", "canceled", "incomplete":
				return "", gotContent, fmt.Errorf("cli-bridge codex turn ended with status %q", status)
			default:
				return "", gotContent, ErrCLITruncatedTurn
			}
			if reply.Len() == 0 {
				if p.Text != "" {
					gotContent = true
					reply.WriteString(p.Text)
				} else if p.Reply != "" {
					gotContent = true
					reply.WriteString(p.Reply)
				}
			}
			return strings.TrimSpace(reply.String()), gotContent, nil
		}
	}
}

// Probe actively verifies Codex app-server flag support, JSON-RPC handshake, model/list,
// and a controlled probe turn so broken auth or unavailable models fail honestly.
func (b *CodexAppServerBridge) Probe(ctx context.Context) ipc.CLIBridgeAgentStatus {
	st := ipc.CLIBridgeAgentStatus{
		ID:             "codex",
		DisplayName:    "Codex CLI (app-server)",
		Tier:           1,
		SupportsVision: true,
		AuthHint:       "Run 'codex login' in terminal first",
	}
	caps, err := b.probeCLI(ctx)
	if err != nil {
		st.Installed = !errors.Is(err, ErrCLIBinaryNotFound)
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	st.Installed = true
	st.Version = caps.Version

	sess, err := b.startSession(ctx, caps)
	if err != nil {
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	defer sess.close()

	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, timeout)
	defer cancelProbe()
	lineCh, ok := sess.beginTurn(cancelProbe)
	if !ok {
		applyBridgeErrorToStatus(&st, ErrCLITruncatedTurn)
		return st
	}
	defer sess.endTurn()

	if err := sess.initialize(probeCtx, lineCh); err != nil {
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	modelRes, err := sess.call(probeCtx, lineCh, "model/list", map[string]any{})
	if err != nil {
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	models := parseCodexModelList(modelRes)
	st.AvailableModels = models
	probeModel := ""
	if len(models) > 0 {
		probeModel = models[0]
	}
	reply, _, err := sess.runTurn(probeCtx, lineCh, probeModel, "Reply OK", nil)
	if err != nil {
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	if strings.TrimSpace(reply) == "" {
		applyBridgeErrorToStatus(&st, newCLIBridgeError(CLIBridgeErrorProtocol, "codex", 0, false, "cli-bridge codex: probe turn returned empty reply", nil))
		return st
	}
	st.ReadOnlyVerified = true
	return st
}

// Turn runs a single read-only Codex app-server turn with optional verified PNG image attachment.
func (b *CodexAppServerBridge) Turn(ctx context.Context, modelID, prompt string, imagePNG []byte, imageSHA256 string) (string, error) {
	if err := validateModelID(modelID); err != nil {
		return "", err
	}
	if len(imagePNG) > ipc.MaxCLIBridgeImageBytes {
		return "", errors.New("cli-bridge codex: image exceeds 512 KiB limit")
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
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	turnCtx, cancelTurn := context.WithTimeout(ctx, timeout)
	defer cancelTurn()

	if b.pool != nil {
		poolKey := codexPoolKey{
			resolvedPath:  caps.ResolvedPath,
			mtimeUnixNano: binKey.mtimeUnixNano,
			sizeBytes:     binKey.sizeBytes,
			hasBinKey:     hasBinKey,
		}
		for attempt := 0; attempt < 2; attempt++ {
			sess, reused, err := b.pool.acquire(caps, poolKey, attempt > 0)
			if err != nil {
				return "", err
			}
			perCallCtx, cancelPerCall := context.WithCancel(turnCtx)
			lineCh, ok := sess.beginTurn(cancelPerCall)
			if !ok {
				cancelPerCall()
				closeReq := sess.isCloseRequested()
				b.pool.release(sess, false)
				if attempt == 0 && reused && !closeReq && turnCtx.Err() == nil {
					continue
				}
				return "", errors.New("cli-bridge: codex session closed")
			}
			if sess.stderr != nil {
				sess.stderr.Reset()
			}
			var killedByCtx atomic.Bool
			stopWatch := context.AfterFunc(perCallCtx, func() {
				killedByCtx.Store(true)
				sess.killNow()
			})
			var reply string
			var gotContent bool
			var turnErr error
			if initErr := sess.initialize(perCallCtx, lineCh); initErr != nil {
				turnErr = initErr
			} else {
				reply, gotContent, turnErr = sess.runTurn(perCallCtx, lineCh, modelID, prompt, imagePNG)
			}
			stopWatch()
			if turnCtx.Err() != nil {
				turnErr = turnCtx.Err()
			} else if killedByCtx.Load() && perCallCtx.Err() != nil && turnErr == nil {
				turnErr = perCallCtx.Err()
			}
			cancelPerCall()
			closeReq := sess.endTurn()
			b.pool.release(sess, turnErr == nil && !closeReq)
			if turnErr != nil && attempt == 0 && reused && !gotContent && !closeReq && isCLITransportError(turnErr) && turnCtx.Err() == nil {
				continue
			}
			return reply, turnErr
		}
	}
	sess, err := b.startSession(turnCtx, caps)
	if err != nil {
		return "", err
	}
	defer sess.close()
	lineCh, ok := sess.beginTurn(cancelTurn)
	if !ok {
		if turnCtx.Err() != nil {
			return "", turnCtx.Err()
		}
		return "", ErrCLITruncatedTurn
	}
	defer sess.endTurn()

	if sess.stderr != nil {
		sess.stderr.Reset()
	}
	if err := sess.initialize(turnCtx, lineCh); err != nil {
		return "", err
	}
	reply, _, err := sess.runTurn(turnCtx, lineCh, modelID, prompt, imagePNG)
	return reply, err
}
