package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"

	mygoadapter "github.com/web-casa/divemakeup/internal/adapters/mygo"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/skills"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func isSafeHotkeyBadge(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	runeCount := 0
	for _, r := range trimmed {
		runeCount++
		if runeCount > 24 {
			return false
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || domain.IsInvisibleTextRune(r) {
			return false
		}
	}
	parts := strings.Split(trimmed, "+")
	if len(parts) == 0 || len(parts) > 6 {
		return false
	}
	totalTokens := 0
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return false
		}
		rest := tok
		peeledMods := 0
		for rest != "" {
			r := []rune(rest)[0]
			if !strings.ContainsRune("⌘⌃⌥⇧", r) {
				break
			}
			peeledMods++
			rest = strings.TrimSpace(rest[len(string(r)):])
		}
		totalTokens += peeledMods
		if rest == "" {
			if peeledMods == 0 {
				return false
			}
		} else {
			totalTokens++
			if !domain.IsKnownActionKeyToken(rest) {
				return false
			}
		}
		if totalTokens > 6 {
			return false
		}
	}
	return totalTokens > 0
}

func formatExecElapsedMMSS(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

func formatTrayExecLabel(lang Language, st uiclient.ExecTaskStatus, elapsed time.Duration) string {
	v := v078For(lang)
	switch strings.ToLower(strings.TrimSpace(st.State)) {
	case "running":
		if st.StepCount > 0 {
			if st.MaxSteps > 0 {
				if st.StepCount > st.MaxSteps {
					return fmt.Sprintf("▶ %s %s (%s)", formatExecElapsedMMSS(elapsed), v.TrayExecActing, fmt.Sprintf(v090Label(lang, "island_step_fmt"), st.StepCount))
				}
				return fmt.Sprintf("▶ %s %s (%d/%d)", formatExecElapsedMMSS(elapsed), v.TrayExecActing, st.StepCount, st.MaxSteps)
			}
			return fmt.Sprintf("▶ %s %s (%d)", formatExecElapsedMMSS(elapsed), v.TrayExecActing, st.StepCount)
		}
		return fmt.Sprintf("▶ %s %s", formatExecElapsedMMSS(elapsed), v.TrayExecPlanning)
	case "awaiting_approval":
		return fmt.Sprintf("▶ %s %s", formatExecElapsedMMSS(elapsed), v.TrayExecAwaiting)
	case "paused":
		if strings.TrimSpace(st.ClarifyQuestion) != "" {
			return v.TrayExecClarifyShort
		}
		return ""
	case "completed":
		return fmt.Sprintf(v.TrayExecDoneFmt, math.Max(0.1, elapsed.Seconds()))
	default:
		return ""
	}
}

func (a *DesktopApp) currentExecTaskElapsed() time.Duration {
	if a == nil {
		return 0
	}
	a.execTaskStatusMu.Lock()
	started := a.execTaskStartedAt
	a.execTaskStatusMu.Unlock()
	if started.IsZero() {
		return 0
	}
	return time.Since(started)
}

func (a *DesktopApp) beginExecTrayTimer() {
	if a == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.execTaskStatusMu.Lock()
	prevCancel := a.execTaskTickCancel
	prevTimer := a.execTaskDoneTimer
	a.execTaskDoneTimer = nil
	a.execTaskDoneClearSeq++
	a.execTaskRunning = true
	a.execTaskStartedAt = time.Now()
	a.execTaskLastStatus = uiclient.ExecTaskStatus{State: "running"}
	a.execTaskTrayLabel = formatTrayExecLabel(a.currentLangSnapshot(), a.execTaskLastStatus, 0)
	a.execTaskTickCancel = cancel
	a.execTaskStatusMu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	if prevTimer != nil {
		prevTimer.Stop()
	}
	a.triggerTrayRefresh()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.execTaskStatusMu.Lock()
				if !a.execTaskRunning {
					a.execTaskStatusMu.Unlock()
					return
				}
				elapsed := time.Since(a.execTaskStartedAt)
				st := a.execTaskLastStatus
				a.execTaskTrayLabel = formatTrayExecLabel(a.currentLangSnapshot(), st, elapsed)
				a.execTaskStatusMu.Unlock()
				a.triggerTrayRefresh()
			}
		}
	}()
}

func (a *DesktopApp) updateExecTrayStatus(st uiclient.ExecTaskStatus) {
	if a == nil {
		return
	}
	a.execTaskStatusMu.Lock()
	if !a.execTaskRunning {
		a.execTaskStatusMu.Unlock()
		return
	}
	a.execTaskLastStatus = st
	elapsed := time.Since(a.execTaskStartedAt)
	a.execTaskTrayLabel = formatTrayExecLabel(a.currentLangSnapshot(), st, elapsed)
	a.execTaskStatusMu.Unlock()
	a.triggerTrayRefresh()
}

func (a *DesktopApp) endExecTrayTimer(finalLabel string, holdClear bool) {
	if a == nil {
		return
	}
	a.execTaskStatusMu.Lock()
	prevCancel := a.execTaskTickCancel
	a.execTaskTickCancel = nil
	prevTimer := a.execTaskDoneTimer
	a.execTaskDoneTimer = nil
	a.execTaskDoneClearSeq++
	mySeq := a.execTaskDoneClearSeq
	a.execTaskRunning = false
	a.execTaskTrayLabel = strings.TrimSpace(finalLabel)
	if holdClear && a.execTaskTrayLabel != "" {
		a.execTaskDoneTimer = time.AfterFunc(execTrayDoneHoldDuration, func() {
			a.execTaskStatusMu.Lock()
			if a.execTaskDoneClearSeq == mySeq && !a.execTaskRunning {
				a.execTaskTrayLabel = ""
				a.execTaskDoneTimer = nil
			}
			a.execTaskStatusMu.Unlock()
			a.triggerTrayRefresh()
		})
	}
	a.execTaskStatusMu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	if prevTimer != nil {
		prevTimer.Stop()
	}
	a.triggerTrayRefresh()
}

