package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
	mu           sync.Mutex
	turns        []*ai.AssistantTurn
	idx          int
	seenRequests []ai.ChatRequest
	onCall       func(ctx context.Context, req ai.ChatRequest, onDelta func(ai.StreamDelta) error) (*ai.AssistantTurn, error)
}

func (p *scriptedProvider) StreamChat(ctx context.Context, req ai.ChatRequest, onDelta func(ai.StreamDelta) error) (*ai.AssistantTurn, error) {
	p.mu.Lock()
	p.seenRequests = append(p.seenRequests, req)
	hook := p.onCall
	var turn *ai.AssistantTurn
	if hook == nil {
		if p.idx < len(p.turns) {
			turn = p.turns[p.idx]
			p.idx++
		} else {
			turn = &ai.AssistantTurn{Text: "Done."}
		}
	}
	p.mu.Unlock()

	if hook != nil {
		return hook(ctx, req, onDelta)
	}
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
	client      discopanelv1connect.AIServiceClient
	serverDir   string
}

func newAITestEnv(t *testing.T, extraAI ...func(*config.AIConfig)) *aiTestEnv {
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
			source := user.Username
			if prefix := metrics.SourcePrefixFrom(ctx); prefix != "" {
				source = prefix + ":" + user.Username
			}
			ctx = metrics.WithTrace(metrics.WithSource(ctx, source))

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

	aiCfg := &config.AIConfig{
		Enabled:                 true,
		Provider:                ai.ProviderOpenAI,
		BaseURL:                 "https://api.openai.com/v1",
		APIKey:                  "test-key",
		Model:                   "mock-model",
		MaxSteps:                8,
		MaxTokens:               4096,
		MaxConversationsPerUser: 50,
		ApprovalTTLSeconds:      600,
	}
	for _, fn := range extraAI {
		fn(aiCfg)
	}

	manager := ai.NewManager(store, aiCfg, bridge, authManager, enforcer, log)
	rpcMux.Handle(discopanelv1connect.NewAIServiceHandler(services.NewAIService(manager, log), opts...))

	ts := httptest.NewServer(rpcMux)
	t.Cleanup(ts.Close)

	return &aiTestEnv{
		store:       store,
		authManager: authManager,
		enforcer:    enforcer,
		bridge:      bridge,
		manager:     manager,
		client:      discopanelv1connect.NewAIServiceClient(ts.Client(), ts.URL),
		serverDir:   serverDir,
	}
}

