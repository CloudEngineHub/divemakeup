//go:build !mas && !msstore

package runtimehost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/ipc"
)

type activeTurnEntry struct {
	id        uint64
	taskID    string
	cancel    context.CancelFunc
	cancelled bool
}

// BridgeManager orchestrates all Tier-1 and opt-in Tier-2 official read-only CLI bridges
// inside cmd/dive-runtime (excluded compile-time on Store builds).
type BridgeManager struct {
	BinaryOverrides map[string]string
	Timeout         time.Duration

	mu         sync.Mutex
	nextTurn   uint64
	active     map[string]*activeTurnEntry
	closed     bool
	dedup      map[string]*FrameDeduper
	probeCache *cliProbeCache
	piPool     *piProcessPool
	codexPool  *codexProcessPool
}

func NewBridgeManager() *BridgeManager {
	return &BridgeManager{
		active:     make(map[string]*activeTurnEntry),
		dedup:      make(map[string]*FrameDeduper),
		probeCache: newCLIProbeCache(),
		piPool:     newPiProcessPool(),
		codexPool:  newCodexProcessPool(),
	}
}

func (m *BridgeManager) getProbeCache() *cliProbeCache {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.probeCache == nil {
		m.probeCache = newCLIProbeCache()
	}
	return m.probeCache
}

func (m *BridgeManager) getPiPool() *piProcessPool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if m.piPool == nil {
		m.piPool = newPiProcessPool()
	}
	return m.piPool
}

func (m *BridgeManager) getCodexPool() *codexProcessPool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if m.codexPool == nil {
		m.codexPool = newCodexProcessPool()
	}
	return m.codexPool
}

// InvalidateProbeCache clears cached binary capability probes and vision negative-cache entries.
// Pass no arguments (or "") to clear all agents; pass one or more agent IDs to clear only those.
func (m *BridgeManager) InvalidateProbeCache(agentIDs ...string) {
	m.mu.Lock()
	pc := m.probeCache
	m.mu.Unlock()
	if pc != nil {
		pc.invalidate(agentIDs...)
	}
}

// CloseTask immediately terminates and removes all task-scoped warm CLI subprocesses for taskID.
func (m *BridgeManager) CloseTask(taskID string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	m.mu.Lock()
	pool := m.piPool
	m.mu.Unlock()
	if pool != nil {
		pool.closeTask(taskID)
	}
}

func (m *BridgeManager) binOverride(id string) string {
	if m.BinaryOverrides == nil {
		return ""
	}
	return m.BinaryOverrides[id]
}

func (m *BridgeManager) deduperFor(id string) *FrameDeduper {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.dedup[id]
	if !ok {
		d = &FrameDeduper{}
		m.dedup[id] = d
	}
	return d
}

func (m *BridgeManager) timeout() time.Duration {
	if m.Timeout > 0 {
		return m.Timeout
	}
	return defaultCLITimeout
}

func (m *BridgeManager) registerActive(tag string, cancel context.CancelFunc) (uint64, error) {
	return m.registerActiveWithTask(tag, "", cancel)
}

func (m *BridgeManager) registerActiveWithTask(tag, taskID string, cancel context.CancelFunc) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errors.New("cli-bridge: bridge manager closed")
	}
	if cur, exists := m.active[tag]; exists && !cur.cancelled {
		return 0, fmt.Errorf("cli-bridge: request_tag %q already in flight", tag)
	}
	m.nextTurn++
	id := m.nextTurn
	m.active[tag] = &activeTurnEntry{
		id:     id,
		taskID: strings.TrimSpace(taskID),
		cancel: cancel,
	}
	return id, nil
}

func (m *BridgeManager) removeActive(tag string, id uint64) {
	m.mu.Lock()
	if cur, ok := m.active[tag]; ok && cur.id == id {
		delete(m.active, tag)
	}
	m.mu.Unlock()
}

func (m *BridgeManager) cancelTag(tag string) bool {
	m.mu.Lock()
	entry, ok := m.active[tag]
	var cancel context.CancelFunc
	var taskID string
	if ok && !entry.cancelled {
		entry.cancelled = true
		cancel = entry.cancel
		taskID = entry.taskID
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		if taskID != "" {
			m.CloseTask(taskID)
		}
		return true
	}
	return false
}

// Close cancels all active in-flight CLI bridge turns and shuts down all warm process pools immediately.
func (m *BridgeManager) Close() {
	m.mu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.active))
	for tag, entry := range m.active {
		if !entry.cancelled && entry.cancel != nil {
			entry.cancelled = true
			cancels = append(cancels, entry.cancel)
		}
		delete(m.active, tag)
	}
	piPool := m.piPool
	m.piPool = nil
	codexPool := m.codexPool
	m.codexPool = nil
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if piPool != nil {
		piPool.Close()
	}
	if codexPool != nil {
		codexPool.Close()
	}
}

