package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

const (
	ServerName    = "divemakeup-mcp"
	ServerVersion = "0.12.0"
)

// Backend abstracts the authenticated local IPC channel to the single login-session SafetyBroker.
// By design, internal/mcpserver NEVER imports internal/broker, internal/executor, internal/store, or mygo.
type Backend interface {
	Status(ctx context.Context) (ipc.BrokerStatusResponse, error)
	Observe(ctx context.Context, req ipc.BrokerObserveRequest) (ipc.BrokerObserveResponse, error)
	AcquireLease(ctx context.Context, sessionID string) (ipc.LeaseResponse, error)
	ReleaseLease(ctx context.Context) (ipc.LeaseResponse, error)
	ProposeAction(ctx context.Context, proposal domain.ActionProposal) (domain.ActionResult, error)
	ActionResult(ctx context.Context, actionID string) (ipc.ActionResultResponse, error)
	ListTasks(ctx context.Context, limit int) (ipc.TaskListResponse, error)
	CreateTask(ctx context.Context, req ipc.TaskCreateRequest) (ipc.TaskSummary, error)
	ReadVFS(ctx context.Context, path string) (ipc.VFSFileResponse, error)
	PatchVFS(ctx context.Context, req ipc.VFSPatchRequest) (ipc.VFSFileResponse, error)
}

// AutoScopedLeaseBackend is optionally implemented by Backends that support marking
// single-call auto-acquired leases so SafetyBroker never downgrades explicit caller-held
// leases and releases auto-scoped leases once pending approval challenges terminate.
type AutoScopedLeaseBackend interface {
	AcquireLeaseAutoScoped(ctx context.Context, sessionID string, autoScoped bool) (ipc.LeaseResponse, error)
}

// AutoScopedLeaseReleaser is optionally implemented by Backends that support releasing
// an auto-scoped write lease generation without revoking the broker execution epoch.
type AutoScopedLeaseReleaser interface {
	ReleaseAutoScopedLease(ctx context.Context, leaseGen uint64) (ipc.LeaseResponse, error)
}

// ObserveInput requests a privacy-filtered desktop observation and single-use 5m token.
type ObserveInput struct {
	IncludeImage bool `json:"include_image,omitempty" jsonschema:"Include a privacy-filtered base64 JPEG snapshot when permitted"`
	MaxEdge      int  `json:"max_edge,omitempty" jsonschema:"Optional maximum image edge in pixels (64-2560) when include_image is true"`
}

// StatusInput is an empty request object for divemakeup_status.
type StatusInput struct{}

// LeaseInput requests or releases the exclusive broker write lease.
type LeaseInput struct {
	SessionID string `json:"session_id,omitempty" jsonschema:"Optional explicit broker session ID to verify"`
}

// ProposeActionInput submits a bounded, typed desktop action proposal to SafetyBroker.
// Principal identity is NEVER accepted from MCP callers; SafetyBroker stamps ipc.VerifiedPrincipal.
type ProposeActionInput struct {
	ActionID       string   `json:"action_id,omitempty" jsonschema:"Optional globally unique idempotency ID for this desktop action (auto-generated when omitted; reuse the same action_id only for polling divemakeup_action_result or retrying an unknown/in-flight transport timeout, and use a fresh action_id when re-proposing after a pre-dispatch rejection)"`
	SessionID      string   `json:"session_id,omitempty" jsonschema:"Optional active SafetyBroker session ID (auto-acquired via broker lease when omitted)"`
	Epoch          uint64   `json:"epoch,omitempty" jsonschema:"Optional SafetyBroker monotonic epoch (auto-acquired via broker lease when omitted or 0)"`
	ObservationID  string   `json:"observation_id,omitempty" jsonschema:"Optional fresh observation snapshot ID grounding this action (auto-observed without image when omitted)"`
	Kind           string   `json:"kind" jsonschema:"Action kind: open_url, open_app, move, click, double_click, right_click, drag, scroll, text, press, hotkey, release, focus_window"`
	X              float64  `json:"x,omitempty" jsonschema:"Target point X in desktop logical coordinates"`
	Y              float64  `json:"y,omitempty" jsonschema:"Target point Y in desktop logical coordinates"`
	EndX           float64  `json:"end_x,omitempty" jsonschema:"Drag end point X"`
	EndY           float64  `json:"end_y,omitempty" jsonschema:"Drag end point Y"`
	DeltaX         float64  `json:"delta_x,omitempty" jsonschema:"Horizontal scroll delta: positive scrolls right, negative scrolls left. Values within [-24, 24] are wheel steps/notches (~36px each); larger values are pixel-scale deltas (clamped to +-960px, or compositor discrete steps on Linux Wayland XDG Portal)"`
	DeltaY         float64  `json:"delta_y,omitempty" jsonschema:"Vertical scroll delta: positive scrolls up, negative scrolls down. Values within [-24, 24] are wheel steps/notches (~36px each); larger values are pixel-scale deltas (clamped to +-960px, or compositor discrete steps on Linux Wayland XDG Portal)"`
	Text           string   `json:"text,omitempty" jsonschema:"Payload text: full http/https URL for kind=open_url, application name for kind=open_app, or UTF-8 text to type for kind=text"`
	App            string   `json:"app,omitempty" jsonschema:"Optional target browser name strictly for kind=open_url (e.g. Safari, Google Chrome, Brave Browser, Firefox, Microsoft Edge)"`
	Keys           []string `json:"keys,omitempty" jsonschema:"Key tokens for kind=press or kind=hotkey"`
	MouseButton    string   `json:"mouse_button,omitempty" jsonschema:"Optional mouse button token: left, right, middle"`
	TargetWindowID string   `json:"target_window_id,omitempty" jsonschema:"Expected active window ID for TOCTOU verification"`
	DisplayID      string   `json:"display_id,omitempty" jsonschema:"Optional authorized display ID"`
	Summary        string   `json:"summary,omitempty" jsonschema:"Short human-readable summary shown in isolated approval dialog"`
	Observe        bool     `json:"observe,omitempty" jsonschema:"When true and action succeeds without approval pause, attach a fresh post-action observation"`
	IncludeImage   bool     `json:"include_image,omitempty" jsonschema:"When observe is true, request a privacy-filtered base64 JPEG in next_observation"`
}

