package authn_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/httpsig"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/stretchr/testify/require"
)

func newAuthenticatedRequest(token string) *http.Request {
	r := httptest.NewRequest("GET", "/", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func newRevocations(t *testing.T) *authn.CredentialRevocations {
	t.Helper()
	return authn.NewCredentialRevocations(keyval_testutil.New(t).Namespace("revoked"))
}

// presentCredential builds a request to target presenting token as a space
// credential, signed by key for audience as the spaces proposal requires.
func presentCredential(
	t *testing.T,
	target, token string,
	key atcrypto.PrivateKey,
	audience string,
) *http.Request {
	t.Helper()
	r := httptest.NewRequest("GET", target, http.NoBody)
	r.Header.Set("Authorization", "Atproto-Space-Credential "+token)
	r.Header.Set(httpsig.AudienceHeader, audience)
	require.NoError(t, httpsig.Sign(r, key, "authorization", "atproto-space-audience"))
	return r
}

// newBindingKey returns a P-256 key to bind a credential to, and its did:key.
func newBindingKey(t *testing.T) (atcrypto.PrivateKey, string) {
	t.Helper()
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	pub, err := key.PublicKey()
	require.NoError(t, err)
	return key, pub.DIDKey()
}

func TestSpaceCredentialAuthMethod(t *testing.T) {
	hostKey, _ := atcrypto.GeneratePrivateKeyK256()
	hostPubKey, _ := hostKey.PublicKey()
	dir := identity.NewMockDirectory()
	dir.Insert(
		*did.Web("pear.com").AtprotoKey(hostPubKey.Multibase()).Build(),
	)
	method := authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t))

	t.Run("rejects the legacy #atproto_space kid", func(t *testing.T) {
		dir := identity.NewMockDirectory()
		dir.Insert(*did.Web("pear.com").
			AtprotoKey(hostPubKey.Multibase()).
			VerificationMethod("atproto_space", "Multikey", hostPubKey.Multibase()).
			Build())
		token, err := new(jwt.Token{
			Method: jwt.GetSigningMethod("ES256K"),
			Claims: jwt.MapClaims{
				"iss": "did:web:pear.com",
				"sub": "at:space/did:web:pear.com/com.test.space/abc",
				"iat": jwt.NewNumericDate(time.Now()),
				"exp": jwt.NewNumericDate(time.Now().Add(time.Minute)),
			},
			Header: map[string]any{
				"typ": "atproto-space-credential+jwt", "kid": "#atproto_space", "alg": "ES256K",
			},
		}).SignedString(hostKey)
		require.NoError(t, err)
		caller, err := authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t)).
			Authenticate(newAuthenticatedRequest(token))
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		require.Nil(t, caller)
	})

	t.Run("atproto", func(t *testing.T) {
		key, kid := newBindingKey(t)
		token, err := utils.SpaceCredential(
			hostKey,
			"at:space/did:web:pear.com/com.test.space/abc",
			utils.WithConfirmationKey(kid),
		)
		require.NoError(t, err)
		r := presentCredential(t, "/", token, key, "did:web:pear.com")
		require.True(t, method.CanHandle(r))
		caller, err := method.Authenticate(r)
		require.NoError(t, err)
		credential, ok := caller.(authn.SpaceCredential)
		require.True(t, ok)
		require.Equal(t, "at:space/did:web:pear.com/com.test.space/abc", credential.Space.String())
		_, identified := caller.Subject()
		require.False(t, identified)
	})

	t.Run("no token", func(t *testing.T) {
		_, err := method.Authenticate(httptest.NewRequest("GET", "/", http.NoBody))
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})

	t.Run("invalid signature", func(t *testing.T) {
		otherKey, _ := atcrypto.GeneratePrivateKeyK256()
		token, _ := utils.SpaceCredential(
			otherKey,
			"at:space/did:web:pear.com/com.test.space/abc",
		)
		r := newAuthenticatedRequest(token)
		require.True(t, method.CanHandle(r))
		caller, err := method.Authenticate(r)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		require.Nil(t, caller)
	})

	t.Run("issuer mismatch", func(t *testing.T) {
		token, _ := new(jwt.Token{
			Header: map[string]any{
				"typ": "atproto-space-credential+jwt",
				"alg": "ES256K",
				"kid": "#atproto",
			},
			Claims: jwt.MapClaims{
				"iss": "did:web:pear.com",
				"sub": "at:space/did:web:other.example.com/test.space.type/abc",
				"exp": jwt.NewNumericDate(time.Now().Add(time.Hour)),
			},
			Method: jwt.GetSigningMethod("ES256K"),
		}).SignedString(hostKey)
		r := newAuthenticatedRequest(token)
		require.True(t, method.CanHandle(r))
		caller, err := method.Authenticate(r)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		require.Nil(t, caller)
	})

	const space = "at:space/did:web:pear.com/com.test.space/abc"

	t.Run("expires in 10 minutes with a random jti", func(t *testing.T) {
		claimsOf := func(token string) jwt.MapClaims {
			claims := jwt.MapClaims{}
			_, _, err := jwt.NewParser().ParseUnverified(token, claims)
			require.NoError(t, err)
			return claims
		}
		a, err := utils.SpaceCredential(hostKey, space)
		require.NoError(t, err)
		b, err := utils.SpaceCredential(hostKey, space)
		require.NoError(t, err)
		ca, cb := claimsOf(a), claimsOf(b)
		require.InDelta(t, ca["iat"], ca["exp"].(float64)-600, 0)
		require.NotEmpty(t, ca["jti"])
		require.NotEqual(t, ca["jti"], cb["jti"])
	})

	t.Run("still accepts an older one hour credential", func(t *testing.T) {
		key, kid := newBindingKey(t)
		now := time.Now()
		token, err := new(jwt.Token{
			Method: jwt.GetSigningMethod("ES256K"),
			Claims: jwt.MapClaims{
				"iss": "did:web:pear.com",
				"sub": space,
				"iat": jwt.NewNumericDate(now),
				"exp": jwt.NewNumericDate(now.Add(time.Hour)),
				"jti": "legacy",
				"cnf": map[string]any{"kid": kid},
			},
			Header: map[string]any{
				"typ": "atproto-space-credential+jwt", "kid": "#atproto", "alg": "ES256K",
			},
		}).SignedString(hostKey)
		require.NoError(t, err)
		_, err = method.Authenticate(presentCredential(t, "/", token, key, "did:web:pear.com"))
		require.NoError(t, err)
	})
}