var (
	tier1Order = []string{"codex", "opencode", "claude", "pi"}
	tier2Order = []string{"agy", "kimi", "cursor", "copilot", "gemini", "qoder", "codebuddy", "qwen-code"}
)

type cliAgentMeta struct {
	DisplayName    string
	Tier           int
	DefaultBin     string
	SupportsVision bool
	AuthHint       string
}

func agentMetadata(id string) (cliAgentMeta, bool) {
	switch id {
	case "codex":
		return cliAgentMeta{DisplayName: "Codex CLI (app-server)", Tier: 1, DefaultBin: "codex", SupportsVision: true, AuthHint: "Run 'codex login' in terminal first"}, true
	case "claude":
		return cliAgentMeta{DisplayName: "Claude Code CLI", Tier: 1, DefaultBin: "claude", SupportsVision: true, AuthHint: "Sign in with 'claude' in terminal first"}, true
	case "pi":
		return cliAgentMeta{DisplayName: "Pi Coding Agent (RPC)", Tier: 1, DefaultBin: "pi", SupportsVision: true, AuthHint: "Configure Pi auth in terminal first"}, true
	default:
		spec, ok := acpAgentSpecs[id]
		if !ok {
			return cliAgentMeta{}, false
		}
		return cliAgentMeta{
			DisplayName:    spec.DisplayName,
			Tier:           spec.Tier,
			DefaultBin:     spec.DefaultBin,
			SupportsVision: false, // Determined dynamically via ACP initialize.
			AuthHint:       spec.AuthHint,
		}, true
	}
}

// Discover lists all known Tier-1 and Tier-2 official CLI bridges and checks local availability.
func (m *BridgeManager) Discover(allowTier2 bool) []ipc.CLIBridgeAgentStatus {
	return m.discover(allowTier2)
}

// Probe actively verifies read-only capability flags and availability for one CLI bridge agent.
func (m *BridgeManager) Probe(ctx context.Context, agentID, modelID string, allowTier2 bool) (CLIBridgeProbeResponse, error) {
	id := normalizeCLIBridgeID(agentID)
	if err := validateModelID(modelID); err != nil {
		cbe := classifyCLIBridgeError(id, err)
		return CLIBridgeProbeResponse{
			SupportedOnBuild: true,
			Agent: ipc.CLIBridgeAgentStatus{
				ID:        id,
				ErrorKind: string(cbe.Kind),
				ErrorText: cbe.Error(),
			},
			ErrorKind: string(cbe.Kind),
			ErrorText: cbe.Error(),
		}, cbe
	}
	st, err := m.probeAgent(ctx, agentID, allowTier2)
	resp := CLIBridgeProbeResponse{
		SupportedOnBuild: true,
		Agent:            st,
	}
	if err != nil {
		cbe := classifyCLIBridgeError(id, err)
		resp.ErrorKind = string(cbe.Kind)
		resp.ErrorText = cbe.Error()
		if resp.Agent.ErrorText == "" {
			resp.Agent.ErrorKind = string(cbe.Kind)
			resp.Agent.ErrorText = cbe.Error()
		}
		return resp, cbe
	}
	if st.ErrorKind != "" {
		resp.ErrorKind = st.ErrorKind
	}
	return resp, nil
}

// ExecuteTurn executes one bounded read-only CLI bridge turn tracked by RequestTag for cancellation.
func (m *BridgeManager) ExecuteTurn(ctx context.Context, req CLIBridgeTurnRequest) (CLIBridgeTurnResponse, error) {
	raw := m.Handle(ctx, ipc.CLIBridgeRequest{
		Action:           "turn",
		AgentID:          req.AgentID,
		ModelID:          req.ModelID,
		Prompt:           req.Prompt,
		ImagePNG:         req.ImagePNG,
		ImageSHA256:      req.ImageSHA256,
		AllowTier2OptIn:  req.AllowTier2OptIn,
		PrivacyCertified: req.PrivacyCertified,
		RequestTag:       req.RequestTag,
	})
	resp := CLIBridgeTurnResponse{
		SupportedOnBuild: raw.SupportedOnBuild,
		ReplyText:        raw.ReplyText,
		ModelUsed:        raw.ModelUsed,
		RequestTag:       raw.RequestTag,
		ErrorKind:        raw.ErrorKind,
		ErrorText:        raw.ErrorText,
	}
	if raw.ErrorText != "" {
		kind := CLIBridgeErrorKind(raw.ErrorKind)
		if kind == "" {
			kind = CLIBridgeErrorProcessExit
		}
		return resp, &CLIBridgeError{
			Kind:            kind,
			Provider:        normalizeCLIBridgeID(req.AgentID),
			Retryable:       kind == CLIBridgeErrorQuotaRateLimit || kind == CLIBridgeErrorTimeout,
			SanitizedDetail: raw.ErrorText,
		}
	}
	return resp, nil
}

