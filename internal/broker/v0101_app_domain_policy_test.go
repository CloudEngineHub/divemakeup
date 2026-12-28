package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/privacy"
)

type stubSingleWindowObserver struct {
	mu      sync.Mutex
	calls   int
	img     *image.RGBA
	bounds  domain.Rect
	err     error
	lastWin string
}

func (s *stubSingleWindowObserver) CaptureLockedWindow(_ context.Context, windowID string) (*image.RGBA, domain.Rect, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastWin = windowID
	return s.img, s.bounds, s.err
}

func newPolicyTestBroker(t *testing.T, pol *AppDomainPolicy, tier ApprovalTier, win domain.WindowIdentity, axElements []observe.UIElement) (*SafetyBroker, *[]domain.Action, *[]ApprovalPrompt) {
	t.Helper()
	var (
		mu       sync.Mutex
		executed []domain.Action
		prompts  []ApprovalPrompt
	)
	epochs := domain.NewEpochController()
	now := time.Now()
	exec := &fakeExecutor{
		executeFn: func(_ context.Context, act domain.Action) (domain.Outcome, error) {
			mu.Lock()
			executed = append(executed, act)
			mu.Unlock()
			return domain.OutcomeSubmitted, nil
		},
	}
	b, err := NewSafetyBroker(Config{
		SessionID:    "sess-policy",
		Epochs:       epochs,
		Executor:     exec,
		AccessPolicy: pol,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				SessionID:       "sess-policy",
				Epoch:           epochs.Current(),
				ObservationID:   p.ObservationID,
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      time.Now(),
				ActiveWindow:    win,
			}, nil
		},
		AXSnapshotFn: func(_ context.Context, _ int) (observe.AXSnapshot, error) {
			return observe.AXSnapshot{Elements: axElements}, nil
		},
		ApprovalSink: func(prompt ApprovalPrompt) {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
		},
		NowFn: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.SetApprovalTier(tier); err != nil {
		t.Fatalf("SetApprovalTier(%s): %v", tier, err)
	}
	return b, &executed, &prompts
}

