package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/auth"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// Manager coordinates DiscoAI configuration, conversations, approvals, LLM providers, MCP sessions, and streaming.
type Manager struct {
	store           *storage.Store
	settings        *SettingsStore
	convs           *ConversationStore
	limiter         *GuardrailLimiter
	bridge          *mcp.Bridge
	authManager     *auth.Manager
	enforcer        *rbac.Enforcer
	log             *logger.Logger
	sharedTransport http.RoundTripper
	httpClient      *http.Client // optional override for tests
	newProvider     func(Settings) (Provider, error)
}

// NewManager creates a DiscoAI manager wired to storage, config defaults, MCP bridge, auth, and RBAC.
func NewManager(
	store *storage.Store,
	cfg *config.AIConfig,
	bridge *mcp.Bridge,
	authManager *auth.Manager,
	enforcer *rbac.Enforcer,
	log *logger.Logger,
) *Manager {
	m := &Manager{
		store:           store,
		settings:        NewSettingsStore(store, cfg),
		convs:           NewConversationStore(store),
		limiter:         NewGuardrailLimiter(),
		bridge:          bridge,
		authManager:     authManager,
		enforcer:        enforcer,
		log:             log,
		sharedTransport: newSharedGuardedTransport(),
	}
	m.newProvider = func(s Settings) (Provider, error) {
		client := m.httpClient
		if client == nil {
			client = newGuardedHTTPClient(m.sharedTransport, s.AllowPrivateEndpoints)
		}
		return NewProvider(s, client)
	}
	return m
}

// Settings returns the current effective global AI settings.
func (m *Manager) Settings(ctx context.Context) Settings {
	return m.settings.Get(ctx)
}

// UpdateSettings validates and persists partial AI setting updates.
func (m *Manager) UpdateSettings(ctx context.Context, patch ConfigPatch) (Settings, error) {
	return m.settings.Update(ctx, patch)
}

// Capabilities resolves the effective AI Read, AI Write, and AI Execute permissions for user under cfg.
func (m *Manager) Capabilities(user *v1.User, cfg Settings) mcp.CapabilitySet {
	if user == nil || m.enforcer == nil {
		return mcp.CapabilitySet{}
	}
	canRead, err := m.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_AI, optionsv1.ActionType_ACTION_TYPE_READ, "*")
	if err != nil || !canRead {
		return mcp.CapabilitySet{}
	}
	if cfg.ReadOnly {
		return mcp.CapabilitySet{Read: true}
	}
	canWrite, _ := m.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_AI, optionsv1.ActionType_ACTION_TYPE_WRITE, "*")
	canExecute, _ := m.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_AI, optionsv1.ActionType_ACTION_TYPE_EXECUTE, "*")
	return mcp.CapabilitySet{
		Read:    true,
		Write:   canWrite,
		Execute: canExecute,
	}
}

// CanUse reports whether user holds AI Read permission.
func (m *Manager) CanUse(user *v1.User) bool {
	if user == nil || m.enforcer == nil {
		return false
	}
	allowed, err := m.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_AI, optionsv1.ActionType_ACTION_TYPE_READ, "*")
	return err == nil && allowed
}

// SetProviderFactory overrides how LLM providers are constructed (primarily for testing).
func (m *Manager) SetProviderFactory(fn func(Settings) (Provider, error)) {
	if fn != nil {
		m.newProvider = fn
	}
}

// SetHTTPClient overrides the outbound HTTP client (primarily for testing).
func (m *Manager) SetHTTPClient(client *http.Client) {
	m.httpClient = client
}

// ListModels queries the configured (or draft) LLM provider for available models.
func (m *Manager) ListModels(ctx context.Context, draft ConfigPatch) ([]ModelInfo, error) {
	cfg, err := m.settings.ApplyDraft(ctx, draft)
	if err != nil {
		return nil, err
	}
	provider, err := m.newProvider(cfg)
	if err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return provider.ListModels(probeCtx)
}

// TestConnection tests connectivity to the configured (or draft) LLM provider.
func (m *Manager) TestConnection(ctx context.Context, draft ConfigPatch) (ok bool, msg string, latencyMs int64, modelCount int) {
	cfg, err := m.settings.ApplyDraft(ctx, draft)
	if err != nil {
		return false, err.Error(), 0, 0
	}
	provider, err := m.newProvider(cfg)
	if err != nil {
		return false, err.Error(), 0, 0
	}

	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	start := time.Now()
	models, err := provider.ListModels(probeCtx)
	latencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return false, friendlyErrorMessage(err), latencyMs, 0
	}

	if cfg.Model != "" && len(models) > 0 {
		found := false
		for _, mod := range models {
			if mod.ID == cfg.Model {
				found = true
				break
			}
		}
		if !found {
			return true, fmt.Sprintf("Connected (%d models found; selected model %q was not in models list)", len(models), cfg.Model), latencyMs, len(models)
		}
	}

	return true, fmt.Sprintf("Connected (%d models available)", len(models)), latencyMs, len(models)
}

