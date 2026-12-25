package oauthserver

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/vite"
	"go.laravel.com/webtest"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

const testUIManifest = `{"src/main.tsx":{"file":"assets/main.js"}}`

// browserHandler serves o's browser routes through a webui Kernel, as pear
// mounts them.
type browserHandler struct {
	ui      *webui.UI
	version string
}

// newBrowser returns o's browser routes served by a webui Kernel with keyval
// sessions and a production build's manifest.
func newBrowser(t *testing.T, o *OAuthServer) *browserHandler {
	t.Helper()
	return newBrowserWith(t, keyval_testutil.New(t), o.BrowserRoutes)
}

// newBrowserWith is newBrowser with the session store and routes given, for a
// test that reads the store or registers a route of its own.
func newBrowserWith(
	t *testing.T, sessions keyval.Store, routes func(*routing.Router),
) *browserHandler {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ui", ".vite", "manifest.json"), []byte(testUIManifest), 0o644,
	))
	ui, err := webui.New(webui.Options{
		Sessions:  webui.KeyvalSessions(sessions),
		Routes:    routes,
		PublicDir: dir,
	})
	require.NoError(t, err)
	version, err := (&vite.Vite{PublicDir: dir, BuildDir: "ui"}).ManifestHash()
	require.NoError(t, err)
	return &browserHandler{ui: ui, version: version}
}

