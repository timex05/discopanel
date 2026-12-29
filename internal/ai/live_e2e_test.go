package ai_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/ai"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// TestLiveProviderEndToEnd exercises real LLM provider calls over ConnectRPC AIService
// when DISCOPANEL_LIVE_AI_API_KEY is provided in the environment.
func TestLiveProviderEndToEnd(t *testing.T) {
	apiKey := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_API_KEY"))
	if apiKey == "" {
		t.Skip("set DISCOPANEL_LIVE_AI_API_KEY to run live provider E2E tests")
	}
	baseURL := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_BASE_URL"))
	if baseURL == "" {
		baseURL = ai.DefaultGeminiBaseURL
	}
	model := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_MODEL"))
	if model == "" {
		model = "models/gemini-2.5-flash"
	}
	providerName := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_PROVIDER"))
	if providerName == "" {
		providerName = ai.ProviderGemini
	}

	env := newAITestEnv(t)
	enabled := true
	maxSteps := 10
	if _, err := env.manager.UpdateSettings(context.Background(), ai.ConfigPatch{
		Enabled:  &enabled,
		Provider: &providerName,
		BaseURL:  &baseURL,
		APIKey:   &apiKey,
		Model:    &model,
		MaxSteps: &maxSteps,
	}); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	ok, msg, latencyMs, modelCount := env.manager.TestConnection(context.Background(), ai.ConfigPatch{})
	if !ok {
		t.Fatalf("TestConnection failed: %s", msg)
	}
	t.Logf("TestConnection OK: %s (%dms, %d models)", msg, latencyMs, modelCount)

	_, adminTok := env.seedUser(t, "e2e-admin", "admin")

	req := connect.NewRequest(&v1.SendAIMessageRequest{
		Message: "List my servers and tell me the name and Minecraft version of the server you find.",
	})
	req.Header().Set("Authorization", "Bearer "+adminTok)
	stream, err := env.client.SendMessage(context.Background(), req)
	if err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	events := collectStreamEvents(t, stream)

	var text strings.Builder
	var sawTool bool
	for _, ev := range events {
		switch ev.Type {
		case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TEXT_DELTA:
			text.WriteString(ev.Text)
		case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_START:
			sawTool = true
		case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_ERROR:
			t.Fatalf("live stream error: %s", ev.Message)
		}
	}
	if !sawTool || !strings.Contains(text.String(), "Survival") {
		t.Fatalf("unexpected live response: sawTool=%v text=%q", sawTool, text.String())
	}
}
