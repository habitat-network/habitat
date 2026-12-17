package llmgateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/fake"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/anthropic"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/ollama"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/httpx"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/llmgateway"
)

var (
	admin  = syntax.DID("did:plc:admin")
	member = syntax.DID("did:plc:member")
)

type fakeModel struct {
	*fake.LLM
	config llmgateway.ModelConfig
}

func (fakeModel) Close() error { return nil }

// testStore is a Store over a real credential store.
type testStore struct {
	*llmgateway.Store
	db    *gorm.DB
	creds *credentials.Store
}

// newStoreWith returns a Store whose credential store calls private hosts
// with private, and whose models are built by factory.
func newStoreWith(
	t *testing.T,
	private *http.Client,
	factory llmgateway.ModelFactory,
) testStore {
	t.Helper()
	db := db_testutil.NewDB(t, append(llmgateway.Models(), credentials.Models()...))
	reg, err := credentials.NewRegistry(
		openai.New(), anthropic.New(), google.New(), ollama.New(),
	)
	require.NoError(t, err)
	creds, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg,
		credentials.WithHTTPClients(httpx.NewPublicClient(), private),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	s, err := llmgateway.NewStore(db, creds, factory)
	require.NoError(t, err)
	return testStore{Store: s, db: db, creds: creds}
}

// newStore returns a Store whose models are fakes, and the configs they were
// built with.
func newStore(t *testing.T) (testStore, *[]llmgateway.ModelConfig) {
	t.Helper()
	var built []llmgateway.ModelConfig
	factory := func(_ context.Context, c llmgateway.ModelConfig) (llmgateway.Model, error) {
		built = append(built, c)
		return fakeModel{LLM: fake.NewFakeLLM([]string{"hi"}), config: c}, nil
	}
	return newStoreWith(t, http.DefaultClient, factory), &built
}

// newHTTPStore returns a Store whose models call their connections' hosts
// for real, over the credential store, which may reach private hosts.
func newHTTPStore(t *testing.T) testStore {
	t.Helper()
	return newStoreWith(t, http.DefaultClient, llmgateway.NewModelFactory())
}