// ServeHTTP adds what a browser and Inertia's client send that Go's HTTP
// client doesn't: Sec-Fetch-Site on same-origin requests, which the CSRF
// check reads, and the asset version on Inertia visits.
func (b *browserHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "" {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if r.Header.Get("X-Inertia") != "" && r.Header.Get("X-Inertia-Version") == "" {
		r.Header.Set("X-Inertia-Version", b.version)
	}
	b.ui.ServeHTTP(w, r)
}

// newOAuthTestServer serves o as cmd/pear mounts it: the browser routes
// through the Kernel, and the machine-facing endpoints on net/http. extra
// adds test-only paths.
func newOAuthTestServer(
	t *testing.T, o *OAuthServer, extra map[string]http.HandlerFunc,
) *httptest.Server {
	t.Helper()
	return serveOAuth(t, o, newBrowser(t, o), extra)
}

// serveOAuth is newOAuthTestServer with the browser routes already built.
func serveOAuth(
	t *testing.T, o *OAuthServer, browser *browserHandler, extra map[string]http.HandlerFunc,
) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, path := range browser.ui.Paths() {
		mux.Handle(path, browser)
	}
	mux.HandleFunc("/oauth/par", o.HandlePAR)
	mux.HandleFunc("/oauth/token", o.HandleToken)
	mux.HandleFunc("/oauth/forget-login", o.HandleForgetLogin)
	mux.HandleFunc("/.well-known/oauth-authorization-server", o.HandleAuthServerMetadata)
	mux.HandleFunc("/.well-known/oauth-protected-resource", o.HandleProtectedResourceMetadata)
	mux.HandleFunc(MCPMetadataPath, o.HandleMCPMetadata)
	mux.HandleFunc(MCPRegisterPath, o.HandleMCPRegister)
	mux.HandleFunc(MCPTokenPath, o.HandleToken)
	for path, h := range extra {
		mux.HandleFunc(path, h)
	}
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// testBrowser is one browser, with its own cookies, driving sign-in pages the
// way a person and pear-pages would. It sends pear's requests to pear's
// handler in memory through webtest, which keeps cookies, sends
// Sec-Fetch-Site and follows redirects within pear. Requests to any other
// host (the fake PDS, the client app) go over the network through transport.
type testBrowser struct {
	t      *testing.T
	base   string
	client *webtest.Client
}

// newTestBrowser returns a browser for the pages srv serves.
func newTestBrowser(t *testing.T, srv *httptest.Server) *testBrowser {
	t.Helper()
	return newTestBrowserAt(t, srv.URL, srv.Config.Handler, srv.Client().Transport)
}

// newTestBrowserAt returns a browser that reaches pear at base through
// handler, and every other host through transport.
func newTestBrowserAt(
	t *testing.T, base string, handler http.Handler, transport http.RoundTripper,
) *testBrowser {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	return &testBrowser{
		t:      t,
		base:   base,
		client: webtest.New(t, &hosts{pear: u.Host, handler: handler, transport: transport}),
	}
}

// hosts serves requests for pear's host with pear's handler, and sends the
// rest to their own servers.
type hosts struct {
	pear      string
	handler   http.Handler
	transport http.RoundTripper
}

func (h *hosts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host == h.pear {
		h.handler.ServeHTTP(w, r)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.URL.Host = r.Host
	out.URL.Scheme = "http"
	if r.TLS != nil {
		out.URL.Scheme = "https"
	}
	res, err := h.transport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = res.Body.Close() }()
	maps.Copy(w.Header(), res.Header)
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// landing is where a request ended up. Its page assertions are res's, such as
// res.AssertInertia and res.Prop.
type landing struct {
	status  int
	url     *url.URL
	header  http.Header
	cookies []*http.Cookie
	body    string
	res     *webtest.Response
}

func (b *testBrowser) abs(u string) string {
	if strings.HasPrefix(u, "/") {
		return b.base + u
	}
	return u
}

// do sends req. With follow, it follows redirects, to other hosts too, as a
// browser does.
func (b *testBrowser) do(req *http.Request, follow bool) landing {
	b.t.Helper()
	client := b.client
	if !follow {
		client = client.WithoutRedirects()
	}
	at := req.URL
	res := client.Do(req)
	for _, r := range res.Redirects {
		at = b.next(at, r)
	}
	for hops := 0; follow && res.Status >= 300 && res.Status < 400; hops++ {
		require.Less(b.t, hops, 10, "too many redirects from %s", req.URL)
		at = b.next(at, res)
		res = client.Do(httptest.NewRequest(http.MethodGet, at.String(), http.NoBody))
		for _, r := range res.Redirects {
			at = b.next(at, r)
		}
	}
	return landing{
		status:  res.Status,
		url:     at,
		header:  res.Header,
		cookies: (&http.Response{Header: res.Header}).Cookies(),
		body:    res.Body,
		res:     res,
	}
}

// next returns where redirect res, the answer to a request for at, leads.
func (b *testBrowser) next(at *url.URL, res *webtest.Response) *url.URL {
	b.t.Helper()
	loc, err := at.Parse(res.Header.Get("Location"))
	require.NoError(b.t, err)
	return loc
}

func (b *testBrowser) newRequest(method, u string, form url.Values) *http.Request {
	b.t.Helper()
	var body io.Reader = http.NoBody
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, b.abs(u), body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return req
}

// get follows redirects from u to wherever they end.
func (b *testBrowser) get(u string) landing {
	b.t.Helper()
	return b.do(b.newRequest(http.MethodGet, u, nil), true)
}

// step requests u without following its redirect.
func (b *testBrowser) step(u string) landing {
	b.t.Helper()
	return b.do(b.newRequest(http.MethodGet, u, nil), false)
}

// post submits a native form and follows redirects.
func (b *testBrowser) post(path string, form url.Values) landing {
	b.t.Helper()
	return b.do(b.newRequest(http.MethodPost, path, form), true)
}

// inertiaPost submits a form as Inertia's useForm().post does, without
// following the answer.
func (b *testBrowser) inertiaPost(path string, form url.Values) landing {
	b.t.Helper()
	req := b.newRequest(http.MethodPost, path, form)
	req.Header.Set("X-Inertia", "true")
	return b.do(req, false)
}

// inertiaPostJSON submits fields as JSON, which is how Inertia's
// useForm().post sends a form, without following the answer.
func (b *testBrowser) inertiaPostJSON(path string, fields any) landing {
	b.t.Helper()
	body, err := json.Marshal(fields)
	require.NoError(b.t, err)
	req := httptest.NewRequest(http.MethodPost, b.abs(path), strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Inertia", "true")
	return b.do(req, false)
}

// visit loads a page as an Inertia visit, as pear-pages does when it
// navigates, and returns the answer to assert its page on.
func (b *testBrowser) visit(u string) *webtest.Response {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, u, nil)
	req.Header.Set("X-Inertia", "true")
	return b.do(req, false).res.AssertOK()
}

// testClientApp is an OAuth client: it serves its metadata and records the
// query its redirect URI receives.
type testClientApp struct {
	*httptest.Server
	callbacks []url.Values
	// invalid makes its metadata break a rule every atproto client must follow.
	invalid bool
}

func (c *testClientApp) clientID() string    { return c.URL + "/client-metadata.json" }
func (c *testClientApp) redirectURI() string { return c.URL + "/oauth-callback" }

func newTestClientApp(t *testing.T, scope string) *testClientApp {
	t.Helper()
	app := &testClientApp{}
	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
				ClientID:                "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes:           []string{"code"},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				Scope:                   scope,
				TokenEndpointAuthMethod: "none",
				DPoPBoundAccessTokens:   !app.invalid,
			}))
		case "/oauth-callback":
			app.callbacks = append(app.callbacks, r.URL.Query())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(app.Close)
	return app
}

