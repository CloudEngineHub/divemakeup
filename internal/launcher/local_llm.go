package launcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
)

// Closed error sentinels for LocalLLMManager (Codex P1-6: never expose raw URLs, presigned query
// parameters, filesystem paths, or raw child stderr across IPC or UI status fields).
var (
	errLocalDisallowedHost              = errors.New("local_llm: disallowed download host")
	errLocalTooManyRedirects            = errors.New("local_llm: too many HTTP redirects")
	errLocalSHA256Required              = errors.New("local_llm: missing 64-hex SHA-256 digest")
	errLocalSHA256Mismatch              = errors.New("local_llm: SHA-256 mismatch")
	errLocalSymlinkBlocked              = errors.New("local_llm: symlink path blocked")
	errLocalUnsupportedPlatform         = errors.New("local_llm: unsupported platform for prebuilt runtime")
	errLocalRuntimeMissing              = errors.New("local_llm: runtime binary missing")
	errLocalUnknownModel                = errors.New("local_llm: unknown model")
	errLocalModelNotDownloaded          = errors.New("local_llm: model not downloaded")
	errLocalInvalidAccelerator          = errors.New("local_llm: invalid accelerator")
	errLocalInvalidGGUFPath             = errors.New("local_llm: invalid gguf path")
	errLocalPortUnavailable             = errors.New("local_llm: loopback port unavailable")
	errLocalProcessStartFailed          = errors.New("local_llm: process start failed")
	errLocalProcessExited               = errors.New("local_llm: process exited prematurely")
	errLocalHealthTimeout               = errors.New("local_llm: health check timed out")
	errLocalTokenPersistFailed          = errors.New("local_llm: token persist failed")
	errLocalManagerClosed               = errors.New("local_llm: manager closed")
	errLocalDownloadInProgress          = errors.New("local_llm: download already in progress")
	errLocalDiskIO                      = errors.New("local_llm: local file IO failed")
	errLocalDiskFull                    = errors.New("disk_full: local_llm insufficient free disk space")
	errLocalRuntimeProbeFailed          = errors.New("local_llm: runtime binary probe failed")
	errLocalStoreExternalBinaryDisabled = errors.New("local_llm: external runtime binary download disabled in store build")
)

type localHTTPStatusError struct {
	Code int
}

func wrapLocalLLMDiskIO(op string, err error) error {
	if isDiskFullError(err) {
		return fmt.Errorf("%w: %s", errLocalDiskFull, op)
	}
	return fmt.Errorf("%w: %s", errLocalDiskIO, op)
}

func (e localHTTPStatusError) Error() string {
	return fmt.Sprintf("local_llm: download HTTP %d", e.Code)
}

