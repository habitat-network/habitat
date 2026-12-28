package mcpgateway_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const callbackURL = "https://pear.example.com/mcp-oauth/callback"

// tokenServerURL is a custom token server's URL.
const tokenServerURL = "https://api.githubcopilot.com/mcp/"

var (
	org    = syntax.DID("did:web:org.example.com")
	alice  = syntax.DID("did:plc:alice")
	bob    = syntax.DID("did:plc:bob")
	nobody = syntax.DID("did:plc:nobody")
)

// fakeOrgs makes every user but nobody a member of org.
type fakeOrgs struct{}

func (fakeOrgs) MemberSpaces(
	_ context.Context,
	user syntax.DID,
) ([]habitat_syntax.SpaceURI, error) {
	if user == nobody {
		return nil, nil
	}
	return []habitat_syntax.SpaceURI{
		habitat_syntax.ConstructSpaceURI(org, habitat_syntax.AtgrpMembersSpaceType, "self"),
	}, nil
}

type testStore struct {
	mcpgateway.Store
	db    *gorm.DB
	creds *credentials.Store
}

// setup is what a test store is built with, besides its fixed providers.
type setup struct {
	// providers are registered besides mcp, slack.com, github.com and the
	// Google products.
	providers []credentials.Provider
	// clients are Habitat's own clients.
	clients map[credentials.AppID]credentials.Client
	// now is the credential store's clock.
	now func() time.Time
}

// habitatSlack is Habitat's Slack client.
func habitatSlack(t *testing.T) map[credentials.AppID]credentials.Client {
	t.Helper()
	return map[credentials.AppID]credentials.Client{
		slack.App: {ID: "habitat-slack", Secrets: slackSecrets()},
	}
}

// slackSecrets are a Slack client's secrets.
func slackSecrets() map[string]string {
	return map[string]string{
		"client_secret": "slack-secret", slack.SigningSecretKey: "signing-secret",
	}
}

func newStore(t *testing.T) testStore {
	t.Helper()
	return newStoreWith(t, setup{})
}

func newStoreWith(t *testing.T, su setup) testStore {
	t.Helper()
	db := db_testutil.NewDB(t, append(mcpgateway.Models(), credentials.Models()...))
	reg, creds := newCredentials(t, db, su)
	s, err := mcpgateway.NewStore(db, creds, reg, fakeOrgs{}, http.DefaultClient, callbackURL)
	require.NoError(t, err)
	return testStore{Store: s, db: db, creds: creds}
}

func newCredentials(
	t *testing.T,
	db *gorm.DB,
	su setup,
) (*credentials.Registry, *credentials.Store) {
	t.Helper()
	providers := append(google.Providers(), mcp.New(), slack.New(slack.Config{}), github.New())
	reg, err := credentials.NewRegistry(append(providers, su.providers...)...)
	require.NoError(t, err)
	opts := []credentials.Option{
		credentials.WithClients(su.clients),
	}
	if su.now != nil {
		opts = append(opts, credentials.WithClock(su.now))
	}
	creds, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg, opts...,
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	return reg, creds
}

// connect runs did through authorizing with server's OAuth server name.
func connect(
	t *testing.T,
	s mcpgateway.Store,
	fake *mcpgatewaytest.Server,
	did syntax.DID,
	name mcpgateway.ServerName,
) {
	t.Helper()
	authURL, err := s.StartAuthorization(t.Context(), did, org, name)
	require.NoError(t, err)
	q := fake.Authorize(t, authURL)
	require.NoError(
		t, s.CompleteAuthorization(t.Context(), q.Get("state"), q.Get("code"), q.Get("iss")),
	)
}

// echo calls the fake's echo tool on server name as did, through WithSession.
func echo(
	t *testing.T,
	s mcpgateway.Store,
	did syntax.DID,
	name mcpgateway.ServerName,
) error {
	t.Helper()
	server := &mcpgateway.Server{OrgID: org, Name: name}
	return mcpgateway.WithSession(t.Context(), s, did, server,
		func(ctx context.Context, session *gomcp.ClientSession) error {
			res, err := session.CallTool(ctx, &gomcp.CallToolParams{
				Name: mcpgatewaytest.ToolName, Arguments: map[string]any{"text": "hi"},
			})
			if err != nil {
				return err
			}
			require.Equal(t, []gomcp.Content{&gomcp.TextContent{Text: "hi"}}, res.Content)
			return nil
		})
}

