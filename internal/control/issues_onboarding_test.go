package control

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIssueCatalogCompletenessAndZeroSecretLeakage(t *testing.T) {
	codes := AllIssueCodes()
	if len(codes) != 20 {
		t.Fatalf("expected 20 canonical M1 IssueCodes, got %d", len(codes))
	}

	seen := make(map[IssueCode]bool, len(codes))
	for _, code := range codes {
		if seen[code] {
			t.Fatalf("duplicate issue code %q", code)
		}
		seen[code] = true

		iss := NewIssue(code)
		if iss.Code != code {
			t.Fatalf("NewIssue(%q).Code = %q", code, iss.Code)
		}
		if strings.TrimSpace(iss.Title("zh")) == "" || strings.TrimSpace(iss.Title("en")) == "" {
			t.Fatalf("issue %q missing localized title", code)
		}
		if strings.TrimSpace(iss.Summary("zh")) == "" || strings.TrimSpace(iss.Summary("en")) == "" {
			t.Fatalf("issue %q missing localized summary", code)
		}
		if len(iss.Actions) == 0 {
			t.Fatalf("issue %q has no actionable recovery buttons", code)
		}
		for _, act := range iss.Actions {
			if strings.TrimSpace(act.Label("zh")) == "" || strings.TrimSpace(act.Label("en")) == "" {
				t.Fatalf("issue %q action %q missing bilingual label", code, act.Kind)
			}
		}
	}

	// Secret/raw-text redaction verification across canary tokens, URL queries, HTTP bodies, and WSS close reasons (Pi P2-9).
	canaries := []string{
		"sk-CANARY-SECRET-99887766",
		"AIzaSyCANARY_KEY_123456",
		"x-goog-api-key=LEAKED_QUERY_TOKEN",
		"RAW_UPSTREAM_JSON_BODY_SENSITIVE_DETAIL",
		"WSS_CLOSE_REASON_PRIVATE_TRACE_ID",
	}
	errInputs := []struct {
		err      error
		wantCode IssueCode
	}{
		{fmt.Errorf("401 unauthorized: bearer %s %s", canaries[0], canaries[3]), IssueAPIKeyRejected},
		{fmt.Errorf("dial wss://host?%s failed: %s", canaries[2], canaries[4]), IssueNetworkDisconnected},
		{fmt.Errorf("secret not found for %s", canaries[1]), IssueAPIKeyMissing},
		{fmt.Errorf("workspace_id invalid for %s", canaries[0]), IssueWorkspaceIDRequired},
		{fmt.Errorf("self-pollution detected on %s", canaries[3]), IssueSelfPollutionDetected},
		{fmt.Errorf("sensitive secure-input window %s", canaries[4]), IssueSensitiveWindowPaused},
		{fmt.Errorf("global hotkey failed %s", canaries[0]), IssueHotkeyUnavailable},
		{fmt.Errorf("wrapped: %w (%s)", ErrBudgetExhausted, canaries[1]), IssueBudgetHardLimitReached},
	}

	for _, tc := range errInputs {
		iss := ClassifyError(tc.err)
		if iss.Code != tc.wantCode {
			t.Fatalf("ClassifyError(%q) got %q want %q", tc.err, iss.Code, tc.wantCode)
		}
		rendered := strings.Join([]string{iss.TitleZH, iss.TitleEN, iss.SummaryZH, iss.SummaryEN}, " ")
		for _, canary := range canaries {
			if strings.Contains(rendered, canary) {
				t.Fatalf("LEAK: ClassifyError echoed canary %q into Issue %q", canary, iss.Code)
			}
		}
	}
	if got := ClassifyError(errors.New("unknown random failure")).Code; got != IssueNetworkDisconnected {
		t.Fatalf("unexpected fallback issue code: %q", got)
	}
}

