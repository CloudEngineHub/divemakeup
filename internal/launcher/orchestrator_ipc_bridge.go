package launcher

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/broker"
	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/classic"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/runtimehost"
	"github.com/web-casa/divemakeup/internal/store"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

// ProvisionControlUITicket registers a verified RoleUI process instance on the launcher control server
// and writes an exclusive 0600 one-shot ticket file with a 30s server-side TTL.
func (o *Orchestrator) ProvisionControlUITicket(pid int, uiBinary string) (string, error) {
	if pid <= 0 {
		return "", errors.New("launcher: valid UI pid required")
	}
	if strings.TrimSpace(uiBinary) == "" {
		uiBinary = o.launcherExePath()
	}
	if resolved, err := filepath.EvalSymlinks(uiBinary); err == nil && resolved != "" {
		uiBinary = filepath.Clean(resolved)
	}
	principalID := fmt.Sprintf("ui-ctrl-%d", o.uiPrincipalSeq.Add(1))
	secret, err := o.controlAuth.RegisterPrincipalWithTTL(principalID, domain.RoleUI, ipc.PeerIdentity{
		PID:        pid,
		BinaryPath: uiBinary,
	}, ipc.DefaultTicketTTL)
	if err != nil {
		return "", err
	}
	defer clear(secret)

	tPath := filepath.Join(o.runtimeDir, fmt.Sprintf("ctrl-%d.ticket", o.ticketSeq.Add(1)))
	if err := ipc.WriteTicketFileExclusive(tPath, ipc.Ticket{
		PrincipalID:     principalID,
		Role:            domain.RoleUI,
		SocketPath:      o.controlSocket,
		SecretHex:       hex.EncodeToString(secret),
		ExpiresAtUnixMs: time.Now().Add(ipc.DefaultTicketTTL).UTC().UnixMilli(),
	}); err != nil {
		o.controlAuth.RevokePrincipal(principalID)
		return "", err
	}
	return tPath, nil
}

