package launcher

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
)

const (
	defaultPKCECallbackTimeout = 180 * time.Second
	defaultPKCEExchangeTimeout = 15 * time.Second
	defaultPKCEBrowserTimeout  = 5 * time.Second
	pkceMaxHeaderBytes         = 8 << 10
	pkceMaxAuthURLLen          = 2048
	maxPKCEBadAttempts         = 16

	pkceSuccessHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Dive Makeup</title></head><body><h1>Authorization received</h1><p>Return to Dive Makeup to finish connecting OpenRouter. You may close this tab.</p></body></html>`
	pkceErrorHTML   = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Dive Makeup</title></head><body><h1>Authorization failed</h1><p>Return to Dive Makeup and try connecting OpenRouter again. You may close this tab.</p></body></html>`
)

// validateOpenRouterAuthURL enforces strict origin, scheme, path, and control-character checks
// before passing an OpenRouter OAuth URL to an OS browser launcher.
func validateOpenRouterAuthURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > pkceMaxAuthURLLen {
		return "", errors.New("launcher: invalid OpenRouter auth URL length")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("launcher: control character in OpenRouter auth URL")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("launcher: malformed OpenRouter auth URL")
	}
	if u.Scheme != "https" ||
		u.User != nil ||
		u.Host != "openrouter.ai" ||
		u.Hostname() != "openrouter.ai" ||
		u.Port() != "" ||
		u.Path != "/auth" ||
		u.EscapedPath() != "/auth" ||
		u.Fragment != "" {
		return "", errors.New("launcher: OpenRouter auth URL failed strict origin/path validation")
	}
	return u.String(), nil
}

func defaultPKCEHTTPClient() *http.Client {
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else if tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		tr.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	return &http.Client{
		Transport: tr,
		Timeout:   defaultPKCEExchangeTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func openOpenRouterAuthURL(ctx context.Context, rawURL string) error {
	validURL, err := validateOpenRouterAuthURL(rawURL)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, defaultPKCEBrowserTimeout)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		if err := exec.CommandContext(rctx, "/usr/bin/open", validURL).Run(); err != nil {
			return fmt.Errorf("launcher: open browser failed: %w", err)
		}
		return nil
	case "windows":
		return openWindowsExternalURL(rctx, validURL)
	case "linux":
		opener, err := exec.LookPath("xdg-open")
		if err != nil {
			return fmt.Errorf("launcher: xdg-open unavailable: %w", err)
		}
		if err := exec.CommandContext(rctx, opener, validURL).Run(); err != nil {
			return fmt.Errorf("launcher: open browser failed: %w", err)
		}
		return nil
	default:
		return errors.New("launcher: browser launch unsupported on this OS")
	}
}

type pkceActiveSession struct {
	id            uint64
	expectedHost  string
	expectedState []byte
	codeVerifier  []byte
	handled       bool
	canceled      bool
	exchanging    bool
	badAttempts   int
	cancel        context.CancelFunc
	server        *http.Server
	listener      net.Listener
	done          chan struct{}
	exchangeDone  chan struct{}
}

func (s *pkceActiveSession) zeroSecrets() {
	config.ZeroStringBytes(s.expectedState)
	s.expectedState = nil
	config.ZeroStringBytes(s.codeVerifier)
	s.codeVerifier = nil
}

// pkceHost coordinates at most one active OpenRouter OAuth PKCE loopback callback listener
// inside dive-launcher. Neither codes, verifiers, nor API keys are ever logged or returned over IPC.
type pkceHost struct {
	opMu            sync.Mutex
	mu              sync.Mutex
	logger          *slog.Logger
	nextID          uint64
	status          ipc.PKCEStatusPayload
	active          *pkceActiveSession
	httpClient      *http.Client
	openBrowserFn   func(ctx context.Context, rawURL string) error
	callbackTimeout time.Duration
}

func newPKCEHost(logger *slog.Logger) *pkceHost {
	return &pkceHost{
		logger:          logger,
		status:          ipc.PKCEStatusPayload{Status: "idle"},
		callbackTimeout: defaultPKCECallbackTimeout,
	}
}