// upstream is an OpenAI-compatible server that records the requests it gets.
type upstream struct {
	*httptest.Server
	auth     atomic.Value // the last request's Authorization header
	requests atomic.Int64
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.requests.Add(1)
		u.auth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"},`+
			`"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) lastAuth() string {
	v, _ := u.auth.Load().(string)
	return v
}

// chat calls conn through s as member.
func chat(t *testing.T, s testStore, org syntax.DID, name llmgateway.ConnectionID) error {
	t.Helper()
	model, err := s.Model(t.Context(), org, member, name)
	require.NoError(t, err)
	defer func() { require.NoError(t, model.Close()) }()
	_, err = model.GenerateContent(t.Context(), []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeHuman, "hi"),
	})
	return err
}

func TestStoreConnectionLifecycle(t *testing.T) {
	orgA := syntax.DID("did:web:a.example.com")
	orgB := syntax.DID("did:web:b.example.com")
	s, built := newStore(t)

	conn, err := s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
		Actor: admin,
	})
	require.NoError(t, err)
	require.True(t, conn.HasAPIKey)
	local, err := s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "local", Provider: llmgateway.ProviderOllama, Model: "llama3",
		BaseURL: "http://localhost:11434", Actor: admin,
	})
	require.NoError(t, err)
	require.False(t, local.HasAPIKey)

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
	_, err = s.Model(t.Context(), orgB, member, "gpt")
	require.ErrorIs(t, err, llmgateway.ErrConnectionNotFound)

	// The model is built without the key: it calls over the credential store.
	_, err = s.Model(t.Context(), orgA, member, "gpt")
	require.NoError(t, err)
	got := (*built)[0]
	require.NotNil(t, got.Client)
	require.Equal(t, llmgateway.ProviderOpenAI, got.Provider)
	require.Equal(t, "gpt-4o", got.Model)

	// Updating changes the model and rotates the key; absent fields stay.
	newModel, newKey := "gpt-4.1", "sk-rotated"
	updated, err := s.Update(t.Context(), orgA, "gpt", llmgateway.ConnectionUpdate{
		Model: &newModel, APIKey: &newKey, Actor: admin,
	})
	require.NoError(t, err)
	require.Equal(t, "gpt-4.1", updated.Model)
	require.True(t, updated.HasAPIKey)

	// Clearing the key of a provider that needs one is refused.
	empty := ""
	_, err = s.Update(t.Context(), orgA, "gpt", llmgateway.ConnectionUpdate{APIKey: &empty})
	require.ErrorIs(t, err, llmgateway.ErrMissingAPIKey)

	require.NoError(t, s.Remove(t.Context(), orgA, "gpt", admin))
	_, err = s.Get(t.Context(), orgA, "gpt")
	require.ErrorIs(t, err, llmgateway.ErrConnectionNotFound)
	require.ErrorIs(t, s.Remove(t.Context(), orgA, "gpt", admin), llmgateway.ErrConnectionNotFound)
	// Re-adding under the same name works: the removed credential is gone.
	_, err = s.Add(t.Context(), orgA, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-new",
		Actor: admin,
	})
	require.NoError(t, err)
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

func TestNewStoreRequiresCredentialStore(t *testing.T) {
	_, err := llmgateway.NewStore(db_testutil.NewDB(t, llmgateway.Models()), nil, nil)
	require.Error(t, err)
}

func TestStoreKeepsAPIKeyInCredentialStore(t *testing.T) {
	s, _ := newStore(t)
	org := syntax.DID("did:web:a.example.com")
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
		Actor: admin,
	})
	require.NoError(t, err)

	var row struct{ APIKeyEnc, CredentialID string }
	require.NoError(t, s.db.Raw("SELECT api_key_enc, credential_id FROM llm_connections").
		Scan(&row).Error)
	require.Empty(t, row.APIKeyEnc)
	require.NotEmpty(t, row.CredentialID)

	cred, err := s.creds.GetConnection(t.Context(), org, credentials.ConnectionID(row.CredentialID))
	require.NoError(t, err)
	require.Equal(t, "llm:gpt", cred.Name)
	require.Empty(t, cred.Member)
	grants, err := s.creds.ListGrants(t.Context(), org, cred.ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, credentials.ConsumerLLMGateway, grants[0].Consumer)
	require.Equal(t, []credentials.Action{credentials.ActionProxy}, grants[0].Actions)
}

// The model authenticates with the connection's key, applied by the
// credential store, and not with the placeholder langchaingo is given.
func TestStoreModelSendsKeyThroughCredentialStore(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	up := newUpstream(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
		BaseURL: up.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)

	require.NoError(t, chat(t, s, org, "gpt"))
	require.EqualValues(t, 1, up.requests.Load())
	require.Equal(t, "Bearer sk-secret", up.lastAuth())
}

// A Google model's request reaches Google with x-goog-api-key and without the
// key query parameter langchaingo authenticates with.
func TestStoreGoogleModelSendsKeyHeaderOnly(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	var got *http.Request
	private := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}`)),
			Request: r,
		}, nil
	})}
	s := newStoreWith(t, private, llmgateway.NewModelFactory())
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gemini", Provider: llmgateway.ProviderGoogle, Model: "gemini-2.5-pro",
		APIKey: "g-secret", Actor: admin,
	})
	require.NoError(t, err)

	require.NoError(t, chat(t, s, org, "gemini"))
	require.NotNil(t, got)
	require.Equal(t, "generativelanguage.googleapis.com", got.URL.Hostname())
	require.Equal(t, "g-secret", got.Header.Get("x-goog-api-key"))
	require.False(t, got.URL.Query().Has("key"), got.URL.String())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStoreUpdateKeyTakesEffect(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	up := newUpstream(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-old",
		BaseURL: up.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)
	require.NoError(t, chat(t, s, org, "gpt"))
	require.Equal(t, "Bearer sk-old", up.lastAuth())

	newKey := "sk-new"
	_, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		APIKey: &newKey, Actor: admin,
	})
	require.NoError(t, err)
	require.NoError(t, chat(t, s, org, "gpt"))
	require.Equal(t, "Bearer sk-new", up.lastAuth())

	// Still one credential, still granted.
	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	grants, err := s.creds.ListGrants(t.Context(), org, conns[0].ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
}