// classifyLocalLLMError maps any internal error to a closed, short, secret-free error code safe
// for IPC transmission and UI localization. Never includes raw URLs, query strings, paths, or stderr.
func classifyLocalLLMError(err error) string {
	if err == nil {
		return ""
	}
	var httpErr localHTTPStatusError
	if errors.As(err, &httpErr) && httpErr.Code >= 100 && httpErr.Code <= 599 {
		return fmt.Sprintf("local_llm_err:http_status:%d", httpErr.Code)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "local_llm_err:canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "local_llm_err:network_timeout"
	case errors.Is(err, errLocalDisallowedHost):
		return "local_llm_err:disallowed_host"
	case errors.Is(err, errLocalTooManyRedirects):
		return "local_llm_err:too_many_redirects"
	case errors.Is(err, errLocalSHA256Required):
		return "local_llm_err:sha256_required"
	case errors.Is(err, errLocalSHA256Mismatch):
		return "local_llm_err:sha256_mismatch"
	case errors.Is(err, errLocalSymlinkBlocked):
		return "local_llm_err:symlink_blocked"
	case errors.Is(err, errLocalUnsupportedPlatform):
		return "local_llm_err:unsupported_platform"
	case errors.Is(err, errLocalRuntimeMissing):
		return "local_llm_err:runtime_missing"
	case errors.Is(err, errLocalUnknownModel):
		return "local_llm_err:unknown_model"
	case errors.Is(err, errLocalModelNotDownloaded):
		return "local_llm_err:model_missing"
	case errors.Is(err, errLocalInvalidAccelerator):
		return "local_llm_err:invalid_accelerator"
	case errors.Is(err, errLocalInvalidGGUFPath):
		return "local_llm_err:invalid_gguf_path"
	case errors.Is(err, errLocalPortUnavailable):
		return "local_llm_err:port_unavailable"
	case errors.Is(err, errLocalProcessStartFailed):
		return "local_llm_err:process_start_failed"
	case errors.Is(err, errLocalProcessExited):
		return "local_llm_err:process_exited"
	case errors.Is(err, errLocalHealthTimeout):
		return "local_llm_err:health_timeout"
	case errors.Is(err, errLocalTokenPersistFailed):
		return "local_llm_err:token_persist_failed"
	case errors.Is(err, errLocalManagerClosed):
		return "local_llm_err:manager_closed"
	case errors.Is(err, errLocalDownloadInProgress):
		return "local_llm_err:download_in_progress"
	case errors.Is(err, errLocalDiskFull), isDiskFullError(err):
		return "local_disk_full"
	case errors.Is(err, errLocalDiskIO):
		return "local_llm_err:disk_io"
	case errors.Is(err, errLocalRuntimeProbeFailed):
		return "local_llm_err:runtime_probe_failed"
	case errors.Is(err, errLocalStoreExternalBinaryDisabled):
		return "local_llm_err:store_external_binary_disabled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "local_llm_err:network_timeout"
		}
		return "local_llm_err:network_unreachable"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return "local_llm_err:network_timeout"
		}
		return "local_llm_err:network_unreachable"
	}
	return "local_llm_err:internal"
}

const (
	maxLocalLLMRedirects                 = 10
	maxExtractedRuntimeMB                = 256
	maxRuntimeArchiveSymlinks            = 64
	maxRuntimeSymlinkHops                = 4
	localDiskHeadroomBytes        uint64 = 256 * 1024 * 1024
	maxModelDownloadBytes         int64  = 64 * 1024 * 1024 * 1024
	defaultLocalLLMStartupTimeout        = 120 * time.Second
	runtimeManifestFilename              = ".runtime-manifest.json"
)

// LocalLLMManager manages Dive Makeup's embedded loopback-only MIT llama-server process
// and curated GGUF + mmproj vision model storage strictly inside cmd/dive-launcher.
// Supports both packaging modes:
//   - "bundled": preloaded runtime + model shipped inside app resources (offline out-of-the-box)
//   - "thin": lightweight app package with on-demand SHA-256-verified HTTPS download into user cache
type LocalLLMManager struct {
	binDir      string
	cacheDir    string
	launcherBin string
	guard       *ChildGuard
	logger      *slog.Logger
	httpCli     *http.Client

	lifecycleMu sync.Mutex // serializes Start / Stop / Close so concurrent calls never orphan children

	probeFn        func(ctx context.Context, binPath string) error
	diskFreeFn     func(dir string) (uint64, bool)
	startupTimeout time.Duration

	mu               sync.Mutex
	closed           bool
	proc             *managedProc
	reaper           *parentDeathReaper
	apiToken         []byte
	runningPort      int
	loadedModelID    string
	servedAlias      string
	startCancel      context.CancelFunc
	downloadingID    string
	downloadPercent  int
	downloadStatus   string
	downloadCancel   context.CancelFunc
	downloadGen      uint64
	downloadDone     chan struct{}
	activeWorkerDone chan struct{}
	lastErr          string

	dlWg sync.WaitGroup
}

// SetLauncherBinary records the verified dive-launcher executable path used for macOS/BSD
// pipe-EOF parent-death guardian spawning.
func (m *LocalLLMManager) SetLauncherBinary(path string) {
	m.mu.Lock()
	m.launcherBin = strings.TrimSpace(path)
	m.mu.Unlock()
}

// TokenFilePath returns the 0600 port-bound token file path for authenticating local clients
// against the managed llama-server instance.
func (m *LocalLLMManager) TokenFilePath() string {
	return filepath.Join(m.cacheDir, "runtime.token")
}

