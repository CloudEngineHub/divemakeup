package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/media/speech"
	"github.com/web-casa/divemakeup/internal/platform/observe"
	"github.com/web-casa/divemakeup/internal/privacy"
	"github.com/web-casa/divemakeup/internal/skills"
	"github.com/web-casa/divemakeup/internal/uiclient"
)

// buildVerifiedLocalSkillReplayPrompt formats a deterministic, secret-scrubbed replay prompt
// from a verified user_local SkillDocument. It NEVER emits secret parameter values/defaults or
// raw markdown/script bodies.
func buildVerifiedLocalSkillReplayPrompt(doc *skills.SkillDocument) string {
	if doc == nil {
		return ""
	}
	var secretNames []string
	var secretDefaults []string
	for _, p := range doc.Desktop.Parameters {
		if !p.Secret {
			continue
		}
		if name := strings.TrimSpace(p.Name); name != "" {
			secretNames = append(secretNames, name)
		}
		if def := strings.TrimSpace(p.Default); def != "" {
			secretDefaults = append(secretDefaults, def)
		}
	}
	scrub := func(raw string) string {
		s := strings.TrimSpace(raw)
		if s == "" {
			return ""
		}
		for _, name := range secretNames {
			s = strings.ReplaceAll(s, "{{"+name+"}}", "[REDACTED_SECRET_PARAM]")
		}
		for _, def := range secretDefaults {
			s = strings.ReplaceAll(s, def, "[REDACTED_SECRET]")
		}
		cleaned, _ := skills.ScrubSensitiveText(s)
		return strings.TrimSpace(cleaned)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Replay verified local Desktop Skill %q step by step under normal safety approvals.", scrub(doc.Name))
	if len(doc.Desktop.Apps) > 0 {
		var apps []string
		for _, app := range doc.Desktop.Apps {
			label := scrub(app.DisplayName)
			var ids []string
			for _, id := range app.BundleIDs {
				if clean := scrub(id); clean != "" {
					ids = append(ids, clean)
				}
			}
			for _, exe := range app.Executables {
				if clean := scrub(exe); clean != "" {
					ids = append(ids, clean)
				}
			}
			for _, wm := range app.WMClasses {
				if clean := scrub(wm); clean != "" {
					ids = append(ids, clean)
				}
			}
			if label != "" && len(ids) > 0 {
				apps = append(apps, fmt.Sprintf("%s (%s)", label, strings.Join(ids, ", ")))
			} else if label != "" {
				apps = append(apps, label)
			} else if len(ids) > 0 {
				apps = append(apps, strings.Join(ids, ", "))
			}
		}
		if len(apps) > 0 {
			fmt.Fprintf(&b, "\nAllowed target apps: %s", strings.Join(apps, "; "))
		}
	}
	for i, st := range doc.Desktop.Steps {
		title := scrub(st.Title)
		if title == "" {
			title = scrub(st.ID)
		}
		fmt.Fprintf(&b, "\nStep %d: %s", i+1, title)
		if instr := scrub(st.Instruction); instr != "" {
			fmt.Fprintf(&b, "\n  Instruction: %s", instr)
		}
		if ax := st.AnchorStrategy.AX; ax != nil {
			var parts []string
			if role := scrub(ax.Role); role != "" {
				parts = append(parts, "role="+role)
			}
			var names []string
			for _, nc := range ax.NameContains {
				if clean := scrub(nc); clean != "" {
					names = append(names, clean)
				}
			}
			if len(names) > 0 {
				parts = append(parts, "name="+strings.Join(names, "|"))
			}
			if len(parts) > 0 {
				fmt.Fprintf(&b, "\n  AX target: %s", strings.Join(parts, ", "))
			}
		}
		if ocr := st.AnchorStrategy.OCR; ocr != nil && len(ocr.TextContains) > 0 {
			var texts []string
			for _, tc := range ocr.TextContains {
				if clean := scrub(tc); clean != "" {
					texts = append(texts, clean)
				}
			}
			if len(texts) > 0 {
				fmt.Fprintf(&b, "\n  OCR target: %s", strings.Join(texts, "|"))
			}
		}
		if ah := st.ActionHint; ah != nil && ah.Kind != "" {
			parts := []string{fmt.Sprintf("kind=%s", ah.Kind)}
			if len(ah.Keys) > 0 {
				var keys []string
				for _, k := range ah.Keys {
					if clean := scrub(k); clean != "" {
						keys = append(keys, clean)
					}
				}
				if len(keys) > 0 {
					parts = append(parts, "keys="+strings.Join(keys, "+"))
				}
			}
			if ah.DeltaY != 0 {
				parts = append(parts, fmt.Sprintf("deltaY=%g", ah.DeltaY))
			}
			fmt.Fprintf(&b, "\n  Action hint: %s", strings.Join(parts, ", "))
		}
	}
	return b.String()
}

type execTaskClient interface {
	RunExecTask(ctx context.Context, prompt, shareMode string, displayIDs []string, maxSteps int) (uiclient.ExecTaskStatus, error)
	ResumeExecTask(ctx context.Context, resumeTaskID, followupPrompt, shareMode string, displayIDs []string, maxSteps int) (uiclient.ExecTaskStatus, error)
	ExecTaskStatus(ctx context.Context, jobID string) (uiclient.ExecTaskStatus, error)
	CancelExecTask(ctx context.Context, jobID string) (uiclient.ExecTaskStatus, error)
	EmergencyStop(ctx context.Context) (uiclient.LauncherState, error)
}

type execTaskPointerClient interface {
	RunExecTaskWithPointer(ctx context.Context, prompt, shareMode string, displayIDs []string, maxSteps int, ptr *domain.Point) (uiclient.ExecTaskStatus, error)
}

type execTaskOptionsClient interface {
	RunExecTaskWithOptions(ctx context.Context, prompt, shareMode string, displayIDs []string, maxSteps int, opts uiclient.ExecTaskOptions) (uiclient.ExecTaskStatus, error)
}

var (
	errExecNoLauncher    = errors.New("controlled execution unavailable: launcher not connected")
	errExecShareDisabled = errors.New("controlled execution unavailable: screen sharing is disabled or no authorized display selected")
	errExecTaskBusy      = errors.New("controlled execution unavailable: another task is already active")
)

const (
	defaultExecTaskMaxSteps  = 15
	execTaskFastPollInterval = 80 * time.Millisecond
	execTaskSlowPollInterval = 180 * time.Millisecond
	execTaskFastPollWindow   = 2 * time.Second
	execTaskPollInterval     = execTaskSlowPollInterval
	vadPrestartTimeout       = 20 * time.Second
	voiceAckCueGain          = float32(0.55)
)

func execTaskPollIntervalForElapsed(elapsed time.Duration) time.Duration {
	if elapsed < execTaskFastPollWindow {
		return execTaskFastPollInterval
	}
	return execTaskSlowPollInterval
}

func (a *DesktopApp) peekResumableExecTaskID() string {
	if a == nil {
		return ""
	}
	a.execTaskMu.Lock()
	rid := strings.TrimSpace(a.execResumableTaskID)
	a.execTaskMu.Unlock()
	return rid
}

func (a *DesktopApp) setResumableExecTaskID(resumeTaskID string) {
	if a == nil {
		return
	}
	rid := strings.TrimSpace(resumeTaskID)
	canResume := rid != ""
	a.execTaskMu.Lock()
	a.execResumableTaskID = rid
	a.execTaskMu.Unlock()
	if a.Dispatcher != nil {
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar == nil {
					return
				}
				if a.LiveBar.ExecResumableTaskID != nil {
					a.LiveBar.ExecResumableTaskID.Set(rid)
				}
				if a.LiveBar.ExecCanResume != nil {
					a.LiveBar.ExecCanResume.Set(canResume)
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput == nil {
					return
				}
				if a.QuickInput.ExecResumableTaskID != nil {
					a.QuickInput.ExecResumableTaskID.Set(rid)
				}
				if a.QuickInput.ExecCanResume != nil {
					a.QuickInput.ExecCanResume.Set(canResume)
				}
			})
		}
	}
}

func (a *DesktopApp) activeExecTaskClient() execTaskClient {
	if a == nil {
		return nil
	}
	if a.execTaskClientOverride != nil {
		return a.execTaskClientOverride
	}
	a.ipcMu.Lock()
	lc := a.launcherClient
	a.ipcMu.Unlock()
	if lc != nil {
		return lc
	}
	return nil
}

func (a *DesktopApp) syncLauncherConnected(connected bool) {
	if a == nil {
		return
	}
	if a.Dispatcher != nil {
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar != nil && a.LiveBar.LauncherConnected != nil {
					a.LiveBar.LauncherConnected.Set(connected)
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput == nil {
					return
				}
				if a.QuickInput.LauncherConnected != nil {
					a.QuickInput.LauncherConnected.Set(connected)
				}
				if qs := a.QuickInput.QuickSettings; qs != nil && qs.LauncherConnected != nil {
					qs.LauncherConnected.Set(connected)
				}
			})
		}
	}
	a.syncExecFlagsToSettings(&connected, nil)
}

func (a *DesktopApp) setExecStatus(enabled bool, tier string, permNeeded string, hint string) {
	if a == nil {
		return
	}
	normTier := normalizeKnownApprovalTier(tier)
	normPerm := normalizeExactExecPermTarget(permNeeded)
	a.execModeActive.Store(enabled)
	if !enabled {
		a.cancelPendingRealtimeVoiceExec()
		a.cancelTransientV0102State()
		a.clearPendingClarification()
		a.clearPendingConsentExec()
		a.applyWindowLockState(false, "")
		a.brokerMonitorHealthy.Store(false)
		a.brokerLockdownMode.Store(false)
	}
	if normTier != "" {
		a.execTierAtomic.Store(normTier)
	}
	a.execPermAtomic.Store(normPerm)
	if a.Dispatcher != nil {
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar == nil {
					return
				}
				a.LiveBar.SetExecMode(enabled, hint)
				if normTier != "" && a.LiveBar.ApprovalTier != nil {
					a.LiveBar.ApprovalTier.Set(normTier)
				}
				if a.LiveBar.ExecPermNeeded != nil {
					a.LiveBar.ExecPermNeeded.Set(normPerm)
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput == nil {
					return
				}
				if a.QuickInput.ExecMode != nil {
					a.QuickInput.ExecMode.Set(enabled)
				}
				if normTier != "" && a.QuickInput.ApprovalTier != nil {
					a.QuickInput.ApprovalTier.Set(normTier)
				}
				if a.QuickInput.ExecPermNeeded != nil {
					a.QuickInput.ExecPermNeeded.Set(normPerm)
				}
				if qs := a.QuickInput.QuickSettings; qs != nil {
					if qs.ExecMode != nil {
						qs.ExecMode.Set(enabled)
					}
					if normTier != "" && qs.ApprovalTier != nil {
						qs.ApprovalTier.Set(normTier)
					}
					if qs.ExecPermNeeded != nil {
						qs.ExecPermNeeded.Set(normPerm)
					}
				}
			})
		}
		if a.Onboarding != nil {
			a.Dispatcher.Post(WindowRoleOnboarding, func() {
				if a.Onboarding != nil {
					a.Onboarding.ExecActive.Set(enabled)
					a.Onboarding.ExecPermNeeded.Set(normPerm)
				}
			})
		}
		if a.Settings != nil {
			a.Dispatcher.Post(WindowRoleSettings, func() {
				if a.Settings == nil {
					return
				}
				if a.Settings.ExecMode != nil {
					a.Settings.ExecMode.Set(enabled)
				}
				if normTier != "" && a.Settings.ExecApprovalTier != nil {
					a.Settings.ExecApprovalTier.Set(config.ApprovalPolicyTier(normTier))
				}
				if a.Settings.ExecPermNeeded != nil {
					a.Settings.ExecPermNeeded.Set(normPerm)
				}
			})
		}
	}
}