// CancelTag cancels an active in-flight CLI bridge turn identified by tag.
func (m *BridgeManager) CancelTag(tag string) bool {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return false
	}
	return m.cancelTag(tag)
}

func (m *BridgeManager) discover(allowTier2 bool) []ipc.CLIBridgeAgentStatus {
	ids := append([]string(nil), tier1Order...)
	ids = append(ids, tier2Order...)
	out := make([]ipc.CLIBridgeAgentStatus, 0, len(ids))
	for _, id := range ids {
		meta, ok := agentMetadata(id)
		if !ok {
			continue
		}
		st := ipc.CLIBridgeAgentStatus{
			ID:             id,
			DisplayName:    meta.DisplayName,
			Tier:           meta.Tier,
			SupportsVision: meta.SupportsVision,
			AuthHint:       meta.AuthHint,
		}
		bin := m.binOverride(id)
		if strings.TrimSpace(bin) == "" {
			bin = meta.DefaultBin
		}
		if _, err := exec.LookPath(bin); err == nil {
			st.Installed = true
		}
		if meta.Tier == 2 && !allowTier2 {
			st.ErrorKind = string(CLIBridgeErrorUnavailable)
			st.ErrorText = ErrCLITier2NotOptedIn.Error()
		}
		out = append(out, st)
	}
	return out
}

func (m *BridgeManager) probeAgent(ctx context.Context, id string, allowTier2 bool) (ipc.CLIBridgeAgentStatus, error) {
	id = normalizeCLIBridgeID(id)
	if id == "iflow" {
		cbe := newCLIBridgeError(CLIBridgeErrorUnavailable, id, 0, false, ErrCLIDiscontinued.Error(), ErrCLIDiscontinued)
		return ipc.CLIBridgeAgentStatus{ID: id, ErrorKind: string(cbe.Kind), ErrorText: cbe.Error()}, cbe
	}
	if isTier2CLIBridge(id) && !allowTier2 {
		cbe := newCLIBridgeError(CLIBridgeErrorUnavailable, id, 0, false, ErrCLITier2NotOptedIn.Error(), ErrCLITier2NotOptedIn)
		return ipc.CLIBridgeAgentStatus{ID: id, Tier: 2, ErrorKind: string(cbe.Kind), ErrorText: cbe.Error()}, cbe
	}
	// Explicit manual Probe always clears relevant cached capabilities and vision negative cache.
	pc := m.getProbeCache()
	pc.invalidate(id)
	switch id {
	case "codex":
		b := &CodexAppServerBridge{BinaryPath: m.binOverride("codex"), Timeout: m.timeout(), Deduper: m.deduperFor("codex"), probeCache: pc}
		return b.Probe(ctx), nil
	case "claude":
		b := &ClaudeCLIBridge{BinaryPath: m.binOverride("claude"), Timeout: m.timeout(), Deduper: m.deduperFor("claude"), probeCache: pc}
		return b.Probe(ctx), nil
	case "pi":
		b := &PiRPCBridge{BinaryPath: m.binOverride("pi"), Timeout: m.timeout(), Deduper: m.deduperFor("pi"), probeCache: pc}
		return b.Probe(ctx), nil
	default:
		spec, ok := acpAgentSpecs[id]
		if !ok {
			rawErr := fmt.Errorf("cli-bridge: unsupported agent %q", id)
			cbe := newCLIBridgeError(CLIBridgeErrorUnavailable, id, 0, false, rawErr.Error(), rawErr)
			return ipc.CLIBridgeAgentStatus{ID: id, ErrorKind: string(cbe.Kind), ErrorText: cbe.Error()}, cbe
		}
		c := &ACPClient{Spec: spec, BinaryPath: m.binOverride(id), Timeout: m.timeout()}
		return c.Probe(ctx), nil
	}
}