// handleControlIPC serves dive-launcher's local AF_UNIX control socket strictly for verified RoleUI.
func (o *Orchestrator) handleControlIPC(ctx context.Context, vp ipc.VerifiedPrincipal, msgType string, payload []byte) (any, error) {
	if vp.Role != domain.RoleUI {
		return nil, ipc.ErrForbiddenRole
	}
	switch msgType {
	case ipc.MsgBrokerStatus:
		o.mu.Lock()
		mode := o.mode
		sess := o.activeSession
		o.mu.Unlock()
		return ipc.BrokerStatusResponse{
			SessionID:     sess,
			ApprovalReady: mode == "controlled_exec",
		}, nil

	case ipc.MsgUserIntent:
		var req ipc.UserIntentRequest
		if len(payload) > 0 {
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("launcher: decode user intent: %w", err)
			}
		}
		switch req.Action {
		case "status":
			o.mu.Lock()
			mode := o.mode
			if mode == "tutor" && o.autoStarting {
				mode = "starting"
			}
			appPID := o.approvalPIDLocked()
			hb := o.hostedBroker
			hbActive := hb != nil && hb.Broker() != nil && !hb.Broker().IsDraining()
			ready := hbActive && mode == "controlled_exec"
			tier := o.approvalTier
			if (mode == "starting" || o.autoStarting) && o.pendingTier != "" {
				tier = o.pendingTier
			}
			if tier == "" {
				tier = string(config.ApprovalPolicyStandard)
			}
			lastErrCode := o.lastErrCode
			detail := o.lastErr
			o.mu.Unlock()
			var brokerTicketPath string
			var (
				winLockEnabled bool
				lockedWinID    string
				lockedAppLabel string
			)
			if mode == "controlled_exec" && ready && hbActive {
				wl := hb.Broker().WindowLock()
				winLockEnabled, lockedWinID, lockedAppLabel = wl.Enabled, wl.WindowID, wl.AppLabel
			}
			if req.WantBrokerTicket && mode == "controlled_exec" {
				if !hbActive {
					return nil, errors.New("launcher: execution plane is stopping or draining")
				}
				uiProv, err := hb.ProvisionPeer(ctx, domain.RoleUI, vp.Peer.PID, vp.Peer.BinaryPath)
				if err != nil {
					return nil, fmt.Errorf("launcher: provision RoleUI broker read ticket: %w", err)
				}
				brokerTicketPath = uiProv.TicketPath
			}
			var sttStatus *ipc.LocalSTTStatusPayload
			if o.localSTT != nil {
				st := o.localSTT.StatusPayload()
				sttStatus = &st
			}
			return ipc.UserIntentResponse{
				Mode:              mode,
				LauncherExePath:   o.launcherExePath(),
				BrokerTicketPath:  brokerTicketPath,
				ApprovalPID:       appPID,
				BrokerReady:       ready,
				ApprovalTier:      tier,
				WindowLockEnabled: winLockEnabled,
				LockedWindowID:    lockedWinID,
				LockedAppLabel:    lockedAppLabel,
				LastErrorCode:     lastErrCode,
				Detail:            detail,
				LocalSTT:          sttStatus,
			}, nil

		case "enable_execution":
			if !req.ConsentAcknowledged {
				return nil, errors.New("launcher: explicit user consent required")
			}
			var (
				st  ExecutionStatus
				err error
			)
			if strings.TrimSpace(req.ApprovalTier) != "" {
				st, err = o.EnableExecutionWithTier(ctx, true, req.ApprovalTier)
			} else {
				st, err = o.EnableExecution(ctx, true)
			}
			if err != nil {
				return nil, err
			}
			hb := o.HostedBroker()
			if hb == nil || hb.Broker() == nil || hb.Broker().IsDraining() {
				_ = o.DisableExecution(context.Background(), "broker host missing or draining after enable")
				return nil, errors.New("launcher: execution plane is stopping or draining")
			}
			// Provision a strictly read-only RoleUI broker ticket for the caller's exact verified OS peer!
			uiProv, err := hb.ProvisionPeer(ctx, domain.RoleUI, vp.Peer.PID, vp.Peer.BinaryPath)
			if err != nil {
				_ = o.DisableExecution(context.Background(), "RoleUI broker ticket provisioning failed")
				return nil, fmt.Errorf("launcher: provision RoleUI broker read ticket: %w", err)
			}
			return ipc.UserIntentResponse{
				Mode:             st.Mode,
				BrokerTicketPath: uiProv.TicketPath,
				ApprovalPID:      st.ApprovalPID,
				BrokerReady:      st.BrokerReady,
				ApprovalTier:     st.ApprovalTier,
			}, nil

		case "set_approval_tier":
			if buildflags.DisableControlledExecution {
				return nil, errors.New("launcher: controlled execution is disabled on this build")
			}
			tier, err := normalizeExecApprovalTier(req.ApprovalTier)
			if err != nil {
				return nil, err
			}
			o.tierMu.Lock()
			defer o.tierMu.Unlock()

			o.mu.Lock()
			mode := o.mode
			autoStarting := o.autoStarting
			appPID := o.approvalPIDLocked()
			hb := o.hostedBroker
			ready := hb != nil && mode == "controlled_exec"
			if ready {
				o.mu.Unlock()
				confirmedTier, swErr := o.setLiveBrokerTier(ctx, hb, tier)
				if swErr != nil {
					return nil, swErr
				}
				return ipc.UserIntentResponse{
					Mode:         mode,
					ApprovalPID:  appPID,
					BrokerReady:  true,
					ApprovalTier: confirmedTier,
				}, nil
			}
			if mode == "starting" || autoStarting {
				o.pendingTier = tier
				o.mu.Unlock()
				return ipc.UserIntentResponse{
					Mode:         "starting",
					ApprovalPID:  appPID,
					BrokerReady:  false,
					ApprovalTier: tier,
				}, nil
			}
			if mode == "stopping" {
				o.mu.Unlock()
				return nil, errors.New("launcher: cannot change approval tier while execution plane is stopping")
			}
			o.approvalTier = tier
			o.mu.Unlock()
			return ipc.UserIntentResponse{
				Mode:         mode,
				ApprovalPID:  appPID,
				BrokerReady:  false,
				ApprovalTier: tier,
			}, nil

		case "set_window_lock":
			if buildflags.DisableControlledExecution {
				return nil, errors.New("launcher: controlled execution is disabled on this build")
			}
			o.mu.Lock()
			mode := o.mode
			appPID := o.approvalPIDLocked()
			hb := o.hostedBroker
			tier := o.approvalTier
			ready := hb != nil && mode == "controlled_exec"
			o.mu.Unlock()
			if !ready {
				return nil, errors.New("launcher: controlled execution broker is not active")
			}
			if tier == "" {
				tier = string(config.ApprovalPolicyStandard)
			}
			lockResp, callErr := hb.Broker().SetWindowLock(ctx, req.WindowLockEnabled)
			if callErr != nil {
				return nil, fmt.Errorf("launcher: update broker window lock: %w", callErr)
			}
			return ipc.UserIntentResponse{
				Mode:              mode,
				ApprovalPID:       appPID,
				BrokerReady:       true,
				ApprovalTier:      tier,
				WindowLockEnabled: lockResp.WindowLockEnabled,
				LockedWindowID:    lockResp.LockedWindowID,
				LockedAppLabel:    lockResp.LockedAppLabel,
			}, nil

		case "open_os_execution_settings":
			if buildflags.DisableControlledExecution {
				return nil, errors.New("launcher: controlled execution is disabled on this build")
			}
			uri, err := resolveOSExecutionSettingsURI(runtime.GOOS, req.Target)
			if err != nil {
				return nil, err
			}
			switch runtime.GOOS {
			case "darwin":
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := exec.CommandContext(rctx, "/usr/bin/open", uri).Run(); err != nil {
					return nil, fmt.Errorf("launcher: open OS execution settings failed: %w", err)
				}
				return ipc.UserIntentResponse{
					Mode:   o.currentMode(),
					Detail: "opened OS execution settings",
				}, nil
			case "windows":
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := openWindowsSettingsURI(rctx, uri); err != nil {
					return nil, err
				}
				return ipc.UserIntentResponse{
					Mode:   o.currentMode(),
					Detail: "opened OS execution settings",
				}, nil
			default:
				return ipc.UserIntentResponse{
					Mode:   o.currentMode(),
					Detail: "open_os_execution_settings is only available on macOS and Windows",
				}, nil
			}

		case "prune_completed_checkpoints":
			removed, err := o.pruneCompletedCheckpoints(ctx)
			if err != nil {
				return nil, err
			}
			o.mu.Lock()
			mode := o.mode
			appPID := o.approvalPIDLocked()
			ready := o.hostedBroker != nil && mode == "controlled_exec"
			o.mu.Unlock()
			detail := "clean (0 checkpoints pruned)"
			if removed > 0 {
				detail = fmt.Sprintf("pruned %d checkpoints", removed)
			}
			return ipc.UserIntentResponse{
				Mode:        mode,
				ApprovalPID: appPID,
				BrokerReady: ready,
				Detail:      detail,
			}, nil

		case "disable_execution":
			if err := o.DisableExecution(ctx, "user switched to read-only tutor mode"); err != nil {
				// Codex P1-24: Propagate disable/cleanup failure as an IPC error instead of masking as Tutor success!
				return nil, err
			}
			return ipc.UserIntentResponse{
				Mode:        "tutor",
				BrokerReady: false,
			}, nil

		case "emergency_stop":
			o.mu.Lock()
			hb := o.hostedBroker
			mode := o.mode
			appPID := o.approvalPIDLocked()
			activeJob := o.activeExecJob
			o.mu.Unlock()
			// Revoke the in-process SafetyBroker immediately without waiting for task cancellation.
			if activeJob != nil {
				go o.cancelExecJobProcess(activeJob, "emergency stop")
			}
			if hb == nil {
				return ipc.UserIntentResponse{
					Mode:        mode,
					ApprovalPID: appPID,
					BrokerReady: false,
					Detail:      "no active broker",
				}, nil
			}
			if hb.Broker() == nil || hb.Broker().IsDraining() {
				return nil, errors.New("launcher: execution plane is stopping or draining")
			}
			hb.Broker().ClearWindowLock()
			timing := hb.Broker().HandleTakeover(domain.RevokeEscTerminate, "UI emergency stop relayed by dive-launcher")
			if timing.CleanupErr != nil {
				return nil, fmt.Errorf("launcher: emergency stop ledger cleanup failed: %w", timing.CleanupErr)
			}
			return ipc.UserIntentResponse{
				Mode:        mode,
				ApprovalPID: appPID,
				BrokerReady: true,
				Detail:      fmt.Sprintf("revoked epoch %d -> %d", timing.OldEpoch, timing.NewEpoch),
			}, nil

		case "run_exec_task":
			return o.handleRunExecTask(vp, req)

		case "resume_exec_task":
			return o.handleResumeExecTask(vp, req)

		case "exec_task_status":
			return o.handleExecTaskStatus(vp, req)

		case "cancel_exec_task":
			return o.handleCancelExecTask(vp, req)

		case "local_llm_status":
			st := o.localLLM.Status()
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalLLM: &st}, nil

		case "local_llm_download":
			st, err := o.localLLM.StartDownload(req.ModelID, req.UseMirror)
			if err != nil {
				return nil, err
			}
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalLLM: &st}, nil

		case "local_llm_cancel":
			st := o.localLLM.CancelDownload()
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalLLM: &st}, nil

		case "local_llm_start":
			st, err := o.localLLM.Start(ctx, req.ModelID, req.CustomGGUFPath, req.CustomMMProjPath, config.LocalAccelerator(req.Accelerator), req.Port, req.ContextSize)
			if err != nil {
				return nil, err
			}
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalLLM: &st}, nil

		case "local_llm_stop":
			if err := o.localLLM.Stop(ctx); err != nil {
				return nil, err
			}
			st := o.localLLM.Status()
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalLLM: &st}, nil

		case "local_stt_download":
			if o.localSTT == nil {
				return nil, errors.New("launcher: local STT manager unavailable")
			}
			st, err := o.localSTT.StartDownload(req.STTModelID)
			if err != nil {
				return nil, err
			}
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalSTT: &st}, nil

		case "local_stt_cancel_download":
			if o.localSTT == nil {
				return nil, errors.New("launcher: local STT manager unavailable")
			}
			st := o.localSTT.CancelDownload()
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalSTT: &st}, nil

		case "local_stt_start":
			if o.localSTT == nil {
				return nil, errors.New("launcher: local STT manager unavailable")
			}
			st, err := o.localSTT.Start(ctx, req.STTModelID)
			if err != nil {
				return nil, err
			}
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalSTT: &st}, nil

		case "local_stt_stop":
			if o.localSTT == nil {
				return nil, errors.New("launcher: local STT manager unavailable")
			}
			if err := o.localSTT.Stop(ctx); err != nil {
				return nil, err
			}
			st := o.localSTT.StatusPayload()
			return ipc.UserIntentResponse{Mode: o.currentMode(), LocalSTT: &st}, nil

		case "undo_last_action":
			o.mu.Lock()
			mode := o.mode
			appPID := o.approvalPIDLocked()
			hb := o.hostedBroker
			tier := o.approvalTier
			ready := hb != nil && mode == "controlled_exec"
			o.mu.Unlock()
			if !ready {
				return ipc.UserIntentResponse{
					Mode:         mode,
					ApprovalPID:  appPID,
					BrokerReady:  false,
					ApprovalTier: tier,
					UndoResult: &ipc.UndoActionResponse{
						Status: "empty",
						Detail: "controlled execution is not active",
					},
				}, nil
			}
			undoResp := hb.Broker().UndoLastAction(ctx)
			return ipc.UserIntentResponse{
				Mode:         mode,
				ApprovalPID:  appPID,
				BrokerReady:  true,
				ApprovalTier: tier,
				UndoResult:   &undoResp,
			}, nil

		case "reset_macos_tcc_permission":
			var service string
			switch strings.ToLower(strings.TrimSpace(req.Target)) {
			case "accessibility":
				service = "Accessibility"
			case "screen_recording":
				service = "ScreenCapture"
			default:
				return nil, fmt.Errorf("launcher: unsupported macOS TCC reset target %q", req.Target)
			}
			if runtime.GOOS != "darwin" {
				return ipc.UserIntentResponse{
					Mode:   o.currentMode(),
					Detail: "reset_macos_tcc_permission is only available on macOS",
				}, nil
			}
			args := []string{"reset", service, "com.webcasa.divemakeup"}
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			runner := o.tccResetRunner
			if runner == nil {
				runner = func(c context.Context, a []string) error {
					return exec.CommandContext(c, "/usr/bin/tccutil", a...).Run()
				}
			}
			if err := runner(rctx, args); err != nil {
				return nil, fmt.Errorf("launcher: reset macOS TCC permission %s failed: %w", service, err)
			}
			return ipc.UserIntentResponse{
				Mode:   o.currentMode(),
				Detail: "reset macOS TCC permission: " + service,
			}, nil

		case "practice_approval":
			return ipc.UserIntentResponse{
				Mode:   o.currentMode(),
				Detail: "practice_approval_ready",
			}, nil

		case "insert_text_at_cursor":
			return o.handleInsertTextAtCursor(ctx, req)

		case "openrouter_pkce_start":
			st, err := o.pkce.Start(o.secretStore())
			if err != nil {
				return ipc.UserIntentResponse{Mode: o.currentMode(), PKCE: &st}, nil
			}
			return ipc.UserIntentResponse{Mode: o.currentMode(), PKCE: &st}, nil

		case "openrouter_pkce_poll":
			st := o.pkce.Poll()
			return ipc.UserIntentResponse{Mode: o.currentMode(), PKCE: &st}, nil

		case "openrouter_pkce_cancel":
			st := o.pkce.Cancel()
			return ipc.UserIntentResponse{Mode: o.currentMode(), PKCE: &st}, nil

		case "reveal_app_in_finder":
			return o.handleRevealAppInFinder(ctx)

		default:
			return nil, fmt.Errorf("launcher: unknown user intent action %q", req.Action)
		}

	case ipc.MsgCLIBridge:
		return o.handleCLIBridge(ctx, payload)

	default:
		return nil, ipc.ErrForbiddenRole
	}
}

