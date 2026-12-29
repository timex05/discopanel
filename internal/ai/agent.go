package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/discohaus/discopanel/internal/mcp"
	"github.com/discohaus/discopanel/pkg/logger"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Event is one structured stream event emitted to the ConnectRPC caller.
type Event struct {
	Type             string
	ConversationID   string
	Title            string
	Text             string
	CallID           string
	Name             string
	ToolTitle        string
	Arguments        json.RawMessage
	Result           string
	IsError          bool
	Mutated          bool
	Destructive      bool
	Capability       string
	DurationMs       int64
	PendingApprovals []*v1.PendingAIToolApproval
	Step             int
	Status           string
	Message          string
}

type toolMeta struct {
	def         ToolDef
	title       string
	readOnly    bool
	destructive bool
	capability  mcp.Capability
}

type agentDeps struct {
	provider Provider
	bridge   *mcp.Bridge
	convs    *ConversationStore
	log      *logger.Logger
}

// runAgentLoop connects an in-process MCP session scoped by caps, runs the LLM + tool loop,
// persists every turn cleanly to SQLite, batches mutating tool approvals per step, and guarantees
// zero orphaned tool_calls on disconnect or error.
func runAgentLoop(
	ctx context.Context,
	deps agentDeps,
	caller mcp.Caller,
	caps mcp.CapabilitySet,
	cfg Settings,
	conv *v1.AIConversation,
	resolvedCtx *ResolvedPageContext,
	claimedApprovals []ResolvedApproval,
	remainingApprovals []*v1.AIToolApproval,
	emit func(Event) error,
) error {
	if deps.provider == nil {
		return errors.New("AI provider is not initialized")
	}
	if deps.bridge == nil {
		return errors.New("MCP bridge is not initialized")
	}
	if deps.convs == nil {
		return errors.New("conversation store is not initialized")
	}

	turnCtx, cancelTurn := context.WithTimeout(ctx, cfg.TurnTimeout)
	defer cancelTurn()

	if err := emit(Event{Type: "status", Status: "connecting", Message: "Connecting tools…"}); err != nil {
		return err
	}

	session, err := deps.bridge.Connect(turnCtx, caller, caps)
	if err != nil {
		return fmt.Errorf("failed to connect MCP session: %w", err)
	}
	defer session.Close()

	toolsResult, err := session.Client.ListTools(turnCtx, nil)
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
		capKind := classifyToolMetaCapability(t.Name, readOnly)
		toolDefs = append(toolDefs, def)
		toolIndex[t.Name] = toolMeta{
			def:         def,
			title:       title,
			readOnly:    readOnly,
			destructive: destructive,
			capability:  capKind,
		}
	}

	// If resuming from server-tracked tool approvals, execute/reject the claimed decisions first.
	if len(claimedApprovals) > 0 {
		for idx, item := range claimedApprovals {
			rec := item.Record
			meta, exists := toolIndex[rec.ToolName]
			title := rec.ToolTitle
			if title == "" && exists {
				title = meta.title
			}
			if title == "" {
				title = rec.ToolName
			}

			if !item.Approved {
				const declinedMsg = "Tool execution was declined by the user."
				auditLogTool(deps.log, caller.User, conv.Id, rec.ToolName, rec.Capability, "declined", 0, true)
				if err := persistToolMessage(turnCtx, deps.convs, caller.User.Id, conv.Id, rec.ToolCallId, rec.ToolName, title, declinedMsg, true, 0); err != nil {
					return err
				}
				if err := emit(Event{
					Type:        "tool_result",
					CallID:      rec.ToolCallId,
					Name:        rec.ToolName,
					ToolTitle:   title,
					Result:      declinedMsg,
					IsError:     true,
					Destructive: rec.Destructive,
					Capability:  rec.Capability,
				}); err != nil {
					// Persist cancelled results for any remaining claimed items before exiting on disconnect.
					cancelUnprocessedApprovals(deps.convs, caller.User.Id, conv.Id, claimedApprovals[idx+1:])
					return err
				}
				continue
			}

			if err := runSingleTool(turnCtx, deps, session, caller, caps, cfg, conv.Id, toolIndex, ToolCall{
				ID:        rec.ToolCallId,
				Name:      rec.ToolName,
				Arguments: json.RawMessage(rec.ArgumentsJson),
			}, true, emit); err != nil {
				cancelUnprocessedApprovals(deps.convs, caller.User.Id, conv.Id, claimedApprovals[idx+1:])
				return err
			}
		}

		// If the user only decided a subset of a batch, pause again for the remaining pending approvals.
		if len(remainingApprovals) > 0 {
			protoRem := make([]*v1.PendingAIToolApproval, 0, len(remainingApprovals))
			for _, rem := range remainingApprovals {
				protoRem = append(protoRem, storedToProtoApproval(rem))
			}
			if err := emit(Event{
				Type:             "approval_required",
				PendingApprovals: protoRem,
			}); err != nil {
				return err
			}
			return emit(Event{Type: "done", Status: "awaiting_approval"})
		}
	}

	systemPrompt := BuildSystemPrompt(caller.User, resolvedCtx, cfg, caps)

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

		wireMessages, err := deps.convs.LoadWireMessages(turnCtx, caller.User.Id, conv.Id)
		if err != nil {
			return fmt.Errorf("failed to load conversation history: %w", err)
		}
		trimmedMessages := trimHistoryForBudget(wireMessages, maxHistoryBudgetBytes)

		var (
			thinkingStart time.Time
			thinkingMs    int64
			partialText   strings.Builder
			partialThink  strings.Builder
		)

		turn, err := streamWithGuardrails(turnCtx, deps.provider, ChatRequest{
			System:    systemPrompt,
			Messages:  trimmedMessages,
			Tools:     toolDefs,
			Model:     cfg.Model,
			MaxTokens: cfg.MaxTokens,
		}, cfg.StreamIdleTimeout, func(delta StreamDelta) error {
			if delta.Thinking != "" {
				if thinkingStart.IsZero() {
					thinkingStart = time.Now()
				}
				partialThink.WriteString(delta.Thinking)
				if err := emit(Event{Type: "thinking_delta", Text: delta.Thinking}); err != nil {
					return err
				}
			}
			if delta.Text != "" {
				if !thinkingStart.IsZero() {
					thinkingMs += time.Since(thinkingStart).Milliseconds()
					thinkingStart = time.Time{}
				}
				partialText.WriteString(delta.Text)
				if err := emit(Event{Type: "text_delta", Text: delta.Text}); err != nil {
					return err
				}
			}
			return nil
		})
		if !thinkingStart.IsZero() {
			thinkingMs += time.Since(thinkingStart).Milliseconds()
		}

		if err != nil {
			// Persist partial assistant output on disconnect/cancel without orphaned tool_calls.
			if partialText.Len() > 0 || partialThink.Len() > 0 {
				saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = deps.convs.AppendMessage(saveCtx, &v1.AIMessage{
					ConversationId: conv.Id,
					UserId:         caller.User.Id,
					Role:           "assistant",
					Content:        partialText.String(),
					Thinking:       partialThink.String(),
					ThinkingMs:     thinkingMs,
				})
				cancelSave()
			}
			return err
		}

		var toolCallsJSON string
		if len(turn.ToolCalls) > 0 {
			if b, err := json.Marshal(turn.ToolCalls); err == nil {
				toolCallsJSON = string(b)
			}
		}

		assistantMsg := &v1.AIMessage{
			ConversationId: conv.Id,
			UserId:         caller.User.Id,
			Role:           "assistant",
			Content:        turn.Text,
			Thinking:       turn.Thinking,
			ThinkingMs:     thinkingMs,
			ToolCallsJson:  toolCallsJSON,
		}
		if err := deps.convs.AppendMessage(turnCtx, assistantMsg); err != nil {
			return fmt.Errorf("failed to save assistant message: %w", err)
		}

		if len(turn.ToolCalls) == 0 {
			return emit(Event{Type: "done", Status: "completed"})
		}

		// Batch approval policy:
		// 1. Classify every tool call in this step.
		// 2. Run read-only calls and immediate policy rejections first.
		// 3. Collect all permitted mutating calls into one batch approval pause.
		type classifiedCall struct {
			tc               ToolCall
			capKind          mcp.Capability
			requiresApproval bool
			destructive      bool
			policyErr        error
		}
		classified := make([]classifiedCall, 0, len(turn.ToolCalls))
		var readOrErrorCalls []classifiedCall
		var approvalCalls []classifiedCall

		for _, tc := range turn.ToolCalls {
			meta, exists := toolIndex[tc.Name]
			argsMap := parseArgumentsMap(tc.Arguments)
			capKind, reqApproval, destructive, policyErr := evaluateInvocationPolicy(
				deps.bridge.Catalog(), caps, tc.Name, argsMap, meta, exists,
			)
			item := classifiedCall{
				tc:               tc,
				capKind:          capKind,
				requiresApproval: reqApproval,
				destructive:      destructive,
				policyErr:        policyErr,
			}
			classified = append(classified, item)
			if policyErr != nil || !reqApproval {
				readOrErrorCalls = append(readOrErrorCalls, item)
			} else {
				approvalCalls = append(approvalCalls, item)
			}
		}

		// Track which tool call IDs have already received a persisted tool result message.
		completedIDs := make(map[string]bool, len(turn.ToolCalls))
		cancelRemainingToolCalls := func() {
			saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancelSave()
			for _, item := range classified {
				if completedIDs[item.tc.ID] {
					continue
				}
				meta := toolIndex[item.tc.Name]
				title := meta.title
				if title == "" {
					title = item.tc.Name
				}
				_ = persistToolMessage(saveCtx, deps.convs, caller.User.Id, conv.Id, item.tc.ID, item.tc.Name, title, "Tool execution was cancelled due to disconnect or interruption.", true, 0)
			}
		}

		for _, item := range readOrErrorCalls {
			if item.policyErr != nil {
				meta := toolIndex[item.tc.Name]
				title := meta.title
				if title == "" {
					title = item.tc.Name
				}
				errText := item.policyErr.Error()
				auditLogTool(deps.log, caller.User, conv.Id, item.tc.Name, string(item.capKind), "denied", 0, true)
				if err := persistToolMessage(turnCtx, deps.convs, caller.User.Id, conv.Id, item.tc.ID, item.tc.Name, title, errText, true, 0); err != nil {
					cancelRemainingToolCalls()
					return err
				}
				completedIDs[item.tc.ID] = true
				if err := emit(Event{
					Type:       "tool_result",
					CallID:     item.tc.ID,
					Name:       item.tc.Name,
					ToolTitle:  title,
					Result:     errText,
					IsError:    true,
					Capability: string(item.capKind),
				}); err != nil {
					cancelRemainingToolCalls()
					return err
				}
				continue
			}

			if err := runSingleTool(turnCtx, deps, session, caller, caps, cfg, conv.Id, toolIndex, item.tc, false, emit); err != nil {
				completedIDs[item.tc.ID] = true // runSingleTool already persisted or failed before emit
				cancelRemainingToolCalls()
				return err
			}
			completedIDs[item.tc.ID] = true
		}

		if len(approvalCalls) > 0 {
			specs := make([]PendingApprovalSpec, 0, len(approvalCalls))
			for _, item := range approvalCalls {
				meta := toolIndex[item.tc.Name]
				title := meta.title
				if title == "" {
					title = item.tc.Name
				}
				specs = append(specs, PendingApprovalSpec{
					CallID:        item.tc.ID,
					Name:          item.tc.Name,
					Title:         title,
					ArgumentsJSON: string(item.tc.Arguments),
					Capability:    string(item.capKind),
					Destructive:   item.destructive,
				})
			}

			records, err := deps.convs.CreatePendingApprovals(turnCtx, caller.User.Id, conv.Id, assistantMsg.Id, specs, cfg.ApprovalTTL)
			if err != nil {
				cancelRemainingToolCalls()
				return err
			}

			protoPending := make([]*v1.PendingAIToolApproval, 0, len(records))
			for _, rec := range records {
				protoPending = append(protoPending, storedToProtoApproval(rec))
			}

			if err := emit(Event{
				Type:             "approval_required",
				PendingApprovals: protoPending,
			}); err != nil {
				// Client disconnected before seeing the approval prompt: cancel pending approvals cleanly.
				saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = deps.convs.CancelPendingApprovals(saveCtx, caller.User.Id, conv.Id, "Tool approval was cancelled due to disconnect.")
				cancelSave()
				return err
			}
			return emit(Event{Type: "done", Status: "awaiting_approval"})
		}
	}

	return emit(Event{
		Type:    "done",
		Status:  "max_steps",
		Message: fmt.Sprintf("Reached maximum tool iterations (%d). Ask a follow-up to continue.", maxSteps),
	})
}