func (a *DesktopApp) stopExecTrayTimer(finalLabel string) {
	a.endExecTrayTimer(finalLabel, false)
}

func (a *DesktopApp) triggerTrayRefresh() {
	if a == nil {
		return
	}
	if fn, ok := a.onRefreshTrayFunc.Load().(func()); ok && fn != nil {
		fn()
	}
}

func (a *DesktopApp) triggerQuickSettingsSync() {
	if a == nil {
		return
	}
	if fn, ok := a.onSyncQuickSettingsFunc.Load().(func()); ok && fn != nil {
		fn()
	}
}

func formatShortcutDisplayLabelForOS(acc, goos string) string {
	s := strings.TrimSpace(acc)
	if s == "" {
		s = config.DefaultTogglePTTHotkey
	}
	if goos == "darwin" {
		s = strings.ReplaceAll(s, "CmdOrCtrl+", "⌘ ")
		s = strings.ReplaceAll(s, "CommandOrControl+", "⌘ ")
		s = strings.ReplaceAll(s, "Alt+", "⌥ ")
		s = strings.ReplaceAll(s, "Option+", "⌥ ")
		s = strings.ReplaceAll(s, "Shift+", "⇧ ")
		s = strings.ReplaceAll(s, "Ctrl+", "⌃ ")
		return s
	}
	s = strings.ReplaceAll(s, "CmdOrCtrl+", "Ctrl ")
	s = strings.ReplaceAll(s, "CommandOrControl+", "Ctrl ")
	return strings.ReplaceAll(s, "+", " ")
}

func formatShortcutDisplayLabel(acc string) string {
	return formatShortcutDisplayLabelForOS(acc, runtime.GOOS)
}

