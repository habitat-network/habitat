package oauthserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/habitat-network/habitat/internal/authn"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/usersession"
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
	// mcpTestOrgHandle and mcpTestOrgDID name the org whose MCP endpoint the
	// test clients authorize for, through the "resource" parameter.
	mcpTestOrgHandle = "org.habitat.example"
	mcpTestOrgDID    = "did:web:org.habitat.example"
)

// mcpTestServer wires an OAuthServer's MCP-shaped endpoints, plus the shared
// /oauth-callback and /oauth/token endpoints the MCP sign-in flow lands on,
// onto an httptest.Server, mirroring how cmd/pear/main.go mounts them.
type mcpTestServer struct {
	*OAuthServer
	http    *httptest.Server
	client  *http.Client
	servers *fakeConnectedServers
}

func setupMCPTest(t *testing.T) *mcpTestServer {
	t.Helper()
	key, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(key)
	require.NoError(t, err)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: mcpTestDID, Handle: "example.handle.com",
		Services: map[string]identity.ServiceEndpoint{"atproto_pds": {URL: "http://pds.url"}},
	})
	dir.Insert(identity.Identity{DID: mcpTestOrgDID, Handle: mcpTestOrgHandle})
	pds := login_testutil.NewPassthroughProvider(t)
	srv, err := NewOAuthServer(
		secret,
		&login.Router{Pds: pds},
		dir,
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		mcpTestOrigin,
		NewJWTBearerStore(),
		nil,
		nil,
		nil,
		"",
		usersession.New(keyval_testutil.New(t)),
	)
	require.NoError(t, err)
	servers := newFakeConnectedServers()
	WithConnectedServers(servers)(srv)

	mux := http.NewServeMux()
	mux.HandleFunc(MCPMetadataPath, srv.HandleMCPMetadata)
	mux.HandleFunc(MCPRegisterPath, srv.HandleMCPRegister)
	mux.HandleFunc(MCPAuthorizePath, srv.HandleMCPAuthorize)
	mux.HandleFunc(MCPAuthorizeSubmitPath, srv.HandleMCPAuthorizeSubmit)
	mux.HandleFunc(MCPTokenPath, srv.HandleToken)
	mux.HandleFunc("/oauth-callback", srv.HandleCallback)
	mux.HandleFunc("/oauth/consent", srv.HandleConsent)
	mux.HandleFunc(MCPConsentToolsPath, srv.HandleMCPConsentTools)
	httpServer := httptest.NewTLSServer(mux)
	t.Cleanup(httpServer.Close)
	pds.RedirectURI = httpServer.URL + "/oauth-callback"

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := httpServer.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &mcpTestServer{
		OAuthServer: srv,
		http:        httpServer,
		client:      client,
		servers:     servers,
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
		"resource":              {origin + MCPResourcePath + "/" + mcpTestOrgHandle},
	}
}

func (ts *mcpTestServer) startAuthorize(t *testing.T, clientID string) {
	t.Helper()
	resp, err := ts.client.Get(
		ts.http.URL + MCPAuthorizePath + "?" + mcpAuthorizeQuery(mcpTestOrigin, clientID).Encode(),
	)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	loc, err := resp.Location()
	require.NoError(t, err)
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
}

func (ts *mcpTestServer) submitHandle(t *testing.T, handle string) (int, map[string]string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"handle": handle})
	require.NoError(t, err)
	resp, err := ts.client.Post(
		ts.http.URL+MCPAuthorizeSubmitPath,
		"application/json",
		bytes.NewReader(body),
	)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]string
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return resp.StatusCode, out
}

// signIn drives the flow from the client's initial authorize request
// through the handle prompt and the (fake) PDS login, and returns where the
// callback redirects: the consent page. The redirect
// HandleMCPAuthorizeSubmit returns points at the passthrough login provider's
// own test server, which immediately redirects again to this server's
// /oauth-callback — hence the two hops.
func (ts *mcpTestServer) signIn(t *testing.T, clientID string) *url.URL {
	t.Helper()
	ts.startAuthorize(t, clientID)
	status, out := ts.submitHandle(t, mcpTestDID)
	require.Equal(t, http.StatusOK, status, out)
	resp, err := ts.client.Get(out["redirect"])
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	loc, err := resp.Location()
	require.NoError(t, err)
	resp, err = ts.client.Get(loc.String())
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	loc, err = resp.Location()
	require.NoError(t, err)
	return loc
}

