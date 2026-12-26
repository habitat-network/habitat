package mcpgateway_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	"github.com/habitat-network/habitat/internal/mcpgateway"
)

// fakeID is the provider fakeProvider returns.
const fakeID credentials.ProviderID = "fake.example.com"

// fakeProvider is a form provider whose MCP server is mcpURL, and whose
// connections send their key as a bearer token.
func fakeProvider(t *testing.T, mcpURL string) credentials.Provider {
	t.Helper()
	u, err := url.Parse(mcpURL)
	require.NoError(t, err)
	k := helpers.APIKey{}
	return credentials.Provider{
		ID:   fakeID,
		Name: "Fake",
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return []credentials.HostRule{credentials.HostRule(u.Hostname())}, nil
		},
		MCPURL:     mcpURL,
		Authorizer: k,
		Form:       k,
	}
}

// importSlack gives did a slack.com connection named name.
func (s testStore) importSlack(t *testing.T, did syntax.DID, name string) credentials.Connection {
	t.Helper()
	c, err := s.creds.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: org, Member: did, Provider: slack.ID, Name: name, Actor: did,
	}, credentials.Credential{Data: []byte("xoxp-" + string(did))})
	require.NoError(t, err)
	return c
}

// connections lists did's connections in org.
func (s testStore) connections(t *testing.T, did syntax.DID) []credentials.Connection {
	t.Helper()
	conns, err := s.creds.ListConnections(t.Context(), org, did)
	require.NoError(t, err)
	return conns
}

func (s testStore) addSlack(t *testing.T) {
	t.Helper()
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{Name: "slack", Provider: slack.ID})
	require.NoError(t, err)
}

func TestAddProviderServer(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "slack", Description: "Our workspace", Provider: slack.ID,
	})
	require.NoError(t, err)
	require.Equal(t, &mcpgateway.Server{
		OrgID: org, Name: "slack", Description: "Our workspace",
		AuthType: mcpgateway.AuthTypeOAuth, URL: "https://mcp.slack.com/mcp",
		Provider: slack.ID,
	}, added)

	// It writes no client: members sign in with Habitat's.
	var clients int64
	require.NoError(t, s.db.Table("credential_clients").Count(&clients).Error)
	require.Zero(t, clients)

	// Members sign in through Slack's own flow, with Habitat's client.
	authURL, err := s.StartAuthorization(t.Context(), alice, org, "slack")
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "slack.com", u.Host)
	require.Equal(t, "habitat-slack", u.Query().Get("client_id"))
	require.Equal(t, callbackURL, u.Query().Get("redirect_uri"))
	require.ErrorIs(
		t,
		s.ConnectWithToken(t.Context(), alice, org, "slack", "xoxp"),
		mcpgateway.ErrTokenNotSupported,
	)
}

func TestAddProviderServerNotConfigured(t *testing.T) {
	s := newStore(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{Name: "slack", Provider: slack.ID})
	require.ErrorIs(t, err, mcpgateway.ErrPresetNotConfigured)
	require.True(t, mcpgateway.IsConfigError(err))
}

func TestAddProviderServerTwice(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	s.addSlack(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "slack2", Provider: slack.ID,
	})
	require.ErrorIs(t, err, mcpgateway.ErrProviderServerExists)
	require.True(t, mcpgateway.IsConfigError(err))

	// One per org: another org may add its own, and custom servers are not
	// limited.
	_, err = s.AddServer(t.Context(), "did:web:other.example.com", mcpgateway.NewServer{
		Name: "slack", Provider: slack.ID,
	})
	require.NoError(t, err)
	for _, name := range []string{"a", "b"} {
		_, err = s.AddServer(t.Context(), org, mcpgateway.NewServer{
			Name: name, URL: "https://docs.example.com/mcp", AuthType: mcpgateway.AuthTypeManual,
		})
		require.NoError(t, err)
	}
}

func TestAddProviderServerConflict(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	for name, ns := range map[string]mcpgateway.NewServer{
		"url":       {URL: "https://x.example.com"},
		"auth type": {AuthType: mcpgateway.AuthTypeOAuth},
		"client":    {ClientID: "c"},
		"secret":    {ClientSecret: "s"},
	} {
		t.Run(name, func(t *testing.T) {
			ns.Name, ns.Provider = "slack", slack.ID
			_, err := s.AddServer(t.Context(), org, ns)
			require.ErrorIs(t, err, mcpgateway.ErrPresetConflict)
			require.True(t, mcpgateway.IsConfigError(err))
		})
	}
}

