package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Bridge provides in-process MCP sessions backed by DiscoPanel's RPC mux and RBAC enforcer.
// It works independently of whether the external /mcp HTTP endpoint is enabled.
type Bridge struct {
	catalog  *Catalog
	invoker  Invoker
	enforcer *rbac.Enforcer
}

// Session holds an active in-memory MCP client/server session scoped to one caller.
type Session struct {
	Client *sdkmcp.ClientSession
	server *sdkmcp.ServerSession
}

// Close closes both sides of the in-memory MCP session.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	if s.Client != nil {
		if err := s.Client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.server != nil {
		if err := s.server.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// NewBridge creates an in-process MCP bridge targeting rpcMux.
func NewBridge(rpcMux http.Handler, enforcer *rbac.Enforcer) (*Bridge, error) {
	catalog, err := NewCatalog()
	if err != nil {
		return nil, fmt.Errorf("failed to build MCP API catalog: %w", err)
	}
	return &Bridge{
		catalog:  catalog,
		invoker:  NewHTTPInvoker(rpcMux, catalog),
		enforcer: enforcer,
	}, nil
}

// Catalog returns the shared MCP operation catalog for policy inspection.
func (b *Bridge) Catalog() *Catalog {
	if b == nil {
		return nil
	}
	return b.catalog
}

// Connect establishes a caller-scoped in-memory MCP session gated by caps.
func (b *Bridge) Connect(ctx context.Context, caller Caller, caps CapabilitySet) (*Session, error) {
	if b == nil {
		return nil, errors.New("MCP bridge is not initialized")
	}

	if caller.SourcePrefix == "" {
		caller.SourcePrefix = "discoai"
	}

	version := config.AppVersion()
	if version == "" {
		version = "dev"
	}

	mcpServer := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "discopanel",
		Version: version,
	}, &sdkmcp.ServerOptions{
		Instructions: "DiscoPanel Minecraft server management MCP server.",
	})

	mcpServer.AddReceivingMiddleware(func(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
		return func(reqCtx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
			return next(withCaller(reqCtx, caller), method, req)
		}
	})

	registerCuratedTools(mcpServer, b.catalog, b.invoker, b.enforcer, caller.User, caps)
	registerDocTools(mcpServer)
	registerAPITools(mcpServer, b.catalog, b.invoker, b.enforcer, caller.User, caps)
	registerResources(mcpServer, b.catalog, b.invoker, b.enforcer, caller.User)

	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()

	serverSession, err := mcpServer.Connect(ctx, serverTransport, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to connect in-memory MCP server: %w", err)
	}

	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "discoai",
		Version: version,
	}, nil)

	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		_ = serverSession.Close()
		return nil, fmt.Errorf("failed to connect in-memory MCP client: %w", err)
	}

	return &Session{
		Client: clientSession,
		server: serverSession,
	}, nil
}