// ToolSummary describes an MCP tool visible to a user inside DiscoAI.
type ToolSummary struct {
	Name             string
	Title            string
	Description      string
	ReadOnly         bool
	Destructive      bool
	Capability       string
	RequiresApproval bool
}

// ListTools returns the MCP tools visible to a caller in DiscoAI under their effective AI capabilities.
func (m *Manager) ListTools(ctx context.Context, user *v1.User, authHeader, remoteAddr string) ([]ToolSummary, error) {
	cfg := m.settings.Get(ctx)
	caps := m.Capabilities(user, cfg)
	if !caps.Read {
		return nil, errors.New("insufficient DiscoAI permissions")
	}
	session, err := m.bridge.Connect(ctx, mcp.Caller{
		User:         user,
		AuthHeader:   authHeader,
		RemoteAddr:   remoteAddr,
		SourcePrefix: "discoai",
	}, caps)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	res, err := session.Client.ListTools(ctx, nil)
	if err != nil {
		return nil, err
	}

	out := make([]ToolSummary, 0, len(res.Tools))
	for _, t := range res.Tools {
		title := t.Name
		readOnly := false
		destructive := false
		if t.Title != "" {
			title = t.Title
		}
		if t.Annotations != nil {
			if t.Annotations.Title != "" {
				title = t.Annotations.Title
			}
			readOnly = t.Annotations.ReadOnlyHint
			if t.Annotations.DestructiveHint != nil {
				destructive = *t.Annotations.DestructiveHint
			}
		}
		capKind := classifyToolMetaCapability(t.Name, readOnly)
		out = append(out, ToolSummary{
			Name:             t.Name,
			Title:            title,
			Description:      t.Description,
			ReadOnly:         readOnly,
			Destructive:      destructive,
			Capability:       string(capKind),
			RequiresApproval: !readOnly,
		})
	}
	return out, nil
}

// GetStatusProto builds the ConnectRPC GetAIStatusResponse for user.
func (m *Manager) GetStatusProto(ctx context.Context, user *v1.User) *v1.GetAIStatusResponse {
	cfg := m.settings.Get(ctx)
	caps := m.Capabilities(user, cfg)
	return &v1.GetAIStatusResponse{
		Enabled:               cfg.Enabled,
		Configured:            cfg.IsConfigured(),
		CanUse:                caps.Read,
		CanWrite:              caps.Write,
		CanExecute:            caps.Execute,
		ReadOnly:              cfg.ReadOnly,
		Provider:              cfg.Provider,
		Model:                 cfg.Model,
		AllowPrivateEndpoints: cfg.AllowPrivateEndpoints,
	}
}

// GetConfigProto builds the ConnectRPC GetAIConfigResponse with masked API key metadata.
func (m *Manager) GetConfigProto(ctx context.Context) *v1.GetAIConfigResponse {
	return toAIConfigProto(m.settings.Get(ctx))
}

// UpdateConfigProto applies an UpdateAIConfigRequest and returns the updated masked config.
func (m *Manager) UpdateConfigProto(ctx context.Context, req *v1.UpdateAIConfigRequest) (*v1.GetAIConfigResponse, error) {
	patch := ConfigPatch{
		Enabled:      req.Enabled,
		Provider:     req.Provider,
		BaseURL:      req.BaseUrl,
		APIKey:       req.ApiKey,
		ClearAPIKey:  req.GetClearApiKey(),
		Model:        req.Model,
		SystemPrompt: req.SystemPrompt,
		ReadOnly:     req.ReadOnly,
	}
	if req.MaxSteps != nil {
		steps := int(*req.MaxSteps)
		patch.MaxSteps = &steps
	}
	if req.MaxTokens != nil {
		tokens := int(*req.MaxTokens)
		patch.MaxTokens = &tokens
	}
	next, err := m.settings.Update(ctx, patch)
	if err != nil {
		return nil, err
	}
	return toAIConfigProto(next), nil
}

