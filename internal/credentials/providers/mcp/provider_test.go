package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/fxamacker/cbor/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	mcpprovider "github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
)

const (
	org         = syntax.DID("did:web:org.example.com")
	member      = syntax.DID("did:plc:member")
	redirectURI = "https://pear.example.com/callback"
)

// members says every DID is a member of every org.
type members struct{}

func (members) IsMember(context.Context, syntax.DID, syntax.DID) (bool, error) { return true, nil }

type fixture struct {
	store *credentials.Store
	srv   *mcpgatewaytest.Server
	integ credentials.Integration
}

// setup builds a real store with the mcp provider and an integration for a
// fake OAuth-protected MCP server. mutate may change the integration before
// it is stored.
func setup(
	t *testing.T,
	mutate func(*credentials.NewIntegration),
	opts ...mcpgatewaytest.Option,
) fixture {
	t.Helper()
	srv := mcpgatewaytest.New(t, opts...)
	ep, client, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, srv.URL, redirectURI, nil)
	require.NoError(t, err)

	reg, err := credentials.NewRegistry(mcpprovider.New())
	require.NoError(t, err)
	store, err := credentials.NewStore(
		testutil.NewDB(t, credentials.Models()),
		encrypt.TestSealer(t),
		kvtestutil.NewEncrypted(t),
		reg,
		credentials.WithHTTPClients(http.DefaultClient, http.DefaultClient),
		credentials.WithMembership(members{}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	ni := credentials.NewIntegration{
		Provider: mcpprovider.ID,
		Name:     "server",
		ClientID: client.ID,
		Scopes:   ep.Scopes,
		Config:   ep.Config(),
		Actor:    member,
	}
	if client.Secret != "" {
		secret, err := cbor.Marshal(map[string]string{"client_secret": client.Secret})
		require.NoError(t, err)
		ni.Secret = secret
	}
	if mutate != nil {
		mutate(&ni)
	}
	integ, err := store.PutIntegration(t.Context(), org, ni)
	require.NoError(t, err)
	return fixture{store: store, srv: srv, integ: integ}
}

func (f fixture) connectInput() credentials.ConnectInput {
	return credentials.ConnectInput{
		Org: org, Member: member, Provider: mcpprovider.ID, Integration: f.integ.ID,
		Name: "me", Params: credentials.Params{"url": f.srv.URL}, Actor: member,
	}
}

// start begins a member's flow and returns the callback the server redirects
// the browser back with.
func (f fixture) start(t *testing.T) url.Values {
	t.Helper()
	authURL, err := f.store.StartConnection(t.Context(), f.connectInput(), redirectURI)
	require.NoError(t, err)
	return f.srv.Authorize(t, authURL)
}

func (f fixture) connect(t *testing.T) credentials.Connection {
	t.Helper()
	cb := f.start(t)
	conn, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), cb)
	require.NoError(t, err)
	return conn
}

func (f fixture) client(t *testing.T, id credentials.ConnectionID) *http.Client {
	t.Helper()
	rt, err := f.store.Transport(t.Context(), credentials.Use{
		Org: org, Connection: id, Consumer: credentials.ConsumerMCPGateway, Actor: member,
	})
	require.NoError(t, err)
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// probe sends a request to the server through c and returns its status.
func (f fixture) probe(t *testing.T, c *http.Client) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.srv.URL, http.NoBody)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestMCPProviderConnectAndProxy(t *testing.T) {
	f := setup(t, nil)
	conn := f.connect(t)
	require.Equal(t, credentials.StatusActive, conn.Status)
	require.False(t, conn.ExpiresAt.IsZero())

	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(
		t.Context(),
		&mcp.StreamableClientTransport{
			Endpoint:   f.srv.URL,
			HTTPClient: f.client(t, conn.ID),
		},
		nil,
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      mcpgatewaytest.ToolName,
		Arguments: map[string]any{"text": "hello"},
	})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Equal(t, "hello", text.Text)
}

func TestMCPProviderRejectsWrongIssuer(t *testing.T) {
	f := setup(t, nil)
	cb := f.start(t)
	cb.Set("iss", "https://evil.example.com")
	_, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), cb)
	require.Error(t, err)
	require.Contains(t, err.Error(), "issuer")
}

