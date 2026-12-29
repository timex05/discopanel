package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/auth"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/metrics"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/internal/rpc/handlers"
	"github.com/discohaus/discopanel/internal/rpc/services"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	"github.com/discohaus/discopanel/pkg/protometa"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickheyer/protogorm"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

type testEnv struct {
	store       *storage.Store
	authManager *auth.Manager
	enforcer    *rbac.Enforcer
	log         *logger.Logger
	rpcMux      *http.ServeMux
	serverDir   string
}

func newTestEnv(t *testing.T, authEnabled, anonAccess bool) *testEnv {
	t.Helper()
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "mcp.db")
	cfg.Database.AutoMigrate = true
	cfg.Auth.SessionTimeout = 3600
	cfg.Auth.Local.Enabled = authEnabled
	cfg.Auth.AnonymousAccess = anonAccess

	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.SeedSystemRoles(); err != nil {
		t.Fatal(err)
	}
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := enforcer.SeedDefaultPolicies(anonAccess); err != nil {
		t.Fatal(err)
	}
	authManager, err := auth.NewManager(store, enforcer, &cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	log := logger.New()

	serverDir := t.TempDir()
	ctx := context.Background()
	for _, srv := range []*v1.Server{
		{Id: "srv-1", Name: "Survival", DataPath: serverDir, McVersion: "1.21.4", ModLoader: v1.ModLoader_MOD_LOADER_PAPER},
		{Id: "srv-2", Name: "Creative", DataPath: t.TempDir(), McVersion: "1.21.4", ModLoader: v1.ModLoader_MOD_LOADER_VANILLA},
	} {
		if err := store.CreateServer(ctx, srv); err != nil {
			t.Fatal(err)
		}
	}

	env := &testEnv{
		store:       store,
		authManager: authManager,
		enforcer:    enforcer,
		log:         log,
		rpcMux:      http.NewServeMux(),
		serverDir:   serverDir,
	}
	env.mountServices()
	return env
}

func (e *testEnv) seedUser(t *testing.T, name string, roles ...string) string {
	t.Helper()
	ctx := context.Background()
	user := &v1.User{
		Id:           name,
		Username:     name,
		AuthProvider: v1.AuthProvider_AUTH_PROVIDER_LOCAL,
		IsActive:     true,
		PasswordHash: "secret-bcrypt-hash",
	}
	if err := e.store.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	for _, role := range roles {
		if err := e.store.AssignRole(ctx, user.Id, role, v1.RoleSource_ROLE_SOURCE_LOCAL); err != nil {
			t.Fatal(err)
		}
	}
	tok, _, err := e.authManager.GenerateApiToken(ctx, user.Id, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (e *testEnv) authInterceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			proc := req.Spec().Procedure
			perm := protometa.Perm(proc)
			if perm.GetPublic() {
				return next(ctx, req)
			}
			user, err := e.authManager.AuthenticateFromHeader(ctx, req.Header().Get("Authorization"))
			if err != nil {
				return nil, connect.NewError(connect.CodeUnauthenticated, err)
			}
			ctx = auth.WithUser(ctx, user)
			if perm.GetSession() {
				return next(ctx, req)
			}
			if perm == nil {
				return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("missing perm"))
			}
			objectID := "*"
			if perm.ObjectIdField != "" {
				if msg, ok := req.Any().(proto.Message); ok {
					if fd := msg.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(perm.ObjectIdField)); fd != nil {
						if s := msg.ProtoReflect().Get(fd).String(); s != "" {
							objectID = s
						}
					}
				}
			}
			allowed, err := e.enforcer.Enforce(user.Roles, perm.Resource, perm.Action, objectID)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			if !allowed && perm.GetCollection() {
				allowed, err = e.enforcer.EnforceAny(user.Roles, perm.Resource, perm.Action)
				if err != nil {
					return nil, connect.NewError(connect.CodeInternal, err)
				}
			}
			if !allowed {
				return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("insufficient permissions"))
			}
			resp, err := next(ctx, req)
			if err == nil && resp != nil {
				if msg, ok := resp.Any().(proto.Message); ok {
					protogorm.Scrub(msg)
				}
			}
			return resp, err
		}
	}
}

