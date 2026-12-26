package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/telemetry/testutil"
)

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

// requireSameAuthorizeResponse compares what a browser acts on. The status of a
// redirect and the headers are package authorize's, whose TestRespond checks
// them.
func requireSameAuthorizeResponse(t *testing.T, want *http.Response, got Answer) {
	t.Helper()
	require.Equal(t, parseLocation(t, want.Header.Get("Location")), parseLocation(t, got.Location))
	if want.StatusCode == http.StatusSeeOther {
		require.Nil(t, got.Error)
		return
	}
	require.Equal(t, want.StatusCode, got.Error.CodeField)
	body, err := json.Marshal(got.Error)
	require.NoError(t, err)
	var wantBody, gotBody map[string]any
	require.NoError(t, json.NewDecoder(want.Body).Decode(&wantBody))
	require.NoError(t, json.Unmarshal(body, &gotBody))
	require.Equal(t, wantBody, gotBody)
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
	o := newTestServer(t)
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

				rec := httptest.NewRecorder()
				o.provider.WriteAuthorizeResponse(
					t.Context(),
					rec,
					newRequest(mode, redirect, true),
					resp,
				)

				ar := newRequest(mode, redirect, true)
				got := Answer{Location: successLocation(ar, resp)}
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

						got := o.Refuse(t.Context(), &Request{
							AuthorizeRequester: newRequest(mode, redirect, valid), Door: ATProto,
						}, authErr)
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
		got := o.Refuse(t.Context(), nil, fosite.ErrInvalidRequest)
		require.Empty(t, got.Location)
		require.Equal(t, http.StatusBadRequest, got.Error.CodeField)
		require.Equal(t, "invalid_request", got.Error.ErrorField)
	})
}

// The debug text is kept from clients, so the log is the only place for it.
func TestAuthorizeErrorLogsDebugText(t *testing.T) {
	o := newTestServer(t)
	logs := testutil.CaptureLogs(t)
	got := o.Refuse(t.Context(), nil, fosite.ErrInvalidRequest.WithDebug("the detail"))
	body, err := json.Marshal(got.Error)
	require.NoError(t, err)
	require.NotContains(t, string(body), "the detail")
	require.Contains(t, logs.String(), "the detail")
	require.Contains(t, logs.String(), "invalid_request")
	require.NotContains(t, logs.String(), "token")
}

// A person's no isn't a failure.
func TestDenialIsNotLogged(t *testing.T) {
	o := newTestServer(t)
	logs := testutil.CaptureLogs(t)
	o.Refuse(t.Context(), nil, fosite.ErrAccessDenied.WithDebug("the detail"))
	require.Empty(t, logs.String())
}
