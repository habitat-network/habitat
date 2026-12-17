package mcpgateway

import (
	"context"
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

type noOrgs struct{}

func (noOrgs) MemberSpaces(
	context.Context,
	syntax.DID,
) ([]habitat_syntax.SpaceURI, error) {
	return nil, nil
}

// allMembers makes every DID a member of every org.
type allMembers struct{}

func (allMembers) IsMember(context.Context, syntax.DID, syntax.DID) (bool, error) {
	return true, nil
}

const testCallback = "https://pear.example.com/mcp-oauth/callback"

// newTestStore returns a store over a fresh database, whose credential store
// holds apps.
func newTestStore(
	t *testing.T,
	apps map[credentials.PresetID]credentials.PresetApp,
	opts ...Option,
) (*store, *gorm.DB) {
	t.Helper()
	db := db_testutil.NewDB(t, Models(), credentials.Models(), keyval.Models())
	reg, err := credentials.NewRegistry(mcp.New())
	require.NoError(t, err)
	creds, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg,
		credentials.WithPresetSecrets(apps),
		credentials.WithMembership(allMembers{}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	s, err := NewStore(
		db, creds, noOrgs{}, http.DefaultClient, testCallback, opts...,
	)
	require.NoError(t, err)
	return s.(*store), db
}

// newConnectedStore returns a store with the OAuth server "linear" backed by
// fake, which did has connected to.
func newConnectedStore(
	t *testing.T,
	fake *mcpgatewaytest.Server,
	did syntax.DID,
) (*store, *serverRow) {
	t.Helper()
	st, _ := newTestStore(t, nil)
	org := syntax.DID("did:web:org.example.com")
	_, err := st.AddServer(t.Context(), org, NewServer{
		Name: "linear", URL: fake.URL, AuthType: AuthTypeOAuth,
	})
	require.NoError(t, err)
	connectRow(t, st, fake, did, org, "linear")
	row, err := st.getRow(t.Context(), org, "linear")
	require.NoError(t, err)
	return st, row
}

func connectRow(
	t *testing.T,
	st *store,
	fake *mcpgatewaytest.Server,
	did, org syntax.DID,
	name ServerName,
) {
	t.Helper()
	authURL, err := st.StartAuthorization(t.Context(), did, org, name)
	require.NoError(t, err)
	q := fake.Authorize(t, authURL)
	require.NoError(
		t, st.CompleteAuthorization(t.Context(), q.Get("state"), q.Get("code"), q.Get("iss")),
	)
}

// An OAuth server takes no token: members authorize with it instead.
func TestConnectWithTokenOAuthServer(t *testing.T) {
	did := syntax.DID("did:plc:alice")
	s, row := newConnectedStore(t, mcpgatewaytest.New(t), did)
	require.ErrorIs(
		t,
		s.ConnectWithToken(t.Context(), did, row.OrgDID, row.Name, "token"),
		ErrTokenNotSupported,
	)
}

// The legacy OAuth columns keep their names, so the only schema change is
// integration_id.
func TestServerRowColumns(t *testing.T) {
	stmt := &gorm.Statement{DB: db_testutil.NewDB(t, Models())}
	require.NoError(t, stmt.Parse(&serverRow{}))
	require.ElementsMatch(t, []string{
		"org_did", "name", "description", "url", "auth_type", "integration_id", "generation",
		"oauth_resource", "oauth_issuer", "oauth_auth_url", "oauth_token_url",
		"oauth_iss_parameter_supported", "oauth_scopes", "oauth_client_id",
		"oauth_auth_style", "oauth_client_secret_enc", "created_at", "updated_at",
	}, stmt.Schema.DBNames)
	require.Equal(t, schema.String, stmt.Schema.FieldsByDBName["oauth_scopes"].DataType)
}

// A preset's integration names pear's app and stores neither its client ID
// nor its secret, so rotating the flags reaches every org's server.
func TestStorePresetServerStoresNoSecret(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	// Slack, served by fake.
	fixed := presetServers[PresetSlack]
	t.Cleanup(func() { presetServers[PresetSlack] = fixed })
	slack := fixed
	slack.URL = fake.URL
	presetServers[PresetSlack] = slack

	clientID := fake.RegisterClient(testCallback)
	secret, err := helpers.EncodeClientSecret("flag-secret")
	require.NoError(t, err)
	s, db := newTestStore(t,
		map[credentials.PresetID]credentials.PresetApp{
			"slack": {ClientID: clientID, Secret: secret},
		},
		WithPresetClients(map[Preset]PresetClient{
			PresetSlack: {ID: clientID, Secret: "flag-secret"},
		}),
	)
	org := syntax.DID("did:web:org.example.com")
	_, err = s.AddServer(t.Context(), org, NewServer{Name: "slack", Preset: PresetSlack})
	require.NoError(t, err)

	list, err := s.creds.ListIntegrations(t.Context(), org)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, credentials.PresetID("slack"), list[0].Preset)
	require.Empty(t, list[0].ClientID)
	require.True(t, list[0].HasSecret, "the flag's secret")
	var secretEnc string
	require.NoError(t, db.Raw(
		"SELECT secret_enc FROM credential_integrations WHERE id = ?", list[0].ID,
	).Scan(&secretEnc).Error)
	require.Empty(t, secretEnc)

	// Members sign in with the flag's client.
	connectRow(t, s, fake, "did:plc:alice", org, "slack")
}

func TestPresetCredentialsApp(t *testing.T) {
	for p, want := range map[Preset]credentials.PresetID{
		PresetGoogleDrive: "google", PresetGoogleCloud: "google",
		PresetGoogleCalendar: "google", PresetGmail: "google",
		PresetSlack: "slack", PresetGitHub: "",
	} {
		require.Equal(t, want, p.CredentialsApp(), p)
	}
}

func TestServerURLPattern(t *testing.T) {
	for u, want := range map[string]bool{
		"https://mcp.example.com":         true,
		"https://mcp.example.com/mcp?x=1": true,
		"http://localhost:8080/mcp":       true,
		"https://u:p@mcp.example.com/mcp": false,
		"ftp://mcp.example.com":           false,
		"https:///mcp":                    false,
		"https://mcp.example.com/a b":     false,
	} {
		require.Equal(t, want, serverURLPattern.MatchString(u), u)
	}
}