// A member who already holds a connection of the provider is connected to
// its server with no sign-in.
func TestExistingConnectionConnectsServer(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	s.importSlack(t, alice, "Work Slack")
	s.addSlack(t)

	require.True(t, connected(t, s, alice, "slack"))
	require.False(t, connected(t, s, bob, "slack"))
	listed, err := s.ListConnectedServers(t.Context(), alice, org)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, mcpgateway.ServerName("slack"), listed[0].Name)
	_, err = s.Downstream(t.Context(), bob, org, "slack")
	require.ErrorIs(t, err, mcpgateway.ErrNotConnected)
}

// The gateway reaches a provider's server through the member's connection,
// which sends its own token.
func TestDownstreamCarriesConnectionToken(t *testing.T) {
	ping := newPingServer(t)
	s := newStoreWith(t, setup{providers: []credentials.Provider{fakeProvider(t, ping.URL)}})
	added, err := s.AddServer(
		t.Context(),
		org,
		mcpgateway.NewServer{Name: "fake", Provider: fakeID},
	)
	require.NoError(t, err)
	require.Equal(t, mcpgateway.AuthTypeToken, added.AuthType)
	require.Equal(t, ping.URL, added.URL)

	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "fake", "secret"))
	conns := s.connections(t, alice)
	require.Len(t, conns, 1)
	require.Equal(t, "Fake", conns[0].Name)

	d, err := s.Downstream(t.Context(), alice, org, "fake")
	require.NoError(t, err)
	require.Equal(t, ping.URL, d.URL)
	err = mcpgateway.WithSession(t.Context(), s, alice, added,
		func(ctx context.Context, session *gomcp.ClientSession) error {
			res, err := session.CallTool(ctx, &gomcp.CallToolParams{Name: "ping"})
			if err != nil {
				return err
			}
			require.Equal(t, []gomcp.Content{&gomcp.TextContent{Text: "pong"}}, res.Content)
			return nil
		})
	require.NoError(t, err)

	// A new token replaces the connection's rather than adding one.
	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "fake", "wrong"))
	require.Len(t, s.connections(t, alice), 1)
	err = mcpgateway.WithSession(t.Context(), s, alice, added,
		func(ctx context.Context, session *gomcp.ClientSession) error { return nil })
	require.Error(t, err, "the ping server refuses the new token")
}

// A member's connection of another provider, named after the provider,
// keeps them from connecting to the provider's server: the gateway names a
// new connection after its provider and adds no suffix.
func TestProviderConnectNameTaken(t *testing.T) {
	ping := newPingServer(t)
	s := newStoreWith(t, setup{
		providers: []credentials.Provider{fakeProvider(t, ping.URL)},
		clients:   habitatSlack(t),
	})
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{Name: "fake", Provider: fakeID})
	require.NoError(t, err)
	s.addSlack(t)
	_, err = s.creds.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: org, Member: alice, Provider: github.ID, Name: "Fake", Actor: alice,
	}, map[string]string{"apiKey": "ghp"})
	require.NoError(t, err)
	_, err = s.creds.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: org, Member: alice, Provider: github.ID, Name: "Slack", Actor: alice,
	}, map[string]string{"apiKey": "ghp"})
	require.NoError(t, err)

	err = s.ConnectWithToken(t.Context(), alice, org, "fake", "secret")
	require.ErrorIs(t, err, mcpgateway.ErrConnectionNameTaken)
	require.True(t, mcpgateway.IsConfigError(err))
	_, err = s.StartAuthorization(t.Context(), alice, org, "slack")
	require.ErrorIs(t, err, mcpgateway.ErrConnectionNameTaken)
	require.Len(t, s.connections(t, alice), 2)
}

// Removing a provider's server leaves members' connections, which are their
// accounts at the vendor; re-adding it shows them connected again.
func TestRemoveProviderServerKeepsConnection(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	conn := s.importSlack(t, alice, "Slack")
	s.addSlack(t)
	require.NoError(t, s.RemoveServer(t.Context(), org, "slack", ""))
	require.Equal(t, []credentials.ConnectionID{conn.ID}, connectionIDs(s.connections(t, alice)))

	s.addSlack(t)
	require.True(t, connected(t, s, alice, "slack"))
}

// Disconnecting from a provider's server deletes the member's connection.
func TestDisconnectDeletesConnection(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	s.importSlack(t, alice, "Slack")
	s.addSlack(t)
	require.NoError(t, s.DisconnectServer(t.Context(), alice, org, "slack"))
	require.Empty(t, s.connections(t, alice))
	require.False(t, connected(t, s, alice, "slack"))
	require.ErrorIs(
		t, s.DisconnectServer(t.Context(), alice, org, "slack"), mcpgateway.ErrNotConnected,
	)
}

