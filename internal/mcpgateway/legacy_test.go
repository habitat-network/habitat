package mcpgateway

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
)

const (
	legacyOrg   = syntax.DID("did:web:org.example.com")
	legacyAlice = syntax.DID("did:plc:alice")
	legacyBob   = syntax.DID("did:plc:bob")
)

// legacyOAuthRow is an OAuth server row as pear stored it before
// integrations: fake's discovered endpoints and client in the oauth_
// columns, with secret encrypted with encrypt.TestKey.
func legacyOAuthRow(
	t *testing.T,
	fake *mcpgatewaytest.Server,
	name ServerName,
	clientID, secret string,
) serverRow {
	t.Helper()
	var preregistered *helpers.MCPOAuthClient
	if clientID != "" {
		preregistered = &helpers.MCPOAuthClient{ID: clientID}
	}
	ep, client, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, fake.URL, testCallback, preregistered,
	)
	require.NoError(t, err)
	clientID = client.ID
	row := serverRow{
		OrgDID:     legacyOrg,
		Name:       name,
		URL:        fake.URL,
		AuthType:   AuthTypeOAuth,
		Generation: "gen-" + string(name),
		OAuth: legacyOAuthColumns{
			Resource:              ep.Resource,
			Issuer:                ep.Issuer,
			AuthURL:               ep.AuthURL,
			TokenURL:              ep.TokenURL,
			IssParameterSupported: ep.IssParameterSupported,
			Scopes:                "read offline_access",
			ClientID:              clientID,
			AuthStyle:             int(oauth2.AuthStyleInParams),
		},
	}
	if secret != "" {
		row.OAuthClientSecretEnc, err = encrypt.EncryptCBOR(secret, encrypt.TestKey)
		require.NoError(t, err)
	}
	return row
}

// fakeToken has the fake issue tokens to clientID, playing the old gateway's
// authorization code flow.
func fakeToken(t *testing.T, fake *mcpgatewaytest.Server, clientID string) *oauth2.Token {
	t.Helper()
	ep, _, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, fake.URL, testCallback,
		&helpers.MCPOAuthClient{ID: clientID},
	)
	require.NoError(t, err)
	cfg := &oauth2.Config{
		ClientID: clientID,
		Endpoint: oauth2.Endpoint{
			AuthURL: ep.AuthURL, TokenURL: ep.TokenURL, AuthStyle: oauth2.AuthStyleInParams,
		},
		RedirectURL: testCallback,
	}
	verifier := oauth2.GenerateVerifier()
	resource := oauth2.SetAuthURLParam("resource", fake.URL)
	q := fake.Authorize(t, cfg.AuthCodeURL("state", oauth2.S256ChallengeOption(verifier), resource))
	tok, err := cfg.Exchange(t.Context(), q.Get("code"), oauth2.VerifierOption(verifier), resource)
	require.NoError(t, err)
	return tok
}

// putLegacyToken stores tok as the old vault did: under "org|server|did" in
// the mcp_oauth_tokens namespace, encrypted with encrypt.TestKey.
func putLegacyToken(
	t *testing.T,
	db *gorm.DB,
	row *serverRow,
	did syntax.DID,
	generation string,
	tok *oauth2.Token,
	ttl time.Duration,
) {
	t.Helper()
	kv, err := keyval.New(t.Context(), db)
	require.NoError(t, err)
	enc, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	require.NoError(t, enc.Namespace(legacyTokensNamespace).PutEncrypted(
		t.Context(),
		row.OrgDID.String()+"|"+string(row.Name)+"|"+did.String(),
		legacyToken{
			Generation:   generation,
			AccessToken:  tok.AccessToken,
			TokenType:    tok.TokenType,
			RefreshToken: tok.RefreshToken,
			Expiry:       tok.Expiry,
		},
		ttl,
	))
}

