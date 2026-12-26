package ai

import (
	"context"
	"encoding/json"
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

// Manager coordinates DiscoAI configuration, LLM providers, MCP sessions, and ConnectRPC chat streaming.
type Manager struct {
	settings    *SettingsStore
	bridge      *mcp.Bridge
	authManager *auth.Manager
	enforcer    *rbac.Enforcer
	log         *logger.Logger
	httpClient  *http.Client
	newProvider func(Settings) (Provider, error)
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
		settings:    NewSettingsStore(store, cfg),
		bridge:      bridge,
		authManager: authManager,
		enforcer:    enforcer,
		log:         log,
	}
	m.newProvider = func(s Settings) (Provider, error) {
		return NewProvider(s, m.httpClient)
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

// CanUse reports whether the given user has RBAC permission to use DiscoAI.
func (m *Manager) CanUse(user *v1.User) bool {
	if user == nil || m.enforcer == nil {
		return false
	}
	allowed, err := m.enforcer.Enforce(user.Roles, optionsv1.ResourceType_RESOURCE_TYPE_AI, optionsv1.ActionType_ACTION_TYPE_READ, "*")
	return err == nil && allowed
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
		return false, err.Error(), latencyMs, 0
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
			return true, fmt.Sprintf("Connected (%d models found; selected model %q was not in /models list)", len(models), cfg.Model), latencyMs, len(models)
		}
	}

	return true, fmt.Sprintf("Connected (%d models available)", len(models)), latencyMs, len(models)
}

// ToolSummary describes an MCP tool visible to a user.
type ToolSummary struct {
	Name        string
	Title       string
	Description string
	ReadOnly    bool
	Destructive bool
}

// SetProviderFactory overrides how LLM providers are constructed (primarily for testing).
func (m *Manager) SetProviderFactory(fn func(Settings) (Provider, error)) {
	if fn != nil {
		m.newProvider = fn
	}
}

// ListTools returns the MCP tools visible to a caller in DiscoAI.
func (m *Manager) ListTools(ctx context.Context, user *v1.User, authHeader, remoteAddr string) ([]ToolSummary, error) {
	cfg := m.settings.Get(ctx)
	session, err := m.bridge.Connect(ctx, mcp.Caller{
		User:       user,
		AuthHeader: authHeader,
		RemoteAddr: remoteAddr,
	}, cfg.ReadOnly)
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
		out = append(out, ToolSummary{
			Name:        t.Name,
			Title:       title,
			Description: t.Description,
			ReadOnly:    readOnly,
			Destructive: destructive,
		})
	}
	return out, nil
}

// GetStatusProto builds the ConnectRPC GetAIStatusResponse for user.
func (m *Manager) GetStatusProto(ctx context.Context, user *v1.User) *v1.GetAIStatusResponse {
	cfg := m.settings.Get(ctx)
	return &v1.GetAIStatusResponse{
		Enabled:    cfg.Enabled,
		Configured: cfg.IsConfigured(),
		CanUse:     m.CanUse(user),
		ReadOnly:   cfg.ReadOnly,
		Provider:   cfg.Provider,
		Model:      cfg.Model,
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
			Name:        t.Name,
			Title:       t.Title,
			Description: t.Description,
			ReadOnly:    t.ReadOnly,
			Destructive: t.Destructive,
		})
	}
	return out, nil
}

func toAIConfigProto(cfg Settings) *v1.GetAIConfigResponse {
	return &v1.GetAIConfigResponse{
		Enabled:      cfg.Enabled,
		Provider:     cfg.Provider,
		BaseUrl:      cfg.BaseURL,
		HasApiKey:    cfg.APIKey != "",
		ApiKeyHint:   MaskAPIKey(cfg.APIKey),
		Model:        cfg.Model,
		SystemPrompt: cfg.SystemPrompt,
		MaxSteps:     int32(cfg.MaxSteps),
		ReadOnly:     cfg.ReadOnly,
	}
}

