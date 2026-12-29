package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/media/speech"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

func (a *DesktopApp) isExecModeActive() bool {
	if a == nil || buildflags.DisableControlledExecution {
		return false
	}
	return a.execModeActive.Load()
}

func (a *DesktopApp) syncExecFlagsToSettings(launcherConnected, execMode *bool) {
	if a == nil || a.Dispatcher == nil || a.Settings == nil {
		return
	}
	var lcVal, emVal bool
	hasLC := launcherConnected != nil
	hasEM := execMode != nil
	if hasLC {
		lcVal = *launcherConnected
	}
	if hasEM {
		emVal = *execMode
	}
	a.Dispatcher.Post(WindowRoleSettings, func() {
		if a.Settings == nil {
			return
		}
		if hasLC && a.Settings.LauncherConnected != nil {
			a.Settings.LauncherConnected.Set(lcVal)
		}
		if hasEM && a.Settings.ExecMode != nil {
			a.Settings.ExecMode.Set(emVal)
		}
	})
}

func normalizeKnownApprovalTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(config.ApprovalPolicyFullAuto):
		return string(config.ApprovalPolicyFullAuto)
	case string(config.ApprovalPolicyRelaxedSafe):
		return string(config.ApprovalPolicyRelaxedSafe)
	case string(config.ApprovalPolicyStandard):
		return string(config.ApprovalPolicyStandard)
	case string(config.ApprovalPolicyStrict):
		return string(config.ApprovalPolicyStrict)
	default:
		return ""
	}
}

func normalizeExactExecPermTarget(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "accessibility":
		return "accessibility"
	case "input_monitoring":
		return "input_monitoring"
	case "both":
		return "both"
	default:
		return ""
	}
}

func (a *DesktopApp) currentExecTier() string {
	if a == nil {
		return ""
	}
	if v, ok := a.execTierAtomic.Load().(string); ok {
		return normalizeKnownApprovalTier(v)
	}
	return ""
}

func (a *DesktopApp) currentExecPermNeeded() string {
	if a == nil {
		return ""
	}
	if v, ok := a.execPermAtomic.Load().(string); ok {
		return normalizeExactExecPermTarget(v)
	}
	return ""
}

func (a *DesktopApp) clearExecPermNeeded() {
	if a == nil {
		return
	}
	a.execPermAtomic.Store("")
	if a.Dispatcher == nil {
		return
	}
	if a.LiveBar != nil {
		a.Dispatcher.Post(WindowRoleLiveBar, func() {
			if a.LiveBar != nil && a.LiveBar.ExecPermNeeded != nil {
				a.LiveBar.ExecPermNeeded.Set("")
			}
		})
	}
	if a.QuickInput != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput == nil {
				return
			}
			if a.QuickInput.ExecPermNeeded != nil {
				a.QuickInput.ExecPermNeeded.Set("")
			}
			if qs := a.QuickInput.QuickSettings; qs != nil && qs.ExecPermNeeded != nil {
				qs.ExecPermNeeded.Set("")
			}
		})
	}
	if a.Settings != nil {
		a.Dispatcher.Post(WindowRoleSettings, func() {
			if a.Settings != nil && a.Settings.ExecPermNeeded != nil {
				a.Settings.ExecPermNeeded.Set("")
			}
		})
	}
}

func resolveRestoreExecPolicy(execCfg config.ExecutionConfig) (config.ExecutionStartupMode, config.ApprovalPolicyTier) {
	savedMode := execCfg.EffectiveStartupMode()
	savedTier := execCfg.EffectiveApprovalTier()
	if savedTier == config.ApprovalPolicyStrict || savedTier == config.ApprovalPolicyStandard {
		return config.ExecutionModeApproval, savedTier
	}
	if savedMode == config.ExecutionModeApproval {
		return config.ExecutionModeApproval, config.ApprovalPolicyStandard
	}
	return config.ExecutionModeAuto, config.ApprovalPolicyRelaxedSafe
}