const (
	defaultConfigSyncInterval = 1500 * time.Millisecond
	maxExternalConfigBytes    = 1 << 20
)

func (a *DesktopApp) startConfigSyncWatcher(interval time.Duration) {
	if a == nil || a.Core == nil || buildflags.DisableControlledExecution {
		return
	}
	cfgPath := a.Core.ConfigStorePath()
	if cfgPath == "" {
		return
	}
	if interval <= 0 {
		interval = defaultConfigSyncInterval
	}
	// Record baseline stat so tick 1 only reacts to subsequent external writes.
	a.configSyncMu.Lock()
	if a.configSyncCancel != nil {
		a.configSyncMu.Unlock()
		return
	}
	if info, err := os.Stat(cfgPath); err == nil {
		a.configSyncModTime = info.ModTime()
		a.configSyncSize = info.Size()
		a.configSyncHasBaseline = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.configSyncCancel = cancel
	a.configSyncWg.Add(1)
	a.configSyncMu.Unlock()

	go func() {
		defer a.configSyncWg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.done:
				return
			case <-ticker.C:
				a.syncExternalExecutionConfigOnce()
			}
		}
	}()
}

func (a *DesktopApp) stopConfigSyncWatcher() {
	if a == nil {
		return
	}
	a.configSyncMu.Lock()
	cancel := a.configSyncCancel
	a.configSyncCancel = nil
	a.configSyncMu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.configSyncWg.Wait()
}

func (a *DesktopApp) syncExternalExecutionConfigOnce() bool {
	if a == nil || a.Core == nil || buildflags.DisableControlledExecution {
		return false
	}
	cfgPath := a.Core.ConfigStorePath()
	if cfgPath == "" {
		return false
	}
	info, err := os.Stat(cfgPath)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxExternalConfigBytes {
		return false
	}
	modTime := info.ModTime()
	size := info.Size()

	a.configSyncMu.Lock()
	if a.configSyncHasBaseline && modTime.Equal(a.configSyncModTime) && size == a.configSyncSize {
		a.configSyncMu.Unlock()
		return false
	}
	a.configSyncMu.Unlock()

	raw, err := os.ReadFile(cfgPath)
	if err != nil || len(raw) == 0 || len(raw) > maxExternalConfigBytes {
		return false
	}
	loaded, _, err := config.ParseStoreJSON(raw)
	if err != nil {
		return false
	}

	// Serialize with applyExecutionPolicy so we never overwrite an in-flight local save.
	if !a.execPolicyMu.TryLock() {
		// Retry on next tick without advancing the modTime baseline.
		return false
	}
	defer a.execPolicyMu.Unlock()

	// Re-check latest on-disk content once execPolicyMu is held to avoid stale pre-lock snapshots.
	if latestInfo, stErr := os.Stat(cfgPath); stErr == nil && !latestInfo.IsDir() && latestInfo.Size() > 0 && latestInfo.Size() <= maxExternalConfigBytes {
		if latestRaw, rErr := os.ReadFile(cfgPath); rErr == nil && len(latestRaw) > 0 && len(latestRaw) <= maxExternalConfigBytes {
			if latestCfg, _, pErr := config.ParseStoreJSON(latestRaw); pErr == nil {
				loaded = latestCfg
				modTime = latestInfo.ModTime()
				size = latestInfo.Size()
			}
		}
	}

	applied, changed, retryLater := a.Core.TryApplyExternalExecutionConfig(loaded.Execution)
	if retryLater {
		// SessionCore is mid-transition; leave baseline uncommitted so the next tick retries.
		return false
	}
	a.configSyncMu.Lock()
	a.configSyncModTime = modTime
	a.configSyncSize = size
	a.configSyncHasBaseline = true
	a.configSyncMu.Unlock()
	if !changed {
		return false
	}
	nextMode := applied.EffectiveStartupMode()
	nextTier := applied.EffectiveApprovalTier()
	seq := a.execPolicySeq.Add(1)
	isCurrent := func() bool { return a.execPolicySeq.Load() == seq }

	if a.Dispatcher != nil && a.Settings != nil {
		a.Dispatcher.Post(WindowRoleSettings, func() {
			if !isCurrent() || a.Settings == nil {
				return
			}
			if a.Settings.ExecStartupMode != nil {
				a.Settings.ExecStartupMode.Set(nextMode)
			}
			if a.Settings.ExecApprovalTier != nil {
				a.Settings.ExecApprovalTier.Set(nextTier)
			}
			if a.Settings.ConfirmingFullAuto != nil && a.Settings.ConfirmingFullAuto.Peek() {
				a.Settings.ConfirmingFullAuto.Set(false)
			}
		})
	}
	if a.Dispatcher != nil && a.QuickInput != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if !isCurrent() || a.QuickInput == nil || a.QuickInput.QuickSettings == nil {
				return
			}
			if a.QuickInput.QuickSettings.ConfirmingFullAuto != nil && a.QuickInput.QuickSettings.ConfirmingFullAuto.Peek() {
				a.QuickInput.QuickSettings.ConfirmingFullAuto.Set(false)
			}
		})
	}

	if nextMode == config.ExecutionModeReadOnly {
		a.execTierAtomic.Store(string(nextTier))
		a.cancelControlledExecTaskIfActive()
		if a.isExecModeActive() || a.launcherClientRef() != nil {
			_ = a.disableExecutionNow(string(nextTier), isCurrent)
		} else {
			a.setExecStatus(false, string(nextTier), "", "")
		}
	} else {
		a.execTierAtomic.Store(string(nextTier))
		a.setExecStatus(a.isExecModeActive(), string(nextTier), a.currentExecPermNeeded(), "")
	}
	a.triggerQuickSettingsSync()
	a.triggerTrayRefresh()
	return true
}

func (a *DesktopApp) launcherClientRef() *uiclient.LauncherClient {
	if a == nil {
		return nil
	}
	a.ipcMu.Lock()
	defer a.ipcMu.Unlock()
	return a.launcherClient
}

func (a *DesktopApp) resolveDefaultPinnedDisplayID(ctx context.Context) string {
	if a == nil || a.Core == nil {
		return ""
	}
	if !a.Core.queryPermissions().ScreenGranted() {
		return ""
	}
	type displayLister interface {
		Displays(context.Context) ([]domain.DisplayInfo, error)
	}
	if lister, ok := a.Core.observer.(displayLister); ok && lister != nil {
		dispCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		displays, err := lister.Displays(dispCtx)
		cancel()
		if err == nil {
			first := ""
			for _, d := range displays {
				id := strings.TrimSpace(d.ID)
				if id == "" {
					continue
				}
				if d.IsPrimary {
					return id
				}
				if first == "" {
					first = id
				}
			}
			if first != "" {
				return first
			}
		}
	}
	a.sandboxMu.RLock()
	physID := strings.TrimSpace(a.primaryDisplayID)
	a.sandboxMu.RUnlock()
	if physID != "" {
		return physID
	}
	a.lastDisplaysMu.RLock()
	cached := slices.Clone(a.lastDisplays)
	a.lastDisplaysMu.RUnlock()
	first := ""
	for _, d := range cached {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		if d.Primary {
			return id
		}
		if first == "" {
			first = id
		}
	}
	if first != "" {
		return first
	}
	return ""
}

func isTerminalExecTaskState(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "idle", "completed", "paused", "cancelled", "failed":
		return true
	default:
		return false
	}
}

func formatExecTaskStage(lang Language, st uiclient.ExecTaskStatus) string {
	c := copyFor(lang)
	switch strings.ToLower(strings.TrimSpace(st.State)) {
	case "running":
		stageLower := strings.ToLower(strings.TrimSpace(st.Stage))
		if stageLower == "yielding" {
			return v092Label(lang, "yielding")
		}
		if stageLower == "verifying" {
			return v092Label(lang, "verifying")
		}
		if st.StepCount > 0 {
			if st.MaxSteps > 0 {
				if st.StepCount > st.MaxSteps {
					return fmt.Sprintf(v090Label(lang, "island_step_fmt"), st.StepCount)
				}
				return fmt.Sprintf(c.ExecStageExecutingStep, st.StepCount, st.MaxSteps)
			}
			return fmt.Sprintf("%s (%d)", c.ExecStageExecuting, st.StepCount)
		}
		if stageLower == "planning" {
			return v092Label(lang, "planning")
		}
		return c.ExecStagePlanning
	case "awaiting_approval":
		return c.ExecStageAwaitingApproval
	case "completed":
		if sum := localizeCanonicalExecSummary(lang, sanitizeDiagDetail(st.Summary)); sum != "" {
			return c.ExecStageCompleted + ": " + sum
		}
		return c.ExecStageCompleted
	case "paused":
		if q := sanitizeDiagDetail(st.ClarifyQuestion); q != "" {
			return c.ExecStagePaused + ": " + q
		}
		if det := cleanSlogErrorDetail(sanitizeDiagDetail(st.Detail)); det != "" {
			return c.ExecStagePaused + ": " + det
		}
		if sum := localizeCanonicalExecSummary(lang, sanitizeDiagDetail(st.Summary)); sum != "" {
			return c.ExecStagePaused + ": " + sum
		}
		return c.ExecStagePaused
	case "cancelled":
		return c.ExecStageCancelled
	case "denied":
		if det := cleanSlogErrorDetail(sanitizeDiagDetail(st.Detail)); det != "" {
			return c.ExecStagePaused + ": " + det
		}
		return c.ExecStagePaused
	case "failed":
		if det := cleanSlogErrorDetail(sanitizeDiagDetail(st.Detail)); det != "" {
			return c.ExecStageFailed + ": " + det
		}
		return c.ExecStageFailed
	default:
		return ""
	}
}

