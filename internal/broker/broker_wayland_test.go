package broker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func waylandDesktopPseudoWin() domain.WindowIdentity {
	return domain.WindowIdentity{
		WindowID:             "wayland-desktop",
		AppID:                "wayland-compositor",
		PID:                  0,
		ProcessStartUnixNano: 0,
		Bounds:               domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
		Integrity:            domain.IntegrityMedium,
	}
}

func newWaylandTestBroker(t *testing.T, tier ApprovalTier, obsFn func() domain.ObservationSnapshot) (*SafetyBroker, *fakeExecutor, chan ApprovalPrompt) {
	t.Helper()
	b, exec, prompts := newDesktopTestBroker(t, tier, obsFn)
	b.SetAllowWaylandDesktopPseudoWindow(true)
	return b, exec, prompts
}

func TestBrokerWaylandDesktopDisabledByDefault(t *testing.T) {
	ctx := context.Background()
	b, exec, _ := newDesktopTestBroker(t, ApprovalTierFullAuto, func() domain.ObservationSnapshot {
		return desktopObs(1, 1, 1, waylandDesktopPseudoWin(), nil)
	})
	_, err := b.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           b.CurrentEpoch(),
		PrincipalID:     "rt-1",
		PrincipalRole:   domain.RoleRuntime,
		ActionID:        "wl-default-deny",
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 200, Y: 300}},
	})
	if !errors.Is(err, ErrTargetVerification) {
		t.Fatalf("expected ErrTargetVerification when wayland-desktop pseudo-window is disabled by default, got %v", err)
	}
	if !strings.Contains(err.Error(), "incomplete active window identity") {
		t.Fatalf("expected incomplete active window identity error, got %q", err.Error())
	}
	if len(exec.executed) != 0 {
		t.Fatalf("executor must not run when wayland-desktop is disabled, got %+v", exec.executed)
	}
}

func TestBrokerWaylandDesktopAllowsNormalActions(t *testing.T) {
	ctx := context.Background()
	b, exec, _ := newWaylandTestBroker(t, ApprovalTierRelaxedSafe, func() domain.ObservationSnapshot {
		return desktopObs(1, 1, 1, waylandDesktopPseudoWin(), nil)
	})

	actions := []domain.Action{
		{Kind: domain.ActionOpenApp, Text: "Firefox"},
		{Kind: domain.ActionOpenURL, Text: "https://example.com"},
		{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 200, Y: 300}},
		{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 200, Y: 300}},
		{Kind: domain.ActionDoubleClick, TargetPoint: domain.Point{X: 210, Y: 310}},
		{Kind: domain.ActionRightClick, TargetPoint: domain.Point{X: 220, Y: 320}},
		{Kind: domain.ActionDrag, TargetPoint: domain.Point{X: 100, Y: 100}, EndPoint: domain.Point{X: 400, Y: 400}},
		{Kind: domain.ActionScroll, TargetPoint: domain.Point{X: 500, Y: 500}, DeltaY: -120},
		{Kind: domain.ActionText, Text: "hello wayland"},
		{Kind: domain.ActionPress, Keys: []string{"enter"}},
		{Kind: domain.ActionHotkey, Keys: []string{"ctrl", "c"}},
		{Kind: domain.ActionRelease},
	}

	for i, act := range actions {
		res, err := b.Propose(ctx, domain.ActionProposal{
			SessionID:       "s-desktop",
			Epoch:           b.CurrentEpoch(),
			PrincipalID:     "rt-1",
			PrincipalRole:   domain.RoleRuntime,
			ActionID:        "wl-allow-" + string(rune('a'+i)),
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          act,
		})
		if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
			t.Fatalf("wayland action %q expected submitted/verified, got outcome=%v err=%v reason=%q", act.Kind, res.Outcome, err, res.Reason)
		}
	}

	// ActionRelease executes via InputLedger, all other 11 execute via Executor.
	if len(exec.executed) != len(actions)-1 {
		t.Fatalf("expected %d executed actions, got %d", len(actions)-1, len(exec.executed))
	}
	for _, got := range exec.executed {
		if got.TargetPID != 0 {
			t.Fatalf("expected TargetPID=0 for wayland-desktop action %q, got %d", got.Kind, got.TargetPID)
		}
	}
}