// connected reports whether ListServers shows did connected to server name.
func connected(t *testing.T, s mcpgateway.Store, did syntax.DID, name mcpgateway.ServerName) bool {
	t.Helper()
	listed, err := s.ListServers(t.Context(), org, did)
	require.NoError(t, err)
	for _, l := range listed {
		if l.Server.Name == name {
			return l.Connected
		}
	}
	require.FailNow(t, "no server", name)
	return false
}

func TestNewStoreValidation(t *testing.T) {
	db := db_testutil.NewDB(t, append(mcpgateway.Models(), credentials.Models()...))
	reg, creds := newCredentials(t, db, setup{})
	_, err := mcpgateway.NewStore(db, nil, reg, fakeOrgs{}, http.DefaultClient, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, nil, fakeOrgs{}, http.DefaultClient, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, reg, nil, http.DefaultClient, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, reg, fakeOrgs{}, nil, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, reg, fakeOrgs{}, http.DefaultClient, "/cb")
	require.Error(t, err)
}

func TestAddServerValidation(t *testing.T) {
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "docs", URL: "https://docs.example.com/mcp", AuthType: mcpgateway.AuthTypeManual,
	})
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		server mcpgateway.NewServer
		want   error
	}{
		"bad name": {
			mcpgateway.NewServer{Name: "a:b", URL: "https://x.example.com", AuthType: "manual"},
			mcpgateway.ErrInvalidServerName,
		},
		"bad url": {
			mcpgateway.NewServer{Name: "x", URL: "not a url", AuthType: "manual"},
			mcpgateway.ErrInvalidServerURL,
		},
		"url with credentials": {
			mcpgateway.NewServer{Name: "x", URL: "https://u:p@x.example.com", AuthType: "manual"},
			mcpgateway.ErrInvalidServerURL,
		},
		"bad auth type": {
			mcpgateway.NewServer{Name: "x", URL: "https://x.example.com", AuthType: "magic"},
			mcpgateway.ErrInvalidAuthType,
		},
		"taken": {
			mcpgateway.NewServer{Name: "docs", URL: "https://x.example.com", AuthType: "manual"},
			mcpgateway.ErrServerNameTaken,
		},
		"secret without id": {
			mcpgateway.NewServer{
				Name: "x", URL: "https://x.example.com", AuthType: "oauth", ClientSecret: "s",
			},
			mcpgateway.ErrClientSecretWithoutID,
		},
		"client for manual": {
			mcpgateway.NewServer{
				Name: "x", URL: "https://x.example.com", AuthType: "manual", ClientID: "c",
			},
			mcpgateway.ErrClientNotSupported,
		},
		"unknown provider": {
			mcpgateway.NewServer{Name: "x", Provider: "nope.example.com"},
			mcpgateway.ErrUnknownPreset,
		},
		"provider without an mcp server": {
			mcpgateway.NewServer{Name: "x", Provider: mcp.ID},
			mcpgateway.ErrUnknownPreset,
		},
		"unreachable oauth": {
			mcpgateway.NewServer{Name: "x", URL: "http://127.0.0.1:1/mcp", AuthType: "oauth"},
			mcpgateway.ErrOAuthDiscovery,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.AddServer(t.Context(), org, tc.server)
			require.ErrorIs(t, err, tc.want)
			require.True(t, mcpgateway.IsConfigError(err))
		})
	}
}

