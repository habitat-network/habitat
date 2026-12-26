package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func registerTestClient(t *testing.T, srv *OAuthServer, clientID string, redirectURIs []string) {
	t.Helper()
	uris, err := json.Marshal(redirectURIs)
	require.NoError(t, err)
	grants, err := json.Marshal([]string{"authorization_code", "refresh_token"})
	require.NoError(t, err)
	require.NoError(t, srv.storage.createRegisteredClient(t.Context(), &RegisteredClient{
		ClientID: clientID, RedirectURIs: uris, GrantTypes: grants,
	}))
}

// emptyRegisteredClient is a registered client with nothing to its name.
func emptyRegisteredClient(t *testing.T) *client {
	t.Helper()
	c, err := clientFromRow(&RegisteredClient{
		RedirectURIs: []byte("[]"), GrantTypes: []byte("[]"),
	})
	require.NoError(t, err)
	return c
}

func TestNormalizeLoopbackRedirect(t *testing.T) {
	oauthSrv := newTestServer(t)

	// Mirrors Claude Code's client metadata: portless localhost + 127.0.0.1.
	registerTestClient(
		t,
		oauthSrv,
		"native",
		[]string{"http://localhost/callback", "http://127.0.0.1/callback"},
	)
	registerTestClient(t, oauthSrv, "exact", []string{"http://localhost:3000/cb"})

	form := url.Values{"client_id": {"native"}, "redirect_uri": {"http://localhost:56393/callback"}}
	oauthSrv.normalizeLoopbackRedirect(t.Context(), form)
	require.Equal(t, "http://127.0.0.1:56393/callback", form.Get("redirect_uri"))

	form = url.Values{"client_id": {"exact"}, "redirect_uri": {"http://localhost:3000/cb"}}
	oauthSrv.normalizeLoopbackRedirect(t.Context(), form)
	require.Equal(t, "http://localhost:3000/cb", form.Get("redirect_uri"))
}

// countedFetches counts the requests documents answers.
type countedFetches struct {
	documents documents
	count     int
}

func (c *countedFetches) RoundTrip(req *http.Request) (*http.Response, error) {
	c.count++
	return c.documents.RoundTrip(req)
}

// Only a localhost redirect URI needs a lookup of the client before fosite's
// own.
func TestOtherRedirectURIsNeedNoLookup(t *testing.T) {
	const clientID = "https://client.example/client-metadata.json"
	document := map[string]any{
		"client_id":        clientID,
		"application_type": "native",
		"scope":            "atproto",
		"redirect_uris": []string{
			"http://127.0.0.1/callback",
			"https://client.example/cb",
		},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"dpop_bound_access_tokens":   true,
		"token_endpoint_auth_method": "none",
		// Too large to be cached, so every lookup is a fetch.
		"padding": strings.Repeat("x", 16<<10),
	}
	for redirectURI, extra := range map[string]int{
		"https://client.example/cb":      0,
		"http://127.0.0.1:5173/callback": 0,
		"http://localhost:5173/callback": 1,
	} {
		t.Run(redirectURI, func(t *testing.T) {
			fetches := &countedFetches{documents: documents{clientID: document}}
			o := newTestServer(t, WithOutboundClient(&http.Client{Transport: fetches}))
			params := newRequestForm()
			params.Set("client_id", clientID)
			params.Set("redirect_uri", redirectURI)

			_, err := o.OpenRequest(t.Context(), ATProto, params)
			require.NoError(t, err)
			require.Equal(t, 1+extra, fetches.count)

			// fosite looks the client up once to authenticate it and once to
			// check the request.
			fetches.count = 0
			pushRequest(t, o, params)
			require.Equal(t, 2+extra, fetches.count)
		})
	}
}