// cleanSlogErrorDetail strips raw Go slog key-value envelopes (`time=... level=ERROR msg="..." err="..."`)
// from subprocess failure lines so user-facing error pills show concise human-readable text.
func cleanSlogErrorDetail(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "level=") && !strings.HasPrefix(s, "time=") {
		return s
	}
	extractQuoted := func(key string) string {
		idx := strings.Index(s, key+`="`)
		if idx < 0 {
			return ""
		}
		rest := s[idx+len(key)+2:]
		var out strings.Builder
		escaped := false
		for i := 0; i < len(rest); i++ {
			ch := rest[i]
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				return strings.TrimSpace(out.String())
			}
			out.WriteByte(ch)
		}
		return strings.TrimSpace(out.String())
	}
	if errVal := extractQuoted("err"); errVal != "" {
		return errVal
	}
	if msgVal := extractQuoted("msg"); msgVal != "" {
		return msgVal
	}
	return s
}

func (a *DesktopApp) isExecTaskActiveOrSubmitting() bool {
	if a == nil {
		return false
	}
	a.execTaskMu.Lock()
	active := a.execTaskSubmitting || a.execTaskCancel != nil || a.execTaskJobID != ""
	a.execTaskMu.Unlock()
	return active
}

func (a *DesktopApp) isExecTaskGenCurrent(gen uint64, expectedJobID string) bool {
	if a == nil {
		return false
	}
	a.execTaskMu.Lock()
	ok := a.execTaskGen == gen
	if ok && expectedJobID != "" && a.execTaskJobID != "" && expectedJobID != a.execTaskJobID {
		ok = false
	}
	a.execTaskMu.Unlock()
	return ok
}

func (a *DesktopApp) stopExecTaskPollerLocked() {
	a.execTaskMu.Lock()
	a.execTaskGen++
	submitCancel := a.execTaskSubmitCancel
	cancel := a.execTaskCancel
	a.execTaskSubmitting = false
	a.execTaskSubmitCancel = nil
	a.execTaskCancel = nil
	a.execTaskDone = nil
	a.execTaskJobID = ""
	a.execTaskMu.Unlock()
	if submitCancel != nil {
		submitCancel()
	}
	if cancel != nil {
		cancel()
	}
	a.execTaskWg.Wait()
}

func (a *DesktopApp) stopExecTaskPoller() {
	a.execTaskLifeMu.Lock()
	a.stopExecTaskPollerLocked()
	a.execTaskLifeMu.Unlock()
}

func (a *DesktopApp) closeExecTaskPoller() {
	a.execTaskLifeMu.Lock()
	a.execTaskClosed = true
	a.stopExecTaskPollerLocked()
	a.execTaskLifeMu.Unlock()
}

func (a *DesktopApp) applyExecTaskStatusForGen(gen uint64, st uiclient.ExecTaskStatus) bool {
	stJobID := strings.TrimSpace(st.JobID)
	if !a.isExecTaskGenCurrent(gen, stJobID) {
		return false
	}
	a.foldExecTaskCost(st)
	terminal := isTerminalExecTaskState(st.State)
	var stepSummariesCopy []string
	var activeStepSummary string
	if !terminal {
		if st.StepCount > 0 {
			activeStepSummary = localizeCanonicalExecSummary(a.currentLangSnapshot(), sanitizeDiagDetail(st.Summary))
		}
		a.execTaskMu.Lock()
		if activeStepSummary != "" && a.execTaskGen == gen {
			n := len(a.execTaskStepSummaries)
			if n == 0 || a.execTaskStepSummaries[n-1] != activeStepSummary {
				if n >= 16 {
					copy(a.execTaskStepSummaries, a.execTaskStepSummaries[1:])
					a.execTaskStepSummaries[n-1] = activeStepSummary
				} else {
					a.execTaskStepSummaries = append(a.execTaskStepSummaries, activeStepSummary)
				}
			}
		}
		stepSummariesCopy = append(stepSummariesCopy, a.execTaskStepSummaries...)
		a.execTaskMu.Unlock()
	}
	stepNum := st.StepCount
	if !terminal && stepNum <= 0 {
		stepNum = len(stepSummariesCopy) + 1
	}
	if a.Dispatcher != nil {
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar == nil || !a.isExecTaskGenCurrent(gen, stJobID) {
					return
				}
				lang := a.LiveBar.Lang.Get()
				stage := formatExecTaskStage(lang, st)
				if terminal {
					if a.LiveBar.ExecTaskActive != nil {
						a.LiveBar.ExecTaskActive.Set(false)
					}
					if a.LiveBar.ExecTaskStage != nil {
						a.LiveBar.ExecTaskStage.Set("")
					}
					if a.LiveBar.ExecStepNumber != nil {
						a.LiveBar.ExecStepNumber.Set(0)
					}
					if a.LiveBar.Busy != nil {
						a.LiveBar.Busy.Set(false)
					}
				} else {
					if a.LiveBar.ExecTaskActive != nil {
						a.LiveBar.ExecTaskActive.Set(true)
					}
					if a.LiveBar.ExecTaskStage != nil {
						a.LiveBar.ExecTaskStage.Set(stage)
					}
					if a.LiveBar.ExecStepNumber != nil {
						a.LiveBar.ExecStepNumber.Set(stepNum)
					}
				}
				if stage != "" {
					if strings.EqualFold(strings.TrimSpace(st.State), "cancelled") && (a.execCancelWasVoice.Load() || (gen > 0 && a.execCancelVoiceGen.Load() == gen)) {
						stage = v078For(lang).VoiceStoppedByCommand
					}
					a.LiveBar.SetTranscript(stage)
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput == nil || !a.isExecTaskGenCurrent(gen, stJobID) {
					return
				}
				lang := a.QuickInput.Lang.Get()
				stage := formatExecTaskStage(lang, st)
				if terminal {
					a.QuickInput.SetExecProgress(false, 0, nil, "")
					if strings.EqualFold(strings.TrimSpace(st.State), "failed") {
						// Avoid rendering duplicate gray reply drawer underneath the red ErrorText pill on failure.
						a.QuickInput.UpdateStreamingReply("")
					} else if stage != "" {
						if strings.EqualFold(strings.TrimSpace(st.State), "cancelled") && (a.execCancelWasVoice.Load() || (gen > 0 && a.execCancelVoiceGen.Load() == gen)) {
							stage = v078For(lang).VoiceStoppedByCommand
						}
						a.QuickInput.UpdateStreamingReply(stage)
					}
				} else {
					completed := stepSummariesCopy
					activeText := localizeCanonicalExecSummary(lang, sanitizeDiagDetail(st.Summary))
					if activeText == "" {
						activeText = activeStepSummary
					}
					if len(completed) > 0 && activeStepSummary != "" && completed[len(completed)-1] == activeStepSummary {
						completed = completed[:len(completed)-1]
					}
					if activeText == "" {
						activeText = v090Label(lang, "tp_working")
					}
					a.QuickInput.SetExecProgress(true, stepNum, completed, activeText)
				}
				if terminal && a.QuickInput.Busy != nil {
					a.QuickInput.Busy.Set(false)
				}
			})
		}
	}
	if terminal && a.isExecTaskGenCurrent(gen, stJobID) {
		if a.parallelQA != nil {
			a.parallelQA.Cancel()
		}
		var pollerCancel context.CancelFunc
		a.execTaskMu.Lock()
		if a.execTaskGen == gen && (stJobID == "" || a.execTaskJobID == stJobID) {
			a.execTaskJobID = ""
			pollerCancel = a.execTaskCancel
			a.execTaskCancel = nil
			a.execTaskDone = nil
		}
		a.execTaskMu.Unlock()
		if pollerCancel != nil {
			pollerCancel()
		}
		a.islandBusy.Store(false)
		a.clearPreExecutionThinkingVisual()
		a.clearExecVerifyingVisual()
		a.clearPendingClarification()
		if a.Core != nil && stJobID != "" {
			stateLowerPre := strings.ToLower(strings.TrimSpace(st.State))
			lang := a.currentLangSnapshot()
			notice := v0710Label(lang, "voice_honest_action_failed")
			var outcome domain.Outcome
			switch stateLowerPre {
			case "completed":
				outcome = domain.OutcomeVerified
				notice = ""
			case "paused":
				outcome = domain.OutcomeRejected
				if q := sanitizeDiagDetail(st.ClarifyQuestion); q != "" {
					notice = q
				} else {
					notice = formatExecTaskStage(lang, st)
				}
			case "cancelled":
				outcome = domain.OutcomeRejected
				if a.execCancelWasVoice.Load() || (gen > 0 && a.execCancelVoiceGen.Load() == gen) {
					notice = v078For(lang).VoiceStoppedByCommand
				} else {
					notice = copyFor(lang).ExecStageCancelled
				}
			case "denied":
				outcome = domain.OutcomeRejected
				if stage := formatExecTaskStage(lang, st); stage != "" {
					notice = stage + " — " + notice
				}
			default:
				outcome = domain.OutcomeFailed
				if stage := formatExecTaskStage(lang, st); stage != "" && stage != copyFor(lang).ExecStageFailed {
					notice = stage + " — " + notice
				}
			}
			a.Core.ResolvePendingAction(domain.ActionResult{
				ActionID: stJobID,
				Outcome:  outcome,
			}, notice)
		}
		stateLower := strings.ToLower(strings.TrimSpace(st.State))
		if stateLower == "paused" {
			a.cancelIslandDoneTimer()
			resumeID := ""
			if st.CanResume {
				resumeID = strings.TrimSpace(st.ResumableTaskID)
				if resumeID == "" {
					resumeID = strings.TrimSpace(st.TaskID)
				}
			}
			a.setResumableExecTaskID(resumeID)
			if q := sanitizeDiagDetail(st.ClarifyQuestion); q != "" {
				lang := a.currentLangSnapshot()
				a.execTaskMu.Lock()
				origGoal := strings.TrimSpace(a.execTaskLastPrompt)
				a.execTaskMu.Unlock()
				a.recordPendingClarification(origGoal, q)
				a.endExecTrayTimer(v078For(lang).TrayExecClarifyShort, false)
				hint := v078For(lang).ClarifyReplyHint
				if a.Dispatcher != nil {
					if a.LiveBar != nil {
						a.Dispatcher.Post(WindowRoleLiveBar, func() {
							if a.LiveBar != nil {
								a.LiveBar.SetTranscript("❓ " + q)
							}
						})
					}
					if a.QuickInput != nil {
						a.Dispatcher.Post(WindowRoleQuickInput, func() {
							if a.QuickInput != nil {
								if a.QuickInput.PlaceholderOverride != nil {
									a.QuickInput.PlaceholderOverride.Set(hint)
								}
								if a.QuickInput.StatusHint != nil {
									a.QuickInput.StatusHint.Set("❓ " + q)
								}
							}
						})
					}
				}
				if fn, ok := a.onShowQuickInputForClarifyFunc.Load().(func(string)); ok && fn != nil {
					fn(q)
				}
			} else {
				a.endExecTrayTimer("", false)
			}
		} else {
			a.clearPendingClarification()
			resumeID := ""
			if stateLower == "failed" && st.CanResume {
				resumeID = strings.TrimSpace(st.ResumableTaskID)
			}
			a.setResumableExecTaskID(resumeID)
			if stateLower == "completed" {
				lang := a.currentLangSnapshot()
				elapsed := a.currentExecTaskElapsed()
				a.clearLastSubmittedDraft()
				if a.Dispatcher != nil && a.QuickInput != nil {
					a.Dispatcher.Post(WindowRoleQuickInput, func() {
						if a.QuickInput == nil {
							return
						}
						if a.QuickInput.LastSubmittedText != nil {
							a.QuickInput.LastSubmittedText.Set("")
						}
						if a.QuickInput.ErrorText != nil {
							a.QuickInput.ErrorText.Set("")
						}
						if a.QuickInput.StatusHint != nil {
							a.QuickInput.StatusHint.Set(v078For(a.QuickInput.Lang.Get()).TaskDoneShort)
						}
					})
				}
				a.scheduleIslandDoneAutoCollapse(gen)
				a.endExecTrayTimer(fmt.Sprintf(v078For(lang).TrayExecDoneFmt, math.Max(0.1, elapsed.Seconds())), true)
			} else if stateLower == "failed" {
				a.cancelIslandDoneTimer()
				last := a.takeLastSubmittedDraftForGen(gen)
				if a.Dispatcher != nil && a.QuickInput != nil {
					a.Dispatcher.Post(WindowRoleQuickInput, func() {
						if a.QuickInput == nil {
							return
						}
						if a.QuickInput.LastSubmittedText != nil {
							a.QuickInput.LastSubmittedText.Set("")
						}
						if a.QuickInput.Draft != nil && strings.TrimSpace(a.QuickInput.Draft.Peek()) == "" && last != "" {
							a.QuickInput.Draft.Set(last)
						}
						if a.QuickInput.ErrorText != nil {
							a.QuickInput.ErrorText.Set(formatExecTaskStage(a.QuickInput.Lang.Get(), st))
						}
					})
				}
				if last != "" {
					if fn, ok := a.onOpenLocalVoiceFallbackFunc.Load().(func()); ok && fn != nil {
						fn()
					}
				}
				a.endExecTrayTimer("", false)
			} else {
				a.cancelIslandDoneTimer()
				a.endExecTrayTimer("", false)
			}
		}
		a.turnBusy.Store(false)
		a.resetLiveBarOrb()
		a.triggerTrayRefresh()
	} else if !terminal && a.isExecTaskGenCurrent(gen, stJobID) {
		stateLower := strings.ToLower(strings.TrimSpace(st.State))
		stageLower := strings.ToLower(strings.TrimSpace(st.Stage))
		if stateLower == "waiting_approval" || st.StepCount > 0 {
			a.clearPreExecutionThinkingVisual()
		}
		if stateLower == "running" && stageLower == "verifying" {
			a.showExecVerifyingVisual()
		} else {
			a.clearExecVerifyingVisual()
		}
		a.updateExecTrayStatus(st)
	}
	return terminal
}