// With several connections of the provider, the server uses the oldest.
func TestProviderServerUsesOldestConnection(t *testing.T) {
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	s := newStoreWith(t, setup{
		clients: habitatSlack(t),
		now:     func() time.Time { return now },
	})
	oldest := s.importSlack(t, alice, "Z first")
	now = now.Add(time.Hour)
	newer := s.importSlack(t, alice, "A second")
	s.addSlack(t)

	require.NoError(t, s.DisconnectServer(t.Context(), alice, org, "slack"))
	remaining := connectionIDs(s.connections(t, alice))
	require.Equal(t, []credentials.ConnectionID{newer.ID}, remaining)
	require.NotContains(t, remaining, oldest.ID)
}

func TestGitHubTokenServer(t *testing.T) {
	s := newStore(t)
	added, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "github", Provider: github.ID,
	})
	require.NoError(t, err)
	require.Equal(t, mcpgateway.AuthTypeToken, added.AuthType)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", added.URL)
	_, err = s.StartAuthorization(t.Context(), alice, org, "github")
	require.ErrorIs(t, err, mcpgateway.ErrTokenRequired)
	require.ErrorIs(
		t, s.ConnectWithToken(t.Context(), alice, org, "github", ""), mcpgateway.ErrTokenRequired,
	)

	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "github", "ghp_alice"))
	conns := s.connections(t, alice)
	require.Len(t, conns, 1)
	require.Equal(t, github.ID, conns[0].Provider)
	require.Equal(t, "GitHub", conns[0].Name)
	require.Equal(t, alice, conns[0].Member)
	require.True(t, connected(t, s, alice, "github"))
	require.False(t, connected(t, s, bob, "github"))

	d, err := s.Downstream(t.Context(), alice, org, "github")
	require.NoError(t, err)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", d.URL)
}

func connectionIDs(conns []credentials.Connection) []credentials.ConnectionID {
	out := make([]credentials.ConnectionID, len(conns))
	for i, c := range conns {
		out[i] = c.ID
	}
	return out
}

// A provider's server whose app's client was removed after it was added
// answers ErrPresetNotConfigured when a member signs in.
func TestStartAuthorizationProviderClientGone(t *testing.T) {
	s := newStore(t)
	c, err := s.creds.PutClient(t.Context(), org, credentials.NewClient{
		App: slack.App, ClientID: "org-slack", Secrets: slackSecrets(), Actor: alice,
	})
	require.NoError(t, err)
	s.addSlack(t)
	require.NoError(t, s.creds.DeleteClient(t.Context(), org, c.ID, alice))

	_, err = s.StartAuthorization(t.Context(), alice, org, "slack")
	require.ErrorIs(t, err, mcpgateway.ErrPresetNotConfigured)
	require.True(t, mcpgateway.IsConfigError(err))
}

// A provider's server reaches its provider's current MCP URL, not the one
// stored when it was added.
func TestDownstreamUsesProviderMCPURL(t *testing.T) {
	ping := newPingServer(t)
	s := newStoreWith(t, setup{providers: []credentials.Provider{fakeProvider(t, ping.URL)}})
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{Name: "fake", Provider: fakeID})
	require.NoError(t, err)
	require.NoError(t, s.ConnectWithToken(t.Context(), alice, org, "fake", "secret"))
	require.NoError(t, s.db.Table("mcp_servers").Where("name = ?", "fake").
		Update("url", "https://stale.example.com/mcp").Error)

	d, err := s.Downstream(t.Context(), alice, org, "fake")
	require.NoError(t, err)
	require.Equal(t, ping.URL, d.URL)
}

// A provider server names the member's connection, working or not, so an app
// can link to pear's page to authorize that one again.
func TestListServersNamesProviderConnection(t *testing.T) {
	s := newStoreWith(t, setup{clients: habitatSlack(t)})
	s.addSlack(t)
	_, err := s.AddServer(t.Context(), org, mcpgateway.NewServer{
		Name: "docs", URL: "https://docs.example.com/mcp", AuthType: mcpgateway.AuthTypeManual,
	})
	require.NoError(t, err)
	conn := s.importSlack(t, alice, "Slack")

	ids := func(did syntax.DID) map[mcpgateway.ServerName]credentials.ConnectionID {
		listed, err := s.ListServers(t.Context(), org, did)
		require.NoError(t, err)
		out := map[mcpgateway.ServerName]credentials.ConnectionID{}
		for _, l := range listed {
			out[l.Server.Name] = l.ConnectionID
		}
		return out
	}
	require.Equal(t, conn.ID, ids(alice)["slack"])
	require.Empty(t, ids(alice)["docs"])
	require.Empty(t, ids(bob)["slack"])
}
