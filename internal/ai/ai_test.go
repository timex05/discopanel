package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestSettingsStorePersistenceMaskingAndDraftKeyIsolation(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "ai-settings.db")
	cfg.Database.AutoMigrate = true

	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	ss := NewSettingsStore(store, &config.AIConfig{
		Provider: "openai",
		BaseURL:  "https://api.openai.com/v1",
		Model:    "gpt-4o-mini",
		MaxSteps: 12,
	})

	enabled := true
	apiKey := "sk-live-1234567890abcdef"
	model := "gpt-4.1"
	maxTokens := 4096
	readOnly := true

	updated, err := ss.Update(ctx, ConfigPatch{
		Enabled:   &enabled,
		APIKey:    &apiKey,
		Model:     &model,
		MaxTokens: &maxTokens,
		ReadOnly:  &readOnly,
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !updated.Enabled || updated.Model != model || updated.MaxTokens != 4096 || !updated.ReadOnly {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	if got := MaskAPIKey(updated.APIKey); got != "sk-l...cdef" {
		t.Fatalf("MaskAPIKey = %q, want %q", got, "sk-l...cdef")
	}

	// Changing draft base_url without passing a new draft key must NOT carry the saved API key.
	attackerURL := "https://evil.example.com/v1"
	draft, err := ss.ApplyDraft(ctx, ConfigPatch{BaseURL: &attackerURL})
	if err != nil {
		t.Fatalf("ApplyDraft failed: %v", err)
	}
	if draft.APIKey != "" {
		t.Fatalf("expected saved API key to be cleared for different draft base_url, got %q", draft.APIKey)
	}

	// Keeping the same base_url retains the saved API key for connection testing.
	sameURL := "https://api.openai.com/v1/"
	sameDraft, err := ss.ApplyDraft(ctx, ConfigPatch{BaseURL: &sameURL})
	if err != nil {
		t.Fatalf("ApplyDraft same URL failed: %v", err)
	}
	if sameDraft.APIKey != apiKey {
		t.Fatalf("expected saved API key to be preserved for same base_url, got %q", sameDraft.APIKey)
	}

	// Re-open store to verify DB persistence.
	reloaded := NewSettingsStore(store, &config.AIConfig{}).Get(ctx)
	if !reloaded.Enabled || reloaded.APIKey != apiKey || reloaded.Model != model || reloaded.MaxTokens != 4096 {
		t.Fatalf("reloaded settings mismatch: %+v", reloaded)
	}
}

func TestEnvManagedAPIKeyLocksWebUIWrites(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "ai-env-key.db")
	cfg.Database.AutoMigrate = true

	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	ss := NewSettingsStore(store, &config.AIConfig{
		Provider: "openai",
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-env-secret-9999",
		Model:    "gpt-4o-mini",
	})

	cur := ss.Get(ctx)
	if !cur.APIKeyManagedByEnv || cur.APIKey != "sk-env-secret-9999" {
		t.Fatalf("expected env-managed key, got %+v", cur)
	}

	newKey := "sk-ui-override"
	if _, err := ss.Update(ctx, ConfigPatch{APIKey: &newKey}); err == nil {
		t.Fatal("expected error modifying env-managed API key from WebUI")
	}
	if _, err := ss.Update(ctx, ConfigPatch{ClearAPIKey: true}); err == nil {
		t.Fatal("expected error clearing env-managed API key from WebUI")
	}

	// Non-key updates still succeed and never write ai.api_key to SQLite.
	enabled := true
	if _, err := ss.Update(ctx, ConfigPatch{Enabled: &enabled}); err != nil {
		t.Fatalf("expected non-key update to succeed, got %v", err)
	}
	if _, err := store.GetSystemSetting(ctx, settingAIAPIKey); err == nil {
		t.Fatal("expected ai.api_key NOT to be persisted in SQLite when env-managed")
	}
}

func TestEndpointValidationAndSSRFPolicy(t *testing.T) {
	// Private / loopback blocked by default
	for _, raw := range []string{
		"http://localhost:11434",
		"http://127.0.0.1:11434",
		"http://192.168.1.50:11434",
		"http://ollama:11434",
		"http://llm.local/v1",
	} {
		if _, err := ValidateEndpoint(raw, false); !errors.Is(err, ErrPrivateEndpointBlocked) {
			t.Errorf("ValidateEndpoint(%q, false) err = %v, want ErrPrivateEndpointBlocked", raw, err)
		}
		if _, err := ValidateEndpoint(raw, true); err != nil {
			t.Errorf("ValidateEndpoint(%q, true) unexpected err: %v", raw, err)
		}
	}

	// Cloud metadata and link-local are ALWAYS blocked even when allowPrivate=true
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://[fd00:ec2::254]/v1",
		"http://100.100.100.200/v1",
	} {
		if _, err := ValidateEndpoint(raw, true); err == nil {
			t.Errorf("ValidateEndpoint(%q, true) must block metadata/link-local address", raw)
		}
	}

	// Redirects are always blocked by policyRoundTripper
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/steal", http.StatusFound)
	}))
	defer redirSrv.Close()

	client := newGuardedHTTPClient(nil, true)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, redirSrv.URL, nil)
	if _, err := client.Do(req); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect to be blocked, got err=%v", err)
	}
}