func (e *aiTestEnv) seedUser(t *testing.T, username string, roles ...string) (*v1.User, string) {
	t.Helper()
	ctx := context.Background()
	u, err := e.authManager.CreateLocalUser(ctx, username, username+"@example.com", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if err := e.store.AssignRole(ctx, u.Id, r, v1.RoleSource_ROLE_SOURCE_LOCAL); err != nil {
			t.Fatal(err)
		}
	}
	u.Roles = roles
	rawTok, _, err := e.authManager.GenerateApiToken(ctx, u.Id, "test-tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	return u, rawTok
}

func collectStreamEvents(t *testing.T, stream *connect.ServerStreamForClient[v1.AIChatEvent]) []*v1.AIChatEvent {
	t.Helper()
	defer stream.Close()
	var out []*v1.AIChatEvent
	for stream.Receive() {
		out = append(out, stream.Msg())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	return out
}

func TestBatchApprovalsReadFirstAndServerTrackedExecution(t *testing.T) {
	env := newAITestEnv(t)
	_, adminTok := env.seedUser(t, "alice", "admin")
	ctx := context.Background()

	// Seed a file to read and a file to delete.
	if err := os.WriteFile(filepath.Join(env.serverDir, "notes.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.serverDir, "temp.txt"), []byte("remove me"), 0o644); err != nil {
		t.Fatal(err)
	}

	prov := &scriptedProvider{
		turns: []*ai.AssistantTurn{
			{
				Thinking: "Read notes, write new file, and delete temp.",
				ToolCalls: []ai.ToolCall{
					{ID: "c-read", Name: "read_file", Arguments: json.RawMessage(`{"server_id":"srv-1","path":"notes.txt"}`)},
					{ID: "c-write", Name: "write_file", Arguments: json.RawMessage(`{"server_id":"srv-1","path":"created.txt","content":"new data"}`)},
					{ID: "c-del", Name: "delete_file", Arguments: json.RawMessage(`{"server_id":"srv-1","path":"temp.txt"}`)},
				},
			},
			{
				Text: "Created created.txt and kept temp.txt per your decision.",
			},
		},
	}
	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) { return prov, nil })

	// Step 1: SendMessage -> read_file runs automatically, write_file + delete_file pause together as one batch.
	req := connect.NewRequest(&v1.SendAIMessageRequest{
		Message: "Read notes, create created.txt, delete temp.txt",
		Context: &v1.AIPageContext{Pathname: "/servers/srv-1", ServerId: "srv-1"},
	})
	req.Header().Set("Authorization", "Bearer "+adminTok)
	stream, err := env.client.SendMessage(ctx, req)
	if err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	events := collectStreamEvents(t, stream)

	var convID string
	var readRan bool
	var pending []*v1.PendingAIToolApproval
	for _, ev := range events {
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_CONVERSATION {
			convID = ev.ConversationId
		}
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT && ev.Name == "read_file" && !ev.IsError {
			readRan = true
		}
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED {
			pending = ev.PendingApprovals
		}
	}
	if convID == "" || !readRan {
		t.Fatalf("expected conversation ID and automatic read_file execution (conv=%q readRan=%v)", convID, readRan)
	}
	if len(pending) != 2 {
		t.Fatalf("expected 2 batched pending approvals (write_file + delete_file), got %d", len(pending))
	}

	// Verify neither mutation occurred before approval.
	if _, err := os.Stat(filepath.Join(env.serverDir, "created.txt")); !os.IsNotExist(err) {
		t.Fatal("created.txt must not exist before approval")
	}
	if _, err := os.Stat(filepath.Join(env.serverDir, "temp.txt")); err != nil {
		t.Fatal("temp.txt must still exist before approval")
	}

	// Step 2: Approve write_file, decline delete_file in one batch call.
	decisions := make([]*v1.AIToolApprovalDecision, 0, len(pending))
	for _, p := range pending {
		decisions = append(decisions, &v1.AIToolApprovalDecision{
			ApprovalId: p.ApprovalId,
			Approved:   p.Name == "write_file",
		})
	}
	resReq := connect.NewRequest(&v1.ResolveAIToolApprovalsRequest{
		ConversationId: convID,
		Decisions:      decisions,
	})
	resReq.Header().Set("Authorization", "Bearer "+adminTok)
	resStream, err := env.client.ResolveToolApprovals(ctx, resReq)
	if err != nil {
		t.Fatalf("ResolveToolApprovals failed: %v", err)
	}
	resEvents := collectStreamEvents(t, resStream)

	var sawDone bool
	for _, ev := range resEvents {
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE && ev.Status == "completed" {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatalf("expected completed turn after batch approval, got %+v", resEvents)
	}

	// Verify write_file ran, delete_file was declined, and untrusted read_file output was wrapped.
	createdBytes, err := os.ReadFile(filepath.Join(env.serverDir, "created.txt"))
	if err != nil || string(createdBytes) != "new data" {
		t.Fatalf("expected created.txt to contain 'new data', got %q err=%v", string(createdBytes), err)
	}
	if _, err := os.Stat(filepath.Join(env.serverDir, "temp.txt")); err != nil {
		t.Fatal("temp.txt should still exist after declining delete_file")
	}

	// Verify read_file tool output in second LLM request carried untrusted data markers.
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.seenRequests) < 2 {
		t.Fatalf("expected 2 LLM requests, got %d", len(prov.seenRequests))
	}
	var sawWrapped bool
	for _, m := range prov.seenRequests[1].Messages {
		if m.Role == "tool" && m.ToolName == "read_file" && strings.Contains(m.Content, "BEGIN UNTRUSTED DATA FROM read_file") {
			sawWrapped = true
		}
	}
	if !sawWrapped {
		t.Fatalf("expected read_file output to be wrapped as untrusted data: %+v", prov.seenRequests[1].Messages)
	}

	// Verify activity ledger recorded discoai:alice provenance for write_file.
	actions, err := env.store.GetServerActions(ctx, "srv-1", 0)
	if err != nil {
		t.Fatalf("ListServerActions failed: %v", err)
	}
	var sawDiscoAISource bool
	for _, a := range actions {
		if a.Source == "discoai:alice" {
			sawDiscoAISource = true
		}
	}
	if !sawDiscoAISource {
		t.Fatalf("expected activity ledger entry with source 'discoai:alice', got %+v", actions)
	}

	// Replaying an already-resolved approval ID must fail.
	replayReq := connect.NewRequest(&v1.ResolveAIToolApprovalsRequest{
		ConversationId: convID,
		Decisions:      decisions,
	})
	replayReq.Header().Set("Authorization", "Bearer "+adminTok)
	replayStream, err := env.client.ResolveToolApprovals(ctx, replayReq)
	if err == nil {
		replayStream.Receive()
		err = replayStream.Err()
		replayStream.Close()
	}
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("expected CodeFailedPrecondition on replayed approval, got %v", err)
	}
}

