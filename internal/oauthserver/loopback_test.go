package oauthserver

import (
	"encoding/json"
	"net/url"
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