func (o *Orchestrator) handleControlUIDisconnect(principalID string) {
	o.mu.Lock()
	active := o.activeExecJob
	shouldCancel := active != nil && active.ownerID == principalID
	logger := o.logger
	o.mu.Unlock()
	if !shouldCancel {
		return
	}
	if logger != nil {
		logger.Warn("RoleUI control connection disconnected while execution task active; stopping child with bounded grace",
			"principal_id", principalID, "job_id", active.jobID)
	}
	go o.cancelExecJobProcessWithGrace(active, "RoleUI control connection disconnected", defaultChildStopGrace)
}

func (o *Orchestrator) cancelActiveExecJobOnHardTakeover(reason domain.RevocationReason, detail string) {
	summary := "Task cancelled by human takeover"
	if reason == domain.RevokeEscPause || reason == domain.RevokeEscTerminate {
		summary = "Task cancelled by Esc"
	}
	o.mu.Lock()
	job := o.activeExecJob
	if job != nil {
		job.markCancelled()
		if o.lastExecTask.jobID == job.jobID &&
			(o.lastExecTask.state == "running" || o.lastExecTask.state == "awaiting_approval") {
			o.lastExecTask.state = "cancelled"
			o.lastExecTask.stage = ""
			o.lastExecTask.canResume = false
			o.lastExecTask.resumableTaskID = ""
			o.lastExecTask.summary = summary
			o.lastExecTask.detail = sanitizeLauncherText(detail, 240)
			o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
		}
	}
	o.mu.Unlock()
}

func (o *Orchestrator) cancelExecJobProcess(job *activeExecJob, reason string) {
	o.cancelExecJobProcessWithGrace(job, reason, defaultChildStopGrace)
}

func (o *Orchestrator) cancelExecJobProcessWithGrace(job *activeExecJob, reason string, _ time.Duration) {
	o.mu.Lock()
	job.markCancelled()
	if o.lastExecTask.jobID == job.jobID &&
		(o.lastExecTask.state == "running" || o.lastExecTask.state == "awaiting_approval") {
		o.lastExecTask.state = "cancelled"
		o.lastExecTask.stage = ""
		o.lastExecTask.canResume = false
		o.lastExecTask.resumableTaskID = ""
		o.lastExecTask.summary = "Cancelling task"
		o.lastExecTask.detail = sanitizeLauncherText(reason, 240)
		o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
	}
	o.mu.Unlock()
}

func (o *Orchestrator) handleRunExecTask(vp ipc.VerifiedPrincipal, req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
	if buildflags.DisableControlledExecution {
		return ipc.UserIntentResponse{}, errors.New("launcher: controlled execution is disabled on this build")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return ipc.UserIntentResponse{}, errors.New("launcher: execution task prompt is required")
	}
	if len(prompt) > maxExecTaskPromptBytes {
		return ipc.UserIntentResponse{}, fmt.Errorf("launcher: execution task prompt exceeds %d bytes", maxExecTaskPromptBytes)
	}
	shareMode, displayIDs, maxSteps, err := normalizeExecTaskParams(req.ShareMode, req.DisplayIDs, req.MaxSteps)
	if err != nil {
		return ipc.UserIntentResponse{}, err
	}
	var (
		hasPointer bool
		pointerX   float64
		pointerY   float64
	)
	if req.HasPointer && !math.IsNaN(req.PointerX) && !math.IsInf(req.PointerX, 0) &&
		!math.IsNaN(req.PointerY) && !math.IsInf(req.PointerY, 0) {
		hasPointer = true
		pointerX = req.PointerX
		pointerY = req.PointerY
	}
	var redInk *domain.RedInkAnnotation
	if req.RedInk != nil {
		if err := req.RedInk.Validate(); err != nil {
			return ipc.UserIntentResponse{}, fmt.Errorf("launcher: invalid red_ink annotation: %s", sanitizeLauncherText(err.Error(), 160))
		}
		cp := req.RedInk.Clone()
		redInk = &cp
	}

	suffix, err := randHex12()
	if err != nil {
		return ipc.UserIntentResponse{}, fmt.Errorf("launcher: generate task ID: %w", err)
	}
	jobID := "job-" + suffix[:12]
	taskID := "task-" + suffix[12:]
	nowMs := time.Now().UTC().UnixMilli()

	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: orchestrator closed")
	}
	if o.mode != "controlled_exec" || o.hostedBroker == nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: controlled_exec mode must be active before running execution tasks")
	}
	if o.activeExecJob != nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: another execution task is already running")
	}
	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &activeExecJob{
		jobID:    jobID,
		ownerID:  vp.PrincipalID,
		gen:      o.transitionGen,
		cancelFn: jobCancel,
		cancelCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	uiPID := o.uiPID
	appPID := o.approvalPIDLocked()
	o.activeExecJob = job
	o.lastExecTask = execTaskSnapshot{
		taskID:          taskID,
		jobID:           jobID,
		ownerID:         vp.PrincipalID,
		state:           "running",
		stage:           "planning",
		stepCount:       0,
		maxSteps:        maxSteps,
		summary:         "Starting task",
		updatedAtUnixMs: nowMs,
	}
	snap := o.lastExecTask.toPayload()
	o.mu.Unlock()

	go o.runExecTaskAsync(jobCtx, job, execTaskLaunchParams{
		taskID:     taskID,
		prompt:     prompt,
		shareMode:  shareMode,
		displayIDs: displayIDs,
		maxSteps:   maxSteps,
		uiPID:      uiPID,
		appPID:     appPID,
		hasPointer: hasPointer,
		pointerX:   pointerX,
		pointerY:   pointerY,
		redInk:     redInk,
	})

	return ipc.UserIntentResponse{
		Mode:        "controlled_exec",
		ApprovalPID: appPID,
		BrokerReady: true,
		ExecTask:    snap,
	}, nil
}

