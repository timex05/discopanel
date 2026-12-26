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

	"github.com/discohaus/discopanel/internal/auth"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

const maxChatRequestBytes = 2 << 20 // 2 MiB

// Manager coordinates DiscoAI configuration, LLM providers, MCP sessions, and SSE chat streaming.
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

// ChatHandler returns the HTTP SSE handler for POST /api/v1/ai/chat.
func (m *Manager) ChatHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		authHeader := r.Header.Get("Authorization")
		user, err := m.authManager.AuthenticateFromHeader(r.Context(), authHeader)
		if err != nil {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		if !m.CanUse(user) {
			writeJSONError(w, http.StatusForbidden, "your role does not have permission to use DiscoAI")
			return
		}

		cfg := m.settings.Get(r.Context())
		if !cfg.Enabled {
			writeJSONError(w, http.StatusServiceUnavailable, "DiscoAI is disabled by an administrator")
			return
		}
		if !cfg.IsConfigured() {
			writeJSONError(w, http.StatusServiceUnavailable, "DiscoAI is not configured yet")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxChatRequestBytes)
		var req RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid chat request payload")
			return
		}
		if len(req.Messages) == 0 {
			writeJSONError(w, http.StatusBadRequest, "messages must not be empty")
			return
		}

		provider, err := m.newProvider(cfg)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		rc := http.NewResponseController(w)
		_ = rc.Flush()

		var writeMu sync.Mutex
		emit := func(ev Event) error {
			b, err := json.Marshal(ev)
			if err != nil {
				return err
			}
			writeMu.Lock()
			defer writeMu.Unlock()
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return err
			}
			_ = rc.Flush()
			return nil
		}

		// Keep SSE connections alive across proxies while reasoning models think
		stopKeepalive := make(chan struct{})
		defer close(stopKeepalive)
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-stopKeepalive:
					return
				case <-r.Context().Done():
					return
				case <-ticker.C:
					writeMu.Lock()
					_, err := fmt.Fprint(w, ": keepalive\n\n")
					if err == nil {
						_ = rc.Flush()
					}
					writeMu.Unlock()
					if err != nil {
						return
					}
				}
			}
		}()

		caller := mcp.Caller{
			User:       user,
			AuthHeader: authHeader,
			RemoteAddr: r.RemoteAddr,
		}

		if err := RunAgent(r.Context(), provider, m.bridge, caller, cfg, req, emit); err != nil {
			if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "context canceled") {
				return
			}
			if m.log != nil {
				m.log.Warn("DiscoAI chat error for user %s: %v", user.Username, err)
			}
			_ = emit(Event{Type: "error", Message: err.Error()})
			_ = emit(Event{Type: "done", Status: "error"})
		}
	})
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