func TestManualServer(t *testing.T) {
	s := newStore(t)
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "docs", Description: "Docs", URL: "https://docs.example.com/mcp",
		AuthType: mcpgateway.AuthTypeManual,
	})
	require.NoError(t, err)
	require.Equal(t, &mcpgateway.Server{
		OrgID: org, Name: "docs", Description: "Docs", AuthType: mcpgateway.AuthTypeManual,
		URL: "https://docs.example.com/mcp",
	}, added)

	// Every member is connected, with nothing to authorize.
	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.True(t, listed[0].Connected)
	_, err = s.StartAuthorization(t.Context(), alice, org, "docs")
	require.ErrorIs(t, err, mcpgateway.ErrManualServer)
	require.ErrorIs(
		t,
		s.ConnectWithToken(t.Context(), alice, org, "docs", "token"),
		mcpgateway.ErrManualServer,
	)
	require.ErrorIs(
		t,
		s.DisconnectServer(t.Context(), alice, org, "docs"),
		mcpgateway.ErrManualServer,
	)

	d, err := s.Downstream(t.Context(), alice, org, "docs")
	require.NoError(t, err)
	require.Equal(t, "https://docs.example.com/mcp", d.URL)
	require.Same(t, http.DefaultClient, d.Client)

	// Its URL can change.
	newURL, desc := "https://docs2.example.com/mcp", "New docs"
	updated, err := s.UpdateServer(t.Context(), org, "docs", mcpgateway.ServerUpdate{
		URL: &newURL, Description: &desc,
	})
	require.NoError(t, err)
	require.Equal(t, newURL, updated.URL)
	require.Equal(t, desc, updated.Description)
	badURL := "nope"
	_, err = s.UpdateServer(t.Context(), org, "docs", mcpgateway.ServerUpdate{URL: &badURL})
	require.ErrorIs(t, err, mcpgateway.ErrInvalidServerURL)

	connected, err := s.ListConnectedServers(t.Context(), alice, org)
	require.NoError(t, err)
	require.Len(t, connected, 1)
	connected, err = s.ListConnectedServers(t.Context(), nobody, org)
	require.NoError(t, err)
	require.Empty(t, connected)

	require.NoError(t, s.RemoveServer(t.Context(), org, "docs", ""))
	require.ErrorIs(t, s.RemoveServer(t.Context(), org, "docs", ""), mcpgateway.ErrServerNotFound)
	_, err = s.UpdateServer(t.Context(), org, "docs", mcpgateway.ServerUpdate{})
	require.ErrorIs(t, err, mcpgateway.ErrServerNotFound)
	_, err = s.Downstream(t.Context(), alice, org, "docs")
	require.ErrorIs(t, err, mcpgateway.ErrServerNotFound)
}

// A custom OAuth server still discovers its authorization server, registers
// with it, and connects its members.
func TestCustomServerStillDiscovers(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	require.Equal(t, mcpgateway.AuthTypeOAuth, added.AuthType)

	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
	require.ErrorIs(
		t,
		s.DisconnectServer(t.Context(), alice, org, "linear"),
		mcpgateway.ErrNotConnected,
	)

	connect(t, s, fake, alice, "linear")

	// Only alice is connected.
	listed, err = s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.True(t, listed[0].Connected)
	listed, err = s.ListServers(t.Context(), org, bob)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)
	connected, err := s.ListConnectedServers(t.Context(), alice, org)
	require.NoError(t, err)
	require.Len(t, connected, 1)
	connected, err = s.ListConnectedServers(t.Context(), bob, org)
	require.NoError(t, err)
	require.Empty(t, connected)

	d, err := s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)
	require.Equal(t, fake.URL, d.URL)
	require.NoError(t, echo(t, s, alice, "linear"))
	// The client sends alice's token itself, and follows no redirect.
	req, err := http.NewRequest(http.MethodGet, fake.URL, http.NoBody)
	require.NoError(t, err)
	require.ErrorIs(t, d.Client.CheckRedirect(req, nil), http.ErrUseLastResponse)
	require.ErrorIs(t, echo(t, s, bob, "linear"), mcpgateway.ErrNotConnected)

	// An OAuth server's URL is fixed.
	other := "https://other.example.com/mcp"
	_, err = s.UpdateServer(t.Context(), org, "linear", mcpgateway.ServerUpdate{URL: &other})
	require.ErrorIs(t, err, mcpgateway.ErrURLImmutable)

	require.NoError(t, s.DisconnectServer(t.Context(), alice, org, "linear"))
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
}