func TestV0101AppDomainPolicyPrecedenceAndTitleExtraction(t *testing.T) {
	pol, err := NewAppDomainPolicy(config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "slack", Decision: config.AccessDecisionAllow},
			{Target: "slack", Decision: config.AccessDecisionDeny},
			{Target: "com.example.notes", Decision: config.AccessDecisionAllow},
		},
		DomainRules: []config.AccessRule{
			{Target: "example.com", Decision: config.AccessDecisionAllow, IncludeSubdomains: true},
			{Target: "pay.example.com", Decision: config.AccessDecisionDeny, IncludeSubdomains: false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Deny always overrides allow on exact app target.
	if v := pol.Evaluate("slack", "", ""); !v.Denied {
		t.Fatalf("expected deny to override allow for slack, got %+v", v)
	}
	// Specific subdomain deny overrides widened parent domain allow.
	if v := pol.Evaluate("com.apple.Safari", "https://pay.example.com/checkout", ""); !v.Denied {
		t.Fatalf("expected pay.example.com deny to override example.com allow, got %+v", v)
	}
	// Other subdomain inherits parent allow.
	if v := pol.Evaluate("com.apple.Safari", "https://docs.example.com/api", ""); !v.Allowed || v.Denied {
		t.Fatalf("expected docs.example.com to be allowed, got %+v", v)
	}
	// Browser title extraction catches unambiguous domain without URL for DENY.
	if v := pol.Evaluate("com.apple.Safari", "", "Checkout (pay.example.com) — Safari"); !v.Denied {
		t.Fatalf("expected browser title domain extraction to deny pay.example.com, got %+v", v)
	}
	// Untrusted browser title MUST NEVER grant Allow (even for allowed domain).
	if v := pol.Evaluate("com.apple.Safari", "", "Docs (docs.example.com) — Safari"); v.Allowed || v.Denied {
		t.Fatalf("expected untrusted browser title never to grant Allow, got %+v", v)
	}
	// IntegrityLow non-browser window must NEVER get Allow from title domain.
	if v := pol.EvaluateWithContext([]string{"sandbox-proc"}, "", []string{"docs.example.com"}, true); v.Allowed {
		t.Fatalf("expected IntegrityLow/untrusted title never to grant Allow, got %+v", v)
	}
	// Fullwidth dots and percent-encoded host in deny checks.
	for _, tricky := range []string{
		"https://pay\u3002example\u3002com/checkout",
		"https://pay\uff0eexample\uff0ecom/checkout",
		"https://pay\uff61example\uff61com/checkout",
		"https://pay%2eexample%2ecom/checkout",
	} {
		if v := pol.Evaluate("com.apple.Safari", tricky, ""); !v.Denied {
			t.Fatalf("expected defense-in-depth deny for %q, got %+v", tricky, v)
		}
		if v := pol.EvaluateWithContext([]string{"com.apple.Safari"}, "", []string{tricky}, true); !v.Denied {
			t.Fatalf("expected untrusted defense-in-depth deny for %q, got %+v", tricky, v)
		}
	}
	// Percent-encoded / fullwidth authoritative URL must NEVER grant Allow.
	for _, trickyAllow := range []string{
		"https://docs\u3002example\u3002com/api",
		"https://docs%2eexample%2ecom/api",
	} {
		if v := pol.Evaluate("com.apple.Safari", trickyAllow, ""); v.Allowed {
			t.Fatalf("expected obfuscated authoritative URL %q never to grant Allow, got %+v", trickyAllow, v)
		}
	}
	// Filenames must NOT false-match domain rules.
	if v := pol.Evaluate("com.apple.Safari", "", "report.pdf - main.go - notes.md"); v.Denied || v.Allowed {
		t.Fatalf("expected filename tokens not to match domain rules, got %+v", v)
	}
	// Session allow works for non-denied apps, never overrides deny.
	if err := pol.AllowAppSession("com.example.calc"); err != nil {
		t.Fatal(err)
	}
	if v := pol.Evaluate("com.example.calc", "", ""); !v.Allowed || v.Scope != "session" {
		t.Fatalf("expected session allow for com.example.calc, got %+v", v)
	}
	if err := pol.AllowDomainSession("pay.example.com", false); err != nil {
		t.Fatal(err)
	}
	if v := pol.Evaluate("com.apple.Safari", "https://pay.example.com", ""); !v.Denied {
		t.Fatalf("session allow must NEVER override persisted deny, got %+v", v)
	}
}

func TestV0101SymmetricAppMatchingAndAliases(t *testing.T) {
	shouldMatch := [][2]string{
		{"com.apple.safari", "Safari"},
		{"Safari.app", "com.apple.safari"},
		{"com.google.chrome", "Chrome"},
		{"Google Chrome.app", "com.google.chrome"},
		{"com.microsoft.edgemac", "Edge"},
		{"msedge.exe", "com.microsoft.edgemac"},
		{"org.mozilla.firefox", "Firefox"},
		{"com.brave.browser", "Brave"},
		{"company.thebrowser.browser", "Arc"},
		{"com.apple.terminal", "Terminal"},
		{"com.apple.finder", "Finder"},
		{"com.googlecode.iterm2", "iTerm2"},
		{"com.microsoft.vscode", "VS Code"},
		{"Visual Studio Code.app", "com.microsoft.vscode"},
		{"Code.exe", "com.microsoft.vscode"},
		{"com.example.notes", "notes.app"},
	}
	for _, pair := range shouldMatch {
		if !appTargetMatches(pair[0], pair[1]) {
			t.Fatalf("expected appTargetMatches(%q, %q) == true", pair[0], pair[1])
		}
		if !appTargetMatches(pair[1], pair[0]) {
			t.Fatalf("expected symmetric appTargetMatches(%q, %q) == true", pair[1], pair[0])
		}
	}
	shouldNotMatch := [][2]string{
		{"com.apple.mail", "gmail"},
		{"com.google.gmail", "mail"},
		{"mail", "gmail"},
		{"com.google.chrome", "google"},
		{"com.apple.safari", "com"},
		{"com.apple.safari", "apple"},
		{"com.acme.notes", "com.other.notes"},
	}
	for _, pair := range shouldNotMatch {
		if appTargetMatches(pair[0], pair[1]) || appTargetMatches(pair[1], pair[0]) {
			t.Fatalf("expected appTargetMatches(%q, %q) == false symmetrically", pair[0], pair[1])
		}
	}
}

func TestV0101LoadConfigChangedCanonicalEquality(t *testing.T) {
	cfg1 := config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "Slack", Decision: config.AccessDecisionDeny},
			{Target: "Safari.app", Decision: config.AccessDecisionAllow},
		},
		DomainRules: []config.AccessRule{
			{Target: "pay.example.com.", Decision: config.AccessDecisionDeny},
			{Target: "https://example.com/", Decision: config.AccessDecisionAllow, IncludeSubdomains: true},
		},
	}
	pol, err := NewAppDomainPolicy(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	// Reordered + differently-cased identical rules must report changed=false.
	cfgSame := config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "safari.app", Decision: config.AccessDecisionAllow},
			{Target: "slack", Decision: config.AccessDecisionDeny},
		},
		DomainRules: []config.AccessRule{
			{Target: "example.com", Decision: config.AccessDecisionAllow, IncludeSubdomains: true},
			{Target: "pay.example.com", Decision: config.AccessDecisionDeny},
		},
	}
	if changed, err := pol.LoadConfigChanged(cfgSame); err != nil || changed {
		t.Fatalf("expected changed=false for canonical-equal config, got changed=%v err=%v", changed, err)
	}
	cfgDiff := cfgSame.Clone()
	cfgDiff.DomainRules[0].IncludeSubdomains = false
	if changed, err := pol.LoadConfigChanged(cfgDiff); err != nil || !changed {
		t.Fatalf("expected changed=true for modified rule, got changed=%v err=%v", changed, err)
	}
}

