//go:build mas || msstore

package runtimehost

import (
	"context"
	"errors"
	"log/slog"

	"github.com/web-casa/divemakeup/internal/ipc"
)

// ErrCLIBridgeUnsupportedOnStore is returned fail-closed on Mac App Store and Microsoft Store builds,
// where spawning external CLI subprocesses is compile-time excluded (zero os/exec imports).
var ErrCLIBridgeUnsupportedOnStore = errors.New("cli-bridge: CLI subscription bridges are disabled in Store builds")

// CLIBridgeSupportedOnBuild reports whether official CLI bridges are compiled into this binary.
func CLIBridgeSupportedOnBuild() bool {
	return false
}

func classifyBuildSpecificBridgeSentinel(_ error) (CLIBridgeErrorKind, bool) {
	return "", false
}

// BridgeManager is a compile-time fail-closed stub on Store builds (zero os/exec imports).
type BridgeManager struct{}

// NewBridgeManager returns a stub BridgeManager that refuses all CLI subprocess operations.
func NewBridgeManager() *BridgeManager {
	return &BridgeManager{}
}

// Discover returns nil on Store builds where external CLI bridges are compile-time disabled.
func (m *BridgeManager) Discover(_ bool) []ipc.CLIBridgeAgentStatus {
	return nil
}

// Probe always fails closed on Store builds without spawning any process.
func (m *BridgeManager) Probe(_ context.Context, agentID, _ string, _ bool) (CLIBridgeProbeResponse, error) {
	return CLIBridgeProbeResponse{
		SupportedOnBuild: false,
		Agent: ipc.CLIBridgeAgentStatus{
			ID:        agentID,
			ErrorKind: string(CLIBridgeErrorUnavailable),
			ErrorText: ErrCLIBridgeUnsupportedOnStore.Error(),
		},
		ErrorKind: string(CLIBridgeErrorUnavailable),
		ErrorText: ErrCLIBridgeUnsupportedOnStore.Error(),
	}, ErrCLIBridgeUnsupportedOnStore
}

// ExecuteTurn always fails closed on Store builds without spawning any process.
func (m *BridgeManager) ExecuteTurn(_ context.Context, req CLIBridgeTurnRequest) (CLIBridgeTurnResponse, error) {
	return CLIBridgeTurnResponse{
		SupportedOnBuild: false,
		RequestTag:       req.RequestTag,
		ErrorKind:        string(CLIBridgeErrorUnavailable),
		ErrorText:        ErrCLIBridgeUnsupportedOnStore.Error(),
	}, ErrCLIBridgeUnsupportedOnStore
}

// CancelTag always returns false on Store builds.
func (m *BridgeManager) CancelTag(_ string) bool {
	return false
}

// CloseTask is a no-op on Store builds.
func (m *BridgeManager) CloseTask(_ string) {}

// InvalidateProbeCache is a no-op on Store builds.
func (m *BridgeManager) InvalidateProbeCache(_ ...string) {}

// WithCLIBridgeTaskID returns ctx unchanged on Store builds.
func WithCLIBridgeTaskID(ctx context.Context, _ string) context.Context { return ctx }

// Close is a no-op on Store builds.
func (m *BridgeManager) Close() {}

// Handle always fails closed on Store builds without spawning any process.
func (m *BridgeManager) Handle(_ context.Context, req ipc.CLIBridgeRequest) ipc.CLIBridgeResponse {
	return ipc.CLIBridgeResponse{
		SupportedOnBuild: false,
		RequestTag:       req.RequestTag,
		ErrorKind:        string(CLIBridgeErrorUnavailable),
		ErrorText:        ErrCLIBridgeUnsupportedOnStore.Error(),
	}
}

// ExecutePlannerCLIBridge always fails closed on Store builds without spawning any process or HTTP call.
func ExecutePlannerCLIBridge(_ context.Context, _, _, _ string, _ bool) (string, error) {
	return "", ErrCLIBridgeUnsupportedOnStore
}

// ExecutePlannerCLIBridgeWithImage always fails closed on Store builds without spawning any process or HTTP call.
func ExecutePlannerCLIBridgeWithImage(_ context.Context, _, _, _ string, _ []byte, _ string, _, _ bool) (string, error) {
	return "", ErrCLIBridgeUnsupportedOnStore
}

// RunReadOnlyBridgeServer always fails closed on Store builds.
func RunReadOnlyBridgeServer(_ context.Context, _, _ string, _ int, _ string, _ *slog.Logger) error {
	return ErrCLIBridgeUnsupportedOnStore
}