// Moving a connection to another host replaces its credential: the old key
// is deleted, and the new one is granted and used.
func TestStoreUpdateBaseURLReplacesCredential(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	first, second := newUpstream(t), newUpstream(t)
	// Distinct hosts, as a credential is for a host, not a port.
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-first",
		BaseURL: first.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)
	var oldID string
	require.NoError(t, s.db.Raw("SELECT credential_id FROM llm_connections").Scan(&oldID).Error)

	moved := strings.Replace(second.URL, "127.0.0.1", "localhost", 1) + "/v1"
	newKey := "sk-second"
	conn, err := s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		BaseURL: &moved, APIKey: &newKey, Actor: admin,
	})
	require.NoError(t, err)
	require.Equal(t, moved, conn.BaseURL)

	_, err = s.creds.GetConnection(t.Context(), org, credentials.ConnectionID(oldID))
	require.ErrorIs(t, err, credentials.ErrNotFound)
	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.Equal(t, "llm:gpt", conns[0].Name)
	grants, err := s.creds.ListGrants(t.Context(), org, conns[0].ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, credentials.ConsumerLLMGateway, grants[0].Consumer)

	require.NoError(t, chat(t, s, org, "gpt"))
	require.Equal(t, "Bearer sk-second", second.lastAuth())
	require.Zero(t, first.requests.Load())
}

func TestStoreRemoveDeletesCredential(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, _ := newStore(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
		Actor: admin,
	})
	require.NoError(t, err)
	var credID string
	require.NoError(t, s.db.Raw("SELECT credential_id FROM llm_connections").Scan(&credID).Error)

	require.NoError(t, s.Remove(t.Context(), org, "gpt", admin))

	_, err = s.creds.GetConnection(t.Context(), org, credentials.ConnectionID(credID))
	require.ErrorIs(t, err, credentials.ErrNotFound)
	var grants int64
	require.NoError(t, s.db.Raw("SELECT COUNT(*) FROM credential_grants").Scan(&grants).Error)
	require.Zero(t, grants)
}

// A connection whose name another already holds is refused, and leaves no
// credential behind.
func TestStoreAddDuplicateLeavesNoCredential(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, _ := newStore(t)
	c := llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "k",
		Actor: admin,
	}
	_, err := s.Add(t.Context(), org, c)
	require.NoError(t, err)
	_, err = s.Add(t.Context(), org, c)
	require.ErrorIs(t, err, llmgateway.ErrNameTaken)
	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
}

// With the credential store's private client refusing non-public addresses
// (pear without --allow_private_nets), a model does not call a base URL at
// one, and the key never leaves.
func TestStoreModelRefusesPrivateAddress(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newStoreWith(t, httpx.NewPublicClient(), llmgateway.NewModelFactory())
	up := newUpstream(t)
	for _, c := range []llmgateway.NewConnection{
		{Name: "o", Provider: llmgateway.ProviderOpenAI, APIKey: "k", BaseURL: up.URL},
		{Name: "a", Provider: llmgateway.ProviderAnthropic, APIKey: "k", BaseURL: up.URL},
		{Name: "l", Provider: llmgateway.ProviderOllama, BaseURL: up.URL},
	} {
		c.Model, c.Actor = "m", admin
		_, err := s.Add(t.Context(), org, c)
		require.NoError(t, err)
		// langchaingo doesn't keep the dial error in every provider's chain;
		// the server seeing no request is the proof.
		require.Error(t, chat(t, s, org, llmgateway.ConnectionID(c.Name)))
	}
	require.Zero(t, up.requests.Load())
}

// A redirect from the connection's host is not followed, so the key is not
// sent wherever the upstream points.
func TestStoreModelDoesNotFollowRedirects(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	elsewhere := newUpstream(t)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-secret",
		BaseURL: redirector.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)

	require.Error(t, chat(t, s, org, "gpt"))
	require.Zero(t, elsewhere.requests.Load())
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
	_, err = s.Model(t.Context(), org, member, "gpt")
	require.NoError(t, err)
	require.Equal(t, elsewhere, (*built)[0].BaseURL)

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