func (a *DesktopApp) handleTogglePTTHotkey(showLiveBar func(), openPrompt func()) {
	if a == nil || a.Core == nil {
		return
	}
	a.cancelIslandDoneTimer()
	if a.onboardingVisible.Load() && a.Dispatcher != nil {
		a.Dispatcher.Post(WindowRoleOnboarding, func() {
			if a.Onboarding != nil && a.Onboarding.ShortcutVerified != nil {
				a.Onboarding.ShortcutVerified.Set(true)
			}
		})
	}
	// In text-only mode (MicEnabled == false), or with no AI to listen, route the summon hotkey
	// directly to the focusable prompt sheet.
	if !a.Core.Config().Audio.MicEnabled || a.aiNotConnected() {
		if showLiveBar != nil {
			showLiveBar()
		}
		if openPrompt != nil {
			openPrompt()
		}
		return
	}
	// Codex P1-3 + Opensky Unified One-Bar Summon:
	// Track pending async mic open under pttStateMu so a second hotkey press commits active
	// QuickInput/GlobalToggle voice immediately or cancels a pending open cleanly.
	a.pttStateMu.Lock()
	if a.quickInputOpening {
		a.quickInputPTTSeq++
		a.quickInputOpening = false
		qiCancel := a.quickInputAutoCancel
		a.quickInputAutoCancel = nil
		a.pttStateMu.Unlock()
		a.silenceVAD.Reset()
		a.setVoiceConnecting(PTTSourceQuickInput, false)
		if qiCancel != nil {
			qiCancel()
		}
		return
	}
	if a.toggleOpening {
		a.togglePTTSeq++
		a.toggleOpening = false
		autoCancel := a.toggleAutoCancel
		a.toggleAutoCancel = nil
		a.pttStateMu.Unlock()
		a.silenceVAD.Reset()
		a.setVoiceConnecting(PTTSourceGlobalToggle, false)
		if autoCancel != nil {
			autoCancel()
		}
		return
	}
	if qiTok := a.quickInputToken; qiTok != 0 && a.islandHandoff.IsActive() {
		a.quickInputToken = 0
		a.pttStateMu.Unlock()
		a.silenceVAD.Reset()
		preCancel := a.beginVADCommitFence()
		a.capturePTTPointer()
		a.markExplicitPTTCommit()
		a.setVoiceTranscribing(true)
		go func(t uint64, pc context.CancelFunc) {
			if pc != nil {
				defer pc()
			}
			_, submitted, err := a.Core.CommitPTT(context.Background(), PTTSourceQuickInput, t)
			if !submitted || err != nil {
				a.clearExplicitPTTCommit()
				a.setVoiceTranscribing(false)
			}
		}(qiTok, preCancel)
		return
	}
	if tok := a.toggleToken; tok != 0 {
		a.toggleToken = 0
		a.pttStateMu.Unlock()
		a.silenceVAD.Reset()
		preCancel := a.beginVADCommitFence()
		a.capturePTTPointer()
		a.markExplicitPTTCommit()
		a.setVoiceTranscribing(true)
		go func(t uint64, pc context.CancelFunc) {
			if pc != nil {
				defer pc()
			}
			_, submitted, err := a.Core.CommitPTT(context.Background(), PTTSourceGlobalToggle, t)
			if !submitted || err != nil {
				a.clearExplicitPTTCommit()
				a.setVoiceTranscribing(false)
			}
		}(tok, preCancel)
		return
	}
	busy := a.islandBusy.Load() || a.isExecTaskActiveOrSubmitting()
	if busy {
		a.pttStateMu.Unlock()
		if openPrompt != nil {
			openPrompt()
		} else if showLiveBar != nil {
			showLiveBar()
		}
		return
	}
	// Unified summon: open QuickInput focused & ready to type, and simultaneously start listening.
	if openPrompt != nil {
		a.pttStateMu.Unlock()
		openPrompt()
		a.pttStateMu.Lock()
	} else if showLiveBar != nil {
		a.pttStateMu.Unlock()
		showLiveBar()
		a.pttStateMu.Lock()
	}
	autoCtx, autoCancel := context.WithCancel(context.Background())
	prevAutoCancel := a.toggleAutoCancel
	a.togglePTTSeq++
	mySeq := a.togglePTTSeq
	a.toggleOpening = true
	a.toggleAutoCancel = autoCancel
	a.pttStateMu.Unlock()
	if prevAutoCancel != nil {
		prevAutoCancel()
	}
	a.setVoiceTranscribing(false)
	a.setVoiceConnecting(PTTSourceGlobalToggle, true)

	go func(seq uint64, ctx context.Context, cancel context.CancelFunc) {
		defer cancel()
		clearAutoCancel := func() {
			if a.togglePTTSeq == seq {
				a.toggleOpening = false
				a.toggleAutoCancel = nil
			}
		}
		if !a.Core.HasActiveSession() && a.Core.Config().Provider.Active != config.ProviderMock {
			if err := a.enqueueSessionActionErr(ctx, func(runCtx context.Context) error {
				if a.Core.HasActiveSession() {
					return nil
				}
				if err := a.Core.PrecheckPTT(); err != nil {
					return err
				}
				return a.Core.StartLiveSession(runCtx)
			}); err != nil {
				if errors.Is(err, tutor.ErrAudioInputNotSupported) {
					a.handleTextOnlyVoiceFallback()
				} else if !errors.Is(err, context.Canceled) && a.Logger != nil {
					a.Logger.Warn("auto-start live session from global toggle PTT failed", "err", err)
				}
				a.pttStateMu.Lock()
				clearAutoCancel()
				a.pttStateMu.Unlock()
				a.setVoiceConnecting(PTTSourceGlobalToggle, false)
				return
			}
			a.triggerTrayRefresh()
			a.pttStateMu.Lock()
			canceled := a.togglePTTSeq != seq || !a.toggleOpening || ctx.Err() != nil
			if canceled {
				clearAutoCancel()
			}
			a.pttStateMu.Unlock()
			if canceled {
				a.setVoiceConnecting(PTTSourceGlobalToggle, false)
				return
			}
			lease := a.Core.PTTLeaseSnapshot()
			if a.Core.Config().Audio.HandsFreeEnabled || (lease.Active && lease.Source == PTTSourceHandsFree) {
				a.pttStateMu.Lock()
				clearAutoCancel()
				a.pttStateMu.Unlock()
				a.setVoiceConnecting(PTTSourceGlobalToggle, false)
				return
			}
		}

		tok, err := a.Core.BeginPTT(PTTSourceGlobalToggle)
		a.pttStateMu.Lock()
		if err != nil {
			clearAutoCancel()
			a.pttStateMu.Unlock()
			a.setVoiceConnecting(PTTSourceGlobalToggle, false)
			if errors.Is(err, tutor.ErrAudioInputNotSupported) {
				a.handleTextOnlyVoiceFallback()
			}
			return
		}
		if a.togglePTTSeq != seq || !a.toggleOpening || ctx.Err() != nil {
			clearAutoCancel()
			a.pttStateMu.Unlock()
			a.setVoiceConnecting(PTTSourceGlobalToggle, false)
			a.Core.AbortPTT(PTTSourceGlobalToggle, tok, false)
			return
		}
		a.toggleOpening = false
		a.toggleAutoCancel = nil
		a.toggleToken = tok
		a.pttStateMu.Unlock()
		a.capturePTTPointer()
		a.setVoiceConnecting(PTTSourceGlobalToggle, false)
	}(mySeq, autoCtx, autoCancel)
}

func deriveTrayState(lang Language, cfg config.Config, hasActiveKey bool, perms control.PermissionSnapshot, busy bool, shortcutLabel string, liveBarVisible *bool) TrayState {
	aiConfigured := isProviderReadyForConfig(cfg, hasActiveKey)
	summary := ""
	if aiConfigured {
		summary = summarizeActiveProvider(cfg)
	}
	needsPerms := strings.EqualFold(perms.ScreenRecording, "denied") ||
		strings.EqualFold(perms.ScreenRecording, "not_determined") ||
		(!perms.ScreenGranted() && !strings.EqualFold(perms.ScreenRecording, "not_required") && !strings.EqualFold(perms.ScreenRecording, "unknown"))
	return TrayState{
		Lang:                  lang,
		AIConfigured:          aiConfigured,
		AISummary:             summary,
		NeedsPermissionAction: needsPerms,
		Busy:                  busy,
		LiveBarVisible:        liveBarVisible,
		ShortcutLabel:         shortcutLabel,
	}
}