func (p *pkceHost) Start(secrets config.SecretStore) (ipc.PKCEStatusPayload, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()

	if secrets == nil {
		st := ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "secret_store_unavailable",
			Detail:    "OS secret store is unavailable",
		}
		p.mu.Lock()
		p.status = st
		p.mu.Unlock()
		return st, nil
	}

	// Stop any prior active listener cleanly before starting a fresh session.
	p.stopActiveLocked(nil)

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		st := ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_listen_failed",
			Detail:    "failed to bind loopback callback port",
		}
		p.mu.Lock()
		p.status = st
		p.mu.Unlock()
		return st, fmt.Errorf("launcher: bind PKCE callback listener: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		_ = ln.Close()
		st := ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_listen_failed",
			Detail:    "invalid loopback callback address",
		}
		p.mu.Lock()
		p.status = st
		p.mu.Unlock()
		return st, errors.New("launcher: invalid PKCE loopback address")
	}
	expectedHost := fmt.Sprintf("127.0.0.1:%d", tcpAddr.Port)
	callbackURL := "http://" + expectedHost + "/callback"

	pkceSess, err := config.NewOpenRouterPKCESession(callbackURL)
	if err != nil {
		_ = ln.Close()
		st := ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_session_failed",
			Detail:    "failed to initialize PKCE session",
		}
		p.mu.Lock()
		p.status = st
		p.mu.Unlock()
		return st, fmt.Errorf("launcher: create OpenRouter PKCE session: %w", err)
	}
	validAuthURL, err := validateOpenRouterAuthURL(pkceSess.AuthURL)
	if err != nil {
		_ = ln.Close()
		ver := []byte(pkceSess.CodeVerifier)
		config.ZeroStringBytes(ver)
		stBytes := []byte(pkceSess.State)
		config.ZeroStringBytes(stBytes)
		st := ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_invalid_auth_url",
			Detail:    "generated OpenRouter auth URL failed validation",
		}
		p.mu.Lock()
		p.status = st
		p.mu.Unlock()
		return st, err
	}

	timeout := p.callbackTimeout
	if timeout <= 0 {
		timeout = defaultPKCECallbackTimeout
	}
	sessCtx, sessCancel := context.WithTimeout(context.Background(), timeout)

	sess := &pkceActiveSession{
		expectedHost:  expectedHost,
		expectedState: []byte(pkceSess.State),
		codeVerifier:  []byte(pkceSess.CodeVerifier),
		cancel:        sessCancel,
		listener:      ln,
		done:          make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		p.handleCallback(sessCtx, sess, secrets, w, r)
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    pkceMaxHeaderBytes,
	}
	sess.server = srv

	p.mu.Lock()
	p.nextID++
	sess.id = p.nextID
	p.active = sess
	openFn := p.openBrowserFn
	if openFn == nil {
		openFn = openOpenRouterAuthURL
	}
	st := ipc.PKCEStatusPayload{
		Status:  "waiting",
		AuthURL: validAuthURL,
	}
	p.status = st
	p.mu.Unlock()

	go p.serveSession(sessCtx, sess)

	if err := openFn(sessCtx, validAuthURL); err != nil {
		p.mu.Lock()
		if p.active == sess && p.status.Status == "waiting" {
			p.status.ErrorCode = "browser_open_failed"
			p.status.Detail = "could not open browser automatically; open the link manually"
			st = p.status
		}
		p.mu.Unlock()
		if p.logger != nil {
			p.logger.Warn("launcher: OpenRouter PKCE browser launch failed", "err", sanitizeLauncherText(err.Error(), 160))
		}
	}

	return st, nil
}