// NewLocalLLMManager creates a LocalLLMManager resolving bundled resources next to binDir
// (or ../Resources/local-llm on macOS .app bundles) and user-writable cache under cacheDir.
func NewLocalLLMManager(binDir, cacheDir string, guard *ChildGuard, logger *slog.Logger) *LocalLLMManager {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if strings.TrimSpace(cacheDir) == "" {
		if base, err := os.UserCacheDir(); err == nil && base != "" {
			cacheDir = filepath.Join(base, "DiveMakeup", "local-llm")
		} else {
			cacheDir = filepath.Join(os.TempDir(), "DiveMakeup-local-llm")
		}
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	cli := &http.Client{
		Transport: tr,
		Timeout:   0, // Downloads use explicit request context cancellation
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxLocalLLMRedirects {
				return errLocalTooManyRedirects
			}
			return validateAllowedDownloadURL(req.URL.String())
		},
	}
	return &LocalLLMManager{
		binDir:   filepath.Clean(binDir),
		cacheDir: filepath.Clean(cacheDir),
		guard:    guard,
		logger:   logger,
		httpCli:  cli,
	}
}

func llamaServerBinaryName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

func (m *LocalLLMManager) bundledRoots() []string {
	roots := []string{}
	if m.binDir != "" && m.binDir != "." {
		roots = append(roots, filepath.Join(m.binDir, "local-llm"))
		// macOS .app bundle: Contents/MacOS/dive-launcher -> Contents/Resources/local-llm
		roots = append(roots, filepath.Join(filepath.Dir(m.binDir), "Resources", "local-llm"))
	}
	return roots
}

func isRegularFile(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular() && fi.Size() > 0
}

// resolveRuntimeBinary locates llama-server in bundled resources first, then user cache.
func (m *LocalLLMManager) resolveRuntimeBinary() (path string, isBundled bool) {
	name := llamaServerBinaryName()
	for _, root := range m.bundledRoots() {
		for _, cand := range []string{
			filepath.Join(root, "bin", name),
			filepath.Join(root, name),
		} {
			if isRegularFile(cand) {
				return cand, true
			}
		}
	}
	cached := filepath.Join(m.cacheDir, "bin", name)
	if isRegularFile(cached) {
		return cached, false
	}
	return "", false
}

// resolveModelFiles locates a curated model's GGUF (+ optional mmproj) in bundled resources or user cache.
func (m *LocalLLMManager) resolveModelFiles(spec config.LocalModelSpec) (ggufPath, mmprojPath string, isBundled bool, ok bool) {
	checkDir := func(modelsDir string) (string, string, bool) {
		g := filepath.Join(modelsDir, spec.GGUFFile)
		if !isRegularFile(g) {
			return "", "", false
		}
		mm := ""
		if spec.MMProjFile != "" {
			mmCand := filepath.Join(modelsDir, spec.MMProjFile)
			if !isRegularFile(mmCand) {
				return "", "", false
			}
			mm = mmCand
		}
		return g, mm, true
	}
	for _, root := range m.bundledRoots() {
		if g, mm, found := checkDir(filepath.Join(root, "models")); found {
			return g, mm, true, true
		}
	}
	if g, mm, found := checkDir(filepath.Join(m.cacheDir, "models")); found {
		return g, mm, false, true
	}
	return "", "", false, false
}

func detectLocalAcceleratorLabel() string {
	switch runtime.GOOS {
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "Apple Metal"
		}
		return "macOS CPU"
	case "windows":
		if _, err := exec.LookPath("nvidia-smi.exe"); err == nil {
			return "CUDA / Vulkan"
		}
		return "Vulkan / CPU"
	default:
		if _, err := exec.LookPath("nvidia-smi"); err == nil {
			return "CUDA / Vulkan"
		}
		return "Vulkan / CPU"
	}
}