func buildQuickSettingsAIModelCards(lang Language, cfg config.Config, hasKeyFn func(config.SecretKey) bool) []QuickSettingsAIModelCard {
	cards := defaultQuickSettingsAIModelCards(lang)
	hasKey := func(sk config.SecretKey) bool {
		return hasKeyFn != nil && hasKeyFn(sk)
	}
	for i := range cards {
		switch cards[i].ID {
		case "deepseek_flash":
			cards[i].Configured = hasKey(config.SecretKeyDeepSeekAPIKey)
			// Match the official DeepSeek Flash endpoint; if planner/grounding are enabled, keep them on the same host.
			model := deepSeekCardModel()
			plannerOK := !cfg.Planner.Enabled || normalizedHostFromURL(cfg.Planner.BaseURL) == "api.deepseek.com"
			groundingOK := !cfg.Grounding.Enabled || normalizedHostFromURL(cfg.Grounding.BaseURL) == "api.deepseek.com"
			cards[i].Active = cfg.Provider.Active == config.ProviderCustom &&
				normalizedHostFromURL(cfg.Provider.CustomBaseURL) == "api.deepseek.com" &&
				cfg.Provider.CustomModel == model &&
				plannerOK && groundingOK
		case "bailian_qwen38":
			cards[i].Configured = hasKey(config.SecretKeyQwenAPIKey)
			cards[i].Active = cfg.Provider.Active == config.ProviderQwen
		case "gemini_4_live":
			cards[i].Configured = hasKey(config.SecretKeyGeminiAPIKey)
			cards[i].Active = cfg.Provider.Active == config.ProviderGemini
		case "openai_realtime":
			cards[i].Configured = hasKey(config.SecretKeyOpenAIAPIKey)
			cards[i].Active = cfg.Provider.Active == config.ProviderOpenAI
		}
	}
	return cards
}

// deepSeekCardModel is the one model the DeepSeek card uses for chat, planning and grounding.
func deepSeekCardModel() string {
	spec, _ := config.LookupPlatform(config.PlatformDeepSeek)
	return spec.VisionModel
}

// quickSettingsCardConfig is the config a model card in Quick Settings switches to.
func quickSettingsCardConfig(base config.Config, platform config.PlatformID) (config.Config, error) {
	model := ""
	if platform == config.PlatformDeepSeek {
		model = deepSeekCardModel()
	}
	next, _, err := config.BuildPlatformConfigPatchWithModel(base, platform, "", "", base.Provider.WorkspaceID, model)
	return next, err
}

func quickSettingsSkillsFromRegistry(reg *skills.Registry) []QuickSettingsSkillItem {
	if reg == nil {
		return nil
	}
	docs := reg.List()
	out := make([]QuickSettingsSkillItem, 0, len(docs))
	for _, doc := range docs {
		out = append(out, QuickSettingsSkillItem{
			ID:          doc.Name,
			Name:        doc.Name,
			Description: doc.Description,
			Community:   doc.Trust == skills.TrustUserLocal,
		})
	}
	return out
}

func (a *DesktopApp) currentTrayState(lang Language) TrayState {
	cfg := config.DefaultConfig()
	if a.Core != nil {
		cfg = a.Core.Config()
	}
	hasActiveKey := false
	if a.Core != nil {
		if has, err := a.Core.HasPrimaryAPIKey(cfg.Provider); err == nil {
			hasActiveKey = has
		}
	}
	perms := control.PermissionSnapshot{
		ScreenRecording: string(mygoadapter.PermissionUnknown),
		Microphone:      string(mygoadapter.PermissionUnknown),
	}
	if v, ok := a.lastPerms.Load().(control.PermissionSnapshot); ok {
		perms = v
	}
	busy := a.turnBusy.Load() || (a.Core != nil && a.Core.PTTLeaseSnapshot().Active)
	shortcut := formatShortcutDisplayLabel(cfg.UI.EffectiveTogglePTTHotkey())
	liveVisible := a.liveBarVisible.Load()
	st := deriveTrayState(lang, cfg, hasActiveKey, perms, busy, shortcut, &liveVisible)
	st.SessionCostSummary = a.sessionCostCompact(lang)
	a.execTaskStatusMu.Lock()
	st.ExecTaskRunning = a.execTaskRunning
	st.ExecTaskPhaseLabel = a.execTaskTrayLabel
	a.execTaskStatusMu.Unlock()
	return st
}

func isWaylandSession() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("XDG_SESSION_TYPE")), "wayland") ||
		strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func shouldShowTrayForShowInMode(goos string, mode QuickSettingsShowIn) bool {
	if goos != "darwin" {
		return true
	}
	return mode != ShowInDock
}

func applyShowInModeOnMain(mode QuickSettingsShowIn, tray *mygo.Tray) {
	if runtime.GOOS == "darwin" {
		if mode == ShowInMenuBar {
			mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
		} else {
			mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
		}
	}
	if tray != nil {
		tray.SetVisible(shouldShowTrayForShowInMode(runtime.GOOS, mode))
	}
}

func formatQuickSettingsCloudSummary(lang Language, providers []ThirdPartyAIProviderInfo) string {
	if len(providers) == 0 {
		return ""
	}
	names := FormatConsentProviderNames(providers)
	if data := FormatConsentDataSummary(lang, providers); data != "" {
		return names + " (" + data + ")"
	}
	return names
}

func sameOptionalHotkey(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return a == b
	}
	return config.SameHostHotkey(a, b)
}

