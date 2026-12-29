package broker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

type v0110StubExec struct {
	mu           sync.Mutex
	executed     int
	releaseKeys  int
	releaseBtns  int
	blockStarted chan struct{}
	blockRelease chan struct{}
}

func (e *v0110StubExec) Execute(ctx context.Context, _ domain.Action) (domain.Outcome, error) {
	if e.blockStarted != nil {
		select {
		case e.blockStarted <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return domain.OutcomeUnknown, ctx.Err()
		case <-e.blockRelease:
		}
	}
	e.mu.Lock()
	e.executed++
	e.mu.Unlock()
	return domain.OutcomeVerified, nil
}

func (e *v0110StubExec) ReleaseKey(string) error {
	e.mu.Lock()
	e.releaseKeys++
	e.mu.Unlock()
	return nil
}

func (e *v0110StubExec) ReleaseButton(string) error {
	e.mu.Lock()
	e.releaseBtns++
	e.mu.Unlock()
	return nil
}

func TestV0110QuietPeriodYield(t *testing.T) {
	if DefaultHumanYieldQuietPeriod != 1500*time.Millisecond {
		t.Fatalf("DefaultHumanYieldQuietPeriod = %v, want 1500ms", DefaultHumanYieldQuietPeriod)
	}
	var mu sync.Mutex
	now := time.Now()
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	g := NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn)
	if active, rem := g.Active(); active || rem != 0 {
		t.Fatalf("expected inactive quiet guard, got active=%v rem=%v", active, rem)
	}
	g.RecordYield(DefaultHumanYieldQuietPeriod)
	if active, rem := g.Active(); !active || rem != 1500*time.Millisecond {
		t.Fatalf("expected 1500ms yield active, got active=%v rem=%v", active, rem)
	}
	// Shorter yield must not pull yieldUntil backward.
	g.RecordYield(200 * time.Millisecond)
	if rem := g.Remaining(); rem != 1500*time.Millisecond {
		t.Fatalf("shorter RecordYield shortened remaining to %v", rem)
	}
	advance(1000 * time.Millisecond)
	if rem := g.Remaining(); rem != 500*time.Millisecond {
		t.Fatalf("expected 500ms remaining, got %v", rem)
	}
	advance(600 * time.Millisecond)
	if active, rem := g.Active(); active || rem != 0 {
		t.Fatalf("expected expired yield, got active=%v rem=%v", active, rem)
	}
}

