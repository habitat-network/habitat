package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// An app's metadata document has to name the URL it is published at: one that
// names another client_id gets neither a pushed request nor a consent page.
func TestClientMetadataNamingAnotherClientID(t *testing.T) {
	f := newBrowserFixture(t)

	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
			ClientID:      f.app.clientID(),
			RedirectURIs:  []string{"http://" + r.Host + "/oauth-callback"},
			ResponseTypes: []string{"code"},
			GrantTypes:    []string{"authorization_code", "refresh_token"},
			Scope:         "atproto",
		}))
	}))
	t.Cleanup(app.Close)

	form := url.Values{
		"client_id":             {app.URL + "/client-metadata.json"},
		"redirect_uri":          {app.URL + "/oauth-callback"},
		"response_type":         {"code"},
		"scope":                 {"atproto"},
		"state":                 {"state-aaaa"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(oauth2.GenerateVerifier())},
		"code_challenge_method": {"S256"},
		"login_hint":            {testPerson},
	}

	t.Run("pushed request", func(t *testing.T) {
		res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", form)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		var out struct {
			Error      string `json:"error"`
			RequestURI string `json:"request_uri"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
		require.Equal(t, "invalid_client", out.Error)
		require.Empty(t, out.RequestURI)
	})

	t.Run("authorization request", func(t *testing.T) {
		page := newTestBrowser(t, f.srv).get("/oauth/authorize?" + form.Encode())
		require.GreaterOrEqual(t, page.status, http.StatusBadRequest, page.body)
		require.Contains(t, page.body, "invalid_client")
		require.Equal(t, "/oauth/authorize", page.url.Path)
		require.Empty(t, page.url.Query().Get("request"))
	})
}
