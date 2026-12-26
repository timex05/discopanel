package ai

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"

	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultModel            = "gpt-4o-mini"
	DefaultMaxSteps         = 12
	MinMaxSteps             = 1
	MaxMaxSteps             = 25
)

const (
	settingAIEnabled      = "ai.enabled"
	settingAIProvider     = "ai.provider"
	settingAIBaseURL      = "ai.base_url"
	settingAIAPIKey       = "ai.api_key"
	settingAIModel        = "ai.model"
	settingAISystemPrompt = "ai.system_prompt"
	settingAIMaxSteps     = "ai.max_steps"
	settingAIReadOnly     = "ai.read_only"
)

// Settings holds the effective global DiscoAI configuration.
type Settings struct {
	Enabled      bool
	Provider     string
	BaseURL      string
	APIKey       string
	Model        string
	SystemPrompt string
	MaxSteps     int
	ReadOnly     bool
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
	ReadOnly     *bool
}

// IsConfigured reports whether DiscoAI has enough settings to send LLM requests.
func (s Settings) IsConfigured() bool {
	if strings.TrimSpace(s.BaseURL) == "" || strings.TrimSpace(s.Model) == "" {
		return false
	}
	if s.Provider == ProviderAnthropic && strings.TrimSpace(s.APIKey) == "" {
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

// NormalizeAndValidate normalizes fields and validates provider, base URL, and step limits.
func NormalizeAndValidate(s Settings) (Settings, error) {
	s.Provider = strings.ToLower(strings.TrimSpace(s.Provider))
	if s.Provider == "" {
		s.Provider = ProviderOpenAI
	}
	if s.Provider != ProviderOpenAI && s.Provider != ProviderAnthropic {
		return s, fmt.Errorf("provider must be %q or %q", ProviderOpenAI, ProviderAnthropic)
	}

	s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if s.BaseURL == "" {
		if s.Provider == ProviderAnthropic {
			s.BaseURL = DefaultAnthropicBaseURL
		} else {
			s.BaseURL = DefaultOpenAIBaseURL
		}
	}
	u, err := url.Parse(s.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return s, fmt.Errorf("base_url %q must be a valid http or https URL", s.BaseURL)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return s, fmt.Errorf("base_url %q must not contain a query string or fragment", s.BaseURL)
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

	return s, nil
}

// SettingsStore manages global DiscoAI settings backed by config defaults and system_settings.
type SettingsStore struct {
	mu       sync.RWMutex
	store    *storage.Store
	defaults Settings
}

// NewSettingsStore builds a SettingsStore seeded with static config defaults.
func NewSettingsStore(store *storage.Store, cfg *config.AIConfig) *SettingsStore {
	def := Settings{
		Provider: ProviderOpenAI,
		BaseURL:  DefaultOpenAIBaseURL,
		Model:    DefaultModel,
		MaxSteps: DefaultMaxSteps,
	}
	if cfg != nil {
		def = Settings{
			Enabled:      cfg.Enabled,
			Provider:     cfg.Provider,
			BaseURL:      cfg.BaseURL,
			APIKey:       cfg.APIKey,
			Model:        cfg.Model,
			SystemPrompt: cfg.SystemPrompt,
			MaxSteps:     cfg.MaxSteps,
			ReadOnly:     cfg.ReadOnly,
		}
	}
	if norm, err := NormalizeAndValidate(def); err == nil {
		def = norm
	}
	return &SettingsStore{
		store:    store,
		defaults: def,
	}
}

// Get loads effective settings by merging static config defaults with persisted system_settings.
func (s *SettingsStore) Get(ctx context.Context) Settings {
	s.mu.RLock()
	cur := s.defaults
	store := s.store
	s.mu.RUnlock()

	if store == nil {
		return cur
	}

	if v, err := store.GetSystemSetting(ctx, settingAIEnabled); err == nil {
		if b, err := strconv.ParseBool(v.Value); err == nil {
			cur.Enabled = b
		}
	}
	if v, err := store.GetSystemSetting(ctx, settingAIProvider); err == nil && strings.TrimSpace(v.Value) != "" {
		cur.Provider = v.Value
	}
	if v, err := store.GetSystemSetting(ctx, settingAIBaseURL); err == nil && strings.TrimSpace(v.Value) != "" {
		cur.BaseURL = v.Value
	}
	if v, err := store.GetSystemSetting(ctx, settingAIAPIKey); err == nil {
		cur.APIKey = v.Value
	}
	if v, err := store.GetSystemSetting(ctx, settingAIModel); err == nil {
		cur.Model = v.Value
	}
	if v, err := store.GetSystemSetting(ctx, settingAISystemPrompt); err == nil {
		cur.SystemPrompt = v.Value
	}
	if v, err := store.GetSystemSetting(ctx, settingAIMaxSteps); err == nil {
		if n, err := strconv.Atoi(v.Value); err == nil {
			cur.MaxSteps = n
		}
	}
	if v, err := store.GetSystemSetting(ctx, settingAIReadOnly); err == nil {
		if b, err := strconv.ParseBool(v.Value); err == nil {
			cur.ReadOnly = b
		}
	}

	if norm, err := NormalizeAndValidate(cur); err == nil {
		cur = norm
	}
	return cur
}

// ApplyDraft applies a patch in memory without persisting it (for TestConnection / ListModels).
func (s *SettingsStore) ApplyDraft(ctx context.Context, patch ConfigPatch) (Settings, error) {
	cur := s.Get(ctx)
	return applyPatch(cur, patch)
}

// Update validates and persists a settings patch to system_settings.
func (s *SettingsStore) Update(ctx context.Context, patch ConfigPatch) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur := s.getUnlocked(ctx)
	next, err := applyPatch(cur, patch)
	if err != nil {
		return Settings{}, err
	}

	if s.store == nil {
		s.defaults = next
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
		{patch.ClearAPIKey || (patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != ""), settingAIAPIKey, next.APIKey},
		{patch.Model != nil, settingAIModel, next.Model},
		{patch.SystemPrompt != nil, settingAISystemPrompt, next.SystemPrompt},
		{patch.MaxSteps != nil, settingAIMaxSteps, strconv.Itoa(next.MaxSteps)},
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

	return next, nil
}

func (s *SettingsStore) getUnlocked(ctx context.Context) Settings {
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
	if v, err := s.store.GetSystemSetting(ctx, settingAIAPIKey); err == nil {
		cur.APIKey = v.Value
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
	if v, err := s.store.GetSystemSetting(ctx, settingAIReadOnly); err == nil {
		if b, err := strconv.ParseBool(v.Value); err == nil {
			cur.ReadOnly = b
		}
	}
	if norm, err := NormalizeAndValidate(cur); err == nil {
		cur = norm
	}
	return cur
}

func applyPatch(cur Settings, patch ConfigPatch) (Settings, error) {
	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	if patch.Provider != nil {
		cur.Provider = *patch.Provider
	}
	if patch.BaseURL != nil {
		cur.BaseURL = *patch.BaseURL
	}
	if patch.ClearAPIKey {
		cur.APIKey = ""
	} else if patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "" {
		cur.APIKey = *patch.APIKey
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
	if patch.ReadOnly != nil {
		cur.ReadOnly = *patch.ReadOnly
	}
	return NormalizeAndValidate(cur)
}