// nextQuickToggleExecPolicy decides the target (mode, tier) when clicking the floating bar mode pill.
// Clicking an active Full Auto badge always steps safely down to AI Auto; toggling from Read-Only
// never silently enters Full Auto without explicit confirmation.
func nextQuickToggleExecPolicy(execActive bool, currentTier string, execCfg config.ExecutionConfig) (config.ExecutionStartupMode, config.ApprovalPolicyTier) {
	curTier := config.ApprovalPolicyTier(normalizeKnownApprovalTier(currentTier))
	if curTier == "" {
		curTier = execCfg.EffectiveApprovalTier()
	}
	if execActive {
		if curTier == config.ApprovalPolicyFullAuto {
			return config.ExecutionModeAuto, config.ApprovalPolicyRelaxedSafe
		}
		return config.ExecutionModeReadOnly, curTier
	}
	return resolveRestoreExecPolicy(execCfg)
}

func (a *DesktopApp) rollbackExecution(client *uiclient.LauncherClient, reason string) error {
	if client == nil {
		return errors.New("launcher client unavailable")
	}
	rbCtx, rbCancel := context.WithTimeout(context.Background(), 10*time.Second)
	_, dErr := client.DisableExecution(rbCtx)
	rbCancel()
	if dErr != nil {
		if a != nil && a.Logger != nil {
			a.Logger.Warn("rollback controlled execution failed", "reason", reason, "err", dErr)
		}
		return dErr
	}
	if a != nil && a.Core != nil {
		a.Core.SetExtraExcludePIDs(nil)
	}
	return nil
}

func (a *DesktopApp) setExecMode(enabled bool, hint string) {
	if a == nil {
		return
	}
	a.setExecStatus(enabled, a.currentExecTier(), "", hint)
}

func (a *DesktopApp) disableExecutionNow(tier string, isCurrent func() bool) error {
	a.cancelControlledExecTaskIfActive()
	a.stopExecutionVisualPoller()
	if a.OverlayManager != nil {
		a.OverlayManager.ClearExecutionVisual()
	}
	a.ipcMu.Lock()
	lc := a.launcherClient
	bc := a.brokerClient
	a.brokerClient = nil
	a.ipcMu.Unlock()

	a.stopExecTaskPoller()
	if bc != nil {
		_ = bc.Close()
	}
	var disableErr error
	if lc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		_, disableErr = lc.DisableExecution(ctx)
		cancel()
		if disableErr != nil && a.Logger != nil {
			a.Logger.Warn("disable controlled execution reported error", "err", disableErr)
		}
	}
	// Codex P1-25: Clear ApprovalPID exclusion ONLY AFTER DisableExecution has confirmed exit!
	if disableErr == nil {
		if a.Core != nil {
			a.Core.SetExtraExcludePIDs(nil)
		}
		a.execModeActive.Store(false)
		if isCurrent == nil || isCurrent() {
			a.setExecStatus(false, tier, "", "")
		}
		return nil
	}
	if (isCurrent == nil || isCurrent()) && a.Dispatcher != nil && a.LiveBar != nil {
		a.Dispatcher.Post(WindowRoleLiveBar, func() {
			if a.LiveBar != nil && a.LiveBar.ExecStatusHint != nil {
				a.LiveBar.ExecStatusHint.Set(copyFor(a.LiveBar.Lang.Get()).ExecErrCleanup)
			}
		})
	}
	return disableErr
}