// rebindGlobalShortcutTripleRespectingIslandOnly mirrors rebindGlobalShortcutsRespectingIslandOnly
// for all 3 global bindings (PTT, Emergency Stop, Circle-to-Ask), supporting disabled Circle-to-Ask ("").
func rebindGlobalShortcutTripleRespectingIslandOnly(
	reg shortcutRegistrar,
	islandOnly bool,
	pausedForRecord bool,
	oldPTT, oldStop, oldCircle,
	wantPTT, wantStop, wantCircle string,
	pttFn, stopFn, circleFn func(),
) (nextPTT, nextStop, nextCircle string, err error) {
	if !islandOnly {
		if pausedForRecord {
			return oldPTT, oldStop, oldCircle, nil
		}
		return RebindGlobalShortcutTripleAtomically(reg, oldPTT, oldStop, oldCircle, wantPTT, wantStop, wantCircle, pttFn, stopFn, circleFn)
	}
	if pausedForRecord {
		oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
		return "", oldStop, oldCircle, nil
	}
	oldPTT = strings.TrimSpace(oldPTT)
	oldStop = strings.TrimSpace(oldStop)
	oldCircle = strings.TrimSpace(oldCircle)
	wantStop = strings.TrimSpace(wantStop)
	wantCircle = strings.TrimSpace(wantCircle)
	if wantStop == "" {
		wantStop = config.DefaultEmergencyStopHotkey
	}
	if err := config.ValidateEmergencyStopHotkey(wantStop); err != nil {
		return oldPTT, oldStop, oldCircle, err
	}
	if wantCircle != "" {
		if err := config.ValidateHotkey(wantCircle); err != nil {
			return oldPTT, oldStop, oldCircle, err
		}
		if conflict, owner := config.DetectHotkeyConflict(wantCircle); conflict {
			return oldPTT, oldStop, oldCircle, fmt.Errorf("%w: circle-to-ask hotkey conflicts with %s", config.ErrInvalidHotkeyFormat, owner)
		}
		if config.HotkeysCollide(wantStop, wantCircle) {
			return oldPTT, oldStop, oldCircle, fmt.Errorf("%w: circle-to-ask hotkey collides with emergency stop hotkey", config.ErrHotkeyCollision)
		}
	}

	type slot struct {
		oldAcc string
		newAcc string
		fn     func()
		same   bool
	}
	slots := [2]slot{
		{oldAcc: oldStop, newAcc: wantStop, fn: stopFn, same: sameOptionalHotkey(oldStop, wantStop)},
		{oldAcc: oldCircle, newAcc: wantCircle, fn: circleFn, same: sameOptionalHotkey(oldCircle, wantCircle)},
	}
	crossSwap := false
	pttCollides := false
	for i := range slots {
		if slots[i].same || slots[i].newAcc == "" {
			continue
		}
		if oldPTT != "" && config.SameHostHotkey(slots[i].newAcc, oldPTT) {
			crossSwap = true
			pttCollides = true
		}
		for j := range slots {
			if i != j && slots[j].oldAcc != "" && config.SameHostHotkey(slots[i].newAcc, slots[j].oldAcc) {
				crossSwap = true
			}
		}
	}
	if crossSwap {
		var unreg []slot
		if pttCollides && oldPTT != "" {
			reg.Unregister(oldPTT)
			unreg = append(unreg, slot{oldAcc: oldPTT, fn: pttFn})
		}
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
				unreg = append(unreg, sl)
			}
		}
		var regNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range regNew {
					reg.Unregister(acc)
				}
				for _, old := range unreg {
					_ = reg.Register(old.oldAcc, old.fn)
				}
				return oldPTT, oldStop, oldCircle, rErr
			}
			regNew = append(regNew, sl.newAcc)
		}
		if !pttCollides {
			oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
		}
	} else {
		var regNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range regNew {
					reg.Unregister(acc)
				}
				return oldPTT, oldStop, oldCircle, rErr
			}
			regNew = append(regNew, sl.newAcc)
		}
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
			}
		}
		oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
	}
	finalStop := oldStop
	if !slots[0].same {
		finalStop = wantStop
	}
	finalCircle := oldCircle
	if !slots[1].same {
		finalCircle = wantCircle
	}
	return "", finalStop, finalCircle, nil
}

// saveConfigWithGlobalShortcutTriple coordinates transactional 3-hotkey rebinding with config
// persistence while preserving non-blocking saves when hotkeys are unchanged or declined by Wayland.
func saveConfigWithGlobalShortcutTriple(
	prevCfg, cfg config.Config,
	smokeExit bool,
	readActive func() (string, string, string),
	applyShortcuts func(wantPTT, wantStop, wantCircle string) error,
	rollbackShortcuts func(prevPTT, prevStop, prevCircle string),
	persistCfg func(config.Config) error,
) error {
	if smokeExit {
		if persistCfg != nil {
			return persistCfg(cfg)
		}
		return nil
	}

	wantPTT := cfg.UI.EffectiveTogglePTTHotkey()
	wantStop := cfg.UI.EffectiveEmergencyStopHotkey()
	wantCircle := cfg.UI.EffectiveCircleAskHotkey()
	prevCfgPTT := prevCfg.UI.EffectiveTogglePTTHotkey()
	prevCfgStop := prevCfg.UI.EffectiveEmergencyStopHotkey()
	prevCfgCircle := prevCfg.UI.EffectiveCircleAskHotkey()
	hotkeysChanged := !sameOptionalHotkey(prevCfgPTT, wantPTT) ||
		!sameOptionalHotkey(prevCfgStop, wantStop) ||
		!sameOptionalHotkey(prevCfgCircle, wantCircle)

	var prevActivePTT, prevActiveStop, prevActiveCircle string
	if readActive != nil {
		prevActivePTT, prevActiveStop, prevActiveCircle = readActive()
	}

	if !hotkeysChanged {
		if persistCfg != nil {
			if err := persistCfg(cfg); err != nil {
				return err
			}
		}
		activeMatches := prevActivePTT != "" && prevActiveStop != "" &&
			sameOptionalHotkey(prevActivePTT, wantPTT) &&
			sameOptionalHotkey(prevActiveStop, wantStop) &&
			sameOptionalHotkey(prevActiveCircle, wantCircle)
		if !activeMatches && applyShortcuts != nil {
			_ = applyShortcuts(wantPTT, wantStop, wantCircle)
		}
		return nil
	}

	rebound := false
	if applyShortcuts != nil {
		if err := applyShortcuts(wantPTT, wantStop, wantCircle); err != nil {
			if !isNonFatalShortcutPlatformError(err) {
				return err
			}
		} else {
			rebound = true
		}
	}

	if persistCfg != nil {
		if err := persistCfg(cfg); err != nil {
			if rebound && rollbackShortcuts != nil {
				rollbackShortcuts(prevActivePTT, prevActiveStop, prevActiveCircle)
			}
			return err
		}
	}
	return nil
}

