package launcher

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/platform/takeover"
)

func TestValidateOpenRouterAuthURL(t *testing.T) {
	if _, err := validateOpenRouterAuthURL("https://openrouter.ai/auth?code_challenge=abc&code_challenge_method=S256&state=xyz"); err != nil {
		t.Fatalf("expected valid auth url, got %v", err)
	}
	bad := []string{
		"",
		"http://openrouter.ai/auth?state=1",
		"https://user:pass@openrouter.ai/auth?state=1",
		"https://openrouter.ai:443/auth?state=1",
		"https://evil.example/auth?state=1",
		"https://openrouter.ai/api/v1/auth/keys?state=1",
		"https://openrouter.ai/%61uth?state=1",
		"https://openrouter.ai/auth?state=1#frag",
		"https://openrouter.ai/auth?state=1\nfoo",
	}
	for _, raw := range bad {
		if _, err := validateOpenRouterAuthURL(raw); err == nil {
			t.Errorf("expected rejection for %q", raw)
		}
	}
}

func TestPKCEHostLifecycleAndSecurity(t *testing.T) {
	secrets := config.NewMemorySecretStore()
	ph := newPKCEHost(nil)
	defer ph.Close()

	// 1. Missing SecretStore fails closed without binding listener.
	st, err := ph.Start(nil)
	if err != nil || st.Status != "failed" || st.ErrorCode != "secret_store_unavailable" {
		t.Fatalf("expected secret_store_unavailable, got st=%+v err=%v", st, err)
	}

	// 2. Happy path: host check, method/path checks, exchange, secret persisted, zero leak in payload.
	const testKey = "sk-or-v1-unit-test-secret-value"
	var exchangeHits atomic.Int32
	ph.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			exchangeHits.Add(1)
			if r.URL.String() != config.OpenRouterKeyExchangeURL {
				t.Errorf("unexpected exchange URL: %s", r.URL.String())
			}
			body := `{"key":"` + testKey + `"}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}
	var openedURL string
	ph.openBrowserFn = func(_ context.Context, rawURL string) error {
		openedURL = rawURL
		return nil
	}

	startSt, err := ph.Start(secrets)
	if err != nil || startSt.Status != "waiting" || startSt.AuthURL == "" {
		t.Fatalf("Start: st=%+v err=%v", startSt, err)
	}
	if openedURL != startSt.AuthURL {
		t.Fatalf("openedURL mismatch: %q != %q", openedURL, startSt.AuthURL)
	}
	u, err := url.Parse(startSt.AuthURL)
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	cbURL, err := url.Parse(u.Query().Get("callback_url"))
	if err != nil {
		t.Fatalf("parse callback url: %v", err)
	}
	state := u.Query().Get("state")

	hc := &http.Client{Timeout: 2 * time.Second}

	// DNS rebinding Host header rejected with 403 and session stays alive.
	reqBadHost, _ := http.NewRequest(http.MethodGet, cbURL.String()+"?state="+state+"&code=test-code", nil)
	reqBadHost.Host = "evil.example:" + cbURL.Port()
	respBadHost, err := hc.Do(reqBadHost)
	if err != nil {
		t.Fatalf("bad host request failed: %v", err)
	}
	_ = respBadHost.Body.Close()
	if respBadHost.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Host header, got %d", respBadHost.StatusCode)
	}

	// Wrong method rejected with 405.
	respPost, err := hc.Post(cbURL.String(), "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatalf("post request failed: %v", err)
	}
	_ = respPost.Body.Close()
	if respPost.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", respPost.StatusCode)
	}

	// Valid callback completes exchange and shuts down listener.
	respOK, err := hc.Get(cbURL.String() + "?state=" + url.QueryEscape(state) + "&code=valid-code-123")
	if err != nil {
		t.Fatalf("valid callback failed: %v", err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid callback, got %d", respOK.StatusCode)
	}

	deadline := time.Now().Add(2 * time.Second)
	var polled ipc.PKCEStatusPayload
	for time.Now().Before(deadline) {
		polled = ph.Poll()
		if polled.Status != "waiting" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if polled.Status != "authorized" || polled.AuthURL != "" || polled.ErrorCode != "" {
		t.Fatalf("unexpected final PKCE status: %+v", polled)
	}
	if exchangeHits.Load() != 1 {
		t.Fatalf("expected 1 exchange call, got %d", exchangeHits.Load())
	}
	gotKey, err := secrets.Get(config.SecretKeyOpenRouterAPIKey)
	if err != nil || string(gotKey) != testKey {
		t.Fatalf("secret store mismatch: err=%v len=%d", err, len(gotKey))
	}
	config.ZeroStringBytes(gotKey)

	// Listener must be closed after first callback.
	if resp2, err := hc.Get(cbURL.String() + "?state=" + state + "&code=replay"); err == nil {
		_ = resp2.Body.Close()
		if resp2.StatusCode != http.StatusGone {
			t.Fatalf("expected listener closed or 410 on replay, got %d", resp2.StatusCode)
		}
	}

	// 3. Invalid state & unsolicited ?error return 400 without killing the active session;
	//    valid callback still succeeds afterwards.
	startSt2, err := ph.Start(secrets)
	if err != nil || startSt2.Status != "waiting" {
		t.Fatalf("Start #2: st=%+v err=%v", startSt2, err)
	}
	u2, _ := url.Parse(startSt2.AuthURL)
	cb2 := u2.Query().Get("callback_url")
	state2 := u2.Query().Get("state")
	respBadState, err := hc.Get(cb2 + "?state=wrong&code=abc")
	if err != nil {
		t.Fatalf("bad state callback failed: %v", err)
	}
	_ = respBadState.Body.Close()
	if respBadState.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on state mismatch, got %d", respBadState.StatusCode)
	}
	respUnsolicitedErr, err := hc.Get(cb2 + "?error=access_denied")
	if err != nil {
		t.Fatalf("unsolicited error callback failed: %v", err)
	}
	_ = respUnsolicitedErr.Body.Close()
	if respUnsolicitedErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on unsolicited error without state, got %d", respUnsolicitedErr.StatusCode)
	}
	if st2 := ph.Poll(); st2.Status != "waiting" {
		t.Fatalf("expected session to remain waiting after bad attempts, got %+v", st2)
	}
	respValidAfterBad, err := hc.Get(cb2 + "?state=" + url.QueryEscape(state2) + "&code=valid-after-bad")
	if err != nil {
		t.Fatalf("valid callback after bad attempts failed: %v", err)
	}
	_ = respValidAfterBad.Body.Close()
	if respValidAfterBad.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid callback after bad attempts, got %d", respValidAfterBad.StatusCode)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		polled = ph.Poll()
		if polled.Status != "waiting" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if polled.Status != "authorized" {
		t.Fatalf("expected authorized after bad attempts then valid callback, got %+v", polled)
	}

	// 3b. Exhausting maxPKCEBadAttempts aborts with pkce_state_mismatch.
	startSt2b, err := ph.Start(secrets)
	if err != nil || startSt2b.Status != "waiting" {
		t.Fatalf("Start #2b: st=%+v err=%v", startSt2b, err)
	}
	u2b, _ := url.Parse(startSt2b.AuthURL)
	cb2b := u2b.Query().Get("callback_url")
	for i := 0; i < maxPKCEBadAttempts; i++ {
		r, err := hc.Get(cb2b + "?state=wrong&code=abc")
		if err != nil {
			t.Fatalf("bad attempt %d failed: %v", i, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad attempt %d status = %d, want 400", i, r.StatusCode)
		}
	}
	if st2b := ph.Poll(); st2b.Status != "failed" || st2b.ErrorCode != "pkce_state_mismatch" {
		t.Fatalf("expected pkce_state_mismatch after max bad attempts, got %+v", st2b)
	}

	// 3c. Blocked exchange canceled by Cancel() never writes the old key.
	cancelSecrets := config.NewMemorySecretStore()
	exStarted := make(chan struct{}, 1)
	releaseEx := make(chan struct{})
	var exSeq atomic.Int32
	ph.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seq := exSeq.Add(1)
			if seq == 1 {
				exStarted <- struct{}{}
				<-releaseEx
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"key":"sk-stale-cancelled"}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"key":"sk-fresh-winner"}`)),
			}, nil
		}),
	}
	startStCancel, err := ph.Start(cancelSecrets)
	if err != nil || startStCancel.Status != "waiting" {
		t.Fatalf("Start cancel test: st=%+v err=%v", startStCancel, err)
	}
	uc, _ := url.Parse(startStCancel.AuthURL)
	respCancelCB, err := hc.Get(uc.Query().Get("callback_url") + "?state=" + url.QueryEscape(uc.Query().Get("state")) + "&code=slow-1")
	if err != nil {
		t.Fatalf("slow callback #1 failed: %v", err)
	}
	_ = respCancelCB.Body.Close()
	<-exStarted
	cancelDone := make(chan ipc.PKCEStatusPayload, 1)
	go func() { cancelDone <- ph.Cancel() }()
	time.Sleep(30 * time.Millisecond)
	close(releaseEx)
	if cst := <-cancelDone; cst.Status != "cancelled" {
		t.Fatalf("expected cancelled during blocked exchange, got %+v", cst)
	}
	if _, err := cancelSecrets.Get(config.SecretKeyOpenRouterAPIKey); err == nil {
		t.Fatal("cancelled exchange must NEVER persist old API key")
	}

	// 3d. Blocked exchange superseded by new Start() never overwrites the new key.
	supSecrets := config.NewMemorySecretStore()
	exStarted2 := make(chan struct{}, 1)
	releaseEx2 := make(chan struct{})
	exSeq.Store(0)
	ph.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seq := exSeq.Add(1)
			if seq == 1 {
				exStarted2 <- struct{}{}
				<-releaseEx2
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"key":"sk-old-superseded"}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"key":"sk-new-session"}`)),
			}, nil
		}),
	}
	sOld, err := ph.Start(supSecrets)
	if err != nil {
		t.Fatalf("Start old: %v", err)
	}
	uOld, _ := url.Parse(sOld.AuthURL)
	respOldCB, err := hc.Get(uOld.Query().Get("callback_url") + "?state=" + url.QueryEscape(uOld.Query().Get("state")) + "&code=slow-old")
	if err != nil {
		t.Fatalf("old callback failed: %v", err)
	}
	_ = respOldCB.Body.Close()
	<-exStarted2
	sNewCh := make(chan ipc.PKCEStatusPayload, 1)
	go func() {
		st, sErr := ph.Start(supSecrets)
		if sErr != nil {
			t.Errorf("Start new: %v", sErr)
		}
		sNewCh <- st
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseEx2)
	sNew := <-sNewCh
	if sNew.Status != "waiting" {
		t.Fatalf("expected new session waiting, got %+v", sNew)
	}
	uNew, _ := url.Parse(sNew.AuthURL)
	respNewCB, err := hc.Get(uNew.Query().Get("callback_url") + "?state=" + url.QueryEscape(uNew.Query().Get("state")) + "&code=fast-new")
	if err != nil {
		t.Fatalf("new callback failed: %v", err)
	}
	_ = respNewCB.Body.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		polled = ph.Poll()
		if polled.Status != "waiting" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if polled.Status != "authorized" {
		t.Fatalf("expected new session authorized, got %+v", polled)
	}
	gotNewKey, err := supSecrets.Get(config.SecretKeyOpenRouterAPIKey)
	if err != nil || string(gotNewKey) != "sk-new-session" {
		t.Fatalf("expected sk-new-session preserved, got err=%v val=%q", err, string(gotNewKey))
	}
	config.ZeroStringBytes(gotNewKey)

	// 4. Cancel stops listener cleanly.
	startSt3, err := ph.Start(secrets)
	if err != nil || startSt3.Status != "waiting" {
		t.Fatalf("Start #3: st=%+v err=%v", startSt3, err)
	}
	if cst := ph.Cancel(); cst.Status != "cancelled" {
		t.Fatalf("expected cancelled, got %+v", cst)
	}

	// 5. Timeout closes listener and reports pkce_timeout.
	ph.callbackTimeout = 60 * time.Millisecond
	if _, err := ph.Start(secrets); err != nil {
		t.Fatalf("Start #4: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		polled = ph.Poll()
		if polled.Status != "waiting" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if polled.Status != "failed" || polled.ErrorCode != "pkce_timeout" {
		t.Fatalf("expected pkce_timeout, got %+v", polled)
	}
}

func TestSanitizeDictationText(t *testing.T) {
	got, ok := sanitizeDictationText("hello\x00\u200b\tworld\r\nline2", false)
	if !ok || got != "hello world line2" {
		t.Fatalf("single-line sanitize got=%q ok=%v", got, ok)
	}
	gotML, ok := sanitizeDictationText("line1\r\nline2\t!", true)
	if !ok || gotML != "line1\nline2 !" {
		t.Fatalf("multiline sanitize got=%q ok=%v", gotML, ok)
	}
	if _, ok := sanitizeDictationText(strings.Repeat("a", maxDictationInsertRunes+1), true); ok {
		t.Fatal("expected oversized dictation text rejection")
	}
}

func TestInsertTextAtCursorBrokerGated(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	orch, err := New(Config{
		RuntimeDir:     tmp,
		StateDir:       filepath.Join(tmp, "state"),
		LauncherBinary: os.Args[0],
		Secrets:        config.NewMemorySecretStore(),
	})
	if err != nil {
		t.Fatalf("launcher.New: %v", err)
	}
	defer func() { _ = orch.Close(ctx) }()

	// 1. Inactive broker returns fallback_card cleanly.
	respInactive, err := orch.handleInsertTextAtCursor(ctx, ipc.UserIntentRequest{
		Action:     "insert_text_at_cursor",
		InsertText: "hello world",
	})
	if err != nil || respInactive.DictationInsert == nil || respInactive.DictationInsert.Status != "fallback_card" || respInactive.DictationInsert.ErrorCode != domain.ErrCodeDictationFallbackCard {
		t.Fatalf("inactive broker expected fallback_card, got resp=%+v err=%v", respInactive, err)
	}

	// 2. Active hosted broker executes strictly via SafetyBroker (never bypassing broker).
	var activeWin atomic.Value
	activeWin.Store(domain.WindowIdentity{
		WindowID:             "win-notes-1",
		PID:                  4242,
		ProcessStartUnixNano: 1000,
		Integrity:            domain.IntegrityMedium,
		AppID:                "com.apple.TextEdit",
		Title:                "Notes",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
	})
	var execCount atomic.Int32
	var lastText atomic.Value
	var hbRef atomic.Pointer[brokerhost.HostedBroker]
	verifier := func(_ context.Context, prop domain.ActionProposal) (domain.ObservationSnapshot, error) {
		win := activeWin.Load().(domain.WindowIdentity)
		epoch := uint64(1)
		if h := hbRef.Load(); h != nil {
			epoch = h.Epochs().Current()
		}
		obsID := prop.ObservationID
		if obsID == "" {
			obsID = "obs-dict-1"
		}
		return domain.ObservationSnapshot{
			SessionID:       "dict-sess",
			Epoch:           epoch,
			ObservationID:   obsID,
			DisplayRevision: 1,
			TargetRevision:  1,
			CapturedAt:      time.Now(),
			ActiveWindow:    win,
		}, nil
	}
	hb, err := brokerhost.Start(ctx, brokerhost.HostedConfig{
		DBPath:          filepath.Join(tmp, "state", "divemakeup.db"),
		SessionID:       "dict-sess",
		ApprovalTier:    "relaxed_safe",
		DisableLocalIPC: true,
		Watcher:         takeover.New(takeover.Options{}),
		Executor: func() *fakeDictExecutor {
			return &fakeDictExecutor{execCount: &execCount, lastText: &lastText}
		}(),
		Verifier: verifier,
		ObserverFn: func(ctx context.Context, _ bool, _ int) (domain.ObservationSnapshot, error) {
			return verifier(ctx, domain.ActionProposal{})
		},
		AXSnapshotFn: func(_ context.Context, _ int) (observe.AXSnapshot, error) {
			return observe.AXSnapshot{
				Elements: []observe.UIElement{
					{ID: "ed-1", Role: "AXTextArea", Name: "Notes", Focused: true},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("brokerhost.Start: %v", err)
	}
	hbRef.Store(hb)
	defer func() { _ = hb.Close(ctx) }()
	hb.Broker().SetTakeoverMonitorHealthy(true)

	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.activeSession = "dict-sess"
	orch.mu.Unlock()
	defer func() {
		orch.mu.Lock()
		orch.hostedBroker = nil
		orch.mode = "tutor"
		orch.mu.Unlock()
	}()

	// Safe target inserts via SafetyBroker and releases auto-scoped lease (Direct builds only; Store builds fail closed to fallback_card).
	okResp, err := orch.handleInsertTextAtCursor(ctx, ipc.UserIntentRequest{
		Action:     "insert_text_at_cursor",
		InsertText: "dictated text",
	})
	if err != nil || okResp.DictationInsert == nil {
		t.Fatalf("safe insert err=%v resp=%+v", err, okResp)
	}
	if buildflags.DisableControlledExecution {
		if okResp.DictationInsert.Status != "fallback_card" || okResp.DictationInsert.ErrorCode != domain.ErrCodeDictationFallbackCard {
			t.Fatalf("store build expected fallback_card, got %+v", okResp.DictationInsert)
		}
		if execCount.Load() != 0 {
			t.Fatalf("store build must not execute, count=%d", execCount.Load())
		}
		return
	}
	if okResp.DictationInsert.Status != "inserted" || okResp.DictationInsert.InsertedRunes != len("dictated text") {
		t.Fatalf("expected inserted, got %+v", okResp.DictationInsert)
	}
	if execCount.Load() != 1 || lastText.Load() != "dictated text" {
		t.Fatalf("expected 1 broker-gated exec of 'dictated text', count=%d text=%v", execCount.Load(), lastText.Load())
	}
	if owner := hb.Broker().SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released, owner=%q", owner)
	}

	// Sensitive target falls back cleanly without executing.
	activeWin.Store(domain.WindowIdentity{
		WindowID:      "win-pw-1",
		PID:           5151,
		AppID:         "com.1password.1password",
		Title:         "1Password",
		SensitiveApp:  true,
		IsSecureInput: true,
		Bounds:        domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
	})
	sensResp, err := orch.handleInsertTextAtCursor(ctx, ipc.UserIntentRequest{
		Action:     "insert_text_at_cursor",
		InsertText: "secret phrase",
	})
	if err != nil || sensResp.DictationInsert == nil || sensResp.DictationInsert.Status != "fallback_card" {
		t.Fatalf("expected fallback_card on sensitive surface, got resp=%+v err=%v", sensResp, err)
	}
	if sensResp.DictationInsert.ErrorCode != domain.ErrCodeSensitiveSurfaceRedacted {
		t.Fatalf("expected SENSITIVE_SURFACE_REDACTED, got %+v", sensResp.DictationInsert)
	}
	if execCount.Load() != 1 {
		t.Fatalf("executor must not run on sensitive surface, count=%d", execCount.Load())
	}
	if owner := hb.Broker().SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected auto-scoped lease released after redaction, owner=%q", owner)
	}

	// Unknown window (Wayland / missing WindowID) falls back cleanly without executing.
	activeWin.Store(domain.WindowIdentity{
		WindowID: "",
		PID:      0,
		Bounds:   domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
	})
	unkResp, err := orch.handleInsertTextAtCursor(ctx, ipc.UserIntentRequest{
		Action:     "insert_text_at_cursor",
		InsertText: "hello unknown",
	})
	if err != nil || unkResp.DictationInsert == nil || unkResp.DictationInsert.Status != "fallback_card" {
		t.Fatalf("expected fallback_card on unknown window, got resp=%+v err=%v", unkResp, err)
	}
	if execCount.Load() != 1 {
		t.Fatalf("executor must not run on unknown window, count=%d", execCount.Load())
	}

	// When broker requires approval (standard tier), handleInsertTextAtCursor must cancel the
	// pending challenge immediately and release the auto-scoped write lease.
	if err := hb.Broker().SetApprovalTier(broker.ApprovalTierStandard); err != nil {
		t.Fatalf("SetApprovalTier(standard): %v", err)
	}
	activeWin.Store(domain.WindowIdentity{
		WindowID:             "win-notes-1",
		PID:                  4242,
		ProcessStartUnixNano: 1000,
		Integrity:            domain.IntegrityMedium,
		AppID:                "com.apple.TextEdit",
		Title:                "Notes",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
	})
	apprResp, err := orch.handleInsertTextAtCursor(ctx, ipc.UserIntentRequest{
		Action:     "insert_text_at_cursor",
		InsertText: "needs approval",
	})
	if err != nil || apprResp.DictationInsert == nil || apprResp.DictationInsert.Status != "fallback_card" || apprResp.DictationInsert.ErrorCode != domain.ErrCodeDictationFallbackCard {
		t.Fatalf("approval-required insert expected fallback_card, got resp=%+v err=%v", apprResp, err)
	}
	if pending := hb.Broker().PendingChallengeCount(); pending != 0 {
		t.Fatalf("expected 0 pending challenges after fallback cancel, got %d", pending)
	}
	if owner := hb.Broker().SnapshotWriteOwner(); owner != "" {
		t.Fatalf("expected write owner cleared after fallback cancel, got %q", owner)
	}
}

type fakeDictExecutor struct {
	execCount *atomic.Int32
	lastText  *atomic.Value
}

func (f *fakeDictExecutor) Execute(_ context.Context, a domain.Action) (domain.Outcome, error) {
	f.execCount.Add(1)
	f.lastText.Store(a.Text)
	return domain.OutcomeVerified, nil
}

func (f *fakeDictExecutor) ReleaseKey(string) error    { return nil }
func (f *fakeDictExecutor) ReleaseButton(string) error { return nil }