// Status returns a sanitized snapshot of runtime flavor (thin vs bundled), running process,
// downloaded models, and active download progress.
func (m *LocalLLMManager) Status() ipc.LocalLLMStatusPayload {
	rtPath, rtBundled := m.resolveRuntimeBinary()
	hasBundledModel := false
	downloaded := make([]string, 0, 4)
	for _, spec := range config.CuratedLocalModels() {
		if _, _, bnd, ok := m.resolveModelFiles(spec); ok {
			downloaded = append(downloaded, spec.ID)
			if bnd {
				hasBundledModel = true
			}
		}
	}
	sort.Strings(downloaded)
	flavor := "thin"
	if rtBundled || hasBundledModel {
		flavor = "bundled"
	}

	m.mu.Lock()
	running := m.proc != nil && m.runningPort > 0
	if running {
		if exited, _ := m.proc.waitTimeout(1 * time.Millisecond); exited {
			m.proc = nil
			m.runningPort = 0
			m.loadedModelID = ""
			m.servedAlias = ""
			running = false
		}
	}
	port := m.runningPort
	loaded := m.loadedModelID
	alias := m.servedAlias
	dlID := m.downloadingID
	dlPct := m.downloadPercent
	dlStatus := m.downloadStatus
	lastErr := m.lastErr
	m.mu.Unlock()

	baseURL := ""
	if running && port > 0 {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d/v1", port)
	}
	return ipc.LocalLLMStatusPayload{
		PackageFlavor:    flavor,
		RuntimeInstalled: rtPath != "",
		Running:          running,
		LoopbackBaseURL:  baseURL,
		LoadedModelID:    loaded,
		ServedAlias:      alias,
		AcceleratorLabel: detectLocalAcceleratorLabel(),
		DownloadedModels: downloaded,
		DownloadingID:    dlID,
		DownloadPercent:  dlPct,
		DownloadStatus:   dlStatus,
		ErrorText:        lastErr,
	}
}

func isValidHostnameSyntax(host string) bool {
	if host == "" || len(host) > 253 || strings.Contains(host, "..") {
		return false
	}
	if net.ParseIP(host) != nil {
		return false
	}
	for _, lbl := range strings.Split(host, ".") {
		if len(lbl) == 0 || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		for i := 0; i < len(lbl); i++ {
			ch := lbl[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return false
			}
		}
	}
	return true
}

func isAllowedAssetHost(host string) bool {
	switch host {
	case "huggingface.co",
		"hf.co",
		"hf-mirror.com",
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"github-releases.githubusercontent.com":
		return true
	}
	// Narrow controlled asset delivery subdomains for Hugging Face & hf-mirror.com ONLY
	// (e.g., us.aws.cdn.hf.co, eu.aws.cdn.hf.co, cas-bridge.xethub.hf.co, transfer.xethub.hf.co,
	// cdn-lfs.hf.co, cdn-lfs-us-1.hf.co, cdn-lfs.huggingface.co, cdn-lfs-us-1.hf-mirror.com).
	// Keep in sync with scripts/probe_local_downloads.sh.
	for _, root := range []string{"hf.co", "huggingface.co", "hf-mirror.com"} {
		if strings.HasSuffix(host, ".cdn."+root) || strings.HasSuffix(host, ".xethub."+root) {
			return true
		}
		if strings.HasSuffix(host, "."+root) {
			prefix := strings.TrimSuffix(host, "."+root)
			if !strings.Contains(prefix, ".") && strings.HasPrefix(prefix, "cdn-lfs") {
				return true
			}
		}
	}
	return false
}

// validateAllowedDownloadURL enforces HTTPS, no userinfo, default/443 port, RFC 1123 non-IP host,
// and strict asset-delivery host allowlist for both initial URLs and every redirect hop.
// Trust boundary note: download cache lives in the current user's 0700 cache directory; system
// proxy env vars follow http.ProxyFromEnvironment while SHA-256 verification remains mandatory.
func validateAllowedDownloadURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" {
		return fmt.Errorf("%w: must use https", errLocalDisallowedHost)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo forbidden", errLocalDisallowedHost)
	}
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Errorf("%w: non-443 port forbidden", errLocalDisallowedHost)
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if !isValidHostnameSyntax(host) || !isAllowedAssetHost(host) {
		return fmt.Errorf("%w: %q", errLocalDisallowedHost, host)
	}
	return nil
}

func (m *LocalLLMManager) setLastError(msg string) {
	m.mu.Lock()
	m.lastErr = msg
	m.mu.Unlock()
}