func TestAICapabilitiesIntersectionAndNoAPICallBypass(t *testing.T) {
	env := newAITestEnv(t)
	ctx := context.Background()

	// Create role with panel permissions (servers:* + files:*) but ONLY AI Read + AI Write (NO AI Execute).
	if err := env.enforcer.SetPermissionsForRole("writer-only", []*v1.Permission{
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_READ, ObjectId: "*"},
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_START, ObjectId: "*"},
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_COMMAND, ObjectId: "*"},
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_FILES, Action: optionsv1.ActionType_ACTION_TYPE_UPDATE, ObjectId: "*"},
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_AI, Action: optionsv1.ActionType_ACTION_TYPE_READ, ObjectId: "*"},
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_AI, Action: optionsv1.ActionType_ACTION_TYPE_WRITE, ObjectId: "*"},
	}); err != nil {
		t.Fatal(err)
	}

	_, writerTok := env.seedUser(t, "bob", "writer-only")

	// Status reports can_use=true, can_write=true, can_execute=false.
	stReq := connect.NewRequest(&v1.GetAIStatusRequest{})
	stReq.Header().Set("Authorization", "Bearer "+writerTok)
	stRes, err := env.client.GetAIStatus(ctx, stReq)
	if err != nil {
		t.Fatalf("GetAIStatus failed: %v", err)
	}
	if !stRes.Msg.CanUse || !stRes.Msg.CanWrite || stRes.Msg.CanExecute {
		t.Fatalf("unexpected capabilities for writer-only: %+v", stRes.Msg)
	}

	// ListAITools must include write_file and NOT include send_command or start_server.
	toolsReq := connect.NewRequest(&v1.ListAIToolsRequest{})
	toolsReq.Header().Set("Authorization", "Bearer "+writerTok)
	toolsRes, err := env.client.ListAITools(ctx, toolsReq)
	if err != nil {
		t.Fatalf("ListAITools failed: %v", err)
	}
	seenTools := map[string]bool{}
	for _, ti := range toolsRes.Msg.Tools {
		seenTools[ti.Name] = true
	}
	if !seenTools["write_file"] {
		t.Fatal("expected writer-only role to see write_file")
	}
	if seenTools["send_command"] || seenTools["start_server"] {
		t.Fatalf("writer-only role must NOT see execute tools (send_command=%v start_server=%v)", seenTools["send_command"], seenTools["start_server"])
	}

	// Attempt bypass: LLM tries api_call_write targeting ServerService.SendCommand -> must be denied immediately without approval!
	prov := &scriptedProvider{
		turns: []*ai.AssistantTurn{
			{
				ToolCalls: []ai.ToolCall{
					{
						ID:        "c-bypass",
						Name:      "api_call_write",
						Arguments: json.RawMessage(`{"operation":"ServerService.SendCommand","params":{"id":"srv-1","command":"op evil"}}`),
					},
				},
			},
			{Text: "Blocked."},
		},
	}
	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) { return prov, nil })

	msgReq := connect.NewRequest(&v1.SendAIMessageRequest{Message: "run command"})
	msgReq.Header().Set("Authorization", "Bearer "+writerTok)
	stream, err := env.client.SendMessage(ctx, msgReq)
	if err != nil {
		t.Fatal(err)
	}
	events := collectStreamEvents(t, stream)

	var sawDenied, sawApproval bool
	for _, ev := range events {
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED {
			sawApproval = true
		}
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT && ev.CallId == "c-bypass" && ev.IsError && strings.Contains(ev.Result, "AI execute") {
			sawDenied = true
		}
	}
	if sawApproval || !sawDenied {
		t.Fatalf("expected api_call_write bypass to ServerService.SendCommand to be denied (sawApproval=%v sawDenied=%v)", sawApproval, sawDenied)
	}
}