// StreamChatProto authenticates, enforces RBAC, and streams a DiscoAI turn over ConnectRPC.
func (m *Manager) StreamChatProto(
	ctx context.Context,
	authHeader string,
	remoteAddr string,
	req *v1.AIChatRequest,
	send func(*v1.AIChatEvent) error,
) error {
	user, err := m.authManager.AuthenticateFromHeader(ctx, authHeader)
	if err != nil {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("unauthorized"))
	}

	if !m.CanUse(user) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("your role does not have permission to use DiscoAI"))
	}

	cfg := m.settings.Get(ctx)
	if !cfg.Enabled {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("DiscoAI is disabled by an administrator"))
	}
	if !cfg.IsConfigured() {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("DiscoAI is not configured yet"))
	}

	if req == nil || len(req.Messages) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("messages must not be empty"))
	}

	provider, err := m.newProvider(cfg)
	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	var sendMu sync.Mutex
	sendProto := func(ev *v1.AIChatEvent) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return send(ev)
	}

	emit := func(ev Event) error {
		return sendProto(toProtoChatEvent(ev))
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
		User:       user,
		AuthHeader: authHeader,
		RemoteAddr: remoteAddr,
	}

	if err := RunAgent(ctx, provider, m.bridge, caller, cfg, fromProtoChatRequest(req), emit); err != nil {
		if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "context canceled") {
			return nil
		}
		if m.log != nil {
			m.log.Warn("DiscoAI chat error for user %s: %v", user.Username, err)
		}
		_ = emit(Event{Type: "error", Message: err.Error()})
		_ = emit(Event{Type: "done", Status: "error"})
	}
	return nil
}

func fromProtoChatRequest(req *v1.AIChatRequest) RunRequest {
	msgs := make([]Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m == nil {
			continue
		}
		msg := Message{
			Role:       m.Role,
			Content:    m.Content,
			Thinking:   m.Thinking,
			ToolCallID: m.ToolCallId,
			ToolName:   m.ToolName,
			IsError:    m.IsError,
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]ToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				if tc == nil {
					continue
				}
				args := strings.TrimSpace(tc.ArgumentsJson)
				if args == "" || !json.Valid([]byte(args)) {
					args = "{}"
				}
				var extra json.RawMessage
				if rawExtra := strings.TrimSpace(tc.ExtraContentJson); rawExtra != "" && json.Valid([]byte(rawExtra)) {
					extra = json.RawMessage(rawExtra)
				}
				tcs = append(tcs, ToolCall{
					ID:           tc.Id,
					Name:         tc.Name,
					Arguments:    json.RawMessage(args),
					ExtraContent: extra,
				})
			}
			msg.ToolCalls = tcs
		}
		msgs = append(msgs, msg)
	}

	out := RunRequest{Messages: msgs}
	if req.Context != nil {
		pc := &PageContext{
			Pathname:  req.Context.Pathname,
			Section:   req.Context.Section,
			ActiveTab: req.Context.ActiveTab,
		}
		if s := req.Context.Server; s != nil {
			pc.Server = &ServerContext{
				ID:         s.Id,
				Name:       s.Name,
				Status:     s.Status,
				MCVersion:  s.McVersion,
				ModLoader:  s.ModLoader,
				Players:    s.Players,
				MemoryMB:   s.MemoryMb,
				Port:       s.Port,
				ActivePath: s.ActivePath,
			}
		}
		out.Context = pc
	}
	if req.ResumeDecision != nil && req.ResumeDecision.CallId != "" {
		out.ResumeDecision = &ResumeDecision{
			CallID:   req.ResumeDecision.CallId,
			Approved: req.ResumeDecision.Approved,
		}
	}
	return out
}

func toProtoChatEvent(ev Event) *v1.AIChatEvent {
	var evType v1.AIChatEventType
	switch ev.Type {
	case "status":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_STATUS
	case "thinking_delta":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_THINKING_DELTA
	case "text_delta":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TEXT_DELTA
	case "assistant_turn":
		evType = v1.AIChatEventType_AI_CHAT_EVENT_TYPE_ASSISTANT_TURN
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

	protoEv := &v1.AIChatEvent{
		Type:          evType,
		Text:          ev.Text,
		CallId:        ev.CallID,
		Name:          ev.Name,
		Title:         ev.Title,
		ArgumentsJson: string(ev.Arguments),
		Result:        ev.Result,
		IsError:       ev.IsError,
		Mutated:       ev.Mutated,
		Destructive:   ev.Destructive,
		DurationMs:    ev.DurationMs,
		Step:          int32(ev.Step),
		Status:        ev.Status,
		Message:       ev.Message,
	}
	if len(ev.ToolCalls) > 0 {
		tcs := make([]*v1.AIToolCall, 0, len(ev.ToolCalls))
		for _, tc := range ev.ToolCalls {
			tcs = append(tcs, &v1.AIToolCall{
				Id:               tc.ID,
				Name:             tc.Name,
				ArgumentsJson:    string(tc.Arguments),
				ExtraContentJson: string(tc.ExtraContent),
			})
		}
		protoEv.ToolCalls = tcs
	}
	return protoEv
}
