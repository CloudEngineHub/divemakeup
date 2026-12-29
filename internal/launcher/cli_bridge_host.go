//go:build !mas && !msstore

package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/runtimehost"
)

type cliBridgeHostState struct {
	bridgeOpMu sync.Mutex
	bridgeMgr  *runtimehost.BridgeManager
}

func (o *Orchestrator) getCLIBridgeManager() *runtimehost.BridgeManager {
	o.bridgeOpMu.Lock()
	defer o.bridgeOpMu.Unlock()

	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return nil
	}
	if o.bridgeMgr == nil {
		o.bridgeMgr = runtimehost.NewBridgeManager()
	}
	return o.bridgeMgr
}

func (o *Orchestrator) closeCLIBridge() {
	o.bridgeOpMu.Lock()
	mgr := o.bridgeMgr
	o.bridgeMgr = nil
	o.bridgeOpMu.Unlock()
	if mgr != nil {
		mgr.Close()
	}
}

func (o *Orchestrator) handleCLIBridge(ctx context.Context, payload []byte) (any, error) {
	var req ipc.CLIBridgeRequest
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, fmt.Errorf("launcher: decode cli bridge request: %w", err)
		}
	}
	if len(req.ImagePNG) > ipc.MaxCLIBridgeImageBytes {
		return nil, fmt.Errorf("launcher: cli bridge image exceeds %d bytes", ipc.MaxCLIBridgeImageBytes)
	}
	if len(req.ImagePNG) > 0 && !req.PrivacyCertified {
		return nil, errors.New("launcher: cli bridge image attachment requires privacy exclusion certification")
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	// Avoid allocating a BridgeManager just to cancel when none is active.
	if action == "cancel" {
		o.bridgeOpMu.Lock()
		mgr := o.bridgeMgr
		o.bridgeOpMu.Unlock()
		if mgr == nil {
			return ipc.CLIBridgeResponse{SupportedOnBuild: true, RequestTag: req.RequestTag}, nil
		}
		return mgr.Handle(ctx, req), nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mgr := o.getCLIBridgeManager()
	if mgr == nil {
		return nil, errors.New("launcher: orchestrator closed")
	}

	if action == "turn" {
		if strings.TrimSpace(req.RequestTag) == "" {
			var b [8]byte
			if _, rErr := rand.Read(b[:]); rErr == nil {
				req.RequestTag = "cb-" + hex.EncodeToString(b[:])
			} else {
				req.RequestTag = fmt.Sprintf("cb-%d", time.Now().UnixNano())
			}
		}
		resp := mgr.Handle(ctx, req)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return resp, nil
	}

	return mgr.Handle(ctx, req), nil
}
