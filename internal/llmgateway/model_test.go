package llmgateway_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/llmgateway"
)

// With the client pear gives it by default, a model does not call a base URL
// at a non-public address.
func TestNewModelFactoryPublicClientRefusesPrivateAddress(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	factory := llmgateway.NewModelFactory(httpx.NewPublicClient())

	for _, config := range []llmgateway.ModelConfig{
		{Provider: llmgateway.ProviderOpenAI, Model: "m", APIKey: "k", BaseURL: server.URL},
		{Provider: llmgateway.ProviderAnthropic, Model: "m", APIKey: "k", BaseURL: server.URL},
		{Provider: llmgateway.ProviderOllama, Model: "m", BaseURL: server.URL},
	} {
		t.Run(string(config.Provider), func(t *testing.T) {
			model, err := factory(t.Context(), config)
			require.NoError(t, err)
			_, err = model.GenerateContent(t.Context(), []llms.MessageContent{
				llms.TextParts(llms.ChatMessageTypeHuman, "hi"),
			})
			// langchaingo doesn't keep the dial error in every provider's
			// chain; the server seeing no request is the proof.
			require.Error(t, err)
			require.NoError(t, model.Close())
		})
	}
	require.Zero(t, requests.Load())
}

func TestNewModelFactoryBuildsEachProvider(t *testing.T) {
	factory := llmgateway.NewModelFactory(http.DefaultClient)

	for _, config := range []llmgateway.ModelConfig{
		{Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "k"},
		{
			Provider: llmgateway.ProviderOpenAI, Model: "m", APIKey: "k",
			BaseURL: "https://openrouter.ai/api/v1",
		},
		{Provider: llmgateway.ProviderAnthropic, Model: "claude", APIKey: "k"},
		{
			Provider: llmgateway.ProviderAnthropic, Model: "claude", APIKey: "k",
			BaseURL: "https://proxy.example.com",
		},
		{Provider: llmgateway.ProviderGoogle, Model: "gemini", APIKey: "k"},
		{Provider: llmgateway.ProviderOllama, Model: "llama3", BaseURL: "http://localhost:11434"},
	} {
		t.Run(string(config.Provider), func(t *testing.T) {
			model, err := factory(t.Context(), config)
			require.NoError(t, err)
			require.NoError(t, model.Close())
		})
	}
}

func TestNewModelFactoryRejectsUnknownProvider(t *testing.T) {
	_, err := llmgateway.NewModelFactory(http.DefaultClient)(
		t.Context(), llmgateway.ModelConfig{Provider: "nope", Model: "m"},
	)
	require.ErrorIs(t, err, llmgateway.ErrInvalidProvider)
}