func TestSpaceCredentialAuthMethod_KeyBinding(t *testing.T) {
	hostKey, _ := atcrypto.GeneratePrivateKeyK256()
	hostPubKey, _ := hostKey.PublicKey()
	dir := identity.NewMockDirectory()
	dir.Insert(
		*did.Web("pear.com").AtprotoKey(hostPubKey.Multibase()).Build(),
	)
	method := authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t))
	space := habitat_syntax.SpaceURI("at:space/did:web:pear.com/com.test.space/abc")

	syncerKey, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	syncerPub, err := syncerKey.PublicKey()
	require.NoError(t, err)
	bound, err := utils.SpaceCredential(
		hostKey, space, utils.WithConfirmationKey(syncerPub.DIDKey()),
	)
	require.NoError(t, err)

	signed := func(key atcrypto.PrivateKey, audience string) *http.Request {
		r := httptest.NewRequest("GET", "/", http.NoBody)
		r.Header.Set("Authorization", "atproto-space-credential "+bound)
		r.Header.Set(httpsig.AudienceHeader, audience)
		require.NoError(t, httpsig.Sign(r, key, "authorization", "atproto-space-audience"))
		return r
	}

	t.Run("signed by bound key", func(t *testing.T) {
		r := signed(syncerKey, "did:web:pear.com")
		require.True(t, method.CanHandle(r))
		caller, err := method.Authenticate(r)
		require.NoError(t, err)
		credential, ok := caller.(authn.SpaceCredential)
		require.True(t, ok)
		require.Equal(t, space, credential.Space)
		require.Equal(t, "did:web:pear.com", credential.Audience)
	})

	t.Run("unsigned bound credential rejected", func(t *testing.T) {
		_, err := method.Authenticate(newAuthenticatedRequest(bound))
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})

	t.Run("unbound credential rejected", func(t *testing.T) {
		unbound, err := utils.SpaceCredential(hostKey, space)
		require.NoError(t, err)
		r := presentCredential(t, "/", unbound, syncerKey, "did:web:pear.com")
		_, err = method.Authenticate(r)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})

	t.Run("audience is the repo for repo methods", func(t *testing.T) {
		const target = "/xrpc/com.atproto.space.getRepo?repo=did:plc:alice"
		caller, err := method.Authenticate(
			presentCredential(t, target, bound, syncerKey, "did:plc:alice"),
		)
		require.NoError(t, err)
		require.Equal(t, "did:plc:alice", caller.(authn.SpaceCredential).Audience)
	})

	t.Run("signed for another audience rejected", func(t *testing.T) {
		const target = "/xrpc/com.atproto.space.getRepo?repo=did:plc:alice"
		for _, audience := range []string{"did:web:pear.com", "did:plc:bob"} {
			_, err := method.Authenticate(presentCredential(t, target, bound, syncerKey, audience))
			require.ErrorIs(t, err, authn.ErrInvalidCredential, audience)
			require.NotErrorIs(t, err, authn.ErrMalformedCredential, audience)
		}
		// A host method addresses the space authority.
		_, err := method.Authenticate(presentCredential(
			t, "/xrpc/com.atproto.space.listRepos", bound, syncerKey, "did:plc:alice",
		))
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})

	t.Run("revoked credential rejected", func(t *testing.T) {
		revocations := newRevocations(t)
		method := authn.NewSpaceCredentialAuthMethod(dir, revocations)
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(bound, claims)
		require.NoError(t, err)
		require.NoError(t, revocations.Revoke(t.Context(), space, []string{claims["jti"].(string)}))

		_, err = method.Authenticate(signed(syncerKey, "did:web:pear.com"))
		require.ErrorIs(t, err, authn.ErrCredentialRevoked)

		// Revocation is per space: the same jti elsewhere is unaffected.
		other, err := revocations.IsRevoked(
			t.Context(), "at:space/did:web:pear.com/com.test.space/other", claims["jti"].(string),
		)
		require.NoError(t, err)
		require.False(t, other)
	})

	t.Run("signed by other key rejected", func(t *testing.T) {
		other, err := atcrypto.GeneratePrivateKeyP256()
		require.NoError(t, err)
		_, err = method.Authenticate(signed(other, "did:web:pear.com"))
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})
}

