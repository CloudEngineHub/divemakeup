package broker

import (
	"context"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestV0101SetActionPreHoverGuardsAndReadOnlyInvariant(t *testing.T) {
	obs := v051ValidObs("sess-ph", 0)
	exec := &hookExecutor{}
	b, err := NewSafetyBroker(Config{
		SessionID: "sess-ph",
		Executor:  exec,
		Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
			o := obs
			o.Epoch = p.Epoch
			o.CapturedAt = time.Now()
			return o, nil
		},
	})
	if err != nil {
		t.Fatalf("NewSafetyBroker: %v", err)
	}
	ep := b.CurrentEpoch()

	// Empty initial visual state -> allowed.
	rect := domain.Rect{X: 100, Y: 200, Width: 80, Height: 30}
	applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
		Epoch:      ep,
		ActionKind: "click",
		DisplayID:  "disp-0",
		TargetX:    140,
		TargetY:    215,
		TargetRect: &rect,
	})
	if err != nil || !applied {
		t.Fatalf("expected pre_hover applied on empty state, got applied=%v err=%v", applied, err)
	}
	av := b.LastActionVisual()
	if av == nil || av.Phase != "pre_hover" || av.BadgeText != "Aiming" || av.ActionKind != "click" || av.TargetX != 140 || av.TargetY != 215 || av.TargetRect == nil {
		t.Fatalf("unexpected pre_hover visual: %+v", av)
	}
	// Read-only invariant: zero OS executions, zero ledger entries, zero write lease acquired.
	if len(exec.actions) != 0 || b.ledger.HasOwned() || b.writeOwnerID != "" {
		t.Fatalf("pre_hover mutated execution state: actions=%d ledger=%v owner=%q", len(exec.actions), b.ledger.HasOwned(), b.writeOwnerID)
	}

	// Updating from "pre_hover" -> allowed.
	applied, err = b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
		Epoch:      ep,
		ActionKind: "move",
		TargetX:    300,
		TargetY:    400,
	})
	if err != nil || !applied {
		t.Fatalf("expected pre_hover update allowed, got applied=%v err=%v", applied, err)
	}

	// Updating from "idle" -> allowed.
	b.mu.Lock()
	b.lastActionVisual.Phase = "idle"
	b.mu.Unlock()
	applied, err = b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
		Epoch:      ep,
		ActionKind: "drag",
		TargetX:    50,
		TargetY:    60,
	})
	if err != nil || !applied {
		t.Fatalf("expected pre_hover allowed from idle, got applied=%v err=%v", applied, err)
	}

	// Stale epoch rejected.
	if applied, err := b.SetActionPreHover(ep+1, ipc.ActionPreHoverRequest{
		Epoch:      ep + 1,
		ActionKind: "click",
		TargetX:    10,
		TargetY:    20,
	}); err == nil || applied {
		t.Fatalf("expected stale epoch error, got applied=%v err=%v", applied, err)
	}

	// Mismatched epoch rejected.
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
		Epoch:      ep + 5,
		ActionKind: "click",
		TargetX:    10,
		TargetY:    20,
	}); err == nil || applied {
		t.Fatalf("expected mismatched epoch error, got applied=%v err=%v", applied, err)
	}

	// Invalid coordinates and unsupported action kinds rejected.
	for _, bad := range []ipc.ActionPreHoverRequest{
		{Epoch: ep, ActionKind: "click", TargetX: math.NaN(), TargetY: 10},
		{Epoch: ep, ActionKind: "click", TargetX: 10, TargetY: math.Inf(1)},
		{Epoch: ep, ActionKind: "click", TargetX: maxCoordAbs + 1, TargetY: 10},
		{Epoch: ep, ActionKind: "bogus", TargetX: 10, TargetY: 10},
		{Epoch: ep, ActionKind: "click", TargetX: 10, TargetY: 10, TargetRect: &domain.Rect{X: 0, Y: 0, Width: -5, Height: 10}},
	} {
		if applied, err := b.SetActionPreHover(ep, bad); err == nil || applied {
			t.Fatalf("expected rejection for bad pre_hover %+v, got applied=%v err=%v", bad, applied, err)
		}
	}

	// Protected phases in current epoch MUST NEVER be overwritten by pre_hover.
	for _, protected := range []string{"pending_approval", "executing", "takeover"} {
		b.mu.Lock()
		b.lastActionVisual = &ipc.ActionVisualFeedback{
			Seq:       99,
			Epoch:     ep,
			Phase:     protected,
			BadgeText: "KEEP",
		}
		b.mu.Unlock()
		applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
			Epoch:      ep,
			ActionKind: "click",
			TargetX:    500,
			TargetY:    600,
		})
		if err != nil || applied {
			t.Fatalf("phase %q must not be overwritten, got applied=%v err=%v", protected, applied, err)
		}
		got := b.LastActionVisual()
		if got == nil || got.Phase != protected || got.BadgeText != "KEEP" || got.Seq != 99 {
			t.Fatalf("protected phase %q was mutated: %+v", protected, got)
		}
	}

	// Multi-step lifecycle: completed and denied in current epoch ALLOW subsequent pre_hover.
	for _, allowedPhase := range []string{"", "idle", "pre_hover", "completed", "denied"} {
		b.mu.Lock()
		b.lastActionVisual = &ipc.ActionVisualFeedback{
			Seq:       100,
			Epoch:     ep,
			Phase:     allowedPhase,
			BadgeText: "PREV",
		}
		b.mu.Unlock()
		applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{
			Epoch:      ep,
			ActionKind: "click",
			TargetX:    320,
			TargetY:    240,
		})
		if err != nil || !applied {
			t.Fatalf("phase %q should allow next-step pre_hover, got applied=%v err=%v", allowedPhase, applied, err)
		}
	}

	// Full sequence: pre_hover -> executing (blocked) -> completed -> pre_hover (step 2) -> denied -> pre_hover.
	b.mu.Lock()
	b.lastActionVisual = &ipc.ActionVisualFeedback{Seq: 201, Epoch: ep, Phase: "executing", BadgeText: "RUN"}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{Epoch: ep, ActionKind: "click", TargetX: 1, TargetY: 2}); err != nil || applied {
		t.Fatalf("executing must block pre_hover, got applied=%v err=%v", applied, err)
	}
	b.mu.Lock()
	b.lastActionVisual = &ipc.ActionVisualFeedback{Seq: 202, Epoch: ep, Phase: "completed", BadgeText: "DONE"}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{Epoch: ep, ActionKind: "click", TargetX: 10, TargetY: 20}); err != nil || !applied {
		t.Fatalf("step 2 pre_hover after completed must succeed, got applied=%v err=%v", applied, err)
	}
	b.mu.Lock()
	b.lastActionVisual = &ipc.ActionVisualFeedback{Seq: 203, Epoch: ep, Phase: "denied", BadgeText: "DENY"}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{Epoch: ep, ActionKind: "click", TargetX: 15, TargetY: 25}); err != nil || !applied {
		t.Fatalf("pre_hover after denied must succeed, got applied=%v err=%v", applied, err)
	}

	// Active inflight action MUST block pre_hover even when lastActionVisual is completed.
	b.mu.Lock()
	b.lastActionVisual = &ipc.ActionVisualFeedback{Seq: 204, Epoch: ep, Phase: "completed", BadgeText: "DONE"}
	b.actions["inflight-1"] = actionRecord{state: actionPending}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{Epoch: ep, ActionKind: "click", TargetX: 1, TargetY: 2}); err != nil || applied {
		t.Fatalf("active inflight action must block pre_hover, got applied=%v err=%v", applied, err)
	}
	b.mu.Lock()
	delete(b.actions, "inflight-1")
	b.challenges["ch-1"] = &pendingChallenge{challengeID: "ch-1"}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(ep, ipc.ActionPreHoverRequest{Epoch: ep, ActionKind: "click", TargetX: 1, TargetY: 2}); err != nil || applied {
		t.Fatalf("pending challenge must block pre_hover, got applied=%v err=%v", applied, err)
	}
	b.mu.Lock()
	delete(b.challenges, "ch-1")
	b.mu.Unlock()

	// Older epoch protected/completed phase MUST NOT block new epoch pre_hover.
	nextEp := b.epochs.Revoke(domain.RevokeEscPause, "new turn").NewEpoch
	b.mu.Lock()
	b.lastActionVisual = &ipc.ActionVisualFeedback{Seq: 300, Epoch: ep, Phase: "executing", BadgeText: "OLD"}
	b.mu.Unlock()
	if applied, err := b.SetActionPreHover(nextEp, ipc.ActionPreHoverRequest{Epoch: nextEp, ActionKind: "click", TargetX: 50, TargetY: 60}); err != nil || !applied {
		t.Fatalf("older epoch executing must not block new epoch pre_hover, got applied=%v err=%v", applied, err)
	}
}