// consent POSTs the user's choice of mcp_* scopes to the consent endpoint and
// returns the response's status and, for a redirect, its location.
func (ts *mcpTestServer) consent(t *testing.T, scopes ...string) (int, *url.URL) {
	t.Helper()
	resp, err := ts.client.PostForm(ts.http.URL+"/oauth/consent", url.Values{"scope": scopes})
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	if resp.StatusCode != http.StatusSeeOther {
		return resp.StatusCode, nil
	}
	loc, err := resp.Location()
	require.NoError(t, err)
	return resp.StatusCode, loc
}

// authorize runs the MCP authorize flow through to the final redirect back to
// the client, consenting to every connected server, and returns that
// redirect's location.
func (ts *mcpTestServer) authorize(t *testing.T, clientID string) *url.URL {
	t.Helper()
	require.Equal(t, consentPath, ts.signIn(t, clientID).Path)
	status, loc := ts.consent(t, "mcp_tool:*", "mcp_res:*", "mcp_prompt:*")
	require.Equal(t, http.StatusSeeOther, status)
	return loc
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

	toPage, _ = check(func(q url.Values) { q.Set("scope", "mcp") })
	require.True(t, toPage, "mcp may be requested")

	// Registered only so a narrowed grant refreshes; never requestable.
	for _, requested := range []string{"mcp_tool:*", "space:*?authority=*&action=read"} {
		toPage, errCode = check(func(q url.Values) { q.Set("scope", "mcp "+requested) })
		require.False(t, toPage, requested)
		require.Equal(t, "invalid_scope", errCode, requested)
	}

	toPage, errCode = check(func(q url.Values) {
		q.Set("resource", "https://other.example/mcp/"+mcpTestOrgHandle)
	})
	require.False(t, toPage)
	require.Equal(t, "invalid_target", errCode)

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

	status, out := ts.submitHandle(t, "not a valid handle or did")
	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, out["message"], "sign in with that handle")

	status, _ = ts.submitHandle(t, "")
	require.Equal(t, http.StatusBadRequest, status, "an empty handle is rejected")
}

func TestMCPOAuthRegisterValidation(t *testing.T) {
	ts := setupMCPTest(t)
	for name, body := range map[string]map[string]any{
		"no redirect uris":       {},
		"non-loopback http":      {"redirect_uris": []string{"http://evil.example/cb"}},
		"javascript scheme":      {"redirect_uris": []string{"javascript:alert(1)"}},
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

// pendingRequest returns the authorization request the client's cookie
// currently points at, as HandleMCPAuthorize stored it.
func (ts *mcpTestServer) pendingRequest(t *testing.T) (string, fosite.AuthorizeRequester) {
	t.Helper()
	u, err := url.Parse(ts.http.URL)
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, ts.http.URL, http.NoBody)
	for _, c := range ts.client.Jar.Cookies(u) {
		r.AddCookie(c)
	}
	cookie, err := ts.sessionStore.Get(r, sessionName)
	require.NoError(t, err)
	key, _ := cookie.Values[requestKeyCookie].(string)
	require.NotEmpty(t, key)
	requester, err := ts.storage.GetPARSession(t.Context(), key)
	require.NoError(t, err)
	return key, requester
}

// accessTokenAudience returns the "aud" claim of a signed access token.
func accessTokenAudience(t *testing.T, token string) []string {
	t.Helper()
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var claims struct {
		Aud []string `json:"aud"`
	}
	require.NoError(t, json.Unmarshal(payload, &claims))
	return claims.Aud
}

func (ts *mcpTestServer) exchangeCode(t *testing.T, clientID, code string) map[string]any {
	t.Helper()
	status, tok := ts.token(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {mcpTestRedirect}, "code_verifier": {mcpTestVerifier},
	})
	require.Equal(t, http.StatusOK, status, tok)
	return tok
}