func TestOnboardingStateMachineTCCRestartCapAndAuthIsolation(t *testing.T) {
	now := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	// 1. Standard v2 Welcome -> ConnectAI -> Permissions (denied -> guided -> restart allowed once -> cap blocks 2nd restart).
	m := NewOnboardingMachine(DefaultOnboardingState(), nowFn)
	m.MarkShown()
	if step := m.AdvanceFromWelcome(); step != OnboardingStepConnectAI {
		t.Fatalf("expected connect_ai step, got %q", step)
	}
	if step := m.AdvanceFromProviderSetup(false); step != OnboardingStepPermissions {
		t.Fatalf("expected permissions step, got %q", step)
	}

	deniedPerms := PermissionSnapshot{ScreenRecording: "denied", Microphone: "denied"}
	ok, iss := m.AdvanceFromPermissions("darwin", deniedPerms, true, false)
	if ok || iss == nil || iss.Code != IssueScreenPermissionRestartNeeded {
		t.Fatalf("expected restart-needed issue on darwin after guiding to settings, got ok=%v iss=%+v", ok, iss)
	}

	allowed, iss := m.BeginTCCRestart("darwin")
	if !allowed || iss != nil {
		t.Fatalf("expected first TCC restart allowed, got allowed=%v iss=%+v", allowed, iss)
	}
	reqUnix := m.State().TCCRestartRequestedAtUnix
	if st := m.State(); !st.PendingTCCRestart || st.TCCRestartCount != 1 || reqUnix <= 0 {
		t.Fatalf("unexpected state after BeginTCCRestart: %+v", st)
	}

	// Second auto-restart MUST be blocked by MaxAutoTCCRestarts=1 cap (prevents infinite relaunch loop).
	allowed2, iss2 := m.BeginTCCRestart("darwin")
	if allowed2 || iss2 == nil || iss2.Code != IssueScreenPermissionRequired {
		t.Fatalf("expected second auto-restart blocked by cap, got allowed=%v iss=%+v", allowed2, iss2)
	}

	// 2. Security invariant (Pi P1-4): --after-tcc-restart flag MUST NEVER grant permission when CheckM1Permission says denied!
	resumed, resIss := m.ApplyStartupResume("darwin", true, deniedPerms)
	if !resumed || resIss == nil || resIss.Code != IssueScreenPermissionRequired {
		t.Fatalf("expected resumed with ScreenPermissionRequired when still denied, got resumed=%v iss=%+v", resumed, resIss)
	}
	if st := m.State(); st.Step != OnboardingStepPermissions || st.PendingTCCRestart || st.TCCRestartCount != 1 || st.TCCRestartRequestedAtUnix != reqUnix {
		t.Fatalf("expected step=permissions, PendingTCCRestart=false, and restart count/timestamp preserved, got %+v", st)
	}

	// Idempotent second call with flag=false must be a clean no-op once PendingTCCRestart was consumed.
	if r2, i2 := m.ApplyStartupResume("darwin", false, deniedPerms); r2 || i2 != nil {
		t.Fatalf("expected consumed pending restart to be idempotent no-op, got resumed=%v iss=%+v", r2, i2)
	}

	// 3. Non-darwin strictly ignores --after-tcc-restart and never permits BeginTCCRestart.
	winMachine := NewOnboardingMachine(DefaultOnboardingState(), nowFn)
	if okWin, _ := winMachine.BeginTCCRestart("windows"); okWin {
		t.Fatal("BeginTCCRestart must return false on windows")
	}
	if rWin, iWin := winMachine.ApplyStartupResume("windows", true, deniedPerms); rWin || iWin != nil {
		t.Fatalf("windows must ignore --after-tcc-restart, got resumed=%v iss=%+v", rWin, iWin)
	}

	// 4. Granted Screen Recording + Denied Mic advances to LiveTry (Practice) with advisory Mic issue (never blocks!).
	grantedScreenOnly := PermissionSnapshot{ScreenRecording: "granted", Microphone: "denied"}
	ok, adv := m.AdvanceFromPermissions("darwin", grantedScreenOnly, true, false)
	if !ok || adv == nil || adv.Code != IssueMicPermissionDenied {
		t.Fatalf("expected advance with advisory Mic issue, got ok=%v adv=%+v", ok, adv)
	}
	if m.State().Step != OnboardingStepLiveTry {
		t.Fatalf("expected LiveTry step, got %q", m.State().Step)
	}

	// 5. Record all 3 sandboxes -> Finish.
	m.RecordSandboxResult("flyer_annotate", true)
	m.RecordSandboxResult("guide_finder", true)
	m.RecordSandboxResult("mock_form", false)
	m.RecordSandboxResult("mock_form", true)
	finalSt := m.Finish()
	if !finalSt.Completed || finalSt.Step != OnboardingStepComplete || len(finalSt.CompletedSandboxes) != 3 {
		t.Fatalf("unexpected final onboarding state: %+v", finalSt)
	}
	if finalSt.Funnel.SandboxAttempts != 4 || finalSt.Funnel.SandboxPasses != 3 {
		t.Fatalf("unexpected funnel counters: %+v", finalSt.Funnel)
	}
}

