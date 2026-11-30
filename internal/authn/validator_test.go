package authn_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/oauthserver"
	opensocial_testutil "github.com/habitat-network/habitat/internal/opensocial/testutil"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/utils"
)

func TestValidator(t *testing.T) {
	dir := identity.NewMockDirectory()
	hostKey, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	hostPubKey, err := hostKey.PublicKey()
	require.NoError(t, err)
	dir.Insert(*did.Web("alice").AtprotoKey(hostPubKey.Multibase()).Build())
	db := pear_testutil.NewPearDB(t)

	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })

	sp := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga))
	os := opensocial_testutil.NewTestStore(
		t,
		opensocial_testutil.WithDB(db),
		opensocial_testutil.WithSpaceStore(sp),
	)

	oauth, err := oauthserver.NewOAuthServer(
		encrypt.TestKey,
		&login.Router{},
		nil,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://issuer.com",
		nil,
		os.Store,
		nil,
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	ps := perms.NewStore(db, sp, fga, os)

	_, enforcer, err := policies.NewHosted(
		sp, memberspace.NewStore(db), ps, managedspace.Disabled{},
		atgrp.NewStore(db, sp), "did:web:host.example",
	)
	require.NoError(t, err)
	v := authn.NewValidator(
		oauth,
		nil,
		authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t)),
		ps,
		enforcer,
	)

	t.Run("space credential", func(t *testing.T) {
		key, kid := newBindingKey(t)
		token, err := utils.SpaceCredential(
			hostKey,
			"at:space/did:web:alice/test.space.type/abc",
			utils.WithConfirmationKey(kid),
		)
		require.NoError(t, err)
		t.Run("matching space", func(t *testing.T) {
			w := httptest.NewRecorder()
			r := presentCredential(t, "/", token, key, "did:web:alice")
			cred, ok := v.Request(
				authn.WithMethods(authn.ValidatorMethodSpaceCredential),
				authn.WithSpace(
					"at:space/did:web:alice/test.space.type/abc",
					spacepolicy.ActionRead,
				),
			).Validate(w, r)
			require.True(t, ok)
			require.NotNil(t, cred)
		})
		t.Run("other space", func(t *testing.T) {
			w := httptest.NewRecorder()
			r := presentCredential(t, "/", token, key, "did:web:alice")
			cred, ok := v.Request(
				authn.WithMethods(authn.ValidatorMethodSpaceCredential),
				authn.WithSpace(
					"at:space/did:web:alice/test.space.type/abcd",
					spacepolicy.ActionRead,
				),
			).Validate(w, r)
			require.False(t, ok)
			require.Nil(t, cred)
			require.Equal(t, http.StatusUnauthorized, w.Code)
		})
		t.Run("not supported method", func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/", http.NoBody)
			r.Header.Set("Authorization", "Bearer "+token)
			cred, ok := v.Request(
				authn.WithMethods(authn.ValidatorMethodOAuth),
				authn.WithSpace(
					"at:space/did:web:alice/test.space.type/abcd",
					spacepolicy.ActionRead,
				),
			).Validate(w, r)
			require.False(t, ok)
			require.Nil(t, cred)
			require.Equal(t, http.StatusUnauthorized, w.Code)
		})
	})
}
