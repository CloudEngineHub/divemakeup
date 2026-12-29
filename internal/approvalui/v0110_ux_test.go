package approvalui

import (
	"context"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestV0110DefaultArmDelay120msAndKeyboardShortcuts(t *testing.T) {
	useEnglishLocale(t)
	now := time.Now()
	type decRecord struct {
		approved           bool
		setSafetyMode      string
		origin             string
		allowAppForSession bool
	}
	var got []decRecord
	m := NewApprovalModel(ApprovalPrompt{
		ChallengeID:   "ch-v0110-1",
		Epoch:         1,
		Source:        "runtime",
		TargetApp:     "Safari",
		ActionSummary: "Click continue",
		RiskLabel:     "L3_high_risk",
		ExpiresAt:     now.Add(30 * time.Second),
	}, func() time.Time { return now })
	if m.Prompt.ArmDelay != 120*time.Millisecond {
		t.Fatalf("expected default ArmDelay 120ms, got %v", m.Prompt.ArmDelay)
	}
	m.OnDecisionFull = func(approved bool, mode, origin string, allowAppForSession bool) {
		got = append(got, decRecord{approved, mode, origin, allowAppForSession})
	}

	tt := mygoui.NewTester(func() { RenderApproval(m) }, 500, 316)
	defer tt.Close()
	tt.Frame()

	// Unarmed (<120ms): Cmd+Enter must be swallowed with zero approvals.
	m.MarkShown()
	now = now.Add(119 * time.Millisecond)
	if !m.HandleKeyShortcut("enter", true, false) {
		t.Fatal("expected HandleKeyShortcut to consume unarmed Cmd+Enter")
	}
	if len(got) != 0 || m.Decided.Get() != "pending" {
		t.Fatalf("unarmed Cmd+Enter must NOT approve, got=%+v decided=%s", got, m.Decided.Get())
	}

	// Armed (120ms): bare Enter, Return, and Space MUST NOT approve.
	now = now.Add(1 * time.Millisecond)
	if !m.ApproveArmed() {
		t.Fatal("expected ApproveArmed()==true at exact 120ms")
	}
	for _, bare := range []string{"enter", "return", "space"} {
		if !m.HandleKeyShortcut(bare, false, false) {
			t.Fatalf("expected bare %q consumed", bare)
		}
	}
	if len(got) != 0 || m.Decided.Get() != "pending" {
		t.Fatalf("bare Enter/Return/Space must NEVER approve, got=%+v", got)
	}

	// Focused Approve Action receiving repeated Cmd+Enter must be ignored.
	if err := tt.Focus("Approve Action"); err != nil {
		t.Fatalf("Focus Approve Action: %v", err)
	}
	tt.KeyRepeat(mygoui.Super, mygoui.KeyEnter)
	if len(got) != 0 || m.Decided.Get() != "pending" {
		t.Fatalf("repeated Cmd+Enter must NOT approve, got=%+v", got)
	}

	// Focused Approve Action receiving Cmd+Enter approves with origin="keyboard_shortcut".
	tt.Key(mygoui.Super, mygoui.KeyEnter)
	if len(got) != 1 || !got[0].approved || got[0].origin != "keyboard_shortcut" || got[0].allowAppForSession {
		t.Fatalf("expected Cmd+Enter approval with origin=keyboard_shortcut, got=%+v", got)
	}

	// Ctrl+Shift+Enter approves with allowAppForSession=true when TargetApp != "" && !SensitiveRedacted.
	got = nil
	m.LoadPrompt(ApprovalPrompt{
		ChallengeID:   "ch-v0110-2",
		Epoch:         2,
		Source:        "runtime",
		TargetApp:     "Terminal",
		ActionSummary: "Run script",
		RiskLabel:     "L3_high_risk",
		ExpiresAt:     now.Add(30 * time.Second),
	})
	m.MarkShown()
	now = now.Add(120 * time.Millisecond)
	tt.Frame()
	if !m.HandleKeyShortcut("enter", true, true) {
		t.Fatal("expected Ctrl/Cmd+Shift+Enter consumed")
	}
	if len(got) != 1 || !got[0].approved || got[0].origin != "keyboard_shortcut" || !got[0].allowAppForSession {
		t.Fatalf("expected Shift+Cmd/Ctrl+Enter allowAppForSession=true, got=%+v", got)
	}

	// SensitiveRedacted suppresses allowAppForSession even when Shift is held.
	got = nil
	m.LoadPrompt(ApprovalPrompt{
		ChallengeID:       "ch-v0110-3",
		Epoch:             3,
		Source:            "runtime",
		TargetApp:         "1Password",
		ActionSummary:     "Type secret",
		SensitiveRedacted: true,
		RiskLabel:         "L3_high_risk",
		ExpiresAt:         now.Add(30 * time.Second),
	})
	m.MarkShown()
	now = now.Add(120 * time.Millisecond)
	tt.Frame()
	if tt.HasText("Allow App for Session") {
		t.Fatal("Allow App for Session button must be hidden when SensitiveRedacted=true")
	}
	m.HandleKeyShortcut("enter", true, true)
	if len(got) != 1 || !got[0].approved || got[0].origin != "keyboard_shortcut" || got[0].allowAppForSession {
		t.Fatalf("SensitiveRedacted must force allowAppForSession=false, got=%+v", got)
	}

	// Esc rejects immediately at 0ms even before MarkShown.
	got = nil
	m.LoadPrompt(ApprovalPrompt{
		ChallengeID:   "ch-v0110-4",
		Epoch:         4,
		Source:        "runtime",
		TargetApp:     "Safari",
		ActionSummary: "Submit form",
		RiskLabel:     "L3_high_risk",
		ExpiresAt:     now.Add(30 * time.Second),
	})
	if !m.HandleKeyShortcut("esc", false, false) {
		t.Fatal("expected esc consumed")
	}
	if len(got) != 1 || got[0].approved || got[0].origin != "keyboard_shortcut" || m.Decided.Get() != "rejected" {
		t.Fatalf("expected immediate esc rejection, got=%+v decided=%s", got, m.Decided.Get())
	}
}

func TestV0110AllowAppForSessionEightLocalesAndPointerGesture(t *testing.T) {
	wantLabels := map[string]string{
		"en":    "Allow App for Session",
		"zh":    "本会话允许此应用",
		"zh-TW": "本工作階段允許此應用",
		"ja":    "このセッション中は許可",
		"de":    "Für Sitzung erlauben",
		"ko":    "이 세션에서 앱 허용",
		"es":    "Permitir app en sesión",
		"fr":    "Autoriser pour la session",
	}
	for lang, want := range wantLabels {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("DIVE_LANG", lang)
			c := approvalCopyFor(lang)
			if c.allowAppSessionBtn != want {
				t.Fatalf("lang=%s allowAppSessionBtn=%q, want %q", lang, c.allowAppSessionBtn, want)
			}
			now := time.Now()
			var gotApproved, gotAllowApp bool
			var gotOrigin string
			m := NewApprovalModel(ApprovalPrompt{
				ChallengeID:   "ch-allow-app-" + lang,
				Epoch:         1,
				Source:        "runtime",
				TargetApp:     "Finder",
				ActionSummary: "Click Open",
				RiskLabel:     "L3_high_risk",
				ExpiresAt:     now.Add(30 * time.Second),
			}, func() time.Time { return now })
			m.OnDecisionFull = func(approved bool, _ string, origin string, allowApp bool) {
				gotApproved = approved
				gotOrigin = origin
				gotAllowApp = allowApp
			}
			tt := mygoui.NewTester(func() { RenderApproval(m) }, 500, 316)
			defer tt.Close()
			tt.Frame()

			// Unarmed click MUST NOT approve.
			if err := tt.Click(want); err != nil {
				t.Fatalf("unarmed click %q: %v", want, err)
			}
			if m.Decided.Get() != "pending" {
				t.Fatalf("unarmed Allow App for Session must fail closed, got %s", m.Decided.Get())
			}

			// Armed click after 120ms succeeds with physical_pointer + allowAppForSession=true.
			m.MarkShown()
			now = now.Add(120 * time.Millisecond)
			tt.Frame()
			if err := tt.Click(want); err != nil {
				t.Fatalf("armed click %q: %v", want, err)
			}
			if !gotApproved || !gotAllowApp || gotOrigin != "physical_pointer" || m.Decided.Get() != "approved" {
				t.Fatalf("lang=%s unexpected decision: approved=%v allowApp=%v origin=%q decided=%s", lang, gotApproved, gotAllowApp, gotOrigin, m.Decided.Get())
			}
		})
	}
}