func (o *Orchestrator) handleResumeExecTask(vp ipc.VerifiedPrincipal, req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
	if buildflags.DisableControlledExecution {
		return ipc.UserIntentResponse{}, errors.New("launcher: controlled execution is disabled on this build")
	}
	resumeTaskID := strings.TrimSpace(req.ResumeTaskID)
	if !isSafeExecTaskID(resumeTaskID) {
		return ipc.UserIntentResponse{}, errors.New("launcher: invalid resume task id")
	}
	followupPrompt := strings.TrimSpace(req.Prompt)
	if len(followupPrompt) > maxExecTaskPromptBytes {
		return ipc.UserIntentResponse{}, fmt.Errorf("launcher: execution task prompt exceeds %d bytes", maxExecTaskPromptBytes)
	}
	maxSteps := clampExecMaxSteps(req.MaxSteps)

	// Quick pre-check before touching checkpoint file on disk.
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: orchestrator closed")
	}
	if o.mode != "controlled_exec" || o.hostedBroker == nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: controlled_exec mode must be active before resuming execution tasks")
	}
	if o.activeExecJob != nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: another execution task is already running")
	}
	if o.lastExecTask.taskID == resumeTaskID && o.lastExecTask.ownerID != "" && o.lastExecTask.ownerID != vp.PrincipalID {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
	}
	o.mu.Unlock()

	cpPath, cp, meta, err := o.loadAndValidateExecCheckpoint(resumeTaskID)
	if err != nil {
		return ipc.UserIntentResponse{}, err
	}
	// Authoritative principal check strictly from sidecar metadata (survives lastExecTask overwrites and restarts).
	if meta.OwnerPrincipalID != vp.PrincipalID {
		return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
	}

	shareMode, displayIDs, err := resolveResumeShareScope(meta, req.ShareMode, req.DisplayIDs)
	if err != nil {
		return ipc.UserIntentResponse{}, err
	}

	// Keep bootstrap prompt concise (<= 2048 UTF-8 bytes) and send bounded followup separately (<= 4096 runes)
	// so large follow-up prompts are never duplicated past the 128 KiB stdin bootstrap cap.
	bootBasePrompt := truncateUTF8Bytes(cp.effectivePrompt(), maxResumeBootPromptBytes)
	boundedFollowup := truncateRunes(followupPrompt, maxResumeFollowupPromptRunes)

	var jobID, runTaskID string
	for i := 0; i < 4; i++ {
		suffix, err := randHex12()
		if err != nil {
			return ipc.UserIntentResponse{}, fmt.Errorf("launcher: generate task ID: %w", err)
		}
		jobID = "job-" + suffix[:12]
		runTaskID = "task-" + suffix[12:]
		if runTaskID != resumeTaskID {
			break
		}
	}
	if runTaskID == "" || runTaskID == resumeTaskID || !isSafeExecTaskID(runTaskID) {
		return ipc.UserIntentResponse{}, errors.New("launcher: failed to allocate unique resume task ID")
	}
	nowMs := time.Now().UTC().UnixMilli()

	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: orchestrator closed")
	}
	if o.mode != "controlled_exec" || o.hostedBroker == nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: controlled_exec mode must be active before resuming execution tasks")
	}
	if o.activeExecJob != nil {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: another execution task is already running")
	}
	if o.lastExecTask.taskID == resumeTaskID && o.lastExecTask.ownerID != "" && o.lastExecTask.ownerID != vp.PrincipalID {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
	}
	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &activeExecJob{
		jobID:              jobID,
		ownerID:            vp.PrincipalID,
		sourceResumeTaskID: resumeTaskID,
		gen:                o.transitionGen,
		cancelFn:           jobCancel,
		cancelCh:           make(chan struct{}),
		done:               make(chan struct{}),
	}
	uiPID := o.uiPID
	appPID := o.approvalPIDLocked()
	o.activeExecJob = job
	o.lastExecTask = execTaskSnapshot{
		taskID:          runTaskID,
		jobID:           jobID,
		ownerID:         vp.PrincipalID,
		state:           "running",
		stage:           "planning",
		stepCount:       0,
		maxSteps:        maxSteps,
		summary:         "Resuming task",
		updatedAtUnixMs: nowMs,
	}
	snap := o.lastExecTask.toPayload()
	o.mu.Unlock()

	go o.runExecTaskAsync(jobCtx, job, execTaskLaunchParams{
		taskID:               runTaskID,
		sourceResumeTaskID:   resumeTaskID,
		baseStepSeq:          meta.BaseStepSeq,
		prompt:               bootBasePrompt,
		followupPrompt:       boundedFollowup,
		resumeCheckpointPath: cpPath,
		shareMode:            shareMode,
		displayIDs:           displayIDs,
		maxSteps:             maxSteps,
		uiPID:                uiPID,
		appPID:               appPID,
	})

	return ipc.UserIntentResponse{
		Mode:        "controlled_exec",
		ApprovalPID: appPID,
		BrokerReady: true,
		ExecTask:    snap,
	}, nil
}

func (o *Orchestrator) handleExecTaskStatus(vp ipc.VerifiedPrincipal, req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
	reqJobID := strings.TrimSpace(req.JobID)
	o.mu.Lock()
	mode := o.mode
	appPID := o.approvalPIDLocked()
	ready := o.hostedBroker != nil && mode == "controlled_exec"
	last := o.lastExecTask
	o.mu.Unlock()

	if last.jobID == "" {
		if reqJobID != "" {
			return ipc.UserIntentResponse{}, errors.New("launcher: execution task job not found")
		}
		return ipc.UserIntentResponse{
			Mode:        mode,
			ApprovalPID: appPID,
			BrokerReady: ready,
			ExecTask:    &ipc.ExecTaskStatusPayload{State: "idle"},
		}, nil
	}
	if last.ownerID != vp.PrincipalID {
		return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
	}
	if reqJobID != "" && last.jobID != reqJobID {
		return ipc.UserIntentResponse{}, errors.New("launcher: execution task job not found")
	}
	return ipc.UserIntentResponse{
		Mode:        mode,
		ApprovalPID: appPID,
		BrokerReady: ready,
		ExecTask:    last.toPayload(),
	}, nil
}

func (o *Orchestrator) handleCancelExecTask(vp ipc.VerifiedPrincipal, req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
	reqJobID := strings.TrimSpace(req.JobID)
	o.mu.Lock()
	mode := o.mode
	appPID := o.approvalPIDLocked()
	ready := o.hostedBroker != nil && mode == "controlled_exec"
	active := o.activeExecJob
	last := o.lastExecTask
	if active == nil {
		o.mu.Unlock()
		if last.jobID == "" {
			if reqJobID != "" {
				return ipc.UserIntentResponse{}, errors.New("launcher: execution task job not found")
			}
			return ipc.UserIntentResponse{
				Mode:        mode,
				ApprovalPID: appPID,
				BrokerReady: ready,
				ExecTask:    &ipc.ExecTaskStatusPayload{State: "idle"},
			}, nil
		}
		if last.ownerID != vp.PrincipalID {
			return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
		}
		if reqJobID != "" && last.jobID != reqJobID {
			return ipc.UserIntentResponse{}, errors.New("launcher: execution task job not found")
		}
		return ipc.UserIntentResponse{
			Mode:        mode,
			ApprovalPID: appPID,
			BrokerReady: ready,
			ExecTask:    last.toPayload(),
		}, nil
	}
	if active.ownerID != vp.PrincipalID {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, ipc.ErrForbiddenRole
	}
	if reqJobID != "" && reqJobID != active.jobID {
		o.mu.Unlock()
		return ipc.UserIntentResponse{}, errors.New("launcher: execution task job ID mismatch")
	}
	active.markCancelled()
	if o.lastExecTask.jobID == active.jobID {
		o.lastExecTask.state = "cancelled"
		o.lastExecTask.stage = ""
		o.lastExecTask.canResume = false
		o.lastExecTask.resumableTaskID = ""
		o.lastExecTask.summary = "Cancelling task"
		o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
	}
	o.mu.Unlock()

	timer := time.NewTimer(defaultChildStopGrace + 2*time.Second)
	select {
	case <-active.done:
	case <-timer.C:
	}
	timer.Stop()

	o.mu.Lock()
	resSnap := o.lastExecTask
	mode = o.mode
	appPID = o.approvalPIDLocked()
	ready = o.hostedBroker != nil && mode == "controlled_exec"
	o.mu.Unlock()
	return ipc.UserIntentResponse{
		Mode:        mode,
		ApprovalPID: appPID,
		BrokerReady: ready,
		ExecTask:    resSnap.toPayload(),
	}, nil
}