// Credentials are stored under the provider's domain, while the llm
// connection keeps reporting the lexicon's provider value.
func TestStoreCredentialProviderUsesDomainIDs(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s, _ := newStore(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-real",
		Actor: admin,
	})
	require.NoError(t, err)

	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.Equal(t, credentials.ProviderID("openai.com"), conns[0].Provider)

	llmConns, err := s.List(t.Context(), org)
	require.NoError(t, err)
	require.Len(t, llmConns, 1)
	require.Equal(t, llmgateway.ProviderOpenAI, llmConns[0].Provider)
	require.Equal(t, llmgateway.Provider("openai"), llmConns[0].Provider)
}

// A credential left behind by a failed Add must not make every retry fail
// with ErrNameTaken. Other orgs' credentials and members' are left alone.
func TestStoreAddReplacesOrphanedCredential(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	other := syntax.DID("did:web:b.example.com")
	s, _ := newStore(t)
	orphan := func(o, m syntax.DID) credentials.ConnectionID {
		t.Helper()
		c, err := s.creds.ConnectWithForm(t.Context(), credentials.ConnectInput{
			Org: o, Member: m, Provider: openai.ID, Name: "llm:gpt",
		}, map[string]string{"apiKey": "sk-orphan"})
		require.NoError(t, err)
		return c.ID
	}
	stale := orphan(org, "")
	otherOrgs := orphan(other, "")
	memberOwned := orphan(org, member)

	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-real",
		Actor: admin,
	})
	require.NoError(t, err)

	_, err = s.creds.GetConnection(t.Context(), org, stale)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	_, err = s.creds.GetConnection(t.Context(), other, otherOrgs)
	require.NoError(t, err)
	_, err = s.creds.GetConnection(t.Context(), org, memberOwned)
	require.NoError(t, err)
}

// An update that failed after replacing the credential leaves the row naming
// a deleted one and an unreferenced credential of its name; a retry succeeds.
func TestStoreUpdateBaseURLRetriesAfterPartialFailure(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-first",
		BaseURL: "https://one.example.com/v1", Actor: admin,
	})
	require.NoError(t, err)
	var oldID string
	require.NoError(t, s.db.Raw("SELECT credential_id FROM llm_connections").Scan(&oldID).Error)
	require.NoError(t, s.creds.DeleteConnection(
		t.Context(), org, credentials.ConnectionID(oldID), admin))
	_, err = s.creds.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: org, Provider: openai.ID, Name: "llm:gpt",
	}, map[string]string{"apiKey": "sk-unreferenced"})
	require.NoError(t, err)

	moved, key := "https://two.example.com/v1", "sk-second"
	_, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		BaseURL: &moved, APIKey: &key, Actor: admin,
	})
	require.NoError(t, err)
	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	var credID string
	require.NoError(t, s.db.Raw("SELECT credential_id FROM llm_connections").Scan(&credID).Error)
	require.Equal(t, string(conns[0].ID), credID)
}

// A bad key surfaces as the provider's own error, which the chat completions
// handler answers as 502 upstream_error, not as a server error.
func TestStoreModelSurfacesProviderError(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided",`+
			`"type":"invalid_request_error","code":"invalid_api_key"}}`)
	}))
	defer server.Close()
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-bad",
		BaseURL: server.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)

	err = chat(t, s, org, "gpt")
	require.ErrorContains(t, err, "Incorrect API key provided")
}

// A connection whose credential was deleted behind its back gets a new one
// when its key is replaced.
func TestStoreUpdateKeyReplacesMissingCredential(t *testing.T) {
	org := syntax.DID("did:web:a.example.com")
	s := newHTTPStore(t)
	up := newUpstream(t)
	_, err := s.Add(t.Context(), org, llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "sk-old",
		BaseURL: up.URL + "/v1", Actor: admin,
	})
	require.NoError(t, err)
	var credID string
	require.NoError(t, s.db.Raw("SELECT credential_id FROM llm_connections").Scan(&credID).Error)
	require.NoError(t, s.creds.DeleteConnection(
		t.Context(), org, credentials.ConnectionID(credID), admin,
	))

	newKey := "sk-new"
	_, err = s.Update(t.Context(), org, "gpt", llmgateway.ConnectionUpdate{
		APIKey: &newKey, Actor: admin,
	})
	require.NoError(t, err)
	require.NoError(t, chat(t, s, org, "gpt"))
	require.Equal(t, "Bearer sk-new", up.lastAuth())

	conns, err := s.creds.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	grants, err := s.creds.ListGrants(t.Context(), org, conns[0].ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
}