func TestV0110InProcessDecisionForwardsOriginAndAllowApp(t *testing.T) {
	var got InProcessDecision
	ctrl := NewInProcessController(InProcessCallbacks{
		SubmitDecision: func(_ context.Context, dec InProcessDecision) error {
			got = dec
			return nil
		},
	}, nil)
	err := ctrl.submitDecisionFullCallback(context.Background(), ipc.ApprovalDecisionPayload{
		ChallengeID:    "ch-inproc",
		ChallengeNonce: "n-1",
		Epoch:          7,
		Approved:       true,
		SetSafetyMode:  "standard",
	}, "keyboard_shortcut", true)
	if err != nil {
		t.Fatalf("submitDecisionFullCallback: %v", err)
	}
	if !got.Approved || got.Origin != "keyboard_shortcut" || !got.AllowAppForSession || got.SetSafetyMode != "standard" {
		t.Fatalf("unexpected InProcessDecision: %+v", got)
	}

	// Verify persistentApprovalCoordinator.deliverDecisionFull also populates ipc.ApprovalDecisionPayload.
	var gotPayload ipc.ApprovalDecisionPayload
	coord := &persistentApprovalCoordinator{
		model: NewApprovalModel(ApprovalPrompt{ChallengeID: "ch-ipc", Epoch: 8, TargetApp: "Safari"}, nil),
		send: func(_ context.Context, p ipc.ApprovalDecisionPayload) error {
			gotPayload = p
			return nil
		},
		runOnUI:     func(fn func()) { fn() },
		callTimeout: time.Second,
		retryDelay:  5 * time.Millisecond,
	}
	ch := ipc.ApprovalChallengePayload{ChallengeID: "ch-ipc", ChallengeNonce: "n-ipc", Epoch: 8}
	coord.setActive(ch)
	coord.deliverDecisionFull(context.Background(), ch, true, "", "keyboard_shortcut", true, false)
	if !gotPayload.Approved || gotPayload.Origin != "keyboard_shortcut" || !gotPayload.AllowAppForSession {
		t.Fatalf("unexpected IPC ApprovalDecisionPayload: %+v", gotPayload)
	}
}