// browserFixture is an OAuthServer whose passthrough provider signs in
// did:web:example.did.com, served as pear serves it.
type browserFixture struct {
	o   *OAuthServer
	srv *httptest.Server
	app *testClientApp
}

func newBrowserFixture(t *testing.T, opts ...Option) browserFixture {
	t.Helper()
	return newBrowserFixtureOn(t, dbtestutil.NewDB(t, Models()), keyval_testutil.New(t), opts...)
}

// newBrowserFixtureOn is newBrowserFixture with the server's stores given, for
// a test that starts a second server on them.
func newBrowserFixtureOn(
	t *testing.T, db *gorm.DB, kv keyval.Store, opts ...Option,
) browserFixture {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		db,
		kv,
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
		opts...,
	)
	require.NoError(t, err)
	srv := newOAuthTestServer(t, o, nil)
	pds.RedirectURI = srv.URL + "/oauth-callback"
	return browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
}

// pkceFlow is one authorization request a client started.
type pkceFlow struct {
	state, verifier string
	config          *oauth2.Config
}

func (f browserFixture) newFlow(state string) pkceFlow {
	return pkceFlow{
		state:    state,
		verifier: oauth2.GenerateVerifier(),
		config: &oauth2.Config{
			ClientID:    f.app.clientID(),
			RedirectURL: f.app.redirectURI(),
			Scopes:      []string{"atproto"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  f.srv.URL + "/oauth/authorize",
				TokenURL: f.srv.URL + "/oauth/token",
			},
		},
	}
}

// par pushes the flow's request with a login hint, and returns the URL that
// starts it in a browser.
func (f browserFixture) par(t *testing.T, flow pkceFlow) string {
	t.Helper()
	return f.parWith(t, flow, nil)
}

