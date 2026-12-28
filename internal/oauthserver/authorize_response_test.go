package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/telemetry/testutil"
)

// answerParams checks that location is redirect with parameters added, and
// returns those in the query and in the fragment. answer is whichever of the two
// has the answer.
func answerParams(
	t *testing.T, location, redirect string,
) (query, fragment, answer url.Values) {
	t.Helper()
	got, err := url.Parse(location)
	require.NoError(t, err)
	want, err := url.Parse(redirect)
	require.NoError(t, err)
	query = got.Query()
	fragment, err = url.ParseQuery(got.Fragment)
	require.NoError(t, err)
	want.RawQuery, got.RawQuery, got.Fragment = "", "", ""
	require.Equal(t, want.String(), got.String())
	if len(fragment) > 0 {
		return query, fragment, fragment
	}
	return query, fragment, query
}

func TestAnswerLocation(t *testing.T) {
	const (
		plain = "http://127.0.0.1:5173/callback"
		// state and iss are also parameters of every answer.
		withQuery = plain + "?keep=1&state=old&iss=other"
	)
	// open returns a request from a client that registered redirect.
	open := func(
		t *testing.T, o *OAuthServer, door Door, redirect, mode string,
	) (*Request, error) {
		t.Helper()
		params := newRequestForm()
		params.Set("client_id", "http://localhost?redirect_uri="+url.QueryEscape(redirect))
		params.Set("redirect_uri", redirect)
		params.Set("response_mode", mode)
		return o.OpenRequest(t.Context(), door, params)
	}
	denial := fosite.ErrAccessDenied.WithHint("The person said no.").WithDebug("the detail")
	const denialText = "The resource owner or authorization server denied the request. " +
		"The person said no."

	// An approval leaves out the granted scopes: a group's can push the URL past
	// what servers accept.
	for name, tt := range map[string]struct {
		door                       Door
		redirect, mode             string
		approved, approvedFragment url.Values // but the code
		refused, refusedFragment   url.Values // but the description
	}{
		"default mode": {
			ATProto, plain, "",
			url.Values{"state": {"client-state"}, "iss": {testIssuer}},
			url.Values{},
			url.Values{"state": {"client-state"}, "iss": {testIssuer}}, url.Values{},
		},
		"query, and the redirect URI has one": {
			ATProto, withQuery, "query",
			url.Values{"keep": {"1"}, "state": {"client-state"}, "iss": {testIssuer}},
			url.Values{},
			url.Values{
				"keep": {"1"}, "state": {"client-state", "old"}, "iss": {testIssuer, "other"},
			},
			url.Values{},
		},
		"fragment, at the MCP door": {
			MCP, withQuery, "fragment",
			url.Values{"keep": {"1"}, "state": {"old"}, "iss": {"other"}},
			url.Values{"state": {"client-state"}, "iss": {testIssuer + "/mcp"}},
			url.Values{"keep": {"1"}, "state": {"old"}, "iss": {"other"}},
			url.Values{"state": {"client-state"}, "iss": {testIssuer + "/mcp"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			req, err := open(t, o, tt.door, tt.redirect, tt.mode)
			require.NoError(t, err)

			answer := o.Refuse(t.Context(), req, denial)
			require.Nil(t, answer.Error)
			query, fragment, params := answerParams(t, answer.Location, tt.redirect)
			require.Equal(t, "access_denied", params.Get("error"))
			require.Equal(t, denialText, params.Get("error_description"))
			params.Del("error")
			params.Del("error_description")
			require.Equal(t, tt.refused, query)
			require.Equal(t, tt.refusedFragment, fragment)

			answer, err = o.Approve(t.Context(), req, Approval{
				Subject: "did:plc:person", Scopes: []string{"atproto"},
			})
			require.NoError(t, err)
			require.Nil(t, answer.Error)
			query, fragment, params = answerParams(t, answer.Location, tt.redirect)
			require.NotEmpty(t, params.Get("code"))
			params.Del("code")
			require.Equal(t, tt.approved, query)
			require.Equal(t, tt.approvedFragment, fragment)

			require.Equal(t, tt.redirect, req.GetRedirectURI().String(), "it is left alone")
		})
	}

	// fosite would answer this one with a page that posts the error.
	t.Run("a mode no client may use", func(t *testing.T) {
		o := newTestServer(t)
		req, err := open(t, o, ATProto, plain, "form_post")
		require.ErrorIs(t, err, fosite.ErrUnsupportedResponseMode)
		answer := o.Refuse(t.Context(), req, err)
		require.Nil(t, answer.Error)
		query, fragment, _ := answerParams(t, answer.Location, plain)
		require.Equal(t, "unsupported_response_mode", query.Get("error"))
		require.Equal(t, "client-state", query.Get("state"))
		require.Equal(t, testIssuer, query.Get("iss"))
		require.Empty(t, fragment)
	})
	t.Run("the legacy format", func(t *testing.T) {
		o := newTestServer(t)
		o.config.UseLegacyErrorFormat = true
		req, err := open(t, o, ATProto, plain, "")
		require.NoError(t, err)
		answer := o.Refuse(t.Context(), req, denial)
		query, _, _ := answerParams(t, answer.Location, plain)
		require.Equal(t, "The person said no.", query.Get("error_hint"))
		require.NotContains(t, answer.Location, "detail")
	})
	t.Run("a redirect URI its client didn't register", func(t *testing.T) {
		ar := fosite.NewAuthorizeRequest()
		var err error
		ar.RedirectURI, err = url.Parse(plain)
		require.NoError(t, err)
		ar.Client = &fosite.DefaultClient{RedirectURIs: []string{"https://elsewhere.example/cb"}}
		answer := newTestServer(t).Refuse(t.Context(), &Request{AuthorizeRequester: ar}, denial)
		require.Empty(t, answer.Location)
		require.Equal(t, http.StatusForbidden, answer.Error.CodeField)
		body, err := json.Marshal(answer.Error)
		require.NoError(t, err)
		require.JSONEq(t,
			`{"error":"access_denied","error_description":"`+denialText+`"}`, string(body))
	})
	t.Run("no request", func(t *testing.T) {
		answer := newTestServer(t).Refuse(t.Context(), nil, fosite.ErrInvalidRequest)
		require.Empty(t, answer.Location)
		require.Equal(t, http.StatusBadRequest, answer.Error.CodeField)
		require.Equal(t, "invalid_request", answer.Error.ErrorField)
	})
}

// Better no answer than a redirect to nowhere.
func TestNoRedirectLocation(t *testing.T) {
	_, err := redirectLocation(func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) })
	require.ErrorContains(t, err, "418")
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
