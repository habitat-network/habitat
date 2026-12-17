package mcpgateway_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const callbackURL = "https://pear.example.com/mcp-oauth/callback"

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
	kv    keyval.Store
	db    *gorm.DB
	creds *credentials.Store
}

func newStore(t *testing.T, opts ...mcpgateway.Option) testStore {
	t.Helper()
	return newStoreWithPresets(t, nil, opts...)
}

// newStoreWithPresets returns a store whose credential store holds apps.
func newStoreWithPresets(
	t *testing.T,
	apps map[credentials.PresetID]credentials.PresetApp,
	opts ...mcpgateway.Option,
) testStore {
	t.Helper()
	kv := keyval_testutil.New(t)
	encKV, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	db := db_testutil.NewDB(t, append(mcpgateway.Models(), credentials.Models()...))
	creds := newCredentials(t, db, apps)
	s, err := mcpgateway.NewStore(
		db, creds, encKV, fakeOrgs{}, http.DefaultClient, callbackURL, opts...,
	)
	require.NoError(t, err)
	return testStore{Store: s, kv: kv, db: db, creds: creds}
}

func newCredentials(
	t *testing.T,
	db *gorm.DB,
	apps map[credentials.PresetID]credentials.PresetApp,
) *credentials.Store {
	t.Helper()
	reg, err := credentials.NewRegistry(mcp.New())
	require.NoError(t, err)
	creds, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg,
		credentials.WithPresetSecrets(apps),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	return creds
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

func TestNewStoreValidation(t *testing.T) {
	encKV := keyval_testutil.NewEncrypted(t)
	db := db_testutil.NewDB(t, append(mcpgateway.Models(), credentials.Models()...))
	creds := newCredentials(t, db, nil)
	_, err := mcpgateway.NewStore(db, nil, encKV, fakeOrgs{}, http.DefaultClient, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, encKV, nil, http.DefaultClient, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, encKV, fakeOrgs{}, nil, callbackURL)
	require.Error(t, err)
	_, err = mcpgateway.NewStore(db, creds, encKV, fakeOrgs{}, http.DefaultClient, "/cb")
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
		"preset with url": {
			mcpgateway.NewServer{
				Name: "x", Preset: mcpgateway.PresetSlack, URL: "https://x.example.com",
			},
			mcpgateway.ErrPresetConflict,
		},
		"preset with client": {
			mcpgateway.NewServer{Name: "x", Preset: mcpgateway.PresetSlack, ClientID: "c"},
			mcpgateway.ErrPresetConflict,
		},
		"unknown preset": {
			mcpgateway.NewServer{Name: "x", Preset: "nope"},
			mcpgateway.ErrUnknownPreset,
		},
		"preset without a client": {
			mcpgateway.NewServer{Name: "x", Preset: mcpgateway.PresetSlack},
			mcpgateway.ErrPresetNotConfigured,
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
	require.Empty(t, d.Headers)
	require.NotNil(t, d.Client)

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

	require.NoError(t, s.RemoveServer(t.Context(), org, "docs"))
	require.ErrorIs(t, s.RemoveServer(t.Context(), org, "docs"), mcpgateway.ErrServerNotFound)
	_, err = s.UpdateServer(t.Context(), org, "docs", mcpgateway.ServerUpdate{})
	require.ErrorIs(t, err, mcpgateway.ErrServerNotFound)
	_, err = s.Downstream(t.Context(), alice, org, "docs")
	require.ErrorIs(t, err, mcpgateway.ErrServerNotFound)
}

func TestOAuthServerConnectFlow(t *testing.T) {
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
	require.Contains(t, d.Headers["Authorization"], "Bearer at-")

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

	// Removing the server while a member authorizes voids the authorization.
	state, code = start()
	require.NoError(t, s.RemoveServer(t.Context(), org, "linear"))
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
	require.NoError(t, s.RemoveServer(t.Context(), org, "linear"))

	// Re-added under the same name, alice must connect again.
	add()
	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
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

	first, err := s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)
	require.Equal(t, 1, fake.Refreshes)
	// The rotated refresh token was stored, so the next refresh works too.
	second, err := s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)
	require.Equal(t, 2, fake.Refreshes)
	require.NotEqual(t, first.Headers["Authorization"], second.Headers["Authorization"])

	// A revoked grant disconnects alice.
	fake.RevokeRefreshTokens()
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.False(t, listed[0].Connected)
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
}