func (e *testEnv) mountServices() {
	opts := []connect.HandlerOption{connect.WithInterceptors(e.authInterceptor())}

	userSvc := services.NewUserService(e.store, e.authManager, e.log)
	p, h := discopanelv1connect.NewUserServiceHandler(userSvc, opts...)
	e.rpcMux.Handle(p, h)

	roleSvc := services.NewRoleService(e.store, e.enforcer, e.log)
	p, h = discopanelv1connect.NewRoleServiceHandler(roleSvc, opts...)
	e.rpcMux.Handle(p, h)

	rec := metrics.NewRecorder(e.store, e.log)
	fileSvc := services.NewFileService(e.store, nil, nil, nil, rec, e.log)
	p, h = discopanelv1connect.NewFileServiceHandler(fileSvc, opts...)
	e.rpcMux.Handle(p, h)

	// Lightweight ServerService endpoints for testing server lookup, listing, logs, and mutations without Docker.
	e.rpcMux.Handle(discopanelv1connect.ServerServiceListServersProcedure, connect.NewUnaryHandler(
		discopanelv1connect.ServerServiceListServersProcedure,
		func(ctx context.Context, _ *connect.Request[v1.ListServersRequest]) (*connect.Response[v1.ListServersResponse], error) {
			servers, err := e.store.ListServers(ctx)
			if err != nil {
				return nil, err
			}
			user := auth.GetUserFromContext(ctx)
			all, _ := e.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, optionsv1.ActionType_ACTION_TYPE_READ, "*")
			if all {
				return connect.NewResponse(&v1.ListServersResponse{Servers: servers}), nil
			}
			var filtered []*v1.Server
			for _, srv := range servers {
				if ok, _ := e.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, optionsv1.ActionType_ACTION_TYPE_READ, srv.Id); ok {
					filtered = append(filtered, srv)
				}
			}
			return connect.NewResponse(&v1.ListServersResponse{Servers: filtered}), nil
		},
		opts...,
	))

	e.rpcMux.Handle(discopanelv1connect.ServerServiceGetServerProcedure, connect.NewUnaryHandler(
		discopanelv1connect.ServerServiceGetServerProcedure,
		func(ctx context.Context, req *connect.Request[v1.GetServerRequest]) (*connect.Response[v1.GetServerResponse], error) {
			srv, err := e.store.GetServer(ctx, req.Msg.Id)
			if err != nil {
				return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("server not found"))
			}
			return connect.NewResponse(&v1.GetServerResponse{Server: srv}), nil
		},
		opts...,
	))

	e.rpcMux.Handle(discopanelv1connect.ServerServiceGetServerLogsProcedure, connect.NewUnaryHandler(
		discopanelv1connect.ServerServiceGetServerLogsProcedure,
		func(_ context.Context, req *connect.Request[v1.GetServerLogsRequest]) (*connect.Response[v1.GetServerLogsResponse], error) {
			return connect.NewResponse(&v1.GetServerLogsResponse{
				Logs: []*v1.LogEntry{
					{Level: "INFO", Message: fmt.Sprintf("server %s started (tail=%d)", req.Msg.Id, req.Msg.Tail)},
				},
				Total: 1,
			}), nil
		},
		opts...,
	))

	e.rpcMux.Handle(discopanelv1connect.ServerServiceStartServerProcedure, connect.NewUnaryHandler(
		discopanelv1connect.ServerServiceStartServerProcedure,
		func(_ context.Context, _ *connect.Request[v1.StartServerRequest]) (*connect.Response[v1.StartServerResponse], error) {
			return connect.NewResponse(&v1.StartServerResponse{Status: v1.ServerStatus_SERVER_STATUS_STARTING}), nil
		},
		opts...,
	))

	e.rpcMux.Handle(discopanelv1connect.ServerServiceDeleteServerProcedure, connect.NewUnaryHandler(
		discopanelv1connect.ServerServiceDeleteServerProcedure,
		func(_ context.Context, _ *connect.Request[v1.DeleteServerRequest]) (*connect.Response[v1.DeleteServerResponse], error) {
			return connect.NewResponse(&v1.DeleteServerResponse{}), nil
		},
		opts...,
	))
}