func TestCrossUserConversationIsolationPruningAndCascade(t *testing.T) {
	env := newAITestEnv(t, func(c *config.AIConfig) {
		c.MaxConversationsPerUser = 2
	})
	userA, tokA := env.seedUser(t, "userA", "user")
	_, tokB := env.seedUser(t, "userB", "user")
	ctx := context.Background()

	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) {
		return &scriptedProvider{turns: []*ai.AssistantTurn{{Text: "Hello."}}}, nil
	})

	// User A creates 3 conversations -> retention cap prunes oldest down to 2.
	var lastConvID string
	for i := 1; i <= 3; i++ {
		req := connect.NewRequest(&v1.SendAIMessageRequest{Message: fmt.Sprintf("Chat %d", i)})
		req.Header().Set("Authorization", "Bearer "+tokA)
		stream, err := env.client.SendMessage(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range collectStreamEvents(t, stream) {
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_CONVERSATION {
				lastConvID = ev.ConversationId
			}
		}
		time.Sleep(5 * time.Millisecond)
	}

	listA := connect.NewRequest(&v1.ListAIConversationsRequest{})
	listA.Header().Set("Authorization", "Bearer "+tokA)
	resA, err := env.client.ListConversations(ctx, listA)
	if err != nil {
		t.Fatal(err)
	}
	if len(resA.Msg.Conversations) != 2 {
		t.Fatalf("expected retention cap of 2 conversations, got %d", len(resA.Msg.Conversations))
	}

	// User B cannot read or delete User A's conversation.
	getB := connect.NewRequest(&v1.GetAIConversationRequest{ConversationId: lastConvID})
	getB.Header().Set("Authorization", "Bearer "+tokB)
	if _, err := env.client.GetConversation(ctx, getB); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("expected NotFound when userB reads userA conversation, got %v", err)
	}

	delB := connect.NewRequest(&v1.DeleteAIConversationRequest{ConversationId: lastConvID})
	delB.Header().Set("Authorization", "Bearer "+tokB)
	if _, err := env.client.DeleteConversation(ctx, delB); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("expected NotFound when userB deletes userA conversation, got %v", err)
	}

	// Deleting userA cascades to AI tables.
	if err := env.store.DeleteUser(ctx, userA.Id); err != nil {
		t.Fatalf("DeleteUser failed: %v", err)
	}
	remConvs, err := env.store.ListUserAIConversations(ctx, userA.Id)
	if err != nil || len(remConvs) != 0 {
		t.Fatalf("expected 0 conversations after DeleteUser cascade, got %d err=%v", len(remConvs), err)
	}
}

