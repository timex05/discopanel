package ai

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/netguard"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"
	ProviderGemini    = "gemini"
	ProviderOllama    = "ollama"

	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultGeminiBaseURL    = "https://generativelanguage.googleapis.com/v1beta/openai"
	DefaultOllamaBaseURL    = "http://localhost:11434"
	DefaultModel            = "gpt-4o-mini"

	DefaultMaxSteps  = 12
	MinMaxSteps      = 1
	MaxMaxSteps      = 25
	DefaultMaxTokens = 8192
	MinMaxTokens     = 256
	MaxMaxTokens     = 131072

	DefaultMaxConversationsPerUser = 50
	DefaultApprovalTTL             = 10 * time.Minute
	DefaultStreamIdleTimeout       = 90 * time.Second
	DefaultToolTimeout             = 30 * time.Second
	DefaultLongToolTimeout         = 120 * time.Second
	DefaultTurnTimeout             = 5 * time.Minute
	DefaultMaxConcurrentPerUser    = 1
	DefaultMaxConcurrentGlobal     = 8
	DefaultRateLimitTurns          = 20
	DefaultRateLimitWindow         = 10 * time.Minute
)

const (
	settingAIEnabled      = "ai.enabled"
	settingAIProvider     = "ai.provider"
	settingAIBaseURL      = "ai.base_url"
	settingAIAPIKey       = "ai.api_key"
	settingAIModel        = "ai.model"
	settingAISystemPrompt = "ai.system_prompt"
	settingAIMaxSteps     = "ai.max_steps"
	settingAIMaxTokens    = "ai.max_tokens"
	settingAIReadOnly     = "ai.read_only"
)

// ErrPrivateEndpointBlocked is returned when a provider URL targets loopback or private LAN while disabled.
var ErrPrivateEndpointBlocked = errors.New("private and loopback AI endpoints are disabled; set ai.allow_private_endpoints: true (or DISCOPANEL_AI_ALLOW_PRIVATE_ENDPOINTS=true) to allow local/LAN providers such as Ollama")

// Settings holds the effective global DiscoAI configuration and guardrail limits.
type Settings struct {
	Enabled               bool
	Provider              string
	BaseURL               string
	APIKey                string
	APIKeyManagedByEnv    bool
	Model                 string
	SystemPrompt          string
	MaxSteps              int
	MaxTokens             int
	ReadOnly              bool
	AllowPrivateEndpoints bool

	// Runtime guardrails sourced from server config/env (never mutated from WebUI).
	MaxConversationsPerUser int
	ApprovalTTL             time.Duration
	StreamIdleTimeout       time.Duration
	ToolTimeout             time.Duration
	LongToolTimeout         time.Duration
	TurnTimeout             time.Duration
	MaxConcurrentPerUser    int
	MaxConcurrentGlobal     int
	RateLimitTurns          int
	RateLimitWindow         time.Duration
}

// ConfigPatch represents partial updates applied to Settings.
type ConfigPatch struct {
	Enabled      *bool
	Provider     *string
	BaseURL      *string
	APIKey       *string
	ClearAPIKey  bool
	Model        *string
	SystemPrompt *string
	MaxSteps     *int
	MaxTokens    *int
	ReadOnly     *bool
}

// DefaultBaseURLForProvider returns the canonical default endpoint for provider.
func DefaultBaseURLForProvider(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderAnthropic:
		return DefaultAnthropicBaseURL
	case ProviderGemini:
		return DefaultGeminiBaseURL
	case ProviderOllama:
		return DefaultOllamaBaseURL
	default:
		return DefaultOpenAIBaseURL
	}
}

// IsConfigured reports whether DiscoAI has enough settings to send LLM requests.
func (s Settings) IsConfigured() bool {
	if strings.TrimSpace(s.BaseURL) == "" || strings.TrimSpace(s.Model) == "" {
		return false
	}
	if (s.Provider == ProviderAnthropic || s.Provider == ProviderGemini) && strings.TrimSpace(s.APIKey) == "" {
		return false
	}
	return true
}

// MaskAPIKey returns a safe hint showing only prefix and last four characters.
func MaskAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return "****"
	}
	if len(k) <= 12 {
		return "****" + k[len(k)-4:]
	}
	return k[:4] + "..." + k[len(k)-4:]
}