func TestV0110ObserveTokenTTL5mAndBenignTargetRev(t *testing.T) {
	if ObserveTokenTTL != 5*time.Minute {
		t.Fatalf("ObserveTokenTTL = %v, want 5m", ObserveTokenTTL)
	}
	if !strings.Contains(ErrObserveTokenExpired.Error(), ">5m") {
		t.Fatalf("expected ErrObserveTokenExpired to mention >5m, got %q", ErrObserveTokenExpired.Error())
	}

	now := time.Now()
	nowFn := func() time.Time { return now }
	st := NewObserveTokenStore(ObserveTokenTTL, 8, nowFn)

	tok, err := st.Issue("mcp-1", domain.RoleMCP, "sess-1", 1, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(4*time.Minute + 30*time.Second)
	// Benign targetRev increment on same displayRev/epoch/session/principal/role succeeds.
	if err := st.Consume(tok, "mcp-1", domain.RoleMCP, "sess-1", 1, 10, 9); err != nil {
		t.Fatalf("expected benign targetRev increment to succeed, got %v", err)
	}
	// Single-use still enforced.
	if err := st.Consume(tok, "mcp-1", domain.RoleMCP, "sess-1", 1, 10, 9); !errors.Is(err, ErrObserveTokenUsed) {
		t.Fatalf("expected ErrObserveTokenUsed on replay, got %v", err)
	}

	// Regression in targetRev fails closed as stale.
	tokReg, err := st.Issue("mcp-1", domain.RoleMCP, "sess-1", 1, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Consume(tokReg, "mcp-1", domain.RoleMCP, "sess-1", 1, 10, 4); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("expected ErrObserveTokenStale on targetRev regression, got %v", err)
	}

	// displayRev mismatch fails closed as stale.
	tokDisp, err := st.Issue("mcp-1", domain.RoleMCP, "sess-1", 1, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Consume(tokDisp, "mcp-1", domain.RoleMCP, "sess-1", 1, 11, 5); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("expected ErrObserveTokenStale on displayRev change, got %v", err)
	}

	// Role mismatch fails closed.
	tokRole, err := st.Issue("mcp-1", domain.RoleMCP, "sess-1", 1, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Consume(tokRole, "mcp-1", domain.RoleRuntime, "sess-1", 1, 10, 5); !errors.Is(err, ErrObserveTokenStale) {
		t.Fatalf("expected ErrObserveTokenStale on role mismatch, got %v", err)
	}

	// Expired after 5m.
	tokExp, err := st.Issue("mcp-1", domain.RoleMCP, "sess-1", 1, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(5*time.Minute + time.Second)
	if err := st.Consume(tokExp, "mcp-1", domain.RoleMCP, "sess-1", 1, 10, 5); !errors.Is(err, ErrObserveTokenExpired) {
		t.Fatalf("expected ErrObserveTokenExpired after 5m, got %v", err)
	}
}

func TestV0110ApprovalOriginAndExplicitUserIntent(t *testing.T) {
	needsHand := ActionFloorVerdict{HardFloor: true, NeedsHand: true}
	if err := ValidateApprovalOrigin(needsHand, OriginPhysicalPointer); err != nil {
		t.Fatalf("OriginPhysicalPointer should be allowed: %v", err)
	}
	if err := ValidateApprovalOrigin(needsHand, OriginKeyboardShortcut); err != nil {
		t.Fatalf("OriginKeyboardShortcut should be allowed: %v", err)
	}
	if err := ValidateApprovalOrigin(needsHand, OriginVoice); !errors.Is(err, ErrVoiceApprovalForbidden) {
		t.Fatalf("OriginVoice must be rejected for needsHand, got %v", err)
	}
	if err := ValidateApprovalOrigin(ActionFloorVerdict{}, OriginVoice); err != nil {
		t.Fatalf("OriginVoice should be allowed when !NeedsHand, got %v", err)
	}
	if err := ValidateApprovalOrigin(needsHand, ApprovalOrigin("bogus")); !errors.Is(err, ErrVoiceApprovalForbidden) {
		t.Fatalf("unknown origin must be rejected, got %v", err)
	}

	cases := []struct {
		prompt   string
		send     bool
		del      bool
		terminal bool
	}{
		{"please send the report to Alice", true, false, false},
		{"请发送邮件给张三", true, false, false},
		{"請發送訊息", true, false, false},
		{"メールを送信してください", true, false, false},
		{"Bitte senden Sie die Datei", true, false, false},
		{"메시지를 보내 주세요", true, false, false},
		{"por favor enviar el correo", true, false, false},
		{"veuillez envoyer le message", true, false, false},
		{"delete old logs", false, true, false},
		{"删除临时文件", false, true, false},
		{"刪除舊檔案", false, true, false},
		{"ファイルを削除して", false, true, false},
		{"alte Dateien löschen", false, true, false},
		{"임시 파일 삭제", false, true, false},
		{"eliminar archivos", false, true, false},
		{"supprimer le dossier", false, true, false},
		{"open terminal and run script", false, false, true},
		{"打开终端执行脚本", false, false, true},
		{"開啟終端機執行腳本", false, false, true},
		{"ターミナルで実行して", false, false, true},
		{"Befehl ausführen", false, false, true},
		{"터미널에서 실행", false, false, true},
		{"ejecutar el comando", false, false, true},
		{"exécuter la commande", false, false, true},
		{"do not send or delete, just check pay $50", false, false, false},
		{"不要发送也不要删除", false, false, false},
	}
	for _, tc := range cases {
		got := ExtractExplicitUserIntent(tc.prompt)
		if got.AllowSend != tc.send || got.AllowDelete != tc.del || got.AllowTerminal != tc.terminal {
			t.Errorf("ExtractExplicitUserIntent(%q) = %+v, want send=%v del=%v term=%v", tc.prompt, got, tc.send, tc.del, tc.terminal)
		}
	}

	normalWin := domain.WindowIdentity{AppID: "com.example.notes", Title: "Draft", Integrity: domain.IntegrityMedium}
	chatWin := domain.WindowIdentity{AppID: "com.tinyspeck.slackmacgap", Title: "Slack", Integrity: domain.IntegrityMedium}
	pwdWin := domain.WindowIdentity{AppID: "com.1password.1password", Title: "Vault", Integrity: domain.IntegrityMedium}

	sendAct := domain.Action{Kind: domain.ActionClick, Summary: "Send message", BaseRisk: domain.RiskL2Interactive}
	v := EvaluateActionFloorWithIntent(sendAct, normalWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowSend: true})
	if v.RequireApproval || v.NeedsHand || v.HardFloor || v.Reason != "relaxed_safe_explicit_user_intent_send" {
		t.Fatalf("expected relaxed_safe_explicit_user_intent_send, got %+v", v)
	}
	chatSendAct := domain.Action{Kind: domain.ActionPress, Keys: []string{"enter"}, Summary: "reply", BaseRisk: domain.RiskL2Interactive}
	v = EvaluateActionFloorWithIntent(chatSendAct, chatWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowSend: true})
	if v.RequireApproval || v.Reason != "relaxed_safe_explicit_user_intent_send" {
		t.Fatalf("expected chat_send downgrade, got %+v", v)
	}
	// Web-tainted or Standard tier must NOT downgrade.
	if v := EvaluateActionFloorWithIntent(sendAct, normalWin, true, ApprovalTierRelaxedSafe, UserIntentFlags{AllowSend: true}); !v.RequireApproval {
		t.Fatalf("web-tainted send must stay gated, got %+v", v)
	}
	if v := EvaluateActionFloorWithIntent(sendAct, normalWin, false, ApprovalTierStandard, UserIntentFlags{AllowSend: true}); !v.RequireApproval {
		t.Fatalf("standard tier send must stay gated, got %+v", v)
	}
	// Delete downgrade.
	delAct := domain.Action{Kind: domain.ActionClick, Summary: "Delete draft", BaseRisk: domain.RiskL2Interactive}
	v = EvaluateActionFloorWithIntent(delAct, normalWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowDelete: true})
	if v.RequireApproval || v.Reason != "relaxed_safe_explicit_user_intent_delete" {
		t.Fatalf("expected delete downgrade, got %+v", v)
	}
	// High-risk app / terminal downgrade.
	termOpenAct := domain.Action{Kind: domain.ActionOpenApp, Text: "Terminal", Summary: "Open Terminal", BaseRisk: domain.RiskL1LowImpact}
	v = EvaluateActionFloorWithIntent(termOpenAct, normalWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowTerminal: true})
	if v.RequireApproval || v.Reason != "relaxed_safe_explicit_user_intent_terminal" {
		t.Fatalf("expected terminal open_app downgrade, got %+v", v)
	}
	// Terminal intent must NOT downgrade a delete command unless AllowDelete is also set.
	termDelAct := domain.Action{Kind: domain.ActionClick, Summary: "run script delete files", BaseRisk: domain.RiskL2Interactive}
	if v := EvaluateActionFloorWithIntent(termDelAct, normalWin, false, ApprovalTierRelaxedSafe, UserIntentFlags{AllowTerminal: true}); !v.RequireApproval {
		t.Fatalf("terminal intent must not downgrade delete action, got %+v", v)
	}
	// Payment / currency / sensitive window / window_close / invalid URL must NEVER downgrade.
	allIntent := UserIntentFlags{AllowSend: true, AllowDelete: true, AllowTerminal: true}
	neverDowngrade := []struct {
		name string
		act  domain.Action
		win  domain.WindowIdentity
	}{
		{"pay_verb", domain.Action{Kind: domain.ActionClick, Summary: "Pay now"}, normalWin},
		{"send_with_currency", domain.Action{Kind: domain.ActionClick, Summary: "Send $50"}, normalWin},
		{"chat_send_currency", domain.Action{Kind: domain.ActionPress, Keys: []string{"enter"}, Text: "pay $20"}, chatWin},
		{"sensitive_window", sendAct, pwdWin},
		{"window_close", domain.Action{Kind: domain.ActionHotkey, Keys: []string{"cmd", "q"}, Summary: "Quit"}, normalWin},
		{"invalid_url", domain.Action{Kind: domain.ActionOpenURL, Text: "javascript:alert(1)"}, normalWin},
	}
	for _, tc := range neverDowngrade {
		if v := EvaluateActionFloorWithIntent(tc.act, tc.win, false, ApprovalTierRelaxedSafe, allIntent); !v.RequireApproval {
			t.Errorf("%s must NEVER be downgraded by user intent, got %+v", tc.name, v)
		}
	}
}

