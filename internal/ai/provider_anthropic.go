package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

const anthropicAPIVersion = "2023-06-01"

type anthropicProvider struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func (p *anthropicProvider) endpoint(path string) string {
	base := strings.TrimRight(p.baseURL, "/")
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		return base + strings.TrimPrefix(path, "/v1")
	}
	return base + path
}

func (p *anthropicProvider) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	msgs := make([]map[string]any, 0, len(req.Messages))

	// Anthropic requires consecutive tool_result blocks to be grouped in one user message.
	var pendingToolResults []map[string]any
	flushToolResults := func() {
		if len(pendingToolResults) == 0 {
			return
		}
		msgs = append(msgs, map[string]any{
			"role":    "user",
			"content": pendingToolResults,
		})
		pendingToolResults = nil
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			}
			if m.IsError {
				block["is_error"] = true
			}
			pendingToolResults = append(pendingToolResults, block)
		case "user":
			flushToolResults()
			msgs = append(msgs, map[string]any{
				"role":    "user",
				"content": m.Content,
			})
		case "assistant":
			flushToolResults()
			blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
			if m.Content != "" {
				blocks = append(blocks, map[string]any{
					"type": "text",
					"text": m.Content,
				})
			}
			for _, tc := range m.ToolCalls {
				var input any = map[string]any{}
				if len(tc.Arguments) > 0 && json.Valid(tc.Arguments) {
					var obj any
					if err := json.Unmarshal(tc.Arguments, &obj); err == nil && obj != nil {
						input = obj
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": input,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": ""})
			}
			msgs = append(msgs, map[string]any{
				"role":    "assistant",
				"content": blocks,
			})
		}
	}
	flushToolResults()

	payload := map[string]any{
		"model":      req.Model,
		"max_tokens": 4096,
		"messages":   msgs,
		"stream":     true,
	}
	if strings.TrimSpace(req.System) != "" {
		payload["system"] = req.System
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": normalizeToolSchema(t.InputSchema),
			})
		}
		payload["tools"] = tools
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal Anthropic request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint("/v1/messages"), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create Anthropic request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("Anthropic request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, fmt.Errorf("Anthropic returned HTTP %d: %s", resp.StatusCode, extractProviderError(errBody))
	}

	type accBlock struct {
		blockType string
		id        string
		name      string
		inputBuf  strings.Builder
		rawInput  json.RawMessage
	}

	var (
		textBuf     strings.Builder
		thinkingBuf strings.Builder
		blocks      = make(map[int]*accBlock)
		blockOrder  []int
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}

		var ev struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error,omitempty"`
			ContentBlock *struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block,omitempty"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta,omitempty"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "error":
			if ev.Error != nil && ev.Error.Message != "" {
				return nil, fmt.Errorf("Anthropic stream error: %s", ev.Error.Message)
			}
			return nil, fmt.Errorf("Anthropic stream error")
		case "content_block_start":
			if ev.ContentBlock == nil {
				continue
			}
			blk := &accBlock{
				blockType: ev.ContentBlock.Type,
				id:        ev.ContentBlock.ID,
				name:      ev.ContentBlock.Name,
				rawInput:  ev.ContentBlock.Input,
			}
			blocks[ev.Index] = blk
			blockOrder = append(blockOrder, ev.Index)
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					textBuf.WriteString(ev.Delta.Text)
					if onDelta != nil {
						if err := onDelta(StreamDelta{Text: ev.Delta.Text}); err != nil {
							return nil, err
						}
					}
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					thinkingBuf.WriteString(ev.Delta.Thinking)
					if onDelta != nil {
						if err := onDelta(StreamDelta{Thinking: ev.Delta.Thinking}); err != nil {
							return nil, err
						}
					}
				}
			case "input_json_delta":
				if blk, ok := blocks[ev.Index]; ok {
					blk.inputBuf.WriteString(ev.Delta.PartialJSON)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("Anthropic stream read failed: %w", err)
	}

	sort.Ints(blockOrder)
	var toolCalls []ToolCall
	for _, idx := range blockOrder {
		blk := blocks[idx]
		if blk.blockType != "tool_use" {
			continue
		}
		rawArgs := strings.TrimSpace(blk.inputBuf.String())
		if rawArgs == "" && len(blk.rawInput) > 0 {
			rawArgs = strings.TrimSpace(string(blk.rawInput))
		}
		if rawArgs == "" || !json.Valid([]byte(rawArgs)) {
			rawArgs = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:        blk.id,
			Name:      blk.name,
			Arguments: json.RawMessage(rawArgs),
		})
	}

	return &AssistantTurn{
		Thinking:  thinkingBuf.String(),
		Text:      textBuf.String(),
		ToolCalls: toolCalls,
	}, nil
}

func (p *anthropicProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint("/v1/models"), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create Anthropic models request: %w", err)
	}
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to query Anthropic models: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read Anthropic models response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Anthropic returned HTTP %d: %s", resp.StatusCode, extractProviderError(body))
	}

	var parsed struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("failed to decode Anthropic models response: %w", err)
	}

	out := make([]ModelInfo, 0, len(parsed.Data))
	for _, m := range parsed.Data {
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