type bearerRoundTripper struct {
	token  string
	origin string
	base   http.RoundTripper
}

func (rt *bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if rt.token != "" {
		clone.Header.Set("Authorization", "Bearer "+rt.token)
	}
	if rt.origin != "" {
		clone.Header.Set("Origin", rt.origin)
	}
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func connectClient(t *testing.T, url, token, origin string) (*sdkmcp.ClientSession, error) {
	t.Helper()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	transport := &sdkmcp.StreamableClientTransport{
		Endpoint:             url,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
		HTTPClient: &http.Client{
			Transport: &bearerRoundTripper{token: token, origin: origin},
		},
	}
	sess, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, nil
}

func toolText(t *testing.T, res *sdkmcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("empty tool result")
	}
	tc, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestCatalogCoversAllProcedures(t *testing.T) {
	cat, err := NewCatalog()
	if err != nil {
		t.Fatalf("NewCatalog failed: %v", err)
	}

	var protoCount int
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		if fd.Package() != "discopanel.v1" {
			return true
		}
		for i := range fd.Services().Len() {
			sd := fd.Services().Get(i)
			for j := range sd.Methods().Len() {
				md := sd.Methods().Get(j)
				if md.IsStreamingClient() || md.IsStreamingServer() {
					continue
				}
				proc := fmt.Sprintf("/%s/%s", sd.FullName(), md.Name())
				if IsDeniedProcedure(proc) {
					if _, ok := cat.Resolve(proc); ok {
						t.Errorf("denied procedure %s must not be present in catalog", proc)
					}
					continue
				}
				protoCount++
				op, ok := cat.Resolve(proc)
				if !ok {
					t.Errorf("procedure %s missing from catalog", proc)
					continue
				}
				switch op.Tier {
				case TierRead, TierWrite, TierDestructive:
				default:
					t.Errorf("procedure %s has invalid tier %q", proc, op.Tier)
				}
			}
		}
		return true
	})

	if protoCount == 0 || len(cat.Operations()) != protoCount {
		t.Fatalf("catalog has %d ops, non-denied proto registry has %d unary procedures", len(cat.Operations()), protoCount)
	}

	// Verify hard-denied identity, token, role, and AI-config mutations are excluded from catalog
	for _, denied := range []string{
		"/discopanel.v1.AIService/UpdateAIConfig",
		"/discopanel.v1.AIService/TestAIConnection",
		"/discopanel.v1.AIService/ListAIModels",
		"/discopanel.v1.AuthService/CreateAPIToken",
		"/discopanel.v1.AuthService/DeleteAPIToken",
		"/discopanel.v1.AuthService/ChangePassword",
		"/discopanel.v1.AuthService/UseRecoveryKey",
		"/discopanel.v1.UserService/CreateUser",
		"/discopanel.v1.RoleService/UpdateRole",
		"/discopanel.v1.RoleService/UpdatePermissions",
	} {
		if _, ok := cat.Resolve(denied); ok {
			t.Errorf("denied procedure %s unexpectedly resolved in catalog", denied)
		}
	}

	for proc, want := range map[string]SafetyTier{
		"/discopanel.v1.ServerService/ListServers":     TierRead,
		"/discopanel.v1.ServerService/StartServer":     TierWrite,
		"/discopanel.v1.ServerService/DeleteServer":    TierDestructive,
		"/discopanel.v1.ServerService/RecreateServer":  TierDestructive,
		"/discopanel.v1.ServerService/RestoreBackup":   TierDestructive,
		"/discopanel.v1.ServerService/ClearServerLogs": TierDestructive,
		"/discopanel.v1.ModuleService/RecreateModule":  TierDestructive,
		"/discopanel.v1.AuthService/GetCurrentUser":    TierRead,
		"/discopanel.v1.FileService/ListHostFiles":     TierWrite,
	} {
		op, ok := cat.Resolve(proc)
		if !ok {
			t.Fatalf("missing expected procedure %s", proc)
		}
		if op.Tier != want {
			t.Errorf("%s tier = %q, want %q", proc, op.Tier, want)
		}
	}

	// Verify CapabilityExecute vs CapabilityWrite mapping
	for proc, wantCap := range map[string]Capability{
		"/discopanel.v1.ServerService/ListServers":  CapabilityRead,
		"/discopanel.v1.ServerService/StartServer":  CapabilityExecute,
		"/discopanel.v1.ServerService/SendCommand":  CapabilityExecute,
		"/discopanel.v1.ServerService/SendChat":     CapabilityExecute,
		"/discopanel.v1.TaskService/TriggerTask":    CapabilityExecute,
		"/discopanel.v1.FileService/UpdateFile":     CapabilityWrite,
		"/discopanel.v1.ServerService/DeleteServer": CapabilityWrite,
	} {
		op, ok := cat.Resolve(proc)
		if !ok {
			t.Fatalf("missing expected procedure %s", proc)
		}
		if op.Capability != wantCap {
			t.Errorf("%s capability = %q, want %q", proc, op.Capability, wantCap)
		}
	}
}

