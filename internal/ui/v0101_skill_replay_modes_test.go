package ui

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/dsl"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/skills"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func TestV0101_SkillReplayModes_8LocaleAndUserLocalOnly(t *testing.T) {
	mygoui.TakeTurn(t)
	allLangs := AllConcreteLanguages()
	nonHanLangs := []Language{LangEN, LangDE, LangKO, LangES, LangFR}
	newKeys := []string{
		"mode_dry_run",
		"mode_auto_replay",
		"run_mode_selector_label",
		"mode_dry_run_hint",
		"mode_guide_hint",
		"mode_auto_replay_hint",
		"mode_auto_replay_requires_dryrun",
		"mode_catalog_readonly_hint",
		"start_auto_replay_btn",
		"mode_auto_replay_requires_exec",
		"status_auto_replay_started",
	}

	// 1. Dictionary completeness across all 8 locales & zero Han leak in non-Han locales.
	for _, k := range newKeys {
		entry, ok := skillsI18nDict[k]
		if !ok {
			t.Fatalf("missing key %q in skillsI18nDict", k)
		}
		for _, lang := range allLangs {
			val := entry.pick(lang)
			if strings.TrimSpace(val) == "" {
				t.Errorf("skillsI18nDict[%q][%s] is empty", k, lang)
			}
		}
		for _, lang := range nonHanLangs {
			if containsHan(entry.pick(lang)) {
				t.Errorf("skillsI18nDict[%q][%s] leaked Han: %q", k, lang, entry.pick(lang))
			}
		}
	}

	// 2. Programmatic trust gate: SetSelectedRunMode refuses non-user_local skills & unverified auto_replay.
	st := NewSkillsPanelState(mygoui.NewSignal(LangEN), nil)
	if st.SetSelectedRunMode("official-skill", skills.TrustRegistrySigned, true, skills.ExecutionModeAutoReplay) {
		t.Fatal("SetSelectedRunMode must refuse TrustRegistrySigned")
	}
	if st.SetSelectedRunMode("builtin-skill", skills.TrustBuiltinVerified, true, skills.ExecutionModeAutoReplay) {
		t.Fatal("SetSelectedRunMode must refuse TrustBuiltinVerified")
	}
	if st.SetSelectedRunMode("ws-skill", skills.TrustWorkspaceUntrusted, true, skills.ExecutionModeDryRun) {
		t.Fatal("SetSelectedRunMode must refuse TrustWorkspaceUntrusted")
	}
	if got := st.SelectedRunMode("official-skill", skills.TrustRegistrySigned); got != skills.ExecModeGuideOnly {
		t.Fatalf("non-user_local SelectedRunMode=%q, want guide_only", got)
	}
	if st.SetSelectedRunMode("my-local", skills.TrustUserLocal, false, skills.ExecutionModeAutoReplay) {
		t.Fatal("unverified user_local skill must not enable auto_replay")
	}
	if st.StatusText.Get() != skillsLabel(LangEN, "mode_auto_replay_requires_dryrun") {
		t.Fatalf("expected dry-run requirement warning, got %q", st.StatusText.Get())
	}

	var pickedSkill string
	var pickedMode skills.ExecutionMode
	st.OnSelectRunMode = func(name string, mode skills.ExecutionMode) {
		pickedSkill = name
		pickedMode = mode
	}
	if !st.SetSelectedRunMode("my-local-verified", skills.TrustUserLocal, true, skills.ExecutionModeAutoReplay) {
		t.Fatal("verified user_local skill should allow auto_replay selection")
	}
	if pickedSkill != "my-local-verified" || pickedMode != skills.ExecutionModeAutoReplay {
		t.Fatalf("OnSelectRunMode got (%q, %q)", pickedSkill, pickedMode)
	}

	// 3. Rendered UI verification: mode selector appears ONLY on user_local cards, never on signed catalog / built-in cards.
	stOnlySigned := NewSkillsPanelState(mygoui.NewSignal(LangEN), nil)
	stOnlySigned.Items.Set(&SkillListSnapshot{
		Items: []SkillListItem{
			{
				Name:          "signed-catalog-guide",
				Description:   "Signed catalog read-only guide.",
				ExecutionMode: skills.ExecutionModeAutoReplay, // even if mislabeled, UI stays Guide Only!
				RiskCeiling:   skills.RiskL0,
				Trust:         skills.TrustRegistrySigned,
				Verified:      true,
				StepCount:     3,
			},
			{
				Name:          "builtin-guide",
				Description:   "Builtin read-only guide.",
				ExecutionMode: skills.ExecModeGuideOnly,
				RiskCeiling:   skills.RiskL0,
				Trust:         skills.TrustBuiltinVerified,
				Verified:      true,
				StepCount:     2,
			},
		},
	})
	ttSigned := mygoui.NewTester(func() { RenderSkillsPanel(stOnlySigned) }, 920, 720)
	ttSigned.Frame()
	signedJoined := strings.Join(ttSigned.Texts(), "\n")
	ttSigned.Close()
	if strings.Contains(signedJoined, skillsLabel(LangEN, "run_mode_selector_label")) ||
		strings.Contains(signedJoined, skillsLabel(LangEN, "mode_auto_replay")) {
		t.Fatalf("signed/builtin skills must NEVER render run mode selector or Auto Replay badge:\n%s", signedJoined)
	}
	if !strings.Contains(signedJoined, skillsLabel(LangEN, "mode_guide_only")) {
		t.Fatalf("signed/builtin skills must render Guide Only badge:\n%s", signedJoined)
	}

	// Discover view with spoofed ExecutionModeAutoReplay must stay read-only Guide Only.
	stOnlySigned.ActiveView.Set(SkillViewDiscover)
	stOnlySigned.CatalogItems.Set(&RemoteCatalogSnapshot{
		ReleaseSeq: 9,
		Items: []RemoteSkillItem{
			{
				Entry: skills.RegistrySkillEntry{
					Name:          "remote-catalog-item",
					Version:       "1.0.0",
					Description:   "Remote guide.",
					Author:        "divemakeup-official",
					OS:            []string{"darwin"},
					Apps:          []string{"Figma"},
					ExecutionMode: skills.ExecutionModeAutoReplay,
					RiskCeiling:   skills.RiskL0,
				},
			},
		},
	})
	ttDisc := mygoui.NewTester(func() { RenderSkillsPanel(stOnlySigned) }, 920, 720)
	ttDisc.Frame()
	discJoined := strings.Join(ttDisc.Texts(), "\n")
	ttDisc.Close()
	if strings.Contains(discJoined, skillsLabel(LangEN, "mode_auto_replay")) {
		t.Fatalf("Discover catalog card must NEVER render Auto Replay:\n%s", discJoined)
	}
	if !strings.Contains(discJoined, skillsLabel(LangEN, "mode_catalog_readonly_hint")) {
		t.Fatalf("Discover catalog card missing read-only hint:\n%s", discJoined)
	}

	// 4. Live-render user_local skill across all 8 languages and verify dynamic click + zero leakage.
	englishSentenceRe := regexp.MustCompile(`[A-Za-z]{2,}(\s+[A-Za-z]{2,}){3,}`)
	for _, lang := range allLangs {
		stUser := NewSkillsPanelState(mygoui.NewSignal(lang), nil)
		stUser.Items.Set(&SkillListSnapshot{
			Items: []SkillListItem{
				{
					Name:          "my-recorded-workflow",
					Description:   "Workflow",
					ExecutionMode: skills.ExecModeGuideOnly,
					RiskCeiling:   skills.RiskL0,
					Trust:         skills.TrustUserLocal,
					Verified:      true,
					StepCount:     2,
				},
			},
		})
		stUser.SetActiveSessionStatus(&SkillRunStatus{
			SkillName:     "my-recorded-workflow",
			Trust:         skills.TrustUserLocal,
			Verified:      true,
			StepIndex:     0,
			TotalSteps:    2,
			EffectiveMode: skills.ExecutionModeDryRun,
		})
		ttUser := mygoui.NewTester(func() { RenderSkillsPanel(stUser) }, 920, 760)
		ttUser.Frame()
		texts := ttUser.Texts()
		joined := strings.Join(texts, "\n")

		for _, k := range []string{"run_mode_selector_label", "mode_dry_run", "mode_guide_only", "mode_auto_replay", "mode_guide_hint"} {
			if !strings.Contains(joined, skillsLabel(lang, k)) {
				t.Errorf("lang=%s missing user_local mode text %q (%q)", lang, k, skillsLabel(lang, k))
			}
		}
		if lang == LangZH {
			for _, txt := range texts {
				if m := englishSentenceRe.FindString(txt); m != "" {
					t.Errorf("lang=zh leaked English sentence %q inside %q", m, txt)
				}
			}
		}
		for _, nh := range nonHanLangs {
			if lang == nh {
				for _, txt := range texts {
					if containsHan(txt) {
						t.Errorf("lang=%s leaked Han text %q", lang, txt)
					}
				}
			}
		}

		// Click Auto Replay chip on verified user_local card and verify reactive hint & Start button label update!
		if !strings.Contains(strings.Join(ttUser.Texts(), "\n"), skillsLabel(lang, "start_guide_btn")) {
			ttUser.Close()
			t.Fatalf("lang=%s expected default Start button %q", lang, skillsLabel(lang, "start_guide_btn"))
		}
		if err := ttUser.Click(skillsLabel(lang, "mode_dry_run")); err != nil {
			ttUser.Close()
			t.Fatalf("lang=%s click Dry-run failed: %v", lang, err)
		}
		ttUser.Frame()
		if !strings.Contains(strings.Join(ttUser.Texts(), "\n"), skillsLabel(lang, "draft_dryrun_btn")) {
			ttUser.Close()
			t.Fatalf("lang=%s expected Start button updated to %q in Dry-run mode", lang, skillsLabel(lang, "draft_dryrun_btn"))
		}
		if err := ttUser.Click(skillsLabel(lang, "mode_auto_replay")); err != nil {
			ttUser.Close()
			t.Fatalf("lang=%s click Auto Replay failed: %v", lang, err)
		}
		ttUser.Frame()
		if got := stUser.SelectedRunMode("my-recorded-workflow", skills.TrustUserLocal); got != skills.ExecutionModeAutoReplay {
			ttUser.Close()
			t.Fatalf("lang=%s expected auto_replay after click, got %q", lang, got)
		}
		afterAutoJoined := strings.Join(ttUser.Texts(), "\n")
		if !strings.Contains(afterAutoJoined, skillsLabel(lang, "mode_auto_replay_hint")) {
			ttUser.Close()
			t.Fatalf("lang=%s missing reactive mode_auto_replay_hint after click", lang)
		}
		if !strings.Contains(afterAutoJoined, skillsLabel(lang, "start_auto_replay_btn")) {
			ttUser.Close()
			t.Fatalf("lang=%s expected Start button updated to %q in Auto Replay mode", lang, skillsLabel(lang, "start_auto_replay_btn"))
		}
		ttUser.Close()
	}
}

