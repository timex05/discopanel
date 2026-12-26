package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/discohaus/discopanel/internal/mcp"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxToolResultChars = 32 * 1024
)

// ResumeDecision carries a user's Approve/Cancel choice for a paused destructive tool call.
type ResumeDecision struct {
	CallID   string `json:"call_id"`
	Approved bool   `json:"approved"`
}

// RunRequest holds inputs for one DiscoAI chat turn (or approval resume).
type RunRequest struct {
	Messages       []Message       `json:"messages"`
	Context        *PageContext    `json:"context,omitempty"`
	ResumeDecision *ResumeDecision `json:"resume_decision,omitempty"`
}

// Event is a single server-sent event streamed to the WebUI sidebar.
type Event struct {
	Type        string          `json:"type"`
	Text        string          `json:"text,omitempty"`
	CallID      string          `json:"call_id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Title       string          `json:"title,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	Result      string          `json:"result,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`
	Mutated     bool            `json:"mutated,omitempty"`
	Destructive bool            `json:"destructive,omitempty"`
	DurationMs  int64           `json:"duration_ms,omitempty"`
	ToolCalls   []ToolCall      `json:"tool_calls,omitempty"`
	Step        int             `json:"step,omitempty"`
	Status      string          `json:"status,omitempty"`
	Message     string          `json:"message,omitempty"`
}

type toolMeta struct {
	def         ToolDef
	title       string
	readOnly    bool
	destructive bool
}

// RunAgent executes the streaming LLM + in-process MCP tool loop.
func RunAgent(
	ctx context.Context,
	provider Provider,
	bridge *mcp.Bridge,
	caller mcp.Caller,
	cfg Settings,
	req RunRequest,
	emit func(Event) error,
) error {
	if provider == nil {
		return errors.New("AI provider is not initialized")
	}
	if bridge == nil {
		return errors.New("MCP bridge is not initialized")
	}

	if err := emit(Event{Type: "status", Status: "connecting", Message: "Connecting tools…"}); err != nil {
		return err
	}

	session, err := bridge.Connect(ctx, caller, cfg.ReadOnly)
	if err != nil {
		return fmt.Errorf("failed to connect MCP session: %w", err)
	}
	defer session.Close()

	toolsResult, err := session.Client.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to list MCP tools: %w", err)
	}

	toolDefs := make([]ToolDef, 0, len(toolsResult.Tools))
	toolIndex := make(map[string]toolMeta, len(toolsResult.Tools))
	for _, t := range toolsResult.Tools {
		schema := extractSchemaMap(t.InputSchema)
		def := ToolDef{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		}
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
		toolDefs = append(toolDefs, def)
		toolIndex[t.Name] = toolMeta{
			def:         def,
			title:       title,
			readOnly:    readOnly,
			destructive: destructive,
		}
	}

	systemPrompt := BuildSystemPrompt(caller.User, req.Context, cfg)
	messages := make([]Message, len(req.Messages))
	copy(messages, req.Messages)

	// Handle pause-and-resume for a previously awaiting destructive tool call.
	if req.ResumeDecision != nil && req.ResumeDecision.CallID != "" {
		pendingCalls, err := collectUnansweredToolCalls(messages)
		if err != nil {
			return err
		}
		paused, err := executeToolCalls(ctx, session, toolIndex, pendingCalls, req.ResumeDecision, &messages, emit)
		if err != nil {
			return err
		}
		if paused {
			return emit(Event{Type: "done", Status: "awaiting_approval"})
		}
	}

	maxSteps := cfg.MaxSteps
	if maxSteps < MinMaxSteps {
		maxSteps = DefaultMaxSteps
	}
	if maxSteps > MaxMaxSteps {
		maxSteps = MaxMaxSteps
	}

	for step := 0; step < maxSteps; step++ {
		statusMsg := "Thinking…"
		statusKind := "thinking"
		if step > 0 {
			statusMsg = fmt.Sprintf("Analyzing tool results (step %d)…", step+1)
			statusKind = "analyzing"
		}
		if err := emit(Event{Type: "status", Status: statusKind, Step: step + 1, Message: statusMsg}); err != nil {
			return err
		}

		turn, err := provider.StreamChat(ctx, ChatRequest{
			System:   systemPrompt,
			Messages: messages,
			Tools:    toolDefs,
			Model:    cfg.Model,
		}, func(delta StreamDelta) error {
			if delta.Thinking != "" {
				if err := emit(Event{Type: "thinking_delta", Text: delta.Thinking}); err != nil {
					return err
				}
			}
			if delta.Text != "" {
				if err := emit(Event{Type: "text_delta", Text: delta.Text}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}

		assistantMsg := Message{
			Role:      "assistant",
			Content:   turn.Text,
			Thinking:  turn.Thinking,
			ToolCalls: turn.ToolCalls,
		}
		messages = append(messages, assistantMsg)

		if len(turn.ToolCalls) == 0 {
			return emit(Event{Type: "done", Status: "completed"})
		}

		if err := emit(Event{Type: "assistant_turn", ToolCalls: turn.ToolCalls}); err != nil {
			return err
		}

		paused, err := executeToolCalls(ctx, session, toolIndex, turn.ToolCalls, nil, &messages, emit)
		if err != nil {
			return err
		}
		if paused {
			return emit(Event{Type: "done", Status: "awaiting_approval"})
		}
	}

	return emit(Event{
		Type:    "done",
		Status:  "max_steps",
		Message: fmt.Sprintf("Reached maximum tool iterations (%d). Ask a follow-up to continue.", maxSteps),
	})
}

func executeToolCalls(
	ctx context.Context,
	session *mcp.Session,
	toolIndex map[string]toolMeta,
	calls []ToolCall,
	decision *ResumeDecision,
	messages *[]Message,
	emit func(Event) error,
) (paused bool, err error) {
	for _, tc := range calls {
		meta, exists := toolIndex[tc.Name]
		title := tc.Name
		if exists && meta.title != "" {
			title = meta.title
		}

		// If this call matches an explicit resume decision, honor it without pausing again.
		if decision != nil && tc.ID == decision.CallID {
			if !decision.Approved {
				const cancelledMsg = "Tool execution was cancelled by the user."
				if err := emit(Event{
					Type:        "tool_result",
					CallID:      tc.ID,
					Name:        tc.Name,
					Title:       title,
					Result:      cancelledMsg,
					IsError:     true,
					Destructive: meta.destructive,
				}); err != nil {
					return false, err
				}
				*messages = append(*messages, Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
					Content:    cancelledMsg,
					IsError:    true,
				})
				decision = nil
				continue
			}
			decision = nil
		} else if exists && meta.destructive {
			// Pause before running any unapproved destructive tool call.
			if err := emit(Event{
				Type:        "approval_required",
				CallID:      tc.ID,
				Name:        tc.Name,
				Title:       title,
				Arguments:   tc.Arguments,
				Destructive: true,
			}); err != nil {
				return false, err
			}
			return true, nil
		}

		if err := emit(Event{
			Type:        "tool_start",
			CallID:      tc.ID,
			Name:        tc.Name,
			Title:       title,
			Arguments:   tc.Arguments,
			Destructive: meta.destructive,
		}); err != nil {
			return false, err
		}

		start := time.Now()
		var resultText string
		var isErr bool

		if !exists {
			isErr = true
			resultText = fmt.Sprintf("Tool %q is not available for your current role or mode.", tc.Name)
		} else {
			argsMap := parseArgumentsMap(tc.Arguments)
			res, callErr := session.Client.CallTool(ctx, &sdkmcp.CallToolParams{
				Name:      tc.Name,
				Arguments: argsMap,
			})
			if callErr != nil {
				isErr = true
				resultText = callErr.Error()
			} else {
				isErr = res.IsError
				resultText = formatToolResult(res)
			}
		}

		durationMs := time.Since(start).Milliseconds()
		truncated := truncateText(resultText, maxToolResultChars)
		mutated := exists && !meta.readOnly && !isErr

		if err := emit(Event{
			Type:        "tool_result",
			CallID:      tc.ID,
			Name:        tc.Name,
			Title:       title,
			Result:      truncated,
			IsError:     isErr,
			Mutated:     mutated,
			Destructive: meta.destructive,
			DurationMs:  durationMs,
		}); err != nil {
			return false, err
		}

		*messages = append(*messages, Message{
			Role:       "tool",
			ToolCallID: tc.ID,
			ToolName:   tc.Name,
			Content:    truncated,
			IsError:    isErr,
		})
	}
	return false, nil
}

func collectUnansweredToolCalls(messages []Message) ([]ToolCall, error) {
	lastAssistantIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" && len(messages[i].ToolCalls) > 0 {
			lastAssistantIdx = i
			break
		}
	}
	if lastAssistantIdx < 0 {
		return nil, errors.New("no pending tool calls found to resume")
	}

	answered := make(map[string]bool)
	for i := lastAssistantIdx + 1; i < len(messages); i++ {
		if messages[i].Role == "tool" && messages[i].ToolCallID != "" {
			answered[messages[i].ToolCallID] = true
		}
	}

	var pending []ToolCall
	for _, tc := range messages[lastAssistantIdx].ToolCalls {
		if !answered[tc.ID] {
			pending = append(pending, tc)
		}
	}
	if len(pending) == 0 {
		return nil, errors.New("all tool calls have already been resolved")
	}
	return pending, nil
}

func extractSchemaMap(raw any) map[string]any {
	if m, ok := raw.(map[string]any); ok && m != nil {
		return normalizeToolSchema(m)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return normalizeToolSchema(nil)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return normalizeToolSchema(nil)
	}
	return normalizeToolSchema(m)
}

func parseArgumentsMap(raw json.RawMessage) map[string]any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func formatToolResult(res *sdkmcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok && tc.Text != "" {
			parts = append(parts, tc.Text)
			continue
		}
		if b, err := json.Marshal(c); err == nil {
			parts = append(parts, string(b))
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			return string(b)
		}
	}
	return "{}"
}

func truncateText(s string, maxChars int) string {
	if len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + "\n...[truncated]"
}