func TestSchemaGeneration(t *testing.T) {
	// Nested recursive message: ListFilesResponse -> FileInfo.children
	listFilesSchema := MessageSchema((&v1.ListFilesResponse{}).ProtoReflect().Descriptor())
	defs, ok := listFilesSchema["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("expected $defs in ListFilesResponse schema")
	}
	if _, ok := defs["discopanel.v1.FileInfo"]; !ok {
		t.Fatalf("expected discopanel.v1.FileInfo in $defs")
	}

	// Self-recursive root message: FileInfo
	fileInfoSchema := MessageSchema((&v1.FileInfo{}).ProtoReflect().Descriptor())
	props := fileInfoSchema["properties"].(map[string]any)
	children := props["children"].(map[string]any)
	items := children["items"].(map[string]any)
	if items["$ref"] != "#" {
		t.Fatalf("expected root self-ref '#', got %#v", items["$ref"])
	}

	// Timestamp, enum, map, and protometa.Props descriptions
	propsSchema := MessageSchema((&v1.ServerProperties{}).ProtoReflect().Descriptor())
	spProps := propsSchema["properties"].(map[string]any)
	motd, ok := spProps["motd"].(map[string]any)
	if !ok || motd["description"] == "" {
		t.Fatalf("expected protometa description on ServerProperties.motd, got %#v", motd)
	}

	updatePropsSchema := MessageSchema((&v1.UpdateServerPropertiesRequest{}).ProtoReflect().Descriptor())
	upProps := updatePropsSchema["properties"].(map[string]any)
	updates := upProps["updates"].(map[string]any)
	if updates["type"] != "object" || updates["additionalProperties"] == nil {
		t.Fatalf("expected map schema for updates, got %#v", updates)
	}
}

func TestStreamableHTTPAuth(t *testing.T) {
	t.Run("requires valid bearer token when auth enabled", func(t *testing.T) {
		env := newTestEnv(t, true, false)
		adminTok := env.seedUser(t, "admin-user", "admin")

		h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)

		// Missing token returns 401
		resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("missing token status = %d, want 401", resp.StatusCode)
		}
		if resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("expected WWW-Authenticate: Bearer, got %q", resp.Header.Get("WWW-Authenticate"))
		}

		// Invalid token fails handshake
		if _, err := connectClient(t, ts.URL, "dp_invalid", ""); err == nil {
			t.Fatal("expected error for invalid token")
		}

		// Valid token connects and lists tools
		sess, err := connectClient(t, ts.URL, adminTok, "")
		if err != nil {
			t.Fatalf("connect with valid token failed: %v", err)
		}
		list, err := sess.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools failed: %v", err)
		}
		if len(list.Tools) == 0 {
			t.Fatal("expected non-empty tool list")
		}
	})

	t.Run("anonymous access allowed when enabled", func(t *testing.T) {
		env := newTestEnv(t, true, true)
		h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)

		sess, err := connectClient(t, ts.URL, "", "")
		if err != nil {
			t.Fatalf("anonymous connect failed: %v", err)
		}
		list, err := sess.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		names := make(map[string]bool)
		for _, tool := range list.Tools {
			names[tool.Name] = true
		}
		if !names["list_servers"] || names["delete_server"] {
			t.Fatalf("unexpected anonymous tool set: list_servers=%v delete_server=%v", names["list_servers"], names["delete_server"])
		}
	})

	t.Run("auth disabled uses system admin", func(t *testing.T) {
		env := newTestEnv(t, false, false)
		h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)

		sess, err := connectClient(t, ts.URL, "", "")
		if err != nil {
			t.Fatalf("auth-disabled connect failed: %v", err)
		}
		list, err := sess.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		names := make(map[string]bool)
		for _, tool := range list.Tools {
			names[tool.Name] = true
		}
		if !names["delete_server"] || !names["api_call_destructive"] {
			t.Fatalf("expected admin tools when auth disabled")
		}
	})
}