func (p *pkceHost) serveSession(sessCtx context.Context, sess *pkceActiveSession) {
	defer close(sess.done)

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = sess.server.Serve(sess.listener)
	}()

	select {
	case <-sessCtx.Done():
		p.mu.Lock()
		if p.active == sess && !sess.handled && !sess.canceled {
			sess.handled = true
			sess.canceled = true
			sess.zeroSecrets()
			p.active = nil
			if errors.Is(sessCtx.Err(), context.DeadlineExceeded) {
				p.status = ipc.PKCEStatusPayload{
					Status:    "failed",
					ErrorCode: "pkce_timeout",
					Detail:    "OpenRouter authorization timed out",
				}
			}
		}
		p.mu.Unlock()
		_ = sess.server.Close()
		_ = sess.listener.Close()
	case <-serveDone:
	}

	<-serveDone
	p.mu.Lock()
	if p.active == sess && !sess.exchanging {
		sess.zeroSecrets()
		p.active = nil
	}
	p.mu.Unlock()
}

func writePKCEHTML(w http.ResponseWriter, statusCode int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(statusCode)
	_, _ = w.Write([]byte(body))
}

func (p *pkceHost) handleCallback(
	sessCtx context.Context,
	sess *pkceActiveSession,
	secrets config.SecretStore,
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Method != http.MethodGet {
		writePKCEHTML(w, http.StatusMethodNotAllowed, pkceErrorHTML)
		return
	}
	if r.URL.Path != "/callback" {
		writePKCEHTML(w, http.StatusNotFound, pkceErrorHTML)
		return
	}
	// Strict anti-DNS-rebinding Host validation matching exact 127.0.0.1:<port>.
	if r.Host != sess.expectedHost {
		writePKCEHTML(w, http.StatusForbidden, pkceErrorHTML)
		return
	}

	q := r.URL.Query()
	gotState := q.Get("state")

	shutdownAsync := func() {
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			_ = sess.server.Shutdown(shutCtx)
			sess.cancel()
			_ = sess.listener.Close()
		}()
	}

	p.mu.Lock()
	if p.active != sess || sess.handled || sess.canceled {
		p.mu.Unlock()
		writePKCEHTML(w, http.StatusGone, pkceErrorHTML)
		return
	}
	stateOK := len(gotState) == len(sess.expectedState) &&
		subtle.ConstantTimeCompare([]byte(gotState), sess.expectedState) == 1
	if !stateOK {
		sess.badAttempts++
		if sess.badAttempts < maxPKCEBadAttempts {
			p.mu.Unlock()
			writePKCEHTML(w, http.StatusBadRequest, pkceErrorHTML)
			return
		}
		sess.handled = true
		sess.canceled = true
		sess.zeroSecrets()
		p.active = nil
		p.status = ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_state_mismatch",
			Detail:    "OpenRouter OAuth state verification failed",
		}
		p.mu.Unlock()
		writePKCEHTML(w, http.StatusBadRequest, pkceErrorHTML)
		shutdownAsync()
		return
	}
	if strings.TrimSpace(q.Get("error")) != "" {
		sess.handled = true
		sess.zeroSecrets()
		p.active = nil
		p.status = ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "pkce_provider_error",
			Detail:    "OpenRouter authorization was denied or failed",
		}
		p.mu.Unlock()
		writePKCEHTML(w, http.StatusBadRequest, pkceErrorHTML)
		shutdownAsync()
		return
	}
	code, err := config.VerifyPKCECallback(string(sess.expectedState), gotState, q.Get("code"))
	if err != nil {
		errCode := "pkce_invalid_code"
		detail := "invalid OpenRouter authorization code"
		if errors.Is(err, config.ErrInvalidPKCEState) {
			errCode = "pkce_state_mismatch"
			detail = "OpenRouter OAuth state verification failed"
		}
		sess.handled = true
		sess.zeroSecrets()
		p.active = nil
		p.status = ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: errCode,
			Detail:    detail,
		}
		p.mu.Unlock()
		writePKCEHTML(w, http.StatusBadRequest, pkceErrorHTML)
		shutdownAsync()
		return
	}

	// Claim single-use exchange while keeping p.active == sess until exchange and secret commit finish.
	sess.handled = true
	sess.exchanging = true
	exDone := make(chan struct{})
	sess.exchangeDone = exDone
	verifierCopy := make([]byte, len(sess.codeVerifier))
	copy(verifierCopy, sess.codeVerifier)
	sess.zeroSecrets()
	client := p.httpClient
	p.mu.Unlock()

	defer func() {
		config.ZeroStringBytes(verifierCopy)
		close(exDone)
		shutdownAsync()
	}()

	// Respond promptly, flush the response, and close the listener immediately so no second
	// callback can be accepted while the single-use code is exchanged.
	writePKCEHTML(w, http.StatusOK, pkceSuccessHTML)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	_ = sess.listener.Close()

	if client == nil {
		client = defaultPKCEHTTPClient()
	}
	exCtx, exCancel := context.WithTimeout(sessCtx, defaultPKCEExchangeTimeout)
	defer exCancel()

	key, err := config.ExchangeOpenRouterPKCECode(exCtx, client, code, string(verifierCopy))
	if err != nil {
		errCode := "pkce_exchange_failed"
		detail := "OpenRouter key exchange failed"
		if errors.Is(sessCtx.Err(), context.DeadlineExceeded) {
			errCode = "pkce_timeout"
			detail = "OpenRouter authorization timed out"
		}
		p.finishSessionStatus(sess.id, ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: errCode,
			Detail:    detail,
		})
		return
	}

	keyBytes := []byte(key)
	defer config.ZeroStringBytes(keyBytes)

	// Serialize final session validity check and OS secret store write with Cancel/Start
	// so a cancelled or superseded exchange can never overwrite a newer key.
	p.mu.Lock()
	if p.active != sess || sess.canceled || sessCtx.Err() != nil {
		if p.active == sess && !sess.canceled && p.status.Status == "waiting" {
			errCode := "pkce_exchange_failed"
			detail := "OpenRouter authorization ended before saving key"
			if errors.Is(sessCtx.Err(), context.DeadlineExceeded) {
				errCode = "pkce_timeout"
				detail = "OpenRouter authorization timed out"
			}
			p.status = ipc.PKCEStatusPayload{
				Status:    "failed",
				ErrorCode: errCode,
				Detail:    detail,
			}
		}
		if p.active == sess {
			sess.zeroSecrets()
			p.active = nil
		}
		p.mu.Unlock()
		return
	}
	if err := secrets.Set(config.SecretKeyOpenRouterAPIKey, keyBytes); err != nil {
		p.status = ipc.PKCEStatusPayload{
			Status:    "failed",
			ErrorCode: "secret_store_write_failed",
			Detail:    "failed to save OpenRouter API key to OS secret store",
		}
	} else {
		p.status = ipc.PKCEStatusPayload{
			Status: "authorized",
		}
	}
	sess.zeroSecrets()
	p.active = nil
	p.mu.Unlock()
}