// echoAs calls the fake's echo tool on server name as did.
func echoAs(t *testing.T, s *store, did syntax.DID, name ServerName) error {
	t.Helper()
	server := &Server{OrgID: legacyOrg, Name: name}
	return WithSession(t.Context(), s, did, server,
		func(ctx context.Context, session *gomcp.ClientSession) error {
			_, err := session.CallTool(ctx, &gomcp.CallToolParams{
				Name: mcpgatewaytest.ToolName, Arguments: map[string]any{"text": "hi"},
			})
			return err
		})
}

func isConnected(t *testing.T, s *store, did syntax.DID, name ServerName) bool {
	t.Helper()
	list, err := s.ListServers(t.Context(), legacyOrg, did)
	require.NoError(t, err)
	for _, l := range list {
		if l.Server.Name == name {
			return l.Connected
		}
	}
	require.FailNow(t, "no server", name)
	return false
}

func integrationByID(
	t *testing.T,
	s *store,
	id credentials.IntegrationID,
) credentials.Integration {
	t.Helper()
	list, err := s.creds.ListIntegrations(t.Context(), legacyOrg)
	require.NoError(t, err)
	for _, in := range list {
		if in.ID == id {
			return in
		}
	}
	require.FailNow(t, "no integration", id)
	return credentials.Integration{}
}

// countLegacyTokens counts the old vault's entries.
func countLegacyTokens(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Table("key_values").
		Where("namespace = ?", legacyTokensNamespace).Count(&n).Error)
	return n
}

func TestMoveLegacyCredentialsCopiesClientAndTokens(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	oauthRow := legacyOAuthRow(t, fake, "linear", "", "s3cret")
	tokenRow := serverRow{
		OrgDID: legacyOrg, Name: "github", URL: fake.URL,
		AuthType: AuthTypeToken, Generation: "gen-github",
	}
	require.NoError(t, db.Create(&oauthRow).Error)
	require.NoError(t, db.Create(&tokenRow).Error)
	putLegacyToken(t, db, &oauthRow, legacyAlice, oauthRow.Generation,
		fakeToken(t, fake, oauthRow.OAuth.ClientID), keyval.NoExpiry)
	// A personal access token, which the fake accepts as any access token.
	pat := fakeToken(t, fake, oauthRow.OAuth.ClientID)
	putLegacyToken(t, db, &tokenRow, legacyBob, tokenRow.Generation,
		&oauth2.Token{AccessToken: pat.AccessToken, TokenType: "Bearer"}, keyval.NoExpiry)
	require.False(t, isConnected(t, s, legacyAlice, "linear"))

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	moved, err := s.getRow(t.Context(), legacyOrg, "linear")
	require.NoError(t, err)
	require.NotEmpty(t, moved.IntegrationID)
	integration := integrationByID(t, s, moved.IntegrationID)
	require.Equal(t, mcp.ID, integration.Provider)
	require.Equal(t, "mcp:linear", integration.Name)
	require.Equal(t, oauthRow.OAuth.ClientID, integration.ClientID)
	require.True(t, integration.HasSecret)
	require.Empty(t, integration.Preset)
	require.Equal(t, []string{"read", "offline_access"}, integration.Scopes)
	require.Equal(t, fake.URL, integration.Config["url"])

	require.True(t, isConnected(t, s, legacyAlice, "linear"))
	require.NoError(t, echoAs(t, s, legacyAlice, "linear"))
	// The refresh token moved too, and refreshes with the moved client.
	fake.ExpireAccessTokens()
	require.NoError(t, echoAs(t, s, legacyAlice, "linear"))
	require.Equal(t, 1, fake.RefreshCount())

	require.True(t, isConnected(t, s, legacyBob, "github"))
	tokenMoved, err := s.getRow(t.Context(), legacyOrg, "github")
	require.NoError(t, err)
	require.Empty(t, tokenMoved.IntegrationID)

	// The legacy columns and vault entries are left for the previous
	// revision.
	require.Equal(t, oauthRow.OAuth, moved.OAuth)
	require.Equal(t, oauthRow.OAuthClientSecretEnc, moved.OAuthClientSecretEnc)
	require.Equal(t, oauthRow.Generation, moved.Generation)
	require.EqualValues(t, 2, countLegacyTokens(t, db))
}

