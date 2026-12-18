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

// newTestStore returns a store over a fresh database.
func newTestStore(t *testing.T) (*store, *gorm.DB) {
	t.Helper()
	db := db_testutil.NewDB(t, Models(), credentials.Models(), keyval.Models())
	reg, err := credentials.NewRegistry(mcp.New())
	require.NoError(t, err)
	creds, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg,
		credentials.WithMembership(allMembers{}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	s, err := NewStore(db, creds, reg, noOrgs{}, http.DefaultClient, testCallback)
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
	st, _ := newTestStore(t)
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
// client_id and provider.
func TestServerRowColumns(t *testing.T) {
	stmt := &gorm.Statement{DB: db_testutil.NewDB(t, Models())}
	require.NoError(t, stmt.Parse(&serverRow{}))
	require.ElementsMatch(t, []string{
		"org_did", "name", "description", "url", "auth_type", "client_id", "provider",
		"generation",
		"oauth_resource", "oauth_issuer", "oauth_auth_url", "oauth_token_url",
		"oauth_iss_parameter_supported", "oauth_scopes", "oauth_client_id",
		"oauth_auth_style", "oauth_client_secret_enc", "created_at", "updated_at",
	}, stmt.Schema.DBNames)
	require.Equal(t, schema.String, stmt.Schema.FieldsByDBName["oauth_scopes"].DataType)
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

// The database holds an org to one server per provider, and any number of
// custom servers.
func TestServerRowOneServerPerProvider(t *testing.T) {
	st, _ := newTestStore(t)
	org := syntax.DID("did:web:org.example.com")
	insert := func(name ServerName, provider credentials.ProviderID) error {
		return st.db.WithContext(t.Context()).Create(&serverRow{
			OrgDID: org, Name: name, URL: "https://x.example.com/mcp",
			AuthType: AuthTypeToken, Provider: provider, Generation: "g",
		}).Error
	}
	require.NoError(t, insert("a", ""))
	require.NoError(t, insert("b", ""))
	require.NoError(t, insert("c", "github.com"))
	require.ErrorIs(t, insert("d", "github.com"), gorm.ErrDuplicatedKey)
}