func TestTokenServer(t *testing.T) {
	s := newStore(t)
	// The GitHub preset is a token server, so it needs no OAuth client.
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", Preset: mcpgateway.PresetGitHub,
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
	require.Equal(t, map[string]string{"Authorization": "Bearer ghp_alice"}, d.Headers)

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
			_, err := s.Downstream(t.Context(), alice, org, "linear")
			errs <- err
		}()
	}
	for range callers {
		require.NoError(t, <-errs)
	}
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)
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

	fake.FailTokenRequests(true)
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.Error(t, err)
	require.NotErrorIs(t, err, mcpgateway.ErrNotConnected)
	listed, err := s.ListServers(t.Context(), org, alice)
	require.NoError(t, err)
	require.True(t, listed[0].Connected)

	fake.FailTokenRequests(false)
	_, err = s.Downstream(t.Context(), alice, org, "linear")
	require.NoError(t, err)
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

// integration returns org's integration for server name, which must exist.
func (s testStore) integration(t *testing.T, name string) credentials.Integration {
	t.Helper()
	list, err := s.creds.ListIntegrations(t.Context(), org)
	require.NoError(t, err)
	for _, in := range list {
		if in.Name == "mcp:"+name {
			return in
		}
	}
	require.FailNow(t, "no integration", name)
	return credentials.Integration{}
}

// rowColumns reads server name's integration_id and legacy client columns.
func (s testStore) rowColumns(
	t *testing.T,
	name string,
) (integrationID, clientID, secretEnc string) {
	t.Helper()
	row := s.db.Raw(
		"SELECT integration_id, oauth_client_id, oauth_client_secret_enc "+
			"FROM mcp_servers WHERE org_did = ? AND name = ?", org, name,
	).Row()
	require.NoError(t, row.Scan(&integrationID, &clientID, &secretEnc))
	return integrationID, clientID, secretEnc
}

func TestStoreAddServerStoresClientAsIntegration(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	s := newStore(t)
	clientID := fake.RegisterClient(callbackURL)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
		ClientID: clientID, ClientSecret: "shh",
	})
	require.NoError(t, err)

	in := s.integration(t, "linear")
	require.Equal(t, mcp.ID, in.Provider)
	require.Equal(t, clientID, in.ClientID)
	require.True(t, in.HasSecret)
	require.Empty(t, in.Preset)
	require.Equal(t, fake.URL, in.Config["url"])
	ep, err := helpers.MCPOAuthEndpointsFrom(in.Config)
	require.NoError(t, err)
	require.Equal(t, fake.Issuer, ep.Issuer)
	require.Equal(t, ep.Scopes, in.Scopes)

	integrationID, legacyClientID, secretEnc := s.rowColumns(t, "linear")
	require.Equal(t, string(in.ID), integrationID)
	require.Empty(t, legacyClientID)
	require.Empty(t, secretEnc)

	// Members sign in with the integration's client.
	connect(t, s, fake, alice, "linear")

	// A dynamically registered public client stores no secret.
	dcr := mcpgatewaytest.New(t)
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "dcr", URL: dcr.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	require.NotEmpty(t, s.integration(t, "dcr").ClientID)

	// Token and manual servers have no integration.
	_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", Preset: mcpgateway.PresetGitHub,
	})
	require.NoError(t, err)
	integrationID, _, _ = s.rowColumns(t, "github")
	require.Empty(t, integrationID)
	list, err := s.creds.ListIntegrations(t.Context(), org)
	require.NoError(t, err)
	require.Len(t, list, 2)
}

// An OAuth server whose row can't be stored leaves no integration behind.
func TestStoreAddServerRowFailureDeletesIntegration(t *testing.T) {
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
	list, err := s.creds.ListIntegrations(t.Context(), org)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestStoreRemoveServerDeletesIntegration(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "linear", URL: fake.URL, AuthType: mcpgateway.AuthTypeOAuth,
	})
	require.NoError(t, err)
	in := s.integration(t, "linear")
	// A member connection on the integration is removed with it.
	_, err = s.creds.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: org, Member: alice, Provider: mcp.ID, Integration: in.ID,
		Name: "mcp:linear", Params: credentials.Params{"url": fake.URL}, Actor: alice,
	}, credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)

	require.NoError(t, s.RemoveServer(t.Context(), org, "linear"))
	list, err := s.creds.ListIntegrations(t.Context(), org)
	require.NoError(t, err)
	require.Empty(t, list)
	conns, err := s.creds.ListIntegrationConnections(t.Context(), org, in.ID)
	require.NoError(t, err)
	require.Empty(t, conns)
	require.ErrorIs(t, s.RemoveServer(t.Context(), org, "linear"), mcpgateway.ErrServerNotFound)
}
