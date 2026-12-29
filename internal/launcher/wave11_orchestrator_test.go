package launcher

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestMCPConfigForHostFormats(t *testing.T) {
	exe := `/Applications/Dive Makeup.app/Contents/MacOS/dive-launcher`

	for _, host := range []string{"", "default", "claude", "claude_desktop", "cursor", "antigravity", "agy"} {
		out, err := MCPConfigForHost(exe, host)
		if err != nil {
			t.Fatalf("MCPConfigForHost(%q) failed: %v", host, err)
		}
		var parsed struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("host %q invalid JSON: %v\n%s", host, err, out)
		}
		srv := parsed.MCPServers["divemakeup"]
		if srv.Command != exe || len(srv.Args) != 1 || srv.Args[0] != "--mcp-stdio" {
			t.Fatalf("host %q unexpected entry: %+v", host, srv)
		}
		if strings.Contains(out, "secret") || strings.Contains(out, "ticket") || strings.Contains(out, "bearer") {
			t.Fatalf("host %q leaked sensitive keyword: %s", host, out)
		}
	}

	codex, err := MCPConfigForHost(exe, "codex")
	if err != nil {
		t.Fatalf("codex failed: %v", err)
	}
	if !strings.Contains(codex, "[mcp_servers.divemakeup]") || !strings.Contains(codex, `args = ["--mcp-stdio"]`) {
		t.Fatalf("unexpected codex TOML:\n%s", codex)
	}

	oc, err := MCPConfigForHost(exe, "opencode")
	if err != nil {
		t.Fatalf("opencode failed: %v", err)
	}
	var ocParsed struct {
		MCP map[string]struct {
			Type    string   `json:"type"`
			Command []string `json:"command"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(oc), &ocParsed); err != nil {
		t.Fatalf("opencode invalid JSON: %v\n%s", err, oc)
	}
	entry := ocParsed.MCP["divemakeup"]
	if entry.Type != "local" || len(entry.Command) != 2 || entry.Command[0] != exe || entry.Command[1] != "--mcp-stdio" {
		t.Fatalf("unexpected opencode entry: %+v", entry)
	}

	allOut, err := MCPConfigForHost(exe, "all")
	if err != nil {
		t.Fatalf("all failed: %v", err)
	}
	var bundle map[string]json.RawMessage
	if err := json.Unmarshal([]byte(allOut), &bundle); err != nil {
		t.Fatalf("all invalid JSON: %v\n%s", err, allOut)
	}
	for _, key := range []string{"antigravity", "claude_desktop", "cursor", "codex_toml", "opencode"} {
		if len(bundle[key]) == 0 {
			t.Fatalf("bundle missing key %q: %s", key, allOut)
		}
	}

	if _, err := MCPConfigForHost(exe, "unknown-host"); err == nil {
		t.Fatal("expected error for unknown MCP host")
	}
}

func TestOrchestratorWindowLockAndLocalSTTIntentRouting(t *testing.T) {
	binDir := t.TempDir()
	createStubBinaries(t, binDir)
	rtDir, err := os.MkdirTemp("", "dl-w11-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(rtDir) }()

	orch, err := New(Config{
		BinDir:     binDir,
		RuntimeDir: rtDir,
		StateDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("New orchestrator: %v", err)
	}
	defer func() { _ = orch.Close(context.Background()) }()

	vp := ipc.VerifiedPrincipal{
		PrincipalID: "ui-test-1",
		Role:        domain.RoleUI,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: orch.Binaries().Dive},
	}

	callIntent := func(req ipc.UserIntentRequest) (ipc.UserIntentResponse, error) {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal intent: %v", err)
		}
		res, err := orch.handleControlIPC(context.Background(), vp, ipc.MsgUserIntent, raw)
		if err != nil {
			return ipc.UserIntentResponse{}, err
		}
		return res.(ipc.UserIntentResponse), nil
	}

	// Status must include LocalSTT payload and LauncherExePath.
	stResp, err := callIntent(ipc.UserIntentRequest{Action: "status"})
	if err != nil {
		t.Fatalf("status intent failed: %v", err)
	}
	if stResp.LauncherExePath == "" {
		t.Fatal("expected LauncherExePath populated on status response")
	}
	snapPayload := (execTaskSnapshot{
		state:            "completed",
		costNanoUSD:      123456,
		costTokens:       789,
		costPricedReqs:   2,
		costUnpricedReqs: 1,
	}).toPayload()
	if snapPayload.CostNanoUSD != 123456 || snapPayload.CostTokens != 789 || snapPayload.CostPricedReqs != 2 || snapPayload.CostUnpricedReqs != 1 {
		t.Fatalf("unexpected cost telemetry payload: %+v", snapPayload)
	}
	if stResp.LocalSTT == nil {
		t.Fatal("expected LocalSTT payload on status response")
	}
	if stResp.LocalSTT.Supported != (!buildflags.DisableExternalRuntimeDownload) {
		t.Fatalf("unexpected LocalSTT.Supported=%v (DisableExternalRuntimeDownload=%v)",
			stResp.LocalSTT.Supported, buildflags.DisableExternalRuntimeDownload)
	}

	// set_window_lock fails closed when broker is inactive.
	if _, err := callIntent(ipc.UserIntentRequest{Action: "set_window_lock", WindowLockEnabled: true}); err == nil {
		t.Fatal("expected set_window_lock to fail when broker is inactive")
	}

	// local_stt_* actions fail cleanly instead of panicking when localSTT is nil.
	savedSTT := orch.localSTT
	orch.localSTT = nil
	for _, action := range []string{"local_stt_download", "local_stt_cancel_download", "local_stt_start", "local_stt_stop"} {
		if _, err := callIntent(ipc.UserIntentRequest{Action: action}); err == nil {
			t.Fatalf("expected %s to fail cleanly when localSTT is nil", action)
		}
	}
	orch.localSTT = savedSTT

	// local_stt_* actions route to LocalSTTManager cleanly.
	if _, err := callIntent(ipc.UserIntentRequest{Action: "local_stt_download", STTModelID: "does-not-exist"}); err == nil {
		t.Fatal("expected local_stt_download with invalid model to fail")
	}
	if cancelResp, err := callIntent(ipc.UserIntentRequest{Action: "local_stt_cancel_download"}); err != nil || cancelResp.LocalSTT == nil {
		t.Fatalf("local_stt_cancel_download unexpected: %+v err=%v", cancelResp, err)
	}
	if _, err := callIntent(ipc.UserIntentRequest{Action: "local_stt_start", STTModelID: "sensevoice-small-int8"}); err == nil {
		t.Fatal("expected local_stt_start without assets to fail")
	}
	if stopResp, err := callIntent(ipc.UserIntentRequest{Action: "local_stt_stop"}); err != nil || stopResp.LocalSTT == nil {
		t.Fatalf("local_stt_stop unexpected: %+v err=%v", stopResp, err)
	}

	if buildflags.DisableControlledExecution {
		return
	}

	// Attach a real in-process HostedBroker to verify set_window_lock forwarding and status fields.
	hb := startTestHostedBroker(t, rtDir, binDir, "standard")
	orch.mu.Lock()
	orch.mode = "controlled_exec"
	orch.hostedBroker = hb
	orch.mu.Unlock()

	stResp, err = callIntent(ipc.UserIntentRequest{Action: "status"})
	if err != nil || !stResp.BrokerReady {
		t.Fatalf("status with in-process broker failed: st=%+v err=%v", stResp, err)
	}
	unlockResp, err := callIntent(ipc.UserIntentRequest{Action: "set_window_lock", WindowLockEnabled: false})
	if err != nil {
		t.Fatalf("set_window_lock(false) failed: %v", err)
	}
	if unlockResp.WindowLockEnabled || unlockResp.LockedWindowID != "" || !unlockResp.BrokerReady {
		t.Fatalf("expected unlocked response with BrokerReady=true, got %+v", unlockResp)
	}

	orch.mu.Lock()
	orch.hostedBroker = nil
	orch.mode = "tutor"
	orch.mu.Unlock()
}