func (a *DesktopApp) applyExecutionPolicy(mode config.ExecutionStartupMode, tier config.ApprovalPolicyTier) {
	if a == nil || buildflags.DisableControlledExecution {
		return
	}
	normMode := config.ExecutionStartupMode(strings.ToLower(strings.TrimSpace(string(mode))))
	switch normMode {
	case config.ExecutionModeAuto, config.ExecutionModeApproval, config.ExecutionModeReadOnly:
	default:
		if a.Logger != nil {
			a.Logger.Warn("rejected invalid execution startup mode", "mode", string(mode))
		}
		return
	}
	rawTier := strings.ToLower(strings.TrimSpace(string(tier)))
	var normTier config.ApprovalPolicyTier
	if rawTier == "" {
		switch normMode {
		case config.ExecutionModeAuto:
			normTier = config.ApprovalPolicyRelaxedSafe
		case config.ExecutionModeApproval:
			normTier = config.ApprovalPolicyStandard
		case config.ExecutionModeReadOnly:
			if a.Core != nil {
				normTier = a.Core.Config().Execution.EffectiveApprovalTier()
			} else {
				normTier = config.ApprovalPolicyRelaxedSafe
			}
		}
	} else {
		known := normalizeKnownApprovalTier(rawTier)
		if known == "" {
			if a.Logger != nil {
				a.Logger.Warn("rejected invalid approval policy tier", "tier", string(tier))
			}
			return
		}
		normTier = config.ApprovalPolicyTier(known)
	}
	if normMode == config.ExecutionModeReadOnly && normTier == config.ApprovalPolicyFullAuto {
		// Leaving Full Auto into Read-Only always clears persisted full_auto so re-enabling
		// later cannot silently re-enter Full Auto without a fresh physical-pointer confirmation.
		normTier = config.ApprovalPolicyRelaxedSafe
	}

	seq := a.execPolicySeq.Add(1)
	isCurrent := func() bool { return a.execPolicySeq.Load() == seq }

	go func(targetMode config.ExecutionStartupMode, targetTier config.ApprovalPolicyTier) {
		a.execPolicyMu.Lock()
		defer a.execPolicyMu.Unlock()
		if !isCurrent() {
			return
		}
		var saveErr error
		if a.Core != nil {
			if _, err := a.Core.SaveConfigPatch(func(c *config.Config) {
				c.Execution.StartupMode = targetMode
				c.Execution.ApprovalTier = targetTier
			}); err != nil {
				saveErr = err
				if a.Logger != nil {
					a.Logger.Warn("persist execution policy failed", "err", err)
				}
			}
		}
		syncPersistedExecPolicyUI := func(msg string, isErr bool) {
			if a.Dispatcher == nil || a.Settings == nil || a.Core == nil {
				return
			}
			persisted := a.Core.Config().Execution
			pm := persisted.EffectiveStartupMode()
			pt := persisted.EffectiveApprovalTier()
			a.Dispatcher.Post(WindowRoleSettings, func() {
				if !isCurrent() || a.Settings == nil {
					return
				}
				if a.Settings.ExecStartupMode != nil {
					a.Settings.ExecStartupMode.Set(pm)
				}
				if a.Settings.ExecApprovalTier != nil {
					a.Settings.ExecApprovalTier.Set(pt)
				}
				if msg != "" {
					a.Settings.setFeedback(msg, isErr)
				}
			})
		}
		setLiveBarHintOnly := func(msg string) {
			if !isCurrent() || a.Dispatcher == nil || a.LiveBar == nil {
				return
			}
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar != nil && a.LiveBar.ExecStatusHint != nil {
					a.LiveBar.ExecStatusHint.Set(msg)
				}
			})
		}
		if saveErr != nil {
			msg := localizedSettingsError(a.lastLanguageOrDefault(), saveErr)
			syncPersistedExecPolicyUI(msg, true)
			if targetMode == config.ExecutionModeReadOnly {
				dErr := a.disableExecutionNow(string(targetTier), isCurrent)
				if dErr == nil {
					setLiveBarHintOnly(msg)
				}
			} else {
				setLiveBarHintOnly(msg)
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		if a.Dispatcher != nil && a.Settings != nil {
			a.Dispatcher.Post(WindowRoleSettings, func() {
				if !isCurrent() || a.Settings == nil {
					return
				}
				if a.Settings.ExecStartupMode != nil {
					a.Settings.ExecStartupMode.Set(targetMode)
				}
				if a.Settings.ExecApprovalTier != nil {
					a.Settings.ExecApprovalTier.Set(targetTier)
				}
			})
		}
		if targetMode == config.ExecutionModeReadOnly {
			_ = a.disableExecutionNow(string(targetTier), isCurrent)
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		a.ipcMu.Lock()
		lc := a.launcherClient
		a.ipcMu.Unlock()
		if lc == nil {
			if isCurrent() {
				a.setExecStatus(false, string(targetTier), "", copyFor(a.lastLanguageOrDefault()).ExecErrGeneric)
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		if a.isExecModeActive() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			st, err := lc.SetApprovalTier(ctx, string(targetTier))
			cancel()
			if err != nil {
				if a.Logger != nil {
					a.Logger.Warn("set approval tier failed", "tier", string(targetTier), "err", err)
				}
				if isCurrent() {
					prevTier := a.currentExecTier()
					a.setExecStatus(true, prevTier, "", formatExecEnableError(a.lastLanguageOrDefault(), err))
				}
				a.triggerQuickSettingsSync()
				a.triggerTrayRefresh()
				return
			}
			appliedTier := normalizeKnownApprovalTier(st.ApprovalTier)
			if appliedTier == "" {
				appliedTier = string(targetTier)
			}
			a.execTierAtomic.Store(appliedTier)
			if isCurrent() {
				a.setExecStatus(true, appliedTier, "", "")
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		st, err := lc.EnableExecutionWithTier(ctx, true, string(targetTier))
		if err != nil {
			cancel()
			if a.Logger != nil {
				a.Logger.Warn("enable controlled execution with tier failed", "tier", string(targetTier), "err", err)
			}
			permTarget := classifyExecPermTarget(err.Error())
			if isCurrent() {
				a.setExecStatus(false, string(targetTier), permTarget, formatExecEnableError(a.lastLanguageOrDefault(), err))
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		if st.ApprovalPID > 0 && a.Core != nil {
			a.Core.SetExtraExcludePIDs([]int{st.ApprovalPID})
		}
		if strings.TrimSpace(st.BrokerTicketPath) == "" {
			cancel()
			rbErr := a.rollbackExecution(lc, "apply policy missing broker ticket")
			if isCurrent() {
				hint := copyFor(a.lastLanguageOrDefault()).ExecErrTicketMissing
				if rbErr != nil {
					hint = copyFor(a.lastLanguageOrDefault()).ExecErrCleanup
				}
				a.setExecStatus(false, string(targetTier), "", hint)
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		bc, bErr := uiclient.DialBrokerTicket(ctx, st.BrokerTicketPath)
		cancel()
		if bErr != nil {
			if a.Logger != nil {
				a.Logger.Warn("connect RoleUI broker read client failed; rolling back execution", "err", bErr)
			}
			rbErr := a.rollbackExecution(lc, "apply policy broker dial failed")
			if isCurrent() {
				hint := copyFor(a.lastLanguageOrDefault()).ExecErrAuth
				if rbErr != nil {
					hint = copyFor(a.lastLanguageOrDefault()).ExecErrCleanup
				}
				a.setExecStatus(false, string(targetTier), "", hint)
			}
			a.triggerQuickSettingsSync()
			a.triggerTrayRefresh()
			return
		}
		if !isCurrent() {
			_ = bc.Close()
			return
		}
		a.attachBrokerReadClient(bc)
		appliedTier := normalizeKnownApprovalTier(st.ApprovalTier)
		if appliedTier == "" {
			appliedTier = string(targetTier)
		}
		a.execModeActive.Store(true)
		a.execTierAtomic.Store(appliedTier)
		if isCurrent() {
			a.setExecStatus(true, appliedTier, "", "")
		}
		a.triggerQuickSettingsSync()
		a.triggerTrayRefresh()
	}(normMode, normTier)
}

func isVoiceEmergencyStopCommand(text string) bool {
	stopNow, _ := speech.IsEmergencyStopUtterance(text, false)
	return stopNow
}

func (a *DesktopApp) setPendingConsentExec(prompt string) {
	if a == nil {
		return
	}
	a.pendingConsentMu.Lock()
	a.pendingConsentExec = strings.TrimSpace(prompt)
	a.pendingConsentMu.Unlock()
	if strings.TrimSpace(prompt) != "" {
		a.resetSTTCoalescer()
	}
}

func (a *DesktopApp) takePendingConsentExec() string {
	if a == nil {
		return ""
	}
	a.pendingConsentMu.Lock()
	p := a.pendingConsentExec
	a.pendingConsentExec = ""
	a.pendingConsentMu.Unlock()
	return p
}

func (a *DesktopApp) clearPendingConsentExec() {
	if a == nil {
		return
	}
	a.pendingConsentMu.Lock()
	a.pendingConsentExec = ""
	a.pendingConsentMu.Unlock()
}

func (a *DesktopApp) recordPendingClarification(origGoal, question string) {
	if a == nil {
		return
	}
	q := strings.TrimSpace(question)
	if q == "" {
		return
	}
	a.execClarifyMu.Lock()
	a.execClarifyGoal = strings.TrimSpace(origGoal)
	a.execClarifyQuestion = q
	a.execClarifyAt = time.Now()
	a.execClarifyMu.Unlock()
}

func (a *DesktopApp) clearClarifyQuickInputHints(question string) {
	if a == nil || a.Dispatcher == nil || a.QuickInput == nil {
		return
	}
	clarifyHint := "❓ " + question
	a.Dispatcher.Post(WindowRoleQuickInput, func() {
		if a.QuickInput == nil {
			return
		}
		if a.QuickInput.PlaceholderOverride != nil {
			a.QuickInput.PlaceholderOverride.Set("")
		}
		if a.QuickInput.StatusHint != nil {
			cur := a.QuickInput.StatusHint.Get()
			if strings.HasPrefix(cur, "❓") || (question != "" && cur == clarifyHint) {
				a.QuickInput.StatusHint.Set("")
			}
		}
	})
}

func (a *DesktopApp) hasPendingClarify() bool {
	if a == nil {
		return false
	}
	a.execClarifyMu.Lock()
	question := a.execClarifyQuestion
	askedAt := a.execClarifyAt
	a.execClarifyMu.Unlock()
	if question == "" {
		return false
	}
	if !askedAt.IsZero() && time.Since(askedAt) > execClarifyExpiry {
		return false
	}
	return true
}

func (a *DesktopApp) clearPendingClarification() {
	if a == nil {
		return
	}
	a.execClarifyMu.Lock()
	had := a.execClarifyQuestion != ""
	question := a.execClarifyQuestion
	a.execClarifyGoal = ""
	a.execClarifyQuestion = ""
	a.execClarifyAt = time.Time{}
	a.execClarifyMu.Unlock()
	if had {
		a.clearClarifyQuickInputHints(question)
	}
}

func (a *DesktopApp) consumeClarifyResumePrompt(userAnswer string) (string, bool) {
	ans := strings.TrimSpace(userAnswer)
	if a == nil || ans == "" {
		return ans, false
	}
	a.execClarifyMu.Lock()
	origGoal := a.execClarifyGoal
	question := a.execClarifyQuestion
	askedAt := a.execClarifyAt
	a.execClarifyGoal = ""
	a.execClarifyQuestion = ""
	a.execClarifyAt = time.Time{}
	a.execClarifyMu.Unlock()
	if question == "" {
		return ans, false
	}
	a.clearClarifyQuickInputHints(question)
	if !askedAt.IsZero() && time.Since(askedAt) > execClarifyExpiry {
		return ans, false
	}
	composed := fmt.Sprintf(
		"Original goal: %s\nAssistant asked for clarification: %s\nUser answered: %s\nContinue and complete the original goal based on the user's answer.",
		origGoal, question, ans,
	)
	return composed, true
}

func takeoverToastAnchor(geom tutor.OverlayGeometry) domain.Point {
	y := math.Min(takeoverToastTopY, math.Max(16.0, geom.LogicalSize.Height*0.14))
	return domain.Point{X: geom.LogicalSize.Width / 2, Y: y}
}

func (a *DesktopApp) propagateEmergencyStop(detail string) {
	a.cancelPendingRealtimeVoiceExec()
	a.cancelTransientV0102State()
	a.clearPendingClarification()
	a.clearPendingConsentExec()
	// Synchronously bump clearGen, reset seq, cancel pending TTL/synth timers, stop companion,
	// and clear overlay at 0ms — WITHOUT stopping the poller while brokerClient remains connected.
	a.execVisualMu.Lock()
	a.execVisualClearGen++
	a.execVisualSeq = 0
	a.execVisualLastExecEp = 0
	a.execVisualLastExecSeq = 0
	a.execVisualLastExecKind = ""
	a.execVisualLastExecPt = domain.Point{}
	prevTimer := a.execVisualClearTimer
	a.execVisualClearTimer = nil
	prevSynth := a.execVisualSynthTimer
	a.execVisualSynthTimer = nil
	a.execVisualMu.Unlock()
	a.execVerifyingToken.Store(0)
	if prevTimer != nil {
		prevTimer.Stop()
	}
	if prevSynth != nil {
		prevSynth.Stop()
	}
	a.cancelCursorCompanionAsync()
	if a.OverlayManager != nil {
		a.OverlayManager.ClearExecutionVisual()
	}
	a.ipcMu.Lock()
	bc := a.brokerClient
	lc := a.launcherClient
	a.ipcMu.Unlock()
	override := a.execTaskClientOverride
	if bc == nil && lc == nil && override == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		confirmed := false
		if bc != nil {
			res, err := bc.EmergencyStop(ctx, domain.RevokeEscTerminate, detail)
			if err == nil && res.CleanupErr == "" {
				confirmed = true
			} else {
				a.Logger.Warn("broker direct emergency stop failed; falling back to launcher", "err", err, "cleanup_err", res.CleanupErr)
			}
		}
		// Codex P2-01: Fall back to launcher emergency stop channel whenever direct broker call fails!
		if !confirmed && lc != nil {
			if _, err := lc.EmergencyStop(ctx); err == nil {
				confirmed = true
			} else {
				a.Logger.Warn("launcher fallback emergency stop failed", "err", err)
			}
		} else if !confirmed && override != nil {
			if _, err := override.EmergencyStop(ctx); err == nil {
				confirmed = true
			} else if a.Logger != nil {
				a.Logger.Warn("test exec client emergency stop failed", "err", err)
			}
		}
		if !confirmed {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				a.LiveBar.ExecStatusHint.Set(copyFor(a.LiveBar.Lang.Get()).ExecErrEmergencyStop)
			})
		}
	}()
}

// classifyExecPermTarget translates structured broker/launcher exit tokens or errors
// into the normalized macOS execution permission banner target.
func classifyExecPermTarget(errOrCode string) string {
	msg := strings.ToLower(strings.TrimSpace(errOrCode))
	hasAccess := strings.Contains(msg, "macos_accessibility_required")
	hasInput := strings.Contains(msg, "macos_input_monitoring_required")
	switch {
	case hasAccess && hasInput:
		return "both"
	case hasAccess:
		return "accessibility"
	case hasInput:
		return "input_monitoring"
	case strings.Contains(msg, "os_execution_permission_required"):
		return "both"
	default:
		return ""
	}
}

// formatExecEnableError translates secret-free structured broker/launcher exit tokens into
// actionable bilingual instructions for the user (Audit P0-9).
func formatExecEnableError(lang Language, err error) string {
	c := copyFor(lang)
	if err == nil {
		return c.ExecErrGeneric
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "macos_input_monitoring_required"):
		return c.ExecErrInputMonitoring
	case strings.Contains(msg, "macos_accessibility_required"):
		return c.ExecErrAccessibility
	case strings.Contains(msg, "os_execution_permission_required"):
		return c.ExecErrOSPermissions
	case strings.Contains(msg, "store_locked"):
		return c.ExecErrStoreLocked
	case strings.Contains(msg, "unsafe_db_path"):
		return c.ExecErrUnsafeDBPath
	default:
		return c.ExecErrGeneric
	}
}