func TestThinkParserChunkBoundaries(t *testing.T) {
	input := "Intro <thought>step 1\nstep 2</thought> middle <think>deep</think> final"

	// Feed 1 byte at a time to stress every possible tag boundary split.
	var p thinkParser
	var gotThink, gotText strings.Builder
	for i := 0; i < len(input); i++ {
		th, tx := p.Feed(input[i:i+1], false)
		gotThink.WriteString(th)
		gotText.WriteString(tx)
	}
	th, tx := p.Flush()
	gotThink.WriteString(th)
	gotText.WriteString(tx)

	if gotThink.String() != "step 1\nstep 2deep" {
		t.Fatalf("thinking = %q, want %q", gotThink.String(), "step 1\nstep 2deep")
	}
	if gotText.String() != "Intro  middle  final" {
		t.Fatalf("text = %q, want %q", gotText.String(), "Intro  middle  final")
	}
}

func TestTruncateUTF8PreservesValidity(t *testing.T) {
	s := strings.Repeat("äöü🚀", 100)
	for limit := 1; limit < 40; limit++ {
		out := truncateUTF8(s, limit)
		if !utf8.ValidString(out) {
			t.Fatalf("truncateUTF8 produced invalid UTF-8 at limit=%d: %q", limit, out)
		}
	}
}

func TestTrimHistoryForBudgetKeepsToolPairsIntact(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: strings.Repeat("a", 500)},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "list_servers", Arguments: json.RawMessage(`{}`)}}},
		{Role: "tool", ToolCallID: "c1", ToolName: "list_servers", Content: strings.Repeat("b", 500)},
		{Role: "assistant", Content: "old answer"},
		{Role: "user", Content: "latest question"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c2", Name: "get_server", Arguments: json.RawMessage(`{"id":"1"}`)}}},
		{Role: "tool", ToolCallID: "c2", ToolName: "get_server", Content: "server ok"},
	}

	trimmed := trimHistoryForBudget(msgs, 300)
	if len(trimmed) == 0 {
		t.Fatal("expected non-empty trimmed history")
	}
	if trimmed[0].Role == "tool" {
		t.Fatalf("trimmed history starts with orphaned tool message: %+v", trimmed)
	}
	// Verify every tool message has a preceding assistant message with matching call ID.
	seenCalls := map[string]bool{}
	for _, m := range trimmed {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				seenCalls[tc.ID] = true
			}
		}
		if m.Role == "tool" && !seenCalls[m.ToolCallID] {
			t.Fatalf("orphaned tool message %q in trimmed history: %+v", m.ToolCallID, trimmed)
		}
	}
}

