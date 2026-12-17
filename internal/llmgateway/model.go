package llmgateway

import (
	"context"
	"fmt"
	"net/http"

	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/anthropic"
	"github.com/tmc/langchaingo/llms/googleai"
	"github.com/tmc/langchaingo/llms/ollama"
	"github.com/tmc/langchaingo/llms/openai"
)

// openAIBaseURL is OpenAI's own API, for openai connections without a base
// URL. It's passed explicitly so langchaingo never falls back to pear's own
// OPENAI_BASE_URL environment variable.
const openAIBaseURL = "https://api.openai.com/v1"

// Model is a connection's model, called through langchaingo's unified API.
// Some providers hold connections open, so the caller must Close it once done.
type Model interface {
	llms.Model
	Close() error
}

// ModelConfig is everything needed to call a connection's model.
type ModelConfig struct {
	Provider Provider
	Model    string
	// BaseURL is empty for the provider's default.
	BaseURL string
	// Client is the HTTP client the model calls its provider over. It
	// authenticates the request itself, so the model is given no key.
	Client *http.Client
}

// ModelFactory builds the model a connection calls.
type ModelFactory func(ctx context.Context, config ModelConfig) (Model, error)

// noClose adapts an llms.Model that holds nothing open to [Model].
type noClose struct{ llms.Model }

func (noClose) Close() error { return nil }

// NewModelFactory returns a ModelFactory that calls providers through
// langchaingo over each config's Client. Every URL comes from the
// connection, and keys are placeholders: langchaingo would otherwise fall back
// to pear's own environment (OPENAI_API_KEY and the like), so each is passed
// explicitly.
func NewModelFactory() ModelFactory {
	return func(ctx context.Context, config ModelConfig) (Model, error) {
		spec, ok := providers[config.Provider]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidProvider, config.Provider)
		}
		m, err := spec.newModel(ctx, config)
		if err != nil {
			return nil, fmt.Errorf("new %s model: %w", config.Provider, err)
		}
		return m, nil
	}
}

func newOpenAIModel(_ context.Context, config ModelConfig) (Model, error) {
	baseURL := config.BaseURL
	if baseURL == "" {
		baseURL = openAIBaseURL
	}
	m, err := openai.New(
		openai.WithToken(placeholderAPIKey),
		openai.WithModel(config.Model),
		openai.WithBaseURL(baseURL),
		openai.WithHTTPClient(config.Client),
	)
	if err != nil {
		return nil, err
	}
	return noClose{m}, nil
}

func newAnthropicModel(_ context.Context, config ModelConfig) (Model, error) {
	opts := []anthropic.Option{
		anthropic.WithToken(placeholderAPIKey),
		anthropic.WithModel(config.Model),
		anthropic.WithHTTPClient(config.Client),
	}
	if config.BaseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(config.BaseURL))
	}
	m, err := anthropic.New(opts...)
	if err != nil {
		return nil, err
	}
	return noClose{m}, nil
}

func newGoogleModel(ctx context.Context, config ModelConfig) (Model, error) {
	// googleai has no base URL option: it always calls Google's API.
	return googleai.New(
		ctx,
		googleai.WithAPIKey(placeholderAPIKey),
		googleai.WithDefaultModel(config.Model),
		googleai.WithHTTPClient(config.Client),
	)
}

func newOllamaModel(_ context.Context, config ModelConfig) (Model, error) {
	m, err := ollama.New(
		ollama.WithModel(config.Model),
		ollama.WithServerURL(config.BaseURL),
		ollama.WithHTTPClient(config.Client),
	)
	if err != nil {
		return nil, err
	}
	return noClose{m}, nil
}
