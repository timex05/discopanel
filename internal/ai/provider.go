package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/discohaus/discopanel/internal/netguard"
)

// ToolDef describes a single tool exposed to the LLM.
type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// ToolCall represents a tool invocation emitted by the assistant.
type ToolCall struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Arguments    json.RawMessage `json:"arguments"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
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
	System    string
	Messages  []Message
	Tools     []ToolDef
	Model     string
	MaxTokens int
}

// Provider abstracts streaming chat completions and model discovery across LLM APIs.
type Provider interface {
	StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error)
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// newSharedGuardedTransport builds one reusable netguard transport for DiscoAI outbound traffic.
func newSharedGuardedTransport() http.RoundTripper {
	return netguard.NewTransport(true)
}

// newGuardedHTTPClient returns an http.Client sharing transport, blocking redirects, and applying netguard dial policy.
func newGuardedHTTPClient(transport http.RoundTripper, allowPrivate bool) *http.Client {
	if transport == nil {
		transport = newSharedGuardedTransport()
	}
	return &http.Client{
		Timeout: 0, // Streaming requests rely on context & idle timeouts
		Transport: &policyRoundTripper{
			base:         transport,
			allowPrivate: allowPrivate,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type policyRoundTripper struct {
	base         http.RoundTripper
	allowPrivate bool
}

func (rt *policyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := netguard.WithLoopback(req.Context(), rt.allowPrivate)
	ctx = netguard.WithPrivate(ctx, rt.allowPrivate)
	resp, err := rt.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		if errors.Is(err, netguard.ErrBlockedAddress) && !rt.allowPrivate {
			return nil, ErrPrivateEndpointBlocked
		}
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
		resp.Body.Close()
		return nil, fmt.Errorf("provider endpoint returned HTTP %d redirect, which is blocked for security", resp.StatusCode)
	}
	return resp, nil
}

// NewProvider constructs an explicit provider adapter for cfg using httpClient (or a guarded default client).
func NewProvider(cfg Settings, httpClient *http.Client) (Provider, error) {
	if _, err := ValidateEndpoint(cfg.BaseURL, cfg.AllowPrivateEndpoints); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = newGuardedHTTPClient(nil, cfg.AllowPrivateEndpoints)
	}

	switch cfg.Provider {
	case ProviderOpenAI:
		return newOpenAIProvider(cfg.BaseURL, cfg.APIKey, httpClient), nil
	case ProviderGemini:
		return newGeminiProvider(cfg.BaseURL, cfg.APIKey, httpClient), nil
	case ProviderAnthropic:
		return newAnthropicProvider(cfg.BaseURL, cfg.APIKey, httpClient), nil
	case ProviderOllama:
		return newOllamaProvider(cfg.BaseURL, cfg.APIKey, httpClient), nil
	default:
		return nil, fmt.Errorf("unsupported AI provider %q", cfg.Provider)
	}
}

// streamWithGuardrails runs provider.StreamChat with a stream idle timeout and at most one
// pre-stream retry on transient errors before any delta has been emitted.
func streamWithGuardrails(
	ctx context.Context,
	provider Provider,
	req ChatRequest,
	idleTimeout time.Duration,
	onDelta func(StreamDelta) error,
) (*AssistantTurn, error) {
	if idleTimeout <= 0 {
		idleTimeout = DefaultStreamIdleTimeout
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		emitted := false
		turn, err := streamWithIdleTimeout(ctx, provider, req, idleTimeout, func(d StreamDelta) error {
			if d.Text != "" || d.Thinking != "" {
				emitted = true
			}
			if onDelta != nil {
				return onDelta(d)
			}
			return nil
		})
		if err == nil {
			return turn, nil
		}
		lastErr = err
		if emitted || attempt > 0 || ctx.Err() != nil || !isRetryablePreStreamError(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(600 * time.Millisecond):
		}
	}
	return nil, lastErr
}

func streamWithIdleTimeout(
	ctx context.Context,
	provider Provider,
	req ChatRequest,
	idleTimeout time.Duration,
	onDelta func(StreamDelta) error,
) (*AssistantTurn, error) {
	streamCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		mu       sync.Mutex
		timer    *time.Timer
		timedOut bool
	)
	timer = time.AfterFunc(idleTimeout, func() {
		mu.Lock()
		timedOut = true
		mu.Unlock()
		cancel(fmt.Errorf("provider stream timed out after %s without data", idleTimeout))
	})
	defer timer.Stop()

	resetIdle := func() {
		mu.Lock()
		if !timedOut {
			timer.Reset(idleTimeout)
		}
		mu.Unlock()
	}

	turn, err := provider.StreamChat(streamCtx, req, func(d StreamDelta) error {
		resetIdle()
		if onDelta != nil {
			return onDelta(d)
		}
		return nil
	})
	if err != nil {
		if cause := context.Cause(streamCtx); cause != nil && ctx.Err() == nil {
			return nil, cause
		}
		return nil, err
	}
	return turn, nil
}

func isRetryablePreStreamError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, netguard.ErrBlockedAddress) || errors.Is(err, ErrPrivateEndpointBlocked) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, code := range []string{"429", "500", "502", "503", "504", "rate limit", "overloaded", "connection reset", "broken pipe"} {
		if strings.Contains(msg, code) {
			return true
		}
	}
	return false
}