func TestBrokerWaylandDesktopFailClosedGuards(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name    string
		win     domain.WindowIdentity
		mod     *domain.WindowIdentity
		lock    bool
		act     domain.Action
		wantErr error
		wantMsg string
	}{
		{
			name: "lockscreen",
			win: domain.WindowIdentity{
				WindowID:  "lockscreen",
				Integrity: domain.IntegritySystem,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "OS lockscreen",
		},
		{
			name: "secure_input_full_auto",
			win: domain.WindowIdentity{
				WindowID:      "wayland-desktop",
				AppID:         "wayland-compositor",
				Bounds:        domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
				Integrity:     domain.IntegrityMedium,
				IsSecureInput: true,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "OS lockscreen",
		},
		{
			name: "sensitive_app_full_auto",
			win: domain.WindowIdentity{
				WindowID:     "wayland-desktop",
				AppID:        "wayland-compositor",
				Bounds:       domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
				Integrity:    domain.IntegrityMedium,
				SensitiveApp: true,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "sensitive or locked Wayland desktop state",
		},
		{
			name: "system_integrity",
			win: domain.WindowIdentity{
				WindowID:  "wayland-desktop",
				AppID:     "wayland-compositor",
				Bounds:    domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
				Integrity: domain.IntegritySystem,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "sensitive or locked Wayland desktop state",
		},
		{
			name: "wrong_app_id",
			win: domain.WindowIdentity{
				WindowID:  "wayland-desktop",
				AppID:     "other-app",
				Bounds:    domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
				Integrity: domain.IntegrityMedium,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "incomplete active window identity",
		},
		{
			name: "invalid_bounds",
			win: domain.WindowIdentity{
				WindowID:  "wayland-desktop",
				AppID:     "wayland-compositor",
				Bounds:    domain.Rect{X: 0, Y: 0, Width: 0, Height: 1080},
				Integrity: domain.IntegrityMedium,
			},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "invalid bounds",
		},
		{
			name:    "top_modal_present",
			win:     waylandDesktopPseudoWin(),
			mod:     &domain.WindowIdentity{WindowID: "modal-1", PID: 900, IsModal: true},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "modal",
		},
		{
			name:    "window_lock_click",
			win:     waylandDesktopPseudoWin(),
			lock:    true,
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrWindowLockFocusDrifted,
		},
		{
			name:    "window_lock_open_url",
			win:     waylandDesktopPseudoWin(),
			lock:    true,
			act:     domain.Action{Kind: domain.ActionOpenURL, Text: "https://example.com"},
			wantErr: ErrWindowLockActionOutsideScope,
		},
		{
			name:    "out_of_bounds_click",
			win:     waylandDesktopPseudoWin(),
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 2500, Y: 200}},
			wantErr: ErrTargetVerification,
			wantMsg: "outside verified active window bounds",
		},
		{
			name:    "target_window_id_mismatch",
			win:     waylandDesktopPseudoWin(),
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}, TargetWindowID: "other-win"},
			wantErr: ErrTargetVerification,
			wantMsg: "does not match requested target window",
		},
		{
			name:    "empty_window_id_incomplete",
			win:     domain.WindowIdentity{WindowID: "", PID: 0, Integrity: domain.IntegrityMedium},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "incomplete active window identity",
		},
		{
			name:    "regular_app_pid_zero_incomplete",
			win:     domain.WindowIdentity{WindowID: "firefox-1", PID: 0, Integrity: domain.IntegrityMedium},
			act:     domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 100, Y: 100}},
			wantErr: ErrTargetVerification,
			wantMsg: "incomplete active window identity",
		},
		{
			name:    "focus_window_rejected",
			win:     waylandDesktopPseudoWin(),
			act:     domain.Action{Kind: domain.ActionFocusWindow, TargetWindowID: "wayland-desktop"},
			wantErr: ErrTargetVerification,
			wantMsg: "incomplete focus target window identity",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, exec, _ := newWaylandTestBroker(t, ApprovalTierFullAuto, func() domain.ObservationSnapshot {
				return desktopObs(1, 1, 1, tc.win, tc.mod)
			})
			if tc.lock {
				if _, err := b.SetWindowLock(ctx, true); err != nil {
					t.Fatalf("SetWindowLock: %v", err)
				}
			}
			_, err := b.Propose(ctx, domain.ActionProposal{
				SessionID:       "s-desktop",
				Epoch:           b.CurrentEpoch(),
				PrincipalID:     "rt-1",
				PrincipalRole:   domain.RoleRuntime,
				ActionID:        "wl-blk-" + tc.name,
				DisplayRevision: 1,
				TargetRevision:  1,
				Action:          tc.act,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("expected error containing %q, got %q", tc.wantMsg, err.Error())
			}
			if len(exec.executed) != 0 {
				t.Fatalf("executor must not run for %s, got %+v", tc.name, exec.executed)
			}
		})
	}
}