// ValidateEndpoint validates URL syntax and enforces SSRF/private-endpoint policy fail-fast.
func ValidateEndpoint(rawURL string, allowPrivate bool) (string, error) {
	cleaned := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	u, err := url.Parse(cleaned)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("base_url %q must be a valid http or https URL", cleaned)
	}
	if u.User != nil {
		return "", fmt.Errorf("base_url %q must not embed credentials", cleaned)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("base_url %q must not contain a query string or fragment", cleaned)
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", fmt.Errorf("base_url %q must specify a hostname", cleaned)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if netguard.BlockedWith(addr, allowPrivate, allowPrivate) {
			if addr.Unmap().IsLoopback() || addr.Unmap().IsPrivate() {
				if !allowPrivate {
					return "", ErrPrivateEndpointBlocked
				}
			}
			return "", fmt.Errorf("base_url %q targets a blocked address (link-local, multicast, or cloud metadata)", cleaned)
		}
	} else if !allowPrivate && netguard.TargetsPrivateOrLoopback(cleaned) {
		return "", ErrPrivateEndpointBlocked
	}

	return cleaned, nil
}

// NormalizeAndValidate normalizes fields and validates provider, endpoint policy, and limits.
func NormalizeAndValidate(s Settings) (Settings, error) {
	return normalizeAndValidate(s, true)
}

func normalizeAndValidate(s Settings, enforceEndpointPolicy bool) (Settings, error) {
	s.Provider = strings.ToLower(strings.TrimSpace(s.Provider))
	if s.Provider == "" {
		s.Provider = ProviderOpenAI
	}
	switch s.Provider {
	case ProviderOpenAI, ProviderAnthropic, ProviderGemini, ProviderOllama:
	default:
		return s, fmt.Errorf("provider must be %q, %q, %q, or %q", ProviderOpenAI, ProviderAnthropic, ProviderGemini, ProviderOllama)
	}

	s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if s.BaseURL == "" {
		s.BaseURL = DefaultBaseURLForProvider(s.Provider)
	}

	if enforceEndpointPolicy {
		cleaned, err := ValidateEndpoint(s.BaseURL, s.AllowPrivateEndpoints)
		if err != nil {
			return s, err
		}
		s.BaseURL = cleaned
	} else {
		u, err := url.Parse(s.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return s, fmt.Errorf("base_url %q must be a valid http or https URL", s.BaseURL)
		}
		if u.User != nil {
			return s, fmt.Errorf("base_url %q must not embed credentials", s.BaseURL)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return s, fmt.Errorf("base_url %q must not contain a query string or fragment", s.BaseURL)
		}
	}

	s.APIKey = strings.TrimSpace(s.APIKey)
	s.Model = strings.TrimSpace(s.Model)
	s.SystemPrompt = strings.TrimSpace(s.SystemPrompt)

	if s.MaxSteps == 0 {
		s.MaxSteps = DefaultMaxSteps
	}
	if s.MaxSteps < MinMaxSteps || s.MaxSteps > MaxMaxSteps {
		return s, fmt.Errorf("max_steps must be between %d and %d", MinMaxSteps, MaxMaxSteps)
	}

	if s.MaxTokens == 0 {
		s.MaxTokens = DefaultMaxTokens
	}
	if s.MaxTokens < MinMaxTokens || s.MaxTokens > MaxMaxTokens {
		return s, fmt.Errorf("max_tokens must be between %d and %d", MinMaxTokens, MaxMaxTokens)
	}

	if s.MaxConversationsPerUser <= 0 {
		s.MaxConversationsPerUser = DefaultMaxConversationsPerUser
	}
	if s.ApprovalTTL <= 0 {
		s.ApprovalTTL = DefaultApprovalTTL
	}
	if s.StreamIdleTimeout <= 0 {
		s.StreamIdleTimeout = DefaultStreamIdleTimeout
	}
	if s.ToolTimeout <= 0 {
		s.ToolTimeout = DefaultToolTimeout
	}
	if s.LongToolTimeout <= 0 {
		s.LongToolTimeout = DefaultLongToolTimeout
	}
	if s.TurnTimeout <= 0 {
		s.TurnTimeout = DefaultTurnTimeout
	}
	if s.MaxConcurrentPerUser <= 0 {
		s.MaxConcurrentPerUser = DefaultMaxConcurrentPerUser
	}
	if s.MaxConcurrentGlobal <= 0 {
		s.MaxConcurrentGlobal = DefaultMaxConcurrentGlobal
	}
	if s.RateLimitTurns <= 0 {
		s.RateLimitTurns = DefaultRateLimitTurns
	}
	if s.RateLimitWindow <= 0 {
		s.RateLimitWindow = DefaultRateLimitWindow
	}

	return s, nil
}

// SettingsStore manages global DiscoAI settings backed by config defaults, SQLite system_settings, and an in-memory cache.
type SettingsStore struct {
	mu       sync.RWMutex
	store    *storage.Store
	defaults Settings
	cached   *Settings
}