func TestMCPProviderRequiresIssWhenSupported(t *testing.T) {
	f := setup(t, nil)
	cb := f.start(t)
	cb.Del("iss")
	_, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), cb)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing iss")
}

func TestMCPProviderIssOptionalWhenUnsupported(t *testing.T) {
	f := setup(t, func(ni *credentials.NewIntegration) {
		ni.Config["iss_parameter_supported"] = "false"
	})
	cb := f.start(t)
	cb.Del("iss")
	_, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), cb)
	require.NoError(t, err)
}

func TestMCPProviderCallbackError(t *testing.T) {
	f := setup(t, nil)
	cb := f.start(t)
	_, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), url.Values{
		"error": {"access_denied"}, "state": {cb.Get("state")},
	})
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "access_denied", oe.Code)
}

func TestMCPProviderBadCode(t *testing.T) {
	f := setup(t, nil)
	cb := f.start(t)
	cb.Set("code", "wrong")
	_, err := f.store.CompleteConnectionByState(t.Context(), cb.Get("state"), cb)
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "invalid_grant", oe.Code)
}

func TestMCPProviderRefreshesExpiredToken(t *testing.T) {
	f := setup(t, nil)
	conn := f.connect(t)
	c := f.client(t, conn.ID)
	require.Equal(t, http.StatusBadRequest, f.probe(t, c))

	// The server stops honoring the access token: the proxy's 401 retry
	// refreshes it and sends the request again.
	f.srv.ExpireAccessTokens()
	require.NotEqual(t, http.StatusUnauthorized, f.probe(t, c))
	require.Equal(t, 1, f.srv.RefreshCount())
}

func TestMCPProviderInvalidGrantNeedsReauth(t *testing.T) {
	f := setup(t, nil)
	conn := f.connect(t)
	c := f.client(t, conn.ID)

	f.srv.ExpireAccessTokens()
	f.srv.RevokeRefreshTokens()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.srv.URL, http.NoBody)
	require.NoError(t, err)
	_, err = c.Do(req) //nolint:bodyclose // the request fails
	require.ErrorIs(t, err, credentials.ErrDenied)

	got, err := f.store.GetConnection(t.Context(), org, conn.ID)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusNeedsReauth, got.Status)
}

func TestMCPProviderTokenForm(t *testing.T) {
	f := setup(t, nil)
	fc, ok := mcpprovider.New().(credentials.FormConnector)
	require.True(t, ok)
	require.Equal(t,
		[]credentials.Field{{Name: "token", Label: "Access token", Secret: true}}, fc.Fields())
	seen := make(chan string, 1)
	hs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
	}))
	t.Cleanup(hs.Close)

	in := f.connectInput()
	in.Integration = ""
	in.Params = credentials.Params{"url": hs.URL}
	_, err := f.store.ConnectWithForm(t.Context(), in, map[string]string{"token": ""})
	require.Error(t, err)
	conn, err := f.store.ConnectWithForm(t.Context(), in, map[string]string{"token": "pat"})
	require.NoError(t, err)
	require.True(t, conn.ExpiresAt.IsZero())

	c := f.client(t, conn.ID)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hs.URL, http.NoBody)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, "Bearer pat", <-seen)
}

func TestMCPProviderHostsRequiresURL(t *testing.T) {
	p := mcpprovider.New()
	rules, err := p.Hosts(credentials.Params{"url": "http://127.0.0.1:8080/mcp"}, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"127.0.0.1"}, rules)

	for _, u := range []string{"", "mcp.example.com", "ftp://x.example.com", "https://u:p@x.com/"} {
		_, err := p.Hosts(credentials.Params{"url": u}, nil)
		require.Error(t, err, u)
	}
	_, err = p.Hosts(nil, nil)
	require.Error(t, err)
}

func TestMCPProviderBeginUsesDiscoveredScopes(t *testing.T) {
	f := setup(t, func(ni *credentials.NewIntegration) { ni.Scopes = nil })
	authURL, err := f.store.StartConnection(t.Context(), f.connectInput(), redirectURI)
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "read offline_access", u.Query().Get("scope"))
}

func TestMCPProviderBeginNeedsEndpoints(t *testing.T) {
	rc, ok := mcpprovider.New().(credentials.RedirectConnector)
	require.True(t, ok)
	_, _, err := rc.Begin(context.Background(), credentials.BeginInput{})
	require.Error(t, err)
}