func (o *Orchestrator) finalizeExecJobState(
	job *activeExecJob,
	taskID, sourceResumeTaskID string,
	state, summary, detail string,
	canResume bool,
	resumableTaskID string,
	allowSourceFallback bool,
) {
	if job.cancelFlag.Load() {
		state = "cancelled"
	}
	switch {
	case state == "completed":
		canResume = false
		resumableTaskID = ""
		o.deleteExecCheckpoint(taskID)
		if sourceResumeTaskID != "" && sourceResumeTaskID != taskID {
			o.deleteExecCheckpoint(sourceResumeTaskID)
		}
	case state == "cancelled":
		canResume = false
		resumableTaskID = ""
		o.deleteExecCheckpoint(taskID)
	case canResume && resumableTaskID != "":
		if sourceResumeTaskID != "" && sourceResumeTaskID != resumableTaskID {
			o.deleteExecCheckpoint(sourceResumeTaskID)
		}
	default:
		o.deleteExecCheckpoint(taskID)
		if allowSourceFallback && sourceResumeTaskID != "" && sourceResumeTaskID != taskID && o.isExecCheckpointResumable(sourceResumeTaskID, job.ownerID) {
			canResume = true
			resumableTaskID = sourceResumeTaskID
		} else {
			canResume = false
			resumableTaskID = ""
			if sourceResumeTaskID != "" && sourceResumeTaskID != taskID {
				o.deleteExecCheckpoint(sourceResumeTaskID)
			}
		}
	}
	o.mu.Lock()
	if o.lastExecTask.jobID == job.jobID {
		o.lastExecTask.state = state
		o.lastExecTask.stage = ""
		o.lastExecTask.canResume = canResume
		o.lastExecTask.resumableTaskID = resumableTaskID
		if summary != "" {
			o.lastExecTask.summary = sanitizeLauncherText(summary, 240)
		}
		o.lastExecTask.detail = sanitizeLauncherText(detail, 512)
		o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
	}
	if o.activeExecJob == job {
		o.activeExecJob = nil
	}
	o.mu.Unlock()
}

type inProcessActionProposer struct {
	broker    *broker.SafetyBroker
	principal ipc.VerifiedPrincipal
}

var _ ports.ActionProposer = (*inProcessActionProposer)(nil)

func (p *inProcessActionProposer) Propose(ctx context.Context, prop domain.ActionProposal) (domain.ActionResult, error) {
	return p.broker.ProposeVerified(ctx, p.principal, prop)
}

type inProcessStepPersistence struct {
	store    *store.Store
	broker   *broker.SafetyBroker
	claimGen int64
	ownerID  string
}

var _ classic.StepPersistence = (*inProcessStepPersistence)(nil)

func (s *inProcessStepPersistence) RecordPendingStep(ctx context.Context, intent classic.PendingStepIntent) error {
	_, err := s.store.RecordPendingStepFenced(ctx, s.claimGen, s.ownerID, store.TaskStep{
		TaskID:     intent.TaskID,
		Seq:        intent.Seq,
		ActionID:   intent.ActionID,
		Epoch:      intent.Epoch,
		ActionKind: intent.ActionKind,
		Summary:    intent.Summary,
	})
	return err
}

func (s *inProcessStepPersistence) FinalizeStep(ctx context.Context, taskID, actionID string, outcome domain.Outcome, verified bool, latencyMS float64) error {
	authOutcome := outcome
	authVerified := verified
	if brokerOut, exists := s.broker.ActionStatusForPrincipal(s.ownerID, actionID); exists {
		authOutcome = brokerOut
		if brokerOut != domain.OutcomeVerified && brokerOut != domain.OutcomeSubmitted {
			authVerified = false
		}
	} else if outcome == domain.OutcomeVerified || outcome == domain.OutcomeSubmitted || verified {
		return errors.New("launcher: cannot finalize unexecuted action as submitted or verified")
	}
	if err := s.store.FinalizeStepForTask(ctx, taskID, s.claimGen, actionID, authOutcome, authVerified, latencyMS, ""); err != nil {
		return err
	}
	if !authVerified {
		s.broker.InvalidateJournalAction(actionID)
	}
	return nil
}

func parseExecShareMode(raw string) domain.ShareMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pinned_display":
		return domain.SharePinnedDisplay
	case "explicit_displays":
		return domain.ShareExplicitDisplays
	default:
		return domain.ShareFollowActive
	}
}

func dedupPositivePIDs(pids ...int) []int {
	out := make([]int, 0, len(pids))
	seen := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, exists := seen[pid]; exists {
			continue
		}
		seen[pid] = struct{}{}
		out = append(out, pid)
	}
	return out
}

func waitInProcessApprovalResult(
	ctx context.Context,
	sb *broker.SafetyBroker,
	principal ipc.VerifiedPrincipal,
	actionID string,
	expectedEpoch uint64,
	approvalWait time.Duration,
) (domain.ActionResult, error) {
	if approvalWait <= 0 {
		approvalWait = 60 * time.Second
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, approvalWait)
	defer waitCancel()

	pollOnce := func() (domain.ActionResult, bool, error) {
		resp, err := sb.QueryActionResult(principal, actionID)
		if err != nil {
			return domain.ActionResult{ActionID: actionID, Epoch: expectedEpoch, Outcome: domain.OutcomeUnknown, Reason: err.Error()}, true, err
		}
		if resp.Epoch != 0 && resp.Epoch != expectedEpoch {
			err := fmt.Errorf("classic wait approval: execution epoch changed (%d -> %d)", expectedEpoch, resp.Epoch)
			return domain.ActionResult{ActionID: actionID, Epoch: resp.Epoch, Outcome: domain.OutcomeUnknown, Reason: err.Error()}, true, err
		}
		switch resp.State {
		case "finished":
			return domain.ActionResult{
				ActionID: actionID,
				Epoch:    resp.Epoch,
				Outcome:  resp.Outcome,
				Reason:   resp.Reason,
			}, true, nil
		case "pending", "dispatching":
			return domain.ActionResult{}, false, nil
		case "unknown":
			err := errors.New("classic wait approval: broker reported unknown action state")
			return domain.ActionResult{ActionID: actionID, Epoch: resp.Epoch, Outcome: domain.OutcomeUnknown, Reason: err.Error()}, true, err
		default:
			err := fmt.Errorf("classic wait approval: unrecognized action state %q", resp.State)
			return domain.ActionResult{ActionID: actionID, Epoch: resp.Epoch, Outcome: domain.OutcomeUnknown, Reason: err.Error()}, true, err
		}
	}

	if res, done, err := pollOnce(); done {
		return res, err
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-waitCtx.Done():
			err := fmt.Errorf("classic wait approval: %w", waitCtx.Err())
			return domain.ActionResult{ActionID: actionID, Epoch: expectedEpoch, Outcome: domain.OutcomeUnknown, Reason: err.Error()}, err
		case <-tick.C:
			if res, done, err := pollOnce(); done {
				return res, err
			}
		}
	}
}