func TestRBACAndObjectScoping(t *testing.T) {
	env := newTestEnv(t, true, false)
	ctx := context.Background()
	adminTok := env.seedUser(t, "boss", "admin")
	userTok := env.seedUser(t, "player", "user")

	if err := env.store.CreateRole(ctx, &v1.Role{Id: "role-scoped", Name: "scoped"}); err != nil {
		t.Fatal(err)
	}
	if err := env.enforcer.SetPermissionsForRole("scoped", []*v1.Permission{
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_READ, ObjectId: "srv-1"},
	}); err != nil {
		t.Fatal(err)
	}
	scopedTok := env.seedUser(t, "tenant", "scoped")

	h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	// Admin can call UserService.ListUsers via api_call_read and PasswordHash is redacted
	adminSess, err := connectClient(t, ts.URL, adminTok, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := adminSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "api_call_read",
		Arguments: map[string]any{
			"operation": "UserService.ListUsers",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("admin UserService.ListUsers failed: %s", toolText(t, res))
	}
	text := toolText(t, res)
	if !strings.Contains(text, "boss") {
		t.Fatalf("expected boss user in response: %s", text)
	}
	if strings.Contains(text, "secret-bcrypt-hash") {
		t.Fatalf("password hash leaked through MCP response!")
	}

	// Regular user cannot see delete_server or UserService.ListUsers
	userSess, err := connectClient(t, ts.URL, userTok, "")
	if err != nil {
		t.Fatal(err)
	}
	userTools, err := userSess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range userTools.Tools {
		if tool.Name == "delete_server" || tool.Name == "create_server" {
			t.Errorf("regular user should not see %s", tool.Name)
		}
	}
	opsRes, err := userSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "api_list_operations",
		Arguments: map[string]any{"service": "UserService"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(toolText(t, opsRes), "UserService.ListUsers") {
		t.Fatalf("regular user should not see UserService.ListUsers in api_list_operations")
	}

	// Scoped user can read srv-1, denied on srv-2, and list_servers filters to srv-1
	scopedSess, err := connectClient(t, ts.URL, scopedTok, "")
	if err != nil {
		t.Fatal(err)
	}
	okRes, err := scopedSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "get_server",
		Arguments: map[string]any{"id": "srv-1"},
	})
	if err != nil || okRes.IsError {
		t.Fatalf("scoped user get_server(srv-1) failed: err=%v res=%v", err, okRes)
	}
	denyRes, err := scopedSess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "get_server",
		Arguments: map[string]any{"id": "srv-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !denyRes.IsError || !strings.Contains(toolText(t, denyRes), "permission_denied") {
		t.Fatalf("expected permission_denied for srv-2, got isError=%v text=%s", denyRes.IsError, toolText(t, denyRes))
	}
	listRes, err := scopedSess.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_servers"})
	if err != nil || listRes.IsError {
		t.Fatalf("scoped list_servers failed: %v", err)
	}
	listText := toolText(t, listRes)
	if !strings.Contains(listText, "srv-1") || strings.Contains(listText, "srv-2") {
		t.Fatalf("expected only srv-1 in scoped list_servers, got %s", listText)
	}
}