// parWith is par with the parameters in extra replacing its own.
func (f browserFixture) parWith(t *testing.T, flow pkceFlow, extra url.Values) string {
	t.Helper()
	form := url.Values{
		"client_id":             {f.app.clientID()},
		"redirect_uri":          {f.app.redirectURI()},
		"response_type":         {"code"},
		"scope":                 {"atproto"},
		"state":                 {flow.state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
		"code_challenge_method": {"S256"},
		"login_hint":            {"did:web:example.did.com"},
	}
	maps.Copy(form, extra)
	res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", form)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Error      string `json:"error_description"`
		RequestURI string `json:"request_uri"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	require.Equal(t, http.StatusCreated, res.StatusCode, out.Error)
	return "/oauth/authorize?" + url.Values{
		"client_id": {form.Get("client_id")}, "request_uri": {out.RequestURI},
	}.Encode()
}

// exchange trades code for a token as the flow's client.
func (f browserFixture) exchange(t *testing.T, flow pkceFlow, code string) *oauth2.Token {
	t.Helper()
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, f.srv.Client())
	tok, err := flow.config.Exchange(ctx, code, oauth2.VerifierOption(flow.verifier))
	require.NoError(t, err)
	return tok
}

// refresh trades refreshToken for a new token as the flow's client.
func (f browserFixture) refresh(t *testing.T, flow pkceFlow, refreshToken string) *oauth2.Token {
	t.Helper()
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, f.srv.Client())
	tok, err := flow.config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	require.NoError(t, err)
	return tok
}

// requestOf returns the request key of a sign-in page URL.
func requestOf(t *testing.T, u *url.URL) string {
	t.Helper()
	key := u.Query().Get("request")
	require.NotEmpty(t, key, "no request in %s", u)
	return key
}

func TestParallelAuthorizeFlowsBothComplete(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)

	// Both flows sign in, in the same browser, and wait at their consent
	// pages, so both proofs are pending at once.
	flows := []pkceFlow{f.newFlow("state-aaaa"), f.newFlow("state-bbbb")}
	toProvider := make([]landing, len(flows))
	for i, flow := range flows {
		toProvider[i] = b.step(f.par(t, flow))
		require.Equal(t, http.StatusSeeOther, toProvider[i].status)
	}
	requests := make([]string, len(flows))
	for i := range flows {
		consent := b.get(toProvider[i].header.Get("Location"))
		require.Equal(t, http.StatusOK, consent.status, consent.body)
		require.Equal(t, consentPath, consent.url.Path)
		requests[i] = requestOf(t, consent.url)
	}
	require.NotEqual(t, requests[0], requests[1])

	// Consent to A, then to B.
	for i, flow := range flows {
		done := b.post("/oauth/consent", url.Values{"request": {requests[i]}})
		require.Equal(t, http.StatusOK, done.status, done.body)
		require.Len(t, f.app.callbacks, i+1)
		got := f.app.callbacks[i]
		require.Equal(t, flow.state, got.Get("state"))
		// The code is bound to its own request's PKCE challenge.
		require.NotEmpty(t, f.exchange(t, flow, got.Get("code")).AccessToken)
	}
}

func TestConsentRefusesRequestBoundToAnotherSession(t *testing.T) {
	f := newBrowserFixture(t)
	owner := newTestBrowser(t, f.srv)
	consent := owner.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	requestKey := requestOf(t, consent.url)

	other := newTestBrowser(t, f.srv)
	other.get(pagePath(consentPath, requestKey)).res.
		AssertBadRequest().
		AssertInertia("Error").
		AssertProp("error.message", msgRequestExpired)

	approve := other.post("/oauth/consent", url.Values{"request": {requestKey}})
	require.Equal(t, http.StatusBadRequest, approve.status)
	require.Empty(t, f.app.callbacks, "no code for the other browser")

	// The owner can still finish.
	done := owner.post("/oauth/consent", url.Values{"request": {requestKey}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))
}

// Only new sign-ins need valid metadata: a session its app already has must not
// end because the app's document has a fault.
func TestInvalidClientMetadataRefused(t *testing.T) {
	db, kv := dbtestutil.NewDB(t, Models()), keyval_testutil.New(t)
	before := newBrowserFixtureOn(t, db, kv)
	flow := before.newFlow("client-state")
	b := newTestBrowser(t, before.srv)
	consent := b.get(before.par(t, flow))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	code := approveRequest(t, b, requestOf(t, consent.url)).Query().Get("code")
	refreshToken := before.exchange(t, flow, code).RefreshToken
	require.NotEmpty(t, refreshToken)

	// A new server has no copy of the document from when it was valid.
	before.app.invalid = true
	f := newBrowserFixtureOn(t, db, kv)
	f.app = before.app
	flow = f.newFlow("client-state")

	t.Run("pushed request", func(t *testing.T) {
		res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", url.Values{
			"client_id":             {f.app.clientID()},
			"redirect_uri":          {f.app.redirectURI()},
			"response_type":         {"code"},
			"scope":                 {"atproto"},
			"state":                 {flow.state},
			"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
			"code_challenge_method": {"S256"},
		})
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		var out struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
		require.Equal(t, http.StatusUnauthorized, res.StatusCode)
		require.Equal(t, "invalid_client", out.Error)
		require.Contains(t, out.Description, "dpop_bound_access_tokens")
	})

	for name, path := range map[string]string{
		"authorize":     "/oauth/authorize",
		"MCP authorize": MCPAuthorizePath,
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			config := *flow.config
			config.Endpoint.AuthURL = f.srv.URL + path
			page := newTestBrowser(t, f.srv).get(config.AuthCodeURL(
				flow.state,
				oauth2.S256ChallengeOption(flow.verifier),
				oauth2.SetAuthURLParam("login_hint", testPerson),
			))
			page.res.
				AssertBadRequest().
				AssertInertia("Error").
				AssertProp("error.message", msgClientInvalid)
			require.Equal(t, path, page.url.Path)
			require.Empty(t, f.app.callbacks, "the client hears nothing")
			require.Equal(t, 1, strings.Count(logs.String(), "dpop_bound_access_tokens"))
			require.Contains(t, logs.String(), "client_id="+f.app.clientID())
		})
	}

	t.Run("refresh", func(t *testing.T) {
		ctx := context.WithValue(t.Context(), oauth2.HTTPClient, f.srv.Client())
		tok, err := flow.config.TokenSource(
			ctx, &oauth2.Token{RefreshToken: refreshToken},
		).Token()
		require.NoError(t, err)
		require.NotEmpty(t, tok.AccessToken)
	})
}

func TestPushedRequestRefusalsAreLogged(t *testing.T) {
	f := newBrowserFixture(t)
	invalid := newTestClientApp(t, "atproto")
	invalid.invalid = true
	unrequestable := newTestClientApp(t, "atproto credential:nosuch.example")

	for name, tt := range map[string]struct {
		clientID, redirectURI, scope string
		want                         []string
		// private is debug text, which is logged but not sent to the client.
		private string
	}{
		"client not found": {
			clientID:    f.app.URL + "/missing.json",
			redirectURI: f.app.redirectURI(),
			scope:       "atproto",
			private:     "failed to fetch client metadata: status 404",
		},
		"invalid metadata": {
			clientID:    invalid.clientID(),
			redirectURI: invalid.redirectURI(),
			scope:       "atproto",
			want:        []string{"dpop_bound_access_tokens", "client_id=" + invalid.clientID()},
		},
		"unrequestable credential": {
			clientID:    unrequestable.clientID(),
			redirectURI: unrequestable.redirectURI(),
			scope:       "atproto credential:nosuch.example",
			want:        []string{"invalid_scope"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", url.Values{
				"client_id":             {tt.clientID},
				"redirect_uri":          {tt.redirectURI},
				"response_type":         {"code"},
				"scope":                 {tt.scope},
				"state":                 {"client-state"},
				"code_challenge":        {oauth2.S256ChallengeFromVerifier("verifier")},
				"code_challenge_method": {"S256"},
			})
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			body, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			require.GreaterOrEqual(t, res.StatusCode, http.StatusBadRequest)
			if tt.private != "" {
				require.NotContains(t, string(body), tt.private)
				require.Contains(t, logs.String(), tt.private)
			}
			for _, want := range tt.want {
				require.Contains(t, logs.String(), want)
			}
			require.Equal(t, 1, strings.Count(logs.String(), "oauth request error"))
		})
	}
}

func TestConsentPageProps(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)

	b.visit(consent.url.String()).
		AssertInertia("login/consent").
		AssertProp("request", requestOf(t, consent.url)).
		AssertProp("scopes", []string{"atproto"}).
		AssertProp("clientId", f.app.clientID())
}

func TestCallbackUnknownStateRendersErrorPage(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)

	b.client.WithHeader("Accept", "text/html").Get(f.srv.URL+"/oauth-callback?state=nope").
		AssertBadRequest().
		AssertHeaderContains("Content-Type", "text/html").
		AssertInertia("Error").
		AssertInertiaMatches(func(props *webtest.JSON) {
			props.Where("error.message", func(m string) bool {
				return strings.Contains(m, "unknown or expired login state")
			})
		})

	res := b.client.GetJSON(f.srv.URL+"/oauth-callback?state=nope").
		AssertBadRequest().
		AssertHeaderContains("Content-Type", "application/json")
	_ = res.JSON[map[string]any]()
}

func TestStaleAuthSessionCookieDoesNotBreakAuthorize(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	// The gorilla/sessions cookie pear set before it moved to Laravel
	// sessions may still be in browsers.
	b.client.SetCookie("auth-session", "garbage")

	flow := f.newFlow("client-state")
	consent := b.get(f.par(t, flow))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.exchange(t, flow, f.app.callbacks[0].Get("code")).AccessToken)
}

func TestLoginHintCookieSetOnCallback(t *testing.T) {
	pds := login_testutil.NewPassthroughProvider(t)
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://pear.habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"habitat.example",
	)
	require.NoError(t, err)
	srv := newOAuthTestServer(t, o, nil)
	pds.RedirectURI = srv.URL + "/oauth-callback"
	f := browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
	b := newTestBrowser(t, srv)

	toProvider := b.step(f.par(t, f.newFlow("client-state")))
	require.Equal(t, http.StatusSeeOther, toProvider.status)
	toCallback := b.step(toProvider.header.Get("Location"))
	require.Equal(t, http.StatusSeeOther, toCallback.status)
	callback := b.step(toCallback.header.Get("Location"))
	require.Equal(t, http.StatusSeeOther, callback.status, callback.body)

	var hint *http.Cookie
	for _, c := range callback.cookies {
		if c.Name == signin.LoginHintCookieName {
			hint = c
		}
	}
	require.NotNil(t, hint, "the callback remembers who signed in")
	require.Equal(t, "habitat.example", hint.Domain)
	require.Equal(t, "/", hint.Path)
	require.Equal(t, int(loginHintCookieMaxAge.Seconds()), hint.MaxAge)
	require.True(t, hint.Secure)
	require.False(t, hint.HttpOnly, "apps must be able to read it from JS")
	require.Equal(t, http.SameSiteLaxMode, hint.SameSite)
}

func TestBrowserRefusesOtherSitesPosts(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	crossSite := b.client.WithHeader("Sec-Fetch-Site", "cross-site").WithoutRedirects()
	form := url.Values{"request": {"anything"}}

	// A client redirects to its authorization request: a POST would arrive
	// without the session cookie.
	crossSite.Post(f.srv.URL+"/oauth/authorize", form).AssertStatus(http.StatusMethodNotAllowed)

	// Approving access is pear's own form, which no other site may post.
	crossSite.Post(f.srv.URL+"/oauth/consent", form).AssertForbidden()
}

func TestInertiaFormsAcceptJSON(t *testing.T) {
	t.Run("consent", func(t *testing.T) {
		f := newBrowserFixture(t)
		b := newTestBrowser(t, f.srv)
		consent := b.get(f.par(t, f.newFlow("client-state")))
		require.Equal(t, consentPath, consent.url.Path, consent.body)

		// Approving leaves for the app as a full page visit, which an XHR
		// can't make by following a redirect across origins.
		res := b.inertiaPostJSON("/oauth/consent", map[string]string{
			"request": requestOf(t, consent.url),
		})
		require.Equal(t, http.StatusConflict, res.status, res.body)
		loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
		require.NoError(t, err)
		require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
		require.NotEmpty(t, loc.Query().Get("code"))
		require.Empty(t, f.app.callbacks, "the browser, not the XHR, visits the app")
	})

	t.Run("opensocial", func(t *testing.T) {
		pds := login_testutil.NewPassthroughProvider(t)
		groups, _, orgDID := newTestGroup(t, "did:web:example.did.com")
		o, err := NewOAuthServer(
			encrypt.TestKey,
			&login.Router{Pds: pds},
			pdsoauth.NewDummyDirectory("http://pds.url"),
			dbtestutil.NewDB(t, Models()),
			keyval_testutil.New(t),
			noop.Meter{},
			"https://habitat.example",
			NewJWTBearerStore(),
			groups,
			nil,
			nil,
			"",
		)
		require.NoError(t, err)
		srv := newOAuthTestServer(t, o, nil)
		pds.RedirectURI = srv.URL + "/oauth-callback"
		f := browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
		b := newTestBrowser(t, srv)

		flow := f.newFlow("client-state")
		landed := b.get(
			flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
				"&handle=" + url.QueryEscape(orgDID.String()),
		)
		require.Equal(t, opensocialPath, landed.url.Path, landed.body)

		// An empty handle is sent back to the field, not to the Error page.
		empty := b.inertiaPost(
			"/oauth/opensocial",
			url.Values{"request": {requestOf(t, landed.url)}},
		)
		require.Equal(t, http.StatusFound, empty.status, empty.body)
		back, err := url.Parse(empty.header.Get("Location"))
		require.NoError(t, err)
		require.Equal(t, opensocialPath, back.Path)
		b.visit(back.String()).
			AssertInertia("login/opensocial").
			AssertProp("errors", map[string]string{"handle": "Enter your handle."})

		res := b.inertiaPostJSON("/oauth/opensocial", map[string]string{
			"request": requestOf(t, landed.url),
			"handle":  "admin.example.com",
		})
		require.Equal(t, http.StatusConflict, res.status, res.body)
		require.True(t, strings.HasPrefix(res.header.Get("X-Inertia-Location"), pds.Server.URL))
	})

	t.Run("mcp", func(t *testing.T) {
		ts := setupMCPTest(t)
		ts.startAuthorize(t, ts.register(t))

		res := ts.browser.inertiaPostJSON(MCPAuthorizeSubmitPath, map[string]string{
			"request": ts.request,
			"handle":  mcpTestDID,
		})
		require.Equal(t, http.StatusConflict, res.status, res.body)
		require.NotEmpty(t, res.header.Get("X-Inertia-Location"))
	})

	t.Run("create-group field error", func(t *testing.T) {
		pds := login_testutil.NewPassthroughProvider(t)
		creator := &fakeCreator{}
		o, err := NewOAuthServer(
			encrypt.TestKey,
			&login.Router{Pds: pds},
			pdsoauth.NewDummyDirectory("http://pds.url"),
			dbtestutil.NewDB(t, Models()),
			keyval_testutil.New(t),
			noop.Meter{},
			"https://habitat.example",
			NewJWTBearerStore(),
			creator,
			creator,
			nil,
			"",
		)
		require.NoError(t, err)
		srv := newOAuthTestServer(t, o, nil)
		pds.RedirectURI = srv.URL + "/oauth-callback"
		f := browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
		b := newTestBrowser(t, srv)

		flow := f.newFlow("client-state")
		landed := b.get(
			flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
				"&prompt=create",
		)
		require.Equal(t, createGroupPath, landed.url.Path, landed.body)

		res := b.inertiaPostJSON("/oauth/create-group", map[string]string{
			"request":     requestOf(t, landed.url),
			"handle":      "a.b",
			"displayName": "Gardeners",
			"creator":     "alice.example.com",
		})
		require.Equal(t, http.StatusFound, res.status, res.body)
		b.visit(res.header.Get("Location")).
			AssertInertia("login/create-group").
			AssertProp("errors", map[string]string{"handle": errHandleInvalid})
		require.Empty(t, creator.created)
	})
}

// unknownHandles is an identity.Directory that resolves nothing.
type unknownHandles struct {
	identity.Directory
}

func (unknownHandles) Lookup(context.Context, syntax.AtIdentifier) (*identity.Identity, error) {
	return nil, identity.ErrHandleNotFound
}

func TestAuthorizeUnknownLoginHintShowsPlainMessage(t *testing.T) {
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: login_testutil.NewPassthroughProvider(t)},
		unknownHandles{pdsoauth.NewDummyDirectory("http://pds.url")},
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err)
	b := newTestBrowser(t, newOAuthTestServer(t, o, nil))

	b.get("/oauth/authorize?request_uri=any&disambiguation=nobody.example.com").res.
		AssertBadRequest().
		AssertInertia("Error").
		AssertProp("error.message", msgAccountNotFound)
}