func TestCompleteAuthorizationRejectsBadResponses(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)

	err = s.CompleteAuthorization(t.Context(), "", "code", "")
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationNotFound)
	err = s.CompleteAuthorization(t.Context(), "unknown", "code", "")
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationNotFound)

	start := func() (state, code string) {
		authURL, err := s.StartAuthorization(t.Context(), alice, org, "linear")
		require.NoError(t, err)
		q := fake.Authorize(t, authURL)
		return q.Get("state"), q.Get("code")
	}

	// The fake advertises iss, so a response without it is refused.
	state, code := start()
	err = s.CompleteAuthorization(t.Context(), state, code, "")
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationFailed)
	// And the state was used up.
	err = s.CompleteAuthorization(t.Context(), state, code, fake.Issuer)
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationNotFound)

	state, code = start()
	err = s.CompleteAuthorization(t.Context(), state, code, "https://evil.example.com")
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationFailed)

	state, _ = start()
	err = s.CompleteAuthorization(t.Context(), state, "", fake.Issuer)
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationFailed)

	state, _ = start()
	err = s.CompleteAuthorization(t.Context(), state, "wrong-code", fake.Issuer)
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationFailed)

	// A failed completion leaves alice unconnected.
	require.False(t, connected(t, s, alice, "linear"))

	// Removing the server while a member authorizes voids the authorization.
	state, code = start()
	require.NoError(t, s.RemoveServer(t.Context(), org, "linear", ""))
	err = s.CompleteAuthorization(t.Context(), state, code, fake.Issuer)
	require.ErrorIs(t, err, mcpgateway.ErrServerNotFound)
}

func TestRemovedServerTokensAreNotReused(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	add := func() {
		_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
			Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
		})
		require.NoError(t, err)
	}
	add()
	connect(t, s, fake, alice, "linear")
	require.NoError(t, s.RemoveServer(t.Context(), org, "linear", ""))

	// Her connection went with it.
	conns, err := s.creds.ListConnections(t.Context(), org, alice)
	require.NoError(t, err)
	require.Empty(t, conns)

	// Re-added under the same name, alice must connect again.
	add()
	require.False(t, connected(t, s, alice, "linear"))
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
	connect(t, s, fake, alice, "linear")
	require.True(t, connected(t, s, alice, "linear"))
	require.NoError(t, echo(t, s, alice, "linear"))

	// Removing a custom token server removes its members' connections too.
	addToken := func() {
		_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
			Name: "tracker", URL: tokenServerURL, AuthType: mcpgateway.AuthTypeToken,
		})
		require.NoError(t, err)
	}
	addToken()
	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "tracker", "tok_alice"))
	require.NoError(t, s.RemoveServer(t.Context(), org, "tracker", ""))
	addToken()
	require.False(t, connected(t, s, alice, "tracker"))
	// The OAuth server's connection is untouched.
	require.True(t, connected(t, s, alice, "linear"))
}

func TestStoreCompleteAuthorizationTwiceFails(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	authURL, err := s.StartAuthorization(t.Context(), alice, org, "linear")
	require.NoError(t, err)
	q := fake.Authorize(t, authURL)
	require.NoError(
		t, s.CompleteAuthorization(t.Context(), q.Get("state"), q.Get("code"), q.Get("iss")),
	)
	err = s.CompleteAuthorization(t.Context(), q.Get("state"), q.Get("code"), q.Get("iss"))
	require.ErrorIs(t, err, mcpgateway.ErrAuthorizationNotFound)
	require.True(t, connected(t, s, alice, "linear"))

	// Signing in again replaces the connection rather than adding one.
	connect(t, s, fake, alice, "linear")
	conns, err := s.creds.ListConnections(t.Context(), org, alice)
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.NoError(t, echo(t, s, alice, "linear"))
}

// A refresh token the authorization server rejects shows the member as not
// connected, rather than as an error, until they sign in again.
func TestStoreInvalidGrantShowsDisconnected(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithAccessTokenTTL(30*time.Second))
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")

	fake.RevokeRefreshTokens()
	require.Error(t, echo(t, s, alice, "linear"))
	require.False(t, connected(t, s, alice, "linear"))
	listed, err := s.ListConnectedServers(t.Context(), alice, org)
	require.NoError(t, err)
	require.Empty(t, listed)
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)

	// Signing in again reconnects her.
	connect(t, s, fake, alice, "linear")
	require.True(t, connected(t, s, alice, "linear"))
	require.NoError(t, echo(t, s, alice, "linear"))
}

