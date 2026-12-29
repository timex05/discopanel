package ai

import (
	"context"
	"net/http"
	"strings"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// geminiProvider connects to Google Gemini's OpenAI-compatible API as a first-class adapter,
// explicitly requesting thought summaries and preserving thought_signature across tool turns.
type geminiProvider struct {
	client openai.Client
}

func newGeminiProvider(baseURL, apiKey string, httpClient *http.Client) *geminiProvider {
	opts := []option.RequestOption{
		option.WithBaseURL(strings.TrimRight(baseURL, "/") + "/"),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	} else {
		opts = append(opts, option.WithAPIKey(""), option.WithHeaderDel("Authorization"))
	}
	return &geminiProvider{
		client: openai.NewClient(opts...),
	}
}

func (p *geminiProvider) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta) error) (*AssistantTurn, error) {
	reqOpts := []option.RequestOption{
		option.WithJSONSet("extra_body.google.thinking_config.include_thoughts", true),
	}
	return streamOpenAICompat(ctx, p.client, req, reqOpts, true, onDelta)
}

func (p *geminiProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return listOpenAICompatModels(ctx, p.client)
}