func TestOnboardingV2MigrationResumeGoBackAndCapabilities(t *testing.T) {
	now := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	// 1. Lossless v1 -> v2 step mapping and deep copy of fields/slices.
	cases := []struct {
		v1Step    OnboardingStep
		completed bool
		wantStep  OnboardingStep
	}{
		{OnboardingStepWelcome, false, OnboardingStepWelcome},
		{OnboardingStepPermissions, false, OnboardingStepPermissions},
		{v1StepProviderSetup, false, OnboardingStepConnectAI},
		{v1StepPractice, false, OnboardingStepLiveTry},
		{OnboardingStepComplete, false, OnboardingStepComplete},
		{v1StepProviderSetup, true, OnboardingStepComplete},
	}
	for _, tc := range cases {
		v1 := OnboardingState{
			SchemaVersion:             1,
			Step:                      tc.v1Step,
			Completed:                 tc.completed,
			ProviderSkipped:           true,
			PendingTCCRestart:         true,
			TCCRestartCount:           1,
			TCCRestartRequestedAtUnix: now.Add(-2 * time.Minute).Unix(),
			CompletedSandboxes:        []string{"flyer_annotate"},
			Funnel: OnboardingFunnel{
				ShownCount:           3,
				StepTransitions:      4,
				ScreenPromptClicks:   2,
				MicPromptClicks:      1,
				TCCRestartsInitiated: 1,
				ProviderSkippedCount: 1,
				SandboxAttempts:      2,
				SandboxPasses:        1,
				CompletedCount:       1,
			},
		}
		v2 := MigrateOnboardingV1ToV2(v1)
		v1.CompletedSandboxes[0] = "mutated"
		if v2.SchemaVersion != OnboardingSchemaVersion || v2.Step != tc.wantStep {
			t.Fatalf("Migrate(%q, completed=%v) = (v%d, %q), want (v%d, %q)", tc.v1Step, tc.completed, v2.SchemaVersion, v2.Step, OnboardingSchemaVersion, tc.wantStep)
		}
		if !v2.ProviderSkipped || !v2.PendingTCCRestart || v2.TCCRestartCount != 1 || v2.TCCRestartRequestedAtUnix != v1.TCCRestartRequestedAtUnix {
			t.Fatalf("Migrate lost fields: %+v", v2)
		}
		if len(v2.CompletedSandboxes) != 1 || v2.CompletedSandboxes[0] != "flyer_annotate" {
			t.Fatalf("Migrate did not clone CompletedSandboxes: %+v", v2.CompletedSandboxes)
		}
		if v2.Funnel != v1.Funnel {
			t.Fatalf("Migrate altered Funnel: got %+v want %+v", v2.Funnel, v1.Funnel)
		}
	}

	// Negative TCCRestartCount clamps to 0.
	if got := MigrateOnboardingV1ToV2(OnboardingState{SchemaVersion: 1, Step: OnboardingStepWelcome, TCCRestartCount: -3}); got.TCCRestartCount != 0 {
		t.Fatalf("expected negative TCCRestartCount clamped to 0, got %d", got.TCCRestartCount)
	}

	// 2. PendingTCCRestart + ScreenGranted on Permissions advances straight to LiveTry (not ConnectAI)
	// and preserves TCCRestartCount + TCCRestartRequestedAtUnix.
	reqUnix := now.Add(-1 * time.Minute).Unix()
	m := NewOnboardingMachine(OnboardingState{
		SchemaVersion:             1,
		Step:                      OnboardingStepPermissions,
		PendingTCCRestart:         true,
		TCCRestartCount:           1,
		TCCRestartRequestedAtUnix: reqUnix,
	}, nowFn)
	resumed, iss := m.ApplyStartupResume("darwin", true, PermissionSnapshot{ScreenRecording: "granted", Microphone: "denied"})
	if !resumed || iss != nil {
		t.Fatalf("expected clean resume, got resumed=%v iss=%+v", resumed, iss)
	}
	st := m.State()
	if st.Step != OnboardingStepLiveTry || st.PendingTCCRestart || st.TCCRestartCount != 1 || st.TCCRestartRequestedAtUnix != reqUnix {
		t.Fatalf("unexpected resumed v2 state: %+v", st)
	}

	// 3. GoBack traverses v2 onboardingStepOrder backwards cleanly.
	if got := m.GoBack(); got != OnboardingStepPermissions {
		t.Fatalf("GoBack from LiveTry = %q, want %q", got, OnboardingStepPermissions)
	}
	if got := m.GoBack(); got != OnboardingStepConnectAI {
		t.Fatalf("GoBack from Permissions = %q, want %q", got, OnboardingStepConnectAI)
	}
	if got := m.GoBack(); got != OnboardingStepWelcome {
		t.Fatalf("GoBack from ConnectAI = %q, want %q", got, OnboardingStepWelcome)
	}
	if got := m.GoBack(); got != OnboardingStepWelcome {
		t.Fatalf("GoBack from Welcome = %q, want %q", got, OnboardingStepWelcome)
	}

	// 4. AdvanceFromPermissionsForCapability enforces minimal capability scopes.
	newPermMachine := func() *OnboardingMachine {
		return NewOnboardingMachine(OnboardingState{SchemaVersion: OnboardingSchemaVersion, Step: OnboardingStepPermissions}, nowFn)
	}
	micOnly := PermissionSnapshot{ScreenRecording: "denied", Microphone: "granted"}
	screenOnly := PermissionSnapshot{ScreenRecording: "granted", Microphone: "denied"}

	pm := newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(micOnly, CapabilityVoiceCard); !ok || step != OnboardingStepLiveTry {
		t.Fatalf("VoiceCard with mic only = (%q, %v), want (live_try, true)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(screenOnly, CapabilityVoiceCard); ok || step != OnboardingStepPermissions {
		t.Fatalf("VoiceCard without mic = (%q, %v), want (permissions, false)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(screenOnly, CapabilityScreenGuide); !ok || step != OnboardingStepLiveTry {
		t.Fatalf("ScreenGuide with screen only = (%q, %v), want (live_try, true)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(micOnly, CapabilityScreenGuide); ok || step != OnboardingStepPermissions {
		t.Fatalf("ScreenGuide without screen = (%q, %v), want (permissions, false)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(screenOnly, CapabilityOperate); !ok || step != OnboardingStepLiveTry {
		t.Fatalf("Operate with screen only = (%q, %v), want (live_try, true)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(micOnly, CapabilityOperate); ok || step != OnboardingStepPermissions {
		t.Fatalf("Operate without screen = (%q, %v), want (permissions, false)", step, ok)
	}
	pm = newPermMachine()
	if step, ok := pm.AdvanceFromPermissionsForCapability(PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}, OnboardingCapability("unknown")); ok || step != OnboardingStepPermissions {
		t.Fatalf("unknown capability must fail closed, got (%q, %v)", step, ok)
	}

	// 5. Compatibility aliases match v2 step IDs.
	if OnboardingStepProviderSetup != OnboardingStepConnectAI || OnboardingStepPractice != OnboardingStepLiveTry {
		t.Fatal("compatibility aliases must match v2 step constants")
	}

	// 6. PendingTCCRestart with missing timestamp (<= 0) or expired timestamp returns false, nil
	//    after clearing PendingTCCRestart even when afterTCCFlag is true.
	for _, tc := range []struct {
		name    string
		reqUnix int64
	}{
		{"missing_timestamp", 0},
		{"negative_timestamp", -5},
		{"expired_timestamp", now.Add(-(DefaultTCCRestartExpiry + time.Minute)).Unix()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			em := NewOnboardingMachine(OnboardingState{
				SchemaVersion:             OnboardingSchemaVersion,
				Step:                      OnboardingStepPermissions,
				PendingTCCRestart:         true,
				TCCRestartCount:           1,
				TCCRestartRequestedAtUnix: tc.reqUnix,
			}, nowFn)
			res, iss := em.ApplyStartupResume("darwin", true, PermissionSnapshot{ScreenRecording: "granted"})
			if res || iss != nil {
				t.Fatalf("expected (false, nil) for %s, got (%v, %+v)", tc.name, res, iss)
			}
			if em.State().PendingTCCRestart {
				t.Fatalf("expected PendingTCCRestart cleared for %s", tc.name)
			}
		})
	}
}