func (m *BridgeManager) runTurn(ctx context.Context, req ipc.CLIBridgeRequest) (string, error) {
	id := normalizeCLIBridgeID(req.AgentID)
	if id == "iflow" {
		return "", ErrCLIDiscontinued
	}
	if isTier2CLIBridge(id) && !req.AllowTier2OptIn {
		return "", ErrCLITier2NotOptedIn
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return "", errors.New("cli-bridge: prompt must not be empty")
	}
	if err := validateModelID(req.ModelID); err != nil {
		return "", err
	}
	if len(req.ImagePNG) > ipc.MaxCLIBridgeImageBytes {
		return "", fmt.Errorf("cli-bridge: image exceeds %d bytes limit", ipc.MaxCLIBridgeImageBytes)
	}
	if len(req.ImagePNG) > 0 && !req.PrivacyCertified {
		return "", errors.New("cli-bridge: image attachment refused (privacy exclusion not certified)")
	}
	pc := m.getProbeCache()
	switch id {
	case "codex":
		b := &CodexAppServerBridge{
			BinaryPath: m.binOverride("codex"),
			Timeout:    m.timeout(),
			Deduper:    m.deduperFor("codex"),
			probeCache: pc,
			pool:       m.getCodexPool(),
		}
		return b.Turn(ctx, req.ModelID, req.Prompt, req.ImagePNG, req.ImageSHA256)
	case "claude":
		b := &ClaudeCLIBridge{
			BinaryPath: m.binOverride("claude"),
			Timeout:    m.timeout(),
			Deduper:    m.deduperFor("claude"),
			probeCache: pc,
		}
		return b.TurnWithImage(ctx, req.Prompt, req.ModelID, req.ImagePNG, req.ImageSHA256)
	case "pi":
		b := &PiRPCBridge{
			BinaryPath: m.binOverride("pi"),
			Timeout:    m.timeout(),
			Deduper:    m.deduperFor("pi"),
			TaskID:     cliBridgeTaskIDFromContext(ctx),
			probeCache: pc,
			pool:       m.getPiPool(),
		}
		return b.TurnWithImage(ctx, req.ModelID, req.Prompt, req.ImagePNG, req.ImageSHA256)
	default:
		spec, ok := acpAgentSpecs[id]
		if !ok {
			return "", fmt.Errorf("cli-bridge: unsupported agent %q", id)
		}
		_, binKey, hasBinKey, binErr := resolveBinaryProbeKey(id, m.binOverride(id), spec.DefaultBin)
		if len(req.ImagePNG) > 0 && binErr == nil && hasBinKey {
			if _, negHit := pc.getVisionUnsupported(id, req.ModelID, binKey); negHit {
				return "", ErrCLIVisionUnsupported
			}
		}
		c := &ACPClient{Spec: spec, BinaryPath: m.binOverride(id), Timeout: m.timeout()}
		reply, err := c.Turn(ctx, req.ModelID, req.Prompt, req.ImagePNG, req.ImageSHA256)
		if err != nil && errors.Is(err, ErrCLIVisionUnsupported) && binErr == nil && hasBinKey && ctx.Err() == nil {
			pc.setVisionUnsupported(ctx, id, req.ModelID, binKey, err.Error(), defaultVisionUnsupportedTTL)
		}
		return reply, err
	}
}

func randomRequestTag() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("cb-%d", time.Now().UnixNano())
	}
	return "cb-" + hex.EncodeToString(b[:])
}

