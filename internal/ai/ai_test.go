package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestSettingsStorePersistenceAndMasking(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "ai-settings.db")
	cfg.Database.AutoMigrate = true

	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ss := NewSettingsStore(store, &config.AIConfig{
		Enabled:  false,
		Provider: ProviderOpenAI,
		BaseURL:  DefaultOpenAIBaseURL,
		Model:    DefaultModel,
		MaxSteps: DefaultMaxSteps,
	})

	ctx := context.Background()
	got := ss.Get(ctx)
	if got.Enabled || got.Provider != ProviderOpenAI || got.Model != DefaultModel || got.MaxSteps != DefaultMaxSteps {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	enabled := true
	provider := ProviderAnthropic
	baseURL := "https://api.anthropic.com/"
	apiKey := "sk-ant-api03-secret1234567890"
	model := "claude-sonnet-4-20250514"
	prompt := "Always reply concisely."
	maxSteps := 8
	readOnly := true

	updated, err := ss.Update(ctx, ConfigPatch{
		Enabled:      &enabled,
		Provider:     &provider,
		BaseURL:      &baseURL,
		APIKey:       &apiKey,
		Model:        &model,
		SystemPrompt: &prompt,
		MaxSteps:     &maxSteps,
		ReadOnly:     &readOnly,
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !updated.Enabled || updated.Provider != ProviderAnthropic || updated.BaseURL != "https://api.anthropic.com" || updated.MaxSteps != 8 || !updated.ReadOnly {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	if hint := MaskAPIKey(updated.APIKey); hint != "sk-a...7890" {
		t.Fatalf("MaskAPIKey = %q, want %q", hint, "sk-a...7890")
	}

	// Reload from a fresh SettingsStore to confirm DB persistence
	reloaded := NewSettingsStore(store, &config.AIConfig{}).Get(ctx)
	if !reloaded.Enabled || reloaded.Provider != ProviderAnthropic || reloaded.APIKey != apiKey || reloaded.Model != model || reloaded.SystemPrompt != prompt || reloaded.MaxSteps != 8 || !reloaded.ReadOnly {
		t.Fatalf("reloaded settings mismatch: %+v", reloaded)
	}

	// Clear API key
	cleared, err := ss.Update(ctx, ConfigPatch{ClearAPIKey: true})
	if err != nil {
		t.Fatalf("ClearAPIKey update failed: %v", err)
	}
	if cleared.APIKey != "" {
		t.Fatalf("expected empty API key after clear, got %q", cleared.APIKey)
	}

	// Reject invalid URL, provider, and max_steps
	badURL := "ftp://invalid.local"
	if _, err := ss.Update(ctx, ConfigPatch{BaseURL: &badURL}); err == nil {
		t.Fatal("expected error for invalid base_url scheme")
	}
	badProvider := "unknown"
	if _, err := ss.Update(ctx, ConfigPatch{Provider: &badProvider}); err == nil {
		t.Fatal("expected error for invalid provider")
	}
	badSteps := 99
	if _, err := ss.Update(ctx, ConfigPatch{MaxSteps: &badSteps}); err == nil {
		t.Fatal("expected error for out-of-range max_steps")
	}
}

func TestOpenAIProviderStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
		case "/v1/chat/completions":
			if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
				t.Errorf("Authorization = %q, want Bearer test-key", got)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"choices":[{"delta":{"reasoning_content":"Let me check."}}]}`,
				`{"choices":[{"delta":{"content":"Checking "}}]}`,
				`{"choices":[{"delta":{"content":"servers."}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"list_","arguments":"{\"full"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"servers","arguments":"_stats\":true}"}}]}}]}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	provider, err := NewProvider(Settings{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "gpt-4o-mini",
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	models, err := provider.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 2 || models[0].ID != "gpt-4o" || models[1].ID != "gpt-4o-mini" {
		t.Fatalf("unexpected models: %+v", models)
	}

	var streamedText, streamedThinking strings.Builder
	turn, err := provider.StreamChat(context.Background(), ChatRequest{
		System:   "You are DiscoAI",
		Model:    "gpt-4o-mini",
		Messages: []Message{{Role: "user", Content: "list servers"}},
	}, func(d StreamDelta) error {
		streamedText.WriteString(d.Text)
		streamedThinking.WriteString(d.Thinking)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if turn.Thinking != "Let me check." || streamedThinking.String() != "Let me check." {
		t.Fatalf("unexpected thinking: %q", turn.Thinking)
	}
	if turn.Text != "Checking servers." || streamedText.String() != "Checking servers." {
		t.Fatalf("unexpected text: %q", turn.Text)
	}
	if len(turn.ToolCalls) != 1 || turn.ToolCalls[0].ID != "call_1" || turn.ToolCalls[0].Name != "list_servers" || string(turn.ToolCalls[0].Arguments) != `{"full_stats":true}` {
		t.Fatalf("unexpected tool calls: %+v", turn.ToolCalls)
	}
}

func TestAnthropicProviderStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "ant-key" {
			t.Errorf("x-api-key = %q, want ant-key", r.Header.Get("x-api-key"))
		}
		if r.Header.Get("anthropic-version") == "" {
			t.Errorf("missing anthropic-version header")
		}
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-20250514","display_name":"Claude Sonnet 4"}]}`))
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Inspecting logs."}}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Fetching now."}}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_server_logs"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"id\":\"srv-1\","}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"tail\":50}"}}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	provider, err := NewProvider(Settings{
		Provider: ProviderAnthropic,
		BaseURL:  srv.URL,
		APIKey:   "ant-key",
		Model:    "claude-sonnet-4-20250514",
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	models, err := provider.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 1 || models[0].ID != "claude-sonnet-4-20250514" || models[0].DisplayName != "Claude Sonnet 4" {
		t.Fatalf("unexpected models: %+v", models)
	}

	turn, err := provider.StreamChat(context.Background(), ChatRequest{
		System:   "You are DiscoAI",
		Model:    "claude-sonnet-4-20250514",
		Messages: []Message{{Role: "user", Content: "check logs"}},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if turn.Thinking != "Inspecting logs." || turn.Text != "Fetching now." {
		t.Fatalf("unexpected turn: %+v", turn)
	}
	if len(turn.ToolCalls) != 1 || turn.ToolCalls[0].ID != "toolu_1" || turn.ToolCalls[0].Name != "get_server_logs" || string(turn.ToolCalls[0].Arguments) != `{"id":"srv-1","tail":50}` {
		t.Fatalf("unexpected tool calls: %+v", turn.ToolCalls)
	}
}

func TestBuildSystemPromptIncludesPageContext(t *testing.T) {
	prompt := BuildSystemPrompt(
		&v1.User{Username: "alex", Roles: []string{"user"}},
		&PageContext{
			Pathname:  "/servers/srv-1",
			Section:   "Servers",
			ActiveTab: "console",
			Server: &ServerContext{
				ID:         "srv-1",
				Name:       "Survival",
				Status:     "running",
				MCVersion:  "1.21.4",
				ModLoader:  "Paper",
				Players:    "3/20",
				ActivePath: "server.properties",
			},
		},
		Settings{ReadOnly: true, SystemPrompt: "Reply in German."},
	)

	for _, want := range []string{
		"alex",
		"Read-only",
		"/servers/srv-1",
		"Active tab: console",
		"Survival",
		"srv-1",
		"server.properties",
		"Reply in German.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt missing %q:\n%s", want, prompt)
		}
	}
}
