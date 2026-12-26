package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/shared"
)

type openAIProvider struct {
	client   openai.Client
	isGoogle bool
}

func newOpenAIProvider(baseURL, apiKey string, httpClient *http.Client) *openAIProvider {
	opts := []option.RequestOption{
		option.WithBaseURL(strings.TrimRight(baseURL, "/") + "/"),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(1),
	}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	} else {
		// Prevent the SDK from falling back to OPENAI_API_KEY env var for local endpoints like Ollama.
		opts = append(opts, option.WithAPIKey(""), option.WithHeaderDel("Authorization"))
	}
	return &openAIProvider{
		client:   openai.NewClient(opts...),
		isGoogle: strings.Contains(strings.ToLower(baseURL), "generativelanguage.googleapis.com"),
	}
}

func (p *openAIProvider) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, openai.SystemMessage(req.System))
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			msgs = append(msgs, openai.UserMessage(m.Content))
		case "assistant":
			asst := openai.ChatCompletionAssistantMessageParam{}
			if m.Content != "" {
				asst.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
					OfString: openai.String(m.Content),
				}
			}
			if len(m.ToolCalls) > 0 {
				tcs := make([]openai.ChatCompletionMessageToolCallUnionParam, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := strings.TrimSpace(string(tc.Arguments))
					if args == "" {
						args = "{}"
					}
					if len(tc.ExtraContent) > 0 && json.Valid(tc.ExtraContent) {
						// Preserve provider-specific tool_call extensions such as Gemini's
						// extra_content.google.thought_signature across turns.
						tcs = append(tcs, param.Override[openai.ChatCompletionMessageToolCallUnionParam](map[string]any{
							"id":            tc.ID,
							"type":          "function",
							"extra_content": tc.ExtraContent,
							"function": map[string]any{
								"name":      tc.Name,
								"arguments": args,
							},
						}))
					} else {
						tcs = append(tcs, openai.ChatCompletionMessageToolCallUnionParam{
							OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
								ID: tc.ID,
								Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
									Name:      tc.Name,
									Arguments: args,
								},
							},
						})
					}
				}
				asst.ToolCalls = tcs
			} else if m.Content == "" {
				asst.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
					OfString: openai.String(""),
				}
			}
			msgs = append(msgs, openai.ChatCompletionMessageParamUnion{OfAssistant: &asst})
		case "tool":
			msgs = append(msgs, openai.ToolMessage(m.Content, m.ToolCallID))
		}
	}

	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(req.Model),
		Messages: msgs,
	}
	if len(req.Tools) > 0 {
		tools := make([]openai.ChatCompletionToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
				Name:        t.Name,
				Description: openai.String(t.Description),
				Parameters:  openai.FunctionParameters(normalizeToolSchema(t.InputSchema)),
			}))
		}
		params.Tools = tools
	}

	var reqOpts []option.RequestOption
	if p.isGoogle {
		// Enable Gemini thought summaries on Google's OpenAI-compatible endpoint so the UI can stream live reasoning.
		reqOpts = append(reqOpts, option.WithJSONSet("extra_body.google.thinking_config.include_thoughts", true))
	}

	stream := p.client.Chat.Completions.NewStreaming(ctx, params, reqOpts...)
	defer stream.Close()

	type accToolCall struct {
		id           string
		name         string
		args         strings.Builder
		extraContent json.RawMessage
	}

	var (
		textBuf     strings.Builder
		thinkingBuf strings.Builder
		callsByIdx  = make(map[int]*accToolCall)
		callOrder   []int
		nextAutoIdx = 0
		inThought   = false
	)

	emitThinking := func(s string) error {
		if s == "" {
			return nil
		}
		thinkingBuf.WriteString(s)
		if onDelta != nil {
			return onDelta(StreamDelta{Thinking: s})
		}
		return nil
	}
	emitText := func(s string) error {
		if s == "" {
			return nil
		}
		textBuf.WriteString(s)
		if onDelta != nil {
			return onDelta(StreamDelta{Text: s})
		}
		return nil
	}

	for stream.Next() {
		chunk := stream.Current()
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta

		// Reasoning deltas emitted by reasoning models (DeepSeek, OpenRouter, vLLM, Ollama).
		if thinking := extractExtraString(delta.JSON.ExtraFields, delta.RawJSON(), "reasoning_content", "reasoning"); thinking != "" {
			if err := emitThinking(thinking); err != nil {
				return nil, err
			}
		}

		if delta.Content != "" {
			isGoogleThought := hasGoogleThoughtFlag(delta.JSON.ExtraFields, delta.RawJSON())
			thoughtPart, textPart, nextInThought := splitThoughtContent(delta.Content, inThought, isGoogleThought)
			inThought = nextInThought
			if err := emitThinking(thoughtPart); err != nil {
				return nil, err
			}
			if err := emitText(textPart); err != nil {
				return nil, err
			}
		}

		for _, tc := range delta.ToolCalls {
			var idx int
			if tc.JSON.Index.Valid() {
				idx = int(tc.Index)
				if idx >= nextAutoIdx {
					nextAutoIdx = idx + 1
				}
			} else if tc.ID != "" || len(callOrder) == 0 {
				// Providers like Gemini omit "index" on delta.tool_calls; allocate distinct slots.
				idx = nextAutoIdx
				nextAutoIdx++
			} else {
				idx = callOrder[len(callOrder)-1]
			}

			acc, ok := callsByIdx[idx]
			if !ok {
				acc = &accToolCall{}
				callsByIdx[idx] = acc
				callOrder = append(callOrder, idx)
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				acc.args.WriteString(tc.Function.Arguments)
			}
			if raw := extractExtraRaw(tc.JSON.ExtraFields, tc.RawJSON(), "extra_content"); len(raw) > 0 {
				acc.extraContent = raw
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, fmt.Errorf("provider stream failed: %w", err)
	}

	sort.Ints(callOrder)
	toolCalls := make([]ToolCall, 0, len(callOrder))
	for i, idx := range callOrder {
		acc := callsByIdx[idx]
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i+1)
		}
		rawArgs := strings.TrimSpace(acc.args.String())
		if rawArgs == "" || !json.Valid([]byte(rawArgs)) {
			rawArgs = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:           id,
			Name:         acc.name,
			Arguments:    json.RawMessage(rawArgs),
			ExtraContent: acc.extraContent,
		})
	}

	return &AssistantTurn{
		Thinking:  thinkingBuf.String(),
		Text:      textBuf.String(),
		ToolCalls: toolCalls,
	}, nil
}

