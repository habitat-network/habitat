package oauthserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/stretchr/testify/require"
)

const (
	appURI     = "com.example.app:/callback"
	refusedURI = "about://client.example/callback"
)

// publicDocument is the document of a native app that has no keys, and may be
// sent to any of uris.
func publicDocument(uris ...string) map[string]any {
	document := signingDocument(jose.ES256)
	delete(document, "jwks_uri")
	delete(document, "token_endpoint_auth_signing_alg")
	document["token_endpoint_auth_method"] = "none"
	document["redirect_uris"] = uris
	return document
}

// newRedirectServer is a server with one client, an app with publicDocument.
func newRedirectServer(t *testing.T, uris ...string) browserFixture {
	t.Helper()
	return newSigningServer(t, publicDocument(uris...), nil)
}

// redirectFlow is a flow of the app that asks to be sent to uri.
func (f browserFixture) redirectFlow(uri string) pkceFlow {
	flow := f.newFlow("client-state")
	flow.config.ClientID = signingClientID
	flow.config.RedirectURL = uri
	return flow
}

// consentAt starts flow at an authorize endpoint, signs testPerson in, and
// returns the request's key.
func (f browserFixture) consentAt(
	t *testing.T, b *testBrowser, endpoint string, flow pkceFlow,
) string {
	t.Helper()
	start := unpushedURL(t, flow, nil)
	if endpoint == MCPAuthorizePath {
		_, start = f.signInAtMCPDoor(t, b, flow)
	}
	page := b.get(start)
	require.Equal(t, consentPath, page.url.Path, page.body)
	return requestOf(t, page.url)
}

// authorizeEndpoints are the endpoints an app sends people to.
var authorizeEndpoints = []string{"/oauth/authorize", MCPAuthorizePath}

// visits are the ways a browser makes a request: by itself, and through the
// Inertia client.
var visits = map[string]func(b *testBrowser, method, u string, form url.Values) landing{
	"plain": func(b *testBrowser, method, u string, form url.Values) landing {
		return b.do(b.newRequest(method, u, form), false)
	},
	"Inertia": func(b *testBrowser, method, u string, form url.Values) landing {
		req := b.newRequest(method, u, form)
		req.Header.Set("X-Inertia", "true")
		return b.do(req, false)
	},
}

// sentTo is where res sends the browser, if anywhere.
func sentTo(res landing) string {
	return res.header.Get("Location") + res.header.Get("X-Inertia-Location")
}

// requireRedirectRefused checks that res is pear's own error page.
func requireRedirectRefused(t *testing.T, res landing) {
	t.Helper()
	require.Empty(t, sentTo(res))
	res.res.AssertBadRequest().
		AssertInertia("Error").
		AssertProp("error.message", msgClientInvalid)
}

func TestIsRefusedRedirect(t *testing.T) {
	for _, uri := range []string{
		"javascript:x", "vbscript:x", "data:x", "file:///x", "ftp://x", "blob:x", "about:x",
		"About:x", "ABOUT:x", " about:x", "\x00\x1f \nabout:x", "a\tb\ro\nut:x", "about\n:x",
		// Browsers read these relative to the page they are on.
		"https:/ui/x", "https:x", "https:?x", "https:", "HTTPS:/ui/x", "http:/ui/x", "http:x",
		"ht\ttps:/\n", "https:\\x",
		// As Go writes https:/\x, which a browser would open at x.
		"https:/%5Cx",
	} {
		require.True(t, isRefusedRedirect(uri), "%q", uri)
	}
	for _, uri := range []string{
		"", "about", "/about:x", "https://client.example/about:x", "http://127.0.0.1/x", appURI,
		"https:///client.example/callback", "HTTPS://client.example", "https:/\t/client.example",
		"about.example:/x", "x-about:x", "ab out:x", "\u00a0about:x",
	} {
		require.False(t, isRefusedRedirect(uri), "%q", uri)
	}
}

func TestRefusedRedirectsAtAuthorize(t *testing.T) {
	uris := []string{
		appURI,
		"https:/callback",
		"https:callback",
		"https:?callback",
		"HTTPS:/callback",
		"http:/callback",
		`https:\\client.example`,
		`https:/\client.example`,
		`https:\/client.example`,
		`https:\callback`,
	}
	for _, scheme := range refusedSchemes {
		uris = append(uris,
			scheme+"://client.example/callback", scheme+":callback",
			strings.ToUpper(scheme)+"://127.0.0.1/callback",
		)
	}
	f := newRedirectServer(t, uris...)
	unnamed := newRedirectServer(t, refusedURI)
	for _, endpoint := range authorizeEndpoints {
		for visit, open := range visits {
			t.Run(endpoint+" "+visit, func(t *testing.T) {
				start := func(f browserFixture, uri string, extra url.Values) landing {
					flow := f.redirectFlow(uri)
					flow.config.Endpoint.AuthURL = f.srv.URL + endpoint
					u := unpushedURL(t, flow, extra)
					return open(newTestBrowser(t, f.srv), http.MethodGet, u, nil)
				}
				for _, uri := range uris[1:] {
					requireRedirectRefused(t, start(f, uri, nil))
				}
				// The app has only one, so that is where it would be sent.
				requireRedirectRefused(t, start(unnamed, "", nil))

				// Errors go to the redirect URI too.
				for name, extra := range map[string]url.Values{
					"scope not in the document": {"scope": {"atproto transition:generic"}},
					"short state":               {"state": {"x"}},
					"response mode":             {"response_mode": {"form_post"}},
				} {
					requireRedirectRefused(t, start(f, refusedURI, extra))
					require.Contains(t, sentTo(start(f, appURI, extra)), appURI+"?error=", name)
				}
			})
		}
	}
}