// TestConnectionProto tests a saved or draft provider config for ConnectRPC.
func (m *Manager) TestConnectionProto(ctx context.Context, req *v1.TestAIConnectionRequest) *v1.TestAIConnectionResponse {
	ok, message, latencyMs, modelCount := m.TestConnection(ctx, ConfigPatch{
		Provider:    req.Provider,
		BaseURL:     req.BaseUrl,
		APIKey:      req.ApiKey,
		ClearAPIKey: req.GetClearApiKey(),
		Model:       req.Model,
	})
	return &v1.TestAIConnectionResponse{
		Ok:         ok,
		Message:    message,
		LatencyMs:  latencyMs,
		ModelCount: int32(modelCount),
	}
}

// ListModelsProto lists available models from the saved or draft provider for ConnectRPC.
func (m *Manager) ListModelsProto(ctx context.Context, req *v1.ListAIModelsRequest) ([]*v1.AIModelInfo, error) {
	models, err := m.ListModels(ctx, ConfigPatch{
		Provider:    req.Provider,
		BaseURL:     req.BaseUrl,
		APIKey:      req.ApiKey,
		ClearAPIKey: req.GetClearApiKey(),
	})
	if err != nil {
		return nil, err
	}
	out := make([]*v1.AIModelInfo, 0, len(models))
	for _, mod := range models {
		out = append(out, &v1.AIModelInfo{
			Id:          mod.ID,
			DisplayName: mod.DisplayName,
		})
	}
	return out, nil
}

// ListToolsProto returns MCP tools accessible to user as protobuf records.
func (m *Manager) ListToolsProto(ctx context.Context, user *v1.User, authHeader, remoteAddr string) ([]*v1.AIToolInfo, error) {
	tools, err := m.ListTools(ctx, user, authHeader, remoteAddr)
	if err != nil {
		return nil, err
	}
	out := make([]*v1.AIToolInfo, 0, len(tools))
	for _, t := range tools {
		out = append(out, &v1.AIToolInfo{
			Name:             t.Name,
			Title:            t.Title,
			Description:      t.Description,
			ReadOnly:         t.ReadOnly,
			Destructive:      t.Destructive,
			Capability:       t.Capability,
			RequiresApproval: t.RequiresApproval,
		})
	}
	return out, nil
}

// ListConversationsProto lists conversations owned by user.
func (m *Manager) ListConversationsProto(ctx context.Context, user *v1.User) ([]*v1.AIConversationSummary, error) {
	if user == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	return m.convs.ListConversations(ctx, user.Id)
}

// GetConversationProto loads one user-owned conversation with messages and pending approvals.
func (m *Manager) GetConversationProto(ctx context.Context, user *v1.User, convID string) (*v1.GetAIConversationResponse, error) {
	if user == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	if strings.TrimSpace(convID) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required"))
	}
	res, err := m.convs.GetConversationDetail(ctx, user.Id, convID)
	if err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load conversation"))
	}
	return res, nil
}

// DeleteConversationProto deletes one user-owned conversation.
func (m *Manager) DeleteConversationProto(ctx context.Context, user *v1.User, convID string) error {
	if user == nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	if strings.TrimSpace(convID) == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required"))
	}
	if err := m.convs.DeleteConversation(ctx, user.Id, convID); err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return connect.NewError(connect.CodeNotFound, err)
		}
		return connect.NewError(connect.CodeInternal, errors.New("failed to delete conversation"))
	}
	return nil
}

