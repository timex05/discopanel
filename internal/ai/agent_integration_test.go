package ai_test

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

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/ai"
	"github.com/discohaus/discopanel/internal/auth"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/internal/metrics"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/internal/rpc/services"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	"github.com/discohaus/discopanel/pkg/protometa"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type scriptedProvider struct {
	turns []*ai.AssistantTurn
	idx   int
}

func (p *scriptedProvider) StreamChat(_ context.Context, _ ai.ChatRequest, onDelta func(ai.StreamDelta) error) (*ai.AssistantTurn, error) {
	if p.idx >= len(p.turns) {
		return &ai.AssistantTurn{Text: "Done."}, nil
	}
	turn := p.turns[p.idx]
	p.idx++
	if onDelta != nil {
		if turn.Thinking != "" {
			if err := onDelta(ai.StreamDelta{Thinking: turn.Thinking}); err != nil {
				return nil, err
			}
		}
		if turn.Text != "" {
			if err := onDelta(ai.StreamDelta{Text: turn.Text}); err != nil {
				return nil, err
			}
		}
	}
	return turn, nil
}

func (p *scriptedProvider) ListModels(_ context.Context) ([]ai.ModelInfo, error) {
	return []ai.ModelInfo{{ID: "mock-model", DisplayName: "Mock Model"}}, nil
}

type aiTestEnv struct {
	store       *storage.Store
	authManager *auth.Manager
	enforcer    *rbac.Enforcer
	bridge      *mcp.Bridge
	manager     *ai.Manager
	serverDir   string
}

func newAITestEnv(t *testing.T) *aiTestEnv {
	t.Helper()
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "ai-agent.db")
	cfg.Database.AutoMigrate = true
	cfg.Auth.SessionTimeout = 3600
	cfg.Auth.Local.Enabled = true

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
	if err := enforcer.SeedDefaultPolicies(false); err != nil {
		t.Fatal(err)
	}
	authManager, err := auth.NewManager(store, enforcer, &cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}

	serverDir := t.TempDir()
	ctx := context.Background()
	if err := store.CreateServer(ctx, &v1.Server{
		Id:        "srv-1",
		Name:      "Survival",
		DataPath:  serverDir,
		McVersion: "1.21.4",
		ModLoader: v1.ModLoader_MOD_LOADER_PAPER,
	}); err != nil {
		t.Fatal(err)
	}

	rpcMux := http.NewServeMux()
	authInterceptor := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			perm := protometa.Perm(req.Spec().Procedure)
			if perm.GetPublic() {
				return next(ctx, req)
			}
			user, err := authManager.AuthenticateFromHeader(ctx, req.Header().Get("Authorization"))
			if err != nil {
				return nil, connect.NewError(connect.CodeUnauthenticated, err)
			}
			ctx = auth.WithUser(ctx, user)
			if perm.GetSession() {
				return next(ctx, req)
			}
			objectID := "*"
			if perm.ObjectIdField != "" {
				if msg, ok := req.Any().(proto.Message); ok {
					if fd := msg.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(perm.ObjectIdField)); fd != nil {
						if v := msg.ProtoReflect().Get(fd).String(); v != "" {
							objectID = v
						}
					}
				}
			}
			allowed, err := enforcer.Enforce(user.Roles, perm.Resource, perm.Action, objectID)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			if !allowed && perm.GetCollection() {
				allowed, err = enforcer.EnforceAny(user.Roles, perm.Resource, perm.Action)
				if err != nil {
					return nil, connect.NewError(connect.CodeInternal, err)
				}
			}
			if !allowed {
				return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("denied %s:%s", perm.Resource, perm.Action))
			}
			return next(ctx, req)
		}
	})

	log := logger.New()
	opts := []connect.HandlerOption{connect.WithInterceptors(authInterceptor)}
	rec := metrics.NewRecorder(store, log)
	rpcMux.Handle(discopanelv1connect.NewServerServiceHandler(
		services.NewServerService(store, nil, nil, cfg, nil, nil, authManager, enforcer, nil, nil, nil, nil, nil, nil, rec, log),
		opts...,
	))
	rpcMux.Handle(discopanelv1connect.NewFileServiceHandler(
		services.NewFileService(store, nil, nil, nil, rec, log),
		opts...,
	))

	bridge, err := mcp.NewBridge(rpcMux, enforcer)
	if err != nil {
		t.Fatal(err)
	}

	manager := ai.NewManager(store, &config.AIConfig{
		Enabled:  true,
		Provider: ai.ProviderOpenAI,
		BaseURL:  "http://localhost:11434/v1",
		Model:    "mock-model",
		MaxSteps: 6,
	}, bridge, authManager, enforcer, log)

	return &aiTestEnv{
		store:       store,
		authManager: authManager,
		enforcer:    enforcer,
		bridge:      bridge,
		manager:     manager,
		serverDir:   serverDir,
	}
}