func TestV0101BrowserActionTextDenyAndUnverifiedOriginForcesApproval(t *testing.T) {
	pol, err := NewAppDomainPolicy(config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "com.apple.safari", Decision: config.AccessDecisionAllow},
		},
		DomainRules: []config.AccessRule{
			{Target: "example.com", Decision: config.AccessDecisionAllow, IncludeSubdomains: true},
			{Target: "pay.example.com", Decision: config.AccessDecisionDeny},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Browser window whose title hides the hostname.
	browserWin := domain.WindowIdentity{
		WindowID:             "w-safari",
		PID:                  303,
		ProcessStartUnixNano: 3000,
		AppID:                "Safari",
		BundleID:             "com.apple.Safari",
		Title:                "New Tab",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
		Integrity:            domain.IntegrityMedium,
	}
	b, executed, prompts := newPolicyTestBroker(t, pol, ApprovalTierFullAuto, browserWin, nil)
	rt := ipc.VerifiedPrincipal{PrincipalID: "rt-br", Role: domain.RoleRuntime, InstanceGen: 1}
	if err := b.AcquireWriteLeaseForPrincipal(rt); err != nil {
		t.Fatal(err)
	}

	// 1. Typing denied URL into browser address bar MUST be hard-denied even in FullAuto.
	_, err = b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-type-denied-url",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-1",
		Action:        domain.Action{Kind: domain.ActionText, Text: "https://pay.example.com/login"},
	})
	if !errors.Is(err, ErrAccessDeniedByPolicy) {
		t.Fatalf("expected ErrAccessDeniedByPolicy when typing denied URL in browser, got %v", err)
	}

	// 2. Typing an allowed URL when title hides origin MUST STILL force approval (UnverifiedBrowserOrigin) even in FullAuto!
	res, err := b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-type-unverified-origin",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-2",
		Action:        domain.Action{Kind: domain.ActionText, Text: "https://docs.example.com"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected unverified browser origin to force approval even in FullAuto, got res=%+v err=%v", res, err)
	}
	b.FailPendingChallenges("clear-unverified-1")

	// 3. Clicking in browser with domain-less title MUST force approval even though Safari is allowed and tier is FullAuto.
	res, err = b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-click-unverified-origin",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-3",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 200, Y: 200}, Summary: "Open link"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected browser click with unverified origin to force approval in FullAuto, got res=%+v err=%v", res, err)
	}
	if len(*executed) != 0 || len(*prompts) != 2 {
		t.Fatalf("expected 0 executions and 2 approval prompts, got exec=%d prompts=%d", len(*executed), len(*prompts))
	}
}