func TestV0101_BuildVerifiedLocalSkillReplayPrompt_ScrubsSecretsAndIncludesHints(t *testing.T) {
	if got := buildVerifiedLocalSkillReplayPrompt(nil); got != "" {
		t.Fatalf("expected empty prompt for nil doc, got %q", got)
	}
	secretVal := "s3cr3t-default-value-XYZ"
	inlineKey := "sk-proj-SUPERSECRET1234567890"
	doc := &skills.SkillDocument{
		Name:         "export-design-sheet",
		BodyMarkdown: "# Raw Script\nrm -rf /should-never-appear\n",
		Trust:        skills.TrustUserLocal,
		Desktop: skills.DiveDesktopSpec{
			Apps: []skills.AppMatchRule{
				{DisplayName: "DesignApp", BundleIDs: []string{"com.example.DesignApp"}},
			},
			Parameters: []skills.SkillParameter{
				{Name: "api_token", Secret: true, Default: secretVal},
			},
			Steps: []skills.SkillStep{
				{
					ID:          "open-export",
					Title:       "Open Export Panel",
					Instruction: "Click Export using {{api_token}} and not " + secretVal + " or " + inlineKey,
					AnchorStrategy: skills.AnchorStrategy{
						AX:  &skills.AXAnchor{Role: "button", NameContains: []string{"Export"}},
						OCR: &skills.OCRAnchor{TextContains: []string{"Export Sheet"}},
					},
					ActionHint: &skills.ActionHint{
						Kind:   domain.ActionHotkey,
						Keys:   []string{"Cmd", "E"},
						DeltaY: -120,
					},
				},
				{
					ID:          "confirm-save",
					Title:       "Confirm Save",
					Instruction: "Press Enter to save file.",
				},
			},
		},
	}

	got := buildVerifiedLocalSkillReplayPrompt(doc)
	for _, mustContain := range []string{
		"export-design-sheet",
		"DesignApp (com.example.DesignApp)",
		"Step 1: Open Export Panel",
		"role=button",
		"name=Export",
		"OCR target: Export Sheet",
		"kind=hotkey",
		"keys=Cmd+E",
		"deltaY=-120",
		"Step 2: Confirm Save",
	} {
		if !strings.Contains(got, mustContain) {
			t.Errorf("replay prompt missing %q:\n%s", mustContain, got)
		}
	}
	for _, mustOmit := range []string{
		secretVal,
		inlineKey,
		"{{api_token}}",
		"rm -rf /should-never-appear",
		"# Raw Script",
	} {
		if strings.Contains(got, mustOmit) {
			t.Errorf("replay prompt leaked %q:\n%s", mustOmit, got)
		}
	}
}