// Browsers read these as refusedURI. fosite can't, so nobody is sent there.
func TestOddlySpelledRedirects(t *testing.T) {
	uris := []string{" " + refusedURI, "\x01" + refusedURI, "\t" + refusedURI, "ab\nout:callback"}
	f := newRedirectServer(t, uris...)
	for _, endpoint := range authorizeEndpoints {
		for visit, open := range visits {
			t.Run(endpoint+" "+visit, func(t *testing.T) {
				for _, uri := range uris {
					flow := f.redirectFlow(uri)
					flow.config.Endpoint.AuthURL = f.srv.URL + endpoint
					u := unpushedURL(t, flow, nil)
					res := open(newTestBrowser(t, f.srv), http.MethodGet, u, nil)
					require.Equal(t, http.StatusBadRequest, res.status, "%q", uri)
					require.Empty(t, sentTo(res), "%q", uri)
				}
			})
		}
	}
}

func TestRefusedRedirectAtPAR(t *testing.T) {
	f := newRedirectServer(t, appURI, refusedURI)
	push := func(uri string) (int, string) {
		form := signingRequest("atproto")
		form.Set("redirect_uri", uri)
		w := postBody(t, f.o.HandlePAR, "/", bodyEncodings["urlencoded"], form)
		return w.Code, w.Body.String()
	}
	status, body := push(refusedURI)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Contains(t, body, "invalid_request")
	require.Contains(t, body, "another site")
	status, body = push(appURI)
	require.Equal(t, http.StatusCreated, status, body)
}

// A request may have been saved before its redirect URI was checked.
func TestSavedRequestWithRefusedRedirect(t *testing.T) {
	f := newRedirectServer(t, appURI, refusedURI)
	flow := f.redirectFlow(appURI)
	save := func(t *testing.T, request string) {
		t.Helper()
		kv, key := f.o.storage.kv, requestEntryKey(request)
		var saved requestRecord
		require.NoError(t, kv.Get(t.Context(), key, &saved))
		require.Equal(t, appURI, saved.RedirectURI)
		saved.RedirectURI = refusedURI
		require.NoError(t, kv.Put(t.Context(), key, saved, parSessionTTL))
	}
	atConsent := func(t *testing.T, b *testBrowser) string {
		t.Helper()
		return f.consentAt(t, b, "/oauth/authorize", flow)
	}
	atHandle := func(t *testing.T, b *testBrowser) string {
		t.Helper()
		return requestOf(t, b.get(unpushedURL(t, f.atMCPDoor(flow), nil)).url)
	}
	for name, tt := range map[string]struct {
		reach        func(t *testing.T, b *testBrowser) string
		method, path string
		field        string
	}{
		"opened":       {atConsent, http.MethodGet, "/oauth/authorize", "request_uri"},
		"consent page": {atConsent, http.MethodGet, consentPath, "request"},
		"approve":      {atConsent, http.MethodPost, "/oauth/consent", "request"},
		"deny":         {atConsent, http.MethodPost, "/oauth/consent/deny", "request"},
		"handle page":  {atHandle, http.MethodGet, MCPAuthorizePagePath, "request"},
		"handle":       {atHandle, http.MethodPost, MCPAuthorizeSubmitPath, "request"},
	} {
		for visit, open := range visits {
			t.Run(name+" "+visit, func(t *testing.T) {
				b := newTestBrowser(t, f.srv)
				request := tt.reach(t, b)
				save(t, request)
				u, form := tt.path, url.Values{tt.field: {request}, "handle": {testPerson}}
				if tt.method == http.MethodGet {
					u, form = u+"?"+form.Encode(), nil
				}
				requireRedirectRefused(t, open(b, tt.method, u, form))
			})
		}
	}
	t.Run("back from the login provider", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		request, provider := f.signInAtMCPDoor(t, b, flow)
		save(t, request)
		page := b.get(provider)
		require.Equal(t, "/oauth-callback", page.url.Path)
		requireRedirectRefused(t, page)
	})
}

// That a client has another redirect URI, which is refused, doesn't matter.
func TestOtherRedirectsStillWork(t *testing.T) {
	uris := []string{
		appURI, "cursor://anysphere.mcp/callback", "https://client.example/callback",
		"http://127.0.0.1/callback", "https:///client.example/callback",
	}
	f := newRedirectServer(t, append(uris, refusedURI)...)
	for _, endpoint := range authorizeEndpoints {
		for visit, open := range visits {
			for _, uri := range uris {
				t.Run(endpoint+" "+visit+" "+uri, func(t *testing.T) {
					for path, want := range map[string]string{
						"/oauth/consent": uri + "?code=", "/oauth/consent/deny": uri + "?error=",
					} {
						b := newTestBrowser(t, f.srv)
						request := f.consentAt(t, b, endpoint, f.redirectFlow(uri))
						res := open(b, http.MethodPost, path, url.Values{"request": {request}})
						require.Contains(t, sentTo(res), want)
					}
				})
			}
		}
	}
}