func (a *DesktopApp) startExecTaskPoller(client execTaskClient, jobID string, gen uint64) {
	a.execTaskLifeMu.Lock()
	defer a.execTaskLifeMu.Unlock()
	if a.execTaskClosed || client == nil {
		return
	}
	a.execTaskMu.Lock()
	if a.execTaskGen != gen {
		a.execTaskMu.Unlock()
		return
	}
	prevCancel := a.execTaskCancel
	a.execTaskCancel = nil
	a.execTaskDone = nil
	a.execTaskMu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	a.execTaskWg.Wait()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.execTaskMu.Lock()
	if a.execTaskClosed || a.execTaskGen != gen {
		a.execTaskMu.Unlock()
		cancel()
		return
	}
	a.execTaskCancel = cancel
	a.execTaskDone = done
	a.execTaskJobID = jobID
	a.execTaskMu.Unlock()
	a.execTaskWg.Add(1)
	go func() {
		defer a.execTaskWg.Done()
		defer close(done)
		startedAt := time.Now()
		timer := time.NewTimer(execTaskPollIntervalForElapsed(0))
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
				st, err := client.ExecTaskStatus(callCtx, jobID)
				callCancel()
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					if a.Logger != nil {
						a.Logger.Warn("poll controlled execution task status failed", "err", err)
					}
					timer.Reset(execTaskPollIntervalForElapsed(time.Since(startedAt)))
					continue
				}
				if stJobID := strings.TrimSpace(st.JobID); stJobID != "" && stJobID != jobID {
					timer.Reset(execTaskPollIntervalForElapsed(time.Since(startedAt)))
					continue
				}
				if a.applyExecTaskStatusForGen(gen, st) {
					a.execTaskMu.Lock()
					if a.execTaskDone == done && a.execTaskGen == gen {
						a.execTaskCancel = nil
						a.execTaskDone = nil
						a.execTaskJobID = ""
					}
					a.execTaskMu.Unlock()
					return
				}
				timer.Reset(execTaskPollIntervalForElapsed(time.Since(startedAt)))
			}
		}
	}()
}

func (a *DesktopApp) submitControlledExecTask(ctx context.Context, text string) (string, error) {
	return a.submitControlledExecTaskWithOrigin(ctx, text, nil, "")
}

func (a *DesktopApp) submitControlledExecTaskWithGuard(ctx context.Context, text string, guard func() bool) (string, error) {
	return a.submitControlledExecTaskWithOrigin(ctx, text, guard, "")
}

func (a *DesktopApp) submitControlledExecTaskWithOrigin(ctx context.Context, text string, guard func() bool, quickInputDraft string) (string, error) {
	return a.launchControlledExecTask(ctx, "", text, guard, quickInputDraft, nil, nil)
}

func (a *DesktopApp) submitControlledExecTaskWithGuardAndPointer(ctx context.Context, text string, guard func() bool, ptr *domain.Point) (string, error) {
	return a.launchControlledExecTask(ctx, "", text, guard, "", ptr, nil)
}

func (a *DesktopApp) submitControlledExecTaskWithGuardPointerAndRedInk(ctx context.Context, text string, guard func() bool, ptr *domain.Point, redInk *domain.RedInkAnnotation) (string, error) {
	return a.launchControlledExecTask(ctx, "", text, guard, "", ptr, redInk)
}

func isNonResumableResumeErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, marker := range []string{
		"invalid resume task id",
		"checkpoint not found",
		"checkpoint expired",
		"checkpoint file size is invalid",
		"checkpoint must not be a symlink",
		"forbidden",
		"disabled on this build",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (a *DesktopApp) resumeControlledExecTask(ctx context.Context, resumeTaskID, followupPrompt string, guard func() bool, quickInputDraft string) (string, error) {
	rid := strings.TrimSpace(resumeTaskID)
	if rid == "" {
		return "", errors.New("resume task id must not be empty")
	}
	return a.launchControlledExecTask(ctx, rid, followupPrompt, guard, quickInputDraft, nil, nil)
}

func (a *DesktopApp) launchControlledExecTask(ctx context.Context, resumeTaskID, text string, guard func() bool, quickInputDraft string, ptr *domain.Point, redInk *domain.RedInkAnnotation) (string, error) {
	resumeID := strings.TrimSpace(resumeTaskID)
	trimmed := strings.TrimSpace(text)
	if resumeID == "" && trimmed == "" {
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", errors.New("execution task prompt must not be empty")
	}
	var validRedInk *domain.RedInkAnnotation
	if redInk != nil {
		if err := redInk.Validate(); err != nil {
			a.clearPreExecutionThinkingVisual()
			a.clearPreExecutionLiveBarThinking()
			return "", fmt.Errorf("invalid red_ink annotation: %w", err)
		}
		cp := redInk.Clone()
		validRedInk = &cp
	}
	client := a.activeExecTaskClient()
	if client == nil {
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", errExecNoLauncher
	}
	if a.Core == nil {
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", errExecShareDisabled
	}
	cfg := a.Core.Config()
	var displayIDs []string
	for _, id := range cfg.Share.AuthorizedDisplayIDs {
		if id = strings.TrimSpace(id); id != "" {
			displayIDs = append(displayIDs, id)
		}
	}
	callCtx := ctx
	var callCancel context.CancelFunc
	if callCtx == nil {
		callCtx = context.Background()
	}
	if _, hasDeadline := callCtx.Deadline(); !hasDeadline {
		callCtx, callCancel = context.WithTimeout(callCtx, 15*time.Second)
		defer callCancel()
	}
	var shareMode string
	switch cfg.Share.DefaultShareMode {
	case domain.ShareFollowActive:
		shareMode = domain.ShareFollowActive.String()
	case domain.SharePinnedDisplay:
		if len(displayIDs) == 0 {
			if validRedInk != nil && strings.TrimSpace(validRedInk.DisplayID) != "" {
				displayIDs = []string{strings.TrimSpace(validRedInk.DisplayID)}
			} else if resolved := a.resolveDefaultPinnedDisplayID(callCtx); resolved != "" {
				displayIDs = []string{resolved}
			} else {
				a.clearPreExecutionThinkingVisual()
				a.clearPreExecutionLiveBarThinking()
				return "", errExecShareDisabled
			}
		}
		shareMode = domain.SharePinnedDisplay.String()
	case domain.ShareExplicitDisplays:
		if len(displayIDs) == 0 {
			a.clearPreExecutionThinkingVisual()
			a.clearPreExecutionLiveBarThinking()
			return "", errExecShareDisabled
		}
		shareMode = domain.ShareExplicitDisplays.String()
	default:
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", errExecShareDisabled
	}

	a.execTaskLifeMu.Lock()
	if a.execTaskClosed {
		a.execTaskLifeMu.Unlock()
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", context.Canceled
	}
	a.execTaskMu.Lock()
	if !a.isExecModeActive() || (guard != nil && !guard()) {
		a.execTaskMu.Unlock()
		a.execTaskLifeMu.Unlock()
		a.clearPreExecutionThinkingVisual()
		a.clearPreExecutionLiveBarThinking()
		return "", context.Canceled
	}
	if a.execTaskSubmitting || a.execTaskCancel != nil || a.execTaskJobID != "" {
		a.execTaskMu.Unlock()
		a.execTaskLifeMu.Unlock()
		return "", errExecTaskBusy
	}
	a.execTaskGen++
	myGen := a.execTaskGen
	submitCtx, submitCancel := context.WithCancel(callCtx)
	a.execCancelWasVoice.Store(false)
	a.execCancelVoiceGen.Store(0)
	a.execTaskSubmitting = true
	a.execTaskIsResume = resumeID != ""
	a.execTaskSubmitCancel = submitCancel
	prevResumableID := strings.TrimSpace(a.execResumableTaskID)
	a.execResumableTaskID = ""
	if trimmed != "" {
		a.execTaskLastPrompt = trimmed
	}
	a.execTaskStepSummaries = nil
	trimmedDraft := strings.TrimSpace(quickInputDraft)
	if trimmedDraft != "" {
		a.lastSubmittedDraft = trimmedDraft
		a.lastSubmittedDraftGen = myGen
	} else {
		a.lastSubmittedDraft = ""
		a.lastSubmittedDraftGen = 0
	}
	a.execTaskMu.Unlock()
	a.execTaskLifeMu.Unlock()
	if trimmedDraft == "" && a.Dispatcher != nil && a.QuickInput != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput != nil && a.QuickInput.LastSubmittedText != nil {
				a.QuickInput.LastSubmittedText.Set("")
			}
		})
	}

	if a.Dispatcher != nil && a.LiveBar != nil {
		a.Dispatcher.Post(WindowRoleLiveBar, func() {
			if a.LiveBar == nil || a.LiveBar.ActiveIssue == nil {
				return
			}
			if cur := a.LiveBar.ActiveIssue.Get(); cur != nil && cur.Severity != control.IssueSeverityCritical {
				switch cur.Code {
				case control.IssueOfflineSandboxTextOnly, control.IssueCustomHTTPTextOnly, control.IssueSessionNotStarted:
					a.LiveBar.SetIssue(nil)
				}
			}
		})
	}
	a.setResumableExecTaskID("")
	submitDisplay := trimmed
	if submitDisplay == "" && resumeID != "" {
		submitDisplay = v092Label(a.currentLangSnapshot(), "resume_continue_btn")
	}
	submitThinkingTok := a.showPreExecutionThinkingVisual(submitDisplay)
	if a.Dispatcher != nil && a.LiveBar != nil && trimmed != "" {
		a.Dispatcher.Post(WindowRoleLiveBar, func() { a.LiveBar.syncHeardWithRequest(trimmed) })
	}
	a.showPreExecutionLiveBarThinking()
	a.beginExecTrayTimer()

	a.waitForOnsetUnlock(submitCtx)
	var (
		st  uiclient.ExecTaskStatus
		err error
	)
	if resumeID != "" {
		st, err = client.ResumeExecTask(submitCtx, resumeID, trimmed, shareMode, displayIDs, defaultExecTaskMaxSteps)
	} else if validRedInk != nil {
		if oc, ok := client.(execTaskOptionsClient); ok {
			var validPtr *domain.Point
			if ptr != nil && ptr.Valid() {
				cp := *ptr
				validPtr = &cp
			}
			st, err = oc.RunExecTaskWithOptions(submitCtx, trimmed, shareMode, displayIDs, defaultExecTaskMaxSteps, uiclient.ExecTaskOptions{
				Pointer: validPtr,
				RedInk:  validRedInk,
			})
		} else {
			err = errors.New("controlled execution client does not support red-ink annotations")
		}
	} else if pc, ok := client.(execTaskPointerClient); ok {
		var validPtr *domain.Point
		if ptr != nil && ptr.Valid() {
			cp := *ptr
			validPtr = &cp
		}
		st, err = pc.RunExecTaskWithPointer(submitCtx, trimmed, shareMode, displayIDs, defaultExecTaskMaxSteps, validPtr)
	} else {
		st, err = client.RunExecTask(submitCtx, trimmed, shareMode, displayIDs, defaultExecTaskMaxSteps)
	}

	a.execTaskMu.Lock()
	stale := a.execTaskGen != myGen
	if !stale {
		a.execTaskSubmitting = false
		a.execTaskIsResume = false
		a.execTaskSubmitCancel = nil
	}
	if stale || err != nil {
		a.execTaskMu.Unlock()
		submitCancel()
		a.clearPreExecutionThinkingVisualIfToken(submitThinkingTok)
		a.endExecTrayTimer("", false)
		if stale {
			a.clearPreExecutionLiveBarThinking()
			if err == nil {
				if lateJobID := strings.TrimSpace(st.JobID); lateJobID != "" {
					go func(c execTaskClient, id string) {
						cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						if _, cancelErr := c.CancelExecTask(cancelCtx, id); cancelErr != nil && a.Logger != nil {
							a.Logger.Warn("cancel late controlled execution task failed", "err", cancelErr)
						}
					}(client, lateJobID)
				}
			}
			return "", context.Canceled
		}
		a.clearExecTaskUIStateForGen(myGen, false)
		if resumeID != "" && prevResumableID != "" && !isNonResumableResumeErr(err) {
			a.setResumableExecTaskID(prevResumableID)
		}
		return "", err
	}
	jobID := strings.TrimSpace(st.JobID)
	taskID := strings.TrimSpace(st.TaskID)
	if taskID == "" {
		taskID = jobID
	}
	terminal := isTerminalExecTaskState(st.State)
	if !terminal {
		a.execTaskJobID = jobID
	}
	a.execTaskMu.Unlock()
	submitCancel()

	if a.Core != nil && jobID != "" {
		a.Core.BeginPendingAction(jobID)
	}

	if !a.applyExecTaskStatusForGen(myGen, st) {
		a.startExecTaskPoller(client, jobID, myGen)
	}
	return taskID, nil
}

func (a *DesktopApp) clearExecTaskUIState(showCancelled bool) {
	a.execTaskMu.Lock()
	gen := a.execTaskGen
	a.execTaskMu.Unlock()
	a.clearExecTaskUIStateForGen(gen, showCancelled)
}

func (a *DesktopApp) clearExecTaskUIStateForGen(gen uint64, showCancelled bool) {
	a.execTaskMu.Lock()
	if gen == 0 || a.lastSubmittedDraftGen == gen || a.execTaskGen == gen {
		a.lastSubmittedDraft = ""
		a.lastSubmittedDraftGen = 0
	}
	a.execTaskMu.Unlock()
	a.clearPreExecutionThinkingVisual()
	a.clearExecVerifyingVisual()
	a.endExecTrayTimer("", false)
	wasVoice := a.execCancelWasVoice.Swap(false) || (gen > 0 && a.execCancelVoiceGen.Load() == gen)
	if a.Dispatcher != nil {
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar == nil || !a.isExecTaskGenCurrent(gen, "") {
					return
				}
				if a.LiveBar.ExecTaskActive != nil {
					a.LiveBar.ExecTaskActive.Set(false)
				}
				if a.LiveBar.ExecTaskStage != nil {
					a.LiveBar.ExecTaskStage.Set("")
				}
				if a.LiveBar.ExecStepNumber != nil {
					a.LiveBar.ExecStepNumber.Set(0)
				}
				if a.LiveBar.Busy != nil {
					a.LiveBar.Busy.Set(false)
				}
				if showCancelled {
					msg := copyFor(a.LiveBar.Lang.Get()).ExecStageCancelled
					if wasVoice {
						msg = v078For(a.LiveBar.Lang.Get()).VoiceStoppedByCommand
					}
					a.LiveBar.SetTranscript(msg)
				} else if a.LiveBar.TranscriptText != nil && a.LiveBar.TranscriptText.Get() == v078For(a.LiveBar.Lang.Get()).ThinkingLiveBarStage {
					a.LiveBar.SetTranscript("")
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput == nil || !a.isExecTaskGenCurrent(gen, "") {
					return
				}
				if a.QuickInput.LastSubmittedText != nil {
					a.QuickInput.LastSubmittedText.Set("")
				}
				a.QuickInput.SetExecProgress(false, 0, nil, "")
				if showCancelled {
					msg := copyFor(a.QuickInput.Lang.Get()).ExecStageCancelled
					if wasVoice {
						msg = v078For(a.QuickInput.Lang.Get()).VoiceStoppedByCommand
					}
					a.QuickInput.UpdateStreamingReply(msg)
					if a.QuickInput.Busy != nil {
						a.QuickInput.Busy.Set(false)
					}
				}
			})
		}
	}
	if showCancelled && a.isExecTaskGenCurrent(gen, "") {
		a.islandBusy.Store(false)
		a.cancelIslandDoneTimer()
		a.turnBusy.Store(false)
		a.resetLiveBarOrb()
		a.triggerTrayRefresh()
	}
}

func (a *DesktopApp) cancelControlledExecTask() {
	a.cancelControlledExecTaskInternal(true, false)
}

func (a *DesktopApp) cancelControlledExecTaskIfActive() {
	a.cancelControlledExecTaskInternal(false, false)
}

func (a *DesktopApp) cancelControlledExecTaskByVoice() {
	a.cancelControlledExecTaskInternal(false, true)
}