func writeTestUserLocalSkill(t *testing.T, userDir, name string) {
	t.Helper()
	dir := filepath.Join(userDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}
	md := `---
name: ` + name + `
description: "Local workflow for replay mode tests."
license: Apache-2.0
dive_desktop:
  schema_version: 1
  execution_mode: auto_replay
  os: [darwin, windows, linux]
  apps:
    - display_name: "Sample App"
      bundle_ids: ["com.example.Sample"]
  required_capabilities: [screen_read, ax_read, controlled_input]
  risk_ceiling: L2
  sensitive_policy: default_hard_floor
  steps:
    - id: click-save
      title: "Click Save"
      instruction: "Click the Save button."
      precondition:
        active_app_match: true
        window_not_sensitive: true
      anchor_strategy:
        ax:
          role: "button"
          name_contains: ["Save"]
      visual_cue:
        kind: spotlight
        color: cyan
        label: "Save"
      postcondition_verify:
        mode: any_of
        checks:
          - kind: manual_confirm
      action_hint:
        kind: click
        summary: "Click Save"
---

# ` + name + `
raw-body-must-not-be-sent
`
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o600); err != nil {
		t.Fatalf("WriteFile(SKILL.md): %v", err)
	}
}

func TestV0101_OnStartSkill_AllThreeModesAndGates(t *testing.T) {
	mygoui.TakeTurn(t)

	cfgDir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Planner.Enabled = true
	cfg.Planner.BaseURL = "http://127.0.0.1:11434/v1"
	cfg.Planner.Model = "qwen2.5-vl"
	cfg.Share.DefaultShareMode = domain.SharePinnedDisplay
	cfg.Share.AuthorizedDisplayIDs = []string{"disp-main"}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("cfgStore.Save: %v", err)
	}

	userDir := t.TempDir()
	writeTestUserLocalSkill(t, userDir, "local-unverified")
	writeTestUserLocalSkill(t, userDir, "local-verified")
	reg, err := skills.NewRegistry(skills.RegistryOptions{
		UserDir:        userDir,
		IncludeBuiltin: true,
	})
	if err != nil {
		t.Fatalf("skills.NewRegistry: %v", err)
	}
	if err := reg.MarkVerified("local-verified", AppVersion, time.Now()); err != nil {
		t.Fatalf("MarkVerified(local-verified): %v", err)
	}

	disp := NewUIDispatcher()
	langSig := mygoui.NewSignal(LangEN)
	st := NewSettingsState(langSig, cfg, false, nil)
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore: cfgStore,
		Secrets:     newFakeSecretStore(),
	})
	stub := &stubExecTaskClient{
		statusQueue: []uiclient.ExecTaskStatus{
			{TaskID: "t-replay-1", JobID: "job-replay-1", State: "completed", StepCount: 1, MaxSteps: 12},
		},
	}
	app := &DesktopApp{
		Core:                   core,
		Dispatcher:             disp,
		LiveBar:                NewCompactLiveBarStateWithLang(langSig, 1),
		QuickInput:             NewQuickInputStateWithLang(langSig),
		Settings:               st,
		Logger:                 slog.New(&capturingLogHandler{}),
		Epochs:                 domain.NewEpochController(),
		execTaskClientOverride: stub,
		done:                   make(chan struct{}),
		closeDone:              make(chan struct{}),
	}
	close(app.closeDone)
	app.lastLang.Store(LangEN)
	defer app.Close()

	app.wireSkillsPanel(true)
	// Rebuild bridge pointing to the temp registry so StartDryRun / StartSkill locate temp skills.
	bridge := tutor.NewSkillTutorBridge(reg, dsl.NewWhiteboardCanvas(), nil)
	bridge.SetAppVersion(AppVersion)
	app.skillsMu.Lock()
	app.skillsReg = reg
	app.skillsBridge = bridge
	app.skillsMu.Unlock()
	st.Skills.RefreshFromRegistry(reg, "", domain.WindowIdentity{})

	waitSettings := func(cond func() bool) bool {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			flushUIDispatcher(disp, WindowRoleSettings)
			if cond() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		flushUIDispatcher(disp, WindowRoleSettings)
		return cond()
	}

	// 1. Dry-run mode starts a dry-run session.
	if !st.Skills.SetSelectedRunMode("local-unverified", skills.TrustUserLocal, false, skills.ExecutionModeDryRun) {
		t.Fatal("failed to select Dry-run mode")
	}
	st.Skills.OnStartSkill("local-unverified")
	if !waitSettings(func() bool {
		cur := st.Skills.ActiveSession.Get()
		return cur != nil && cur.SkillName == "local-unverified" && cur.DryRun &&
			st.Skills.StatusText.Get() == skillsLabel(LangEN, "status_dryrun_started")
	}) {
		t.Fatalf("Dry-run mode did not start dry-run session: active=%+v status=%q", st.Skills.ActiveSession.Get(), st.Skills.StatusText.Get())
	}
	st.Skills.OnStopSkill()
	flushUIDispatcher(disp, WindowRoleSettings)

	// 2. Guide Only mode starts a guide_only session.
	if !st.Skills.SetSelectedRunMode("local-unverified", skills.TrustUserLocal, false, skills.ExecModeGuideOnly) {
		t.Fatal("failed to select Guide Only mode")
	}
	st.Skills.OnStartSkill("local-unverified")
	if !waitSettings(func() bool {
		cur := st.Skills.ActiveSession.Get()
		return cur != nil && cur.SkillName == "local-unverified" && !cur.DryRun && cur.EffectiveMode == skills.ExecModeGuideOnly
	}) {
		t.Fatalf("Guide Only mode did not start guide_only session: active=%+v status=%q", st.Skills.ActiveSession.Get(), st.Skills.StatusText.Get())
	}
	st.Skills.OnStopSkill()
	flushUIDispatcher(disp, WindowRoleSettings)

	// 3. Auto Replay refuses unverified user_local skill even if RunModes map is forged directly.
	forged := map[string]skills.ExecutionMode{"local-unverified": skills.ExecutionModeAutoReplay}
	st.Skills.RunModes.Set(&forged)
	st.Skills.StatusText.Set("")
	st.Skills.OnStartSkill("local-unverified")
	flushUIDispatcher(disp, WindowRoleSettings)
	if st.Skills.StatusText.Get() != skillsLabel(LangEN, "mode_auto_replay_requires_dryrun") {
		t.Fatalf("expected unverified auto_replay warning, got %q", st.Skills.StatusText.Get())
	}
	stub.mu.Lock()
	if len(stub.runPrompts) != 0 {
		stub.mu.Unlock()
		t.Fatalf("unverified auto_replay must never invoke RunExecTask")
	}
	stub.mu.Unlock()

	// 4. Auto Replay refuses verified user_local skill when Controlled Execution is off.
	if !st.Skills.SetSelectedRunMode("local-verified", skills.TrustUserLocal, true, skills.ExecutionModeAutoReplay) {
		t.Fatal("failed to select Auto Replay on verified local skill")
	}
	app.execModeActive.Store(false)
	st.Skills.StatusText.Set("")
	st.Skills.OnStartSkill("local-verified")
	flushUIDispatcher(disp, WindowRoleSettings)
	if st.Skills.StatusText.Get() != skillsLabel(LangEN, "mode_auto_replay_requires_exec") {
		t.Fatalf("expected exec-required warning, got %q", st.Skills.StatusText.Get())
	}
	stub.mu.Lock()
	if len(stub.runPrompts) != 0 {
		stub.mu.Unlock()
		t.Fatalf("auto_replay with exec off must never invoke RunExecTask")
	}
	stub.mu.Unlock()

	// 5. Auto Replay submits scrubbed replay prompt via SubmitActivePrompt -> RunExecTask when verified + exec active.
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled in MAS build")
	}
	app.execModeActive.Store(true)
	st.Skills.StatusText.Set("")
	st.Skills.OnStartSkill("local-verified")
	if !waitSettings(func() bool {
		return st.Skills.StatusText.Get() == skillsLabel(LangEN, "status_auto_replay_started")
	}) {
		t.Fatalf("expected status_auto_replay_started, got tone=%v text=%q", st.Skills.StatusTone.Get(), st.Skills.StatusText.Get())
	}
	stub.mu.Lock()
	prompts := append([]string(nil), stub.runPrompts...)
	stub.mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("expected exactly 1 RunExecTask call, got %d (%v)", len(prompts), prompts)
	}
	if !strings.Contains(prompts[0], "local-verified") || !strings.Contains(prompts[0], "Step 1: Click Save") || strings.Contains(prompts[0], "raw-body-must-not-be-sent") {
		t.Fatalf("unexpected replay prompt dispatched: %q", prompts[0])
	}
}