func runSingleTool(
	ctx context.Context,
	deps agentDeps,
	session *mcp.Session,
	caller mcp.Caller,
	caps mcp.CapabilitySet,
	cfg Settings,
	convID string,
	toolIndex map[string]toolMeta,
	tc ToolCall,
	approved bool,
	emit func(Event) error,
) error {
	meta, exists := toolIndex[tc.Name]
	title := tc.Name
	if exists && meta.title != "" {
		title = meta.title
	}

	argsMap := parseArgumentsMap(tc.Arguments)
	capKind, _, destructive, policyErr := evaluateInvocationPolicy(deps.bridge.Catalog(), caps, tc.Name, argsMap, meta, exists)
	if policyErr != nil {
		errText := policyErr.Error()
		auditLogTool(deps.log, caller.User, convID, tc.Name, string(capKind), "denied", 0, true)
		if err := persistToolMessage(ctx, deps.convs, caller.User.Id, convID, tc.ID, tc.Name, title, errText, true, 0); err != nil {
			return err
		}
		return emit(Event{
			Type:        "tool_result",
			CallID:      tc.ID,
			Name:        tc.Name,
			ToolTitle:   title,
			Result:      errText,
			IsError:     true,
			Destructive: destructive,
			Capability:  string(capKind),
		})
	}

	if err := emit(Event{
		Type:        "tool_start",
		CallID:      tc.ID,
		Name:        tc.Name,
		ToolTitle:   title,
		Arguments:   tc.Arguments,
		Destructive: destructive,
		Capability:  string(capKind),
	}); err != nil {
		saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = persistToolMessage(saveCtx, deps.convs, caller.User.Id, convID, tc.ID, tc.Name, title, "Tool execution was cancelled before starting.", true, 0)
		cancelSave()
		return err
	}

	timeout := toolTimeout(tc.Name, cfg)
	callCtx, cancelCall := context.WithTimeout(ctx, timeout)
	defer cancelCall()

	start := time.Now()
	res, callErr := session.Client.CallTool(callCtx, &sdkmcp.CallToolParams{
		Name:      tc.Name,
		Arguments: argsMap,
	})
	durationMs := time.Since(start).Milliseconds()

	var (
		rawResult string
		isErr     bool
	)
	if callErr != nil {
		isErr = true
		if errors.Is(callErr, context.DeadlineExceeded) {
			rawResult = fmt.Sprintf("Tool %q timed out after %s.", tc.Name, timeout)
		} else if errors.Is(callErr, context.Canceled) {
			rawResult = "Tool execution was cancelled."
		} else {
			rawResult = callErr.Error()
		}
	} else {
		isErr = res.IsError
		rawResult = formatToolResult(res)
	}

	truncated := truncateUTF8(rawResult, maxToolResultBytes)
	wireResult := truncated
	if !isErr {
		wireResult = wrapUntrustedOutput(tc.Name, truncated)
	}

	outcome := "completed"
	if approved {
		outcome = "approved_executed"
	}
	if isErr {
		outcome = "error"
	}
	auditLogTool(deps.log, caller.User, convID, tc.Name, string(capKind), outcome, durationMs, isErr)

	// Persist even if parent ctx just canceled so the conversation stays pair-valid.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := persistToolMessage(saveCtx, deps.convs, caller.User.Id, convID, tc.ID, tc.Name, title, wireResult, isErr, durationMs)
	cancelSave()
	if err != nil {
		return err
	}

	mutated := capKind != mcp.CapabilityRead && !isErr
	return emit(Event{
		Type:        "tool_result",
		CallID:      tc.ID,
		Name:        tc.Name,
		ToolTitle:   title,
		Result:      truncated,
		IsError:     isErr,
		Mutated:     mutated,
		Destructive: destructive,
		Capability:  string(capKind),
		DurationMs:  durationMs,
	})
}

