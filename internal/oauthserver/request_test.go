package oauthserver

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

// newRequestForm returns a request that opens at either door, from a client
// that needs no metadata document.
func newRequestForm() url.Values {
	return url.Values{
		"client_id": {
			"http://localhost?redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback"),
		},
		"redirect_uri":          {"http://127.0.0.1:5173/callback"},
		"response_type":         {"code"},
		"scope":                 {"atproto"},
		"state":                 {"client-state"},
		"code_challenge":        {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"},
		"code_challenge_method": {"S256"},
	}
}

// newRequestURI returns a name like those pushed requests get.
func newRequestURI() string {
	return pushedRequestPrefix + base64.RawURLEncoding.EncodeToString(make([]byte, 32))
}

func TestOpenedRequestReplays(t *testing.T) {
	mcp := testIssuer + "/mcp"
	for name, tt := range map[string]struct {
		door     Door
		resource string
		audience fosite.Arguments
	}{
		"atproto names no audience":       {ATProto, mcp, nil},
		"mcp without a resource":          {MCP, "", nil},
		"mcp keeps the resource it named": {MCP, mcp + "/", fosite.Arguments{mcp}},
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			params := newRequestForm()
			params.Set("resource", tt.resource)
			// Not how an audience is asked for, at either door.
			params.Set("audience", mcp+"/did:plc:other")

			opened, err := o.OpenRequest(t.Context(), tt.door, params)
			require.NoError(t, err)
			require.Equal(t, tt.audience, opened.GetRequestedAudience())
			require.Equal(t, mcp+"/did:plc:other", params.Get("audience"), "params are left alone")

			replayed, err := o.ReplayRequest(t.Context(), tt.door, opened.Form())
			require.NoError(t, err)
			require.Equal(t, tt.door, replayed.Door)
			require.Equal(t, opened.Client(), replayed.Client())
			require.Equal(t, opened.Form(), replayed.Form())
			require.Equal(t, opened.GetRedirectURI(), replayed.GetRedirectURI())
			require.Equal(t, opened.GetRequestedScopes(), replayed.GetRequestedScopes())
			require.ElementsMatch(t, tt.audience, replayed.GetRequestedAudience())
			require.Equal(t, opened.GetState(), replayed.GetState())
		})
	}
}

func TestReplayValidatesAgain(t *testing.T) {
	o := newTestServer(t)
	form := newRequestForm()
	form.Set("redirect_uri", "https://another.example/callback")
	req, err := o.ReplayRequest(t.Context(), ATProto, form)
	require.ErrorIs(t, err, fosite.ErrInvalidRequest)
	require.False(t, req.IsRedirectURIValid())
}

func TestFormHasNoCredentials(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	params.Set("client_assertion", "secret")
	params.Set("client_assertion_type", "jwt")
	params.Set("client_secret", "secret")
	req, err := o.OpenRequest(t.Context(), ATProto, params)
	require.NoError(t, err)
	require.Equal(t, newRequestForm(), req.Form())
}

// pushRequest pushes the request params describe, and returns its name.
func pushRequest(t *testing.T, o *OAuthServer, params url.Values) (requestURI string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/oauth/par", strings.NewReader(params.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.HandlePAR(w, r)
	require.Equal(t, http.StatusCreated, w.Code, w.Body)
	_, after, ok := strings.Cut(w.Body.String(), `"request_uri":"`)
	require.True(t, ok, w.Body)
	requestURI, _, _ = strings.Cut(after, `"`)
	return requestURI
}

func TestOpenPushedRequest(t *testing.T) {
	push := func(t *testing.T, o *OAuthServer) (requestURI string) {
		t.Helper()
		return pushRequest(t, o, newRequestForm())
	}
	open := func(o *OAuthServer, requestURI, clientID string) (*Request, error) {
		return o.OpenRequest(t.Context(), ATProto, url.Values{
			"request_uri": {requestURI}, "client_id": {clientID},
			// Ignored, as everything but client_id is.
			"scope": {"space:*"}, "state": {"another-state"}, "login_hint": {"mallory"},
		})
	}
	clientID := newRequestForm().Get("client_id")

	t.Run("once, as it was pushed", func(t *testing.T) {
		o := newTestServer(t)
		uri := push(t, o)
		req, err := open(o, uri, clientID)
		require.NoError(t, err)
		require.Equal(t, newRequestForm(), req.Form())
		_, err = open(o, uri, clientID)
		require.ErrorIs(t, err, fosite.ErrInvalidRequestURI)
	})
	t.Run("only by its client", func(t *testing.T) {
		o := newTestServer(t)
		_, err := open(o, push(t, o), "https://another.example/client-metadata.json")
		require.ErrorIs(t, err, ErrClientMismatch)
	})
	t.Run("only under a name pear gives", func(t *testing.T) {
		_, err := open(newTestServer(t), "https://another.example/request", clientID)
		require.ErrorIs(t, err, fosite.ErrInvalidRequestURI)
	})
	t.Run("not at the MCP endpoint", func(t *testing.T) {
		_, err := newTestServer(t).OpenRequest(t.Context(), MCP, url.Values{"request_uri": {"x"}})
		require.ErrorIs(t, err, fosite.ErrInvalidRequest)
	})
}

func TestRedirectURIs(t *testing.T) {
	const documentID = "https://client.example/client-metadata.json"
	host := roundTripper(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		_, err := w.WriteString(`{
			"client_id": "` + documentID + `",
			"redirect_uris": ["https://client.example/callback"],
			"response_types": ["code"],
			"grant_types": ["authorization_code"],
			"scope": "atproto",
			"token_endpoint_auth_method": "none",
			"dpop_bound_access_tokens": true
		}`)
		return w.Result(), err
	})
	o := newTestServer(t, WithOutboundClient(&http.Client{Transport: host}))

	t.Run("a client with a metadata document", func(t *testing.T) {
		got, err := o.RedirectURIs(t.Context(), documentID)
		require.NoError(t, err)
		require.Equal(t, []string{"https://client.example/callback"}, got)
	})

	t.Run("a client registered with pear", func(t *testing.T) {
		w := httptest.NewRecorder()
		o.HandleMCPRegister(w, httptest.NewRequest(http.MethodPost, "/mcp/oauth/register",
			strings.NewReader(`{"redirect_uris": ["https://mcp.example/callback"]}`)))
		require.Equal(t, http.StatusCreated, w.Code, w.Body)
		var registered struct {
			ClientID string `json:"client_id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &registered))

		got, err := o.RedirectURIs(t.Context(), registered.ClientID)
		require.NoError(t, err)
		require.Equal(t, []string{"https://mcp.example/callback"}, got)
	})

	t.Run("an unknown client", func(t *testing.T) {
		_, err := o.RedirectURIs(t.Context(), "unknown-app")
		require.Error(t, err)
	})
}