// A credential for a bridge space type may live at most
// utils.BridgeSpaceCredentialTTL, whoever signed it, so one minted by an
// older binary or another host with a longer lifetime is refused on a bridged
// space. Other space types keep the old rule.
func TestVerifyRejectsLongBridgeCredential(t *testing.T) {
	hostKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	hostPubKey, err := hostKey.PublicKey()
	require.NoError(t, err)
	dir := identity.NewMockDirectory()
	dir.Insert(*did.Web("pear.com").AtprotoKey(hostPubKey.Multibase()).Build())
	method := authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t))
	const (
		bridged = "at:space/did:web:pear.com/network.habitat.bridge.fake.room/r"
		docs    = "at:space/did:web:pear.com/network.habitat.docs/d"
	)
	// present hand-signs a credential for space issued at now+issued that
	// lives lifetime, with no iat when lifetime is zero (then it expires in a
	// minute).
	present := func(space string, issued, lifetime time.Duration) error {
		t.Helper()
		key, kid := newBindingKey(t)
		now := time.Now().Add(issued)
		claims := jwt.MapClaims{
			"iss": "did:web:pear.com",
			"sub": space,
			"exp": jwt.NewNumericDate(now.Add(time.Minute)),
			"jti": utils.RandomNonce(16),
			"cnf": map[string]any{"kid": kid},
		}
		if lifetime > 0 {
			claims["iat"] = jwt.NewNumericDate(now)
			claims["exp"] = jwt.NewNumericDate(now.Add(lifetime))
		}
		token, err := new(jwt.Token{
			Method: jwt.GetSigningMethod("ES256K"),
			Claims: claims,
			Header: map[string]any{
				"typ": "atproto-space-credential+jwt", "kid": "#atproto", "alg": "ES256K",
			},
		}).SignedString(hostKey)
		require.NoError(t, err)
		_, err = method.Authenticate(presentCredential(t, "/", token, key, "did:web:pear.com"))
		return err
	}

	for _, tt := range []struct {
		name     string
		space    string
		issued   time.Duration
		lifetime time.Duration
		ok       bool
	}{
		{"bridge ten minutes", bridged, 0, 10 * time.Minute, true},
		{"bridge within leeway", bridged, 0, 10*time.Minute + 4*time.Second, true},
		{"bridge past leeway", bridged, 0, 10*time.Minute + 6*time.Second, false},
		{"bridge thirty minutes", bridged, 0, 30 * time.Minute, false},
		{"bridge without iat", bridged, 0, 0, false},
		// Issued an hour ahead, it would be usable for an hour and ten.
		{"bridge issued in the future", bridged, time.Hour, 10 * time.Minute, false},
		{"docs thirty minutes", docs, 0, 30 * time.Minute, true},
		{"docs without iat", docs, 0, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := present(tt.space, tt.issued, tt.lifetime)
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, authn.ErrMalformedCredential)
		})
	}
}
