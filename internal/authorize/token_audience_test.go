package authorize

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	xoauth2 "golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/scope"
)

const mcpTestBase = mcpTestOrigin + oauthserver.MCPResourcePath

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
	ts.browser.get(oauthserver.MCPAuthorizePath + "?" + q.Encode())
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
	clientID := f.registerApp(t).config.ClientID
	named := url.Values{
		"client_id": {clientID}, "scope": {""},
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
			flow.config.ClientID = clientID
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