// Handle processes one sanitized ipc.CLIBridgeRequest fail-closed.
func (m *BridgeManager) Handle(ctx context.Context, req ipc.CLIBridgeRequest) ipc.CLIBridgeResponse {
	if len(req.ImagePNG) > ipc.MaxCLIBridgeImageBytes {
		return ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			ErrorKind:        string(CLIBridgeErrorProtocol),
			ErrorText:        fmt.Sprintf("cli-bridge: image exceeds %d bytes", ipc.MaxCLIBridgeImageBytes),
		}
	}
	if len(req.ImagePNG) > 0 && !req.PrivacyCertified {
		return ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			ErrorKind:        string(CLIBridgeErrorProtocol),
			ErrorText:        "cli-bridge: image attachment refused (privacy exclusion not certified)",
		}
	}

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "discover":
		return ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			Agents:           m.discover(req.AllowTier2OptIn),
		}

	case "probe":
		id := normalizeCLIBridgeID(req.AgentID)
		st, err := m.probeAgent(ctx, req.AgentID, req.AllowTier2OptIn)
		if st.ErrorText != "" && st.ErrorKind == "" {
			if cbe := classifyCLIBridgeMessage(id, st.ErrorText); cbe != nil {
				st.ErrorKind = string(cbe.Kind)
				st.ErrorText = cbe.Error()
			}
		}
		resp := ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			Agents:           []ipc.CLIBridgeAgentStatus{st},
		}
		if err != nil {
			cbe := classifyCLIBridgeError(id, err)
			resp.ErrorKind = string(cbe.Kind)
			resp.ErrorText = cbe.Error()
		} else if st.ErrorKind != "" {
			resp.ErrorKind = st.ErrorKind
		}
		return resp

	case "turn":
		id := normalizeCLIBridgeID(req.AgentID)
		taskID := cliBridgeTaskIDFromContext(ctx)
		tag := strings.TrimSpace(req.RequestTag)
		if tag == "" {
			tag = randomRequestTag()
		}
		turnCtx, cancel := context.WithCancel(ctx)
		turnID, err := m.registerActiveWithTask(tag, taskID, cancel)
		if err != nil {
			cancel()
			cbe := classifyCLIBridgeError(id, err)
			return ipc.CLIBridgeResponse{
				SupportedOnBuild: true,
				RequestTag:       tag,
				ErrorKind:        string(cbe.Kind),
				ErrorText:        cbe.Error(),
			}
		}
		defer func() {
			m.removeActive(tag, turnID)
			cancel()
		}()
		reply, err := m.runTurn(turnCtx, req)
		if err != nil {
			if taskID != "" {
				m.CloseTask(taskID)
			}
			cbe := classifyCLIBridgeError(id, err)
			return ipc.CLIBridgeResponse{
				SupportedOnBuild: true,
				RequestTag:       tag,
				ErrorKind:        string(cbe.Kind),
				ErrorText:        cbe.Error(),
			}
		}
		return ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			ReplyText:        reply,
			ModelUsed:        strings.TrimSpace(req.ModelID),
			RequestTag:       tag,
		}

	case "cancel":
		tag := strings.TrimSpace(req.RequestTag)
		if tag == "" {
			return ipc.CLIBridgeResponse{
				SupportedOnBuild: true,
				ErrorKind:        string(CLIBridgeErrorProtocol),
				ErrorText:        "cli-bridge: request_tag required for cancel",
			}
		}
		m.cancelTag(tag)
		return ipc.CLIBridgeResponse{SupportedOnBuild: true, RequestTag: tag}

	default:
		msg := sanitizeAndTruncateBridgeText(fmt.Sprintf("cli-bridge: unknown action %q", req.Action), maxBridgeErrorDetailRunes)
		return ipc.CLIBridgeResponse{
			SupportedOnBuild: true,
			ErrorKind:        string(CLIBridgeErrorProtocol),
			ErrorText:        msg,
		}
	}
}

// ExecutePlannerCLIBridge executes a single read-only Classic Planner turn via the selected official
// CLI bridge (zero HTTP endpoints, zero API keys, fail-closed on unsupported/error/empty reply).
func ExecutePlannerCLIBridge(ctx context.Context, agentID, modelID, prompt string, allowTier2 bool) (string, error) {
	return ExecutePlannerCLIBridgeWithImage(ctx, agentID, modelID, prompt, nil, "", false, allowTier2)
}

// ExecutePlannerCLIBridgeWithImage executes a single read-only Classic Planner turn with an optional
// privacy-certified bounded PNG attachment (<= ipc.MaxCLIBridgeImageBytes) and SHA-256 digest.
func ExecutePlannerCLIBridgeWithImage(ctx context.Context, agentID, modelID, prompt string, imagePNG []byte, imageSHA256 string, privacyCertified, allowTier2 bool) (string, error) {
	mgr := NewBridgeManager()
	defer mgr.Close()
	resp := mgr.Handle(ctx, ipc.CLIBridgeRequest{
		Action:           "turn",
		AgentID:          normalizeCLIBridgeID(agentID),
		ModelID:          strings.TrimSpace(modelID),
		Prompt:           prompt,
		ImagePNG:         imagePNG,
		ImageSHA256:      strings.TrimSpace(imageSHA256),
		PrivacyCertified: privacyCertified,
		AllowTier2OptIn:  allowTier2,
	})
	if resp.ErrorText != "" {
		kind := CLIBridgeErrorKind(resp.ErrorKind)
		if kind == "" {
			kind = CLIBridgeErrorProcessExit
		}
		return "", &CLIBridgeError{
			Kind:            kind,
			Provider:        normalizeCLIBridgeID(agentID),
			Retryable:       kind == CLIBridgeErrorQuotaRateLimit || kind == CLIBridgeErrorTimeout,
			SanitizedDetail: resp.ErrorText,
		}
	}
	if strings.TrimSpace(resp.ReplyText) == "" {
		return "", errors.New("cli-bridge: empty reply from planner CLI bridge")
	}
	return resp.ReplyText, nil
}
