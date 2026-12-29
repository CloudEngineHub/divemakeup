package launcher

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"testing"

	"github.com/web-casa/divemakeup/internal/brokerhost"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestV0715UserIntentsUndoTCCAndPracticeApproval(t *testing.T) {
	uiVP := ipc.VerifiedPrincipal{
		PrincipalID: "ui-1",
		Role:        domain.RoleUI,
		InstanceGen: 1,
	}

	t.Run("undo_without_active_broker_returns_empty", func(t *testing.T) {
		o := &Orchestrator{mode: "tutor", approvalTier: "standard"}
		raw, _ := json.Marshal(ipc.UserIntentRequest{Action: "undo_last_action"})
		res, err := o.handleControlIPC(context.Background(), uiVP, ipc.MsgUserIntent, raw)
		if err != nil {
			t.Fatalf("undo_last_action failed: %v", err)
		}
		resp := res.(ipc.UserIntentResponse)
		if resp.UndoResult == nil || resp.UndoResult.Status != "empty" {
			t.Fatalf("expected empty UndoResult when broker inactive, got %+v", resp.UndoResult)
		}
	})

	t.Run("undo_routes_to_live_inprocess_broker", func(t *testing.T) {
		hb, err := brokerhost.Start(context.Background(), brokerhost.HostedConfig{
			DisableLocalIPC:        true,
			DBPath:                 t.TempDir() + "/broker.db",
			SessionID:              "undo-test",
			LedgerSnapshotPath:     t.TempDir() + "/ledger.json",
			ApprovalTier:           "standard",
			AllowedBinDir:          t.TempDir(),
			RequireHealthyTakeover: false,
			InProcessApproval:      noopInProcessApproval{},
		})
		if err != nil {
			t.Fatalf("brokerhost.Start: %v", err)
		}
		defer func() { _ = hb.Close(context.Background()) }()

		o := &Orchestrator{
			mode:         "controlled_exec",
			approvalTier: "standard",
			hostedBroker: hb,
		}
		raw, _ := json.Marshal(ipc.UserIntentRequest{Action: "undo_last_action"})
		res, err := o.handleControlIPC(context.Background(), uiVP, ipc.MsgUserIntent, raw)
		if err != nil {
			t.Fatalf("undo_last_action failed: %v", err)
		}
		resp := res.(ipc.UserIntentResponse)
		if !resp.BrokerReady || resp.UndoResult == nil || resp.UndoResult.Status == "" {
			t.Fatalf("unexpected in-process undo result: %+v", resp)
		}
	})

	t.Run("reset_macos_tcc_permission_validation_and_runner", func(t *testing.T) {
		var gotArgs [][]string
		o := &Orchestrator{
			mode:         "tutor",
			approvalTier: "standard",
			tccResetRunner: func(_ context.Context, args []string) error {
				gotArgs = append(gotArgs, slices.Clone(args))
				return nil
			},
		}
		badRaw, _ := json.Marshal(ipc.UserIntentRequest{Action: "reset_macos_tcc_permission", Target: "microphone"})
		if _, err := o.handleControlIPC(context.Background(), uiVP, ipc.MsgUserIntent, badRaw); err == nil {
			t.Fatal("expected unsupported TCC target to fail")
		}
		for _, tc := range []struct {
			target  string
			service string
		}{
			{"accessibility", "Accessibility"},
			{"screen_recording", "ScreenCapture"},
		} {
			raw, _ := json.Marshal(ipc.UserIntentRequest{Action: "reset_macos_tcc_permission", Target: tc.target})
			res, err := o.handleControlIPC(context.Background(), uiVP, ipc.MsgUserIntent, raw)
			if err != nil {
				t.Fatalf("reset_macos_tcc_permission(%s) failed: %v", tc.target, err)
			}
			resp := res.(ipc.UserIntentResponse)
			if runtime.GOOS == "darwin" {
				if len(gotArgs) == 0 || !slices.Equal(gotArgs[len(gotArgs)-1], []string{"reset", tc.service, "com.webcasa.divemakeup"}) {
					t.Fatalf("unexpected tccutil args: %v", gotArgs)
				}
			} else if resp.Detail == "" {
				t.Fatalf("expected non-empty unsupported detail on %s", runtime.GOOS)
			}
		}
	})

	t.Run("practice_approval_no_mutation", func(t *testing.T) {
		o := &Orchestrator{mode: "tutor", approvalTier: "standard"}
		raw, _ := json.Marshal(ipc.UserIntentRequest{Action: "practice_approval"})
		res, err := o.handleControlIPC(context.Background(), uiVP, ipc.MsgUserIntent, raw)
		if err != nil {
			t.Fatalf("practice_approval failed: %v", err)
		}
		resp := res.(ipc.UserIntentResponse)
		if resp.Detail != "practice_approval_ready" || resp.Mode != "tutor" {
			t.Fatalf("unexpected practice_approval response: %+v", resp)
		}
	})
}