func TestV0101BrokerDenyOverridesFullAutoAndRoleMCPAndRuntime(t *testing.T) {
	pol, err := NewAppDomainPolicy(config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "com.acme.deniedapp", Decision: config.AccessDecisionDeny},
		},
		DomainRules: []config.AccessRule{
			{Target: "example.com", Decision: config.AccessDecisionAllow, IncludeSubdomains: true},
			{Target: "pay.example.com", Decision: config.AccessDecisionDeny},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	win := domain.WindowIdentity{
		WindowID:             "w-1",
		PID:                  101,
		ProcessStartUnixNano: 1000,
		AppID:                "com.apple.Safari",
		Title:                "Home",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
		Integrity:            domain.IntegrityMedium,
	}
	b, executed, _ := newPolicyTestBroker(t, pol, ApprovalTierFullAuto, win, nil)

	// Test both RoleRuntime and RoleMCP principals identically.
	for _, tc := range []struct {
		name      string
		principal ipc.VerifiedPrincipal
	}{
		{"runtime", ipc.VerifiedPrincipal{PrincipalID: "rt-1", Role: domain.RoleRuntime, InstanceGen: 1}},
		{"mcp", ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP, InstanceGen: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := b.AcquireWriteLeaseForPrincipal(tc.principal); err != nil {
				t.Fatalf("AcquireWriteLease: %v", err)
			}
			defer b.OnPrincipalInstanceDisconnect(tc.principal.PrincipalID, tc.principal.InstanceGen)

			mintObs := func() string {
				if tc.principal.Role != domain.RoleMCP {
					return "obs-rt"
				}
				obsResp, oErr := b.Observe(context.Background(), tc.principal, ipc.BrokerObserveRequest{})
				if oErr != nil {
					t.Fatalf("Observe: %v", oErr)
				}
				return obsResp.ObservationID
			}

			// open_app to denied app blocked even in FullAuto.
			_, err := b.ProposeVerified(context.Background(), tc.principal, domain.ActionProposal{
				ActionID:      "act-open-app-" + tc.name,
				SessionID:     "sess-policy",
				Epoch:         b.CurrentEpoch(),
				ObservationID: mintObs(),
				Action:        domain.Action{Kind: domain.ActionOpenApp, Text: "com.acme.deniedapp"},
			})
			if !errors.Is(err, ErrAccessDeniedByPolicy) {
				t.Fatalf("expected ErrAccessDeniedByPolicy for open_app, got %v", err)
			}

			// open_url to denied subdomain blocked even under parent allow and FullAuto.
			_, err = b.ProposeVerified(context.Background(), tc.principal, domain.ActionProposal{
				ActionID:      "act-open-url-" + tc.name,
				SessionID:     "sess-policy",
				Epoch:         b.CurrentEpoch(),
				ObservationID: mintObs(),
				Action:        domain.Action{Kind: domain.ActionOpenURL, Text: "https://pay.example.com/cart"},
			})
			if !errors.Is(err, ErrAccessDeniedByPolicy) {
				t.Fatalf("expected ErrAccessDeniedByPolicy for open_url subdomain deny, got %v", err)
			}
		})
	}
	if len(*executed) != 0 {
		t.Fatalf("expected zero executed actions on policy denials, got %d", len(*executed))
	}
}

func TestV0101BrokerAllowSkipsStandardL2ButNeverBypassesL3HardFloors(t *testing.T) {
	pol, err := NewAppDomainPolicy(config.AccessControlConfig{
		AppRules: []config.AccessRule{
			{Target: "com.example.editor", Decision: config.AccessDecisionAllow},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	win := domain.WindowIdentity{
		WindowID:             "w-ed",
		PID:                  202,
		ProcessStartUnixNano: 2000,
		AppID:                "com.example.editor",
		Title:                "Draft",
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
		Integrity:            domain.IntegrityMedium,
	}
	ax := []observe.UIElement{
		{Role: "AXSecureTextField", Sensitive: true, Focused: true, Bounds: domain.Rect{X: 10, Y: 10, Width: 200, Height: 40}},
	}
	b, executed, prompts := newPolicyTestBroker(t, pol, ApprovalTierStandard, win, ax)
	rt := ipc.VerifiedPrincipal{PrincipalID: "rt-allow", Role: domain.RoleRuntime, InstanceGen: 1}
	if err := b.AcquireWriteLeaseForPrincipal(rt); err != nil {
		t.Fatal(err)
	}

	// 1. Ordinary non-hard-floor click executes directly under Standard because app is allowed.
	res, err := b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-benign",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 400, Y: 300}, Summary: "Select paragraph"},
	})
	if err != nil || res.ApprovalRequired || res.Outcome != domain.OutcomeSubmitted {
		t.Fatalf("expected allowed benign L2 click to execute directly, got res=%+v err=%v", res, err)
	}

	// 2. L3 pay verb MUST still require approval.
	res, err = b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-pay",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-2",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 400, Y: 300}, Summary: "Pay now"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected allow rule NOT to bypass pay L3 hard floor, got res=%+v err=%v", res, err)
	}
	b.FailPendingChallenges("test-clear-pay")

	// 3. L3 delete verb MUST still require approval.
	res, err = b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-delete",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-3",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 400, Y: 300}, Summary: "Delete account"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected allow rule NOT to bypass delete L3 hard floor, got res=%+v err=%v", res, err)
	}
	b.FailPendingChallenges("test-clear-delete")

	// 4. Focused password field typing MUST still require approval.
	res, err = b.ProposeVerified(context.Background(), rt, domain.ActionProposal{
		ActionID:      "act-pwd",
		SessionID:     "sess-policy",
		Epoch:         b.CurrentEpoch(),
		ObservationID: "obs-4",
		Action:        domain.Action{Kind: domain.ActionText, Text: "hunter2", Summary: "Enter field"},
	})
	if err != nil || !res.ApprovalRequired {
		t.Fatalf("expected allow rule NOT to bypass password hard floor, got res=%+v err=%v", res, err)
	}

	if len(*executed) != 1 || len(*prompts) != 3 {
		t.Fatalf("expected 1 direct execution and 3 approval prompts, got exec=%d prompts=%d", len(*executed), len(*prompts))
	}
}