func TestMoveLegacyCredentialsIsIdempotent(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	row := legacyOAuthRow(t, fake, "linear", "", "")
	require.NoError(t, db.Create(&row).Error)
	putLegacyToken(t, db, &row, legacyAlice, row.Generation,
		fakeToken(t, fake, row.OAuth.ClientID), keyval.NoExpiry)

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))
	first, err := s.getRow(t.Context(), legacyOrg, "linear")
	require.NoError(t, err)
	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))
	second, err := s.getRow(t.Context(), legacyOrg, "linear")
	require.NoError(t, err)

	require.Equal(t, first.IntegrationID, second.IntegrationID)
	integrations, err := s.creds.ListIntegrations(t.Context(), legacyOrg)
	require.NoError(t, err)
	require.Len(t, integrations, 1)
	conns, err := s.creds.ListConnections(t.Context(), legacyOrg, legacyAlice)
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.NoError(t, echoAs(t, s, legacyAlice, "linear"))
}

// A member who disconnects after their token moved stays disconnected,
// though the vault entry it moved from is left behind.
func TestMoveLegacyCredentialsDoesNotUndoDisconnect(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	row := legacyOAuthRow(t, fake, "linear", "", "")
	require.NoError(t, db.Create(&row).Error)
	putLegacyToken(t, db, &row, legacyAlice, row.Generation,
		fakeToken(t, fake, row.OAuth.ClientID), keyval.NoExpiry)
	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))
	require.True(t, isConnected(t, s, legacyAlice, "linear"))

	require.NoError(t, s.DisconnectServer(t.Context(), legacyAlice, legacyOrg, "linear"))
	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	require.False(t, isConnected(t, s, legacyAlice, "linear"))
	conns, err := s.creds.ListConnections(t.Context(), legacyOrg, legacyAlice)
	require.NoError(t, err)
	require.Empty(t, conns)
	require.EqualValues(t, 1, countLegacyTokens(t, db))
}

// A member who already signed in through the credentials store keeps that
// connection rather than their older vault token.
func TestMoveLegacyCredentialsKeepsExistingConnection(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	row := legacyOAuthRow(t, fake, "linear", "", "")
	require.NoError(t, db.Create(&row).Error)
	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))
	connectRow(t, s, fake, legacyAlice, legacyOrg, "linear")
	before, err := s.creds.ListConnections(t.Context(), legacyOrg, legacyAlice)
	require.NoError(t, err)
	putLegacyToken(t, db, &row, legacyAlice, row.Generation,
		&oauth2.Token{AccessToken: "old", TokenType: "Bearer"}, keyval.NoExpiry)

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	after, err := s.creds.ListConnections(t.Context(), legacyOrg, legacyAlice)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.NoError(t, echoAs(t, s, legacyAlice, "linear"))
}

func TestMoveLegacyCredentialsSkipsStaleGeneration(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	row := legacyOAuthRow(t, fake, "linear", "", "")
	require.NoError(t, db.Create(&row).Error)
	tok := fakeToken(t, fake, row.OAuth.ClientID)
	// Issued for a server since removed and re-added under the same name.
	putLegacyToken(t, db, &row, legacyAlice, "gen-removed", tok, keyval.NoExpiry)
	// For a server that's gone.
	gone := serverRow{OrgDID: legacyOrg, Name: "gone"}
	putLegacyToken(t, db, &gone, legacyAlice, "gen-gone", tok, keyval.NoExpiry)
	// Expired, so the old vault no longer read it.
	putLegacyToken(t, db, &row, legacyBob, row.Generation, tok, -time.Minute)

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	require.False(t, isConnected(t, s, legacyAlice, "linear"))
	require.False(t, isConnected(t, s, legacyBob, "linear"))
	for _, did := range []syntax.DID{legacyAlice, legacyBob} {
		conns, err := s.creds.ListConnections(t.Context(), legacyOrg, did)
		require.NoError(t, err)
		require.Empty(t, conns)
	}
}