func TestReadOnlyModeAndTierIsolation(t *testing.T) {
	env := newTestEnv(t, true, false)
	ctx := context.Background()
	adminTok := env.seedUser(t, "admin", "admin")

	t.Run("read-only mode hides mutations", func(t *testing.T) {
		h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true, ReadOnly: true}, false, env.log)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)

		sess, err := connectClient(t, ts.URL, adminTok, "")
		if err != nil {
			t.Fatal(err)
		}
		list, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range list.Tools {
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("non-read-only tool %q exposed in read-only mode", tool.Name)
			}
			if tool.Name == "api_call_write" || tool.Name == "api_call_destructive" || tool.Name == "delete_server" || tool.Name == "write_file" {
				t.Errorf("mutating tool %q should not be registered in read-only mode", tool.Name)
			}
		}

		// Calling a write op through api_call_read must fail
		res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "api_call_read",
			Arguments: map[string]any{"operation": "ServerService.StartServer", "params": map[string]any{"id": "srv-1"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(toolText(t, res), "read-only") {
			t.Fatalf("expected read-only rejection, got isError=%v text=%s", res.IsError, toolText(t, res))
		}
	})

	t.Run("tier isolation and annotations", func(t *testing.T) {
		h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)

		sess, err := connectClient(t, ts.URL, adminTok, "")
		if err != nil {
			t.Fatal(err)
		}
		list, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		byName := make(map[string]*sdkmcp.Tool)
		for _, tool := range list.Tools {
			byName[tool.Name] = tool
		}
		if del := byName["delete_server"]; del == nil || del.Annotations == nil || del.Annotations.DestructiveHint == nil || !*del.Annotations.DestructiveHint {
			t.Fatalf("delete_server must carry destructiveHint=true")
		}
		if apiDest := byName["api_call_destructive"]; apiDest == nil || apiDest.Annotations == nil || apiDest.Annotations.DestructiveHint == nil || !*apiDest.Annotations.DestructiveHint {
			t.Fatalf("api_call_destructive must carry destructiveHint=true")
		}

		// api_call_read rejects write and destructive
		res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "api_call_read",
			Arguments: map[string]any{"operation": "ServerService.StartServer", "params": map[string]any{"id": "srv-1"}},
		})
		if err != nil || !res.IsError || !strings.Contains(toolText(t, res), "api_call_write") {
			t.Fatalf("expected api_call_read to redirect to api_call_write, got err=%v text=%s", err, toolText(t, res))
		}

		// api_call_write rejects destructive
		res, err = sess.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "api_call_write",
			Arguments: map[string]any{"operation": "ServerService.DeleteServer", "params": map[string]any{"id": "srv-1"}},
		})
		if err != nil || !res.IsError || !strings.Contains(toolText(t, res), "api_call_destructive") {
			t.Fatalf("expected api_call_write to redirect to api_call_destructive, got err=%v text=%s", err, toolText(t, res))
		}

		// api_call_destructive succeeds on DeleteServer
		res, err = sess.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "api_call_destructive",
			Arguments: map[string]any{"operation": "ServerService.DeleteServer", "params": map[string]any{"id": "srv-1"}},
		})
		if err != nil || res.IsError {
			t.Fatalf("expected api_call_destructive to succeed, got err=%v res=%v", err, res)
		}
	})
}