// interruptPendingResumeForNewSpeech cancels an in-flight Continue/Resume submission
// when new user speech arrives so a late resume RPC response cannot overwrite the new utterance.
func (a *DesktopApp) interruptPendingResumeForNewSpeech() bool {
	if a == nil {
		return false
	}
	a.execTaskMu.Lock()
	if !a.execTaskSubmitting || !a.execTaskIsResume {
		a.execTaskMu.Unlock()
		return false
	}
	submitCancel := a.execTaskSubmitCancel
	execCancel := a.execTaskCancel
	jobID := strings.TrimSpace(a.execTaskJobID)
	a.execTaskGen++
	myCancelGen := a.execTaskGen
	a.execCancelWasVoice.Store(true)
	a.execCancelVoiceGen.Store(myCancelGen)
	a.execTaskSubmitting = false
	a.execTaskIsResume = false
	a.execTaskSubmitCancel = nil
	a.execTaskCancel = nil
	a.execTaskDone = nil
	a.execTaskJobID = ""
	a.lastSubmittedDraft = ""
	a.lastSubmittedDraftGen = 0
	a.execTaskMu.Unlock()

	if submitCancel != nil {
		submitCancel()
	}
	if execCancel != nil {
		execCancel()
	}
	a.clearPendingClarification()
	a.clearExecTaskUIStateForGen(myCancelGen, false)
	if jobID != "" {
		if client := a.activeExecTaskClient(); client != nil {
			go func(c execTaskClient, id string) {
				callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer callCancel()
				if _, err := c.CancelExecTask(callCtx, id); err != nil && a.Logger != nil {
					a.Logger.Warn("cancel interrupted resume exec task failed", "err", err)
				}
			}(client, jobID)
		}
	}
	return true
}

func (a *DesktopApp) cancelControlledExecTaskInternal(alwaysNotify, byVoice bool) {
	a.execTaskMu.Lock()
	submitting := a.execTaskSubmitting
	submitCancel := a.execTaskSubmitCancel
	cancel := a.execTaskCancel
	jobID := a.execTaskJobID
	hadTask := submitting || submitCancel != nil || cancel != nil || jobID != ""
	var myCancelGen uint64
	if hadTask || alwaysNotify {
		a.execTaskGen++
		myCancelGen = a.execTaskGen
		a.execCancelWasVoice.Store(byVoice)
		if byVoice {
			a.execCancelVoiceGen.Store(myCancelGen)
		} else {
			a.execCancelVoiceGen.Store(0)
		}
		a.execTaskSubmitting = false
		a.execTaskIsResume = false
		a.execTaskSubmitCancel = nil
		a.execTaskCancel = nil
		a.execTaskDone = nil
		a.execTaskJobID = ""
		a.lastSubmittedDraft = ""
		a.lastSubmittedDraftGen = 0
	}
	a.execTaskMu.Unlock()
	if submitCancel != nil {
		submitCancel()
	}
	if cancel != nil {
		cancel()
	}
	if !hadTask && !alwaysNotify {
		return
	}
	a.clearPendingClarification()
	a.clearExecTaskUIStateForGen(myCancelGen, hadTask)
	if hadTask && jobID != "" && a.Core != nil {
		lang := a.currentLangSnapshot()
		notice := copyFor(lang).ExecStageCancelled
		if byVoice {
			notice = v078For(lang).VoiceStoppedByCommand
		}
		a.Core.ResolvePendingAction(domain.ActionResult{
			ActionID: jobID,
			Outcome:  domain.OutcomeRejected,
		}, notice)
	}
	client := a.activeExecTaskClient()
	if client == nil || !hadTask || jobID == "" {
		return
	}
	go func(c execTaskClient, id string, gen uint64) {
		callCtx, callCancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer callCancel()
		st, err := c.CancelExecTask(callCtx, id)
		if err != nil {
			if a.Logger != nil {
				a.Logger.Warn("cancel controlled execution task failed", "err", err)
			}
			return
		}
		if isTerminalExecTaskState(st.State) {
			if !a.isExecTaskGenCurrent(gen, id) {
				return
			}
			if stJobID := strings.TrimSpace(st.JobID); stJobID != "" && stJobID != id {
				return
			}
			a.applyExecTaskStatusForGen(gen, st)
		}
	}(client, jobID, myCancelGen)
}

func (a *DesktopApp) attachBrokerReadClient(bc *uiclient.BrokerReadClient) {
	if bc == nil {
		return
	}
	if a.isExecutionVisualClosed() {
		_ = bc.Close()
		return
	}
	a.ipcMu.Lock()
	oldBC := a.brokerClient
	a.brokerClient = bc
	a.ipcMu.Unlock()
	if oldBC != nil {
		_ = oldBC.Close()
	}
	a.startExecutionVisualPoller(bc)
	go func(readClient *uiclient.BrokerReadClient) {
		<-readClient.Done()
		a.ipcMu.Lock()
		stillMine := a.brokerClient == readClient
		if stillMine {
			a.brokerClient = nil
		}
		a.ipcMu.Unlock()
		if stillMine {
			a.stopExecTaskPoller()
			a.clearExecTaskUIState(false)
			a.stopExecutionVisualPoller()
			if a.OverlayManager != nil {
				a.OverlayManager.ClearExecutionVisual()
			}
			a.setExecMode(false, copyFor(a.lastLanguageOrDefault()).ExecErrClosed)
		}
	}(bc)
}

func (a *DesktopApp) hasPendingRealtimeVoiceExec() bool {
	if a == nil {
		return false
	}
	a.execVoiceMu.Lock()
	pending := strings.TrimSpace(a.execVoiceText) != "" || a.execVoiceTimer != nil
	a.execVoiceMu.Unlock()
	return pending
}

func (a *DesktopApp) hasBrokerClient() bool {
	if a == nil {
		return false
	}
	a.ipcMu.Lock()
	ok := a.brokerClient != nil
	a.ipcMu.Unlock()
	return ok
}

func (a *DesktopApp) currentExecVoiceCancelGen() uint64 {
	if a == nil {
		return 0
	}
	a.execVoiceMu.Lock()
	g := a.execVoiceCancelGen
	a.execVoiceMu.Unlock()
	return g
}

func (a *DesktopApp) reviseControlledExecTask(mergedGoal, prevJobID string, prevSummaries []string) {
	if a == nil || strings.TrimSpace(mergedGoal) == "" || !a.isExecModeActive() {
		return
	}
	client := a.activeExecTaskClient()
	if client == nil {
		return
	}
	a.cancelControlledExecTaskInternal(false, false)
	if strings.TrimSpace(prevJobID) != "" {
		cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = client.CancelExecTask(cCtx, strings.TrimSpace(prevJobID))
		cCancel()
	}
	if _, err := a.submitControlledExecTaskWithOrigin(context.Background(), mergedGoal, nil, ""); err != nil {
		if a.Logger != nil && !errors.Is(err, context.Canceled) {
			a.Logger.Warn("submit revised controlled execution task failed", "err", err)
		}
		return
	}
	if len(prevSummaries) > 0 {
		a.execTaskMu.Lock()
		if a.execTaskSubmitting || a.execTaskCancel != nil || a.execTaskJobID != "" {
			merged := append(slices.Clone(prevSummaries), a.execTaskStepSummaries...)
			if len(merged) > 16 {
				merged = merged[len(merged)-16:]
			}
			a.execTaskStepSummaries = merged
		}
		a.execTaskMu.Unlock()
	}
	if a.Dispatcher != nil {
		hint := v0710Label(a.currentLangSnapshot(), "voice_revision_queued")
		if a.LiveBar != nil {
			a.Dispatcher.Post(WindowRoleLiveBar, func() {
				if a.LiveBar != nil {
					a.LiveBar.SetTranscript(hint)
				}
			})
		}
		if a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput != nil && a.QuickInput.StatusHint != nil {
					a.QuickInput.StatusHint.Set(hint)
				}
			})
		}
	}
}

func (a *DesktopApp) queueRealtimeVoiceExecTranscript(ep uint64, turnID, trimmed string) {
	if a == nil || trimmed == "" || !a.isExecModeActive() {
		return
	}
	if a.isExecTaskActiveOrSubmitting() {
		if a.Logger != nil {
			a.Logger.Debug("ignoring realtime voice transcript while controlled execution task is active", "epoch", ep)
		}
		return
	}
	var (
		flushPrompt        string
		flushEpoch         uint64
		flushCancelGen     uint64
		flushVoiceTok      uint64
		discardVoiceTok    uint64
		shouldShowThinking bool
	)
	a.execVoiceMu.Lock()
	if ep < a.execVoiceEpoch {
		a.execVoiceMu.Unlock()
		return
	}
	if ep > a.execVoiceEpoch {
		discardVoiceTok = a.execVoiceThinkingToken
		a.execVoiceThinkingToken = 0
		a.execVoiceText = ""
		a.execVoiceEpoch = ep
		a.execVoiceTurnID = turnID
	} else if turnID != "" && a.execVoiceTurnID != "" && turnID != a.execVoiceTurnID {
		// Codex P2-1: Flush the prior non-empty turn immediately instead of silently dropping it.
		if prev := strings.TrimSpace(a.execVoiceText); prev != "" {
			flushPrompt = prev
			flushEpoch = a.execVoiceEpoch
			flushCancelGen = a.execVoiceCancelGen
			flushVoiceTok = a.execVoiceThinkingToken
		} else {
			discardVoiceTok = a.execVoiceThinkingToken
		}
		a.execVoiceThinkingToken = 0
		a.execVoiceText = ""
		a.execVoiceTurnID = turnID
	} else if a.execVoiceTurnID == "" && turnID != "" {
		a.execVoiceTurnID = turnID
	}
	wasEmpty := strings.TrimSpace(a.execVoiceText) == ""
	a.execVoiceText = mergeUserTranscriptChunk(a.execVoiceText, trimmed)
	if wasEmpty {
		shouldShowThinking = true
	}
	a.execVoiceGen++
	gen := a.execVoiceGen
	epoch := a.execVoiceEpoch
	cancelGen := a.execVoiceCancelGen
	delay := a.execVoiceSettleDelay
	if delay <= 0 {
		delay = defaultExecVoiceSettleDelay
	}
	prevTimer := a.execVoiceTimer
	a.execVoiceTimer = time.AfterFunc(delay, func() {
		a.flushRealtimeVoiceExecTask(gen, epoch, cancelGen)
	})
	a.execVoiceMu.Unlock()
	if prevTimer != nil {
		prevTimer.Stop()
	}
	if shouldShowThinking {
		if !a.isExecTaskActiveOrSubmitting() {
			tok := a.showPreExecutionThinkingVisual(trimmed)
			stillPending := false
			a.execVoiceMu.Lock()
			if a.execVoiceGen == gen && a.execVoiceCancelGen == cancelGen && a.execVoiceEpoch == epoch && strings.TrimSpace(a.execVoiceText) != "" {
				a.execVoiceThinkingToken = tok
				stillPending = true
			}
			a.execVoiceMu.Unlock()
			if stillPending {
				a.showPreExecutionLiveBarThinking()
			} else {
				a.clearPreExecutionThinkingVisualIfToken(tok)
			}
			if discardVoiceTok != 0 && tok == 0 {
				a.clearPreExecutionThinkingVisualIfToken(discardVoiceTok)
			}
		} else if discardVoiceTok != 0 {
			a.clearPreExecutionThinkingVisualIfToken(discardVoiceTok)
		}
	} else if discardVoiceTok != 0 {
		a.clearPreExecutionThinkingVisualIfToken(discardVoiceTok)
	}
	if flushPrompt != "" {
		go a.dispatchRealtimeVoicePrompt(flushPrompt, flushEpoch, flushCancelGen, flushVoiceTok)
	}
}