// NewSettingsStore builds a SettingsStore seeded with static config defaults.
func NewSettingsStore(store *storage.Store, cfg *config.AIConfig) *SettingsStore {
	def := Settings{
		Provider:                ProviderOpenAI,
		BaseURL:                 DefaultOpenAIBaseURL,
		Model:                   DefaultModel,
		MaxSteps:                DefaultMaxSteps,
		MaxTokens:               DefaultMaxTokens,
		MaxConversationsPerUser: DefaultMaxConversationsPerUser,
		ApprovalTTL:             DefaultApprovalTTL,
		StreamIdleTimeout:       DefaultStreamIdleTimeout,
		ToolTimeout:             DefaultToolTimeout,
		LongToolTimeout:         DefaultLongToolTimeout,
		TurnTimeout:             DefaultTurnTimeout,
		MaxConcurrentPerUser:    DefaultMaxConcurrentPerUser,
		MaxConcurrentGlobal:     DefaultMaxConcurrentGlobal,
		RateLimitTurns:          DefaultRateLimitTurns,
		RateLimitWindow:         DefaultRateLimitWindow,
	}
	if cfg != nil {
		envKey := strings.TrimSpace(cfg.APIKey)
		def = Settings{
			Enabled:                 cfg.Enabled,
			Provider:                cfg.Provider,
			BaseURL:                 cfg.BaseURL,
			APIKey:                  envKey,
			APIKeyManagedByEnv:      envKey != "",
			Model:                   cfg.Model,
			SystemPrompt:            cfg.SystemPrompt,
			MaxSteps:                cfg.MaxSteps,
			MaxTokens:               cfg.MaxTokens,
			ReadOnly:                cfg.ReadOnly,
			AllowPrivateEndpoints:   cfg.AllowPrivateEndpoints,
			MaxConversationsPerUser: cfg.MaxConversationsPerUser,
			ApprovalTTL:             time.Duration(cfg.ApprovalTTLSeconds) * time.Second,
			StreamIdleTimeout:       time.Duration(cfg.StreamIdleTimeoutSeconds) * time.Second,
			ToolTimeout:             time.Duration(cfg.ToolTimeoutSeconds) * time.Second,
			LongToolTimeout:         time.Duration(cfg.LongToolTimeoutSeconds) * time.Second,
			TurnTimeout:             time.Duration(cfg.TurnTimeoutSeconds) * time.Second,
			MaxConcurrentPerUser:    cfg.MaxConcurrentPerUser,
			MaxConcurrentGlobal:     cfg.MaxConcurrentGlobal,
			RateLimitTurns:          cfg.RateLimitTurns,
			RateLimitWindow:         time.Duration(cfg.RateLimitWindowSeconds) * time.Second,
		}
	}
	if norm, err := normalizeAndValidate(def, false); err == nil {
		def = norm
	}
	return &SettingsStore{
		store:    store,
		defaults: def,
	}
}

// Get loads effective settings from the in-memory cache (populating from system_settings on first access).
func (s *SettingsStore) Get(ctx context.Context) Settings {
	s.mu.RLock()
	if s.cached != nil {
		cur := *s.cached
		s.mu.RUnlock()
		return cur
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil {
		return *s.cached
	}
	cur := s.loadUnlocked(ctx)
	s.cached = &cur
	return cur
}

// Invalidate clears the cached settings so the next Get reloads from storage.
func (s *SettingsStore) Invalidate() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// ApplyDraft applies a patch in memory without persisting it (for TestConnection / ListModels).
// To prevent credential exfiltration, changing base_url or provider host without supplying a new
// draft API key clears the stored key instead of sending it to the new host.
func (s *SettingsStore) ApplyDraft(ctx context.Context, patch ConfigPatch) (Settings, error) {
	cur := s.Get(ctx)
	draft, err := applyPatch(cur, patch, true)
	if err != nil {
		return Settings{}, err
	}
	return draft, nil
}

// Update validates and persists a settings patch to system_settings and updates the cache.
func (s *SettingsStore) Update(ctx context.Context, patch ConfigPatch) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur := s.loadUnlocked(ctx)
	if cur.APIKeyManagedByEnv && (patch.ClearAPIKey || (patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "")) {
		return Settings{}, errors.New("API key is managed via server config/environment (DISCOPANEL_AI_API_KEY) and cannot be modified from the WebUI")
	}

	next, err := applyPatch(cur, patch, false)
	if err != nil {
		return Settings{}, err
	}

	if s.store == nil {
		s.defaults = next
		s.cached = &next
		return next, nil
	}

	entries := []struct {
		save  bool
		key   string
		value string
	}{
		{patch.Enabled != nil, settingAIEnabled, strconv.FormatBool(next.Enabled)},
		{patch.Provider != nil, settingAIProvider, next.Provider},
		{patch.BaseURL != nil || patch.Provider != nil, settingAIBaseURL, next.BaseURL},
		{!cur.APIKeyManagedByEnv && (patch.ClearAPIKey || (patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "")), settingAIAPIKey, next.APIKey},
		{patch.Model != nil, settingAIModel, next.Model},
		{patch.SystemPrompt != nil, settingAISystemPrompt, next.SystemPrompt},
		{patch.MaxSteps != nil, settingAIMaxSteps, strconv.Itoa(next.MaxSteps)},
		{patch.MaxTokens != nil, settingAIMaxTokens, strconv.Itoa(next.MaxTokens)},
		{patch.ReadOnly != nil, settingAIReadOnly, strconv.FormatBool(next.ReadOnly)},
	}

	for _, e := range entries {
		if !e.save {
			continue
		}
		if err := s.store.UpdateSystemSetting(ctx, &v1.SystemSetting{Key: e.key, Value: e.value}); err != nil {
			return Settings{}, fmt.Errorf("failed to persist %s: %w", e.key, err)
		}
	}

	s.cached = &next
	return next, nil
}