func (o *Orchestrator) runExecTaskAsync(
	jobCtx context.Context,
	job *activeExecJob,
	params execTaskLaunchParams,
) {
	taskID := params.taskID
	sourceResumeTaskID := params.sourceResumeTaskID
	shareMode := params.shareMode
	displayIDs := params.displayIDs
	maxSteps := params.maxSteps
	uiPID := params.uiPID
	appPID := params.appPID
	defer func() {
		if job.cancelFn != nil {
			job.cancelFn()
		}
		o.mu.Lock()
		if o.activeExecJob == job {
			o.activeExecJob = nil
		}
		o.mu.Unlock()
		job.markDone()
	}()

	finishJob := func(state, summary, detail string, canResume bool, resumableTaskID string, allowSourceFallback bool) {
		o.finalizeExecJobState(job, taskID, sourceResumeTaskID, state, summary, detail, canResume, resumableTaskID, allowSourceFallback)
	}

	isStaleOrCancelled := func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return job.cancelFlag.Load() || jobCtx.Err() != nil || o.closed || o.mode != "controlled_exec" || o.transitionGen != job.gen
	}

	if isStaleOrCancelled() {
		finishJob("cancelled", "Task cancelled", "", false, "", false)
		return
	}

	o.mu.Lock()
	hb := o.hostedBroker
	customConfigPath := strings.TrimSpace(o.configPath)
	sessionID := o.activeSession
	o.mu.Unlock()
	if hb == nil || hb.Broker() == nil {
		finishJob("failed", "Broker is not active", "", false, "", true)
		return
	}

	// Reset broker session web taint on every fresh human-initiated task, preserving windowLock.
	hb.Broker().ResetHumanSessionTaint()
	userIntentPrompt := params.prompt
	if strings.TrimSpace(params.followupPrompt) != "" {
		userIntentPrompt = strings.TrimSpace(params.prompt + "\n" + params.followupPrompt)
	}
	hb.Broker().SetTaskUserIntent(userIntentPrompt)
	defer hb.Broker().SetTaskUserIntent("")

	if isStaleOrCancelled() {
		finishJob("cancelled", "Task cancelled", "", false, "", false)
		return
	}

	epoch := hb.Broker().CurrentEpoch()
	if isStaleOrCancelled() {
		finishJob("cancelled", "Task cancelled", "", false, "", false)
		return
	}

	principal := ipc.VerifiedPrincipal{
		PrincipalID: "inprocess-runtime-" + taskID,
		Role:        domain.RoleRuntime,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: o.launcherExePath()},
		InstanceGen: o.runtimeInstSeq.Add(1),
	}
	if err := hb.Broker().AcquireWriteLeaseForPrincipal(principal); err != nil {
		finishJob("failed", "Failed to acquire write lease", err.Error(), false, "", true)
		return
	}
	defer hb.Broker().OnPrincipalInstanceDisconnect(principal.PrincipalID, principal.InstanceGen)

	var stepStore classic.StepPersistence
	var claimGen int64
	if hb.Store() != nil {
		storePrompt := params.prompt
		if strings.TrimSpace(storePrompt) == "" {
			storePrompt = params.followupPrompt
		}
		if _, err := hb.Store().CreateTask(jobCtx, taskID, taskID, storePrompt, principal.PrincipalID); err != nil {
			if hb.Broker().CurrentEpoch() != epoch {
				finishJob("cancelled", "Task cancelled by Esc", "", false, "", false)
				return
			}
			if isStaleOrCancelled() {
				finishJob("cancelled", "Task cancelled", "", false, "", false)
				return
			}
			finishJob("failed", "Failed to create durable task", err.Error(), false, "", true)
			return
		}
		claim, err := hb.Store().ClaimTask(jobCtx, taskID, principal.PrincipalID)
		if err != nil {
			if hb.Broker().CurrentEpoch() != epoch {
				finishJob("cancelled", "Task cancelled by Esc", "", false, "", false)
				return
			}
			if isStaleOrCancelled() {
				finishJob("cancelled", "Task cancelled", "", false, "", false)
				return
			}
			finishJob("failed", "Failed to claim durable task", err.Error(), false, "", true)
			return
		}
		claimGen = claim.ClaimGen
		stepStore = &inProcessStepPersistence{
			store:    hb.Store(),
			broker:   hb.Broker(),
			claimGen: claim.ClaimGen,
			ownerID:  principal.PrincipalID,
		}
	}

	if o.afterTaskSetupHook != nil {
		o.afterTaskSetupHook()
	}

	checkAbortBeforeRun := func() bool {
		if hb.Broker().CurrentEpoch() != epoch {
			if hb.Store() != nil && claimGen > 0 {
				_ = hb.Store().UpdateTaskStatus(context.Background(), taskID, claimGen, store.TaskCancelled, "Task cancelled by Esc", "")
			}
			finishJob("cancelled", "Task cancelled by Esc", "", false, "", false)
			return true
		}
		if isStaleOrCancelled() {
			if hb.Store() != nil && claimGen > 0 {
				_ = hb.Store().UpdateTaskStatus(context.Background(), taskID, claimGen, store.TaskCancelled, "Task cancelled", "")
			}
			finishJob("cancelled", "Task cancelled", "", false, "", false)
			return true
		}
		return false
	}
	if checkAbortBeforeRun() {
		return
	}

	convMode, reflectMode, maxPrefixImgs := o.configuredPlannerRuntimeArgs()

	var userPtr *domain.Point
	if params.hasPointer {
		pt := domain.Point{X: params.pointerX, Y: params.pointerY}
		userPtr = &pt
	}
	var cpMu sync.Mutex
	var savedCheckpoint json.RawMessage
	var preHoverInFlight atomic.Bool
	costBefore := telemetry.DefaultSessionCostTracker().Snapshot()

	req := runtimehost.TaskRequest{
		Proposer: &inProcessActionProposer{broker: hb.Broker(), principal: principal},
		Steps:    stepStore,
		WaitApproval: func(wctx context.Context, actionID string, expectedEpoch uint64) (domain.ActionResult, error) {
			return waitInProcessApprovalResult(wctx, hb.Broker(), principal, actionID, expectedEpoch, 60*time.Second)
		},
		EpochCheck: func(expectedEpoch uint64) bool {
			if hb.Broker().IsDraining() {
				return false
			}
			if hb.Watcher() != nil && !hb.Watcher().Healthy() {
				return false
			}
			return hb.Broker().CurrentEpoch() == expectedEpoch
		},
		QuietRemainingFn: hb.Broker().QuietRemaining,
		OnProgress: func(stage string, step int, detail string) {
			nextState := ""
			nextStage := ""
			switch stage {
			case "awaiting_approval":
				nextState = "awaiting_approval"
				nextStage = "awaiting_approval"
			case "planning", "executing", "verifying", "yielding":
				nextState = "running"
				nextStage = stage
			}
			costNow := telemetry.DefaultSessionCostTracker().Snapshot()
			costNano := costNow.TotalNanoUSD - costBefore.TotalNanoUSD
			if costNano < 0 {
				costNano = 0
			}
			costTokens := costNow.TotalTokens() - costBefore.TotalTokens()
			if costTokens < 0 {
				costTokens = 0
			}
			costPriced := costNow.PricedRequests - costBefore.PricedRequests
			if costPriced < 0 {
				costPriced = 0
			}
			costUnpriced := costNow.UnpricedRequests - costBefore.UnpricedRequests
			if costUnpriced < 0 {
				costUnpriced = 0
			}
			hasCost := costNano > 0 || costTokens > 0 || costPriced > 0 || costUnpriced > 0
			if nextState == "" && !hasCost {
				return
			}
			o.mu.Lock()
			if !job.cancelFlag.Load() && o.lastExecTask.jobID == job.jobID &&
				(o.lastExecTask.state == "running" || o.lastExecTask.state == "awaiting_approval") {
				if nextState != "" {
					o.lastExecTask.state = nextState
				}
				if nextStage != "" {
					o.lastExecTask.stage = nextStage
				}
				displayStep := step
				if params.baseStepSeq > 0 && step > params.baseStepSeq {
					displayStep = step - params.baseStepSeq
				}
				if displayStep > o.lastExecTask.stepCount {
					o.lastExecTask.stepCount = displayStep
				}
				if d := sanitizeLauncherText(detail, 240); d != "" {
					o.lastExecTask.detail = d
				}
				if costNano > o.lastExecTask.costNanoUSD {
					o.lastExecTask.costNanoUSD = costNano
				}
				if costTokens > o.lastExecTask.costTokens {
					o.lastExecTask.costTokens = costTokens
				}
				if costPriced > o.lastExecTask.costPricedReqs {
					o.lastExecTask.costPricedReqs = costPriced
				}
				if costUnpriced > o.lastExecTask.costUnpricedReqs {
					o.lastExecTask.costUnpricedReqs = costUnpriced
				}
				o.lastExecTask.updatedAtUnixMs = time.Now().UTC().UnixMilli()
			}
			o.mu.Unlock()
		},
		OnStreamPreHover: func(kind string, x, y float64, elemID int) {
			if epoch == 0 || (x == 0 && y == 0 && elemID > 0) {
				return
			}
			if !preHoverInFlight.CompareAndSwap(false, true) {
				return
			}
			go func() {
				defer preHoverInFlight.Store(false)
				if jobCtx.Err() != nil {
					return
				}
				_, _ = hb.Broker().SetActionPreHover(epoch, ipc.ActionPreHoverRequest{
					Epoch:      epoch,
					ActionKind: kind,
					TargetX:    x,
					TargetY:    y,
				})
			}()
		},
		SaveCheckpointFn: func(raw json.RawMessage) error {
			cpMu.Lock()
			savedCheckpoint = slices.Clone(raw)
			cpMu.Unlock()
			return nil
		},
		BridgeManager:        o.getCLIBridgeManager(),
		ConfigPath:           customConfigPath,
		Lang:                 strings.TrimSpace(o.configuredUILang()),
		Prompt:               params.prompt,
		FollowupPrompt:       params.followupPrompt,
		ResumeCheckpointPath: params.resumeCheckpointPath,
		TaskID:               taskID,
		SessionID:            sessionID,
		PrincipalID:          principal.PrincipalID,
		PrincipalRole:        principal.Role,
		ShareMode:            parseExecShareMode(shareMode),
		AuthorizedDisplayIDs: slices.Clone(displayIDs),
		Epoch:                epoch,
		MaxSteps:             maxSteps,
		ApprovalWait:         60 * time.Second,
		ConversationMode:     convMode,
		ReflectMode:          reflectMode,
		MaxPrefixImages:      maxPrefixImgs,
		ExcludePIDs:          dedupPositivePIDs(os.Getpid(), uiPID, appPID),
		UserPointer:          userPtr,
		RedInk:               params.redInk,
		Logger:               o.logger,
	}

	if checkAbortBeforeRun() {
		return
	}

	rtResult, runErr := runtimehost.RunClassicTask(jobCtx, req)

	if hb.Store() != nil && claimGen > 0 {
		finalStoreStatus := store.TaskPaused
		if job.cancelFlag.Load() {
			finalStoreStatus = store.TaskCancelled
		} else if rtResult.Status == classic.RunCompleted {
			finalStoreStatus = store.TaskCompleted
		} else if rtResult.Status == classic.RunFailed {
			finalStoreStatus = store.TaskFailed
		}
		_ = hb.Store().UpdateTaskStatus(context.Background(), taskID, claimGen, finalStoreStatus, rtResult.Summary, rtResult.Detail)
	}

	if job.cancelFlag.Load() {
		summary := "Task cancelled"
		if hb.Broker().CurrentEpoch() != epoch {
			summary = "Task cancelled by Esc"
		}
		finishJob("cancelled", summary, "", false, "", false)
		return
	}

	if runErr != nil && rtResult.TaskID == "" && rtResult.Status == "" {
		finishJob("failed", "Runtime task exited with error", runErr.Error(), false, "", false)
		return
	}

	o.mu.Lock()
	if o.lastExecTask.jobID == job.jobID {
		if rtResult.StepsRun > o.lastExecTask.stepCount {
			o.lastExecTask.stepCount = rtResult.StepsRun
		}
		if rtResult.ClarifyQuestion != "" {
			o.lastExecTask.clarifyQuestion = sanitizeLauncherText(rtResult.ClarifyQuestion, 240)
		}
		if rtResult.CostNanoUSD > o.lastExecTask.costNanoUSD {
			o.lastExecTask.costNanoUSD = rtResult.CostNanoUSD
		}
		if rtResult.CostTokens > o.lastExecTask.costTokens {
			o.lastExecTask.costTokens = rtResult.CostTokens
		}
		if rtResult.CostPricedReqs > o.lastExecTask.costPricedReqs {
			o.lastExecTask.costPricedReqs = rtResult.CostPricedReqs
		}
		if rtResult.CostUnpricedReqs > o.lastExecTask.costUnpricedReqs {
			o.lastExecTask.costUnpricedReqs = rtResult.CostUnpricedReqs
		}
	}
	o.mu.Unlock()

	state := "paused"
	switch rtResult.Status {
	case classic.RunCompleted:
		state = "completed"
	case classic.RunFailed:
		state = "failed"
	}

	cpMu.Lock()
	rawCP := savedCheckpoint
	cpMu.Unlock()
	if len(bytes.TrimSpace(rawCP)) == 0 && rtResult.Checkpoint.TaskID != "" {
		if encoded, mErr := json.Marshal(rtResult.Checkpoint); mErr == nil {
			rawCP = encoded
		}
	}

	canResume := false
	resumableTaskID := ""
	if state == "paused" && !job.cancelFlag.Load() && len(bytes.TrimSpace(rawCP)) > 0 {
		cpMeta := execCheckpointMeta{
			OwnerPrincipalID: job.ownerID,
			ShareMode:        shareMode,
			DisplayIDs:       displayIDs,
		}
		if err := o.writeExecCheckpointAtomic(taskID, rawCP, cpMeta); err != nil {
			o.logger.Warn("launcher: paused checkpoint rejected fail-closed", "task_id", taskID, "err", err)
		} else {
			canResume = true
			resumableTaskID = taskID
		}
	}

	summary := rtResult.Summary
	detail := rtResult.Detail
	if rtResult.ClarifyQuestion != "" {
		if summary == "" {
			summary = rtResult.ClarifyQuestion
		}
		if detail == "" || detail == "planner requested user clarification before acting" {
			detail = rtResult.ClarifyQuestion
		}
	}
	if summary == "" {
		summary = "Task " + state
	}
	if detail == "" && runErr != nil && state == "failed" {
		detail = runErr.Error()
	}
	finishJob(state, summary, detail, canResume, resumableTaskID, false)
}

