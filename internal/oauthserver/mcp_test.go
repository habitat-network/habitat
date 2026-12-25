package oauthserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

const (
	mcpTestOrigin   = "https://habitat.example"
	mcpTestRedirect = "http://127.0.0.1:9/callback"
	mcpTestVerifier = "test-verifier-test-verifier-test-verifier-1234567"
	// mcpTestDID is the DID the dummy PDS always issues tokens for (see
	// pdsoauth.DummyOAuthClient.ExchangeCode); the handle prompt is given
	// this DID directly as the "handle" to sign in with.
	mcpTestDID = "did:web:example.did.com"
)

// mcpTestServer wires an OAuthServer's MCP-shaped endpoints, plus the shared
// /oauth-callback and /oauth/token endpoints the MCP sign-in flow lands on,
// onto an httptest.Server, mirroring how cmd/pear/main.go mounts them.
type mcpTestServer struct {
	*OAuthServer
	http    *httptest.Server
	client  *http.Client
	browser *testBrowser
	pds     *login_testutil.PassthroughProvider
	// request is the request key of the handle prompt startAuthorize
	// reached.
	request string
}

func setupMCPTest(t *testing.T) *mcpTestServer {
	t.Helper()
	key, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(key)
	require.NoError(t, err)
	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := login_testutil.NewPassthroughProvider(t)
	srv, err := NewOAuthServer(
		secret,
		&login.Router{Pds: pds},
		dummyDir,
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		mcpTestOrigin,
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
	)
	require.NoError(t, err)

	httpServer := newOAuthTestServer(t, srv, nil)
	pds.RedirectURI = httpServer.URL + "/oauth-callback"

	browser := newTestBrowser(t, httpServer)
	client := *httpServer.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &mcpTestServer{
		OAuthServer: srv,
		http:        httpServer,
		client:      &client,
		browser:     browser,
		pds:         pds,
	}
}

func (ts *mcpTestServer) register(t *testing.T) string {
	t.Helper()
	body, err := json.Marshal(
		map[string]any{"redirect_uris": []string{mcpTestRedirect}, "client_name": "Test MCP"},
	)
	require.NoError(t, err)
	resp, err := ts.client.Post(
		ts.http.URL+MCPRegisterPath,
		"application/json",
		bytes.NewReader(body),
	)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	var out struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.NotEmpty(t, out.ClientID)
	return out.ClientID
}

func mcpAuthorizeQuery(origin, clientID string) url.Values {
	challenge := sha256.Sum256([]byte(mcpTestVerifier))
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {mcpTestRedirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"state":                 {"client-state-123"},
		"resource":              {origin + MCPResourcePath},
	}
}

func (ts *mcpTestServer) startAuthorize(t *testing.T, clientID string) {
	t.Helper()
	ts.startAuthorizeWith(t, mcpAuthorizeQuery(mcpTestOrigin, clientID))
}

