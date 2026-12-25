package oauthserver

import (
	"encoding/json"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"
)

// TestOAuthServerRemembersLogin signs in once with a handle, then checks a
// second authorize request with no handle goes straight to the user's login
// instead of the handle prompt, unless the client asks for the prompt.
func TestOAuthServerRemembersLogin(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secretStr, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(secretStr)
	require.NoError(t, err)

	pds := login_testutil.NewPassthroughProvider(t)
	oauthServer, err := NewOAuthServer(
		secret,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		db,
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

	server := newOAuthTestServer(t, oauthServer, nil)
	pds.RedirectURI = server.URL + "/oauth-callback"

	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/client-metadata.json" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
			ClientID:                "http://" + r.Host + "/client-metadata.json",
			RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
			ResponseTypes:           []string{"code"},
			GrantTypes:              []string{"authorization_code", "refresh_token"},
			Scope:                   "atproto",
			TokenEndpointAuthMethod: "none",
			DPoPBoundAccessTokens:   true,
		}))
	}))
	defer clientApp.Close()
	config := &oauth2.Config{
		ClientID:    clientApp.URL + "/client-metadata.json",
		RedirectURL: clientApp.URL + "/oauth-callback",
		Endpoint:    oauth2.Endpoint{AuthURL: server.URL + "/oauth/authorize"},
	}
	authorizeURL := func(extra string) string {
		return config.AuthCodeURL(
			"test-state",
			oauth2.S256ChallengeOption(oauth2.GenerateVerifier()),
		) + extra
	}

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := server.Client()
	client.Jar = jar

	// First sign-in names the user, and follows redirects through the dummy
	// PDS back to the client app.
	resp, err := client.Get(authorizeURL("&handle=did:web:example.did.com"))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	var remembered *http.Cookie
	for _, c := range jar.Cookies(serverURL) {
		if c.Name == signin.LoginHintCookieName {
			remembered = c
		}
	}
	require.NotNil(t, remembered, "callback should remember the signed-in user")

	// From here on, stop at the authorize response to see where it sends us.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	firstHop := func(extra string) string {
		t.Helper()
		resp, err := client.Get(authorizeURL(extra))
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		loc, err := resp.Location()
		require.NoError(t, err)
		return loc.Path
	}

	require.NotEqual(
		t,
		disambiguationPath,
		firstHop(""),
		"remembered login should skip the handle prompt",
	)
	require.Equal(t, disambiguationPath, firstHop("&prompt=select_account"))

	resp, err = client.Post(server.URL+"/oauth/forget-login", "", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, disambiguationPath, firstHop(""), "forgotten login should prompt again")
}
