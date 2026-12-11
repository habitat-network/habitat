package identity_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256K signing method

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/scope"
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

// Pear signs as a group for a session one of its current members authorized,
// for a method the session holds, and for no other caller acting as the group.
func TestGetServiceAuthSignsAsAGroupOnlyForAMembersSession(t *testing.T) {
	h, err := hive.NewHive("example.com", "pear.example.com", pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	group, err := h.MintIdentity(t.Context(), "acme", "org")
	require.NoError(t, err)
	const alice, former = syntax.DID("did:plc:alice"), syntax.DID("did:plc:former")
	acme := authntest.Group{DID: group.DID, Members: []syntax.DID{alice}}
	as := func(caller authn.Caller) *httptest.ResponseRecorder {
		return getServiceAuth(newServiceAuthServer(t, h, authntest.AuthenticatesAs(caller, acme)))
	}

	holds := scope.Granted([]string{"rpc:app.bsky.feed.getTimeline?aud=*"}, group.DID)
	w := as(authn.GroupSession{Group: group.DID, Authorizer: alice, Scopes: holds})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	for name, caller := range map[string]authn.Caller{
		"the group's own account": authn.Account{DID: group.DID, Scopes: holds},
		"a former member's session": authn.GroupSession{
			Group: group.DID, Authorizer: former, Scopes: holds,
		},
		"a member's session without the method": authn.GroupSession{
			Group: group.DID, Authorizer: alice,
		},
	} {
		w := as(caller)
		require.Equal(t, http.StatusForbidden, w.Code, name)
		require.NotContains(t, w.Body.String(), "token\":", name)
	}
}

// A token that would already have expired is not signed.
func TestGetServiceAuthRefusesAPastExpiration(t *testing.T) {
	h, err := hive.NewHive("example.com", "pear.example.com", pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	caller, err := h.MintIdentity(t.Context(), "alice", "org")
	require.NoError(t, err)
	s := newServiceAuthServer(t, h, authntest.AuthenticatesAs(authn.Account{DID: caller.DID}))

	w := httptest.NewRecorder()
	r := httptest.NewRequest(
		http.MethodGet,
		"/xrpc/com.atproto.server.getServiceAuth?aud=did:web:labeler.example.com&exp=1",
		http.NoBody,
	)
	s.GetServiceAuth(w, r)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "BadExpiration")
}
