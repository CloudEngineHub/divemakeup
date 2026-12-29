//go:build !mas && !msstore

package runtimehost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
)

// ADR-0006: Isolated Official CLI Subscription Bridge (strictly inside cmd/dive-runtime,
// excluded compile-time on mas/msstore builds; NEVER linked by cmd/dive or pure-core packages).

var (
	ErrCLIBinaryNotFound           = errors.New("cli-bridge: official CLI binary not found in PATH")
	ErrCLIToolLockUnsupported      = errors.New("cli-bridge: installed CLI version does not support mandatory read-only tool lock; refusing fail-closed")
	ErrCLIOutputTooLarge           = errors.New("cli-bridge: CLI stdout exceeded safety bound")
	ErrCLIPermissionViolation      = errors.New("cli-bridge: subprocess attempted forbidden tool/permission request; process group terminated")
	ErrCLITier2NotOptedIn          = errors.New("cli-bridge: Tier-2 CLI bridge requires explicit user opt-in")
	ErrCLIDiscontinued             = errors.New("cli-bridge: CLI agent is discontinued and permanently disabled")
	ErrCLIVisionUnsupported        = errors.New("cli-bridge: selected CLI bridge does not advertise image/vision support")
	ErrCLIModelUnsupported         = errors.New("cli-bridge: installed CLI version does not support --model flag; leave model empty to use CLI default")
	ErrCLITruncatedTurn            = errors.New("cli-bridge: subprocess exited before terminal completion event")
	ErrCLIBridgeUnsupportedOnStore = errors.New("cli-bridge: CLI subscription bridges are disabled in Store builds")
	errCLITransportWrite           = errors.New("cli-bridge: subprocess stdin write failed")
)

const maxPoolCloseWait = 2 * time.Second

func isCLITransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrCLIPermissionViolation) ||
		errors.Is(err, ErrCLIOutputTooLarge) ||
		errors.Is(err, ErrCLIModelUnsupported) ||
		errors.Is(err, ErrCLIVisionUnsupported) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, errCLITransportWrite) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, ErrCLITruncatedTurn) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "epipe") ||
		strings.Contains(low, "file already closed") ||
		strings.Contains(low, "pipe has been ended") ||
		strings.Contains(low, "pipe is being closed") ||
		strings.Contains(low, "no data is on the pipe")
}

type lineReadResult struct {
	line []byte
	err  error
}

func waitSessionClosed(ch <-chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case <-ch:
		return
	default:
	}
	t := time.NewTimer(maxPoolCloseWait)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	}
}

// CLIBridgeSupportedOnBuild reports whether official CLI bridges are compiled into this binary.
func CLIBridgeSupportedOnBuild() bool {
	return true
}

func classifyBuildSpecificBridgeSentinel(err error) (CLIBridgeErrorKind, bool) {
	switch {
	case errors.Is(err, ErrCLIVisionUnsupported):
		return CLIBridgeErrorVisionUnsupported, true
	case errors.Is(err, ErrCLIPermissionViolation),
		errors.Is(err, ErrCLIOutputTooLarge),
		errors.Is(err, ErrCLITruncatedTurn):
		return CLIBridgeErrorProtocol, true
	case errors.Is(err, ErrCLIBinaryNotFound),
		errors.Is(err, ErrCLIToolLockUnsupported),
		errors.Is(err, ErrCLITier2NotOptedIn),
		errors.Is(err, ErrCLIDiscontinued),
		errors.Is(err, ErrCLIModelUnsupported):
		return CLIBridgeErrorUnavailable, true
	default:
		return "", false
	}
}

const (
	maxCLIOutputBytes           = 512 * 1024
	defaultCLITimeout           = 45 * time.Second
	defaultProbeLimit           = 5 * time.Second
	defaultVisionUnsupportedTTL = 10 * time.Minute
	defaultWarmPoolIdleTTL      = 3 * time.Minute
)

type binaryProbeKey struct {
	agentID       string
	realPath      string
	mtimeUnixNano int64
	sizeBytes     int64
}

