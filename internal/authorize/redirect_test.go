package authorize

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/oauthserver"
)

const (
	documentClientID = "https://client.example/client-metadata.json"
	appURI           = "com.example.app:/callback"
	refusedURI       = "about://client.example/callback"
)

// clientDocument is a client's metadata, and answers every request with that.
type clientDocument map[string]any

func (d clientDocument) RoundTrip(*http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	if err := json.NewEncoder(w).Encode(d); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

// appDocument is the document of a native app that has no keys, and may be sent
// to any of uris.
func appDocument(uris ...string) clientDocument {
	return clientDocument{
		"client_id":                  documentClientID,
		"application_type":           "native",
		"scope":                      "atproto",
		"redirect_uris":              uris,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"dpop_bound_access_tokens":   true,
		"token_endpoint_auth_method": "none",
	}
}

// newDocumentFixture is a pear that reads document as the one of any client.
func newDocumentFixture(t *testing.T, document clientDocument) browserFixture {
	t.Helper()
	return newBrowserFixtureWith(t, pearSetup{outbound: document})
}

// redirectFlow is a flow of the app that asks to be sent to uri.
func (f browserFixture) redirectFlow(uri string) pkceFlow {
	flow := f.newFlow("client-state")
	flow.config.ClientID = documentClientID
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
	if endpoint == oauthserver.MCPAuthorizePath {
		_, start = f.signInAtMCPDoor(t, b, flow)
	}
	page := b.get(start)
	require.Equal(t, consentPath, page.url.Path, page.body)
	return requestOf(t, page.url)
}

// authorizeEndpoints are the endpoints an app sends people to.
var authorizeEndpoints = []string{"/oauth/authorize", oauthserver.MCPAuthorizePath}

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

// requireRedirectRefused checks that res is pear's own error page, with message.
func requireRedirectRefused(t *testing.T, res landing, message string) {
	t.Helper()
	require.Empty(t, sentTo(res))
	res.res.AssertBadRequest().AssertInertia("Error").AssertProp("error.message", message)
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
	for _, scheme := range []string{
		"javascript", "vbscript", "data", "file", "ftp", "blob", "about",
	} {
		uris = append(uris,
			scheme+"://client.example/callback", scheme+":callback",
			strings.ToUpper(scheme)+"://127.0.0.1/callback",
		)
	}
	f := newDocumentFixture(t, appDocument(uris...))
	unnamed := newDocumentFixture(t, appDocument(refusedURI))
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
					requireRedirectRefused(t, start(f, uri, nil), msgClientInvalid)
				}
				// The app has only one, so that is where it would be sent.
				requireRedirectRefused(t, start(unnamed, "", nil), msgClientInvalid)

				// Errors go to the redirect URI too.
				for name, extra := range map[string]url.Values{
					"scope not in the document": {"scope": {"atproto transition:generic"}},
					"short state":               {"state": {"x"}},
					"response mode":             {"response_mode": {"form_post"}},
				} {
					requireRedirectRefused(t, start(f, refusedURI, extra), msgClientInvalid)
					to := sentTo(start(f, appURI, extra))
					require.True(t, strings.HasPrefix(to, appURI+"?"), "%s: %s", name, to)
					require.Contains(t, to, "&error=", name)
				}
			})
		}
	}
}