// RebindGlobalShortcutQuadrupleAtomically performs a two-phase atomic commit across Toggle PTT,
// Emergency Stop, optional Circle-to-Ask, and optional Dictation shortcuts (empty strings disable
// Circle-to-Ask or Dictation). On any validation or registration failure, all newly registered
// bindings are rolled back and all previous active bindings remain intact.
func RebindGlobalShortcutQuadrupleAtomically(
	reg shortcutRegistrar,
	oldPTT, oldStop, oldCircle, oldDictation,
	newPTT, newStop, newCircle, newDictation string,
	pttFn, stopFn, circleFn, dictationFn func(),
) (activePTT, activeStop, activeCircle, activeDictation string, err error) {
	oldPTT = strings.TrimSpace(oldPTT)
	oldStop = strings.TrimSpace(oldStop)
	oldCircle = strings.TrimSpace(oldCircle)
	oldDictation = strings.TrimSpace(oldDictation)
	newPTT = strings.TrimSpace(newPTT)
	newStop = strings.TrimSpace(newStop)
	newCircle = strings.TrimSpace(newCircle)
	newDictation = strings.TrimSpace(newDictation)

	if newPTT == "" {
		newPTT = config.DefaultTogglePTTHotkey
	}
	if newStop == "" {
		newStop = config.DefaultEmergencyStopHotkey
	}
	if err := config.ValidateHotkeyQuadruple(newPTT, newStop, newCircle, newDictation); err != nil {
		return oldPTT, oldStop, oldCircle, oldDictation, err
	}

	type bindingSlot struct {
		oldAcc string
		newAcc string
		fn     func()
		same   bool
	}
	slots := [4]bindingSlot{
		{oldAcc: oldPTT, newAcc: newPTT, fn: pttFn, same: sameOptionalHotkey(oldPTT, newPTT)},
		{oldAcc: oldStop, newAcc: newStop, fn: stopFn, same: sameOptionalHotkey(oldStop, newStop)},
		{oldAcc: oldCircle, newAcc: newCircle, fn: circleFn, same: sameOptionalHotkey(oldCircle, newCircle)},
		{oldAcc: oldDictation, newAcc: newDictation, fn: dictationFn, same: sameOptionalHotkey(oldDictation, newDictation)},
	}

	crossSwap := false
	for i := range slots {
		if slots[i].same || slots[i].newAcc == "" {
			continue
		}
		for j := range slots {
			if i != j && slots[j].oldAcc != "" && config.SameHostHotkey(slots[i].newAcc, slots[j].oldAcc) {
				crossSwap = true
				break
			}
		}
		if crossSwap {
			break
		}
	}

	if crossSwap {
		var unregisteredOld []bindingSlot
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
				unregisteredOld = append(unregisteredOld, sl)
			}
		}
		var registeredNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range registeredNew {
					reg.Unregister(acc)
				}
				for _, old := range unregisteredOld {
					_ = reg.Register(old.oldAcc, old.fn)
				}
				return oldPTT, oldStop, oldCircle, oldDictation, rErr
			}
			registeredNew = append(registeredNew, sl.newAcc)
		}
	} else {
		var registeredNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range registeredNew {
					reg.Unregister(acc)
				}
				return oldPTT, oldStop, oldCircle, oldDictation, rErr
			}
			registeredNew = append(registeredNew, sl.newAcc)
		}
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
			}
		}
	}

	finalPTT := oldPTT
	if !slots[0].same {
		finalPTT = newPTT
	}
	finalStop := oldStop
	if !slots[1].same {
		finalStop = newStop
	}
	finalCircle := oldCircle
	if !slots[2].same {
		finalCircle = newCircle
	}
	finalDictation := oldDictation
	if !slots[3].same {
		finalDictation = newDictation
	}
	return finalPTT, finalStop, finalCircle, finalDictation, nil
}