func TestV0110HandleHumanYieldSessionAllowAndTaskIntent(t *testing.T) {
	var mu sync.Mutex
	now := time.Now()
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var curApp atomic.Value
	curApp.Store("com.example.SlackApp")

	exec := &v0110StubExec{}
	var lastPrompt ApprovalPrompt
	var promptMu sync.Mutex

	b, err := NewSafetyBroker(Config{
		SessionID: "sess-v0110",
		Quiet:     NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		Executor:  exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			appID, _ := curApp.Load().(string)
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-1",
					PID:                  4242,
					ProcessStartUnixNano: 99,
					AppID:                appID,
					Title:                "Workspace",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		ApprovalSink: func(p ApprovalPrompt) {
			promptMu.Lock()
			lastPrompt = p
			promptMu.Unlock()
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-1", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}

	// 1. Create a pending challenge, then trigger HandleHumanYield.
	prop1, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-send-1",
		ObservationID: "obs-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}, Summary: "Send message"},
	})
	if err != nil || !prop1.ApprovalRequired {
		t.Fatalf("expected approval required, got %+v err=%v", prop1, err)
	}
	epochBefore := b.CurrentEpoch()
	yieldDur := b.HandleHumanYield("mouse moved")
	if yieldDur != DefaultHumanYieldQuietPeriod {
		t.Fatalf("HandleHumanYield returned %v, want %v", yieldDur, DefaultHumanYieldQuietPeriod)
	}
	if b.CurrentEpoch() != epochBefore {
		t.Fatalf("HandleHumanYield must NOT revoke epoch (before=%d after=%d)", epochBefore, b.CurrentEpoch())
	}
	if rem := b.QuietRemaining(); rem != DefaultHumanYieldQuietPeriod {
		t.Fatalf("QuietRemaining() = %v, want %v", rem, DefaultHumanYieldQuietPeriod)
	}
	if av := b.LastActionVisual(); av == nil || av.Phase != "yielding" {
		t.Fatalf("expected yielding visual phase, got %+v", av)
	}
	// Pending challenge must still be alive after yield cooldown expires.
	advance(DefaultHumanYieldQuietPeriod + 10*time.Millisecond)
	promptMu.Lock()
	ch := lastPrompt
	promptMu.Unlock()
	if !b.HasPendingChallenge(ch.ChallengeID, ch.Epoch) {
		t.Fatal("HandleHumanYield must NOT clear pending challenges")
	}

	// Approve with OriginKeyboardShortcut + AllowAppForSession.
	approver := ipc.VerifiedPrincipal{PrincipalID: "app-1", Role: domain.RoleApproval, InstanceGen: 1}
	res, err := b.SubmitApproval(context.Background(), approver, ApprovalSubmission{
		ChallengeID:        ch.ChallengeID,
		ChallengeNonce:     ch.ChallengeNonce,
		Epoch:              ch.Epoch,
		Approved:           true,
		Origin:             OriginKeyboardShortcut,
		AllowAppForSession: true,
	})
	if err != nil || res.Outcome != domain.OutcomeVerified {
		t.Fatalf("SubmitApproval with keyboard_shortcut+AllowAppForSession failed: res=%+v err=%v", res, err)
	}

	// Subsequent non-pay send in the same app (case-insensitive) skips approval!
	prop2, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-send-2",
		ObservationID: "obs-2",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 120, Y: 120}, Summary: "Send reply"},
	})
	if err != nil || prop2.ApprovalRequired || prop2.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected session-allowed send to execute directly, got res=%+v err=%v", prop2, err)
	}

	// Payment / currency / invalid URL / high_risk_app / window_close must still require approval!
	for _, tc := range []struct {
		id  string
		act domain.Action
	}{
		{"act-pay", domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 12, Y: 12}, Summary: "Pay $99"}},
		{"act-send-usd", domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 12, Y: 12}, Summary: "Send $20"}},
		{"act-close", domain.Action{Kind: domain.ActionHotkey, Keys: []string{"cmd", "q"}, Summary: "Quit"}},
		{"act-term", domain.Action{Kind: domain.ActionOpenApp, Text: "Terminal", Summary: "Open Terminal"}},
	} {
		r, rErr := b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-v0110",
			Epoch:         b.CurrentEpoch(),
			PrincipalID:   "rt-1",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      tc.id,
			ObservationID: "obs-" + tc.id,
			Action:        tc.act,
		})
		if rErr != nil || !r.ApprovalRequired {
			t.Errorf("%s must still require approval despite sessionAllowedApps, got res=%+v err=%v", tc.id, r, rErr)
		}
		b.FailPendingChallenges("test reset")
	}

	// ClearSessionAllowedApps revokes session allowance.
	b.ClearSessionAllowedApps()
	prop3, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-send-3",
		ObservationID: "obs-3",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 200, Y: 200}, Summary: "Send again"},
	})
	if err != nil || !prop3.ApprovalRequired {
		t.Fatalf("expected approval required after ClearSessionAllowedApps, got res=%+v err=%v", prop3, err)
	}
	b.FailPendingChallenges("test reset")

	// RelaxedSafe + SetTaskUserIntent relaxes explicit send and open_app(Terminal) for RoleRuntime,
	// and ResetHumanSessionTaint clears it.
	if err := b.SetApprovalTier(ApprovalTierRelaxedSafe); err != nil {
		t.Fatal(err)
	}
	b.SetTaskUserIntent("open terminal and send the build log")
	rTerm, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-open-term-intent",
		ObservationID: "obs-term-intent",
		Action:        domain.Action{Kind: domain.ActionOpenApp, Text: "Terminal", Summary: "Open Terminal"},
	})
	if err != nil || rTerm.ApprovalRequired || rTerm.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected relaxed_safe terminal intent to open Terminal without prompt, got res=%+v err=%v", rTerm, err)
	}
	if !b.ResetHumanSessionTaint() {
		t.Fatal("expected ResetHumanSessionTaint to succeed for RoleRuntime lease")
	}
	rSendAfterReset, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "rt-1",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-send-after-reset",
		ObservationID: "obs-send-after-reset",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 240, Y: 240}, Summary: "Send message"},
	})
	if err != nil || !rSendAfterReset.ApprovalRequired {
		t.Fatalf("expected approval required after ResetHumanSessionTaint cleared intent, got res=%+v err=%v", rSendAfterReset, err)
	}
	b.FailPendingChallenges("test reset")

	// RoleMCP must NOT inherit taskUserIntent.
	b.OnPrincipalDisconnect("rt-1")
	if err := b.AcquireWriteLease("mcp-1", domain.RoleMCP); err != nil {
		t.Fatal(err)
	}
	b.SetTaskUserIntent("send the report")
	if b.ResetHumanSessionTaint() {
		t.Fatal("ResetHumanSessionTaint must return false while RoleMCP owns write lease")
	}
	mcpObs, err := b.Observe(context.Background(), ipc.VerifiedPrincipal{PrincipalID: "mcp-1", Role: domain.RoleMCP}, ipc.BrokerObserveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	rMCP, err := b.Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-v0110",
		Epoch:         b.CurrentEpoch(),
		PrincipalID:   "mcp-1",
		PrincipalRole: domain.RoleMCP,
		ActionID:      "act-mcp-send",
		ObservationID: mcpObs.ObservationID,
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 280, Y: 280}, Summary: "Send report"},
	})
	if err != nil || !rMCP.ApprovalRequired {
		t.Fatalf("RoleMCP must NOT inherit taskUserIntent, got res=%+v err=%v", rMCP, err)
	}
}