func TestV0101ObserveSingleWindowCapturerDirectAndFallback(t *testing.T) {
	epochs := domain.NewEpochController()
	win := domain.WindowIdentity{
		WindowID:             "win-lock-1",
		PID:                  555,
		ProcessStartUnixNano: 5550,
		AppID:                "com.example.docs",
		Title:                "Doc",
		Bounds:               domain.Rect{X: 100, Y: 50, Width: 80, Height: 60},
		Integrity:            domain.IntegrityMedium,
	}
	makeLayout := func(rot int) domain.CompositionLayout {
		return domain.CompositionLayout{
			EncodedSize: domain.Size{Width: 200, Height: 150},
			Tiles: []domain.DisplayTransform{
				{
					DisplayID:       "disp-0",
					IsPrimaryActive: true,
					LogicalBounds:   domain.Rect{X: 0, Y: 0, Width: 200, Height: 150},
					PhysicalBounds:  domain.Rect{X: 0, Y: 0, Width: 200, Height: 150},
					TileRect:        domain.Rect{X: 0, Y: 0, Width: 200, Height: 150},
					ScaleFactor:     1,
					RotationDegrees: rot,
				},
			},
		}
	}
	makeJPEG := func(w, h int, c color.RGBA) []byte {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.SetRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
		return buf.Bytes()
	}

	var (
		imageFetches int
		curLayout    = makeLayout(0)
	)
	directImg := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			directImg.SetRGBA(x, y, color.RGBA{R: 12, G: 200, B: 34, A: 255})
		}
	}
	singleObs := &stubSingleWindowObserver{
		img:    directImg,
		bounds: win.Bounds,
	}

	b, err := NewSafetyBroker(Config{
		SessionID: "sess-sw",
		Epochs:    epochs,
		Executor:  &fakeExecutor{},
		Observer:  singleObs,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				SessionID:       "sess-sw",
				Epoch:           epochs.Current(),
				ObservationID:   p.ObservationID,
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      time.Now(),
				Layout:          curLayout,
				ActiveWindow:    win,
			}, nil
		},
		ObserverFn: func(_ context.Context, includeImage bool, _ int) (domain.ObservationSnapshot, error) {
			var raw []byte
			if includeImage {
				imageFetches++
				raw = makeJPEG(200, 150, color.RGBA{R: 250, G: 10, B: 10, A: 255})
			}
			return domain.ObservationSnapshot{
				SessionID:       "sess-sw",
				Epoch:           epochs.Current(),
				DisplayRevision: 1,
				TargetRevision:  1,
				CapturedAt:      time.Now(),
				Layout:          curLayout,
				ActiveWindow:    win,
				EncodedJPEG:     raw,
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetWindowLock(context.Background(), true); err != nil {
		t.Fatalf("SetWindowLock: %v", err)
	}
	mcp := ipc.VerifiedPrincipal{PrincipalID: "mcp-sw", Role: domain.RoleMCP, InstanceGen: 1}

	// Direct single-window capture preserves desktop coordinate space (200x150 canvas -> 100x75 scaled),
	// renders directImg green pixels inside win.Bounds and #0F172A slate outside.
	resp, err := b.Observe(context.Background(), mcp, ipc.BrokerObserveRequest{IncludeImage: true, MaxEdge: 100})
	if err != nil || resp.Redacted || resp.JPEGBase64 == "" {
		t.Fatalf("direct single-window observe failed: resp=%+v err=%v", resp, err)
	}
	if imageFetches != 0 || singleObs.calls != 1 || singleObs.lastWin != win.WindowID {
		t.Fatalf("expected direct single-window capture with 0 full-display fetches, got fetches=%d calls=%d win=%q", imageFetches, singleObs.calls, singleObs.lastWin)
	}
	rawOut, err := base64.StdEncoding.DecodeString(resp.JPEGBase64)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(rawOut))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 100 || decoded.Bounds().Dy() != 75 {
		t.Fatalf("expected aspect-preserving 100x75 desktop canvas JPEG, got %v", decoded.Bounds())
	}
	// Outside win.Bounds (10,10 in 100x75 corresponds to 20,20 in 200x150) must be #0F172A slate.
	or, og, ob, _ := decoded.At(10, 10).RGBA()
	if or>>8 > 35 || og>>8 > 45 || ob>>8 > 65 {
		t.Fatalf("expected #0F172A slate outside winBounds, got RGB(%d,%d,%d)", or>>8, og>>8, ob>>8)
	}
	// Inside win.Bounds (70,40 in 100x75 corresponds to 140,80 in 200x150) must be green from directImg.
	ir, ig, ib, _ := decoded.At(70, 40).RGBA()
	if ig>>8 < 160 || ir>>8 > 60 || ib>>8 > 80 {
		t.Fatalf("expected unoccluded green pixels inside winBounds, got RGB(%d,%d,%d)", ir>>8, ig>>8, ib>>8)
	}

	// Rotated tile without exact projection falls back cleanly to display capture + masking.
	curLayout = makeLayout(90)
	resp, err = b.Observe(context.Background(), mcp, ipc.BrokerObserveRequest{IncludeImage: true, MaxEdge: 120})
	if err != nil || resp.Redacted || resp.JPEGBase64 == "" {
		t.Fatalf("rotated fallback observe failed: resp=%+v err=%v", resp, err)
	}
	if imageFetches != 1 {
		t.Fatalf("expected 1 fallback display capture for rotated tile, got %d", imageFetches)
	}

	// Empty layout falls back cleanly to display capture + masking.
	curLayout = domain.CompositionLayout{}
	resp, err = b.Observe(context.Background(), mcp, ipc.BrokerObserveRequest{IncludeImage: true, MaxEdge: 120})
	if err != nil || resp.Redacted || resp.JPEGBase64 == "" {
		t.Fatalf("empty layout fallback observe failed: resp=%+v err=%v", resp, err)
	}
	if imageFetches != 2 {
		t.Fatalf("expected 2 fallback display captures for empty layout, got %d", imageFetches)
	}

	// Non-sensitive failure falls back seamlessly to display capture + #0F172A masking.
	curLayout = makeLayout(0)
	singleObs.mu.Lock()
	singleObs.err = errors.New("window capture unsupported")
	singleObs.mu.Unlock()
	resp, err = b.Observe(context.Background(), mcp, ipc.BrokerObserveRequest{IncludeImage: true, MaxEdge: 120})
	if err != nil || resp.Redacted || resp.JPEGBase64 == "" {
		t.Fatalf("fallback observe failed: resp=%+v err=%v", resp, err)
	}
	if imageFetches != 3 {
		t.Fatalf("expected 3 fallback display captures, got %d", imageFetches)
	}

	// Sensitive capture error fails closed without falling back to full-display capture.
	singleObs.mu.Lock()
	singleObs.err = privacy.ErrCaptureBlockedSensitive
	singleObs.mu.Unlock()
	resp, err = b.Observe(context.Background(), mcp, ipc.BrokerObserveRequest{IncludeImage: true, MaxEdge: 120})
	if err != nil || !resp.Redacted || resp.JPEGBase64 != "" {
		t.Fatalf("sensitive CaptureLockedWindow must redact without fallback, got resp=%+v err=%v", resp, err)
	}
	if imageFetches != 3 {
		t.Fatalf("must NOT fall back to full-display capture on sensitive error, got %d", imageFetches)
	}
}