// Someone who left the org keeps their connection, but can't reach it.
func TestConnectedServersOfAFormerMember(t *testing.T) {
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", URL: tokenServerURL, AuthType: mcpgateway.AuthTypeToken,
	})
	require.NoError(t, err)
	require.NoError(t, s.ConnectWithToken(t.Context(), nobody, org, "github", "ghp_nobody"))
	servers, err := s.ListConnectedServers(t.Context(), nobody, org)
	require.NoError(t, err)
	require.Empty(t, servers)
}

func TestDownstreamRefreshesExpiringTokens(t *testing.T) {
	// Shorter than the store's refresh skew, so every token is refreshed.
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithAccessTokenTTL(30*time.Second))
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")

	require.NoError(t, echo(t, s, alice, "linear"))
	first := fake.RefreshCount()
	require.Positive(t, first)
	// The rotated refresh token was stored, so the next refresh works too.
	require.NoError(t, echo(t, s, alice, "linear"))
	require.Greater(t, fake.RefreshCount(), first)
	require.True(t, connected(t, s, alice, "linear"))
}

// The credential store finds out that a connection can't be used as the
// session's first request goes out.
func TestWithSessionOfAnUnusableConnection(t *testing.T) {
	for name, breakIt := range map[string]func(*testing.T, testStore, *mcpgatewaytest.Server){
		"refresh refused": func(_ *testing.T, _ testStore, fake *mcpgatewaytest.Server) {
			fake.RevokeRefreshTokens()
		},
		"deleted meanwhile": func(t *testing.T, s testStore, _ *mcpgatewaytest.Server) {
			conns, err := s.creds.ListConnections(t.Context(), org, alice)
			require.NoError(t, err)
			require.Len(t, conns, 1)
			require.NoError(t, s.creds.DeleteConnection(t.Context(), org, conns[0].ID, alice))
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Shorter than the store's refresh skew, so every token is refreshed.
			fake := mcpgatewaytest.New(t, mcpgatewaytest.WithAccessTokenTTL(30*time.Second))
			s := newStore(t)
			server, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
				Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
			})
			require.NoError(t, err)
			connect(t, s, fake, alice, "linear")
			d, err := s.Downstream(t.Context(), alice, org, "linear")
			require.NoError(t, err)
			breakIt(t, s, fake)

			err = mcpgateway.WithSession(t.Context(), fixedDownstream{d}, alice, server,
				func(context.Context, *gomcp.ClientSession) error { return nil })
			require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
		})
	}
}

// fixedDownstream reaches every server through d.
type fixedDownstream struct{ d *mcpgateway.Downstream }

func (fixedDownstream) ListConnectedServers(
	context.Context, syntax.DID, syntax.DID,
) ([]*mcpgateway.Server, error) {
	return nil, nil
}

func (f fixedDownstream) Downstream(
	context.Context, syntax.DID, syntax.DID, mcpgateway.ServerName,
) (*mcpgateway.Downstream, error) {
	return f.d, nil
}

func TestPreregisteredClient(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.ErrorIs(t, err, mcpgateway.ErrOAuthDiscovery)

	clientID := fake.RegisterClient(callbackURL)
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
		ClientID: clientID, ClientSecret: "shh",
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")
	require.NoError(t, echo(t, s, alice, "linear"))
}

func TestTokenServer(t *testing.T) {
	s := newStore(t)
	// A custom token server needs no OAuth client.
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", URL: tokenServerURL, AuthType: mcpgateway.AuthTypeToken,
	})
	require.NoError(t, err)
	require.Equal(t, mcpgateway.AuthTypeToken, added.AuthType)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", added.URL)

	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)
	_, err = s.Downstream(t.Context(), alice, org, "github")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)

	// Connecting needs a token.
	_, err = s.StartAuthorization(t.Context(), alice, org, "github")
	require.ErrorIs(t, err, mcpgateway.ErrTokenRequired)

	// Storing one connects the member right away, with no URL to visit.
	require.ErrorIs(
		t, s.ConnectWithToken(t.Context(), alice, org, "github", ""), mcpgateway.ErrTokenRequired,
	)
	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "github", "ghp_alice"))
	listed, err = s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.True(t, listed[0].Connected)
	d, err := s.Downstream(t.Context(), alice, org, "github")
	require.NoError(t, err)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", d.URL)
	// The client sends alice's token, and only to the server's host.
	resp, err := d.Client.Get("https://elsewhere.example.com/")
	if err == nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, credentials.ErrHostNotAllowed)
	// A new token replaces hers.
	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "github", "ghp_alice2"))
	conns, err := s.creds.ListConnections(t.Context(), org, alice)
	require.NoError(t, err)
	require.Len(t, conns, 1)

	// Tokens are per member.
	listed, err = s.ListServers(t.Context(), org, bob)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)

	require.NoError(t, s.DisconnectServer(t.Context(), alice, org, "github"))
	_, err = s.Downstream(t.Context(), alice, org, "github")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
}

