package oauthserver

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric/noop"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/pdsoauth"
)

// serveWeb serves res through a one-route web.Kernel, as the browser routes
// do, and returns what a client receives.
func serveWeb(
	t *testing.T,
	req *http.Request,
	res func(r *web.Request) *web.Response,
) *http.Response {
	t.Helper()
	rt := routing.New()
	rt.Any("/", res)
	h, err := rt.Handler()
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	(&web.Kernel{Config: config.Default(), Handler: h}).ServeHTTP(rec, req)
	return rec.Result()
}

func newParityServer(t *testing.T) *OAuthServer {
	t.Helper()
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
	)
	require.NoError(t, err)
	return o
}

// sortedValues makes url.Values comparable as sets: fosite and pear may add
// keys and repeated values in different orders.
func sortedValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = slices.Sorted(slices.Values(vs))
	}
	return out
}

type parsedLocation struct {
	Scheme, Host, Path string
	Query, Fragment    url.Values
}

func parseLocation(t *testing.T, raw string) parsedLocation {
	t.Helper()
	if raw == "" {
		return parsedLocation{}
	}
	u, err := url.Parse(raw)
	require.NoError(t, err)
	fragment, err := url.ParseQuery(u.Fragment)
	require.NoError(t, err)
	return parsedLocation{
		Scheme:   u.Scheme,
		Host:     u.Host,
		Path:     u.Path,
		Query:    sortedValues(u.Query()),
		Fragment: sortedValues(fragment),
	}
}

func mediaType(t *testing.T, header string) string {
	t.Helper()
	if header == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(header)
	require.NoError(t, err)
	return mt
}

// requireSameAuthorizeResponse compares what a browser acts on.
func requireSameAuthorizeResponse(t *testing.T, want, got *http.Response) {
	t.Helper()
	require.Equal(t, want.StatusCode, got.StatusCode)
	require.Equal(
		t,
		parseLocation(t, want.Header.Get("Location")),
		parseLocation(t, got.Header.Get("Location")),
	)
	for _, h := range []string{"Cache-Control", "Pragma", "X-Custom"} {
		require.Equal(t, want.Header.Get(h), got.Header.Get(h), h)
	}
	require.Equal(
		t,
		mediaType(t, want.Header.Get("Content-Type")),
		mediaType(t, got.Header.Get("Content-Type")),
	)
	if want.StatusCode != http.StatusSeeOther {
		var wantBody, gotBody map[string]any
		require.NoError(t, json.NewDecoder(want.Body).Decode(&wantBody))
		require.NoError(t, json.NewDecoder(got.Body).Decode(&gotBody))
		require.Equal(t, wantBody, gotBody)
	}
}

// addToLocation adds a parameter to the redirect res where mode puts them.
func addToLocation(
	t *testing.T, res *http.Response, mode fosite.ResponseModeType, key, value string,
) {
	t.Helper()
	param := url.Values{key: {value}}.Encode()
	loc := res.Header.Get("Location")
	require.Contains(t, loc, "error=")
	if mode == fosite.ResponseModeFragment {
		res.Header.Set("Location", loc+"&"+param)
		return
	}
	u, err := url.Parse(loc)
	require.NoError(t, err)
	u.RawQuery += "&" + param
	res.Header.Set("Location", u.String())
}

