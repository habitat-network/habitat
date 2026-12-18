package oauthserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/vite"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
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
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ui", ".vite", "manifest.json"), []byte(testUIManifest), 0o644,
	))
	ui, err := webui.New(webui.Options{
		Sessions:  webui.KeyvalSessions(keyval_testutil.New(t), 30*time.Minute),
		Routes:    o.BrowserRoutes,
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
	mux := http.NewServeMux()
	browser := newBrowser(t, o)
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
// way a person and pear-pages would.
type testBrowser struct {
	t      *testing.T
	base   string
	client *http.Client
}

func newTestBrowser(t *testing.T, srv *httptest.Server) *testBrowser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &testBrowser{
		t:      t,
		base:   srv.URL,
		client: &http.Client{Transport: srv.Client().Transport, Jar: jar},
	}
}

// landing is where a request ended up.
type landing struct {
	status  int
	url     *url.URL
	header  http.Header
	cookies []*http.Cookie
	body    string
}

func (b *testBrowser) abs(u string) string {
	if strings.HasPrefix(u, "/") {
		return b.base + u
	}
	return u
}

func (b *testBrowser) do(req *http.Request, follow bool) landing {
	b.t.Helper()
	client := b.client
	if !follow {
		c := *b.client
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &c
	}
	res, err := client.Do(req)
	require.NoError(b.t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(b.t, err)
	return landing{
		status: res.StatusCode, url: res.Request.URL, header: res.Header,
		cookies: res.Cookies(), body: string(body),
	}
}

func (b *testBrowser) newRequest(method, u string, form url.Values) *http.Request {
	b.t.Helper()
	var body io.Reader = http.NoBody
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, b.abs(u), body)
	require.NoError(b.t, err)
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
func (b *testBrowser) inertiaPostJSON(path string, fields map[string]string) landing {
	b.t.Helper()
	body, err := json.Marshal(fields)
	require.NoError(b.t, err)
	req, err := http.NewRequest(http.MethodPost, b.abs(path), strings.NewReader(string(body)))
	require.NoError(b.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Inertia", "true")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return b.do(req, false)
}

// inertiaPage is the part of an Inertia page object the tests read.
type inertiaPage struct {
	Component string                     `json:"component"`
	Props     map[string]json.RawMessage `json:"props"`
}

func (p inertiaPage) prop(t *testing.T, name string, dst any) {
	t.Helper()
	raw, ok := p.Props[name]
	require.True(t, ok, "page %s has no prop %q", p.Component, name)
	require.NoError(t, json.Unmarshal(raw, dst))
}

func (p inertiaPage) str(t *testing.T, name string) string {
	t.Helper()
	var s string
	p.prop(t, name, &s)
	return s
}

func (p inertiaPage) errors(t *testing.T) map[string]string {
	t.Helper()
	var errs map[string]string
	p.prop(t, "errors", &errs)
	return errs
}

// pageOf returns the Inertia page object of a full page load.
func pageOf(t *testing.T, l landing) inertiaPage {
	t.Helper()
	const open = `<script data-page="app" type="application/json">`
	start := strings.Index(l.body, open)
	require.GreaterOrEqual(t, start, 0, "no page in %q", l.body)
	rest := l.body[start+len(open):]
	end := strings.Index(rest, "</script>")
	require.GreaterOrEqual(t, end, 0)
	var p inertiaPage
	require.NoError(t, json.Unmarshal([]byte(rest[:end]), &p))
	return p
}

// visit loads a page as an Inertia visit and returns its page object.
func (b *testBrowser) visit(u string) inertiaPage {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, u, nil)
	req.Header.Set("X-Inertia", "true")
	l := b.do(req, false)
	require.Equal(b.t, http.StatusOK, l.status, "%s: %s", u, l.body)
	var p inertiaPage
	require.NoError(b.t, json.Unmarshal([]byte(l.body), &p))
	return p
}

// testClientApp is an OAuth client: it serves its metadata and records the
// query its redirect URI receives.
type testClientApp struct {
	*httptest.Server
	callbacks []url.Values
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
				ClientID:      "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:  []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes: []string{"code"},
				GrantTypes:    []string{"authorization_code", "refresh_token"},
				Scope:         scope,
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
	pds := login_testutil.NewPassthroughProvider(t)
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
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
		"client_id": {f.app.clientID()}, "request_uri": {out.RequestURI},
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
	page := other.get(pagePath(consentPath, requestKey))
	require.Equal(t, http.StatusBadRequest, page.status)
	require.Contains(t, page.body, `"component":"Error"`)
	require.Contains(t, page.body, "This sign-in request expired.")

	approve := other.post("/oauth/consent", url.Values{"request": {requestKey}})
	require.Equal(t, http.StatusBadRequest, approve.status)
	require.Empty(t, f.app.callbacks, "no code for the other browser")

	// The owner can still finish.
	done := owner.post("/oauth/consent", url.Values{"request": {requestKey}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))
}

func TestConsentPageProps(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)

	page := b.visit(consent.url.String())
	require.Equal(t, "login/consent", page.Component)
	require.Equal(t, requestOf(t, consent.url), page.str(t, "request"))
	var scopes []string
	page.prop(t, "scopes", &scopes)
	require.Equal(t, []string{"atproto"}, scopes)
	require.Equal(t, f.app.clientID(), page.str(t, "clientId"))
}

func TestCallbackUnknownStateRendersErrorPage(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)

	html := b.newRequest(http.MethodGet, "/oauth-callback?state=nope", nil)
	html.Header.Set("Accept", "text/html")
	page := b.do(html, false)
	require.Equal(t, http.StatusBadRequest, page.status)
	require.Contains(t, page.header.Get("Content-Type"), "text/html")
	require.Contains(t, page.body, `"component":"Error"`)
	require.Contains(t, page.body, "unknown or expired login state")

	js := b.newRequest(http.MethodGet, "/oauth-callback?state=nope", nil)
	js.Header.Set("Accept", "application/json")
	res := b.do(js, false)
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Contains(t, res.header.Get("Content-Type"), "application/json")
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.body), &body))
}

