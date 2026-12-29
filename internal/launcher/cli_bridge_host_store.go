//go:build mas || msstore

package launcher

import (
	"context"

	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/runtimehost"
)

type cliBridgeHostState struct{}

func (o *Orchestrator) getCLIBridgeManager() *runtimehost.BridgeManager { return nil }

func (o *Orchestrator) closeCLIBridge() {}

func (o *Orchestrator) handleCLIBridge(_ context.Context, _ []byte) (any, error) {
	return ipc.CLIBridgeResponse{
		SupportedOnBuild: false,
		ErrorText:        "CLI bridges are disabled in Store builds",
	}, nil
}