// ClearConversationsProto deletes all conversations owned by user.
func (m *Manager) ClearConversationsProto(ctx context.Context, user *v1.User) (int32, error) {
	if user == nil {
		return 0, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	n, err := m.convs.ClearConversations(ctx, user.Id)
	if err != nil {
		return 0, connect.NewError(connect.CodeInternal, errors.New("failed to clear conversations"))
	}
	return n, nil
}

// StreamSendMessageProto authenticates, enforces guardrails, persists the user prompt, and streams a turn.
func (m *Manager) StreamSendMessageProto(
	ctx context.Context,
	authHeader string,
	remoteAddr string,
	req *v1.SendAIMessageRequest,
	send func(*v1.AIChatEvent) error,
) error {
	user, cfg, caps, err := m.authorizeStream(ctx, authHeader)
	if err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.Message) == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("message must not be empty"))
	}
	prompt := strings.TrimSpace(req.Message)
	if len(prompt) > maxUserPromptBytes {
		return connect.NewError(connect.CodeInvalidArgument, ErrPromptTooLarge)
	}

	release, err := m.limiter.Acquire(user.Id, cfg, true)
	if err != nil {
		return connect.NewError(connect.CodeResourceExhausted, err)
	}
	defer release()

	provider, err := m.newProvider(cfg)
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	var conv *v1.AIConversation
	if strings.TrimSpace(req.ConversationId) == "" {
		conv, err = m.convs.CreateConversation(ctx, user.Id, prompt, cfg.MaxConversationsPerUser)
		if err != nil {
			return connect.NewError(connect.CodeInternal, errors.New("failed to create conversation"))
		}
	} else {
		conv, err = m.convs.GetOwnedConversation(ctx, user.Id, req.ConversationId)
		if err != nil {
			if errors.Is(err, ErrConversationNotFound) {
				return connect.NewError(connect.CodeNotFound, err)
			}
			return connect.NewError(connect.CodeInternal, errors.New("failed to load conversation"))
		}
		// Cleanly cancel any pending approvals left open before appending a new user turn.
		if err := m.convs.CancelPendingApprovals(ctx, user.Id, conv.Id, "Tool approval was cancelled because the user sent a new message."); err != nil {
			return connect.NewError(connect.CodeInternal, errors.New("failed to reset pending approvals"))
		}
	}

	if err := m.convs.AppendMessage(ctx, &v1.AIMessage{
		ConversationId: conv.Id,
		UserId:         user.Id,
		Role:           "user",
		Content:        prompt,
	}); err != nil {
		if m.log != nil {
			m.log.Error("DiscoAI failed to persist user message: %v", err)
		}
		return connect.NewError(connect.CodeInternal, errors.New("failed to persist message"))
	}

	resolvedCtx := ResolvePageContext(ctx, m.store, m.enforcer, user, fromProtoPageContext(req.Context))
	return m.runStreamSession(ctx, authHeader, remoteAddr, user, cfg, caps, provider, conv, resolvedCtx, nil, nil, send)
}

// StreamResolveApprovalsProto validates server-tracked approval IDs and streams the continuation turn.
func (m *Manager) StreamResolveApprovalsProto(
	ctx context.Context,
	authHeader string,
	remoteAddr string,
	req *v1.ResolveAIToolApprovalsRequest,
	send func(*v1.AIChatEvent) error,
) error {
	user, cfg, caps, err := m.authorizeStream(ctx, authHeader)
	if err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.ConversationId) == "" || len(req.Decisions) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id and at least one approval decision are required"))
	}

	release, err := m.limiter.Acquire(user.Id, cfg, false)
	if err != nil {
		return connect.NewError(connect.CodeResourceExhausted, err)
	}
	defer release()

	provider, err := m.newProvider(cfg)
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	conv, err := m.convs.GetOwnedConversation(ctx, user.Id, req.ConversationId)
	if err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return connect.NewError(connect.CodeNotFound, err)
		}
		return connect.NewError(connect.CodeInternal, errors.New("failed to load conversation"))
	}

	claimed, remaining, err := m.convs.ClaimApprovals(ctx, user.Id, conv.Id, req.Decisions)
	if err != nil {
		if errors.Is(err, ErrApprovalInvalid) {
			return connect.NewError(connect.CodeFailedPrecondition, err)
		}
		return connect.NewError(connect.CodeInternal, errors.New("failed to resolve tool approvals"))
	}

	resolvedCtx := ResolvePageContext(ctx, m.store, m.enforcer, user, fromProtoPageContext(req.Context))
	return m.runStreamSession(ctx, authHeader, remoteAddr, user, cfg, caps, provider, conv, resolvedCtx, claimed, remaining, send)
}

func (m *Manager) authorizeStream(ctx context.Context, authHeader string) (*v1.User, Settings, mcp.CapabilitySet, error) {
	user, err := m.authManager.AuthenticateFromHeader(ctx, authHeader)
	if err != nil {
		return nil, Settings{}, mcp.CapabilitySet{}, connect.NewError(connect.CodeUnauthenticated, errors.New("unauthorized"))
	}
	cfg := m.settings.Get(ctx)
	caps := m.Capabilities(user, cfg)
	if !caps.Read {
		return nil, Settings{}, mcp.CapabilitySet{}, connect.NewError(connect.CodePermissionDenied, errors.New("your role does not have AI Read permission"))
	}
	if !cfg.Enabled {
		return nil, Settings{}, mcp.CapabilitySet{}, connect.NewError(connect.CodeFailedPrecondition, errors.New("DiscoAI is disabled by an administrator"))
	}
	if !cfg.IsConfigured() {
		return nil, Settings{}, mcp.CapabilitySet{}, connect.NewError(connect.CodeFailedPrecondition, errors.New("DiscoAI is not configured yet"))
	}
	return user, cfg, caps, nil
}