func (p *pkceHost) finishSessionStatus(sessID uint64, st ipc.PKCEStatusPayload) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Ignore stale goroutines if a newer session has replaced sessID or it was cancelled.
	if p.active == nil || p.active.id != sessID || p.active.canceled {
		return
	}
	p.status = st
	p.active.zeroSecrets()
	p.active = nil
}

func (p *pkceHost) Poll() ipc.PKCEStatusPayload {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

func (p *pkceHost) Cancel() ipc.PKCEStatusPayload {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	st := ipc.PKCEStatusPayload{Status: "cancelled"}
	p.stopActiveLocked(&st)
	return st
}

func (p *pkceHost) Close() {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	p.stopActiveLocked(nil)
}

func (p *pkceHost) stopActiveLocked(nextStatus *ipc.PKCEStatusPayload) {
	p.mu.Lock()
	sess := p.active
	var exDone chan struct{}
	p.active = nil
	if sess != nil {
		sess.handled = true
		sess.canceled = true
		sess.zeroSecrets()
		exDone = sess.exchangeDone
	}
	if nextStatus != nil {
		p.status = *nextStatus
	}
	p.mu.Unlock()

	if sess != nil {
		sess.cancel()
		_ = sess.server.Close()
		_ = sess.listener.Close()
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-sess.done:
		case <-timer.C:
		}
		timer.Stop()
		if exDone != nil {
			exTimer := time.NewTimer(2 * time.Second)
			select {
			case <-exDone:
			case <-exTimer.C:
			}
			exTimer.Stop()
		}
	}
}