func TestStaleAuthSessionCookieDoesNotBreakAuthorize(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	base, err := url.Parse(f.srv.URL)
	require.NoError(t, err)
	// The gorilla/sessions cookie pear set before it moved to Laravel
	// sessions may still be in browsers.
	b.client.Jar.SetCookies(
		base,
		[]*http.Cookie{{Name: "auth-session", Value: "garbage", Path: "/"}},
	)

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
		if c.Name == LoginHintCookieName {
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

func TestBrowserCSRFSkipsOnlyAuthorize(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	crossSite := func(path string) landing {
		req := b.newRequest(http.MethodPost, path, url.Values{"request": {"anything"}})
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		return b.do(req, false)
	}

	// A client may POST its authorization request from its own site.
	authorize := crossSite("/oauth/authorize")
	require.NotEqual(t, http.StatusForbidden, authorize.status, authorize.body)
	require.Equal(t, http.StatusBadRequest, authorize.status, authorize.body)

	// Approving access is pear's own form, which no other site may post.
	require.Equal(t, http.StatusForbidden, crossSite("/oauth/consent").status)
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
		require.Equal(
			t,
			map[string]string{"handle": "Enter your handle."},
			b.visit(back.String()).errors(t),
		)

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
		back := b.visit(res.header.Get("Location"))
		require.Equal(t, map[string]string{"handle": errHandleInvalid}, back.errors(t))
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

	page := b.get("/oauth/authorize?request_uri=any&disambiguation=nobody.example.com")

	require.Equal(t, http.StatusBadRequest, page.status)
	require.Contains(t, page.body, `"component":"Error"`)
	require.Contains(t, page.body, msgAccountNotFound)
}

// The redirect back to the app leaves the granted scopes out: the token
// response carries them, and a group's expanded permission sets would push
// the URL past what servers accept (16 KB at Node and Cloudflare).
func TestAuthorizeRedirectOmitsScope(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	res := b.inertiaPostJSON("/oauth/consent", map[string]string{
		"request": requestOf(t, consent.url),
	})
	loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	require.NotEmpty(t, loc.Query().Get("code"))
	require.Equal(t, "client-state", loc.Query().Get("state"))
	require.False(t, loc.Query().Has("scope"), loc.String())
}