func (p *openAIProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	page, err := p.client.Models.List(ctx, option.WithMaxRetries(0))
	if err != nil {
		return nil, fmt.Errorf("failed to query models: %w", err)
	}

	seen := make(map[string]bool, len(page.Data))
	out := make([]ModelInfo, 0, len(page.Data))
	for _, m := range page.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := extractExtraString(m.JSON.ExtraFields, m.RawJSON(), "display_name", "name")
		if name == "" {
			name = id
		}
		out = append(out, ModelInfo{ID: id, DisplayName: name})
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func extractExtraRaw[F interface {
	Raw() string
}](fields map[string]F, rawObj string, key string) json.RawMessage {
	if f, ok := fields[key]; ok {
		raw := strings.TrimSpace(f.Raw())
		if raw != "" && raw != "null" && json.Valid([]byte(raw)) {
			return json.RawMessage(raw)
		}
	}
	if rawObj != "" {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(rawObj), &m); err == nil {
			if v, ok := m[key]; ok {
				trimmed := strings.TrimSpace(string(v))
				if trimmed != "" && trimmed != "null" && json.Valid([]byte(trimmed)) {
					return json.RawMessage(trimmed)
				}
			}
		}
	}
	return nil
}

func extractExtraString[F interface {
	Raw() string
}](fields map[string]F, rawObj string, keys ...string) string {
	for _, k := range keys {
		raw := extractExtraRaw(fields, rawObj, k)
		if len(raw) == 0 {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil && s != "" {
			return s
		}
	}
	return ""
}

func normalizeToolSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema)+2)
	for k, v := range schema {
		out[k] = v
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	if _, ok := out["properties"]; !ok {
		out["properties"] = map[string]any{}
	}
	return out
}

func hasGoogleThoughtFlag[F interface {
	Raw() string
}](fields map[string]F, rawObj string) bool {
	raw := extractExtraRaw(fields, rawObj, "extra_content")
	if len(raw) == 0 {
		return false
	}
	var ec struct {
		Google struct {
			Thought bool `json:"thought"`
		} `json:"google"`
	}
	return json.Unmarshal(raw, &ec) == nil && ec.Google.Thought
}

// splitThoughtContent separates Gemini <thought>...</thought> (and <think>...</think>) blocks
// from normal assistant text across streamed chunks.
func splitThoughtContent(chunk string, inThought bool, forceThought bool) (thought, text string, nextInThought bool) {
	var tBuf, cBuf strings.Builder
	s := chunk
	active := inThought

	for len(s) > 0 {
		if !active {
			if forceThought && !strings.Contains(s, "</thought>") && !strings.Contains(s, "</think>") {
				cleaned := strings.TrimPrefix(strings.TrimPrefix(s, "<thought>"), "<think>")
				tBuf.WriteString(cleaned)
				return tBuf.String(), cBuf.String(), true
			}
			idxThought := strings.Index(s, "<thought>")
			idxThink := strings.Index(s, "<think>")
			openIdx, openLen := -1, 0
			if idxThought >= 0 && (idxThink < 0 || idxThought < idxThink) {
				openIdx, openLen = idxThought, len("<thought>")
			} else if idxThink >= 0 {
				openIdx, openLen = idxThink, len("<think>")
			}

			// Also handle a lone closing tag if a provider emitted thought chunks via extra_content without an opening tag.
			if openIdx < 0 {
				if closeIdx := strings.Index(s, "</thought>"); closeIdx >= 0 {
					tBuf.WriteString(s[:closeIdx])
					s = s[closeIdx+len("</thought>"):]
					continue
				}
				if closeIdx := strings.Index(s, "</think>"); closeIdx >= 0 {
					tBuf.WriteString(s[:closeIdx])
					s = s[closeIdx+len("</think>"):]
					continue
				}
				if forceThought {
					tBuf.WriteString(s)
					return tBuf.String(), cBuf.String(), true
				}
				cBuf.WriteString(s)
				break
			}

			cBuf.WriteString(s[:openIdx])
			s = s[openIdx+openLen:]
			active = true
			continue
		}

		// Inside an active thought block: look for closing tag.
		idxEndThought := strings.Index(s, "</thought>")
		idxEndThink := strings.Index(s, "</think>")
		closeIdx, closeLen := -1, 0
		if idxEndThought >= 0 && (idxEndThink < 0 || idxEndThought < idxEndThink) {
			closeIdx, closeLen = idxEndThought, len("</thought>")
		} else if idxEndThink >= 0 {
			closeIdx, closeLen = idxEndThink, len("</think>")
		}

		if closeIdx < 0 {
			cleaned := strings.TrimPrefix(strings.TrimPrefix(s, "<thought>"), "<think>")
			tBuf.WriteString(cleaned)
			break
		}

		tBuf.WriteString(s[:closeIdx])
		s = s[closeIdx+closeLen:]
		active = false
		forceThought = false
	}

	return tBuf.String(), cBuf.String(), active
}
