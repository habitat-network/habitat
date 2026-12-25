package oauthserver

import (
	"net/http"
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
	xoauth2 "golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/scope"
)

const mcpTestBase = mcpTestOrigin + MCPResourcePath

func TestCanonicalResource(t *testing.T) {
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: "did:plc:org", Handle: "org.example.com"})
	o := &OAuthServer{issuer: mcpTestOrigin, directory: dir}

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
	o := &OAuthServer{issuer: mcpTestOrigin, directory: identity.NewMockDirectory()}
	logs := captureLogs(t)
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
				grantedAudience(tt.client, tt.requested, tt.scopes, mcpTestBase),
			)
		})
	}
}

func TestAudienceStrategy(t *testing.T) {
	strategy := audienceStrategy(mcpTestBase)
	require.NoError(t, strategy(nil, nil))
	require.NoError(t, strategy(nil, []string{mcpTestBase, mcpTestBase + "/did:plc:org"}))
	for _, audience := range []string{mcpTestOrigin, mcpTestBase + "x", "https://other.example/mcp"} {
		require.ErrorIs(
			t, strategy(nil, []string{mcpTestBase, audience}), fosite.ErrInvalidRequest, audience,
		)
	}
}

// The audience asked for at the MCP door is in the first token and in the
// refreshed one.
func TestTokenAudienceMCP(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	// The directory resolves every handle to this DID.
	org := mcpTestBase + "/did:web:example.did.com"

	for name, tt := range map[string]struct {
		params url.Values
		want   string
	}{
		"an org's DID":    {url.Values{"resource": {org}}, org},
		"an org's handle": {url.Values{"resource": {mcpTestBase + "/org.example.com"}}, org},
		"no resource":     {url.Values{"resource": nil}, mcpTestBase},
		"fosite's own audience parameter doesn't count": {
			url.Values{"resource": nil, "audience": {mcpTestBase + "/did:plc:other"}}, mcpTestBase,
		},
		"nor beside a resource": {
			url.Values{"resource": {org}, "audience": {mcpTestBase + "/did:plc:other"}}, org,
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
			for k, v := range tt.params {
				q[k] = v
			}
			loc := ts.authorizeWith(t, q)
			ts.requireTokenAudience(t, q, loc.Query().Get("code"), tt.want)
		})
	}
}

// requireTokenAudience exchanges the code that answered the request q, and
// checks the audience of the first token and of the refreshed one.
func (ts *mcpTestServer) requireTokenAudience(
	t *testing.T, q url.Values, code, want string,
) {
	t.Helper()
	status, tok := ts.token(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": q["client_id"],
		"redirect_uri": q["redirect_uri"], "code_verifier": {mcpTestVerifier},
	})
	require.Equal(t, http.StatusOK, status, tok)
	require.Equal(t, []string{want}, ts.TokenAudience(tok["access_token"].(string)))

	status, tok = ts.token(t, url.Values{
		"grant_type": {"refresh_token"}, "client_id": q["client_id"],
		"refresh_token": {tok["refresh_token"].(string)},
	})
	require.Equal(t, http.StatusOK, status, tok)
	require.Equal(t, []string{want}, ts.TokenAudience(tok["access_token"].(string)))
}

// A client with a metadata document can use the MCP door too, and its token
// goes no further than the org it asked for.
func TestTokenAudienceMetadataClientAtMCPDoor(t *testing.T) {
	ts := setupMCPTest(t)
	app := newTestClientApp(t, "atproto mcp")
	org := mcpTestBase + "/did:web:example.did.com"
	q := mcpAuthorizeQuery(mcpTestOrigin, app.clientID())
	q.Set("redirect_uri", app.redirectURI())
	q.Set("scope", "atproto mcp")
	q.Set("resource", org)

	loc := ts.authorizeWith(t, q)

	ts.requireTokenAudience(t, q, loc.Query().Get("code"), org)
}

// The MCP door names its own issuer to every client, and its tokens are for
// /mcp also when no scope is. Consent says so.
func TestMetadataClientAtMCPDoorIsAnsweredByIt(t *testing.T) {
	ts := setupMCPTest(t)
	app := newTestClientApp(t, "atproto")
	q := mcpAuthorizeQuery(mcpTestOrigin, app.clientID())
	q.Set("redirect_uri", app.redirectURI())
	q.Set("scope", "atproto")
	q.Del("resource")

	ts.startAuthorizeWith(t, q)
	consent := ts.browser.get(
		ts.submitHandle(t, mcpTestDID).header.Get("X-Inertia-Location"),
	)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	ts.browser.visit(consent.url.String()).AssertProp("described", []scope.Description{
		{Scope: "atproto", Resource: "atproto"}, {Scope: scope.MCP, Resource: "mcp"},
	})
	loc := approveRequest(t, ts.browser, requestOf(t, consent.url))
	require.Equal(t, ts.MCPIssuer(), loc.Query().Get("iss"))
	ts.requireTokenAudience(t, q, loc.Query().Get("code"), mcpTestBase)

	q.Set("scope", "transition:generic")
	ts.browser.get(MCPAuthorizePath + "?" + q.Encode())
	refused := app.callbacks[len(app.callbacks)-1]
	require.Equal(t, "invalid_scope", refused.Get("error"))
	require.Equal(t, ts.MCPIssuer(), refused.Get("iss"))
}