// rebindGlobalShortcutQuadrupleRespectingIslandOnly mirrors rebindGlobalShortcutTripleRespectingIslandOnly
// for all 4 global bindings (PTT, Emergency Stop, Circle-to-Ask, Dictation).
func rebindGlobalShortcutQuadrupleRespectingIslandOnly(
	reg shortcutRegistrar,
	islandOnly bool,
	pausedForRecord bool,
	oldPTT, oldStop, oldCircle, oldDictation,
	wantPTT, wantStop, wantCircle, wantDictation string,
	pttFn, stopFn, circleFn, dictationFn func(),
) (nextPTT, nextStop, nextCircle, nextDictation string, err error) {
	if !islandOnly {
		if pausedForRecord {
			return oldPTT, oldStop, oldCircle, oldDictation, nil
		}
		return RebindGlobalShortcutQuadrupleAtomically(
			reg,
			oldPTT, oldStop, oldCircle, oldDictation,
			wantPTT, wantStop, wantCircle, wantDictation,
			pttFn, stopFn, circleFn, dictationFn,
		)
	}
	if pausedForRecord {
		oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
		return "", oldStop, oldCircle, oldDictation, nil
	}
	oldPTT = strings.TrimSpace(oldPTT)
	oldStop = strings.TrimSpace(oldStop)
	oldCircle = strings.TrimSpace(oldCircle)
	oldDictation = strings.TrimSpace(oldDictation)
	wantStop = strings.TrimSpace(wantStop)
	wantCircle = strings.TrimSpace(wantCircle)
	wantDictation = strings.TrimSpace(wantDictation)
	if wantStop == "" {
		wantStop = config.DefaultEmergencyStopHotkey
	}
	if err := config.ValidateEmergencyStopHotkey(wantStop); err != nil {
		return oldPTT, oldStop, oldCircle, oldDictation, err
	}
	if wantCircle != "" {
		if err := config.ValidateHotkey(wantCircle); err != nil {
			return oldPTT, oldStop, oldCircle, oldDictation, err
		}
		if conflict, owner := config.DetectHotkeyConflict(wantCircle); conflict {
			return oldPTT, oldStop, oldCircle, oldDictation, fmt.Errorf("%w: circle-to-ask hotkey conflicts with %s", config.ErrInvalidHotkeyFormat, owner)
		}
		if config.HotkeysCollide(wantStop, wantCircle) {
			return oldPTT, oldStop, oldCircle, oldDictation, fmt.Errorf("%w: circle-to-ask hotkey collides with emergency stop hotkey", config.ErrHotkeyCollision)
		}
	}
	if wantDictation != "" {
		if err := config.ValidateHotkey(wantDictation); err != nil {
			return oldPTT, oldStop, oldCircle, oldDictation, err
		}
		if conflict, owner := config.DetectHotkeyConflict(wantDictation); conflict {
			return oldPTT, oldStop, oldCircle, oldDictation, fmt.Errorf("%w: dictation hotkey conflicts with %s", config.ErrInvalidHotkeyFormat, owner)
		}
		if config.HotkeysCollide(wantStop, wantDictation) {
			return oldPTT, oldStop, oldCircle, oldDictation, fmt.Errorf("%w: dictation hotkey collides with emergency stop hotkey", config.ErrHotkeyCollision)
		}
		if wantCircle != "" && config.HotkeysCollide(wantCircle, wantDictation) {
			return oldPTT, oldStop, oldCircle, oldDictation, fmt.Errorf("%w: dictation hotkey collides with circle-to-ask hotkey", config.ErrHotkeyCollision)
		}
	}

	type slot struct {
		oldAcc string
		newAcc string
		fn     func()
		same   bool
	}
	slots := [3]slot{
		{oldAcc: oldStop, newAcc: wantStop, fn: stopFn, same: sameOptionalHotkey(oldStop, wantStop)},
		{oldAcc: oldCircle, newAcc: wantCircle, fn: circleFn, same: sameOptionalHotkey(oldCircle, wantCircle)},
		{oldAcc: oldDictation, newAcc: wantDictation, fn: dictationFn, same: sameOptionalHotkey(oldDictation, wantDictation)},
	}
	crossSwap := false
	pttCollides := false
	for i := range slots {
		if slots[i].same || slots[i].newAcc == "" {
			continue
		}
		if oldPTT != "" && config.SameHostHotkey(slots[i].newAcc, oldPTT) {
			crossSwap = true
			pttCollides = true
		}
		for j := range slots {
			if i != j && slots[j].oldAcc != "" && config.SameHostHotkey(slots[i].newAcc, slots[j].oldAcc) {
				crossSwap = true
				break
			}
		}
	}
	if crossSwap {
		var unreg []slot
		if pttCollides && oldPTT != "" {
			reg.Unregister(oldPTT)
			unreg = append(unreg, slot{oldAcc: oldPTT, fn: pttFn})
		}
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
				unreg = append(unreg, sl)
			}
		}
		var regNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range regNew {
					reg.Unregister(acc)
				}
				for _, old := range unreg {
					_ = reg.Register(old.oldAcc, old.fn)
				}
				return oldPTT, oldStop, oldCircle, oldDictation, rErr
			}
			regNew = append(regNew, sl.newAcc)
		}
		if !pttCollides {
			oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
		}
	} else {
		var regNew []string
		for _, sl := range slots {
			if sl.same || sl.newAcc == "" {
				continue
			}
			if rErr := reg.Register(sl.newAcc, sl.fn); rErr != nil {
				for _, acc := range regNew {
					reg.Unregister(acc)
				}
				return oldPTT, oldStop, oldCircle, oldDictation, rErr
			}
			regNew = append(regNew, sl.newAcc)
		}
		for _, sl := range slots {
			if !sl.same && sl.oldAcc != "" {
				reg.Unregister(sl.oldAcc)
			}
		}
		oldPTT = disableGlobalPTTHotkey(reg, pausedForRecord, oldPTT)
	}

	finalStop := oldStop
	if !slots[0].same {
		finalStop = wantStop
	}
	finalCircle := oldCircle
	if !slots[1].same {
		finalCircle = wantCircle
	}
	finalDictation := oldDictation
	if !slots[2].same {
		finalDictation = wantDictation
	}
	return "", finalStop, finalCircle, finalDictation, nil
}