func resolveBinaryProbeKey(agentID, configured, fallback string) (resolvedPath string, key binaryProbeKey, ok bool, err error) {
	resolved, err := resolveCLIBinary(configured, fallback)
	if err != nil {
		return "", binaryProbeKey{}, false, err
	}
	realPath := resolved
	if evalPath, eErr := filepath.EvalSymlinks(resolved); eErr == nil && evalPath != "" {
		realPath = evalPath
	}
	fi, statErr := os.Stat(realPath)
	if statErr != nil {
		return resolved, binaryProbeKey{}, false, nil
	}
	return resolved, binaryProbeKey{
		agentID:       normalizeCLIBridgeID(agentID),
		realPath:      realPath,
		mtimeUnixNano: fi.ModTime().UnixNano(),
		sizeBytes:     fi.Size(),
	}, true, nil
}

func isUncacheableProbeError(ctx context.Context, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

type probeCacheEntry struct {
	caps     any
	err      error
	storedAt time.Time
}

type visionNegCacheEntry struct {
	modelID   string
	realPath  string
	mtime     int64
	size      int64
	reason    string
	expiresAt time.Time
}

type cliProbeCache struct {
	mu        sync.Mutex
	nowFunc   func() time.Time
	caps      map[binaryProbeKey]probeCacheEntry
	visionNeg map[string]visionNegCacheEntry
}

func newCLIProbeCache() *cliProbeCache {
	return &cliProbeCache{
		nowFunc:   time.Now,
		caps:      make(map[binaryProbeKey]probeCacheEntry),
		visionNeg: make(map[string]visionNegCacheEntry),
	}
}

func (c *cliProbeCache) now() time.Time {
	if c != nil && c.nowFunc != nil {
		return c.nowFunc()
	}
	return time.Now()
}

const (
	defaultProbeCachePositiveTTL = 15 * time.Minute
	defaultProbeCacheNegativeTTL = 30 * time.Second
)

func (c *cliProbeCache) getCaps(key binaryProbeKey) (any, error, bool) {
	if c == nil {
		return nil, nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.caps[key]
	if !ok {
		return nil, nil, false
	}
	ttl := defaultProbeCachePositiveTTL
	if entry.err != nil {
		ttl = defaultProbeCacheNegativeTTL
	}
	if !c.now().Before(entry.storedAt.Add(ttl)) {
		delete(c.caps, key)
		return nil, nil, false
	}
	return entry.caps, entry.err, true
}

func (c *cliProbeCache) setCaps(ctx context.Context, key binaryProbeKey, caps any, err error) {
	if c == nil || isUncacheableProbeError(ctx, err) {
		return
	}
	c.mu.Lock()
	if c.caps == nil {
		c.caps = make(map[binaryProbeKey]probeCacheEntry)
	}
	c.caps[key] = probeCacheEntry{
		caps:     caps,
		err:      err,
		storedAt: c.now(),
	}
	c.mu.Unlock()
}

func (c *cliProbeCache) getVisionUnsupported(agentID, modelID string, key binaryProbeKey) (string, bool) {
	if c == nil {
		return "", false
	}
	id := normalizeCLIBridgeID(agentID)
	model := strings.TrimSpace(modelID)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.visionNeg[id]
	if !ok {
		return "", false
	}
	if !c.now().Before(entry.expiresAt) ||
		entry.modelID != model ||
		entry.realPath != key.realPath ||
		entry.mtime != key.mtimeUnixNano ||
		entry.size != key.sizeBytes {
		delete(c.visionNeg, id)
		return "", false
	}
	return entry.reason, true
}

func (c *cliProbeCache) setVisionUnsupported(ctx context.Context, agentID, modelID string, key binaryProbeKey, reason string, ttl time.Duration) {
	if c == nil || (ctx != nil && ctx.Err() != nil) {
		return
	}
	if ttl <= 0 {
		ttl = defaultVisionUnsupportedTTL
	}
	id := normalizeCLIBridgeID(agentID)
	model := strings.TrimSpace(modelID)
	c.mu.Lock()
	if c.visionNeg == nil {
		c.visionNeg = make(map[string]visionNegCacheEntry)
	}
	c.visionNeg[id] = visionNegCacheEntry{
		modelID:   model,
		realPath:  key.realPath,
		mtime:     key.mtimeUnixNano,
		size:      key.sizeBytes,
		reason:    strings.TrimSpace(reason),
		expiresAt: c.now().Add(ttl),
	}
	c.mu.Unlock()
}

func (c *cliProbeCache) invalidate(agentIDs ...string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(agentIDs) == 0 {
		clear(c.caps)
		clear(c.visionNeg)
		return
	}
	clearAll := false
	targets := make(map[string]struct{}, len(agentIDs))
	for _, raw := range agentIDs {
		id := normalizeCLIBridgeID(raw)
		if id == "" {
			clearAll = true
			break
		}
		targets[id] = struct{}{}
	}
	if clearAll {
		clear(c.caps)
		clear(c.visionNeg)
		return
	}
	for k := range c.caps {
		if _, ok := targets[k.agentID]; ok {
			delete(c.caps, k)
		}
	}
	for id := range targets {
		delete(c.visionNeg, id)
	}
}

var safeChildEnvAllowlist = map[string]struct{}{
	"PATH":            {},
	"HOME":            {},
	"USER":            {},
	"LOGNAME":         {},
	"LANG":            {},
	"LC_ALL":          {},
	"LC_CTYPE":        {},
	"TERM":            {},
	"TMPDIR":          {},
	"XDG_CONFIG_HOME": {},
	"XDG_CACHE_HOME":  {},
	"XDG_STATE_HOME":  {},
	"USERPROFILE":     {},
	"APPDATA":         {},
	"LOCALAPPDATA":    {},
	"SYSTEMROOT":      {},
	"COMSPEC":         {},
	"WINDIR":          {},
}

// MinimalChildEnv filters an environment slice down to a strict non-secret allowlist,
// stripping ALL *_API_KEY, *_TOKEN, *_SECRET, OPENAI_*, ANTHROPIC_*, GEMINI_*, QWEN_*, CF_*
// variables so an untrusted screen prompt can never exfiltrate host credentials (ADR-0006 / BOT-HARI-01).
func MinimalChildEnv(environ []string) []string {
	out := make([]string, 0, 16)
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(k))
		if _, allowed := safeChildEnvAllowlist[upper]; allowed {
			out = append(out, kv)
		}
	}
	return out
}

