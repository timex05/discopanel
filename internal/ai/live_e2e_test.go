package ai_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/discohaus/discopanel/internal/ai"
	"github.com/discohaus/discopanel/pkg/config"
)

// TestLiveProviderEndToEnd exercises real LLM provider calls (including tool calls,
// thought_signature round-tripping, dynamic API discovery, and destructive pause/resume)
// when DISCOPANEL_LIVE_AI_API_KEY is provided in the environment.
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
		model = "models/gemini-4-helium"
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

	_, adminTok := env.seedUser(t, "e2e-admin", "admin")
	handler := env.manager.ChatHandler()

	sendChat := func(t *testing.T, payload ai.RunRequest) ([]ai.Event, string, []ai.Message) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/chat", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+adminTok)
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/ai/chat HTTP %d: %s", rec.Code, rec.Body.String())
		}

		// Simulate exact frontend wireMessages reconstruction
		wire := append([]ai.Message(nil), payload.Messages...)
		var events []ai.Event
		var fullText, segText, segThinking strings.Builder

		flushSeg := func(tcs []ai.ToolCall) {
			if segText.Len() == 0 && segThinking.Len() == 0 && len(tcs) == 0 {
				return
			}
			wire = append(wire, ai.Message{
				Role:      "assistant",
				Content:   segText.String(),
				Thinking:  segThinking.String(),
				ToolCalls: tcs,
			})
			segText.Reset()
			segThinking.Reset()
		}

		sc := bufio.NewScanner(rec.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			var ev ai.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data:")), &ev); err != nil {
				t.Fatalf("invalid SSE event JSON: %v (line=%q)", err, line)
			}
			events = append(events, ev)
			switch ev.Type {
			case "thinking_delta":
				segThinking.WriteString(ev.Text)
			case "text_delta":
				segText.WriteString(ev.Text)
				fullText.WriteString(ev.Text)
			case "assistant_turn":
				flushSeg(ev.ToolCalls)
			case "tool_result":
				wire = append(wire, ai.Message{
					Role:       "tool",
					ToolCallID: ev.CallID,
					ToolName:   ev.Name,
					Content:    ev.Result,
					IsError:    ev.IsError,
				})
			case "error":
				t.Fatalf("SSE stream returned error event: %s", ev.Message)
			case "done":
				if ev.Status != "awaiting_approval" {
					flushSeg(nil)
				}
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("SSE read error: %v", err)
		}
		return events, fullText.String(), wire
	}

	// 2. Curated tool call + thought_signature round-trip + follow-up turn
	t.Run("curated tool call and follow-up turn", func(t *testing.T) {
		evs, text, wire := sendChat(t, ai.RunRequest{
			Messages: []ai.Message{{Role: "user", Content: "Use list_servers to check what Minecraft servers exist and tell me the server name and Minecraft version in one short sentence."}},
			Context: &ai.PageContext{
				Pathname: "/servers",
				Section:  "Servers",
			},
		})
		var calledListServers, sawDone, sawStatus, sawThinking bool
		for _, ev := range evs {
			if ev.Type == "status" {
				sawStatus = true
			}
			if ev.Type == "thinking_delta" && ev.Text != "" {
				sawThinking = true
			}
			if ev.Type == "tool_result" && ev.Name == "list_servers" && !ev.IsError {
				calledListServers = true
			}
			if ev.Type == "done" && ev.Status == "completed" {
				sawDone = true
			}
		}
		t.Logf("Turn 1 response (status=%v, thinking=%v): %s", sawStatus, sawThinking, text)
		if !sawStatus {
			t.Fatalf("expected status SSE events")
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
		wire = append(wire, ai.Message{Role: "user", Content: "Now use api_list_operations to list operations in ServerService and reply with how many you found."})
		evs2, text2, _ := sendChat(t, ai.RunRequest{Messages: wire})
		var calledDiscovery bool
		for _, ev := range evs2 {
			if ev.Type == "tool_result" && ev.Name == "api_list_operations" && !ev.IsError {
				calledDiscovery = true
			}
		}
		t.Logf("Turn 2 response: %s", text2)
		if !calledDiscovery {
			t.Fatalf("expected api_list_operations tool_result in follow-up turn")
		}
	})

	// 3. Destructive tool pause + approve resume with real Gemini model
	t.Run("destructive delete_file pause and approve resume", func(t *testing.T) {
		target := filepath.Join(env.serverDir, "temp-e2e.txt")
		if err := os.WriteFile(target, []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}

		evs1, _, wire1 := sendChat(t, ai.RunRequest{
			Messages: []ai.Message{{Role: "user", Content: "Delete the file temp-e2e.txt on server srv-1 using the delete_file tool now."}},
			Context: &ai.PageContext{
				Pathname:  "/servers/srv-1",
				Section:   "Servers",
				ActiveTab: "files",
				Server:    &ai.ServerContext{ID: "srv-1", Name: "Survival"},
			},
		})

		var approvalCallID string
		for _, ev := range evs1 {
			if ev.Type == "approval_required" && ev.Name == "delete_file" {
				approvalCallID = ev.CallID
			}
		}
		if approvalCallID == "" {
			t.Fatalf("expected approval_required for delete_file, got events: %+v", evs1)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("file must still exist before approval: %v", err)
		}

		// Resume with approval
		evs2, text2, _ := sendChat(t, ai.RunRequest{
			Messages:       wire1,
			ResumeDecision: &ai.ResumeDecision{CallID: approvalCallID, Approved: true},
		})
		t.Logf("After approval response: %s", text2)
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("expected temp-e2e.txt to be deleted after approval, stat err=%v", err)
		}
		var sawDone bool
		for _, ev := range evs2 {
			if ev.Type == "done" && ev.Status == "completed" {
				sawDone = true
			}
		}
		if !sawDone {
			t.Fatalf("expected completed done event after approval resume")
		}
	})

	// Unused import guard
	_ = config.AIConfig{}
}
