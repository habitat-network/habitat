package identity_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256K signing method

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
)

func newServiceAuthServer(
	t *testing.T, h hive.Hive, authenticator *authn.Authenticator,
) *habitat_identity.Server {
	t.Helper()
	hostKey, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	s, err := habitat_identity.NewServer(
		h, authenticator, nil, "pear.example.com", hostKey, identity.NewMockDirectory(),
	)
	require.NoError(t, err)
	return s
}

func getServiceAuth(s *habitat_identity.Server) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(
		http.MethodGet,
		"/xrpc/com.atproto.server.getServiceAuth?aud=did:web:labeler.example.com"+
			"&lxm=app.bsky.feed.getTimeline",
		http.NoBody,
	)
	s.GetServiceAuth(w, r)
	return w
}

// Pear signs service auth as the account the request authenticated as, with
// the key it holds for that account.
func TestGetServiceAuthSignsAsTheCaller(t *testing.T) {
	h, err := hive.NewHive("example.com", "pear.example.com", pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	caller, err := h.MintIdentity(t.Context(), "alice", "org")
	require.NoError(t, err)
	s := newServiceAuthServer(t, h, authntest.AuthenticatesAs(authn.Account{DID: caller.DID}))

	w := getServiceAuth(s)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	key, err := caller.PublicKey()
	require.NoError(t, err)
	var claims jwt.MapClaims
	_, err = jwt.ParseWithClaims(out.Token, &claims, func(*jwt.Token) (any, error) {
		return key, nil
	})
	require.NoError(t, err)
	require.Equal(t, caller.DID.String(), claims["iss"])
	require.Equal(t, "did:web:labeler.example.com", claims["aud"])
	require.Equal(t, "app.bsky.feed.getTimeline", claims["lxm"])
}

// A request pear cannot authenticate gets no token, and the challenge that
// makes an OAuth client refresh its own.
func TestGetServiceAuthRefusesInvalidToken(t *testing.T) {
	h, err := hive.NewHive("example.com", "pear.example.com", pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	s := newServiceAuthServer(t, h, authntest.Refuses())

	w := getServiceAuth(s)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, `Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
	require.NotContains(t, w.Body.String(), "token\":")
}
