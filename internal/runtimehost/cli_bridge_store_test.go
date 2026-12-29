//go:build mas || msstore

package runtimehost

import (
	"context"
	"errors"
	"testing"

	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestCLIBridgeStoreBuildDisabledFailClosed(t *testing.T) {
	if CLIBridgeSupportedOnBuild() {
		t.Fatal("expected CLIBridgeSupportedOnBuild() == false on Store builds")
	}
	if _, err := ExecutePlannerCLIBridge(context.Background(), "codex", "", "hello", false); !errors.Is(err, ErrCLIBridgeUnsupportedOnStore) {
		t.Fatalf("expected ErrCLIBridgeUnsupportedOnStore from ExecutePlannerCLIBridge, got %v", err)
	}
	if err := RunReadOnlyBridgeServer(context.Background(), "", "", 0, "", nil); !errors.Is(err, ErrCLIBridgeUnsupportedOnStore) {
		t.Fatalf("expected ErrCLIBridgeUnsupportedOnStore from RunReadOnlyBridgeServer, got %v", err)
	}
	mgr := NewBridgeManager()
	defer mgr.Close()
	if agents := mgr.Discover(true); len(agents) != 0 {
		t.Fatalf("expected no discovered agents on Store build, got %+v", agents)
	}
	if resp, err := mgr.Probe(context.Background(), "codex", "", true); !errors.Is(err, ErrCLIBridgeUnsupportedOnStore) || resp.SupportedOnBuild || resp.ErrorKind != string(CLIBridgeErrorUnavailable) || resp.Agent.ErrorKind != string(CLIBridgeErrorUnavailable) {
		t.Fatalf("expected store probe fail-closed, got resp=%+v err=%v", resp, err)
	}
	if resp, err := mgr.ExecuteTurn(context.Background(), CLIBridgeTurnRequest{AgentID: "codex", Prompt: "hello"}); !errors.Is(err, ErrCLIBridgeUnsupportedOnStore) || resp.SupportedOnBuild || resp.ErrorKind != string(CLIBridgeErrorUnavailable) {
		t.Fatalf("expected store execute turn fail-closed, got resp=%+v err=%v", resp, err)
	}
	if mgr.CancelTag("tag-1") {
		t.Fatal("expected CancelTag == false on Store build")
	}
	if hResp := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "discover"}); hResp.SupportedOnBuild || hResp.ErrorText == "" || hResp.ErrorKind != string(CLIBridgeErrorUnavailable) {
		t.Fatalf("expected store Handle fail-closed, got %+v", hResp)
	}
}