func TestV0101_PreHoverVisual_LocalizationTTLAndNoLastExecOverwrite(t *testing.T) {
	// 1. All 8 locales return localized aiming badge with zero English "Aiming" leak outside LangEN and zero Han leak in non-Han locales.
	nonHanLangs := []Language{LangEN, LangDE, LangKO, LangES, LangFR}
	for _, lang := range AllConcreteLanguages() {
		got := localizeActionVisualBadge(lang, &uiclient.ActionVisualFeedback{
			Phase:      "pre_hover",
			ActionKind: "click",
			BadgeText:  "Aiming",
		})
		if strings.TrimSpace(got) == "" {
			t.Errorf("lang=%s returned empty pre_hover badge", lang)
		}
		if lang == LangEN && got != "Aiming" {
			t.Errorf("lang=en pre_hover badge=%q, want Aiming", got)
		}
		if lang != LangEN && got == "Aiming" {
			t.Errorf("lang=%s leaked English pre_hover badge %q", lang, got)
		}
		for _, nh := range nonHanLangs {
			if lang == nh && containsHan(got) {
				t.Errorf("lang=%s leaked Han in pre_hover badge %q", lang, got)
			}
		}
	}

	// 2. Bounded TTL so unfollowed pre_hover self-clears.
	if ttl := executionVisualTerminalTTL("pre_hover"); ttl <= 0 {
		t.Fatalf("expected positive executionVisualTerminalTTL(pre_hover), got %v", ttl)
	}

	// 3. OverlayManager.ApplyExecutionVisual accepts pre_hover without overwriting lastExecPos.
	om := NewOverlayManager(1, false)
	defer om.Close()
	store, err := om.BindDisplay("d1", domain.Size{Width: 1280, Height: 720}, domain.Point{}, 1)
	if err != nil {
		t.Fatalf("BindDisplay: %v", err)
	}

	om.ApplyExecutionVisual(1, "d1", &ActionFeedbackVisual{
		Phase:      "executing",
		ActionKind: "click",
		Target:     domain.Point{X: 100, Y: 100},
		Lang:       LangEN,
	})
	tok := om.ApplyExecutionVisual(2, "d1", &ActionFeedbackVisual{
		Phase:      "pre_hover",
		ActionKind: "click",
		Target:     domain.Point{X: 400, Y: 400},
		Lang:       LangZH,
	})
	if tok == 0 {
		t.Fatal("expected non-zero token for pre_hover ApplyExecutionVisual")
	}
	fb := store.VisualOptions().ActionFeedback
	if fb == nil || fb.Phase != "pre_hover" {
		t.Fatalf("expected ActionFeedback with Phase=pre_hover, got %+v", fb)
	}
	om.mu.Lock()
	gotLastPos := om.lastExecPos
	hasLast := om.hasLastExecPos
	om.mu.Unlock()
	if !hasLast || gotLastPos.X != 100 || gotLastPos.Y != 100 {
		t.Fatalf("pre_hover must NOT overwrite lastExecPos; got has=%v pos=%+v, want (100,100)", hasLast, gotLastPos)
	}
}