func (e *aiTestEnv) seedUser(t *testing.T, name string, roles ...string) (*v1.User, string) {
	t.Helper()
	ctx := context.Background()
	user := &v1.User{
		Id:           name,
		Username:     name,
		AuthProvider: v1.AuthProvider_AUTH_PROVIDER_LOCAL,
		IsActive:     true,
		PasswordHash: "hashed",
	}
	if err := e.store.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if err := e.store.AssignRole(ctx, user.Id, r, v1.RoleSource_ROLE_SOURCE_LOCAL); err != nil {
			t.Fatal(err)
		}
	}
	tok, _, err := e.authManager.GenerateApiToken(ctx, user.Id, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	user.Roles = roles
	return user, tok
}

func TestAgentLoopWithInMemoryMCP(t *testing.T) {
	env := newAITestEnv(t)
	admin, adminTok := env.seedUser(t, "admin-user", "admin")
	caller := mcp.Caller{User: admin, AuthHeader: "Bearer " + adminTok}
	cfg := ai.Settings{Provider: ai.ProviderOpenAI, BaseURL: "http://localhost/v1", Model: "mock", MaxSteps: 6}

	t.Run("multi-step read tool call", func(t *testing.T) {
		prov := &scriptedProvider{
			turns: []*ai.AssistantTurn{
				{
					Text: "Let me list your servers.",
					ToolCalls: []ai.ToolCall{{
						ID:        "tc_1",
						Name:      "list_servers",
						Arguments: json.RawMessage(`{}`),
					}},
				},
				{
					Text: "You have one server named Survival.",
				},
			},
		}

		var events []ai.Event
		err := ai.RunAgent(context.Background(), prov, env.bridge, caller, cfg, ai.RunRequest{
			Messages: []ai.Message{{Role: "user", Content: "What servers exist?"}},
		}, func(ev ai.Event) error {
			events = append(events, ev)
			return nil
		})
		if err != nil {
			t.Fatalf("RunAgent failed: %v", err)
		}

		var sawToolResult bool
		for _, ev := range events {
			if ev.Type == "tool_result" && ev.Name == "list_servers" {
				sawToolResult = true
				if ev.IsError {
					t.Fatalf("list_servers returned error: %s", ev.Result)
				}
				if !strings.Contains(ev.Result, "Survival") {
					t.Fatalf("expected Survival in tool result, got: %s", ev.Result)
				}
			}
		}
		if !sawToolResult {
			t.Fatal("expected tool_result for list_servers")
		}
	})

	t.Run("destructive tool pauses for confirmation and honors cancel/approve", func(t *testing.T) {
		targetFile := filepath.Join(env.serverDir, "obsolete.txt")
		if err := os.WriteFile(targetFile, []byte("delete me"), 0644); err != nil {
			t.Fatal(err)
		}

		// Step 1: Model requests delete_file -> agent pauses with approval_required without deleting
		prov1 := &scriptedProvider{
			turns: []*ai.AssistantTurn{
				{
					Text: "I will delete obsolete.txt.",
					ToolCalls: []ai.ToolCall{{
						ID:        "tc_del",
						Name:      "delete_file",
						Arguments: json.RawMessage(`{"server_id":"srv-1","path":"obsolete.txt"}`),
					}},
				},
			},
		}
		var evs1 []ai.Event
		if err := ai.RunAgent(context.Background(), prov1, env.bridge, caller, cfg, ai.RunRequest{
			Messages: []ai.Message{{Role: "user", Content: "Delete obsolete.txt"}},
		}, func(ev ai.Event) error {
			evs1 = append(evs1, ev)
			return nil
		}); err != nil {
			t.Fatalf("initial RunAgent failed: %v", err)
		}

		var sawApproval, sawAwaitingDone bool
		for _, ev := range evs1 {
			if ev.Type == "approval_required" && ev.CallID == "tc_del" && ev.Name == "delete_file" {
				sawApproval = true
			}
			if ev.Type == "done" && ev.Status == "awaiting_approval" {
				sawAwaitingDone = true
			}
		}
		if !sawApproval || !sawAwaitingDone {
			t.Fatalf("expected approval_required + awaiting_approval done, got %+v", evs1)
		}
		if _, err := os.Stat(targetFile); err != nil {
			t.Fatalf("file should NOT have been deleted before approval: %v", err)
		}

		historyAtPause := []ai.Message{
			{Role: "user", Content: "Delete obsolete.txt"},
			{
				Role:    "assistant",
				Content: "I will delete obsolete.txt.",
				ToolCalls: []ai.ToolCall{{
					ID:        "tc_del",
					Name:      "delete_file",
					Arguments: json.RawMessage(`{"server_id":"srv-1","path":"obsolete.txt"}`),
				}},
			},
		}

		// Step 2a: Cancel -> file remains untouched
		provCancel := &scriptedProvider{turns: []*ai.AssistantTurn{{Text: "Okay, cancelled."}}}
		if err := ai.RunAgent(context.Background(), provCancel, env.bridge, caller, cfg, ai.RunRequest{
			Messages:       historyAtPause,
			ResumeDecision: &ai.ResumeDecision{CallID: "tc_del", Approved: false},
		}, func(ai.Event) error { return nil }); err != nil {
			t.Fatalf("cancel resume failed: %v", err)
		}
		if _, err := os.Stat(targetFile); err != nil {
			t.Fatalf("file should remain after cancellation: %v", err)
		}

		// Step 2b: Approve -> file is deleted and mutated=true is emitted
		provApprove := &scriptedProvider{turns: []*ai.AssistantTurn{{Text: "Deleted obsolete.txt."}}}
		var evsApprove []ai.Event
		if err := ai.RunAgent(context.Background(), provApprove, env.bridge, caller, cfg, ai.RunRequest{
			Messages:       historyAtPause,
			ResumeDecision: &ai.ResumeDecision{CallID: "tc_del", Approved: true},
		}, func(ev ai.Event) error {
			evsApprove = append(evsApprove, ev)
			return nil
		}); err != nil {
			t.Fatalf("approve resume failed: %v", err)
		}
		if _, err := os.Stat(targetFile); !os.IsNotExist(err) {
			t.Fatalf("expected file to be deleted after approval, stat err=%v", err)
		}
		var sawMutated bool
		for _, ev := range evsApprove {
			if ev.Type == "tool_result" && ev.CallID == "tc_del" && ev.Mutated && !ev.IsError {
				sawMutated = true
			}
		}
		if !sawMutated {
			t.Fatalf("expected mutated tool_result after approval, got %+v", evsApprove)
		}
	})

	t.Run("RBAC restricts tools visible to non-admin user", func(t *testing.T) {
		regularUser, userTok := env.seedUser(t, "regular-user", "user")
		tools, err := env.manager.ListTools(context.Background(), regularUser, "Bearer "+userTok, "")
		if err != nil {
			t.Fatalf("ListTools failed: %v", err)
		}
		var hasListServers, hasDeleteServer bool
		for _, tool := range tools {
			if tool.Name == "list_servers" {
				hasListServers = true
			}
			if tool.Name == "delete_server" {
				hasDeleteServer = true
			}
		}
		if !hasListServers {
			t.Fatal("expected regular user to have list_servers")
		}
		if hasDeleteServer {
			t.Fatal("regular user must NOT have delete_server")
		}
	})
}