func (a *DesktopApp) cancelPendingRealtimeVoiceExec() {
	if a == nil {
		return
	}
	a.resetSTTCoalescer()
	a.clearPTTPointer()
	a.execVoiceMu.Lock()
	a.execVoiceGen++
	a.execVoiceCancelGen++
	a.execVoiceText = ""
	a.execVoiceTurnID = ""
	voiceTok := a.execVoiceThinkingToken
	a.execVoiceThinkingToken = 0
	prevTimer := a.execVoiceTimer
	a.execVoiceTimer = nil
	a.execVoiceMu.Unlock()
	if prevTimer != nil {
		prevTimer.Stop()
	}
	a.clearPreExecutionThinkingVisualIfToken(voiceTok)
	a.clearPreExecutionLiveBarThinking()
}

func (a *DesktopApp) flushRealtimeVoiceExecTask(gen, epoch, cancelGen uint64) {
	a.execVoiceMu.Lock()
	if gen != a.execVoiceGen || cancelGen != a.execVoiceCancelGen {
		a.execVoiceMu.Unlock()
		return
	}
	prompt := strings.TrimSpace(a.execVoiceText)
	voiceTok := a.execVoiceThinkingToken
	a.execVoiceThinkingToken = 0
	a.execVoiceText = ""
	a.execVoiceTurnID = ""
	a.execVoiceTimer = nil
	a.execVoiceMu.Unlock()

	a.dispatchRealtimeVoicePrompt(prompt, epoch, cancelGen, voiceTok)
}

func (a *DesktopApp) dispatchRealtimeVoicePrompt(prompt string, epoch, cancelGen, voiceTok uint64) {
	if prompt == "" || !a.isExecModeActive() || a.isExecTaskActiveOrSubmitting() || a.currentExecVoiceCancelGen() != cancelGen {
		a.clearPTTPointer()
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		return
	}
	if a.Core != nil && (a.Core.IsStandaloneSTTSession() || a.Core.IsBatchFinalUserTranscriptSession()) {
		a.clearPTTPointer()
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		return
	}
	if epoch > 0 && a.Epochs != nil && a.Epochs.Current() > epoch {
		a.clearPTTPointer()
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		return
	}
	if stopNow, _ := speech.IsEmergencyStopUtterance(prompt, false); stopNow {
		a.clearPTTPointer()
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		a.cancelTransientV0102State()
		a.propagateEmergencyStop("voice_stop_command")
		a.cancelControlledExecTaskByVoice()
		if a.Core != nil {
			a.Core.InterruptReply(control.StopSourceNewPTT, "voice_stop_command")
		}
		a.postVoiceStoppedFeedback()
		a.triggerTrayRefresh()
		return
	}
	pttPtr := a.consumePTTPointer(epoch)
	if a.Core != nil {
		if _, active := a.Core.ActivePolicy(); active {
			a.Core.InterruptReply(control.StopSourceNewPTT, "controlled_exec_voice_routing")
		}
	}
	if blocked, hint := a.peekClarifyInterrogativeGuard(prompt); blocked {
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		a.postWindowLockHint(hint)
		return
	}
	finalPrompt, _ := a.consumeClarifyResumePrompt(prompt)
	if resolved, handledLocal, hint := a.resolveFollowUpOrBadgePrompt(finalPrompt); handledLocal {
		a.clearPreExecutionThinkingVisualIfToken(voiceTok)
		a.clearPreExecutionLiveBarThinking()
		if hint != "" && a.Dispatcher != nil && a.QuickInput != nil {
			a.Dispatcher.Post(WindowRoleQuickInput, func() {
				if a.QuickInput != nil && a.QuickInput.StatusHint != nil {
					a.QuickInput.StatusHint.Set(hint)
				}
			})
		}
		return
	} else {
		finalPrompt = resolved
	}
	a.clearLastSubmittedDraftAndUI()
	takenCircle := a.takePendingCircleAsk()
	var redInkPtr *domain.RedInkAnnotation
	if takenCircle != nil {
		cp := takenCircle.Annotation.Clone()
		redInkPtr = &cp
	}
	a.turnBusy.Store(true)
	dispatchTok := a.showPreExecutionThinkingVisual(finalPrompt)
	a.showPreExecutionLiveBarThinking()
	a.triggerTrayRefresh()
	go func(promptText string, taskEpoch uint64, guardCancelGen uint64, thinkTok uint64, ptr *domain.Point, taken *PendingCircleAsk, redInk *domain.RedInkAnnotation) {
		guard := func() bool {
			return a.isExecModeActive() && a.currentExecVoiceCancelGen() == guardCancelGen
		}
		if _, err := a.submitControlledExecTaskWithGuardPointerAndRedInk(context.Background(), promptText, guard, ptr, redInk); err != nil {
			if taken != nil && isPendingCircleAskFresh(taken, time.Now()) && (errors.Is(err, errExecTaskBusy) || errors.Is(err, ErrThirdPartyAIConsentRequired) || errors.Is(err, errExecNoLauncher) || errors.Is(err, errExecShareDisabled)) {
				a.setPendingCircleAsk(taken)
			}
			if !errors.Is(err, errExecTaskBusy) && !errors.Is(err, ErrThirdPartyAIConsentRequired) {
				a.turnBusy.Store(false)
				a.resetLiveBarOrb()
				a.clearPreExecutionThinkingVisualIfToken(thinkTok)
				a.clearPreExecutionLiveBarThinking()
				a.triggerTrayRefresh()
			}
			if a.Logger != nil && !errors.Is(err, context.Canceled) {
				a.Logger.Warn("controlled execution task from realtime voice rejected", "epoch", taskEpoch, "err", err)
			}
		}
	}(finalPrompt, epoch, cancelGen, dispatchTok, pttPtr, takenCircle, redInkPtr)
}

func (a *DesktopApp) cancelSpeculativePrefill() {
	if a == nil {
		return
	}
	a.specPrefillGen.Add(1)
	a.specPrefillMu.Lock()
	cancel := a.specPrefillCancel
	a.specPrefillCancel = nil
	a.specPrefillMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if a.specModelCache != nil {
		a.specModelCache.Cancel()
	}
	if a.specObsCache != nil {
		a.specObsCache.Invalidate()
	}
	a.specWinMu.Lock()
	a.specLastWinID = ""
	a.specWinMu.Unlock()
}

// maxCLIBridgeFallbackPNGBytes mirrors ipc.MaxCLIBridgeImageBytes (512 KiB) without importing internal/ipc.
const maxCLIBridgeFallbackPNGBytes = 512 * 1024

func encodeJPEGToBoundedPNG(frameJPEG []byte, maxBytes int) ([]byte, bool) {
	if len(frameJPEG) == 0 || maxBytes <= 0 {
		return nil, false
	}
	img, err := jpeg.Decode(bytes.NewReader(frameJPEG))
	if err != nil {
		return nil, false
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, false
	}
	if buf.Len() == 0 || buf.Len() > maxBytes {
		return nil, false
	}
	return buf.Bytes(), true
}

func (a *DesktopApp) runCLIBridgeReadOnlyTurn(ctx context.Context, cfg config.Config, frameJPEG []byte, question string, lang Language) (string, error) {
	if a == nil || !hasActiveDirectCLIBridge(cfg) {
		return "", errAINotConnected
	}
	turnFn := a.cliBridgeTurnOverride
	if turnFn == nil {
		a.ipcMu.Lock()
		lc := a.launcherClient
		a.ipcMu.Unlock()
		if lc == nil {
			return "", errAINotConnected
		}
		turnFn = lc.CLIBridgeTurn
	}
	trimmedQ := strings.TrimSpace(question)
	if trimmedQ == "" {
		return "", errors.New("cli bridge qa: empty question")
	}
	var ep uint64
	if a.Epochs != nil {
		ep = a.Epochs.Current()
	}
	req := uiclient.CLIBridgeTurnRequest{
		AgentID:         string(cfg.Planner.CLIBridge),
		ModelID:         strings.TrimSpace(cfg.Planner.CLIBridgeModel),
		Prompt:          readOnlyQASystemInstruction(lang) + "\n\n" + trimmedQ,
		AllowTier2OptIn: cfg.Planner.CLIBridgeTier2OptIn,
		Epoch:           ep,
	}
	if pngBytes, ok := encodeJPEGToBoundedPNG(frameJPEG, maxCLIBridgeFallbackPNGBytes); ok {
		sum := sha256.Sum256(pngBytes)
		req.ImagePNG = pngBytes
		req.ImageSHA256 = hex.EncodeToString(sum[:])
		req.PrivacyCertified = true
	}
	resp, err := turnFn(ctx, req)
	isVisionUnsupported := func(s string) bool {
		low := strings.ToLower(s)
		return strings.Contains(low, "does not advertise image/vision support") ||
			strings.Contains(low, "vision/image input is not supported")
	}
	if len(req.ImagePNG) > 0 && ((err != nil && isVisionUnsupported(err.Error())) || isVisionUnsupported(resp.ErrorText)) {
		req.Prompt += "\nScreenshot omitted: configured CLI bridge does not support image attachments.\n"
		req.ImagePNG = nil
		req.ImageSHA256 = ""
		req.PrivacyCertified = false
		resp, err = turnFn(ctx, req)
	}
	if err != nil {
		return "", err
	}
	if errTxt := strings.TrimSpace(resp.ErrorText); errTxt != "" {
		return "", errors.New(errTxt)
	}
	reply := strings.TrimSpace(config.StripThinkBlocksOutsideQuotes(resp.ReplyText))
	if reply == "" {
		return "", errors.New("cli bridge qa: empty reply")
	}
	return reply, nil
}