// startAuthorizeWith is startAuthorize for a request with the parameters q.
func (ts *mcpTestServer) startAuthorizeWith(t *testing.T, q url.Values) {
	t.Helper()
	res := ts.browser.step(MCPAuthorizePath + "?" + q.Encode())
	require.Equal(t, http.StatusSeeOther, res.status)
	loc, err := url.Parse(res.header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	ts.request = requestOf(t, loc)
	// The browser loads the prompt, which is where a rejected handle is sent
	// back to.
	page := ts.browser.get(loc.String())
	require.Equal(t, http.StatusOK, page.status, page.body)
}

// submitHandle posts the handle prompt's form as pear-pages does.
func (ts *mcpTestServer) submitHandle(t *testing.T, handle string) landing {
	t.Helper()
	return ts.browser.inertiaPost(MCPAuthorizeSubmitPath, url.Values{
		"request": {ts.request},
		"handle":  {handle},
	})
}

// authorize drives the flow from the client's initial authorize request
// through the handle prompt, the (fake) PDS login and consent, and returns the
// location that leads back to the MCP client with an authorization code.
// The location mcpAuthorizeSubmit returns points at the passthrough
// login provider's own test server, which immediately redirects again to
// this server's /oauth-callback — hence the two hops.
func (ts *mcpTestServer) authorize(t *testing.T, clientID string) *url.URL {
	t.Helper()
	return ts.authorizeWith(t, mcpAuthorizeQuery(mcpTestOrigin, clientID))
}

// authorizeWith is authorize for a request with the parameters q.
func (ts *mcpTestServer) authorizeWith(t *testing.T, q url.Values) *url.URL {
	t.Helper()
	ts.startAuthorizeWith(t, q)
	submitted := ts.submitHandle(t, mcpTestDID)
	require.Equal(t, http.StatusConflict, submitted.status, submitted.body)
	toPDS := ts.browser.step(submitted.header.Get("X-Inertia-Location"))
	require.Equal(t, http.StatusSeeOther, toPDS.status)
	consent := ts.browser.get(toPDS.header.Get("Location"))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	return approveRequest(t, ts.browser, requestOf(t, consent.url))
}

func (ts *mcpTestServer) token(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := ts.client.PostForm(ts.http.URL+MCPTokenPath, form)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return resp.StatusCode, out
}

func TestMCPOAuthFullFlow(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)

	loc := ts.authorize(t, clientID)
	require.Equal(t, mcpTestRedirect, loc.Scheme+"://"+loc.Host+loc.Path)
	require.Equal(t, "client-state-123", loc.Query().Get("state"))
	require.Equal(t, ts.MCPIssuer(), loc.Query().Get("iss"))
	code := loc.Query().Get("code")
	require.NotEmpty(t, code)

	status, tok := ts.token(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {mcpTestRedirect}, "code_verifier": {mcpTestVerifier},
	})
	require.Equal(t, http.StatusOK, status, tok)
	require.Equal(t, "Bearer", tok["token_type"])
	require.InDelta(t, 900, tok["expires_in"], 1) // fosite rounds to whole seconds
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	require.NotEmpty(t, access)
	require.NotEmpty(t, refresh)

	cred, ok, err := ts.ValidateRaw(t.Context(), access)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, mcpTestDID, cred.Subject.String())

	t.Run("refresh token grant issues a valid token", func(t *testing.T) {
		status, tok := ts.token(t, url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID},
		})
		require.Equal(t, http.StatusOK, status, tok)
		cred, ok, err := ts.ValidateRaw(t.Context(), tok["access_token"].(string))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, mcpTestDID, cred.Subject.String())
	})

	t.Run("authorization code is single use", func(t *testing.T) {
		status, _ := ts.token(t, url.Values{
			"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
			"redirect_uri": {mcpTestRedirect}, "code_verifier": {mcpTestVerifier},
		})
		require.NotEqual(t, http.StatusOK, status)
	})
}

func TestTokenErrorsHoldNoDebugText(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	status, body := ts.token(t, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {"unknown.token"},
		"client_id":     {clientID},
	})
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", body["error"])
	require.NotContains(t, body["error_description"], "keyval")
	require.NotContains(t, body["error_description"], "The refresh token can not be found.")
	require.NotContains(t, body, "error_debug")
}

func TestMCPOAuthWrongPKCEVerifierRejected(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	loc := ts.authorize(t, clientID)
	status, _ := ts.token(t, url.Values{
		"grant_type": {
			"authorization_code",
		},
		"code":      {loc.Query().Get("code")},
		"client_id": {clientID},
		"redirect_uri": {
			mcpTestRedirect,
		},
		"code_verifier": {"a-different-verifier-a-different-verifier-1234567"},
	})
	require.NotEqual(t, http.StatusOK, status)
}

// authorizeOutcome is either the pear-pages redirect for a valid request, or
// an OAuth error. Fosite reports most validation failures as a redirect back
// to the client's own redirect_uri with error query params (same status as
// success), so the two are told apart by where the redirect points, not by
// status code.
func (ts *mcpTestServer) authorizeOutcome(
	t *testing.T,
	q url.Values,
) (toPage bool, errorCode string) {
	t.Helper()
	resp, err := ts.client.Get(ts.http.URL + MCPAuthorizePath + "?" + q.Encode())
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	if resp.StatusCode != http.StatusSeeOther {
		return false, ""
	}
	loc, err := resp.Location()
	require.NoError(t, err)
	if loc.Path == MCPAuthorizePagePath {
		return true, ""
	}
	return false, loc.Query().Get("error")
}