func TestBrokerWaylandDesktopApprovalReVerification(t *testing.T) {
	ctx := context.Background()
	approver := approverPrincipal()

	t.Run("matching_wayland_desktop_passes", func(t *testing.T) {
		b, exec, prompts := newWaylandTestBroker(t, ApprovalTierStrict, func() domain.ObservationSnapshot {
			return desktopObs(1, 1, 1, waylandDesktopPseudoWin(), nil)
		})
		res, err := b.Propose(ctx, domain.ActionProposal{
			SessionID:       "s-desktop",
			Epoch:           b.CurrentEpoch(),
			PrincipalID:     "rt-1",
			PrincipalRole:   domain.RoleRuntime,
			ActionID:        "wl-appr-ok",
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 300, Y: 400}},
		})
		if err != nil || !res.ApprovalRequired {
			t.Fatalf("expected approval required, got res=%+v err=%v", res, err)
		}
		prompt := <-prompts
		subRes, subErr := b.SubmitApproval(ctx, approver, ApprovalSubmission{
			ChallengeID:    prompt.ChallengeID,
			ChallengeNonce: prompt.ChallengeNonce,
			Epoch:          prompt.Epoch,
			Approved:       true,
		})
		if subErr != nil || (subRes.Outcome != domain.OutcomeSubmitted && subRes.Outcome != domain.OutcomeVerified) {
			t.Fatalf("expected wayland approval dispatch to succeed, got res=%+v err=%v", subRes, subErr)
		}
		if len(exec.executed) != 1 || exec.executed[0].TargetPID != 0 {
			t.Fatalf("expected 1 executed click with TargetPID=0, got %+v", exec.executed)
		}
	})

	t.Run("switch_to_real_window_fails_approval", func(t *testing.T) {
		var mu sync.Mutex
		win := waylandDesktopPseudoWin()
		b, exec, prompts := newWaylandTestBroker(t, ApprovalTierStrict, func() domain.ObservationSnapshot {
			mu.Lock()
			w := win
			mu.Unlock()
			return desktopObs(1, 1, 1, w, nil)
		})
		res, err := b.Propose(ctx, domain.ActionProposal{
			SessionID:       "s-desktop",
			Epoch:           b.CurrentEpoch(),
			PrincipalID:     "rt-1",
			PrincipalRole:   domain.RoleRuntime,
			ActionID:        "wl-appr-switch",
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          domain.Action{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 300, Y: 400}},
		})
		if err != nil || !res.ApprovalRequired {
			t.Fatalf("expected approval required, got res=%+v err=%v", res, err)
		}
		prompt := <-prompts
		mu.Lock()
		win = domain.WindowIdentity{
			WindowID:             "real-win-1",
			PID:                  9876,
			ProcessStartUnixNano: 123456,
			Bounds:               domain.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
			Integrity:            domain.IntegrityMedium,
		}
		mu.Unlock()
		_, subErr := b.SubmitApproval(ctx, approver, ApprovalSubmission{
			ChallengeID:    prompt.ChallengeID,
			ChallengeNonce: prompt.ChallengeNonce,
			Epoch:          prompt.Epoch,
			Approved:       true,
		})
		if !errors.Is(subErr, ErrTargetVerification) {
			t.Fatalf("expected ErrTargetVerification when target switched from wayland-desktop to real window, got %v", subErr)
		}
		if len(exec.executed) != 0 {
			t.Fatalf("executor must not run after window switch, got %+v", exec.executed)
		}
	})
}