// Browsers read these as refusedURI. fosite can't, so nobody is sent there.
func TestOddlySpelledRedirects(t *testing.T) {
	uris := []string{" " + refusedURI, "\x01" + refusedURI, "\t" + refusedURI, "ab\nout:callback"}
	f := newDocumentFixture(t, appDocument(uris...))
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

// A request may have been saved before its redirect URI was checked.
func TestSavedRequestWithRefusedRedirect(t *testing.T) {
	f := newDocumentFixture(t, appDocument(appURI, refusedURI))
	flow := f.redirectFlow(appURI)
	save := func(t *testing.T, request string) {
		t.Helper()
		kv := f.o.authorize.interactions.kv
		var saved interaction
		require.NoError(t, kv.Get(t.Context(), request, &saved))
		require.Equal(t, appURI, saved.Form.Get("redirect_uri"))
		saved.Form.Set("redirect_uri", refusedURI)
		require.NoError(t, kv.Put(t.Context(), request, saved, interactionTTL))
	}
	atConsent := func(t *testing.T, b *testBrowser) string {
		t.Helper()
		return f.consentAt(t, b, "/oauth/authorize", flow)
	}
	atAccount := func(t *testing.T, b *testBrowser) string {
		t.Helper()
		return requestOf(t, b.get(unpushedURL(t, f.atMCPDoor(flow), nil)).url)
	}
	for name, tt := range map[string]struct {
		reach        func(t *testing.T, b *testBrowser) string
		method, path string
	}{
		"consent page": {atConsent, http.MethodGet, consentPath},
		"approve":      {atConsent, http.MethodPost, consentPath},
		"deny":         {atConsent, http.MethodPost, denyPath},
		"account page": {atAccount, http.MethodGet, accountPath},
	} {
		for visit, open := range visits {
			t.Run(name+" "+visit, func(t *testing.T) {
				b := newTestBrowser(t, f.srv)
				request := tt.reach(t, b)
				u, form := pagePath(tt.path, request), url.Values(nil)
				if tt.method == http.MethodPost {
					u, form = tt.path, url.Values{"request": {request}, "account": {testPerson}}
				}
				save(t, request)
				requireRedirectRefused(t, open(b, tt.method, u, form), msgRequestExpired)
			})
		}
	}
	t.Run("back from the login provider", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		request, provider := f.signInAtMCPDoor(t, b, flow)
		save(t, request)
		page := b.get(provider)
		require.Equal(t, consentPath, page.url.Path)
		requireRedirectRefused(t, page, msgRequestExpired)
	})
}

// That a client has another redirect URI, which is refused, doesn't matter.
func TestOtherRedirectsStillWork(t *testing.T) {
	uris := []string{
		appURI, "cursor://anysphere.mcp/callback", "https://client.example/callback",
		"http://127.0.0.1/callback", "https:///client.example/callback",
	}
	f := newDocumentFixture(t, appDocument(append(uris, refusedURI)...))
	for _, endpoint := range authorizeEndpoints {
		for visit, open := range visits {
			for _, uri := range uris {
				t.Run(endpoint+" "+visit+" "+uri, func(t *testing.T) {
					for path, want := range map[string]string{
						consentPath: "code=", denyPath: "&error=access_denied",
					} {
						b := newTestBrowser(t, f.srv)
						request := f.consentAt(t, b, endpoint, f.redirectFlow(uri))
						res := open(b, http.MethodPost, path, consentFields(b, request))
						require.True(t, strings.HasPrefix(sentTo(res), uri+"?"), sentTo(res))
						require.Contains(t, sentTo(res), want)
					}
				})
			}
		}
	}
}

// The consent page only links to other sites, whatever the app's document says.
func TestConsentPageLinks(t *testing.T) {
	for uri, want := range map[string]string{
		"https://client.example/terms": "https://client.example/terms",
		"http://client.example/terms":  "http://client.example/terms",
		"":                             "",
		"/terms":                       "",
		"https:/terms":                 "",
		"about:terms":                  "",
		"com.example.app:/terms":       "",
	} {
		t.Run(uri, func(t *testing.T) {
			for link, prop := range map[string]string{
				"tos_uri": "tosUri", "policy_uri": "policyUri",
			} {
				document := appDocument(appURI)
				document[link] = uri
				f := newDocumentFixture(t, document)
				b := newTestBrowser(t, f.srv)
				request := f.consentAt(t, b, "/oauth/authorize", f.redirectFlow(appURI))
				b.visit(pagePath(consentPath, request)).
					AssertInertia("authorize/consent").
					AssertProp(prop, want)
			}
		})
	}
}

// A request object is checked where it counts, which is the URL. In a body it
// isn't read.
func TestRequestObjectAtAuthorize(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	const body = "--x\r\nContent-Disposition: form-data; name=request\r\n\r\nunchecked\r\n--x--\r\n"
	for _, endpoint := range authorizeEndpoints {
		flow := f.newFlow("client-state")
		flow.config.Endpoint.AuthURL = f.srv.URL + endpoint
		flow.config.Scopes = []string{"atproto", "openid"}

		res := b.step(unpushedURL(t, flow, url.Values{"request": {"unchecked"}}))
		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		require.Contains(t, res.body, "must be a compact JWT")

		r := httptest.NewRequest(
			http.MethodGet, b.abs(unpushedURL(t, flow, nil)), strings.NewReader(body),
		)
		r.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		res = b.do(r, false)
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Contains(t, res.header.Get("Location"), "error=invalid_scope")
	}
}
