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

// ollamaProvider speaks Ollama's native /api/chat (NDJSON streaming) and /api/tags endpoints.
type ollamaProvider struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func newOllamaProvider(baseURL, apiKey string, httpClient *http.Client) *ollamaProvider {
	clean := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	// Normalize accidental /v1 suffix if a user copied an OpenAI-compat Ollama URL.
	clean = strings.TrimSuffix(clean, "/v1")
	return &ollamaProvider{
		baseURL:    clean,
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: httpClient,
	}
}

type ollamaChatRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Tools    []ollamaTool    `json:"tools,omitempty"`
	Stream   bool            `json:"stream"`
	Options  map[string]any  `json:"options,omitempty"`
}

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	Thinking  string           `json:"thinking,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
}

type ollamaTool struct {
	Type     string             `json:"type"`
	Function ollamaToolFunction `json:"function"`
}

type ollamaToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type ollamaToolCall struct {
	ID       string             `json:"id,omitempty"`
	Function ollamaToolCallFunc `json:"function"`
}

type ollamaToolCallFunc struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type ollamaChatChunk struct {
	Message *ollamaMessage `json:"message,omitempty"`
	Done    bool           `json:"done"`
	Error   string         `json:"error,omitempty"`
}

func (p *ollamaProvider) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	msgs := make([]ollamaMessage, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, ollamaMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			msgs = append(msgs, ollamaMessage{Role: "user", Content: m.Content})
		case "assistant":
			om := ollamaMessage{Role: "assistant", Content: m.Content}
			for _, tc := range m.ToolCalls {
				args := parseArgumentsMap(tc.Arguments)
				om.ToolCalls = append(om.ToolCalls, ollamaToolCall{
					ID: tc.ID,
					Function: ollamaToolCallFunc{
						Name:      tc.Name,
						Arguments: args,
					},
				})
			}
			msgs = append(msgs, om)
		case "tool":
			msgs = append(msgs, ollamaMessage{
				Role:     "tool",
				Content:  m.Content,
				ToolName: m.ToolName,
			})
		}
	}

	payload := ollamaChatRequest{
		Model:    req.Model,
		Messages: msgs,
		Stream:   true,
	}
	if req.MaxTokens > 0 {
		payload.Options = map[string]any{"num_predict": req.MaxTokens}
	}
	if len(req.Tools) > 0 {
		payload.Tools = make([]ollamaTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			payload.Tools = append(payload.Tools, ollamaTool{
				Type: "function",
				Function: ollamaToolFunction{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  normalizeToolSchema(t.InputSchema),
				},
			})
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode Ollama request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/chat", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create Ollama request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("Ollama request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("Ollama returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	var (
		textBuf     strings.Builder
		thinkingBuf strings.Builder
		parser      thinkParser
		toolCalls   []ToolCall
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

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var chunk ollamaChatChunk
		if err := json.Unmarshal(line, &chunk); err != nil {
			return nil, fmt.Errorf("failed to parse Ollama stream chunk: %w", err)
		}
		if chunk.Error != "" {
			return nil, fmt.Errorf("Ollama error: %s", chunk.Error)
		}
		if chunk.Message != nil {
			if chunk.Message.Thinking != "" {
				if err := emitThinking(chunk.Message.Thinking); err != nil {
					return nil, err
				}
			}
			if chunk.Message.Content != "" {
				thoughtPart, textPart := parser.Feed(chunk.Message.Content, false)
				if err := emitThinking(thoughtPart); err != nil {
					return nil, err
				}
				if err := emitText(textPart); err != nil {
					return nil, err
				}
			}
			for _, tc := range chunk.Message.ToolCalls {
				id := strings.TrimSpace(tc.ID)
				if id == "" {
					id = fmt.Sprintf("call_%d", len(toolCalls)+1)
				}
				rawArgs, err := json.Marshal(tc.Function.Arguments)
				if err != nil || len(rawArgs) == 0 || string(rawArgs) == "null" {
					rawArgs = []byte("{}")
				}
				toolCalls = append(toolCalls, ToolCall{
					ID:        id,
					Name:      tc.Function.Name,
					Arguments: json.RawMessage(rawArgs),
				})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("Ollama stream read failed: %w", err)
	}

	if remThink, remText := parser.Flush(); remThink != "" || remText != "" {
		if err := emitThinking(remThink); err != nil {
			return nil, err
		}
		if err := emitText(remText); err != nil {
			return nil, err
		}
	}

	return &AssistantTurn{
		Thinking:  thinkingBuf.String(),
		Text:      textBuf.String(),
		ToolCalls: toolCalls,
	}, nil
}

func (p *ollamaProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/api/tags", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create Ollama models request: %w", err)
	}
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to query Ollama models: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("Ollama returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	var parsed struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("failed to decode Ollama models response: %w", err)
	}

	seen := make(map[string]bool, len(parsed.Models))
	out := make([]ModelInfo, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		id := strings.TrimSpace(m.Name)
		if id == "" {
			id = strings.TrimSpace(m.Model)
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ModelInfo{ID: id, DisplayName: id})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out, nil
}