func (a *DesktopApp) runReadOnlyVisionQAWithCLIFallback(
	ctx context.Context,
	cfg config.Config,
	secrets config.SecretReader,
	frameJPEG []byte,
	question string,
	lang Language,
) (string, error) {
	if len(frameJPEG) > 0 {
		ans, err := RunReadOnlyScreenVisionQA(ctx, cfg, secrets, frameJPEG, question, lang, nil)
		if !errors.Is(err, errAINotConnected) {
			return ans, err
		}
	}
	if hasActiveDirectCLIBridge(cfg) {
		return a.runCLIBridgeReadOnlyTurn(ctx, cfg, frameJPEG, question, lang)
	}
	return "", errAINotConnected
}

func (a *DesktopApp) runReadOnlyCLIBridgePrompt(ctx context.Context, cfg config.Config, frameJPEG []byte, text string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lang := a.currentLangSnapshot()
	if len(frameJPEG) == 0 && a.Core != nil {
		obs, capErr := a.Core.CaptureCleanObservation(ctx)
		if capErr != nil {
			if errors.Is(capErr, privacy.ErrCaptureBlockedSensitive) ||
				errors.Is(capErr, privacy.ErrSelfPollutedCapture) ||
				errors.Is(capErr, privacy.ErrExclusionFailed) {
				ans := circleAskLabel(lang, "privacy_blocked")
				a.postReadOnlyReply(ans)
				return "cli-bridge-ro", nil
			}
			if a.Logger != nil {
				a.Logger.Warn("cli bridge clean capture failed", "err", capErr)
			}
			ans := circleAskLabel(lang, "capture_unavailable")
			a.postReadOnlyReply(ans)
			return "", capErr
		}
		frameJPEG = obs.EncodedJPEG
	}
	callCtx, callCancel := context.WithTimeout(ctx, 30*time.Second)
	defer callCancel()
	var secrets config.SecretReader
	if a.Core != nil {
		secrets = a.Core.secrets
	}
	ans, err := a.runReadOnlyVisionQAWithCLIFallback(callCtx, cfg, secrets, frameJPEG, text, lang)
	if err != nil {
		return "", err
	}
	a.postReadOnlyReply(ans)
	return "cli-bridge-ro", nil
}

func (a *DesktopApp) runParallelScreenQA(parent context.Context, text string) {
	if a == nil || a.parallelQA == nil || strings.TrimSpace(text) == "" {
		return
	}
	if parent == nil {
		parent = a.sessionScopedContext()
	}
	startEp := uint64(0)
	if a.Epochs != nil {
		startEp = a.Epochs.Current()
	}
	ans, gen, started, err := a.parallelQA.RunWithGen(parent, func(qaCtx context.Context) (string, error) {
		if a.parallelQARunner != nil {
			return a.parallelQARunner(qaCtx, text)
		}
		if a.Core == nil {
			return "", errors.New("parallel qa: session core unavailable")
		}
		obs, capErr := a.Core.CaptureCleanObservation(qaCtx)
		if capErr != nil {
			if errors.Is(capErr, privacy.ErrCaptureBlockedSensitive) || errors.Is(capErr, privacy.ErrSelfPollutedCapture) {
				return circleAskLabel(a.currentLangSnapshot(), "privacy_blocked"), nil
			}
			return "", capErr
		}
		if qaCtx.Err() != nil {
			return "", qaCtx.Err()
		}
		callCtx, callCancel := context.WithTimeout(qaCtx, 12*time.Second)
		defer callCancel()
		return a.runReadOnlyVisionQAWithCLIFallback(
			callCtx,
			a.Core.Config(),
			a.Core.secrets,
			obs.EncodedJPEG,
			text,
			a.currentLangSnapshot(),
		)
	})
	if !started || err != nil || strings.TrimSpace(ans) == "" {
		if err != nil && !errors.Is(err, context.Canceled) && a.Logger != nil {
			a.Logger.Warn("parallel read-only screen QA failed", "err", err)
		}
		return
	}
	finalAns := strings.TrimSpace(ans)
	if a.Dispatcher != nil && a.QuickInput != nil && a.QuickInput.ParallelQAText != nil {
		a.Dispatcher.Post(WindowRoleQuickInput, func() {
			if a.QuickInput == nil || a.QuickInput.ParallelQAText == nil {
				return
			}
			if a.parallelQA == nil || !a.parallelQA.IsCurrent(gen) {
				return
			}
			if a.Epochs != nil && startEp != 0 && a.Epochs.Current() != startEp {
				return
			}
			a.QuickInput.ParallelQAText.Set(finalAns)
		})
	}
}

func (a *DesktopApp) triggerSpeculativePrefill(partial string) {
	if a == nil || a.specObsCache == nil {
		return
	}
	if a.Core != nil && a.Core.IsPrivacyPaused() {
		a.cancelSpeculativePrefill()
		return
	}
	if a.isExecTaskActiveOrSubmitting() {
		return
	}
	now := time.Now()
	if !a.specObsCache.ShouldTriggerPartial(partial, now) {
		return
	}
	captureFn := a.specObsCaptureFn
	prefillFn := a.specModelPrefillFn
	ep := uint64(0)
	if a.Epochs != nil {
		ep = a.Epochs.Current()
	}
	myGen := a.specPrefillGen.Load()
	baseCtx, baseCancel := context.WithCancel(context.Background())
	a.specPrefillMu.Lock()
	if a.specPrefillGen.Load() != myGen {
		a.specPrefillMu.Unlock()
		baseCancel()
		return
	}
	prevCancel := a.specPrefillCancel
	a.specPrefillCancel = baseCancel
	a.specPrefillMu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	go func() {
		defer baseCancel()
		ctx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		defer cancel()
		var (
			obs domain.ObservationSnapshot
			els []observe.UIElement
			err error
		)
		if captureFn != nil {
			obs, els, err = captureFn(ctx)
		} else if a.Core != nil {
			obs, err = a.Core.CaptureCleanObservation(ctx)
		} else {
			return
		}
		if err != nil || ctx.Err() != nil || baseCtx.Err() != nil {
			return
		}
		if a.specPrefillGen.Load() != myGen || (a.Core != nil && a.Core.IsPrivacyPaused()) {
			return
		}
		if a.Epochs != nil && ep != 0 && a.Epochs.Current() != ep {
			return
		}
		if obs.SelfPolluted || len(obs.SensitiveRects) > 0 ||
			obs.ActiveWindow.SensitiveApp || obs.ActiveWindow.IsSecureInput ||
			domain.IsOSLockscreenWindow(obs.ActiveWindow) {
			a.specObsCache.Invalidate()
			if a.specModelCache != nil {
				a.specModelCache.Cancel()
			}
			a.specWinMu.Lock()
			a.specLastWinID = ""
			a.specWinMu.Unlock()
			return
		}
		winID := strings.TrimSpace(obs.ActiveWindow.WindowID)
		a.specWinMu.Lock()
		prevWinID := a.specLastWinID
		a.specLastWinID = winID
		a.specWinMu.Unlock()
		if prevWinID != "" && winID != "" && prevWinID != winID && a.specModelCache != nil {
			a.specModelCache.Cancel()
		}
		if a.specPrefillGen.Load() != myGen || (a.Core != nil && a.Core.IsPrivacyPaused()) {
			return
		}
		if !a.specObsCache.Store(obs, els, now) {
			return
		}
		if a.specModelCache == nil || a.isExecModeActive() {
			return
		}
		cfg := config.DefaultConfig()
		if a.Core != nil {
			cfg = a.Core.Config()
		}
		if !ShouldAllowModelPrefillForConfig(cfg) {
			return
		}
		if prefillFn == nil {
			if a.Core == nil || !hasReadOnlyQAScreenConsentForConfig(cfg, a.Core.secrets) {
				return
			}
		}
		if a.specPrefillGen.Load() != myGen || (a.Core != nil && a.Core.IsPrivacyPaused()) || baseCtx.Err() != nil {
			return
		}
		mCtx, gen := a.specModelCache.Begin(baseCtx, partial, winID, obs.DisplayRevision, now)
		callCtx, callCancel := context.WithTimeout(mCtx, 2500*time.Millisecond)
		defer callCancel()
		var (
			ans  string
			mErr error
		)
		if prefillFn != nil {
			ans, mErr = prefillFn(callCtx, partial, obs, els)
		} else {
			ans, mErr = RunReadOnlyScreenVisionQA(
				callCtx,
				cfg,
				a.Core.secrets,
				obs.EncodedJPEG,
				partial,
				a.currentLangSnapshot(),
				nil,
			)
		}
		if mErr != nil || callCtx.Err() != nil || mCtx.Err() != nil || baseCtx.Err() != nil {
			return
		}
		if a.specPrefillGen.Load() != myGen || (a.Core != nil && a.Core.IsPrivacyPaused()) {
			return
		}
		a.specModelCache.Store(gen, ans, time.Now())
	}()
}

func (a *DesktopApp) tryConsumeSpeculativeModelReply(ctx context.Context, final string, now time.Time) (string, bool) {
	if a == nil || a.specModelCache == nil {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.Core != nil {
		if a.Core.IsPrivacyPaused() {
			a.specModelCache.Cancel()
			return "", false
		}
		if !hasReadOnlyQAScreenConsentForConfig(a.Core.Config(), a.Core.secrets) {
			a.specModelCache.Cancel()
			return "", false
		}
	}
	a.specWinMu.Lock()
	winID := a.specLastWinID
	a.specWinMu.Unlock()
	var dispRev uint64
	if a.Core != nil {
		a.Core.opMu.Lock()
		observer := a.Core.observer
		prevWinID := strings.TrimSpace(a.Core.prevTargetWin.WindowID)
		a.Core.opMu.Unlock()
		if a.Core.overlays != nil {
			dispRev, _ = a.Core.overlays.CurrentRevisions()
		}
		if observer != nil {
			if obsRev := observer.DisplayRevision(); obsRev > dispRev {
				dispRev = obsRev
			}
			if aw, ok := observer.(interface {
				ActiveWindow(context.Context, int) (domain.WindowIdentity, error)
			}); ok {
				if win, err := aw.ActiveWindow(ctx, os.Getpid()); err == nil {
					if win.SensitiveApp || win.IsSecureInput || domain.IsOSLockscreenWindow(win) {
						a.specModelCache.Cancel()
						return "", false
					}
					winID = strings.TrimSpace(win.WindowID)
				}
			}
		} else if prevWinID != "" {
			winID = prevWinID
		}
	}
	if winID == "" {
		return "", false
	}
	return a.specModelCache.ConsumeIfReusable(final, winID, dispRev, now)
}
