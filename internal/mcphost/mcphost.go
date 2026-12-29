package mcphost

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
	"github.com/web-casa/divemakeup/internal/mcpserver"
	"github.com/web-casa/divemakeup/internal/platform"
)

// RunStdioWithBackend serves the official Go MCP SDK server over stdio using backend.
// STRICT RULE: os.Stdout is reserved exclusively for MCP JSON-RPC frames; all logs go to os.Stderr.
func RunStdioWithBackend(ctx context.Context, backend mcpserver.Backend) error {
	srv, err := mcpserver.NewServer(backend)
	if err != nil {
		return fmt.Errorf("init MCP server: %w", err)
	}
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		return fmt.Errorf("dive-mcp stdio server exited with error: %w", err)
	}
	return nil
}

// RunCLI runs the zero-MyGo, zero-broker, zero-store stdio MCP adapter CLI against args
// (without the program name) and returns the process exit code instead of calling os.Exit directly.
// It forwards proposals and ACL-checked task/VFS calls to the single login-session SafetyBroker
// over strongly authenticated local AF_UNIX IPC.
// STRICT RULE: os.Stdout is reserved exclusively for MCP JSON-RPC frames; all logs go to os.Stderr.
func RunCLI(args []string) int {
	platform.IgnoreSIGPIPE()
	fs := flag.NewFlagSet("dive-mcp", flag.ContinueOnError)
	fs.SetOutput(platform.NewSafeStderrWriter(os.Stderr))
	ticketFile := fs.String("ticket-file", "", "One-shot 0600 IPC ticket file provisioned by dive-broker")
	ticketPointer := fs.String("ticket-pointer", "", "One-shot pointer file written by dive-launcher with the broker-assigned ticket path (keeps os.Stdin pure for MCP JSON-RPC)")
	heartbeat := fs.Duration("heartbeat", 5*time.Second, "Authenticated broker status heartbeat interval")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	logger := slog.New(slog.NewTextHandler(platform.NewSafeStderrWriter(os.Stderr), nil))

	// Emit a minimal JSON-RPC capability probe banner only when explicitly requested via env.
	if os.Getenv("DIVEMAKEUP_MCP_SELFCHECK") == "1" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"jsonrpc": "2.0",
			"method":  "divemakeup/ready",
			"params": map[string]any{
				"server":                     mcpserver.ServerName,
				"version":                    mcpserver.ServerVersion,
				"role":                       domain.RoleMCP,
				"annotations_trusted_policy": false,
				"direct_sqlite_access":       false,
			},
		})
		return 0
	}

	if *heartbeat <= 0 || *heartbeat > 10*time.Second {
		logger.Error("fail-closed: -heartbeat must be between 1ms and 10s (must be below broker 15s idle read deadline)")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	resolvedTicket := *ticketFile
	if *ticketPointer != "" {
		p, err := ipc.WaitAndConsumeTicketPointer(ctx, *ticketPointer, 8*time.Second)
		if err != nil {
			logger.Error("fail-closed: wait for MCP ticket pointer failed", "err", err)
			return 1
		}
		resolvedTicket = p
	}
	if resolvedTicket == "" {
		logger.Error("fail-closed: -ticket-file or -ticket-pointer is required to connect to SafetyBroker (or set DIVEMAKEUP_MCP_SELFCHECK=1)")
		return 1
	}

	ticket, secret, err := ipc.ConsumeTicketFile(resolvedTicket)
	if err != nil {
		logger.Error("consume MCP IPC ticket failed", "err", err)
		return 1
	}
	if ticket.Role != domain.RoleMCP {
		clear(secret)
		logger.Error("fail-closed: ticket role is not mcp", "role", ticket.Role)
		return 1
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := ipc.Dial(dialCtx, ticket.SocketPath, ticket.PrincipalID, secret)
	dialCancel()
	clear(secret)
	if err != nil {
		logger.Error("dial SafetyBroker IPC failed", "err", err)
		return 1
	}

	backend, err := mcpserver.NewIPCBackend(ctx, client, *heartbeat)
	if err != nil {
		_ = client.Close()
		logger.Error("init MCP IPC backend failed", "err", err)
		return 1
	}
	defer func() { _ = backend.Close() }()

	logger.Info("dive-mcp serving official MCP stdio transport",
		"principal", ticket.PrincipalID,
		"role", domain.RoleMCP,
	)
	if err := RunStdioWithBackend(ctx, backend); err != nil {
		logger.Error("dive-mcp stdio server exited with error", "err", err)
		return 1
	}
	return 0
}