func TestCancelOnDisconnectLeavesNoOrphanedToolCalls(t *testing.T) {
	env := newAITestEnv(t)
	_, adminTok := env.seedUser(t, "carol", "admin")

	// First turn streams partial text then blocks until client cancels.
	firstStarted := make(chan struct{})
	prov := &scriptedProvider{
		onCall: func(ctx context.Context, _ ai.ChatRequest, onDelta func(ai.StreamDelta) error) (*ai.AssistantTurn, error) {
			if onDelta != nil {
				_ = onDelta(ai.StreamDelta{Text: "Partial answer"})
			}
			close(firstStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) { return prov, nil })

	cancelCtx, cancel := context.WithCancel(context.Background())
	req := connect.NewRequest(&v1.SendAIMessageRequest{Message: "Start long response"})
	req.Header().Set("Authorization", "Bearer "+adminTok)
	stream, err := env.client.SendMessage(cancelCtx, req)
	if err != nil {
		t.Fatal(err)
	}

	var convID string
	doneRead := make(chan struct{})
	go func() {
		defer close(doneRead)
		for stream.Receive() {
			if stream.Msg().Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_CONVERSATION {
				convID = stream.Msg().ConversationId
			}
		}
	}()

	<-firstStarted
	cancel()
	<-doneRead
	stream.Close()

	// Wait briefly for server disconnect cleanup, then verify conversation is intact and continuable.
	time.Sleep(50 * time.Millisecond)
	if convID == "" {
		listReq := connect.NewRequest(&v1.ListAIConversationsRequest{})
		listReq.Header().Set("Authorization", "Bearer "+adminTok)
		lr, err := env.client.ListConversations(context.Background(), listReq)
		if err != nil || len(lr.Msg.Conversations) == 0 {
			t.Fatalf("expected persisted conversation after cancel: err=%v", err)
		}
		convID = lr.Msg.Conversations[0].Id
	}

	getReq := connect.NewRequest(&v1.GetAIConversationRequest{ConversationId: convID})
	getReq.Header().Set("Authorization", "Bearer "+adminTok)
	detail, err := env.client.GetConversation(context.Background(), getReq)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Msg.Messages) < 2 || detail.Msg.Messages[1].Content != "Partial answer" {
		t.Fatalf("expected partial assistant message persisted on disconnect, got %+v", detail.Msg.Messages)
	}

	// Follow-up turn succeeds cleanly.
	env.manager.SetProviderFactory(func(ai.Settings) (ai.Provider, error) {
		return &scriptedProvider{turns: []*ai.AssistantTurn{{Text: "Continued cleanly."}}}, nil
	})
	nextReq := connect.NewRequest(&v1.SendAIMessageRequest{
		ConversationId: convID,
		Message:        "Continue please",
	})
	nextReq.Header().Set("Authorization", "Bearer "+adminTok)
	nextStream, err := env.client.SendMessage(context.Background(), nextReq)
	if err != nil {
		t.Fatal(err)
	}
	nextEvents := collectStreamEvents(t, nextStream)
	var sawCompleted bool
	for _, ev := range nextEvents {
		if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE && ev.Status == "completed" {
			sawCompleted = true
		}
	}
	if !sawCompleted {
		t.Fatalf("expected follow-up turn after disconnect to complete cleanly, got %+v", nextEvents)
	}
}

func TestStreamAuthAndRBACRejection(t *testing.T) {
	env := newAITestEnv(t)
	ctx := context.Background()

	// Unauthenticated request rejected.
	unauthReq := connect.NewRequest(&v1.SendAIMessageRequest{Message: "hello"})
	stream, err := env.client.SendMessage(ctx, unauthReq)
	if err == nil {
		stream.Receive()
		err = stream.Err()
		stream.Close()
	}
	if err == nil || connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("expected CodeUnauthenticated, got %v", err)
	}

	// Role without AI Read rejected.
	if err := env.enforcer.SetPermissionsForRole("no-ai", []*v1.Permission{
		{Resource: optionsv1.ResourceType_RESOURCE_TYPE_SERVERS, Action: optionsv1.ActionType_ACTION_TYPE_READ, ObjectId: "*"},
	}); err != nil {
		t.Fatal(err)
	}
	_, noAITok := env.seedUser(t, "dave", "no-ai")

	deniedReq := connect.NewRequest(&v1.SendAIMessageRequest{Message: "hello"})
	deniedReq.Header().Set("Authorization", "Bearer "+noAITok)
	deniedStream, err := env.client.SendMessage(ctx, deniedReq)
	if err == nil {
		deniedStream.Receive()
		err = deniedStream.Err()
		deniedStream.Close()
	}
	if err == nil || connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("expected CodePermissionDenied, got %v", err)
	}

	// Oversized prompt (>16 KB) rejected.
	_, adminTok := env.seedUser(t, "eve", "admin")
	bigReq := connect.NewRequest(&v1.SendAIMessageRequest{Message: strings.Repeat("x", 17*1024)})
	bigReq.Header().Set("Authorization", "Bearer "+adminTok)
	bigStream, err := env.client.SendMessage(ctx, bigReq)
	if err == nil {
		bigStream.Receive()
		err = bigStream.Err()
		bigStream.Close()
	}
	if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for oversized prompt, got %v", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("unexpected context.Canceled")
	}
}