// At the atproto door the scope decides, and naming an audience changes
// nothing.
func TestTokenAudienceAtproto(t *testing.T) {
	for name, tt := range map[string]struct {
		scopes []string
		params url.Values
		want   []string
	}{
		"with an MCP scope": {[]string{"atproto", "mcp"}, nil, []string{mcpTestBase}},
		"with an MCP scope, naming an org": {
			[]string{"atproto", "mcp"},
			url.Values{"audience": {mcpTestBase + "/did:plc:org"}},
			[]string{mcpTestBase},
		},
		"without": {[]string{"atproto"}, nil, nil},
		"without, naming one": {
			[]string{"atproto"}, url.Values{"audience": {mcpTestBase}}, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBrowserFixture(t)
			f.app = newTestClientApp(t, strings.Join(tt.scopes, " "))
			flow := f.newFlow("client-state")
			flow.config.Scopes = tt.scopes
			b := newTestBrowser(t, f.srv)
			consent := b.get(unpushedURL(t, flow, tt.params))
			require.Equal(t, consentPath, consent.url.Path, consent.body)
			loc := approveRequest(t, b, requestOf(t, consent.url))

			tok := f.exchange(t, flow, loc.Query().Get("code"))
			require.ElementsMatch(t, tt.want, f.o.TokenAudience(tok.AccessToken))
			tok = f.refresh(t, flow, tok.RefreshToken)
			require.ElementsMatch(t, tt.want, f.o.TokenAudience(tok.AccessToken))
		})
	}
}

// A registered client can use the atproto door too, where the audience it
// names has not been checked.
func TestTokenAudienceRegisteredClientAtAtprotoDoor(t *testing.T) {
	f := newBrowserFixture(t)
	registerTestClient(t, f.o, "registered", []string{f.app.redirectURI()})
	named := url.Values{
		"client_id": {"registered"}, "scope": {""},
		"audience": {mcpTestBase + "/org.example.com"},
	}

	for name, start := range map[string]func(*testing.T, pkceFlow) string{
		"authorize": func(t *testing.T, flow pkceFlow) string {
			return unpushedURL(t, flow, named)
		},
		"par": func(t *testing.T, flow pkceFlow) string { return f.parWith(t, flow, named) },
	} {
		t.Run(name, func(t *testing.T) {
			flow := f.newFlow("client-state")
			flow.config.ClientID = "registered"
			b := newTestBrowser(t, f.srv)
			consent := b.get(start(t, flow))
			require.Equal(t, consentPath, consent.url.Path, consent.body)
			loc := approveRequest(t, b, requestOf(t, consent.url))

			tok := f.exchange(t, flow, loc.Query().Get("code"))
			require.Equal(t, []string{mcpTestBase}, f.o.TokenAudience(tok.AccessToken))
		})
	}
}

func TestTokenAudienceGroup(t *testing.T) {
	for name, tt := range map[string]struct {
		held []string
		want []string
	}{
		"a member who may hold the MCP scope": {[]string{"atproto", "mcp"}, []string{mcpTestBase}},
		"one whose roles don't grant it":      {[]string{"atproto"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCredentialConsent(t, fakeGroups{held: tt.held}, nil, "mcp")
			tok := c.token(t, nil)
			require.ElementsMatch(t, tt.want, c.f.o.TokenAudience(tok.AccessToken))
		})
	}
}

func TestTokenAudienceUnreadable(t *testing.T) {
	require.Nil(t, (&OAuthServer{}).TokenAudience("not a token"))
}

// A refresh token issued before audiences were recorded keeps working, and
// gains the audience a new sign-in would get.
func TestRefreshGrantsMCPAudienceToOldSessions(t *testing.T) {
	ts := setupMCPTest(t)
	strategy := oauth2.NewHMACSHAStrategy(&hmac.HMACStrategy{Config: ts.config}, ts.config)

	for name, tt := range map[string]struct {
		clientID, scopes string
		want             []string
	}{
		"registered client": {ts.register(t), "", []string{mcpTestBase}},
		"MCP scope": {
			newTestClientApp(t, "atproto mcp").clientID(), "atproto mcp", []string{mcpTestBase},
		},
		"no MCP scope": {newTestClientApp(t, "atproto").clientID(), "atproto", nil},
	} {
		t.Run(name, func(t *testing.T) {
			refresh, signature, err := strategy.GenerateRefreshToken(t.Context(), nil)
			require.NoError(t, err)
			require.NoError(t, ts.storage.kv.Put(t.Context(), refreshKey(signature), refreshRecord{
				ClientID:  tt.clientID,
				Subject:   mcpTestDID,
				Scopes:    tt.scopes,
				ExpiresAt: time.Now().Add(time.Hour),
			}, time.Hour))

			status, tok := ts.token(t, url.Values{
				"grant_type": {"refresh_token"}, "client_id": {tt.clientID},
				"refresh_token": {refresh},
			})
			require.Equal(t, http.StatusOK, status, tok)
			require.ElementsMatch(t, tt.want, ts.TokenAudience(tok["access_token"].(string)))
		})
	}
}

// unpushedURL starts flow at the authorize endpoint without pushing it, with
// extra parameters.
func unpushedURL(t *testing.T, flow pkceFlow, extra url.Values) string {
	t.Helper()
	return authorizeURL(t, flow.config.AuthCodeURL(
		flow.state,
		xoauth2.S256ChallengeOption(flow.verifier),
		xoauth2.SetAuthURLParam("login_hint", testPerson),
	), extra)
}
