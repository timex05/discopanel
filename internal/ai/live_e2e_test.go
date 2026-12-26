package ai_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/ai"
	"github.com/discohaus/discopanel/internal/rpc/services"
	"github.com/discohaus/discopanel/pkg/logger"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
)

// TestLiveProviderEndToEnd exercises real LLM provider calls over ConnectRPC AIService.Chat
// (including tool calls, thought_signature round-tripping, dynamic API discovery, and destructive
// pause/resume) when DISCOPANEL_LIVE_AI_API_KEY is provided in the environment.
func TestLiveProviderEndToEnd(t *testing.T) {
	apiKey := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_API_KEY"))
	if apiKey == "" {
		t.Skip("set DISCOPANEL_LIVE_AI_API_KEY to run live provider E2E tests")
	}
	baseURL := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_BASE_URL"))
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
	}
	model := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_MODEL"))
	if model == "" {
		model = "models/gemini-3.5-flash-lite"
	}
	providerName := strings.TrimSpace(os.Getenv("DISCOPANEL_LIVE_AI_PROVIDER"))
	if providerName == "" {
		providerName = ai.ProviderOpenAI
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

	// 1. TestConnection + ListModels
	ok, msg, latencyMs, modelCount := env.manager.TestConnection(context.Background(), ai.ConfigPatch{})
	if !ok {
		t.Fatalf("TestConnection failed: %s", msg)
	}
	t.Logf("TestConnection OK: %s (%dms, %d models)", msg, latencyMs, modelCount)

	// Mount AIService over ConnectRPC HTTP/1.1 test server
	mux := http.NewServeMux()
	mux.Handle(discopanelv1connect.NewAIServiceHandler(services.NewAIService(env.manager, logger.New())))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	client := discopanelv1connect.NewAIServiceClient(ts.Client(), ts.URL)

	_, adminTok := env.seedUser(t, "e2e-admin", "admin")

	sendChat := func(t *testing.T, payload *v1.AIChatRequest) ([]*v1.AIChatEvent, string, []*v1.AIChatMessage) {
		t.Helper()
		req := connect.NewRequest(payload)
		req.Header().Set("Authorization", "Bearer "+adminTok)

		stream, err := client.Chat(context.Background(), req)
		if err != nil {
			t.Fatalf("AIService.Chat failed: %v", err)
		}
		defer stream.Close()

		// Simulate exact frontend wireMessages reconstruction from protobuf stream
		wire := append([]*v1.AIChatMessage(nil), payload.Messages...)
		var events []*v1.AIChatEvent
		var fullText, segText, segThinking strings.Builder

		flushSeg := func(tcs []*v1.AIToolCall) {
			if segText.Len() == 0 && segThinking.Len() == 0 && len(tcs) == 0 {
				return
			}
			wire = append(wire, &v1.AIChatMessage{
				Role:      "assistant",
				Content:   segText.String(),
				Thinking:  segThinking.String(),
				ToolCalls: tcs,
			})
			segText.Reset()
			segThinking.Reset()
		}

		for stream.Receive() {
			ev := stream.Msg()
			events = append(events, ev)
			switch ev.Type {
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_THINKING_DELTA:
				segThinking.WriteString(ev.Text)
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TEXT_DELTA:
				segText.WriteString(ev.Text)
				fullText.WriteString(ev.Text)
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_ASSISTANT_TURN:
				flushSeg(ev.ToolCalls)
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT:
				wire = append(wire, &v1.AIChatMessage{
					Role:       "tool",
					ToolCallId: ev.CallId,
					ToolName:   ev.Name,
					Content:    ev.Result,
					IsError:    ev.IsError,
				})
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_ERROR:
				t.Fatalf("Chat stream returned error event: %s", ev.Message)
			case v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE:
				if ev.Status != "awaiting_approval" {
					flushSeg(nil)
				}
			}
		}
		if err := stream.Err(); err != nil {
			t.Fatalf("Chat stream error: %v", err)
		}
		return events, fullText.String(), wire
	}

	// 2. Curated tool call + thought_signature round-trip + follow-up turn
	t.Run("curated tool call and follow-up turn", func(t *testing.T) {
		evs, text, wire := sendChat(t, &v1.AIChatRequest{
			Messages: []*v1.AIChatMessage{{Role: "user", Content: "Use list_servers to check what Minecraft servers exist and tell me the server name and Minecraft version in one short sentence."}},
			Context: &v1.AIPageContext{
				Pathname: "/servers",
				Section:  "Servers",
			},
		})
		var calledListServers, sawDone, sawStatus, sawThinking bool
		for _, ev := range evs {
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_STATUS {
				sawStatus = true
			}
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_THINKING_DELTA && ev.Text != "" {
				sawThinking = true
			}
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT && ev.Name == "list_servers" && !ev.IsError {
				calledListServers = true
			}
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE && ev.Status == "completed" {
				sawDone = true
			}
		}
		t.Logf("Turn 1 response (status=%v, thinking=%v): %s", sawStatus, sawThinking, text)
		if !sawStatus {
			t.Fatalf("expected status events")
		}
		if !calledListServers {
			t.Fatalf("expected list_servers tool_result, got events: %+v", evs)
		}
		if !sawDone {
			t.Fatalf("expected completed done event")
		}
		if !strings.Contains(text, "Survival") {
			t.Fatalf("expected response to mention Survival, got: %q", text)
		}

		// Follow-up turn reusing exact wireMessages (with preserved extra_content/thought_signature)
		wire = append(wire, &v1.AIChatMessage{Role: "user", Content: "Now use api_list_operations to list operations in ServerService and reply with how many you found."})
		evs2, text2, _ := sendChat(t, &v1.AIChatRequest{Messages: wire})
		var calledDiscovery bool
		for _, ev := range evs2 {
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_TOOL_RESULT && ev.Name == "api_list_operations" && !ev.IsError {
				calledDiscovery = true
			}
		}
		t.Logf("Turn 2 response: %s", text2)
		if !calledDiscovery {
			t.Fatalf("expected api_list_operations tool_result in follow-up turn")
		}
	})

	// 3. Destructive tool pause + approve resume over ConnectRPC streaming
	t.Run("destructive delete_file pause and approve resume", func(t *testing.T) {
		target := filepath.Join(env.serverDir, "temp-e2e.txt")
		if err := os.WriteFile(target, []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}

		evs1, _, wire1 := sendChat(t, &v1.AIChatRequest{
			Messages: []*v1.AIChatMessage{{Role: "user", Content: "Delete the file temp-e2e.txt on server srv-1 using the delete_file tool now."}},
			Context: &v1.AIPageContext{
				Pathname:  "/servers/srv-1",
				Section:   "Servers",
				ActiveTab: "files",
				Server:    &v1.AIServerContext{Id: "srv-1", Name: "Survival"},
			},
		})

		var approvalCallID string
		for _, ev := range evs1 {
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED && ev.Name == "delete_file" {
				approvalCallID = ev.CallId
			}
		}
		if approvalCallID == "" {
			t.Fatalf("expected approval_required for delete_file, got events: %+v", evs1)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("file must still exist before approval: %v", err)
		}

		// Resume with approval
		evs2, text2, _ := sendChat(t, &v1.AIChatRequest{
			Messages:       wire1,
			ResumeDecision: &v1.AIResumeDecision{CallId: approvalCallID, Approved: true},
		})
		t.Logf("After approval response: %s", text2)
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("expected temp-e2e.txt to be deleted after approval, stat err=%v", err)
		}
		var sawDone bool
		for _, ev := range evs2 {
			if ev.Type == v1.AIChatEventType_AI_CHAT_EVENT_TYPE_DONE && ev.Status == "completed" {
				sawDone = true
			}
		}
		if !sawDone {
			t.Fatalf("expected completed done event after approval resume")
		}
	})
}