// Concurrent callers needing a refresh all get working tokens: none redeems a
// refresh token another has already rotated.
func TestDownstreamConcurrentRefreshes(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithAccessTokenTTL(30*time.Second))
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")

	const callers = 16
	errs := make(chan error, callers)
	for range callers {
		go func() {
			server := &mcpgateway.Server{OrgID: org, Name: "linear"}
			errs <- mcpgateway.WithSession(t.Context(), s, alice, server,
				func(ctx context.Context, session *gomcp.ClientSession) error {
					_, err := session.ListTools(ctx, nil)
					return err
				})
		}()
	}
	for range callers {
		require.NoError(t, <-errs)
	}
	require.NoError(t, echo(t, s, alice, "linear"))
}

// A refresh the authorization server fails without rejecting the grant (an
// outage) leaves the member connected, to retry later.
func TestDownstreamRefreshOutageKeepsConnection(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithAccessTokenTTL(30*time.Second))
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")

	// The access token hasn't expired, so it's still used.
	fake.FailTokenRequests(true)
	require.NoError(t, echo(t, s, alice, "linear"))
	require.True(t, connected(t, s, alice, "linear"))
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)

	fake.FailTokenRequests(false)
	require.NoError(t, echo(t, s, alice, "linear"))
}

// Members only reach the servers of orgs they belong to, one org at a time.
func TestListConnectedServersIsPerOrg(t *testing.T) {
	s := newStore(t)
	other := syntax.DID("did:web:other.example.com")
	for _, o := range []syntax.DID{org, other} {
		_, err := s.AddServer(t.Context(), o, mcpgateway.NewServer{
			Name: "docs", URL: "https://docs.example.com/mcp", AuthType: mcpgateway.AuthTypeManual,
		})
		require.NoError(t, err)
	}

	connected, err := s.ListConnectedServers(t.Context(), alice, org)
	require.NoError(t, err)
	require.Len(t, connected, 1)
	require.Equal(t, org, connected[0].OrgID)

	// alice isn't a member of other.
	connected, err = s.ListConnectedServers(t.Context(), alice, other)
	require.NoError(t, err)
	require.Empty(t, connected)
}

// client returns org's client for server name, which must exist.
func (s testStore) client(t *testing.T, name string) credentials.OrgClient {
	t.Helper()
	list, err := s.creds.ListClients(t.Context(), org)
	require.NoError(t, err)
	for _, c := range list {
		if c.App == "mcp" && c.Name == name {
			return c
		}
	}
	require.FailNow(t, "no client", name)
	return credentials.OrgClient{}
}

// rowColumns reads server name's client_id and legacy client columns.
func (s testStore) rowColumns(
	t *testing.T,
	name string,
) (rowClientID, legacyClientID, secretEnc string) {
	t.Helper()
	row := s.db.Raw(
		"SELECT client_id, oauth_client_id, oauth_client_secret_enc "+
			"FROM mcp_servers WHERE org_did = ? AND name = ?", org, name,
	).Row()
	require.NoError(t, row.Scan(&rowClientID, &legacyClientID, &secretEnc))
	return rowClientID, legacyClientID, secretEnc
}