func persistToolMessage(
	ctx context.Context,
	convs *ConversationStore,
	userID, convID, callID, toolName, toolTitle, content string,
	isError bool,
	durationMs int64,
) error {
	return convs.AppendMessage(ctx, &v1.AIMessage{
		ConversationId: convID,
		UserId:         userID,
		Role:           "tool",
		Content:        content,
		ToolCallId:     callID,
		ToolName:       toolName,
		ToolTitle:      toolTitle,
		IsError:        isError,
		DurationMs:     durationMs,
	})
}

func cancelUnprocessedApprovals(convs *ConversationStore, userID, convID string, items []ResolvedApproval) {
	if len(items) == 0 {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, item := range items {
		rec := item.Record
		_ = persistToolMessage(saveCtx, convs, userID, convID, rec.ToolCallId, rec.ToolName, rec.ToolTitle, "Tool execution was cancelled due to disconnect.", true, 0)
	}
}

func auditLogTool(log *logger.Logger, user *v1.User, convID, toolName, capability, outcome string, durationMs int64, isErr bool) {
	if log == nil {
		return
	}
	username := "unknown"
	if user != nil && user.Username != "" {
		username = user.Username
	}
	log.Info("DiscoAI audit user=%s conversation=%s tool=%s capability=%s outcome=%s duration_ms=%d error=%t",
		username, convID, toolName, capability, outcome, durationMs, isErr)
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