func TestV0110HandleHumanYieldCancelsInflight(t *testing.T) {
	now := time.Now()
	nowFn := func() time.Time { return now }
	exec := &v0110StubExec{
		blockStarted: make(chan struct{}, 1),
		blockRelease: make(chan struct{}),
	}
	ledger := NewInputLedger("sess-yield", 1, "")
	b, err := NewSafetyBroker(Config{
		SessionID:       "sess-yield",
		Ledger:          ledger,
		Quiet:           NewQuietPeriodGuardWithClock(DefaultQuietPeriodConfig(), nowFn),
		RelaxedApproval: true,
		Executor:        exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			return domain.ObservationSnapshot{
				ObservationID: p.ObservationID,
				SessionID:     p.SessionID,
				Epoch:         p.Epoch,
				CapturedAt:    nowFn(),
				ActiveWindow: domain.WindowIdentity{
					WindowID:             "win-yield",
					PID:                  5151,
					ProcessStartUnixNano: 77,
					AppID:                "com.example.editor",
					Title:                "Editor",
					Integrity:            domain.IntegrityMedium,
				},
			}, nil
		},
		NowFn: nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.SetTakeoverMonitorHealthy(true)
	if err := b.AcquireWriteLease("rt-y", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	if err := ledger.MarkKeyDown(b.CurrentEpoch(), "shift"); err != nil {
		t.Fatal(err)
	}
	epochBefore := b.CurrentEpoch()

	done := make(chan domain.ActionResult, 1)
	go func() {
		res, _ := b.Propose(context.Background(), domain.ActionProposal{
			SessionID:     "sess-yield",
			Epoch:         epochBefore,
			PrincipalID:   "rt-y",
			PrincipalRole: domain.RoleRuntime,
			ActionID:      "act-inflight",
			ObservationID: "obs-inflight",
			Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 20, Y: 20}, Summary: "click"},
		})
		done <- res
	}()

	select {
	case <-exec.blockStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight Execute to start")
	}

	b.HandleHumanYield("pointer moved")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for HandleHumanYield to cancel in-flight Execute")
	}
	if b.CurrentEpoch() != epochBefore {
		t.Fatalf("epoch changed on HandleHumanYield: before=%d after=%d", epochBefore, b.CurrentEpoch())
	}
	exec.mu.Lock()
	relKeys := exec.releaseKeys
	exec.mu.Unlock()
	if relKeys != 1 {
		t.Fatalf("expected ReleaseKey to be called once by HandleHumanYield, got %d", relKeys)
	}
}

