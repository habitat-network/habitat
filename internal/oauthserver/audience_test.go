package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/token/hmac"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/telemetry/testutil"
)

const mcpTestBase = testIssuer + MCPResourcePath

func TestCanonicalResource(t *testing.T) {
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: "did:plc:org", Handle: "org.example.com"})
	o := &OAuthServer{issuer: testIssuer, directory: dir}

	for resource, want := range map[string]string{
		mcpTestBase:                      mcpTestBase,
		mcpTestBase + "/":                mcpTestBase,
		mcpTestBase + "/did:plc:org":     mcpTestBase + "/did:plc:org",
		mcpTestBase + "/did:plc:org/":    mcpTestBase + "/did:plc:org",
		mcpTestBase + "/org.example.com": mcpTestBase + "/did:plc:org",
	} {
		got, ok := o.canonicalResource(t.Context(), resource)
		require.True(t, ok, resource)
		require.Equal(t, want, got, resource)
	}
	for _, resource := range []string{
		mcpTestBase + "/unknown.example.com",
		mcpTestBase + "x",
		mcpTestBase + "/a/b",
		"https://other.example/mcp",
	} {
		_, ok := o.canonicalResource(t.Context(), resource)
		require.False(t, ok, resource)
	}
}

// A directory outage must not look like a client naming an unknown org.
func TestCanonicalResourceLogsFailedLookup(t *testing.T) {
	o := &OAuthServer{issuer: testIssuer, directory: identity.NewMockDirectory()}
	logs := testutil.CaptureLogs(t)
	_, ok := o.canonicalResource(t.Context(), mcpTestBase+"/unknown.example.com")
	require.False(t, ok)
	require.Contains(t, logs.String(), "level=WARN")
	require.Contains(t, logs.String(), "handle=unknown.example.com")
	require.Contains(t, logs.String(), identity.ErrHandleNotFound.Error())
}

func TestGrantedAudience(t *testing.T) {
	registered := &dynamicClient{RegisteredClient: &RegisteredClient{}}
	metadata := &client{&oauth.ClientMetadata{}}
	org := []string{mcpTestBase + "/did:plc:org"}
	base := []string{mcpTestBase}

	for name, tt := range map[string]struct {
		client            fosite.Client
		requested, scopes []string
		want              []string
	}{
		"registered, naming an org":  {registered, org, nil, org},
		"registered, naming nothing": {registered, nil, nil, base},
		"metadata with an MCP scope": {metadata, nil, []string{"atproto", "mcp"}, base},
		"metadata with an MCP scope, naming an org": {
			metadata, org, []string{"atproto", "mcp"}, org,
		},
		"metadata without":                {metadata, nil, []string{"atproto"}, nil},
		"metadata without, naming an org": {metadata, org, []string{"atproto"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(
				t,
				tt.want,
				grantedAudience(doorOf(tt.client, ATProto), tt.requested, tt.scopes, mcpTestBase),
			)
		})
	}
}

func TestAudienceStrategy(t *testing.T) {
	strategy := audienceStrategy(mcpTestBase)
	require.NoError(t, strategy(nil, nil))
	require.NoError(t, strategy(nil, []string{mcpTestBase, mcpTestBase + "/did:plc:org"}))
	for _, audience := range []string{testIssuer, mcpTestBase + "x", "https://other.example/mcp"} {
		require.ErrorIs(
			t, strategy(nil, []string{mcpTestBase, audience}), fosite.ErrInvalidRequest, audience,
		)
	}
}

func TestTokenAudienceUnreadable(t *testing.T) {
	require.Nil(t, (&OAuthServer{}).TokenAudience("not a token"))
}

// A refresh token issued before audiences were recorded keeps working, and
// gains the audience a new sign-in would get.
func TestRefreshGrantsMCPAudienceToOldSessions(t *testing.T) {
	o := newTestServer(t)
	strategy := oauth2.NewHMACSHAStrategy(&hmac.HMACStrategy{Config: o.config}, o.config)
	registerTestClient(t, o, "registered", []string{"http://127.0.0.1/callback"})
	// A client of this kind has no document to fetch.
	metadata := func(scopes string) string {
		return "http://localhost/?" + url.Values{
			"redirect_uri": {"http://127.0.0.1/callback"}, "scope": {scopes},
		}.Encode()
	}

	for name, tt := range map[string]struct {
		clientID, scopes string
		want             []string
	}{
		"registered client": {"registered", "", []string{mcpTestBase}},
		"MCP scope": {
			metadata("atproto mcp"), "atproto mcp", []string{mcpTestBase},
		},
		"no MCP scope": {metadata("atproto"), "atproto", nil},
	} {
		t.Run(name, func(t *testing.T) {
			refresh, signature, err := strategy.GenerateRefreshToken(t.Context(), nil)
			require.NoError(t, err)
			require.NoError(t, o.storage.kv.Put(t.Context(), refreshKey(signature), refreshRecord{
				ClientID:  tt.clientID,
				Subject:   "did:plc:person",
				Scopes:    tt.scopes,
				ExpiresAt: time.Now().Add(time.Hour),
			}, time.Hour))

			r := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
				"grant_type": {"refresh_token"}, "client_id": {tt.clientID},
				"refresh_token": {refresh},
			}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			o.HandleToken(w, r)
			require.Equal(t, http.StatusOK, w.Code, w.Body)
			var tok struct {
				AccessToken string `json:"access_token"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&tok))
			require.ElementsMatch(t, tt.want, o.TokenAudience(tok.AccessToken))
		})
	}
}