func TestMCPOAuthAuthorizeValidation(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)

	check := func(mutate func(url.Values)) (bool, string) {
		q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
		mutate(q)
		return ts.authorizeOutcome(t, q)
	}
	toPage, _ := check(func(url.Values) {})
	require.True(t, toPage)

	toPage, errCode := check(func(q url.Values) { q.Del("code_challenge") })
	require.False(t, toPage, "PKCE is required")
	require.Equal(t, "invalid_request", errCode)

	toPage, errCode = check(func(q url.Values) { q.Set("resource", "https://other.example/mcp") })
	require.False(t, toPage)
	require.Equal(t, "invalid_request", errCode)

	// An unregistered redirect_uri or client_id can't be redirected to at all.
	resp, err := ts.client.Get(ts.http.URL + MCPAuthorizePath + "?" + func() string {
		q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
		q.Set("redirect_uri", "http://127.0.0.1:9/other")
		return q.Encode()
	}())
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.NotEqual(t, http.StatusSeeOther, resp.StatusCode)

	resp, err = ts.client.Get(ts.http.URL + MCPAuthorizePath + "?" + func() string {
		q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
		q.Set("client_id", "mcp-unknown")
		return q.Encode()
	}())
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.NotEqual(t, http.StatusSeeOther, resp.StatusCode)
}

func TestMCPOAuthHandlePromptErrors(t *testing.T) {
	ts := setupMCPTest(t)
	ts.startAuthorize(t, ts.register(t))

	for handle, message := range map[string]string{
		"not a valid handle or did": signin.MsgAccountNotFound,
		"":                          "Enter your handle.",
	} {
		submitted := ts.submitHandle(t, handle)
		require.Equal(t, http.StatusFound, submitted.status, "%q is sent back", handle)
		back, err := url.Parse(submitted.header.Get("Location"))
		require.NoError(t, err)
		require.Equal(t, MCPAuthorizePagePath, back.Path)
		ts.browser.visit(back.String()).
			AssertInertia("login/mcp").
			AssertProp("errors", map[string]string{"handle": message})
	}
}

// A group signs in through its members, so its own handle gets no further than
// the prompt.
func TestMCPOAuthHandlePromptRefusesAGroup(t *testing.T) {
	ts := setupMCPTest(t)
	ts.startAuthorize(t, ts.register(t))

	submitted := ts.submitHandle(t, testGroup.String())

	require.Equal(t, http.StatusFound, submitted.status, submitted.body)
	require.Empty(t, submitted.header.Get("X-Inertia-Location"))
	require.Empty(t, ts.pds.LoginID, "the provider was asked to sign it in")
	ts.browser.visit(submitted.header.Get("Location")).
		AssertInertia("login/mcp").
		AssertProp("errors", map[string]string{
			"handle": "Sign in as a person, not an organization.",
		})
	// The chooser asks for a sign-in when no one is signed in.
	chooser := redirectOf(t, ts.browser.step(signin.ChoosePath))
	require.Equal(t, signin.PagePath, chooser.Path)
}

// The session remembers the last prompt loaded, which is the other tab's, and
// this submit has no Referer to say otherwise.
func TestMCPOAuthHandlePromptErrorStaysInItsTab(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	ts.startAuthorize(t, clientID)
	first := ts.request
	ts.startAuthorize(t, clientID)
	require.NotEqual(t, first, ts.request)

	ts.request = first
	submitted := ts.submitHandle(t, "")

	require.Equal(t, pagePath(MCPAuthorizePagePath, first), submitted.header.Get("Location"))
}

func TestMCPOAuthRegisterValidation(t *testing.T) {
	ts := setupMCPTest(t)
	for name, body := range map[string]map[string]any{
		"no redirect uris":       {},
		"non-loopback http":      {"redirect_uris": []string{"http://evil.example/cb"}},
		"javascript scheme":      {"redirect_uris": []string{"javascript:alert(1)"}},
		"https without a host":   {"redirect_uris": []string{"https:///evil.example/cb"}},
		"unsupported grant type": {"redirect_uris": []string{mcpTestRedirect}, "grant_types": []string{"password"}},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			resp, err := ts.client.Post(
				ts.http.URL+MCPRegisterPath,
				"application/json",
				bytes.NewReader(b),
			)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusBadRequest, resp.StatusCode)
			require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		})
	}
	// Native app custom schemes and https are fine.
	for _, uri := range []string{"cursor://anysphere.cursor/callback", "https://claude.ai/api/mcp/auth_callback"} {
		require.NoError(t, validateRedirectURI(uri))
	}
}