func TestV0101IPCActionPreHoverRuntimeOnly(t *testing.T) {
	obs := v051ValidObs("sess-ipc-ph", 0)
	sock := shortActionVisualSockPath(t)
	d, err := NewDaemon(DaemonConfig{
		SocketPath: sock,
		BrokerConfig: Config{
			SessionID: "sess-ipc-ph",
			Executor:  &hookExecutor{},
			Verifier: func(_ context.Context, p domain.ActionProposal) (domain.ObservationSnapshot, error) {
				o := obs
				o.Epoch = p.Epoch
				o.CapturedAt = time.Now()
				return o, nil
			},
		},
		PeerInspector: func(_ net.Conn) (ipc.PeerIdentity, error) {
			return ipc.PeerIdentity{PID: 42, BinaryPath: "/bin/test"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Non-runtime roles MUST be rejected with ErrForbiddenRole over real IPC.
	for _, role := range []domain.PrincipalRole{domain.RoleUI, domain.RoleMCP, domain.RoleApproval, domain.RoleSupervisor, domain.RoleLauncher} {
		pid := "p-" + string(role)
		sec, rErr := d.Authenticator().RegisterPrincipal(pid, role, ipc.PeerIdentity{PID: 42, BinaryPath: "/bin/test"})
		if rErr != nil {
			t.Fatalf("register %s: %v", role, rErr)
		}
		cli, dErr := ipc.Dial(ctx, sock, pid, sec)
		clear(sec)
		if dErr != nil {
			t.Fatalf("dial %s: %v", role, dErr)
		}
		callErr := cli.Call(ctx, ipc.MsgActionPreHover, ipc.ActionPreHoverRequest{
			Epoch:      d.Broker().CurrentEpoch(),
			ActionKind: "click",
			TargetX:    120,
			TargetY:    240,
		}, nil)
		_ = cli.Close()
		if callErr == nil || !strings.Contains(callErr.Error(), ipc.ErrForbiddenRole.Error()) {
			t.Fatalf("role %s must be forbidden from MsgActionPreHover, got err=%v", role, callErr)
		}
	}

	// RoleRuntime MUST succeed and update read-only ActionVisualFeedback.
	rtSec, err := d.Authenticator().RegisterPrincipal("rt-ph", domain.RoleRuntime, ipc.PeerIdentity{PID: 42, BinaryPath: "/bin/test"})
	if err != nil {
		t.Fatalf("register runtime: %v", err)
	}
	rtCli, err := ipc.Dial(ctx, sock, "rt-ph", rtSec)
	clear(rtSec)
	if err != nil {
		t.Fatalf("dial runtime: %v", err)
	}
	defer func() { _ = rtCli.Close() }()

	var resp map[string]any
	if err := rtCli.Call(ctx, ipc.MsgActionPreHover, ipc.ActionPreHoverRequest{
		Epoch:      d.Broker().CurrentEpoch(),
		ActionKind: "click",
		DisplayID:  "d0",
		TargetX:    222,
		TargetY:    333,
	}, &resp); err != nil {
		t.Fatalf("runtime MsgActionPreHover failed: %v", err)
	}
	if applied, _ := resp["applied"].(bool); !applied {
		t.Fatalf("expected applied=true, got %+v", resp)
	}
	av := d.Broker().LastActionVisual()
	if av == nil || av.Phase != "pre_hover" || av.BadgeText != "Aiming" || av.TargetX != 222 || av.TargetY != 333 {
		t.Fatalf("unexpected broker LastActionVisual: %+v", av)
	}

	// LeadMS validation rejects out-of-range values in broker syntax check.
	if err := validateActionSyntax(domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 1, Y: 2}, LeadMS: domain.MaxActionLeadMS + 1}); err == nil {
		t.Fatal("expected validateActionSyntax error for LeadMS > MaxActionLeadMS")
	}
	if err := validateActionSyntax(domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 1, Y: 2}, LeadMS: -1}); err == nil {
		t.Fatal("expected validateActionSyntax error for negative LeadMS")
	}
}