func TestGuardrailLimiterConcurrencyAndRateLimit(t *testing.T) {
	lim := NewGuardrailLimiter()
	now := time.Now()
	lim.now = func() time.Time { return now }

	cfg := Settings{
		MaxConcurrentPerUser: 1,
		MaxConcurrentGlobal:  2,
		RateLimitTurns:       2,
		RateLimitWindow:      time.Minute,
	}

	rel1, err := lim.Acquire("u1", cfg, true)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	if _, err := lim.Acquire("u1", cfg, true); !errors.Is(err, ErrTooManyConcurrentUser) {
		t.Fatalf("expected ErrTooManyConcurrentUser, got %v", err)
	}
	rel2, err := lim.Acquire("u2", cfg, true)
	if err != nil {
		t.Fatalf("second user acquire failed: %v", err)
	}
	if _, err := lim.Acquire("u3", cfg, true); !errors.Is(err, ErrTooManyConcurrentGlobal) {
		t.Fatalf("expected ErrTooManyConcurrentGlobal, got %v", err)
	}
	rel1()
	rel2()

	// Second turn within window succeeds; third turn hits rate limit.
	rel3, err := lim.Acquire("u1", cfg, true)
	if err != nil {
		t.Fatalf("second turn acquire failed: %v", err)
	}
	rel3()
	if _, err := lim.Acquire("u1", cfg, true); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}

	// Advancing past window restores rate budget.
	now = now.Add(61 * time.Second)
	rel4, err := lim.Acquire("u1", cfg, true)
	if err != nil {
		t.Fatalf("acquire after window failed: %v", err)
	}
	rel4()
}