// StatusToolOutput wraps BrokerStatusResponse with optional structured error metadata.
type StatusToolOutput struct {
	ipc.BrokerStatusResponse
	Reason          string `json:"reason,omitempty" jsonschema:"Human-readable rejection or error reason"`
	ErrorCode       string `json:"error_code,omitempty" jsonschema:"Normalized machine-readable error code when unavailable"`
	Retryable       bool   `json:"retryable,omitempty" jsonschema:"Whether the caller may retry"`
	RetryAfterMs    int64  `json:"retry_after_ms,omitempty" jsonschema:"Suggested delay in milliseconds before retrying"`
	SuggestedAction string `json:"suggested_action,omitempty" jsonschema:"Recommended next action for the caller"`
}

// ObserveToolOutput wraps BrokerObserveResponse with optional structured recovery metadata.
type ObserveToolOutput struct {
	ipc.BrokerObserveResponse
	Outcome         string `json:"outcome,omitempty" jsonschema:"Outcome status when the observation was rejected"`
	Reason          string `json:"reason,omitempty" jsonschema:"Human-readable rejection or error reason"`
	Retryable       bool   `json:"retryable,omitempty" jsonschema:"Whether the caller may retry after waiting or surface change"`
	SuggestedAction string `json:"suggested_action,omitempty" jsonschema:"Recommended next action for the caller"`
}

// LeaseToolOutput wraps LeaseResponse with optional structured recovery metadata.
type LeaseToolOutput struct {
	ipc.LeaseResponse
	Reason          string `json:"reason,omitempty" jsonschema:"Human-readable rejection reason when lease was not acquired"`
	ErrorCode       string `json:"error_code,omitempty" jsonschema:"Normalized machine-readable error code when rejected"`
	Retryable       bool   `json:"retryable,omitempty" jsonschema:"Whether the caller may retry after waiting"`
	RetryAfterMs    int64  `json:"retry_after_ms,omitempty" jsonschema:"Suggested delay in milliseconds before retrying"`
	SuggestedAction string `json:"suggested_action,omitempty" jsonschema:"Recommended next action for the caller"`
}

// ProposeActionOutput returns the sanitized broker outcome (NEVER includes ChallengeNonce).
type ProposeActionOutput struct {
	ActionID            string                     `json:"action_id"`
	Epoch               uint64                     `json:"epoch"`
	Outcome             string                     `json:"outcome"`
	ApprovalRequired    bool                       `json:"approval_required"`
	ChallengeID         string                     `json:"challenge_id,omitempty"`
	Reason              string                     `json:"reason,omitempty"`
	ErrorCode           string                     `json:"error_code,omitempty" jsonschema:"Normalized machine-readable error code when rejected"`
	Retryable           bool                       `json:"retryable,omitempty" jsonschema:"Whether the caller may retry after waiting or refreshing state"`
	RetryAfterMs        int64                      `json:"retry_after_ms,omitempty" jsonschema:"Suggested delay in milliseconds before retrying"`
	SuggestedAction     string                     `json:"suggested_action,omitempty" jsonschema:"Recommended next action for the caller"`
	DispatchedRunes     int                        `json:"dispatched_runes,omitempty"`
	ProgressUnconfirmed bool                       `json:"progress_unconfirmed,omitempty"`
	NextObservation     *ipc.BrokerObserveResponse `json:"next_observation,omitempty"`
}