func TestChatStreamRPCAuthAndRBAC(t *testing.T) {
	env := newAITestEnv(t)
	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) {
		return &scriptedProvider{
			turns: []*ai.AssistantTurn{{Text: "Hello from DiscoAI!"}},
		}, nil
	})

	// Mount AIService over ConnectRPC HTTP/1.1 test server
	mux := http.NewServeMux()
	mux.Handle(discopanelv1connect.NewAIServiceHandler(services.NewAIService(env.manager, logger.New())))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	client := discopanelv1connect.NewAIServiceClient(ts.Client(), ts.URL)

	// Create a custom role without RESOURCE_TYPE_AI
	ctx := context.Background()
	if err := env.store.CreateRole(ctx, &v1.Role{Id: "no-ai-role", Name: "noai"}); err != nil {
		t.Fatal(err)
	}
	if err := env.enforcer.SetPermissionsForRole("noai", []*v1.Permission{
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_READ, ObjectId: "*"},
	}); err != nil {
		t.Fatal(err)
	}

	_, noAITok := env.seedUser(t, "blocked-user", "noai")
	_, okTok := env.seedUser(t, "allowed-user", "user")

	chatReq := func(tok string) *connect.Request[v1.AIChatRequest] {
		r := connect.NewRequest(&v1.AIChatRequest{
			Messages: []*v1.AIChatMessage{{Role: "user", Content: "hi"}},
		})
		if tok != "" {
			r.Header().Set("Authorization", "Bearer "+tok)
		}
		return r
	}

	// Unauthenticated without token
	if stream, err := client.Chat(ctx, chatReq("")); err == nil {
		for stream.Receive() {
		}
		if connect.CodeOf(stream.Err()) != connect.CodeUnauthenticated {
			t.Fatalf("unauthenticated code = %v, want CodeUnauthenticated", connect.CodeOf(stream.Err()))
		}
		_ = stream.Close()
	} else if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("unauthenticated code = %v, want CodeUnauthenticated", connect.CodeOf(err))
	}

	// PermissionDenied for role lacking ai:read
	if stream, err := client.Chat(ctx, chatReq(noAITok)); err == nil {
		for stream.Receive() {
		}
		if connect.CodeOf(stream.Err()) != connect.CodePermissionDenied {
			t.Fatalf("role without ai:read code = %v, want CodePermissionDenied", connect.CodeOf(stream.Err()))
		}
		_ = stream.Close()
	} else if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("role without ai:read code = %v, want CodePermissionDenied", connect.CodeOf(err))
	}

	// Streaming response succeeds for user role (has default ai:read)
	stream, err := client.Chat(ctx, chatReq(okTok))
	if err != nil {
		t.Fatalf("allowed user Chat failed: %v", err)
	}
	defer stream.Close()

	var sawHello, sawDone bool
	for stream.Receive() {
		ev := stream.Msg()
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TEXT_DELTA && ev.Text == "Hello from DiscoAI!" {
			sawHello = true
		}
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE && ev.Status == "completed" {
			sawDone = true
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if !sawHello || !sawDone {
		t.Fatalf("missing expected ChatEvent messages: sawHello=%v sawDone=%v", sawHello, sawDone)
	}
}