func TestAuthorizeResponsesMatchFosite(t *testing.T) {
	o := newParityServer(t)
	modes := map[string]fosite.ResponseModeType{
		"default":  fosite.ResponseModeDefault,
		"query":    fosite.ResponseModeQuery,
		"fragment": fosite.ResponseModeFragment,
	}
	redirects := map[string]string{
		"plain redirect uri": "https://client.example/cb",
		// state is also a key the response sets.
		"redirect uri with its own query": "https://client.example/cb?keep=1&state=old",
	}
	// newRequest builds a fresh request per writer: fosite's writers change
	// the request's redirect URI in place.
	newRequest := func(mode fosite.ResponseModeType, redirect string, valid bool) *fosite.AuthorizeRequest {
		ar := fosite.NewAuthorizeRequest()
		u, err := url.Parse(redirect)
		require.NoError(t, err)
		ar.RedirectURI = u
		ar.State = "client-state"
		ar.ResponseMode = mode
		registered := redirect
		if !valid {
			registered = "https://elsewhere.example/cb"
		}
		ar.Client = &fosite.DefaultClient{ID: "client", RedirectURIs: []string{registered}}
		return ar
	}
	errs := map[string]error{
		"invalid request": fosite.ErrInvalidRequest.WithHint(
			"PKCE with the S256 code challenge method is required.",
		),
		"access denied": fosite.ErrAccessDenied,
	}

	for modeName, mode := range modes {
		for redirectName, redirect := range redirects {
			t.Run(modeName+"/"+redirectName+"/success", func(t *testing.T) {
				resp := fosite.NewAuthorizeResponse()
				resp.AddParameter("code", "the-code")
				resp.AddParameter("state", "client-state")
				resp.AddParameter("scope", "atproto")
				resp.AddParameter("iss", "https://habitat.example")
				resp.AddHeader("X-Custom", "kept")

				rec := httptest.NewRecorder()
				o.provider.WriteAuthorizeResponse(
					t.Context(),
					rec,
					newRequest(mode, redirect, true),
					resp,
				)

				ar := newRequest(mode, redirect, true)
				got := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody),
					func(*web.Request) *web.Response {
						return authorizeRedirect(ar, resp)
					})
				defer func() { _ = got.Body.Close() }()
				requireSameAuthorizeResponse(t, rec.Result(), got)
				require.Equal(t, redirect, ar.GetRedirectURI().String(),
					"pear must not change the request's redirect URI")
			})

			for errName, authErr := range errs {
				for _, valid := range []bool{true, false} {
					name := modeName + "/" + redirectName + "/" + errName
					if !valid {
						name += "/unregistered redirect uri"
					}
					t.Run(name, func(t *testing.T) {
						rec := httptest.NewRecorder()
						o.provider.WriteAuthorizeError(
							t.Context(), rec, newRequest(mode, redirect, valid), authErr,
						)

						got := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody),
							func(r *web.Request) *web.Response {
								return o.authorizeError(
									r.Context(),
									newRequest(mode, redirect, valid),
									authErr,
								)
							})
						defer func() { _ = got.Body.Close() }()
						want := rec.Result()
						if valid {
							// The one thing pear adds: fosite's errors don't name the issuer.
							addToLocation(t, want, mode, "iss", o.issuer)
						}
						requireSameAuthorizeResponse(t, want, got)
					})
				}
			}
		}
	}

	t.Run("no request", func(t *testing.T) {
		got := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody),
			func(r *web.Request) *web.Response {
				return o.authorizeError(r.Context(), nil, fosite.ErrInvalidRequest)
			})
		defer func() { _ = got.Body.Close() }()
		require.Equal(t, http.StatusBadRequest, got.StatusCode)
		require.Equal(t, "no-store", got.Header.Get("Cache-Control"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(got.Body).Decode(&body))
		require.Equal(t, "invalid_request", body["error"])
	})
}

// captureLogs returns what is logged from here to the end of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

// The debug text is kept from clients, so the log is the only place for it.
func TestAuthorizeErrorLogsDebugText(t *testing.T) {
	o := newParityServer(t)
	logs := captureLogs(t)
	got := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody),
		func(r *web.Request) *web.Response {
			return o.authorizeError(
				r.Context(), nil, fosite.ErrInvalidRequest.WithDebug("the detail"),
			)
		})
	defer func() { _ = got.Body.Close() }()
	body, err := io.ReadAll(got.Body)
	require.NoError(t, err)
	require.NotContains(t, string(body), "the detail")
	require.Contains(t, logs.String(), "the detail")
	require.Contains(t, logs.String(), "invalid_request")
	require.NotContains(t, logs.String(), "token")
}

func TestLeaveUsesInertiaLocation(t *testing.T) {
	const loc = "https://client.example/cb?code=abc"
	handler := func(*web.Request) *web.Response {
		return leave(loc)
	}

	t.Run("inertia visit", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		req.Header.Set("X-Inertia", "true")
		res := serveWeb(t, req, handler)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusConflict, res.StatusCode)
		require.Equal(t, loc, res.Header.Get("X-Inertia-Location"))
	})

	t.Run("plain request", func(t *testing.T) {
		res := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody), handler)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		require.Equal(t, loc, res.Header.Get("Location"))
	})
}

func TestLeaveRefusesRedirects(t *testing.T) {
	for _, loc := range []string{refusedURI, "\tABOUT:callback", "https:/callback"} {
		for _, inertiaVisit := range []string{"", "true"} {
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			req.Header.Set("X-Inertia", inertiaVisit)
			res := serveWeb(t, req, func(*web.Request) *web.Response { return leave(loc) })
			require.NoError(t, res.Body.Close())
			require.Equal(t, http.StatusBadRequest, res.StatusCode)
			require.Empty(t, res.Header.Get("Location"))
			require.Empty(t, res.Header.Get("X-Inertia-Location"))
		}
	}
}