func TestCuratedFileReadWriteAndBinaryGuard(t *testing.T) {
	env := newTestEnv(t, true, false)
	ctx := context.Background()
	adminTok := env.seedUser(t, "admin", "admin")

	h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	sess, err := connectClient(t, ts.URL, adminTok, "")
	if err != nil {
		t.Fatal(err)
	}

	// Write UTF-8 text via write_file
	writeRes, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"server_id": "srv-1",
			"path":      "server.properties",
			"content":   "line1\nline2\nline3\nline4",
		},
	})
	if err != nil || writeRes.IsError {
		t.Fatalf("write_file failed: err=%v text=%s", err, toolText(t, writeRes))
	}

	// Read slice via read_file
	readRes, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "read_file",
		Arguments: map[string]any{
			"server_id":   "srv-1",
			"path":        "server.properties",
			"offset_line": 2,
			"max_lines":   2,
		},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("read_file failed: err=%v text=%s", err, toolText(t, readRes))
	}
	var parsed struct {
		Binary     bool   `json:"binary"`
		TotalLines int    `json:"total_lines"`
		StartLine  int    `json:"start_line"`
		EndLine    int    `json:"end_line"`
		Truncated  bool   `json:"truncated"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal([]byte(toolText(t, readRes)), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Binary || parsed.TotalLines != 4 || parsed.StartLine != 2 || parsed.EndLine != 3 || !parsed.Truncated || parsed.Content != "line2\nline3" {
		t.Fatalf("unexpected read_file result: %+v", parsed)
	}

	// Write binary file on disk and confirm binary guard triggers
	if err := os.WriteFile(filepath.Join(env.serverDir, "plugin.jar"), []byte{0x50, 0x4b, 0x03, 0x04, 0x00, 0xff}, 0644); err != nil {
		t.Fatal(err)
	}
	binRes, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "read_file",
		Arguments: map[string]any{
			"server_id": "srv-1",
			"path":      "plugin.jar",
		},
	})
	if err != nil || binRes.IsError {
		t.Fatalf("binary read_file failed: err=%v text=%s", err, toolText(t, binRes))
	}
	var binParsed struct {
		Binary bool `json:"binary"`
		Size   int  `json:"size"`
	}
	if err := json.Unmarshal([]byte(toolText(t, binRes)), &binParsed); err != nil {
		t.Fatal(err)
	}
	if !binParsed.Binary || binParsed.Size != 6 {
		t.Fatalf("expected binary=true size=6, got %+v", binParsed)
	}
}

func TestOriginValidation(t *testing.T) {
	env := newTestEnv(t, true, false)
	adminTok := env.seedUser(t, "admin", "admin")

	h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{
		Enabled:        true,
		AllowedOrigins: []string{"https://trusted.example"},
	}, false, env.log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	// Disallowed cross-origin returns 403
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer "+adminTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("disallowed origin status = %d, want 403", resp.StatusCode)
	}

	// Same-origin succeeds
	if _, err := connectClient(t, ts.URL, adminTok, ts.URL); err != nil {
		t.Fatalf("same-origin connect failed: %v", err)
	}

	// Configured allowed origin succeeds
	if _, err := connectClient(t, ts.URL, adminTok, "https://trusted.example"); err != nil {
		t.Fatalf("allowed origin connect failed: %v", err)
	}

	// Absent origin succeeds
	if _, err := connectClient(t, ts.URL, adminTok, ""); err != nil {
		t.Fatalf("absent origin connect failed: %v", err)
	}
}

func TestResources(t *testing.T) {
	env := newTestEnv(t, true, false)
	ctx := context.Background()
	adminTok := env.seedUser(t, "admin", "admin")

	h, err := NewHandler(env.rpcMux, env.authManager, env.enforcer, &config.MCPConfig{Enabled: true}, false, env.log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	sess, err := connectClient(t, ts.URL, adminTok, "")
	if err != nil {
		t.Fatal(err)
	}

	serversRes, err := sess.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://servers"})
	if err != nil || len(serversRes.Contents) == 0 || !strings.Contains(serversRes.Contents[0].Text, "srv-1") {
		t.Fatalf("unexpected discopanel://servers resource: err=%v res=%+v", err, serversRes)
	}

	serverRes, err := sess.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://servers/srv-1"})
	if err != nil || len(serverRes.Contents) == 0 || !strings.Contains(serverRes.Contents[0].Text, "Survival") {
		t.Fatalf("unexpected discopanel://servers/srv-1 resource: err=%v res=%+v", err, serverRes)
	}

	logsRes, err := sess.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://servers/srv-1/logs"})
	if err != nil || len(logsRes.Contents) == 0 || !strings.Contains(logsRes.Contents[0].Text, "server srv-1 started") {
		t.Fatalf("unexpected discopanel://servers/srv-1/logs resource: err=%v res=%+v", err, logsRes)
	}

	if _, err := sess.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://servers/does-not-exist"}); err == nil {
		t.Fatal("expected error for missing server resource")
	}
}

func TestDisabledMCPReturns404FromFrontend(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<html>spa</html>")},
	}
	handler := handlers.NewFrontendHandler(fsys)

	for _, path := range []string{"/mcp", "/mcp/stream"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("path %s returned %d, want 404", path, rec.Code)
		}
	}
}