// PrepareReadOnlyWorkdir creates an isolated empty working directory with 0500 permissions
// on POSIX hosts so relative file writes fail at the OS layer (ADR-0006).
func PrepareReadOnlyWorkdir() (dir string, cleanup func(), err error) {
	tmp, err := os.MkdirTemp("", "dive-cli-ro-*")
	if err != nil {
		return "", nil, err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0o500); err != nil {
			_ = os.RemoveAll(tmp)
			return "", nil, err
		}
	}
	return tmp, func() {
		if runtime.GOOS != "windows" {
			_ = os.Chmod(tmp, 0o700)
		}
		_ = os.RemoveAll(tmp)
	}, nil
}

// FrameDeduper provides standalone SHA-256 frame-change tracking.
// Stateless one-shot CLI invocations always receive the current step's screenshot.
type FrameDeduper struct {
	mu       sync.Mutex
	lastHash string
}

// CheckAndMark returns (digest, unchanged).
func (d *FrameDeduper) CheckAndMark(frameBytes []byte) (string, bool) {
	sum := sha256.Sum256(frameBytes)
	digest := hex.EncodeToString(sum[:])
	d.mu.Lock()
	defer d.mu.Unlock()
	if digest == d.lastHash {
		return digest, true
	}
	d.lastHash = digest
	return digest, false
}