func (s *SettingsStore) loadUnlocked(ctx context.Context) Settings {
	cur := s.defaults
	if s.store == nil {
		return cur
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIEnabled); err == nil {
		if b, err := strconv.ParseBool(v.Value); err == nil {
			cur.Enabled = b
		}
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIProvider); err == nil && strings.TrimSpace(v.Value) != "" {
		cur.Provider = v.Value
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIBaseURL); err == nil && strings.TrimSpace(v.Value) != "" {
		cur.BaseURL = v.Value
	}
	// When API key is supplied via env/config, never load or overwrite from SQLite.
	if !cur.APIKeyManagedByEnv {
		if v, err := s.store.GetSystemSetting(ctx, settingAIAPIKey); err == nil {
			cur.APIKey = v.Value
		}
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIModel); err == nil {
		cur.Model = v.Value
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAISystemPrompt); err == nil {
		cur.SystemPrompt = v.Value
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIMaxSteps); err == nil {
		if n, err := strconv.Atoi(v.Value); err == nil {
			cur.MaxSteps = n
		}
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIMaxTokens); err == nil {
		if n, err := strconv.Atoi(v.Value); err == nil {
			cur.MaxTokens = n
		}
	}
	if v, err := s.store.GetSystemSetting(ctx, settingAIReadOnly); err == nil {
		if b, err := strconv.ParseBool(v.Value); err == nil {
			cur.ReadOnly = b
		}
	}
	if norm, err := normalizeAndValidate(cur, false); err == nil {
		cur = norm
	}
	return cur
}

func applyPatch(cur Settings, patch ConfigPatch, isDraft bool) (Settings, error) {
	origBaseURL := strings.TrimRight(strings.TrimSpace(cur.BaseURL), "/")
	origProvider := cur.Provider

	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	if patch.Provider != nil {
		cur.Provider = *patch.Provider
	}
	if patch.BaseURL != nil {
		cur.BaseURL = *patch.BaseURL
	} else if patch.Provider != nil && strings.ToLower(strings.TrimSpace(*patch.Provider)) != origProvider {
		// Switching providers without an explicit URL resets to the new provider's default URL.
		cur.BaseURL = DefaultBaseURLForProvider(*patch.Provider)
	}

	suppliedNewKey := patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != ""
	if patch.ClearAPIKey {
		cur.APIKey = ""
	} else if suppliedNewKey {
		cur.APIKey = *patch.APIKey
	} else if isDraft {
		// Prevent credential exfiltration: never send the saved API key to a different draft endpoint.
		draftBase := strings.TrimRight(strings.TrimSpace(cur.BaseURL), "/")
		if draftBase == "" {
			draftBase = DefaultBaseURLForProvider(cur.Provider)
		}
		if !sameEndpointOriginAndPath(origBaseURL, draftBase) {
			cur.APIKey = ""
		}
	}

	if patch.Model != nil {
		cur.Model = *patch.Model
	}
	if patch.SystemPrompt != nil {
		cur.SystemPrompt = *patch.SystemPrompt
	}
	if patch.MaxSteps != nil {
		cur.MaxSteps = *patch.MaxSteps
	}
	if patch.MaxTokens != nil {
		cur.MaxTokens = *patch.MaxTokens
	}
	if patch.ReadOnly != nil {
		cur.ReadOnly = *patch.ReadOnly
	}
	return normalizeAndValidate(cur, true)
}

func sameEndpointOriginAndPath(a, b string) bool {
	ua, errA := url.Parse(strings.TrimRight(strings.TrimSpace(a), "/"))
	ub, errB := url.Parse(strings.TrimRight(strings.TrimSpace(b), "/"))
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Host, ub.Host) &&
		ua.Path == ub.Path
}