func TestMCPAuthorizeRequiresResource(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)

	for name, mutate := range map[string]func(url.Values){
		"no resource":          func(q url.Values) { q.Del("resource") },
		"bare mcp resource":    func(q url.Values) { q.Set("resource", mcpTestOrigin+MCPResourcePath) },
		"bare with slash":      func(q url.Values) { q.Set("resource", mcpTestOrigin+MCPResourcePath+"/") },
		"unknown org":          func(q url.Values) { q.Set("resource", mcpTestOrigin+"/mcp/nobody.example") },
		"not an identifier":    func(q url.Values) { q.Set("resource", mcpTestOrigin+"/mcp/not an id") },
		"nested path":          func(q url.Values) { q.Set("resource", mcpTestOrigin+"/mcp/"+mcpTestOrgHandle+"/x") },
		"query on the org url": func(q url.Values) { q.Set("resource", mcpTestOrigin+"/mcp/"+mcpTestOrgHandle+"?a=b") },
	} {
		t.Run(name, func(t *testing.T) {
			q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
			mutate(q)
			toPage, errCode := ts.authorizeOutcome(t, q)
			require.False(t, toPage)
			require.Equal(t, "invalid_target", errCode)
		})
	}

	for name, org := range map[string]string{"handle": mcpTestOrgHandle, "did": mcpTestOrgDID} {
		t.Run("org named by "+name, func(t *testing.T) {
			q := mcpAuthorizeQuery(mcpTestOrigin, clientID)
			q.Set("resource", mcpTestOrigin+MCPResourcePath+"/"+org)
			toPage, errCode := ts.authorizeOutcome(t, q)
			require.True(t, toPage, errCode)
			_, requester := ts.pendingRequest(t)
			require.Equal(t,
				fosite.Arguments{mcpTestOrigin + "/mcp/" + mcpTestOrgDID},
				requester.GetGrantedAudience())
		})
	}
}

func TestMCPTokenCarriesOrgAudience(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	loc := ts.authorize(t, clientID)
	tok := ts.exchangeCode(t, clientID, loc.Query().Get("code"))
	access, _ := tok["access_token"].(string)

	orgAudience := mcpTestOrigin + "/mcp/" + mcpTestOrgDID
	require.Contains(t, accessTokenAudience(t, access), orgAudience)

	cred, ok, err := ts.ValidateRaw(t.Context(), access)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{orgAudience}, cred.Audience)
	require.Contains(t, cred.Scopes, "mcp")
	require.Contains(t, cred.Scopes, "space:*?authority="+mcpTestOrgDID+"&action=read")
}

func TestMCPRefreshKeepsAudienceAndScopes(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	ts.startAuthorize(t, clientID)
	key, requester := ts.pendingRequest(t)

	// Grant a narrowed MCP scope directly, as the consent picker will.
	spaceScope := "space:*?authority=" + mcpTestOrgDID + "&action=read"
	scopes := []string{"mcp", spaceScope, "mcp_tool:slack?tools=a"}
	for _, s := range scopes {
		requester.GrantScope(s)
	}
	resp, err := ts.provider.NewAuthorizeResponse(t.Context(), requester, &session{
		Subject:  mcpTestDID,
		ClientID: clientID,
		Scopes:   scopes,
		Audience: requester.GetGrantedAudience(),
	})
	require.NoError(t, err)
	require.NoError(t, ts.storage.DeletePARSession(t.Context(), key))
	tok := ts.exchangeCode(t, clientID, resp.GetParameters().Get("code"))
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)

	status, refreshed := ts.token(t, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID},
	})
	require.Equal(t, http.StatusOK, status, refreshed)
	newAccess, _ := refreshed["access_token"].(string)

	require.Equal(t, accessTokenAudience(t, access), accessTokenAudience(t, newAccess))
	require.Equal(t,
		[]string{mcpTestOrigin + "/mcp/" + mcpTestOrgDID}, accessTokenAudience(t, newAccess))
	cred, ok, err := ts.ValidateRaw(t.Context(), newAccess)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, cred.Scopes, "mcp_tool:slack?tools=a")
	require.Contains(t, cred.Scopes, spaceScope)
}

// TestXRPCRefusesMCPToken checks that a token issued to an MCP client, whose
// audience is an org's MCP endpoint, authenticates nothing on the XRPC API.
// (A token issued to an atproto client still passes: see the Authenticate and
// Validate cases of TestValidate in oauth_server_test.go.)
func TestXRPCRefusesMCPToken(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	loc := ts.authorize(t, clientID)
	tok := ts.exchangeCode(t, clientID, loc.Query().Get("code"))
	access, _ := tok["access_token"].(string)

	r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+access)

	caller, err := ts.Authenticate(r)
	require.ErrorIs(t, err, authn.ErrInvalidToken)
	require.Nil(t, caller)

	w := httptest.NewRecorder()
	cred, ok := ts.Validate(w, r)
	require.False(t, ok)
	require.Nil(t, cred)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Header().Get("WWW-Authenticate"), "invalid_token")

	// The MCP endpoint keeps accepting it.
	_, err = ts.VerifyMCPToken(t.Context(), access)
	require.NoError(t, err)
}