// ActionResultInput queries the sanitized broker-authoritative lifecycle state and outcome
// of a previously proposed action strictly for the originating authenticated MCP principal.
type ActionResultInput struct {
	ActionID string `json:"action_id" jsonschema:"Action ID previously returned by or passed to divemakeup_propose_action"`
}

// ActionResultOutput exposes the sanitized lifecycle state, outcome, and rejection reason
// without ever returning approval secrets or ChallengeNonce values.
type ActionResultOutput struct {
	ActionID        string `json:"action_id"`
	State           string `json:"state"`
	Outcome         string `json:"outcome"`
	Reason          string `json:"reason,omitempty"`
	ErrorCode       string `json:"error_code,omitempty" jsonschema:"Normalized machine-readable error code when rejected"`
	Retryable       bool   `json:"retryable,omitempty" jsonschema:"Whether the caller may retry after waiting or refreshing state"`
	RetryAfterMs    int64  `json:"retry_after_ms,omitempty" jsonschema:"Suggested delay in milliseconds before retrying"`
	SuggestedAction string `json:"suggested_action,omitempty" jsonschema:"Recommended next action for the caller"`
	Epoch           uint64 `json:"epoch"`
}

// TaskListInput lists tasks owned by this authenticated MCP principal.
type TaskListInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"Maximum number of tasks to return (default 50, max 200)"`
}

// TaskCreateInput creates a new queued durable task owned by this authenticated MCP principal.
type TaskCreateInput struct {
	ID     string `json:"id" jsonschema:"Unique task identifier (e.g. task_123)"`
	Title  string `json:"title" jsonschema:"Short human-readable task title"`
	Prompt string `json:"prompt" jsonschema:"Task goal description"`
}

// VFSReadInput reads one allowlisted markdown VFS document via broker ACLs.
type VFSReadInput struct {
	Path string `json:"path" jsonschema:"Sandboxed virtual path: notes.md, memory.md, preferences.md, shared/memory.md, or task<ID>/notes.md"`
}

// VFSPatchInput patches an owned task note via broker ACLs (permanent/shared memory writes denied by default).
type VFSPatchInput struct {
	Path        string `json:"path" jsonschema:"Owned virtual path (e.g. task_123/notes.md)"`
	OldText     string `json:"old_text,omitempty" jsonschema:"Exact single-occurrence substring to replace; empty appends new_text"`
	NewText     string `json:"new_text" jsonschema:"Replacement or appended UTF-8 markdown text"`
	ExpectedRev int64  `json:"expected_rev,omitempty" jsonschema:"Optional expected VFS revision for optimistic concurrency"`
}

var mcpFallbackActionSeq atomic.Uint64

func randHex12() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%012x", mcpFallbackActionSeq.Add(1))
}

func boolPtr(v bool) *bool { return &v }

// NewServer constructs an official Go MCP SDK server exposing Dive Makeup's controlled Computer Use
// and task/VFS surfaces strictly through the authenticated broker Backend.
func NewServer(backend Backend) (*mcp.Server, error) {
	if backend == nil {
		return nil, errors.New("mcpserver: non-nil broker backend is required")
	}
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    ServerName,
		Version: ServerVersion,
	}, nil)

	// NOTE: MCP ToolAnnotations are strictly non-authoritative UX hints for MCP clients;
	// SafetyBroker ALWAYS enforces authoritative risk classification, ACLs, and approvals server-side.
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_status",
		Description: "Inspect sanitized SafetyBroker session state, current epoch, takeover monitor health, and write lease owner.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ StatusInput) (*mcp.CallToolResult, StatusToolOutput, error) {
		res, err := backend.Status(ctx)
		if err != nil {
			if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
				retryable, suggested := errorMetadataForCode(code, retryMs)
				return nil, StatusToolOutput{
					Reason:          err.Error(),
					ErrorCode:       code,
					Retryable:       retryable,
					RetryAfterMs:    retryMs,
					SuggestedAction: suggested,
				}, nil
			}
			return fatalToolResult("", err), StatusToolOutput{}, nil
		}
		return nil, StatusToolOutput{BrokerStatusResponse: res}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_observe",
		Description: "Capture a sanitized, privacy-redacted observation of the active desktop and mint a single-use 5m observation_id required before divemakeup_propose_action.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ObserveInput) (*mcp.CallToolResult, ObserveToolOutput, error) {
		res, err := backend.Observe(ctx, ipc.BrokerObserveRequest{
			IncludeImage: in.IncludeImage,
			MaxEdge:      in.MaxEdge,
		})
		if err != nil {
			if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
				retryable, suggested := errorMetadataForCode(code, retryMs)
				return nil, ObserveToolOutput{
					BrokerObserveResponse: ipc.BrokerObserveResponse{
						ErrorCode:    code,
						RetryAfterMs: retryMs,
					},
					Outcome:         "rejected",
					Reason:          err.Error(),
					Retryable:       retryable,
					SuggestedAction: suggested,
				}, nil
			}
			return fatalToolResult("", err), ObserveToolOutput{}, nil
		}
		out := ObserveToolOutput{BrokerObserveResponse: res}
		if res.Redacted {
			out.Outcome = "rejected"
			if strings.TrimSpace(out.Reason) == "" {
				if rr := strings.TrimSpace(res.RedactionReason); rr != "" {
					out.Reason = fmt.Sprintf("observation redacted (%s)", rr)
				} else {
					out.Reason = "observation redacted (fail-closed)"
				}
			}
			if !isRecoverableErrorCode(out.ErrorCode) {
				out.ErrorCode = observeRedactionErrorCode(res.RedactionReason)
			}
			out.Retryable, out.SuggestedAction = errorMetadataForCode(out.ErrorCode, out.RetryAfterMs)
		} else if out.ErrorCode != "" {
			out.Retryable, out.SuggestedAction = errorMetadataForCode(out.ErrorCode, out.RetryAfterMs)
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_acquire_lease",
		Description: "Acquire the sole login-session desktop write lease from SafetyBroker. Automatically revoked on disconnect.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in LeaseInput) (*mcp.CallToolResult, LeaseToolOutput, error) {
		res, err := backend.AcquireLease(ctx, in.SessionID)
		if err != nil {
			if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
				retryable, suggested := errorMetadataForCode(code, retryMs)
				return nil, LeaseToolOutput{
					LeaseResponse: ipc.LeaseResponse{
						SessionID: in.SessionID,
						Acquired:  false,
					},
					Reason:          err.Error(),
					ErrorCode:       code,
					Retryable:       retryable,
					RetryAfterMs:    retryMs,
					SuggestedAction: suggested,
				}, nil
			}
			return fatalToolResult("", err), LeaseToolOutput{}, nil
		}
		return nil, LeaseToolOutput{LeaseResponse: res}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_release_lease",
		Description: "Explicitly release the active desktop write lease and revoke pending proposals.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ StatusInput) (*mcp.CallToolResult, ipc.LeaseResponse, error) {
		res, err := backend.ReleaseLease(ctx)
		if err != nil {
			return fatalToolResult("", err), ipc.LeaseResponse{}, nil
		}
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_propose_action",
		Description: "Submit one versioned desktop action proposal to SafetyBroker. Only kind is required; omitted action_id, session_id, epoch, and observation_id are automatically generated or bound from the active lease and a fresh non-image observation. High-risk actions pause for isolated user approval; never returns approval secrets. When approval_required is true, poll divemakeup_action_result to inspect the final outcome and reason.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ProposeActionInput) (*mcp.CallToolResult, ProposeActionOutput, error) {
		kind := strings.TrimSpace(in.Kind)
		if kind == "" {
			return fatalToolResult("INVALID_ARGUMENT", errors.New("mcpserver: kind is required")), ProposeActionOutput{}, nil
		}
		if !isKnownActionKind(kind) {
			return fatalToolResult("INVALID_ARGUMENT", fmt.Errorf("mcpserver: unknown action kind %q", kind)), ProposeActionOutput{}, nil
		}
		autoActionID := strings.TrimSpace(in.ActionID) == ""
		actionID := strings.TrimSpace(in.ActionID)
		if autoActionID {
			actionID = "mcp-act-" + randHex12()
		}
		sessionID := strings.TrimSpace(in.SessionID)
		epoch := in.Epoch
		autoAcquired := false
		autoLeaseGen := uint64(0)
		releaseAutoLease := func() {
			if !autoAcquired {
				return
			}
			if autoReleaser, ok := backend.(AutoScopedLeaseReleaser); ok {
				relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, err := autoReleaser.ReleaseAutoScopedLease(relCtx, autoLeaseGen)
				relCancel()
				if err != nil {
					time.Sleep(50 * time.Millisecond)
					retryCtx, retryCancel := context.WithTimeout(context.Background(), time.Second)
					_, _ = autoReleaser.ReleaseAutoScopedLease(retryCtx, autoLeaseGen)
					retryCancel()
				}
				autoAcquired = false
				return
			}
			relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = backend.ReleaseLease(relCtx)
			relCancel()
			autoAcquired = false
		}
		autoLeaseRequested := sessionID == "" || epoch == 0
		acquireAutoLeaseOnce := func() (string, uint64, ipc.LeaseResponse, *ProposeActionOutput, *mcp.CallToolResult) {
			var (
				lease ipc.LeaseResponse
				err   error
			)
			if autoBackend, ok := backend.(AutoScopedLeaseBackend); ok {
				lease, err = autoBackend.AcquireLeaseAutoScoped(ctx, strings.TrimSpace(in.SessionID), true)
			} else {
				lease, err = backend.AcquireLease(ctx, strings.TrimSpace(in.SessionID))
			}
			if err != nil {
				if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
					retryable, suggested := errorMetadataForCode(code, retryMs)
					out := ProposeActionOutput{
						ActionID:        actionID,
						Epoch:           epoch,
						Outcome:         "rejected",
						Reason:          err.Error(),
						ErrorCode:       code,
						Retryable:       retryable,
						RetryAfterMs:    retryMs,
						SuggestedAction: suggested,
					}
					return "", 0, ipc.LeaseResponse{}, &out, nil
				}
				return "", 0, ipc.LeaseResponse{}, nil, fatalToolResult("", fmt.Errorf("mcpserver: auto-acquire write lease failed: %w", err))
			}
			autoAcquired = lease.Acquired && !lease.Preexisting
			autoLeaseGen = lease.LeaseGen
			if !lease.Acquired || strings.TrimSpace(lease.SessionID) == "" || lease.Epoch == 0 {
				releaseAutoLease()
				return "", 0, ipc.LeaseResponse{}, nil, fatalToolResult("IPC_ERROR", errors.New("mcpserver: auto-acquire write lease did not grant an active session and epoch"))
			}
			return strings.TrimSpace(lease.SessionID), lease.Epoch, lease, nil, nil
		}
		if autoLeaseRequested {
			leaseSess, leaseEpoch, _, redOut, fatalRes := acquireAutoLeaseOnce()
			if fatalRes != nil {
				return fatalRes, ProposeActionOutput{}, nil
			}
			if redOut != nil {
				return nil, *redOut, nil
			}
			sessionID = leaseSess
			epoch = leaseEpoch
		}
		initialEpoch := epoch
		autoObserveOnce := func() (string, *ProposeActionOutput, *mcp.CallToolResult) {
			obs, err := backend.Observe(ctx, ipc.BrokerObserveRequest{IncludeImage: false})
			if err != nil {
				if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
					retryable, suggested := errorMetadataForCode(code, retryMs)
					out := ProposeActionOutput{
						ActionID:        actionID,
						Epoch:           epoch,
						Outcome:         "rejected",
						Reason:          err.Error(),
						ErrorCode:       code,
						Retryable:       retryable,
						RetryAfterMs:    retryMs,
						SuggestedAction: suggested,
					}
					return "", &out, nil
				}
				return "", nil, fatalToolResult("", fmt.Errorf("mcpserver: auto-observe failed: %w", err))
			}
			if obs.Redacted {
				code := obs.ErrorCode
				if !isRecoverableErrorCode(code) {
					code = observeRedactionErrorCode(obs.RedactionReason)
				}
				retryable, suggested := errorMetadataForCode(code, obs.RetryAfterMs)
				out := ProposeActionOutput{
					ActionID:        actionID,
					Epoch:           epoch,
					Outcome:         "rejected",
					Reason:          "mcpserver: auto-observe returned redacted observation (fail-closed)",
					ErrorCode:       code,
					Retryable:       retryable,
					RetryAfterMs:    obs.RetryAfterMs,
					SuggestedAction: suggested,
				}
				return "", &out, nil
			}
			if strings.TrimSpace(obs.ObservationID) == "" {
				return "", nil, fatalToolResult("IPC_ERROR", errors.New("mcpserver: auto-observe returned empty observation_id (fail-closed)"))
			}
			return strings.TrimSpace(obs.ObservationID), nil, nil
		}
		autoObserved := strings.TrimSpace(in.ObservationID) == ""
		observationID := strings.TrimSpace(in.ObservationID)
		if autoObserved {
			reObsID, redOut, fatalRes := autoObserveOnce()
			if fatalRes != nil {
				releaseAutoLease()
				return fatalRes, ProposeActionOutput{}, nil
			}
			if redOut != nil {
				releaseAutoLease()
				return nil, *redOut, nil
			}
			observationID = reObsID
		}
		prop := domain.ActionProposal{
			ActionID:      actionID,
			SessionID:     sessionID,
			Epoch:         epoch,
			ObservationID: observationID,
			Action: domain.Action{
				Kind:           domain.ActionKind(kind),
				TargetPoint:    domain.Point{X: in.X, Y: in.Y},
				EndPoint:       domain.Point{X: in.EndX, Y: in.EndY},
				DeltaX:         in.DeltaX,
				DeltaY:         in.DeltaY,
				Text:           in.Text,
				App:            strings.TrimSpace(in.App),
				Keys:           in.Keys,
				MouseButton:    strings.TrimSpace(in.MouseButton),
				TargetWindowID: strings.TrimSpace(in.TargetWindowID),
				DisplayID:      strings.TrimSpace(in.DisplayID),
				Summary:        strings.TrimSpace(in.Summary),
			},
		}
		var (
			res domain.ActionResult
			err error
		)
		for attempt := 0; attempt < 2; attempt++ {
			res, err = backend.ProposeAction(ctx, prop)
			staleCode := ""
			staleReason := ""
			if err != nil {
				staleReason = err.Error()
				if code, _, ok := recoverableErrorCodeOf(err); ok {
					staleCode = code
				}
			} else if res.Outcome == domain.OutcomeRejected {
				staleCode = res.ErrorCode
				staleReason = res.Reason
			}
			// Retry ONLY the narrow Wayland display-topology transition (same principal, session,
			// epoch, and wayland-desktop identity), never foreground window switches or revoked epochs.
			if attempt == 0 && autoObserved && autoActionID &&
				staleCode == domain.ErrCodeObservationStale &&
				strings.Contains(strings.ToLower(staleReason), "wayland display topology revision changed") {
				if autoLeaseRequested {
					prevOwned := autoAcquired
					prevOwnedGen := autoLeaseGen
					leaseSess, leaseEpoch, leaseResp, redOut, fatalRes := acquireAutoLeaseOnce()
					if fatalRes != nil {
						return fatalRes, ProposeActionOutput{}, nil
					}
					if redOut != nil {
						return nil, *redOut, nil
					}
					if leaseResp.Preexisting && prevOwned && (prevOwnedGen == 0 || leaseResp.LeaseGen == prevOwnedGen) {
						autoAcquired = true
						autoLeaseGen = prevOwnedGen
					}
					if leaseEpoch != initialEpoch {
						break
					}
					sessionID = leaseSess
					epoch = leaseEpoch
					prop.SessionID = sessionID
					prop.Epoch = epoch
				}
				reObsID, redOut, fatalRes := autoObserveOnce()
				if fatalRes != nil {
					releaseAutoLease()
					return fatalRes, ProposeActionOutput{}, nil
				}
				if redOut != nil {
					releaseAutoLease()
					return nil, *redOut, nil
				}
				actionID = "mcp-act-" + randHex12()
				prop.ActionID = actionID
				prop.ObservationID = reObsID
				continue
			}
			break
		}
		if err != nil {
			releaseAutoLease()
			if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
				retryable, suggested := errorMetadataForCode(code, retryMs)
				return nil, ProposeActionOutput{
					ActionID:        actionID,
					Epoch:           epoch,
					Outcome:         "rejected",
					Reason:          err.Error(),
					ErrorCode:       code,
					Retryable:       retryable,
					RetryAfterMs:    retryMs,
					SuggestedAction: suggested,
				}, nil
			}
			return fatalToolResult("", err), ProposeActionOutput{}, nil
		}
		out := ProposeActionOutput{
			ActionID:            res.ActionID,
			Epoch:               res.Epoch,
			Outcome:             outcomeName(res.Outcome),
			ApprovalRequired:    res.ApprovalRequired,
			ChallengeID:         res.ChallengeID,
			Reason:              res.Reason,
			ErrorCode:           res.ErrorCode,
			RetryAfterMs:        res.RetryAfterMs,
			DispatchedRunes:     res.DispatchedRunes,
			ProgressUnconfirmed: res.ProgressUnconfirmed,
		}
		if out.ErrorCode != "" {
			out.Retryable, out.SuggestedAction = errorMetadataForCode(out.ErrorCode, out.RetryAfterMs)
		}
		if in.Observe && !res.ApprovalRequired && (res.Outcome == domain.OutcomeVerified || res.Outcome == domain.OutcomeSubmitted) {
			nextObs, obsErr := backend.Observe(ctx, ipc.BrokerObserveRequest{IncludeImage: in.IncludeImage})
			if obsErr == nil {
				out.NextObservation = &nextObs
			}
		}
		if !res.ApprovalRequired {
			releaseAutoLease()
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_action_result",
		Description: "Query the broker-authoritative lifecycle state, outcome, and sanitized rejection reason for an action_id submitted by this authenticated MCP principal (never exposes ChallengeNonce).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ActionResultInput) (*mcp.CallToolResult, ActionResultOutput, error) {
		actionID := strings.TrimSpace(in.ActionID)
		if actionID == "" {
			return fatalToolResult("INVALID_ARGUMENT", errors.New("mcpserver: action_id is required")), ActionResultOutput{}, nil
		}
		res, err := backend.ActionResult(ctx, actionID)
		if err != nil {
			if code, retryMs, ok := recoverableErrorCodeOf(err); ok {
				retryable, suggested := errorMetadataForCode(code, retryMs)
				return nil, ActionResultOutput{
					ActionID:        actionID,
					State:           "unknown",
					Outcome:         "rejected",
					Reason:          err.Error(),
					ErrorCode:       code,
					Retryable:       retryable,
					RetryAfterMs:    retryMs,
					SuggestedAction: suggested,
				}, nil
			}
			return fatalToolResult("", err), ActionResultOutput{}, nil
		}
		out := ActionResultOutput{
			ActionID:     res.ActionID,
			State:        res.State,
			Outcome:      outcomeName(res.Outcome),
			Reason:       res.Reason,
			ErrorCode:    res.ErrorCode,
			RetryAfterMs: res.RetryAfterMs,
			Epoch:        res.Epoch,
		}
		if out.ErrorCode != "" {
			out.Retryable, out.SuggestedAction = errorMetadataForCode(out.ErrorCode, out.RetryAfterMs)
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_task_list",
		Description: "List durable tasks owned by this authenticated MCP principal via SafetyBroker.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in TaskListInput) (*mcp.CallToolResult, ipc.TaskListResponse, error) {
		res, err := backend.ListTasks(ctx, in.Limit)
		if err != nil {
			return fatalToolResult("", err), ipc.TaskListResponse{}, nil
		}
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_task_create",
		Description: "Create a queued durable task owned by this authenticated MCP principal via SafetyBroker.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in TaskCreateInput) (*mcp.CallToolResult, ipc.TaskSummary, error) {
		res, err := backend.CreateTask(ctx, ipc.TaskCreateRequest{
			ID:     strings.TrimSpace(in.ID),
			Title:  strings.TrimSpace(in.Title),
			Prompt: in.Prompt,
		})
		if err != nil {
			return fatalToolResult("", err), ipc.TaskSummary{}, nil
		}
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_vfs_read",
		Description: "Read an allowlisted sandboxed markdown VFS document subject to SafetyBroker principal ACLs.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in VFSReadInput) (*mcp.CallToolResult, ipc.VFSFileResponse, error) {
		res, err := backend.ReadVFS(ctx, in.Path)
		if err != nil {
			return fatalToolResult("", err), ipc.VFSFileResponse{}, nil
		}
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "divemakeup_vfs_patch",
		Description: "Apply an atomic patch to an owned task note (task<ID>/notes.md). Writes to permanent/shared memory are denied by default.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in VFSPatchInput) (*mcp.CallToolResult, ipc.VFSFileResponse, error) {
		res, err := backend.PatchVFS(ctx, ipc.VFSPatchRequest{
			Path:        in.Path,
			OldText:     in.OldText,
			NewText:     in.NewText,
			ExpectedRev: in.ExpectedRev,
		})
		if err != nil {
			return fatalToolResult("", err), ipc.VFSFileResponse{}, nil
		}
		return nil, res, nil
	})

	return srv, nil
}

func isKnownActionKind(kind string) bool {
	switch domain.ActionKind(kind) {
	case domain.ActionMove,
		domain.ActionClick,
		domain.ActionDoubleClick,
		domain.ActionRightClick,
		domain.ActionDrag,
		domain.ActionScroll,
		domain.ActionPress,
		domain.ActionHotkey,
		domain.ActionText,
		domain.ActionRelease,
		domain.ActionFocusWindow,
		domain.ActionOpenURL,
		domain.ActionOpenApp,
		domain.ActionWait:
		return true
	default:
		return false
	}
}

func observeRedactionErrorCode(redactionReason string) string {
	switch redactionReason {
	case "window_lock_focus_drifted", "window_lock_bounds_unverified", "window_lock_out_of_view":
		return domain.ErrCodeTargetOutsideBounds
	default:
		return domain.ErrCodeSensitiveSurfaceRedacted
	}
}

func isRecoverableErrorCode(code string) bool {
	switch code {
	case domain.ErrCodeTakeoverQuietPeriod,
		domain.ErrCodeObservationStale,
		domain.ErrCodeTargetOutsideBounds,
		domain.ErrCodeWriteLeaseBusy,
		domain.ErrCodeApprovalDenied,
		domain.ErrCodeApprovalExpired,
		domain.ErrCodeApprovalTimeout,
		domain.ErrCodeApprovalChannelUnavail,
		domain.ErrCodeSensitiveSurfaceRedacted,
		domain.ErrCodeDictationFallbackCard,
		domain.ErrCodeLedgerDegraded,
		domain.ErrCodeReadOnlyMode:
		return true
	default:
		return false
	}
}

func recoverableErrorCodeOf(err error) (code string, retryAfterMs int64, ok bool) {
	code, retryAfterMs, found := ipc.ErrorCodeOf(err)
	if !found || !isRecoverableErrorCode(code) {
		return "", 0, false
	}
	return code, retryAfterMs, true
}

func errorMetadataForCode(code string, retryAfterMs int64) (retryable bool, suggestedAction string) {
	switch code {
	case domain.ErrCodeTakeoverQuietPeriod:
		if retryAfterMs > 0 {
			return true, fmt.Sprintf("wait %d ms for the human quiet period to expire, then re-observe and retry", retryAfterMs)
		}
		return true, "wait briefly for the human quiet period to expire, then re-observe and retry"
	case domain.ErrCodeObservationStale:
		return true, "call divemakeup_observe to obtain a fresh observation_id and re-propose with a fresh action_id"
	case domain.ErrCodeTargetOutsideBounds:
		return true, "re-observe the active window bounds, adjust target coordinates or window scope, and re-propose with a fresh action_id"
	case domain.ErrCodeWriteLeaseBusy:
		return true, "wait briefly for the active write lease holder to finish or release, then retry"
	case domain.ErrCodeApprovalDenied:
		return false, "do not retry the denied action without updated user instruction; if the user approves a new attempt, re-propose with a fresh action_id"
	case domain.ErrCodeApprovalExpired:
		return true, "re-observe and re-propose the action with a fresh action_id if the user still wants it executed"
	case domain.ErrCodeApprovalTimeout:
		return true, "approval timed out waiting for user response; re-observe and re-propose with a fresh action_id if the user still wants it executed"
	case domain.ErrCodeApprovalChannelUnavail:
		return true, "ensure the Dive Makeup approval UI is running and connected, then retry"
	case domain.ErrCodeSensitiveSurfaceRedacted:
		return false, "wait for the user to leave the sensitive, password, or locked screen before observing or re-proposing with a fresh action_id"
	case domain.ErrCodeDictationFallbackCard:
		return false, "direct insertion is blocked on this surface; show the fallback result card for one-click copy"
	case domain.ErrCodeLedgerDegraded:
		return false, "stop issuing write actions and ask the user to inspect or recover input state"
	case domain.ErrCodeReadOnlyMode:
		return false, "ask the user to leave read-only mode in Dive Makeup before retrying write actions"
	default:
		return false, "inspect the error message and fix the request or restore broker connectivity"
	}
}

func fatalToolResult(errCode string, err error) *mcp.CallToolResult {
	errMsg := "mcpserver: tool call failed"
	if err != nil && strings.TrimSpace(err.Error()) != "" {
		errMsg = err.Error()
	}
	var retryAfterMs int64
	if errCode == "" {
		if extracted, rms, ok := ipc.ErrorCodeOf(err); ok {
			errCode = extracted
			retryAfterMs = rms
		} else {
			errCode = "IPC_ERROR"
		}
	}
	retryable, suggested := errorMetadataForCode(errCode, retryAfterMs)
	switch errCode {
	case "INVALID_ARGUMENT":
		retryable = false
		suggested = "fix the invalid tool arguments and retry"
	case "IPC_ERROR":
		retryable = false
		suggested = "verify Dive Makeup broker IPC connectivity and retry"
	}
	structured := map[string]any{
		"outcome":          "rejected",
		"reason":           errMsg,
		"error":            errMsg,
		"error_code":       errCode,
		"retryable":        retryable,
		"retry_after_ms":   retryAfterMs,
		"suggested_action": suggested,
	}
	raw, mErr := json.Marshal(structured)
	text := errMsg
	if mErr == nil {
		text = string(raw)
	}
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: text}},
		StructuredContent: structured,
	}
}

func outcomeName(o domain.Outcome) string {
	switch o {
	case domain.OutcomeNotStarted:
		return "not_started"
	case domain.OutcomeSubmitted:
		return "submitted"
	case domain.OutcomeVerified:
		return "verified"
	case domain.OutcomeRejected:
		return "rejected"
	case domain.OutcomeFailed:
		return "failed"
	case domain.OutcomeUnknown:
		return "unknown"
	default:
		return fmt.Sprintf("unknown(%d)", int(o))
	}
}
