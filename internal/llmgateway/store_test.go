package llmgateway_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms/fake"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/llmgateway"
)

type fakeModel struct {
	*fake.LLM
	config llmgateway.ModelConfig
}

func (fakeModel) Close() error { return nil }

func newStore(t *testing.T) (*llmgateway.Store, *[]llmgateway.ModelConfig) {
	t.Helper()
	var built []llmgateway.ModelConfig
	factory := func(_ context.Context, c llmgateway.ModelConfig) (llmgateway.Model, error) {
		built = append(built, c)
		return fakeModel{LLM: fake.NewFakeLLM([]string{"hi"}), config: c}, nil
	}
	s, err := llmgateway.NewStore(
		db_testutil.NewDB(t, llmgateway.Models()), encrypt.TestKey, factory,
	)
	require.NoError(t, err)
	return s, &built
}

func TestStoreConnectionLifecycle(t *testing.T) {
	orgA := syntax.DID("did:web:a.example.com")
	orgB := syntax.DID("did:web:b.example.com")
	s, built := newStore(t)

	conn, err := s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
	})
	require.NoError(t, err)
	require.True(t, conn.HasAPIKey)
	_, err = s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "local", Provider: llmgateway.ProviderOllama, Model: "llama3",
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	// Connections are scoped to their org.
	listed, err := s.List(t.Context(), orgA)
	require.NoError(t, err)
	require.Len(t, listed, 2)
	require.Equal(t, "gpt", listed[0].Name)
	require.True(t, listed[0].HasAPIKey)
	require.False(t, listed[1].HasAPIKey)
	listed, err = s.List(t.Context(), orgB)
	require.NoError(t, err)
	require.Empty(t, listed)
	_, err = s.Get(t.Context(), orgB, "gpt")
	require.ErrorIs(t, err, llmgateway.ErrConnectionNotFound)

	// The model is built with the stored key.
	_, err = s.Model(t.Context(), orgA, "gpt")
	require.NoError(t, err)
	require.Equal(t, llmgateway.ModelConfig{
		Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
	}, (*built)[0])

	// Updating changes the model and rotates the key; absent fields stay.
	newModel, newKey := "gpt-4.1", "sk-rotated"
	updated, err := s.Update(t.Context(), orgA, "gpt", llmgateway.ConnectionUpdate{
		Model: &newModel, APIKey: &newKey,
	})
	require.NoError(t, err)
	require.Equal(t, "gpt-4.1", updated.Model)
	_, err = s.Model(t.Context(), orgA, "gpt")
	require.NoError(t, err)
	require.Equal(t, "sk-rotated", (*built)[1].APIKey)

	// Clearing the key of a provider that needs one is refused.
	empty := ""
	_, err = s.Update(t.Context(), orgA, "gpt", llmgateway.ConnectionUpdate{APIKey: &empty})
	require.ErrorIs(t, err, llmgateway.ErrMissingAPIKey)

	require.NoError(t, s.Remove(t.Context(), orgA, "gpt"))
	_, err = s.Get(t.Context(), orgA, "gpt")
	require.ErrorIs(t, err, llmgateway.ErrConnectionNotFound)
	require.ErrorIs(t, s.Remove(t.Context(), orgA, "gpt"), llmgateway.ErrConnectionNotFound)
	// Re-adding under the same name doesn't resurrect the removed key.
	_, err = s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-new",
	})
	require.NoError(t, err)
	_, err = s.Model(t.Context(), orgA, "gpt")
	require.NoError(t, err)
	require.Equal(t, "sk-new", (*built)[2].APIKey)
}

func TestStoreAddValidation(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, _ := newStore(t)
	valid := llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "k",
	}
	_, err := s.Add(t.Context(), org, valid)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		mutate func(*llmgateway.NewConnection)
		want   error
	}{
		"duplicate name":   {func(c *llmgateway.NewConnection) {}, llmgateway.ErrNameTaken},
		"bad name":         {func(c *llmgateway.NewConnection) { c.Name = "a b" }, llmgateway.ErrInvalidName},
		"dot name":         {func(c *llmgateway.NewConnection) { c.Name = ".." }, llmgateway.ErrInvalidName},
		"unknown provider": {func(c *llmgateway.NewConnection) { c.Name = "x"; c.Provider = "nope" }, llmgateway.ErrInvalidProvider},
		"missing model":    {func(c *llmgateway.NewConnection) { c.Name = "x"; c.Model = " " }, llmgateway.ErrMissingModel},
		"bad base url":     {func(c *llmgateway.NewConnection) { c.Name = "x"; c.BaseURL = "ftp://x" }, llmgateway.ErrInvalidBaseURL},
		"missing key":      {func(c *llmgateway.NewConnection) { c.Name = "x"; c.APIKey = "" }, llmgateway.ErrMissingAPIKey},
		"ollama needs url": {func(c *llmgateway.NewConnection) { c.Name = "x"; c.Provider = llmgateway.ProviderOllama; c.APIKey = "" }, llmgateway.ErrInvalidBaseURL},
		"google takes no base url": {func(c *llmgateway.NewConnection) {
			c.Name = "x"
			c.Provider = llmgateway.ProviderGoogle
			c.BaseURL = "https://proxy.example.com"
		}, llmgateway.ErrBaseURLNotSupported},
		"ollama takes no key": {func(c *llmgateway.NewConnection) {
			c.Name = "x"
			c.Provider = llmgateway.ProviderOllama
			c.BaseURL = "http://h"
		}, llmgateway.ErrAPIKeyNotSupported},
	} {
		t.Run(name, func(t *testing.T) {
			c := valid
			tc.mutate(&c)
			_, err := s.Add(t.Context(), org, c)
			require.ErrorIs(t, err, tc.want)
			require.True(t, llmgateway.IsConfigError(err))
		})
	}
}