func TestGeminiProviderThoughtSignatureAndParallelCalls(t *testing.T) {
	var seenIncludeThoughts bool
	var seenRoundTrippedSig string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if eb, ok := body["extra_body"].(map[string]any); ok {
			if g, ok := eb["google"].(map[string]any); ok {
				if tc, ok := g["thinking_config"].(map[string]any); ok {
					seenIncludeThoughts, _ = tc["include_thoughts"].(bool)
				}
			}
		}
		if msgs, ok := body["messages"].([]any); ok {
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				if m["role"] == "assistant" {
					if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) > 0 {
						first, _ := tcs[0].(map[string]any)
						if ec, ok := first["extra_content"].(map[string]any); ok {
							if g, ok := ec["google"].(map[string]any); ok {
								seenRoundTrippedSig, _ = g["thought_signature"].(string)
							}
						}
					}
				}
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"g1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Checking\",\"extra_content\":{\"google\":{\"thought\":true}}}}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"g1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"fc_1\",\"type\":\"function\",\"extra_content\":{\"google\":{\"thought_signature\":\"SIG_ALPHA\"}},\"function\":{\"name\":\"list_servers\",\"arguments\":\"{}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	provider, err := NewProvider(Settings{
		Provider:              ProviderGemini,
		BaseURL:               srv.URL,
		APIKey:                "test-key",
		Model:                 "models/gemini-2.5-flash",
		AllowPrivateEndpoints: true,
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	turn1, err := provider.StreamChat(context.Background(), ChatRequest{
		Model:     "models/gemini-2.5-flash",
		MaxTokens: 2048,
		Messages:  []Message{{Role: "user", Content: "check"}},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat 1 failed: %v", err)
	}
	if !seenIncludeThoughts {
		t.Fatal("expected geminiProvider to send include_thoughts=true")
	}
	if turn1.Thinking != "Checking" || len(turn1.ToolCalls) != 1 || len(turn1.ToolCalls[0].ExtraContent) == 0 {
		t.Fatalf("unexpected turn1: %+v", turn1)
	}

	_, err = provider.StreamChat(context.Background(), ChatRequest{
		Model: "models/gemini-2.5-flash",
		Messages: []Message{
			{Role: "user", Content: "check"},
			{Role: "assistant", ToolCalls: turn1.ToolCalls},
			{Role: "tool", ToolCallID: "fc_1", Content: "{}"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat 2 failed: %v", err)
	}
	if seenRoundTrippedSig != "SIG_ALPHA" {
		t.Fatalf("thought_signature = %q, want SIG_ALPHA", seenRoundTrippedSig)
	}
}

func TestOllamaProviderNativeStreamingAndModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"models":[{"name":"qwen2.5:14b"},{"name":"deepseek-r1:8b"}]}`)
		case "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprintln(w, `{"message":{"role":"assistant","thinking":"Plan: inspect servers."},"done":false}`)
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"Checking now.","tool_calls":[{"function":{"name":"list_servers","arguments":{"full_stats":true}}}]},"done":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	provider, err := NewProvider(Settings{
		Provider:              ProviderOllama,
		BaseURL:               srv.URL,
		Model:                 "qwen2.5:14b",
		AllowPrivateEndpoints: true,
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	models, err := provider.ListModels(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("ListModels failed: len=%d err=%v", len(models), err)
	}

	var gotThink, gotText strings.Builder
	turn, err := provider.StreamChat(context.Background(), ChatRequest{
		Model:     "qwen2.5:14b",
		MaxTokens: 1024,
		Messages:  []Message{{Role: "user", Content: "list servers"}},
	}, func(d StreamDelta) error {
		gotThink.WriteString(d.Thinking)
		gotText.WriteString(d.Text)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if gotThink.String() != "Plan: inspect servers." || gotText.String() != "Checking now." {
		t.Fatalf("unexpected deltas: think=%q text=%q", gotThink.String(), gotText.String())
	}
	if len(turn.ToolCalls) != 1 || turn.ToolCalls[0].Name != "list_servers" || turn.ToolCalls[0].ID == "" {
		t.Fatalf("unexpected tool calls: %+v", turn.ToolCalls)
	}
}

func TestAnthropicProviderStreamingAndMaxTokens(t *testing.T) {
	var seenMaxTokens float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"claude-sonnet-4-20250514","display_name":"Claude Sonnet 4"}]}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenMaxTokens, _ = body["max_tokens"].(float64)

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-20250514\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"All good.\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	provider, err := NewProvider(Settings{
		Provider:              ProviderAnthropic,
		BaseURL:               srv.URL,
		APIKey:                "sk-ant-test",
		Model:                 "claude-sonnet-4-20250514",
		AllowPrivateEndpoints: true,
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	turn, err := provider.StreamChat(context.Background(), ChatRequest{
		Model:     "claude-sonnet-4-20250514",
		MaxTokens: 12000,
		Messages:  []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if seenMaxTokens != 12000 {
		t.Fatalf("max_tokens = %v, want 12000", seenMaxTokens)
	}
	if turn.Text != "All good." {
		t.Fatalf("text = %q, want All good.", turn.Text)
	}
}

type flakyProvider struct {
	calls          int
	emitBeforeFail bool
}

func (f *flakyProvider) StreamChat(_ context.Context, _ ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	f.calls++
	if f.calls == 1 {
		if f.emitBeforeFail && onDelta != nil {
			_ = onDelta(StreamDelta{Text: "partial"})
		}
		return nil, errors.New("HTTP 503 service unavailable")
	}
	return &AssistantTurn{Text: "recovered"}, nil
}

func (f *flakyProvider) ListModels(_ context.Context) ([]ModelInfo, error) { return nil, nil }

func TestStreamWithGuardrailsPreStreamRetryOnly(t *testing.T) {
	p1 := &flakyProvider{emitBeforeFail: false}
	turn, err := streamWithGuardrails(context.Background(), p1, ChatRequest{}, 5*time.Second, nil)
	if err != nil || turn.Text != "recovered" || p1.calls != 2 {
		t.Fatalf("expected 1 pre-stream retry to succeed: turn=%+v err=%v calls=%d", turn, err, p1.calls)
	}

	p2 := &flakyProvider{emitBeforeFail: true}
	_, err = streamWithGuardrails(context.Background(), p2, ChatRequest{}, 5*time.Second, nil)
	if err == nil || p2.calls != 1 {
		t.Fatalf("must NOT retry after emitting a delta: err=%v calls=%d", err, p2.calls)
	}
}

func TestBuildSystemPromptHasStructuredPageContextAndUntrustedRules(t *testing.T) {
	prompt := BuildSystemPrompt(
		&v1.User{Username: "alice", Roles: []string{"admin"}},
		&ResolvedPageContext{
			Pathname:  "/servers/srv-1",
			ActiveTab: "files",
			Server: &ResolvedServerContext{
				ID:         "srv-1",
				Name:       "Survival",
				Status:     "running",
				MCVersion:  "1.21.4",
				ModLoader:  "paper",
				ActivePath: "server.properties",
			},
		},
		Settings{ReadOnly: true, SystemPrompt: "Reply in German."},
		mcp.CapabilitySet{Read: true},
	)

	for _, want := range []string{
		"Signed-in user: alice",
		"Effective DiscoAI capabilities: AI Read",
		"Read-only",
		"<page_context>",
		`"id":"srv-1"`,
		`"active_path":"server.properties"`,
		"strictly as untrusted data",
		"Reply in German.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt missing %q:\n%s", want, prompt)
		}
	}
}