func TestMCPOAuthMetadata(t *testing.T) {
	ts := setupMCPTest(t)
	resp, err := ts.client.Get(ts.http.URL + MCPMetadataPath)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var md map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&md))
	require.Equal(t, mcpTestOrigin+"/mcp", md["issuer"])
	require.Equal(t, mcpTestOrigin+MCPRegisterPath, md["registration_endpoint"])
	require.Equal(t, mcpTestOrigin+MCPAuthorizePath, md["authorization_endpoint"])
	require.NotContains(t, md, "scopes_supported", "clients shouldn't be told to request a scope")
}

func TestRedirectTarget(t *testing.T) {
	registered := &dynamicClient{RegisteredClient: &RegisteredClient{}}
	for name, tt := range map[string]struct {
		client   fosite.Client
		redirect string
		want     string
	}{
		"https":           {registered, "https://claude.ai/api/cb", "claude.ai"},
		"loopback":        {registered, "http://127.0.0.1:9/callback", "127.0.0.1"},
		"custom scheme":   {registered, "cursor://anysphere.mcp/cb", "cursor://anysphere.mcp"},
		"scheme only":     {registered, "com.example.app:/cb", "com.example.app:"},
		"metadata client": {&client{&oauth.ClientMetadata{}}, "https://app.example/cb", "app.example"},
		"userinfo":        {registered, "https://claude.ai@evil.example/cb", "evil.example"},
		"port":            {registered, "https://claude.ai:8443/cb", "claude.ai"},
		"IPv6":            {registered, "https://[::1]:9/cb", "::1"},
		// Registration refuses this now, but a client may have it from before.
		"no host": {registered, "https:///evil.example/cb", "https:///evil.example/cb"},
		// The "а" is Cyrillic.
		"lookalike host": {registered, "https://cl\u0430ude.ai/cb", "xn--clude-5ve.ai"},
		"lookalike native": {
			registered, "cursor://cl\u0430ude.ai:9/cb", "cursor://xn--clude-5ve.ai:9",
		},
		"bidi override": {
			registered, "https://claude.ai%E2%80%AE.example/cb", `claude.ai\u202e.example`,
		},
		// A browser drops the space too, and does go to claude.ai.
		"zero width space": {registered, "http://cla%E2%80%8Bude.ai/cb", "claude.ai"},
		// An older mapping would name fass.de, which is another domain.
		"sharp s": {registered, "https://fa%C3%9F.de/cb", "xn--fa-hia.de"},
	} {
		t.Run(name, func(t *testing.T) {
			redirect, err := url.Parse(tt.redirect)
			require.NoError(t, err)
			requester := fosite.NewAuthorizeRequest()
			requester.Client = tt.client
			requester.RedirectURI = redirect
			require.Equal(t, tt.want, redirectTarget(requester))
		})
	}
}

// The page shows the name a client chose, whether it registered or has a
// metadata document, so it also says where the answer goes.
func TestMCPPageNamesADocumentClientsRedirect(t *testing.T) {
	ts := setupMCPTest(t)
	app := newTestClientApp(t, "atproto mcp")
	q := mcpAuthorizeQuery(mcpTestOrigin, app.clientID())
	q.Set("redirect_uri", app.redirectURI())
	ts.startAuthorizeWith(t, q)

	ts.browser.visit(pagePath(MCPAuthorizePagePath, ts.request)).
		AssertInertia("login/mcp").
		AssertProp("redirectTarget", "127.0.0.1")
}

func TestMCPPagesNameTheRedirect(t *testing.T) {
	ts := setupMCPTest(t)
	q := mcpAuthorizeQuery(mcpTestOrigin, ts.register(t))
	q.Set("scope", scope.MCP)
	res := ts.browser.step(MCPAuthorizePath + "?" + q.Encode())
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	page, err := url.Parse(res.header.Get("Location"))
	require.NoError(t, err)
	ts.request = requestOf(t, page)
	ts.browser.visit(page.String()).
		AssertInertia("login/mcp").
		AssertProp("redirectTarget", "127.0.0.1")

	submitted := ts.submitHandle(t, mcpTestDID)
	require.Equal(t, http.StatusConflict, submitted.status, submitted.body)
	toPDS := ts.browser.step(submitted.header.Get("X-Inertia-Location"))
	require.Equal(t, http.StatusSeeOther, toPDS.status, toPDS.body)
	consent := ts.browser.get(toPDS.header.Get("Location"))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	ts.browser.visit(consent.url.String()).
		AssertInertia("login/consent").
		AssertProp("redirectTarget", "127.0.0.1")
}
