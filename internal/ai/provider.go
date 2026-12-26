package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ToolDef describes a single tool exposed to the LLM.
type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// ToolCall represents a tool invocation emitted by the assistant.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Message represents a single conversation turn in provider-neutral format.
type Message struct {
	Role       string     `json:"role"` // "user", "assistant", "tool"
	Content    string     `json:"content,omitempty"`
	Thinking   string     `json:"thinking,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	IsError    bool       `json:"is_error,omitempty"`
}

// StreamDelta represents one incremental chunk emitted by a provider stream.
type StreamDelta struct {
	Thinking string
	Text     string
}

// AssistantTurn is the completed assistant response for one LLM iteration.
type AssistantTurn struct {
	Thinking  string
	Text      string
	ToolCalls []ToolCall
}

// ModelInfo describes a model returned by a provider's model listing endpoint.
type ModelInfo struct {
	ID          string
	DisplayName string
}

// ChatRequest holds inputs to a single streaming LLM turn.
type ChatRequest struct {
	System   string
	Messages []Message
	Tools    []ToolDef
	Model    string
}

// Provider abstracts streaming chat completions and model discovery across LLM APIs.
type Provider interface {
	StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error)
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// NewProvider constructs an OpenAI-compatible or Anthropic provider for cfg.
func NewProvider(cfg Settings, httpClient *http.Client) (Provider, error) {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 0, // Streaming requests rely on context cancellation
			Transport: &http.Transport{
				ResponseHeaderTimeout: 90 * time.Second,
			},
		}
	}

	switch cfg.Provider {
	case ProviderOpenAI:
		return &openAIProvider{
			baseURL: cfg.BaseURL,
			apiKey:  cfg.APIKey,
			client:  httpClient,
		}, nil
	case ProviderAnthropic:
		return &anthropicProvider{
			baseURL: cfg.BaseURL,
			apiKey:  cfg.APIKey,
			client:  httpClient,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported AI provider %q", cfg.Provider)
	}
}
