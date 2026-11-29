package authn_test

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/fgastore"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	opensocial_testutil "github.com/habitat-network/habitat/internal/opensocial/testutil"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// newTestPermsStore returns a perms.Store backed by an in-memory fga store,
// along with the spaces.Store backing it, so tests grant/deny space roles
// through the store's own methods rather than writing fga tuples directly.
// SetUserRelation persists a relationship record into the space itself, so
// tests exercising it need the space to actually exist first (see
// newTestSpace).
func newTestPermsStore(t *testing.T) (perms.Store, spaces.Store) {
	t.Helper()
	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })

	db := pear_testutil.NewPearDB(t)
	sp := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga))
	os := opensocial_testutil.NewTestStore(
		t,
		opensocial_testutil.WithDB(db),
		opensocial_testutil.WithSpaceStore(sp),
	)
	return perms.NewStore(db, sp, fga, os), sp
}

// newTestSpace creates the space used throughout this test's subtests,
// owned by space.SpaceOwner(), in sp.
func newTestSpace(t *testing.T, sp spaces.Store, space habitat_syntax.SpaceURI) {
	t.Helper()
	owner := space.SpaceOwner()
	_, err := sp.CreateSpace(
		t.Context(),
		owner,
		space.SpaceType(),
		space.Skey(),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
}

type testDelegatorOptions struct {
	dir     identity.Directory
	srv     authn.SpaceRoleValidator
	hostKey atcrypto.PrivateKey
}

type Option func(*testDelegatorOptions)

func WithDirectory(dir identity.Directory) Option {
	return func(o *testDelegatorOptions) {
		o.dir = dir
	}
}

func WithSpaceRoleValidator(srv authn.SpaceRoleValidator) Option {
	return func(o *testDelegatorOptions) {
		o.srv = srv
	}
}

func WithHostKey(key atcrypto.PrivateKey) Option {
	return func(o *testDelegatorOptions) {
		o.hostKey = key
	}
}

// newTestDelegator builds a DelegationTokenVerifier backed by a fresh
// perms.Store, letting individual tests override the directory, permission
// store, or host key.
func newTestDelegator(t *testing.T, opts ...Option) *authn.DelegationTokenVerifier {
	t.Helper()
	store, _ := newTestPermsStore(t)
	options := &testDelegatorOptions{
		dir: identity.NewMockDirectory(),
		srv: store,
	}
	for _, o := range opts {
		o(options)
	}
	return authn.NewDelegationTokenVerifier(
		options.dir, options.srv, options.hostKey, keyval_testutil.New(t).Namespace("spent"),
	)
}

func TestDelegationTokenVerifier(t *testing.T) {
	userKey, _ := atcrypto.GeneratePrivateKeyK256()
	userPubKey, _ := userKey.PublicKey()
	dir := identity.NewMockDirectory()
	dir.Insert(*did.Web("pear.com").AtprotoKey(userPubKey.Multibase()).Build())
	// Owned by a different DID than the acting user below, so that
	// perms.Store's implicit space-owner grant doesn't mask the
	// "no permission" cases.
	space := habitat_syntax.SpaceURI("at://did:web:space-owner.com/space/com.test.space/abc")
	user := syntax.DID("did:web:pear.com")

	t.Run("has permission", func(t *testing.T) {
		store, sp := newTestPermsStore(t)
		newTestSpace(t, sp, space)
		_, err := store.SetUserRelation(t.Context(), user, space, habitat_syntax.SpaceRoleReader)
		require.NoError(t, err)
		token, err := utils.DelegationToken(userKey, user, "#atproto", space)
		require.NoError(t, err)
		issuer, err := newTestDelegator(t, WithDirectory(dir), WithSpaceRoleValidator(store)).
			Verify(t.Context(), token, space)
		require.NoError(t, err)
		require.Equal(t, user, issuer)
	})

	t.Run("is single-use", func(t *testing.T) {
		store, sp := newTestPermsStore(t)
		newTestSpace(t, sp, space)
		_, err := store.SetUserRelation(t.Context(), user, space, habitat_syntax.SpaceRoleReader)
		require.NoError(t, err)
		token, err := utils.DelegationToken(userKey, user, "#atproto", space)
		require.NoError(t, err)
		v := newTestDelegator(t, WithDirectory(dir), WithSpaceRoleValidator(store))
		_, err = v.Verify(t.Context(), token, space)
		require.NoError(t, err)
		_, err = v.Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	// sign builds a delegation token for space from user, with the given aud
	// and kid, signed by userKey.
	sign := func(t *testing.T, aud, kid string) string {
		t.Helper()
		token, err := new(jwt.Token{
			Method: jwt.GetSigningMethod("ES256K"),
			Claims: jwt.MapClaims{
				"iss": user.String(),
				"sub": space.String(),
				"aud": aud,
				"iat": time.Now().Unix(),
				"exp": time.Now().Add(time.Minute).Unix(),
				"jti": utils.RandomNonce(16),
			},
			Header: map[string]any{
				"typ": "atproto-space-delegation+jwt", "kid": kid, "alg": "ES256K",
			},
		}).SignedString(userKey)
		require.NoError(t, err)
		return token
	}

	t.Run("addressed to another space host", func(t *testing.T) {
		token := sign(t, "did:web:elsewhere.com#atproto_pds", "#atproto")
		_, err := newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	t.Run("signed with a key other than #atproto", func(t *testing.T) {
		dir := identity.NewMockDirectory()
		dir.Insert(*did.Web("pear.com").
			AtprotoKey(userPubKey.Multibase()).
			VerificationMethod("atproto_other", "Multikey", userPubKey.Multibase()).
			Build())
		token := sign(t, space.SpaceOwner().String()+"#atproto_pds", "#atproto_other")
		_, err := newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	t.Run("no permission", func(t *testing.T) {
		token, err := utils.DelegationToken(userKey, user, "#atproto", space)
		require.NoError(t, err)
		_, err = newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrUserNotAuthorized)
	})

	t.Run("host key has permission", func(t *testing.T) {
		hostKey, _ := atcrypto.GeneratePrivateKeyK256()
		store, sp := newTestPermsStore(t)
		newTestSpace(t, sp, space)
		_, err := store.SetUserRelation(t.Context(), user, space, habitat_syntax.SpaceRoleReader)
		require.NoError(t, err)
		token, err := utils.DelegationToken(hostKey, user, "#habitat", space)
		require.NoError(t, err)
		issuer, err := newTestDelegator(
			t,
			WithDirectory(dir),
			WithSpaceRoleValidator(store),
			WithHostKey(hostKey),
		).Verify(t.Context(), token, space)
		require.NoError(t, err)
		require.Equal(t, user, issuer)
	})

	t.Run("host key no permission", func(t *testing.T) {
		hostKey, _ := atcrypto.GeneratePrivateKeyK256()
		token, err := utils.DelegationToken(hostKey, user, "#habitat", space)
		require.NoError(t, err)
		_, err = newTestDelegator(t, WithDirectory(dir), WithHostKey(hostKey)).
			Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrUserNotAuthorized)
	})

	t.Run("malformed token", func(t *testing.T) {
		_, err := newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), "not-a-jwt", space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	t.Run("invalid signature", func(t *testing.T) {
		otherKey, _ := atcrypto.GeneratePrivateKeyK256()
		token, err := utils.DelegationToken(otherKey, user, "#atproto", space)
		require.NoError(t, err)
		_, err = newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	t.Run("other space", func(t *testing.T) {
		token, err := utils.DelegationToken(userKey, user, "#atproto", space)
		require.NoError(t, err)
		_, err = newTestDelegator(t, WithDirectory(dir)).Verify(
			t.Context(), token,
			habitat_syntax.SpaceURI("at://did:web:space-owner.com/space/com.test.space/other"),
		)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})

	t.Run("space credential is not a delegation token", func(t *testing.T) {
		token, err := utils.SpaceCredential(userKey, space)
		require.NoError(t, err)
		_, err = newTestDelegator(t, WithDirectory(dir)).Verify(t.Context(), token, space)
		require.ErrorIs(t, err, authn.ErrInvalidDelegationToken)
	})
}