func resolveAppRevealPath(exePath string) string {
	clean := filepath.Clean(strings.TrimSpace(exePath))
	if clean == "" || clean == "." {
		return ""
	}
	cur := clean
	for {
		if strings.HasSuffix(strings.ToLower(filepath.Base(cur)), ".app") {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		cur = parent
	}
}

func (o *Orchestrator) handleRevealAppInFinder(ctx context.Context) (ipc.UserIntentResponse, error) {
	if runtime.GOOS != "darwin" {
		return ipc.UserIntentResponse{
			Mode:   o.currentMode(),
			Detail: "reveal_app_in_finder is only available on macOS",
		}, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return ipc.UserIntentResponse{}, fmt.Errorf("launcher: resolve executable for reveal: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
		exe = resolved
	}
	target := resolveAppRevealPath(exe)
	if target == "" {
		return ipc.UserIntentResponse{}, errors.New("launcher: empty executable reveal path")
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(rctx, "/usr/bin/open", "-R", target).Run(); err != nil {
		return ipc.UserIntentResponse{}, fmt.Errorf("launcher: reveal app in Finder failed: %w", err)
	}
	return ipc.UserIntentResponse{
		Mode:   o.currentMode(),
		Detail: "revealed in Finder",
	}, nil
}

const maxDictationInsertRunes = 4000

func sanitizeDictationText(raw string, allowMultiline bool) (string, bool) {
	valid := strings.ToValidUTF8(raw, "")
	valid = strings.ReplaceAll(valid, "\r\n", "\n")
	valid = strings.ReplaceAll(valid, "\r", "\n")
	var b strings.Builder
	b.Grow(len(valid))
	runes := 0
	for _, r := range valid {
		switch r {
		case '\n':
			if allowMultiline {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
			runes++
		case '\t':
			b.WriteByte(' ')
			runes++
		default:
			if unicode.IsControl(r) ||
				unicode.Is(unicode.Cf, r) ||
				unicode.Is(unicode.Zl, r) ||
				unicode.Is(unicode.Zp, r) ||
				domain.IsInvisibleTextRune(r) {
				continue
			}
			b.WriteRune(r)
			runes++
		}
		if runes > maxDictationInsertRunes {
			return "", false
		}
	}
	return b.String(), true
}

func dictationFallbackResponse(mode string, appPID int, brokerReady bool, errCode, detail, actionID string) ipc.UserIntentResponse {
	if strings.TrimSpace(errCode) == "" {
		errCode = domain.ErrCodeDictationFallbackCard
	}
	return ipc.UserIntentResponse{
		Mode:        mode,
		ApprovalPID: appPID,
		BrokerReady: brokerReady,
		DictationInsert: &ipc.DictationInsertResultPayload{
			Status:    "fallback_card",
			ErrorCode: errCode,
			Detail:    sanitizeLauncherText(detail, 240),
			ActionID:  actionID,
		},
	}
}

func classifyDictationErrorCode(reason string, err error) string {
	if err != nil {
		if code, _, ok := ipc.ErrorCodeOf(err); ok && code != "" {
			return code
		}
		switch {
		case errors.Is(err, broker.ErrObserveTokenRedacted):
			return domain.ErrCodeSensitiveSurfaceRedacted
		case errors.Is(err, broker.ErrObserveTokenUnknown),
			errors.Is(err, broker.ErrObserveTokenUsed),
			errors.Is(err, broker.ErrObserveTokenExpired),
			errors.Is(err, broker.ErrObserveTokenStale),
			errors.Is(err, broker.ErrStaleEpoch):
			return domain.ErrCodeObservationStale
		case errors.Is(err, broker.ErrWriteLeaseConflict):
			return domain.ErrCodeWriteLeaseBusy
		}
	}
	low := strings.ToLower(reason)
	if err != nil {
		low += " " + strings.ToLower(err.Error())
	}
	switch {
	case strings.Contains(low, "sensitive"), strings.Contains(low, "secure_input"), strings.Contains(low, "lockscreen"), strings.Contains(low, "self_polluted"):
		return domain.ErrCodeSensitiveSurfaceRedacted
	case strings.Contains(low, "stale"), strings.Contains(low, "observation"):
		return domain.ErrCodeObservationStale
	case strings.Contains(low, "write_lease"), strings.Contains(low, "lease"):
		return domain.ErrCodeWriteLeaseBusy
	case strings.Contains(low, "read_only"):
		return domain.ErrCodeReadOnlyMode
	default:
		return domain.ErrCodeDictationFallbackCard
	}
}

func (o *Orchestrator) handleInsertTextAtCursor(ctx context.Context, req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
	o.mu.Lock()
	mode := o.mode
	hb := o.hostedBroker
	appPID := o.approvalPIDLocked()
	o.mu.Unlock()

	if buildflags.DisableControlledExecution {
		return dictationFallbackResponse(mode, appPID, false, domain.ErrCodeDictationFallbackCard, "controlled execution is disabled on this build", ""), nil
	}
	if mode != "controlled_exec" || hb == nil || hb.Broker() == nil || hb.Broker().IsDraining() {
		return dictationFallbackResponse(mode, appPID, false, domain.ErrCodeDictationFallbackCard, "controlled execution is not active", ""), nil
	}

	sanitized, ok := sanitizeDictationText(req.InsertText, req.AllowMultiline)
	if !ok {
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeDictationFallbackCard, "dictation text exceeds inline insertion limit", ""), nil
	}
	if strings.TrimSpace(sanitized) == "" {
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeDictationFallbackCard, "dictation text is empty after sanitization", ""), nil
	}

	suffix, err := randHex12()
	if err != nil {
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeDictationFallbackCard, "failed to generate dictation action id", ""), nil
	}
	principal := ipc.VerifiedPrincipal{
		PrincipalID: "inprocess-dictation-" + suffix[:12],
		Role:        domain.RoleRuntime,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: o.launcherExePath()},
		InstanceGen: o.runtimeInstSeq.Add(1),
	}

	sb := hb.Broker()
	leaseRes, err := sb.AcquireWriteLeaseForPrincipalAutoScoped(principal, true)
	if err != nil {
		return dictationFallbackResponse(mode, appPID, true, classifyDictationErrorCode("", err), err.Error(), ""), nil
	}
	defer sb.ReleaseAutoScopedLeaseForPrincipal(principal, leaseRes.LeaseGen)

	obsCtx := ctx
	var obsCancel context.CancelFunc
	if _, hasDL := ctx.Deadline(); !hasDL {
		obsCtx, obsCancel = context.WithTimeout(ctx, 3*time.Second)
		defer obsCancel()
	}
	obs, err := sb.Observe(obsCtx, principal, ipc.BrokerObserveRequest{IncludeImage: false})
	if err != nil {
		return dictationFallbackResponse(mode, appPID, true, classifyDictationErrorCode("", err), err.Error(), ""), nil
	}
	if obs.Redacted {
		detail := obs.RedactionReason
		if detail == "" {
			detail = "active surface is sensitive or redacted"
		}
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeSensitiveSurfaceRedacted, detail, ""), nil
	}
	if strings.TrimSpace(obs.ActiveWindowID) == "" {
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeDictationFallbackCard, "active target window is unknown", ""), nil
	}
	if strings.TrimSpace(obs.SessionID) == "" || obs.Epoch == 0 {
		return dictationFallbackResponse(mode, appPID, true, domain.ErrCodeObservationStale, "observation envelope is incomplete", ""), nil
	}

	prop := domain.ActionProposal{
		SessionID:           obs.SessionID,
		Epoch:               obs.Epoch,
		ActionID:            "dict-" + suffix[12:],
		PrincipalID:         principal.PrincipalID,
		PrincipalRole:       principal.Role,
		ObservationID:       obs.ObservationID,
		DisplayRevision:     obs.DisplayRevision,
		TargetRevision:      obs.TargetRevision,
		PolicyRevision:      sb.PolicyRevision(),
		DictationSafeInsert: true,
		Action: domain.Action{
			Kind:           domain.ActionText,
			Text:           sanitized,
			TargetWindowID: obs.ActiveWindowID,
		},
		Deadline: time.Now().Add(5 * time.Second).UTC(),
	}

	res, err := sb.ProposeVerified(ctx, principal, prop)
	if err == nil && !res.ApprovalRequired && (res.Outcome == domain.OutcomeVerified || res.Outcome == domain.OutcomeSubmitted) {
		insertedRunes := res.DispatchedRunes
		if insertedRunes <= 0 {
			insertedRunes = utf8.RuneCountInString(sanitized)
		}
		return ipc.UserIntentResponse{
			Mode:        mode,
			ApprovalPID: appPID,
			BrokerReady: true,
			DictationInsert: &ipc.DictationInsertResultPayload{
				Status:        "inserted",
				ActionID:      res.ActionID,
				InsertedRunes: insertedRunes,
			},
		}, nil
	}

	errCode := res.ErrorCode
	detail := res.Reason
	if res.ApprovalRequired {
		_, _, _ = sb.CancelPrincipalAction(principal, res.ActionID)
		errCode = domain.ErrCodeDictationFallbackCard
		if detail == "" {
			detail = "approval required; showing copy card instead"
		}
	}
	if errCode == "" {
		errCode = classifyDictationErrorCode(detail, err)
	}
	if detail == "" && err != nil {
		detail = err.Error()
	}
	return dictationFallbackResponse(mode, appPID, true, errCode, detail, res.ActionID), nil
}