func TestV0110DaemonCombinedApprovalAndUnifiedBinaryProvision(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	launcherBin := filepath.Join(binDir, "dive-launcher"+ext)
	if err := os.WriteFile(launcherBin, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(tmp, "b.sock")

	var gotPrompt atomic.Bool
	var empties atomic.Int32
	d, err := NewDaemon(DaemonConfig{
		SocketPath:             sockPath,
		AllowedBinDir:          binDir,
		TicketDir:              filepath.Join(tmp, "t"),
		InProcessApprovalReady: true,
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) {
			return ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: launcherBin}, nil
		},
		ApprovalSink: func(_ ApprovalPrompt) {
			gotPrompt.Store(true)
		},
		OnChallengesEmpty: func() {
			empties.Add(1)
		},
		BrokerConfig: Config{
			SessionID: "sess-d-v0110",
			Executor:  &v0110StubExec{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    time.Now(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "w1",
						PID:                  100,
						ProcessStartUnixNano: 1,
						AppID:                "com.example.app",
						Title:                "App",
						Integrity:            domain.IntegrityMedium,
					},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()

	if _, err := d.ProvisionPeer(ipc.ProvisionPeerRequest{
		Role:       domain.RoleApproval,
		PID:        os.Getpid(),
		BinaryPath: launcherBin,
	}); !errors.Is(err, ipc.ErrApprovalAlreadyOpen) {
		t.Fatalf("expected ErrApprovalAlreadyOpen, got %v", err)
	}
	resp, err := d.ProvisionPeer(ipc.ProvisionPeerRequest{
		Role:       domain.RoleMCP,
		PID:        os.Getpid(),
		BinaryPath: launcherBin,
	})
	if err != nil || resp.PrincipalID == "" {
		t.Fatalf("ProvisionPeer(dive-launcher, RoleMCP) failed: %+v err=%v", resp, err)
	}
	// Verify MsgBrokerStatus reports ApprovalReady == true over real IPC with zero RoleApproval peers.
	ticket, secret, err := ipc.ConsumeTicketFile(resp.TicketPath)
	if err != nil {
		t.Fatalf("ConsumeTicketFile: %v", err)
	}
	defer clear(secret)
	cli, err := ipc.Dial(context.Background(), ticket.SocketPath, ticket.PrincipalID, secret)
	if err != nil {
		t.Fatalf("ipc.Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()
	var status ipc.BrokerStatusResponse
	if err := cli.Call(context.Background(), ipc.MsgBrokerStatus, nil, &status); err != nil {
		t.Fatalf("MsgBrokerStatus failed: %v", err)
	}
	if !status.ApprovalReady {
		t.Fatal("expected MsgBrokerStatus.ApprovalReady == true with InProcessApprovalReady")
	}

	// Verify MsgApprovalDecision forwards Origin and AllowAppForSession end-to-end through handleIPC.
	d.Broker().SetTakeoverMonitorHealthy(true)
	if err := d.Broker().AcquireWriteLease("rt-ipc", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	var lastCh atomic.Value
	d2, err := NewDaemon(DaemonConfig{
		SocketPath:    filepath.Join(tmp, "b2.sock"),
		AllowedBinDir: binDir,
		TicketDir:     filepath.Join(tmp, "t2"),
		ApprovalSink: func(p ApprovalPrompt) {
			lastCh.Store(p)
		},
		BrokerConfig: Config{
			SessionID: "sess-d2-v0110",
			Executor:  &v0110StubExec{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				return domain.ObservationSnapshot{
					ObservationID: p.ObservationID,
					SessionID:     p.SessionID,
					Epoch:         p.Epoch,
					CapturedAt:    time.Now(),
					ActiveWindow: domain.WindowIdentity{
						WindowID:             "w2",
						PID:                  200,
						ProcessStartUnixNano: 2,
						AppID:                "com.example.chat",
						Title:                "Chat",
						Integrity:            domain.IntegrityMedium,
					},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d2.Close() }()
	d2.Broker().SetTakeoverMonitorHealthy(true)
	if err := d2.Broker().AcquireWriteLease("rt-2", domain.RoleRuntime); err != nil {
		t.Fatal(err)
	}
	pr, err := d2.Broker().Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-d2-v0110",
		Epoch:         d2.Broker().CurrentEpoch(),
		PrincipalID:   "rt-2",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-d2-1",
		ObservationID: "obs-d2-1",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 10, Y: 10}, Summary: "Send hi"},
	})
	if err != nil || !pr.ApprovalRequired {
		t.Fatalf("expected approval required, got %+v err=%v", pr, err)
	}
	prompt := lastCh.Load().(ApprovalPrompt)
	decRaw := []byte(`{"challenge_id":"` + prompt.ChallengeID + `","challenge_nonce":"` + prompt.ChallengeNonce + `","epoch":1,"approved":true,"origin":"keyboard_shortcut","allow_app_for_session":true,"submitted_at_unix_ms":1}`)
	if _, err := d2.handleIPC(context.Background(), ipc.VerifiedPrincipal{PrincipalID: "app-2", Role: domain.RoleApproval, InstanceGen: 1}, ipc.MsgApprovalDecision, decRaw); err != nil {
		t.Fatalf("handleIPC MsgApprovalDecision failed: %v", err)
	}
	pr2, err := d2.Broker().Propose(context.Background(), domain.ActionProposal{
		SessionID:     "sess-d2-v0110",
		Epoch:         d2.Broker().CurrentEpoch(),
		PrincipalID:   "rt-2",
		PrincipalRole: domain.RoleRuntime,
		ActionID:      "act-d2-2",
		ObservationID: "obs-d2-2",
		Action:        domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 120, Y: 120}, Summary: "Send bye"},
	})
	if err != nil || pr2.ApprovalRequired || pr2.Outcome != domain.OutcomeVerified {
		t.Fatalf("expected AllowAppForSession forwarded via MsgApprovalDecision to allow subsequent send, got %+v err=%v", pr2, err)
	}
	// Verify backward compatibility with legacy payloads omitting Origin and AllowAppForSession.
	var legacy ipc.ApprovalDecisionPayload
	if err := decodeStrictPayload([]byte(`{"challenge_id":"c1","challenge_nonce":"n1","epoch":1,"approved":true,"submitted_at_unix_ms":1}`), &legacy); err != nil {
		t.Fatalf("decode legacy ApprovalDecisionPayload failed: %v", err)
	}
	if legacy.Origin != "" || legacy.AllowAppForSession {
		t.Fatalf("unexpected legacy payload defaults: %+v", legacy)
	}
}