// A row whose client is pear's preset client becomes a preset integration,
// which names the flags' client and stores no secret of its own.
func TestMoveLegacyCredentialsMarksPresetClients(t *testing.T) {
	fake := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	clientID := fake.RegisterClient(testCallback)
	flagSecret, err := helpers.EncodeClientSecret("flag-secret")
	require.NoError(t, err)
	s, db := newTestStore(t,
		map[credentials.PresetID]credentials.PresetApp{
			AppSlack: {ClientID: clientID, Secret: flagSecret},
		},
		WithPresetClients(map[Preset]PresetClient{
			PresetSlack: {ID: clientID, Secret: "flag-secret"},
		}),
	)
	// The old gateway copied the preset's secret into the row.
	row := legacyOAuthRow(t, fake, "slack", clientID, "flag-secret")
	require.NoError(t, db.Create(&row).Error)
	putLegacyToken(t, db, &row, legacyAlice, row.Generation,
		fakeToken(t, fake, clientID), keyval.NoExpiry)

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	moved, err := s.getRow(t.Context(), legacyOrg, "slack")
	require.NoError(t, err)
	integration := integrationByID(t, s, moved.IntegrationID)
	require.Equal(t, AppSlack, integration.Preset)
	require.Empty(t, integration.ClientID)
	var secretEnc string
	require.NoError(t, db.Raw(
		"SELECT secret_enc FROM credential_integrations WHERE id = ?", integration.ID,
	).Scan(&secretEnc).Error)
	require.Empty(t, secretEnc)
	require.NoError(t, echoAs(t, s, legacyAlice, "slack"))
}

// A server or token that fails to move is skipped, not an error, so it can't
// block migrations, and the others still move.
func TestMoveLegacyCredentialsSkipsFailures(t *testing.T) {
	fake := mcpgatewaytest.New(t)
	s, db := newTestStore(t, nil)
	broken := legacyOAuthRow(t, fake, "broken", "", "")
	broken.OAuthClientSecretEnc = "not-a-ciphertext"
	good := legacyOAuthRow(t, fake, "linear", "", "s3cret")
	require.NoError(t, db.Create(&broken).Error)
	require.NoError(t, db.Create(&good).Error)
	tok := fakeToken(t, fake, good.OAuth.ClientID)
	putLegacyToken(t, db, &broken, legacyAlice, broken.Generation, tok, keyval.NoExpiry)
	putLegacyToken(t, db, &good, legacyAlice, good.Generation, tok, keyval.NoExpiry)
	// A vault entry that doesn't decrypt.
	require.NoError(t, db.Exec(
		"INSERT INTO key_values (namespace, key, value, expires_at) VALUES (?, ?, ?, ?)",
		legacyTokensNamespace, legacyOrg.String()+"|linear|did:plc:bob",
		[]byte(`"garbage"`), time.Now().Add(time.Hour),
	).Error)

	require.NoError(t, s.MoveLegacyCredentials(t.Context(), encrypt.TestKey))

	require.True(t, isConnected(t, s, legacyAlice, "linear"))
	require.False(t, isConnected(t, s, legacyAlice, "broken"))
	stillBroken, err := s.getRow(t.Context(), legacyOrg, "broken")
	require.NoError(t, err)
	require.Empty(t, stillBroken.IntegrationID)
	require.Equal(t, broken.OAuth, stillBroken.OAuth)
	require.Equal(t, broken.OAuthClientSecretEnc, stillBroken.OAuthClientSecretEnc)
	require.False(t, isConnected(t, s, legacyBob, "linear"))
	require.EqualValues(t, 3, countLegacyTokens(t, db))
}
