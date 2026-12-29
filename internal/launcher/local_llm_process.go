package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func pickFreeLoopbackPort(preferred int) (int, error) {
	if preferred >= 1024 && preferred <= 65535 {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", preferred))
		if err == nil {
			_ = ln.Close()
			return preferred, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func validateUserGGUFPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || trimmed == "." {
		return "", errors.New("local_llm: GGUF path must not be empty")
	}
	clean := filepath.Clean(trimmed)
	if clean == "" || clean == "." {
		return "", errors.New("local_llm: GGUF path must be a regular .gguf file")
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("local_llm: file unreadable: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("local_llm: GGUF path must be a regular non-symlink file")
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".gguf") {
		return "", errors.New("local_llm: file must have .gguf extension")
	}
	return clean, nil
}

func validateAccelerator(accel config.LocalAccelerator) (config.LocalAccelerator, error) {
	switch accel {
	case "", config.LocalAccelAuto:
		return config.LocalAccelAuto, nil
	case config.LocalAccelCPU, config.LocalAccelMetal, config.LocalAccelVulkan, config.LocalAccelCUDA:
		return accel, nil
	default:
		return "", fmt.Errorf("local_llm: unsupported accelerator %q", accel)
	}
}

// Start launches the managed loopback-only llama-server process bound strictly to 127.0.0.1
// and waits for /health readiness before returning. Serialized under lifecycleMu so concurrent
// Start/Stop/Close calls can never leak an orphaned server process.
func (m *LocalLLMManager) Start(ctx context.Context, modelID, customGGUF, customMMProj string, accel config.LocalAccelerator, preferredPort, contextSize int) (ipc.LocalLLMStatusPayload, error) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	isClosed := m.closed
	m.mu.Unlock()
	if isClosed {
		return m.Status(), errors.New(classifyLocalLLMError(errLocalManagerClosed))
	}

	startCtx, startCancel := context.WithCancel(ctx)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		startCancel()
		return m.Status(), errors.New(classifyLocalLLMError(errLocalManagerClosed))
	}
	m.startCancel = startCancel
	startupTimeout := m.startupTimeout
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.startCancel = nil
		m.mu.Unlock()
		startCancel()
	}()
	if startupTimeout <= 0 {
		startupTimeout = defaultLocalLLMStartupTimeout
	}

	normAccel, err := validateAccelerator(accel)
	if err != nil {
		code := classifyLocalLLMError(errLocalInvalidAccelerator)
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}

	rtBin, rtBundled := m.resolveRuntimeBinary()
	if rtBin == "" {
		code := classifyLocalLLMError(errLocalRuntimeMissing)
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}
	if !rtBundled {
		rtDir := filepath.Dir(rtBin)
		if err := repairRuntimeSonames(startCtx, rtDir); err != nil {
			code := classifyLocalLLMError(err)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		if err := verifyRuntimeManifestCtx(startCtx, rtDir); err != nil {
			code := classifyLocalLLMError(err)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		if err := m.runRuntimeProbe(startCtx, rtBin); err != nil {
			code := classifyLocalLLMError(err)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
	}

	var ggufPath, mmprojPath, servedAlias, resolvedID string
	if strings.TrimSpace(customGGUF) != "" {
		g, err := validateUserGGUFPath(customGGUF)
		if err != nil {
			code := classifyLocalLLMError(errLocalInvalidGGUFPath)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		ggufPath = g
		if strings.TrimSpace(customMMProj) != "" {
			mm, err := validateUserGGUFPath(customMMProj)
			if err != nil {
				code := classifyLocalLLMError(errLocalInvalidGGUFPath)
				m.setLastError(code)
				return m.Status(), errors.New(code)
			}
			mmprojPath = mm
		}
		servedAlias = strings.TrimSuffix(filepath.Base(ggufPath), filepath.Ext(ggufPath))
		resolvedID = servedAlias
	} else {
		lookupID := strings.TrimSpace(modelID)
		if lookupID == "" {
			lookupID = config.DefaultLocalModelID
		}
		spec, ok := config.LookupLocalModel(lookupID)
		if !ok {
			code := classifyLocalLLMError(errLocalUnknownModel)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		g, mm, _, found := m.resolveModelFiles(spec)
		if !found {
			code := classifyLocalLLMError(errLocalModelNotDownloaded)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		// Codex P1-1: verify curated model SHA-256 integrity on Start() before executing llama-server
		// so tampered/corrupt cached GGUF or mmproj files are rejected fail-closed!
		if okHash, herr := verifyRegularFileSHA256Ctx(startCtx, g, spec.GGUFSHA256); herr != nil {
			code := classifyLocalLLMError(herr)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		} else if !okHash {
			code := classifyLocalLLMError(errLocalSHA256Mismatch)
			m.setLastError(code)
			return m.Status(), errors.New(code)
		}
		if mm != "" && spec.MMProjSHA256 != "" {
			if okHash, herr := verifyRegularFileSHA256Ctx(startCtx, mm, spec.MMProjSHA256); herr != nil {
				code := classifyLocalLLMError(herr)
				m.setLastError(code)
				return m.Status(), errors.New(code)
			} else if !okHash {
				code := classifyLocalLLMError(errLocalSHA256Mismatch)
				m.setLastError(code)
				return m.Status(), errors.New(code)
			}
		}
		ggufPath = g
		mmprojPath = mm
		servedAlias = spec.ServedModelName
		resolvedID = spec.ID
	}

	// Stop any prior managed server cleanly under lifecycleMu before starting the new model.
	m.stopLocked()

	if preferredPort < 1024 || preferredPort > 65535 {
		preferredPort = config.DefaultEmbeddedLocalPort
	}
	if contextSize < 1024 || contextSize > 131072 {
		contextSize = config.DefaultEmbeddedContextSize
	}

	port, err := pickFreeLoopbackPort(preferredPort)
	if err != nil {
		code := classifyLocalLLMError(errLocalPortUnavailable)
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}

	// Mint a fresh per-launch 256-bit Bearer token passed via LLAMA_API_KEY env var
	// (never on CLI args, never logged, never exposed over IPC) so untrusted local
	// processes cannot call the loopback inference server unauthenticated.
	rawTok := make([]byte, 32)
	if _, err := rand.Read(rawTok); err != nil {
		code := classifyLocalLLMError(errLocalTokenPersistFailed)
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}
	tokenStr := "dive-local-" + hex.EncodeToString(rawTok)
	config.ZeroBytes(rawTok)
	tokenBytes := []byte(tokenStr)

	cliGGUF := NormalizeWindowsVerbatimPathForLegacyConsumer(ggufPath)
	args := []string{
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--model", cliGGUF,
		"--alias", servedAlias,
		"--ctx-size", strconv.Itoa(contextSize),
		"--no-webui",
	}
	if mmprojPath != "" {
		args = append(args, "--mmproj", NormalizeWindowsVerbatimPathForLegacyConsumer(mmprojPath))
	}
	if normAccel == config.LocalAccelCPU {
		args = append(args, "-ngl", "0")
	} else {
		args = append(args, "-ngl", "99")
	}

	cmd := exec.Command(rtBin, args...)
	cmd.Env = replaceOrAppendEnv(os.Environ(), "LLAMA_API_KEY", tokenStr)
	configureLocalLLMCmd(cmd)
	stderrCap := newBoundedStderrCapture(4096)
	cmd.Stderr = stderrCap
	mp, err := startManaged(cmd)
	if err != nil {
		config.ZeroBytes(tokenBytes)
		code := classifyLocalLLMError(errLocalProcessStartFailed)
		m.setLastError(code)
		m.logger.Warn("local_llm failed to start managed llama-server", "code", code, "port", port)
		return m.Status(), errors.New(code)
	}
	if m.guard != nil && mp.pid() > 0 {
		if err := m.guard.Attach(mp.pid()); err != nil {
			m.logger.Warn("local_llm: attach child guard failed", "err", err)
		}
	}
	var reaper *parentDeathReaper
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" && mp.pid() > 1 {
		m.mu.Lock()
		lBin := m.launcherBin
		m.mu.Unlock()
		if r, rErr := spawnParentDeathReaper(lBin, mp.pid()); rErr != nil {
			m.logger.Warn("local_llm: attach macOS parent-death reaper failed", "err", rErr)
		} else {
			reaper = r
		}
	}

	// Register pending child immediately BEFORE readiness wait so Close/Stop can never miss it.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		mp.stopBounded(2 * time.Second)
		reaper.Disarm()
		config.ZeroBytes(tokenBytes)
		return m.Status(), errors.New("local_llm: manager closed during startup")
	}
	m.proc = mp
	m.reaper = reaper
	m.apiToken = tokenBytes
	m.runningPort = port
	m.loadedModelID = resolvedID
	m.servedAlias = servedAlias
	m.mu.Unlock()

	// Wait for loopback /health readiness (bounded to 120s or ctx deadline).
	// Probe without Authorization header first to avoid leaking the Bearer token to an unrelated
	// local process that might race onto the ephemeral port (Pi P1-3).
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	hc := &http.Client{Timeout: 1 * time.Second}
	deadline := time.Now().Add(startupTimeout)
	ready := false
	for time.Now().Before(deadline) {
		if startCtx.Err() != nil {
			break
		}
		m.mu.Lock()
		closedNow := m.closed
		m.mu.Unlock()
		if closedNow {
			break
		}
		if exited, _ := mp.waitTimeout(50 * time.Millisecond); exited {
			m.clearProcIfMatch(mp)
			// Codex P1-6: never forward raw child stderr over IPC or into UI ErrorText.
			code := classifyLocalLLMError(errLocalProcessExited)
			m.setLastError(code)
			m.logger.Warn("local_llm llama-server exited prematurely", "code", code, "port", port, "stderr_bytes", len(stderrCap.String()))
			return m.Status(), errors.New(code)
		}
		if startCtx.Err() != nil {
			break
		}
		req, _ := http.NewRequestWithContext(startCtx, http.MethodGet, healthURL, nil)
		resp, rerr := hc.Do(req)
		if rerr == nil {
			status := resp.StatusCode
			_ = resp.Body.Close()
			if status == http.StatusOK {
				ready = true
				break
			}
			if status == http.StatusUnauthorized && startCtx.Err() == nil {
				if exited, _ := mp.waitTimeout(1 * time.Millisecond); exited {
					m.clearProcIfMatch(mp)
					code := classifyLocalLLMError(errLocalProcessExited)
					m.setLastError(code)
					m.logger.Warn("local_llm llama-server exited prematurely", "code", code, "port", port, "stderr_bytes", len(stderrCap.String()))
					return m.Status(), errors.New(code)
				}
				authReq, _ := http.NewRequestWithContext(startCtx, http.MethodGet, healthURL, nil)
				authReq.Header.Set("Authorization", "Bearer "+tokenStr)
				authResp, aerr := hc.Do(authReq)
				if aerr == nil {
					authStatus := authResp.StatusCode
					_ = authResp.Body.Close()
					if authStatus == http.StatusOK {
						ready = true
						break
					}
				}
			}
		}
		timer := time.NewTimer(150 * time.Millisecond)
		select {
		case <-startCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	if !ready {
		mp.stopBounded(2 * time.Second)
		m.clearProcIfMatch(mp)
		code := classifyLocalLLMError(errLocalHealthTimeout)
		if startCtx.Err() != nil {
			code = classifyLocalLLMError(context.Canceled)
		}
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}

	if err := config.WriteManagedLocalTokenFile(m.TokenFilePath(), port, tokenStr); err != nil {
		mp.stopBounded(2 * time.Second)
		m.clearProcIfMatch(mp)
		code := classifyLocalLLMError(errLocalTokenPersistFailed)
		m.setLastError(code)
		return m.Status(), errors.New(code)
	}

	m.mu.Lock()
	m.lastErr = ""
	m.mu.Unlock()
	m.logger.Info("managed local llama-server ready", "port", port, "model", resolvedID, "alias", servedAlias)
	return m.Status(), nil
}

func replaceOrAppendEnv(base []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+val)
}

func (m *LocalLLMManager) clearProcIfMatch(mp *managedProc) {
	m.mu.Lock()
	var reaper *parentDeathReaper
	var tok []byte
	matched := m.proc == mp
	if matched {
		m.proc = nil
		reaper = m.reaper
		m.reaper = nil
		tok = m.apiToken
		m.apiToken = nil
		m.runningPort = 0
		m.loadedModelID = ""
		m.servedAlias = ""
	}
	m.mu.Unlock()
	if matched {
		config.RemoveManagedLocalTokenFile(m.TokenFilePath())
		config.ZeroBytes(tok)
		reaper.Disarm()
	}
}

func (m *LocalLLMManager) stopLocked() {
	m.mu.Lock()
	mp := m.proc
	reaper := m.reaper
	tok := m.apiToken
	m.proc = nil
	m.reaper = nil
	m.apiToken = nil
	m.runningPort = 0
	m.loadedModelID = ""
	m.servedAlias = ""
	m.mu.Unlock()
	config.RemoveManagedLocalTokenFile(m.TokenFilePath())
	config.ZeroBytes(tok)
	if mp != nil {
		mp.stopBounded(2 * time.Second)
	}
	reaper.Disarm()
}

// Stop gracefully terminates the managed llama-server child process (idempotent) and
// immediately cancels any in-flight startup wait before acquiring lifecycleMu.
func (m *LocalLLMManager) Stop(_ context.Context) error {
	m.mu.Lock()
	sCancel := m.startCancel
	m.mu.Unlock()
	if sCancel != nil {
		sCancel()
	}
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
	return nil
}

// Close marks the manager closed, cancels any active download or startup wait, waits for download
// cleanup, and terminates any running or starting llama-server process cleanly.
func (m *LocalLLMManager) Close(_ context.Context) error {
	m.mu.Lock()
	m.closed = true
	dlCancel := m.downloadCancel
	sCancel := m.startCancel
	m.mu.Unlock()
	if dlCancel != nil {
		dlCancel()
	}
	if sCancel != nil {
		sCancel()
	}
	m.dlWg.Wait()

	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
	return nil
}