func TestBrokerWaylandDesktopDualMonitorMetadataOnly(t *testing.T) {
	ctx := context.Background()
	unionBounds := domain.Rect{X: 0, Y: 0, Width: 3584, Height: 1152}
	makeObs := func(tiles []domain.DisplayTransform, bounds domain.Rect) domain.ObservationSnapshot {
		win := domain.WindowIdentity{
			WindowID:  "wayland-desktop",
			AppID:     "wayland-compositor",
			Bounds:    bounds,
			Integrity: domain.IntegrityMedium,
		}
		obs := desktopObs(1, 1, 1, win, nil)
		obs.EncodedJPEG = nil
		obs.Layout = domain.CompositionLayout{
			EncodedSize: domain.Size{Width: bounds.Width, Height: bounds.Height},
			Tiles:       tiles,
		}
		return obs
	}

	tiles := []domain.DisplayTransform{
		{
			DisplayID:      "DP-1",
			Authorized:     true,
			TileRect:       domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			PhysicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			LogicalBounds:  domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			ScaleFactor:    1,
		},
		{
			DisplayID:      "DP-2",
			Authorized:     true,
			TileRect:       domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 2048, Height: 1152},
			PhysicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			LogicalBounds:  domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			ScaleFactor:    1,
		},
	}

	b, exec, _ := newWaylandTestBroker(t, ApprovalTierRelaxedSafe, func() domain.ObservationSnapshot {
		return makeObs(tiles, unionBounds)
	})
	b.physicalCoords = false

	// 1. Metadata-only scroll/move/click on Monitor 2 (2560, 500) succeed.
	for i, act := range []domain.Action{
		{Kind: domain.ActionScroll, TargetPoint: domain.Point{X: 2560, Y: 500}, DeltaY: -120},
		{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 2560, Y: 500}},
		{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 2560, Y: 500}},
	} {
		res, err := b.Propose(ctx, domain.ActionProposal{
			SessionID:       "s-desktop",
			Epoch:           b.CurrentEpoch(),
			PrincipalID:     "rt-1",
			PrincipalRole:   domain.RoleRuntime,
			ActionID:        "wl-dual-ok-" + string(rune('a'+i)),
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          act,
		})
		if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
			t.Fatalf("dual-monitor metadata-only action %q at (2560,500) failed: outcome=%v err=%v reason=%q", act.Kind, res.Outcome, err, res.Reason)
		}
	}
	if len(exec.executed) != 3 {
		t.Fatalf("expected 3 executed actions on Monitor 2, got %d", len(exec.executed))
	}

	// 2. L-shaped dead-space gap (500, 1000) is inside union Bounds but outside both display tiles -> rejected.
	gapActions := []domain.Action{
		{Kind: domain.ActionMove, TargetPoint: domain.Point{X: 500, Y: 1000}},
		{Kind: domain.ActionClick, TargetPoint: domain.Point{X: 500, Y: 1000}},
		{Kind: domain.ActionScroll, TargetPoint: domain.Point{X: 500, Y: 1000}, DeltaY: -120},
		{Kind: domain.ActionDrag, TargetPoint: domain.Point{X: 200, Y: 200}, EndPoint: domain.Point{X: 500, Y: 1000}},
		{Kind: domain.ActionDrag, TargetPoint: domain.Point{X: 200, Y: 200}, EndPoint: domain.Point{X: 2560, Y: 500}, Waypoints: []domain.Point{{X: 500, Y: 1000}}},
	}
	for i, act := range gapActions {
		_, err := b.Propose(ctx, domain.ActionProposal{
			SessionID:       "s-desktop",
			Epoch:           b.CurrentEpoch(),
			PrincipalID:     "rt-1",
			PrincipalRole:   domain.RoleRuntime,
			ActionID:        "wl-dual-gap-" + string(rune('a'+i)),
			DisplayRevision: 1,
			TargetRevision:  1,
			Action:          act,
		})
		if !errors.Is(err, ErrTargetVerification) || !strings.Contains(err.Error(), "outside active Wayland displays") {
			t.Fatalf("gap action %q expected ErrTargetVerification outside active Wayland displays, got %v", act.Kind, err)
		}
	}
	if len(exec.executed) != 3 {
		t.Fatalf("dead-space gap actions must not execute, got %d executed", len(exec.executed))
	}

	// 3. Coordinate-less scroll without DisplayID centers on Monitor 1 tile (768, 432), not union center (1792, 576).
	res, err := b.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           b.CurrentEpoch(),
		PrincipalID:     "rt-1",
		PrincipalRole:   domain.RoleRuntime,
		ActionID:        "wl-dual-scroll-default",
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionScroll, CoordinateLess: true, DeltaY: -120},
	})
	if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
		t.Fatalf("coordinate-less scroll failed: outcome=%v err=%v reason=%q", res.Outcome, err, res.Reason)
	}
	gotPt := exec.executed[len(exec.executed)-1].TargetPoint
	if gotPt != (domain.Point{X: 768, Y: 432}) {
		t.Fatalf("expected coordinate-less scroll on Monitor 1 center (768,432), got %+v", gotPt)
	}

	// 4. Coordinate-less scroll with DisplayID="DP-2" centers on Monitor 2 tile (2560, 576).
	res, err = b.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           b.CurrentEpoch(),
		PrincipalID:     "rt-1",
		PrincipalRole:   domain.RoleRuntime,
		ActionID:        "wl-dual-scroll-dp2",
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionScroll, CoordinateLess: true, DisplayID: "DP-2", DeltaY: -120},
	})
	if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
		t.Fatalf("coordinate-less scroll on DP-2 failed: outcome=%v err=%v reason=%q", res.Outcome, err, res.Reason)
	}
	gotPt = exec.executed[len(exec.executed)-1].TargetPoint
	if gotPt != (domain.Point{X: 2560, Y: 576}) {
		t.Fatalf("expected coordinate-less scroll on DP-2 center (2560,576), got %+v", gotPt)
	}

	// 5. Gap layout where union center (1100, 300) is dead space -> coordinate-less scroll lands on Monitor 1 center (500, 300).
	gapTiles := []domain.DisplayTransform{
		{
			DisplayID:      "DP-1",
			Authorized:     true,
			TileRect:       domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
			PhysicalBounds: domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
			LogicalBounds:  domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
			ScaleFactor:    1,
		},
		{
			DisplayID:      "DP-2",
			Authorized:     true,
			TileRect:       domain.Rect{X: 1200, Y: 0, Width: 1000, Height: 600},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
			PhysicalBounds: domain.Rect{X: 1200, Y: 0, Width: 1000, Height: 600},
			LogicalBounds:  domain.Rect{X: 1200, Y: 0, Width: 1000, Height: 600},
			ScaleFactor:    1,
		},
	}
	bGap, execGap, _ := newWaylandTestBroker(t, ApprovalTierRelaxedSafe, func() domain.ObservationSnapshot {
		return makeObs(gapTiles, domain.Rect{X: 0, Y: 0, Width: 2200, Height: 600})
	})
	bGap.physicalCoords = false
	res, err = bGap.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           bGap.CurrentEpoch(),
		PrincipalID:     "rt-1",
		PrincipalRole:   domain.RoleRuntime,
		ActionID:        "wl-gap-scroll-center",
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionScroll, CoordinateLess: true, DeltaY: -120},
	})
	if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
		t.Fatalf("coordinate-less scroll on gapped dual-monitor failed: outcome=%v err=%v reason=%q", res.Outcome, err, res.Reason)
	}
	if pt := execGap.executed[0].TargetPoint; pt != (domain.Point{X: 500, Y: 300}) {
		t.Fatalf("expected coordinate-less scroll at (500,300) avoiding dead gap (1100,300), got %+v", pt)
	}

	// 6. Helper edge cases: primary-active tile preference, unknown displayID rejection, and empty-tiles fallback.
	primaryTiles := []domain.DisplayTransform{
		{DisplayID: "DP-1", LogicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864}},
		{DisplayID: "DP-2", IsPrimaryActive: true, LogicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152}},
	}
	if pt, ok := resolveWaylandDesktopScrollCenter(unionBounds, "", primaryTiles, false); !ok || pt != (domain.Point{X: 2560, Y: 576}) {
		t.Fatalf("expected primary-active tile center (2560,576), got %+v ok=%v", pt, ok)
	}
	if _, ok := resolveWaylandDesktopScrollCenter(unionBounds, "MISSING", tiles, false); ok {
		t.Fatal("expected unknown displayID with non-empty tiles to return ok=false")
	}
	if pt, ok := resolveWaylandDesktopScrollCenter(unionBounds, "", nil, false); !ok || pt != (domain.Point{X: 1792, Y: 576}) {
		t.Fatalf("expected empty-tiles fallback to union center (1792,576), got %+v ok=%v", pt, ok)
	}
}