func (m *Manager) runStreamSession(
	ctx context.Context,
	authHeader, remoteAddr string,
	user *v1.User,
	cfg Settings,
	caps mcp.CapabilitySet,
	provider Provider,
	conv *v1.AIConversation,
	resolvedCtx *ResolvedPageContext,
	claimed []ResolvedApproval,
	remaining []*v1.AIToolApproval,
	send func(*v1.AIChatEvent) error,
) error {
	var sendMu sync.Mutex
	sendProto := func(ev *v1.AIChatEvent) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return send(ev)
	}
	emit := func(ev Event) error {
		return sendProto(toProtoChatEvent(ev))
	}

	if err := emit(Event{
		Type:           "conversation",
		ConversationID: conv.Id,
		Title:          conv.Title,
	}); err != nil {
		return nil
	}

	// Keep streaming connections alive across reverse proxies while reasoning models think.
	stopKeepalive := make(chan struct{})
	defer close(stopKeepalive)
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopKeepalive:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := sendProto(&v1.AIChatEvent{Type: v1.AIChatEventType_AI_CHAT_EVENT_TYPE_KEEPALIVE}); err != nil {
					return
				}
			}
		}
	}()

	caller := mcp.Caller{
		User:         user,
		AuthHeader:   authHeader,
		RemoteAddr:   remoteAddr,
		SourcePrefix: "discoai",
	}

	err := runAgentLoop(ctx, agentDeps{
		provider: provider,
		bridge:   m.bridge,
		convs:    m.convs,
		log:      m.log,
	}, caller, caps, cfg, conv, resolvedCtx, claimed, remaining, emit)

	if err != nil {
		if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "context canceled") {
			return nil
		}
		if m.log != nil {
			m.log.Warn("DiscoAI stream error user=%s conversation=%s: %v", user.Username, conv.Id, err)
		}
		friendly := friendlyErrorMessage(err)
		_ = emit(Event{Type: "error", Message: friendly})
		_ = emit(Event{Type: "done", Status: "error"})
	}
	return nil
}

func toAIConfigProto(cfg Settings) *v1.GetAIConfigResponse {
	return &v1.GetAIConfigResponse{
		Enabled:               cfg.Enabled,
		Provider:              cfg.Provider,
		BaseUrl:               cfg.BaseURL,
		HasApiKey:             cfg.APIKey != "",
		ApiKeyHint:            MaskAPIKey(cfg.APIKey),
		ApiKeyManagedByEnv:    cfg.APIKeyManagedByEnv,
		Model:                 cfg.Model,
		SystemPrompt:          cfg.SystemPrompt,
		MaxSteps:              int32(cfg.MaxSteps),
		MaxTokens:             int32(cfg.MaxTokens),
		ReadOnly:              cfg.ReadOnly,
		AllowPrivateEndpoints: cfg.AllowPrivateEndpoints,
	}
}

func fromProtoPageContext(ctx *v1.AIPageContext) *ClientPageHint {
	if ctx == nil {
		return nil
	}
	return &ClientPageHint{
		Pathname:   ctx.Pathname,
		ActiveTab:  ctx.ActiveTab,
		ServerID:   ctx.ServerId,
		ActivePath: ctx.ActivePath,
	}
}

func toProtoChatEvent(ev Event) *v1.AIChatEvent {
	var evType v1.AIChatEventType
	switch ev.Type {
	case "conversation":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_CONVERSATION
	case "status":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_STATUS
	case "thinking_delta":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_THINKING_DELTA
	case "text_delta":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TEXT_DELTA
	case "tool_start":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_START
	case "tool_result":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT
	case "approval_required":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED
	case "error":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_ERROR
	case "done":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE
	case "keepalive":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_KEEPALIVE
	}

	return &v1.AIChatEvent{
		Type:             evType,
		ConversationId:   ev.ConversationID,
		Title:            ev.Title,
		Text:             ev.Text,
		CallId:           ev.CallID,
		Name:             ev.Name,
		ToolTitle:        ev.ToolTitle,
		ArgumentsJson:    string(ev.Arguments),
		Result:           ev.Result,
		IsError:          ev.IsError,
		Mutated:          ev.Mutated,
		Destructive:      ev.Destructive,
		Capability:       ev.Capability,
		DurationMs:       ev.DurationMs,
		PendingApprovals: ev.PendingApprovals,
		Step:             int32(ev.Step),
		Status:           ev.Status,
		Message:          ev.Message,
	}
}