// applyQuadrupleHotkeysWithDictationFallback attempts to bind all 4 global shortcuts.
// When the 4th (Dictation) shortcut hits an OS-level conflict (such as macOS Finder holding
// Cmd+Opt+Space) while PTT, Stop, and Circle-to-Ask are valid and free, it falls back
// non-fatally to keeping PTT/Stop/Circle bound with Dictation disabled (activeDictation=""),
// returning dictationConflict=true so callers raise IssueHotkeyUnavailable without blocking startup.
func applyQuadrupleHotkeysWithDictationFallback(
	reg shortcutRegistrar,
	islandOnly bool,
	pausedForRecord bool,
	oldPTT, oldStop, oldCircle, oldDictation,
	wantPTT, wantStop, wantCircle, wantDictation string,
	pttFn, stopFn, circleFn, dictationFn func(),
) (nextPTT, nextStop, nextCircle, nextDictation string, dictationConflict bool, err error) {
	nextPTT, nextStop, nextCircle, nextDictation, err = rebindGlobalShortcutQuadrupleRespectingIslandOnly(
		reg, islandOnly, pausedForRecord,
		oldPTT, oldStop, oldCircle, oldDictation,
		wantPTT, wantStop, wantCircle, wantDictation,
		pttFn, stopFn, circleFn, dictationFn,
	)
	if err == nil || strings.TrimSpace(wantDictation) == "" || pausedForRecord {
		return nextPTT, nextStop, nextCircle, nextDictation, false, err
	}
	if errors.Is(err, config.ErrInvalidHotkeyFormat) || errors.Is(err, config.ErrHotkeyCollision) || errors.Is(err, config.ErrEmptyEmergencyStopHotkey) {
		return nextPTT, nextStop, nextCircle, nextDictation, false, err
	}
	fbPTT, fbStop, fbCircle, fbDictation, fbErr := rebindGlobalShortcutQuadrupleRespectingIslandOnly(
		reg, islandOnly, pausedForRecord,
		oldPTT, oldStop, oldCircle, oldDictation,
		wantPTT, wantStop, wantCircle, "",
		pttFn, stopFn, circleFn, dictationFn,
	)
	if fbErr != nil {
		return nextPTT, nextStop, nextCircle, nextDictation, false, err
	}
	return fbPTT, fbStop, fbCircle, fbDictation, true, nil
}

// saveConfigWithGlobalShortcutQuadruple coordinates transactional 4-hotkey rebinding with config
// persistence while preserving non-blocking saves when hotkeys are unchanged or declined by OS/Wayland.
func saveConfigWithGlobalShortcutQuadruple(
	prevCfg, cfg config.Config,
	smokeExit bool,
	readActive func() (string, string, string, string),
	applyShortcuts func(wantPTT, wantStop, wantCircle, wantDictation string) error,
	rollbackShortcuts func(prevPTT, prevStop, prevCircle, prevDictation string),
	persistCfg func(config.Config) error,
) error {
	if smokeExit {
		if persistCfg != nil {
			return persistCfg(cfg)
		}
		return nil
	}

	wantPTT := cfg.UI.EffectiveTogglePTTHotkey()
	wantStop := cfg.UI.EffectiveEmergencyStopHotkey()
	wantCircle := cfg.UI.EffectiveCircleAskHotkey()
	wantDictation := cfg.UI.EffectiveDictationHotkey()
	prevCfgPTT := prevCfg.UI.EffectiveTogglePTTHotkey()
	prevCfgStop := prevCfg.UI.EffectiveEmergencyStopHotkey()
	prevCfgCircle := prevCfg.UI.EffectiveCircleAskHotkey()
	prevCfgDictation := prevCfg.UI.EffectiveDictationHotkey()
	hotkeysChanged := !sameOptionalHotkey(prevCfgPTT, wantPTT) ||
		!sameOptionalHotkey(prevCfgStop, wantStop) ||
		!sameOptionalHotkey(prevCfgCircle, wantCircle) ||
		!sameOptionalHotkey(prevCfgDictation, wantDictation)

	var prevActivePTT, prevActiveStop, prevActiveCircle, prevActiveDictation string
	if readActive != nil {
		prevActivePTT, prevActiveStop, prevActiveCircle, prevActiveDictation = readActive()
	}

	if !hotkeysChanged {
		if persistCfg != nil {
			if err := persistCfg(cfg); err != nil {
				return err
			}
		}
		activeMatches := prevActivePTT != "" && prevActiveStop != "" &&
			sameOptionalHotkey(prevActivePTT, wantPTT) &&
			sameOptionalHotkey(prevActiveStop, wantStop) &&
			sameOptionalHotkey(prevActiveCircle, wantCircle) &&
			sameOptionalHotkey(prevActiveDictation, wantDictation)
		if !activeMatches && applyShortcuts != nil {
			_ = applyShortcuts(wantPTT, wantStop, wantCircle, wantDictation)
		}
		return nil
	}

	rebound := false
	if applyShortcuts != nil {
		if err := applyShortcuts(wantPTT, wantStop, wantCircle, wantDictation); err != nil {
			if !isNonFatalShortcutPlatformError(err) {
				return err
			}
		} else {
			rebound = true
		}
	}

	if persistCfg != nil {
		if err := persistCfg(cfg); err != nil {
			if rebound && rollbackShortcuts != nil {
				rollbackShortcuts(prevActivePTT, prevActiveStop, prevActiveCircle, prevActiveDictation)
			}
			return err
		}
	}
	return nil
}