func verifyImageDigest(img []byte, declaredSHA256 string) (string, error) {
	sum := sha256.Sum256(img)
	actual := hex.EncodeToString(sum[:])
	decl := strings.ToLower(strings.TrimSpace(declaredSHA256))
	if decl != "" && decl != actual {
		return "", errors.New("cli-bridge: image SHA-256 digest mismatch")
	}
	return actual, nil
}

func normalizeCLIBridgeID(raw string) string {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "none" {
		return ""
	}
	return id
}

func isTier2CLIBridge(id string) bool {
	switch normalizeCLIBridgeID(id) {
	case "agy", "kimi", "cursor", "copilot", "gemini", "qoder", "codebuddy", "qwen-code":
		return true
	default:
		return false
	}
}

func validateModelID(modelID string) error {
	if err := config.ValidateCLIBridgeModelID(modelID); err != nil {
		return fmt.Errorf("cli-bridge: %w", err)
	}
	return nil
}

func isWordLikeByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isFlagEndDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '=', ',', ':', ';', ')', ']', '}', '>', '|', '/', '.':
		return true
	default:
		return false
	}
}

// hasHelpToken performs case-insensitive boundary-aware flag/token matching so negative flags
// like "--no-sandbox" never match "--sandbox" and substrings like "explain" never match "plan".
func hasHelpToken(helpText, token string) bool {
	hay := strings.ToLower(helpText)
	needle := strings.ToLower(strings.TrimSpace(token))
	if needle == "" {
		return false
	}
	isFlag := strings.HasPrefix(needle, "-")
	for off := 0; off <= len(hay)-len(needle); {
		idx := strings.Index(hay[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		end := pos + len(needle)
		beforeOK := pos == 0 || !isWordLikeByte(hay[pos-1])
		var afterOK bool
		if isFlag {
			afterOK = end == len(hay) || isFlagEndDelim(hay[end])
		} else {
			afterOK = end == len(hay) || !isWordLikeByte(hay[end])
		}
		if beforeOK && afterOK {
			return true
		}
		off = pos + 1
	}
	return false
}

func hasHelpTokenGroup(helpText string, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	if len(tokens) == 1 {
		return hasHelpToken(helpText, tokens[0])
	}
	for _, line := range strings.Split(helpText, "\n") {
		matched := true
		for _, tok := range tokens {
			if !hasHelpToken(line, tok) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func resolveCLIBinary(configured, fallback string) (string, error) {
	bin := strings.TrimSpace(configured)
	if bin == "" {
		bin = fallback
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrCLIBinaryNotFound, bin)
	}
	return resolved, nil
}

func runBoundedProbeCommand(ctx context.Context, resolvedBin string, args []string, extraEnv []string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = defaultProbeLimit
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	workdir, cleanupDir, dirErr := PrepareReadOnlyWorkdir()
	if dirErr != nil {
		return "", dirErr
	}
	defer cleanupDir()
	cmd := exec.CommandContext(pctx, resolvedBin, args...)
	configureIsolatedProcGroup(cmd)
	cmd.Dir = workdir
	cmd.Stdin = bytes.NewReader(nil)
	env := MinimalChildEnv(os.Environ())
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, max: 16 * 1024}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	rawOut, _ := io.ReadAll(io.LimitReader(stdout, 64*1024))
	waitErr := cmd.Wait()
	combined := strings.TrimSpace(string(rawOut))
	if errText := strings.TrimSpace(stderrBuf.String()); errText != "" {
		if combined != "" {
			combined += "\n" + errText
		} else {
			combined = errText
		}
	}
	if pctx.Err() != nil {
		return combined, pctx.Err()
	}
	return combined, waitErr
}

func probeCLIVersion(ctx context.Context, resolvedBin string) string {
	out, err := runBoundedProbeCommand(ctx, resolvedBin, []string{"--version"}, nil, 3*time.Second)
	if err != nil && out == "" {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if t := sanitizeAndTruncateBridgeText(line, maxBridgeVersionRunes); t != "" {
			return t
		}
	}
	return ""
}

// readBoundedLine reads one newline-terminated line up to maxBytes without bufio.Scanner's 64 KiB ceiling.
func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > maxBytes {
			return nil, ErrCLIOutputTooLarge
		}
		line = append(line, chunk...)
		if err == nil {
			return bytes.TrimSpace(line), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(bytes.TrimSpace(line)) > 0 {
				return bytes.TrimSpace(line), nil
			}
			return nil, io.EOF
		}
		return nil, err
	}
}

func writeJSONLine(w io.Writer, msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

// CodexReadOnlyArgs returns the ADR-0006 mandatory read-only arguments for official codex CLI:
// sandbox_mode="read-only", web_search="disabled", shell_tool=false, apps=false.
func CodexReadOnlyArgs() []string {
	return codexReadOnlyArgsWithFlags([]string{"--stdio"})
}

// ClaudeCLIBridge invokes the official installed `claude` CLI in strict zero-tool read-only mode.
type ClaudeCLIBridge struct {
	BinaryPath string
	Timeout    time.Duration
	Deduper    *FrameDeduper
	probeCache *cliProbeCache
}

type claudeProbeCaps struct {
	ResolvedPath  string
	Version       string
	HasModel      bool
	HasStreamJSON bool
}

func (b *ClaudeCLIBridge) probeDetailed(ctx context.Context) (claudeProbeCaps, error) {
	caps, _, _, err := b.probeDetailedWithKey(ctx)
	return caps, err
}

func (b *ClaudeCLIBridge) probeDetailedWithKey(ctx context.Context) (claudeProbeCaps, binaryProbeKey, bool, error) {
	resolved, key, keyOK, err := resolveBinaryProbeKey("claude", b.BinaryPath, "claude")
	if err != nil {
		return claudeProbeCaps{}, binaryProbeKey{}, false, err
	}
	if b.probeCache != nil && keyOK {
		if cached, cErr, hit := b.probeCache.getCaps(key); hit {
			if cErr != nil {
				return claudeProbeCaps{}, key, true, cErr
			}
			if caps, ok := cached.(claudeProbeCaps); ok {
				return caps, key, true, nil
			}
		}
	}
	helpText, helpErr := runBoundedProbeCommand(ctx, resolved, []string{"--help"}, nil, defaultProbeLimit)
	if isUncacheableProbeError(ctx, helpErr) {
		if helpErr == nil {
			helpErr = ctx.Err()
		}
		return claudeProbeCaps{}, key, keyOK, helpErr
	}
	for _, reqFlag := range []string{
		"--tools",
		"--permission-mode",
		"--strict-mcp-config",
		"--mcp-config",
		"--disable-slash-commands",
	} {
		if !hasHelpToken(helpText, reqFlag) {
			uErr := fmt.Errorf("%w: claude missing required flag %s", ErrCLIToolLockUnsupported, reqFlag)
			if b.probeCache != nil && keyOK {
				b.probeCache.setCaps(ctx, key, nil, uErr)
			}
			return claudeProbeCaps{}, key, keyOK, uErr
		}
	}
	caps := claudeProbeCaps{
		ResolvedPath: resolved,
		Version:      probeCLIVersion(ctx, resolved),
		HasModel:     hasHelpToken(helpText, "--model"),
		HasStreamJSON: hasHelpToken(helpText, "--input-format") &&
			hasHelpToken(helpText, "--output-format") &&
			hasHelpToken(helpText, "stream-json") &&
			hasHelpToken(helpText, "--verbose"),
	}
	if b.probeCache != nil && keyOK {
		b.probeCache.setCaps(ctx, key, caps, nil)
	}
	return caps, key, keyOK, nil
}

// ProbeReadOnlySupport verifies the installed claude CLI binary supports all mandatory read-only
// tool-lock flags (--tools, --permission-mode, --strict-mcp-config, --mcp-config,
// --disable-slash-commands) before any prompt is ever sent, failing closed otherwise (Pi P0-2 / ADR-0006).
func (b *ClaudeCLIBridge) ProbeReadOnlySupport(ctx context.Context) error {
	_, err := b.probeDetailed(ctx)
	return err
}

// Probe returns honest read-only capability status for Claude Code CLI.
// SupportsVision is true only when the installed CLI advertises stream-json input/output flags.
func (b *ClaudeCLIBridge) Probe(ctx context.Context) ipc.CLIBridgeAgentStatus {
	st := ipc.CLIBridgeAgentStatus{
		ID:             "claude",
		DisplayName:    "Claude Code CLI",
		Tier:           1,
		SupportsVision: false,
		AuthHint:       "Sign in with 'claude' in terminal first",
	}
	caps, err := b.probeDetailed(ctx)
	if err != nil {
		st.Installed = !errors.Is(err, ErrCLIBinaryNotFound)
		applyBridgeErrorToStatus(&st, err)
		return st
	}
	st.Installed = true
	st.Version = caps.Version
	st.SupportsVision = caps.HasStreamJSON
	st.ReadOnlyVerified = true
	return st
}

// PlanOnce sends a pure-text read-only planning prompt to `claude --print --tools "" --permission-mode plan`
// inside an empty 0500 directory with MinimalChildEnv, mandatory isolated empty MCP config,
// disabled slash commands, process-group isolation, and bounded JSON output.
func (b *ClaudeCLIBridge) PlanOnce(ctx context.Context, prompt string) (string, error) {
	return b.Turn(ctx, prompt, "")
}

// Turn runs a hardened single-turn text-only Claude Code CLI request.
func (b *ClaudeCLIBridge) Turn(ctx context.Context, prompt, modelID string) (string, error) {
	return b.TurnWithImage(ctx, prompt, modelID, nil, "")
}

func prepareClaudeEmptyMCPConfig() (path string, cleanup func(), err error) {
	mcpDir, mErr := os.MkdirTemp("", "dive-claude-mcp-*")
	if mErr != nil {
		return "", nil, mErr
	}
	_ = os.Chmod(mcpDir, 0o700)
	emptyMCPPath := filepath.Join(mcpDir, "empty-mcp.json")
	if wErr := os.WriteFile(emptyMCPPath, []byte(`{"mcpServers":{}}`), 0o400); wErr != nil {
		_ = os.RemoveAll(mcpDir)
		return "", nil, wErr
	}
	return emptyMCPPath, func() { _ = os.RemoveAll(mcpDir) }, nil
}

// TurnWithImage runs a hardened single-turn Claude Code CLI request with an optional verified PNG
// attachment using `--input-format stream-json --output-format stream-json --verbose`.
// If stream-json is unsupported on the installed CLI version or fails during execution (excluding
// permission violations, output bounds, or context cancellation), it cleanly falls back to the
// existing text-only `claude --print --tools ""` invocation with a clear omission note.
func (b *ClaudeCLIBridge) TurnWithImage(ctx context.Context, prompt, modelID string, imagePNG []byte, imageSHA256 string) (string, error) {
	if err := validateModelID(modelID); err != nil {
		return "", err
	}
	if len(imagePNG) > ipc.MaxCLIBridgeImageBytes {
		return "", fmt.Errorf("cli-bridge claude: image exceeds %d bytes limit", ipc.MaxCLIBridgeImageBytes)
	}
	if len(imagePNG) > 0 {
		if _, err := verifyImageDigest(imagePNG, imageSHA256); err != nil {
			return "", err
		}
	}
	caps, key, keyOK, err := b.probeDetailedWithKey(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(modelID) != "" && !caps.HasModel {
		return "", fmt.Errorf("%w: claude", ErrCLIModelUnsupported)
	}
	if len(imagePNG) == 0 {
		return b.runTextTurn(ctx, caps, prompt, modelID)
	}
	if !caps.HasStreamJSON {
		fallbackPrompt := prompt + "\nScreenshot omitted: installed Claude CLI does not support stream-json image input (fell back to text-only mode).\n"
		return b.runTextTurn(ctx, caps, fallbackPrompt, modelID)
	}
	if b.probeCache != nil && keyOK {
		if _, negHit := b.probeCache.getVisionUnsupported("claude", modelID, key); negHit {
			fallbackPrompt := prompt + "\nScreenshot omitted: Claude CLI stream-json image input failed (fell back to text-only mode).\n"
			return b.runTextTurn(ctx, caps, fallbackPrompt, modelID)
		}
	}
	reply, err := b.runStreamJSONTurn(ctx, caps, prompt, modelID, imagePNG)
	if err != nil {
		if errors.Is(err, ErrCLIPermissionViolation) ||
			errors.Is(err, ErrCLIOutputTooLarge) ||
			errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) ||
			ctx.Err() != nil {
			return "", err
		}
		if b.probeCache != nil && keyOK && (errors.Is(err, ErrCLIVisionUnsupported) || isImageUnsupportedError(err.Error())) {
			b.probeCache.setVisionUnsupported(ctx, "claude", modelID, key, err.Error(), defaultVisionUnsupportedTTL)
		}
		fallbackPrompt := prompt + "\nScreenshot omitted: Claude CLI stream-json image input failed (fell back to text-only mode).\n"
		return b.runTextTurn(ctx, caps, fallbackPrompt, modelID)
	}
	return reply, nil
}

func (b *ClaudeCLIBridge) runTextTurn(ctx context.Context, caps claudeProbeCaps, prompt, modelID string) (string, error) {
	workdir, cleanup, err := PrepareReadOnlyWorkdir()
	if err != nil {
		return "", err
	}
	defer cleanup()

	emptyMCPPath, cleanupMCP, err := prepareClaudeEmptyMCPConfig()
	if err != nil {
		return "", err
	}
	defer cleanupMCP()

	args := []string{
		"--print",
		"--tools", "",
		"--permission-mode", "plan",
		"--output-format", "json",
		"--strict-mcp-config", "--mcp-config", emptyMCPPath, "--disable-slash-commands",
	}
	if m := strings.TrimSpace(modelID); m != "" {
		args = append(args, "--model", m)
	}

	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Pass untrusted prompt strictly via stdin (NEVER argv) so screen text cannot inject CLI flags
	// or leak via process listings (Pi P1-4 / ADR-0006).
	cmd := exec.CommandContext(rctx, caps.ResolvedPath, args...)
	configureIsolatedProcGroup(cmd)
	cmd.Dir = workdir
	cmd.Env = MinimalChildEnv(os.Environ())
	cmd.Stdin = strings.NewReader(prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr lockedStderrBuffer
	stderr.max = 16 * 1024
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxCLIOutputBytes+1))
	waitErr := cmd.Wait()
	if readErr != nil {
		return "", readErr
	}
	if len(raw) > maxCLIOutputBytes {
		return "", ErrCLIOutputTooLarge
	}
	if waitErr != nil {
		headline := fmt.Sprintf("cli-bridge claude exited with error: %v", waitErr)
		return "", formatCLIBridgeErrorWithStderr("claude", headline, stderr.String(), waitErr)
	}
	var parsed struct {
		Result string `json:"result"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &parsed); err != nil {
		return "", errors.New("cli-bridge claude: malformed JSON output")
	}
	if strings.TrimSpace(parsed.Result) != "" {
		return strings.TrimSpace(parsed.Result), nil
	}
	return strings.TrimSpace(parsed.Text), nil
}

func (b *ClaudeCLIBridge) runStreamJSONTurn(ctx context.Context, caps claudeProbeCaps, prompt, modelID string, imagePNG []byte) (string, error) {
	workdir, cleanup, err := PrepareReadOnlyWorkdir()
	if err != nil {
		return "", err
	}
	defer cleanup()

	emptyMCPPath, cleanupMCP, err := prepareClaudeEmptyMCPConfig()
	if err != nil {
		return "", err
	}
	defer cleanupMCP()

	args := []string{
		"--print",
		"--tools", "",
		"--permission-mode", "plan",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--strict-mcp-config", "--mcp-config", emptyMCPPath, "--disable-slash-commands",
	}
	if m := strings.TrimSpace(modelID); m != "" {
		args = append(args, "--model", m)
	}

	timeout := b.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(rctx, caps.ResolvedPath, args...)
	configureIsolatedProcGroup(cmd)
	cmd.Dir = workdir
	cmd.Env = MinimalChildEnv(os.Environ())

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr lockedStderrBuffer
	stderr.max = 16 * 1024
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	defer func() {
		_ = stdin.Close()
		killProcGroup(cmd)
		_ = cmd.Wait()
	}()

	userMsg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": "image/png",
						"data":       base64.StdEncoding.EncodeToString(imagePNG),
					},
				},
				{
					"type": "text",
					"text": prompt,
				},
			},
		},
	}
	if err := writeJSONLine(stdin, userMsg); err != nil {
		return "", err
	}
	_ = stdin.Close()

	reader := bufio.NewReaderSize(stdout, 16*1024)
	var assistantText strings.Builder
	var totalBytes int
	for {
		line, err := readBoundedLine(reader, maxCLIOutputBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if errText := stderr.String(); strings.TrimSpace(errText) != "" {
					return "", formatCLIBridgeErrorWithStderr("claude", ErrCLITruncatedTurn.Error(), errText, ErrCLITruncatedTurn)
				}
				return "", ErrCLITruncatedTurn
			}
			return "", err
		}
		totalBytes += len(line)
		if totalBytes > maxCLIOutputBytes {
			killProcGroup(cmd)
			return "", ErrCLIOutputTooLarge
		}
		if len(line) == 0 {
			continue
		}
		var evt struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			IsError bool   `json:"is_error"`
			Result  string `json:"result"`
			Text    string `json:"text"`
			Error   string `json:"error"`
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &evt); err != nil {
			continue
		}
		switch evt.Type {
		case "control_request":
			killProcGroup(cmd)
			return "", ErrCLIPermissionViolation
		case "assistant":
			for _, c := range evt.Message.Content {
				if c.Type == "tool_use" {
					killProcGroup(cmd)
					return "", ErrCLIPermissionViolation
				}
				if c.Type == "text" && c.Text != "" {
					if assistantText.Len()+len(c.Text) > maxCLIOutputBytes {
						killProcGroup(cmd)
						return "", ErrCLIOutputTooLarge
					}
					assistantText.WriteString(c.Text)
				}
			}
		case "result":
			if evt.IsError || strings.HasPrefix(strings.ToLower(strings.TrimSpace(evt.Subtype)), "error") || strings.TrimSpace(evt.Error) != "" {
				detail := strings.TrimSpace(evt.Error)
				if detail == "" {
					detail = strings.TrimSpace(evt.Result)
				}
				if detail == "" {
					detail = evt.Subtype
				}
				return "", formatCLIBridgeErrorWithStderr("claude", fmt.Sprintf("cli-bridge claude stream-json error: %s", detail), stderr.String(), nil)
			}
			if t := strings.TrimSpace(evt.Result); t != "" {
				return t, nil
			}
			if t := strings.TrimSpace(evt.Text); t != "" {
				return t, nil
			}
			return strings.TrimSpace(assistantText.String()), nil
		}
	}
}

type lockedStderrBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (l *lockedStderrBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	l.mu.Lock()
	defer l.mu.Unlock()
	rem := l.max - l.buf.Len()
	if rem <= 0 {
		return origLen, nil
	}
	if len(p) > rem {
		p = p[:rem]
	}
	_, err := l.buf.Write(p)
	if err != nil {
		return 0, err
	}
	return origLen, nil
}

func (l *lockedStderrBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (l *lockedStderrBuffer) Reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.buf.Reset()
	l.mu.Unlock()
}

type limitedWriter struct {
	w   io.Writer
	max int
	n   int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	if l.n >= l.max {
		return origLen, nil
	}
	rem := l.max - l.n
	if len(p) > rem {
		p = p[:rem]
	}
	n, err := l.w.Write(p)
	l.n += n
	if err != nil {
		return n, err
	}
	return origLen, nil
}