func TestNewStoreRejectsBadKey(t *testing.T) {
	_, err := llmgateway.NewStore(db_testutil.NewDB(t, llmgateway.Models()), []byte("short"), nil)
	require.Error(t, err)
}

func TestStoreKeepsAPIKeyEncrypted(t *testing.T) {
	db := db_testutil.NewDB(t, llmgateway.Models())
	s, err := llmgateway.NewStore(db, encrypt.TestKey, nil)
	require.NoError(t, err)
	org := syntax.DID("did:web:a.example.com")
	_, err = s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
	})
	require.NoError(t, err)
	var stored string
	require.NoError(t, db.Raw("SELECT api_key_enc FROM llm_connections").Scan(&stored).Error)
	require.NotEmpty(t, stored)
	require.NotContains(t, stored, "sk-secret")
}

func TestStoreUpdateValidation(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, _ := newStore(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "local", Provider: llmgateway.ProviderOllama, Model: "llama3",
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	blank, badURL, key := " ", "ftp://x", "k"
	_, err = s.Update(t.Context(), org, "local", llmgateway.ConnectionUpdate{Model: &blank})
	require.ErrorIs(t, err, llmgateway.ErrMissingModel)
	_, err = s.Update(t.Context(), org, "local", llmgateway.ConnectionUpdate{BaseURL: &badURL})
	require.ErrorIs(t, err, llmgateway.ErrInvalidBaseURL)
	_, err = s.Update(t.Context(), org, "local", llmgateway.ConnectionUpdate{APIKey: &key})
	require.ErrorIs(t, err, llmgateway.ErrAPIKeyNotSupported)
	_, err = s.Update(t.Context(), org, "nope", llmgateway.ConnectionUpdate{})
	require.ErrorIs(t, err, llmgateway.ErrConnectionNotFound)

	_, err = s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gemini", Provider: llmgateway.ProviderGoogle, Model: "gemini-2.5-pro", APIKey: "k",
	})
	require.NoError(t, err)
	proxy := "https://proxy.example.com"
	_, err = s.Update(t.Context(), org, "gemini", llmgateway.ConnectionUpdate{BaseURL: &proxy})
	require.ErrorIs(t, err, llmgateway.ErrBaseURLNotSupported)

	desc := "on-prem"
	updated, err := s.Update(
		t.Context(),
		org,
		"local",
		llmgateway.ConnectionUpdate{Description: &desc},
	)
	require.NoError(t, err)
	require.Equal(t, "on-prem", updated.Description)
	require.Equal(t, "llama3", updated.Model)
}

// A connection's API key is for the host it was stored with: moving the
// connection to another host must not send that key there.
func TestStoreUpdateBaseURLNeedsNewAPIKey(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, built := newStore(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o",
		BaseURL: "https://openrouter.ai/api/v1", APIKey: "sk-secret",
	})
	require.NoError(t, err)

	elsewhere := "https://elsewhere.example.com/v1"
	_, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{BaseURL: &elsewhere})
	require.ErrorIs(t, err, llmgateway.ErrBaseURLNeedsAPIKey)
	require.True(t, llmgateway.IsConfigError(err))
	conn, err := s.Get(t.Context(), org, "gpt")
	require.NoError(t, err)
	require.Equal(t, "https://openrouter.ai/api/v1", conn.BaseURL)

	// Sending the stored base URL back, as an editor's form does, changes
	// nothing and needs no key.
	same, desc := "https://openrouter.ai/api/v1", "router"
	conn, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		BaseURL: &same, Description: &desc,
	})
	require.NoError(t, err)
	require.Equal(t, "router", conn.Description)

	// With a key for the new host, the connection moves.
	newKey := "sk-elsewhere"
	conn, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		BaseURL: &elsewhere, APIKey: &newKey,
	})
	require.NoError(t, err)
	require.Equal(t, elsewhere, conn.BaseURL)
	_, err = s.Model(t.Context(), org, "gpt")
	require.NoError(t, err)
	require.Equal(t, llmgateway.ModelConfig{
		Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o",
		BaseURL: elsewhere, APIKey: "sk-elsewhere",
	}, (*built)[0])

	// A connection without a key has none to protect.
	_, err = s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "local", Provider: llmgateway.ProviderOllama, Model: "llama3",
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)
	moved := "http://ollama.example.com:11434"
	conn, err = s.Update(t.Context(), org, "local", llmgateway.ConnectionUpdate{BaseURL: &moved})
	require.NoError(t, err)
	require.Equal(t, moved, conn.BaseURL)
}
