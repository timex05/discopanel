package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type anthropicProvider struct {
	client anthropic.Client
}

func newAnthropicProvider(baseURL, apiKey string, httpClient *http.Client) *anthropicProvider {
	cleanBase := strings.TrimRight(baseURL, "/")
	cleanBase = strings.TrimSuffix(cleanBase, "/v1")
	opts := []option.RequestOption{
		option.WithBaseURL(cleanBase),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	} else {
		opts = append(opts, option.WithAPIKey(""))
	}
	return &anthropicProvider{
		client: anthropic.NewClient(opts...),
	}
}

func (p *anthropicProvider) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	msgs := make([]anthropic.MessageParam, 0, len(req.Messages))

	// Anthropic requires consecutive tool_result blocks to be grouped inside one user message.
	var pendingToolResults []anthropic.ContentBlockParamUnion
	flushToolResults := func() {
		if len(pendingToolResults) == 0 {
			return
		}
		msgs = append(msgs, anthropic.NewUserMessage(pendingToolResults...))
		pendingToolResults = nil
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			pendingToolResults = append(pendingToolResults, anthropic.NewToolResultBlock(m.ToolCallID, m.Content, m.IsError))
		case "user":
			flushToolResults()
			msgs = append(msgs, anthropic.NewUserMessage(anthropic.NewTextBlock(m.Content)))
		case "assistant":
			flushToolResults()
			blocks := make([]anthropic.ContentBlockParamUnion, 0, len(m.ToolCalls)+1)
			if m.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Content))
			}
			for _, tc := range m.ToolCalls {
				var input any = map[string]any{}
				if len(tc.Arguments) > 0 && json.Valid(tc.Arguments) {
					var obj any
					if err := json.Unmarshal(tc.Arguments, &obj); err == nil && obj != nil {
						input = obj
					}
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(tc.ID, input, tc.Name))
			}
			if len(blocks) == 0 {
				blocks = append(blocks, anthropic.NewTextBlock(""))
			}
			msgs = append(msgs, anthropic.NewAssistantMessage(blocks...))
		}
	}
	flushToolResults()

	maxTokens := int64(req.MaxTokens)
	if maxTokens < MinMaxTokens {
		maxTokens = DefaultMaxTokens
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(req.Model),
		MaxTokens: maxTokens,
		Messages:  msgs,
	}
	if strings.TrimSpace(req.System) != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	if len(req.Tools) > 0 {
		tools := make([]anthropic.ToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema := normalizeToolSchema(t.InputSchema)
			inputSchema := anthropic.ToolInputSchemaParam{
				Properties: schema["properties"],
			}
			if reqFields, ok := schema["required"].([]string); ok && len(reqFields) > 0 {
				inputSchema.Required = reqFields
			} else if reqAny, ok := schema["required"].([]any); ok && len(reqAny) > 0 {
				reqStrs := make([]string, 0, len(reqAny))
				for _, r := range reqAny {
					if s, ok := r.(string); ok {
						reqStrs = append(reqStrs, s)
					}
				}
				inputSchema.Required = reqStrs
			}
			toolParam := anthropic.ToolParam{
				Name:        t.Name,
				Description: anthropic.String(t.Description),
				InputSchema: inputSchema,
			}
			tools = append(tools, anthropic.ToolUnionParam{OfTool: &toolParam})
		}
		params.Tools = tools
	}

	stream := p.client.Messages.NewStreaming(ctx, params)
	defer stream.Close()

	var (
		message     anthropic.Message
		textBuf     strings.Builder
		thinkingBuf strings.Builder
	)

	for stream.Next() {
		ev := stream.Current()
		if err := message.Accumulate(ev); err != nil {
			return nil, fmt.Errorf("failed to accumulate Anthropic stream: %w", err)
		}

		switch event := ev.AsAny().(type) {
		case anthropic.ContentBlockDeltaEvent:
			switch delta := event.Delta.AsAny().(type) {
			case anthropic.TextDelta:
				if delta.Text != "" {
					textBuf.WriteString(delta.Text)
					if onDelta != nil {
						if err := onDelta(StreamDelta{Text: delta.Text}); err != nil {
							return nil, err
						}
					}
				}
			case anthropic.ThinkingDelta:
				if delta.Thinking != "" {
					thinkingBuf.WriteString(delta.Thinking)
					if onDelta != nil {
						if err := onDelta(StreamDelta{Thinking: delta.Thinking}); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, fmt.Errorf("Anthropic stream failed: %w", err)
	}

	var toolCalls []ToolCall
	for _, blk := range message.Content {
		if tu, ok := blk.AsAny().(anthropic.ToolUseBlock); ok {
			rawArgs := strings.TrimSpace(string(tu.Input))
			if rawArgs == "" || !json.Valid([]byte(rawArgs)) {
				rawArgs = "{}"
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:        tu.ID,
				Name:      tu.Name,
				Arguments: json.RawMessage(rawArgs),
			})
		}
	}

	return &AssistantTurn{
		Thinking:  thinkingBuf.String(),
		Text:      textBuf.String(),
		ToolCalls: toolCalls,
	}, nil
}

func (p *anthropicProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	page, err := p.client.Models.List(ctx, anthropic.ModelListParams{}, option.WithMaxRetries(0))
	if err != nil {
		return nil, fmt.Errorf("failed to query Anthropic models: %w", err)
	}

	out := make([]ModelInfo, 0, len(page.Data))
	for _, m := range page.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(m.DisplayName)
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
