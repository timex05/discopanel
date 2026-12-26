package rpc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/internal/rpc/services"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type tokenTransport struct {
	token string
	base  http.RoundTripper
}

func (t *tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if t.token != "" {
		clone.Header.Set("Authorization", "Bearer "+t.token)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

// Verifies internal/mcp integrates directly with rpc.Server's real auth and redact interceptors.
func TestMCPIntegrationWithRPCInterceptors(t *testing.T) {
	s := testRig(t)
	adminTok := seedUser(t, s, "boss", "admin")
	userTok := seedUser(t, s, "player", "user")

	rpcMux := http.NewServeMux()
	opts := []connect.HandlerOption{
		connect.WithInterceptors(s.loggingInterceptor(), s.authInterceptor(), s.redactInterceptor()),
	}
	userPath, userHandler := discopanelv1connect.NewUserServiceHandler(services.NewUserService(s.store, s.authManager, s.log), opts...)
	rpcMux.Handle(userPath, userHandler)

	mcpHandler, err := mcp.NewHandler(rpcMux, s.authManager, s.enforcer, &config.MCPConfig{Enabled: true}, false, s.log)
	must(t, err)

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	connectMCP := func(token string) *sdkmcp.ClientSession {
		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "rpc-test", Version: "1.0.0"}, nil)
		sess, err := client.Connect(context.Background(), &sdkmcp.StreamableClientTransport{
			Endpoint:             ts.URL + "/mcp",
			DisableStandaloneSSE: true,
			MaxRetries:           -1,
			HTTPClient:           &http.Client{Transport: &tokenTransport{token: token}},
		}, nil)
		must(t, err)
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}

	ctx := context.Background()

	// Admin lists users via api_call_read and gets redacted users back
	adminSess := connectMCP(adminTok)
	res, err := adminSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "api_call_read",
		Arguments: map[string]any{"operation": "UserService.ListUsers"},
	})
	must(t, err)
	if res.IsError {
		t.Fatalf("admin call failed: %+v", res.Content)
	}
	body := res.Content[0].(*sdkmcp.TextContent).Text
	if !strings.Contains(body, "boss") || !strings.Contains(body, "player") {
		t.Fatalf("expected seeded users in response: %s", body)
	}

	// Non-admin calling UserService.ListUsers through api_call_read is rejected by real authInterceptor
	userSess := connectMCP(userTok)
	denyRes, err := userSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "api_call_read",
		Arguments: map[string]any{"operation": "UserService.ListUsers"},
	})
	must(t, err)
	if !denyRes.IsError {
		t.Fatalf("expected non-admin UserService.ListUsers to fail")
	}
	if !strings.Contains(denyRes.Content[0].(*sdkmcp.TextContent).Text, "permission_denied") {
		t.Fatalf("expected permission_denied, got %s", denyRes.Content[0].(*sdkmcp.TextContent).Text)
	}

	// Ensure unused v1 import is exercised via direct user verification
	u, err := s.store.GetUser(ctx, "boss")
	must(t, err)
	if u.AuthProvider != v1.AuthProvider_AUTH_PROVIDER_LOCAL {
		t.Fatalf("unexpected provider %v", u.AuthProvider)
	}
}