func TestStoreAddServerStoresClient(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	s := newStore(t)
	clientID := fake.RegisterClient(callbackURL)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
		ClientID: clientID, ClientSecret: "shh",
	})
	require.NoError(t, err)

	in := s.client(t, "linear")
	require.Equal(t, clientID, in.ClientID)
	require.True(t, in.HasSecret)
	require.Equal(t, fake.URL, in.Config["url"])
	ep, err := helpers.MCPOAuthEndpointsFrom(in.Config)
	require.NoError(t, err)
	require.Equal(t, fake.Issuer, ep.Issuer)
	require.NotEmpty(t, ep.Scopes)

	rowClientID, legacyClientID, secretEnc := s.rowColumns(t, "linear")
	require.Equal(t, string(in.ID), rowClientID)
	require.Empty(t, legacyClientID)
	require.Empty(t, secretEnc)

	// Members sign in with the server's client.
	connect(t, s, fake, alice, "linear")

	// A dynamically registered public client stores no secret.
	dcr := mcpgatewaytest.New(t)
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "dcr", URL: dcr.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	require.NotEmpty(t, s.client(t, "dcr").ClientID)
	require.False(t, s.client(t, "dcr").HasSecret)

	// Provider, token and manual servers have no client.
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", Provider: github.ID,
	})
	require.NoError(t, err)
	rowClientID, _, _ = s.rowColumns(t, "github")
	require.Empty(t, rowClientID)
	list, err := s.creds.ListClients(t.Context(), org)
	require.NoError(t, err)
	require.Len(t, list, 2)
}

// An OAuth server whose row can't be stored leaves no client behind.
func TestStoreAddServerRowFailureDeletesClient(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	require.NoError(t, s.db.Exec(
		"CREATE TRIGGER no_servers BEFORE INSERT ON mcp_servers "+
			"BEGIN SELECT RAISE(ABORT, 'no'); END",
	).Error)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.Error(t, err)
	list, err := s.creds.ListClients(t.Context(), org)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestStoreRemoveServerDeletesClient(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	in := s.client(t, "linear")
	// A member connection on the client is removed with it.
	_, err = s.creds.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: org, Member: alice, Provider: mcp.ID, Client: in.ID,
		Name: "mcp:linear", Params: credentials.Params{"url": fake.URL}, Actor: alice,
	}, credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)

	require.NoError(t, s.RemoveServer(t.Context(), org, "linear", ""))
	list, err := s.creds.ListClients(t.Context(), org)
	require.NoError(t, err)
	require.Empty(t, list)
	conns, err := s.creds.ListClientConnections(t.Context(), org, in.ID)
	require.NoError(t, err)
	require.Empty(t, conns)
	require.ErrorIs(t, s.RemoveServer(t.Context(), org, "linear", ""), mcpgateway.ErrServerNotFound)
}

// A connection named for a server but on another client, as a sign-in
// completed while its server was removed leaves, neither counts as connected
// nor stops the member signing in again.
func TestStoreStaleConnectionIsReplaced(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	_, err = s.creds.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: org, Member: alice, Provider: mcp.ID, Name: "mcp:github",
		Params: credentials.Params{"url": "https://api.githubcopilot.com/mcp/"}, Actor: alice,
		Client: s.client(t, "linear").ID,
	}, credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", URL: tokenServerURL, AuthType: mcpgateway.AuthTypeToken,
	})
	require.NoError(t, err)

	require.False(t, connected(t, s, alice, "github"))
	_, err = s.Downstream(t.Context(), alice, org, "github")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
	require.ErrorIs(
		t, s.DisconnectServer(t.Context(), alice, org, "github"), mcpgateway.ErrNotConnected,
	)

	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "github", "ghp_alice"))
	require.True(t, connected(t, s, alice, "github"))
	conns, err := s.creds.ListConnections(t.Context(), org, alice)
	require.NoError(t, err)
	require.Len(t, conns, 1)
}

func TestServerManagementAuditEventsNameTheActor(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	admin := syntax.DID("did:plc:admin")
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth, Actor: admin,
	})
	require.NoError(t, err)
	connect(t, s, fake, alice, "linear")
	require.NoError(t, s.RemoveServer(t.Context(), org, "linear", admin))

	evs, err := s.creds.ListEvents(t.Context(), org, "", 0, time.Time{})
	require.NoError(t, err)
	actors := map[string]syntax.DID{}
	for _, e := range evs {
		if e.Action == "client_create" || e.Action == "client_delete" ||
			e.Action == "disconnect" {
			require.Equal(t, admin, e.Actor, e.Action)
			actors[e.Action] = e.Actor
		}
	}
	require.Contains(t, actors, "client_create")
	require.Contains(t, actors, "client_delete")
	require.Contains(t, actors, "disconnect")
}