func TestIssue54WaylandRoleMCPImageFreeObserveThenScrollSecondMonitor(t *testing.T) {
	ctx := context.Background()
	unionBounds := domain.Rect{X: 0, Y: 0, Width: 3584, Height: 1152}
	tiles := []domain.DisplayTransform{
		{
			DisplayID:      "DP-1",
			Authorized:     true,
			TileRect:       domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			PhysicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			LogicalBounds:  domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
			ScaleFactor:    1,
		},
		{
			DisplayID:      "DP-2",
			Authorized:     true,
			TileRect:       domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			CropRect:       domain.Rect{X: 0, Y: 0, Width: 2048, Height: 1152},
			PhysicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			LogicalBounds:  domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
			ScaleFactor:    1,
		},
	}
	var b *SafetyBroker
	makeObs := func() domain.ObservationSnapshot {
		w := waylandDesktopPseudoWin()
		w.Bounds = unionBounds
		ep := uint64(1)
		if b != nil {
			ep = b.CurrentEpoch()
		}
		obs := desktopObs(ep, 1, 1, w, nil)
		obs.Layout = domain.CompositionLayout{
			TopologyRevision: 1,
			EncodedSize:      domain.Size{Width: 3584, Height: 1152},
			Tiles:            tiles,
		}
		return obs
	}

	var exec *fakeExecutor
	b, exec, _ = newWaylandTestBroker(t, ApprovalTierRelaxedSafe, makeObs)
	b.physicalCoords = false
	b.observerFn = func(_ context.Context, includeImage bool, _ int) (domain.ObservationSnapshot, error) {
		if includeImage {
			t.Fatal("test must not request image observation")
		}
		return makeObs(), nil
	}
	b.OnPrincipalDisconnect("rt-1")
	caller := ipc.VerifiedPrincipal{PrincipalID: "mcp-54", Role: domain.RoleMCP}
	if err := b.AcquireWriteLease(caller.PrincipalID, caller.Role); err != nil {
		t.Fatalf("AcquireWriteLease: %v", err)
	}

	// 1. Image-free Observe mints token covering both tiles -> scroll on Monitor 2 (2560,500) succeeds.
	obsResp, err := b.Observe(ctx, caller, ipc.BrokerObserveRequest{IncludeImage: false})
	if err != nil || obsResp.Redacted || obsResp.ObservationID == "" {
		t.Fatalf("Observe(image=false) failed: resp=%+v err=%v", obsResp, err)
	}
	res, err := b.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           b.CurrentEpoch(),
		PrincipalID:     caller.PrincipalID,
		PrincipalRole:   caller.Role,
		ActionID:        "wl-54-mcp-scroll-m2",
		ObservationID:   obsResp.ObservationID,
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionScroll, TargetPoint: domain.Point{X: 2560, Y: 500}, DeltaY: -120},
	})
	if err != nil || (res.Outcome != domain.OutcomeSubmitted && res.Outcome != domain.OutcomeVerified) {
		t.Fatalf("MCP scroll at (2560,500) after image-free Observe failed: outcome=%v err=%v reason=%q", res.Outcome, err, res.Reason)
	}
	if len(exec.executed) != 1 {
		t.Fatalf("expected 1 executed scroll, got %d", len(exec.executed))
	}

	// 2. Dead-space gap (500,1000) still fails closed even after image-free dual-tile Observe.
	obsResp2, err := b.Observe(ctx, caller, ipc.BrokerObserveRequest{IncludeImage: false})
	if err != nil || obsResp2.Redacted || obsResp2.ObservationID == "" {
		t.Fatalf("second Observe(image=false) failed: resp=%+v err=%v", obsResp2, err)
	}
	if _, err := b.Propose(ctx, domain.ActionProposal{
		SessionID:       "s-desktop",
		Epoch:           b.CurrentEpoch(),
		PrincipalID:     caller.PrincipalID,
		PrincipalRole:   caller.Role,
		ActionID:        "wl-54-mcp-scroll-gap",
		ObservationID:   obsResp2.ObservationID,
		DisplayRevision: 1,
		TargetRevision:  1,
		Action:          domain.Action{Kind: domain.ActionScroll, TargetPoint: domain.Point{X: 500, Y: 1000}, DeltaY: -120},
	}); !errors.Is(err, ErrTargetVerification) || !strings.Contains(err.Error(), "outside active Wayland displays") {
		t.Fatalf("expected dead-space gap rejection, got %v", err)
	}
}
