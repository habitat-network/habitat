package handlers_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_NotifyCredentialRevoked(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	// The default test server authenticates service auth as did:plc:owner.
	ownedSpace := habitat_syntax.ConstructSpaceURI("did:plc:owner", groupTp, "s1")
	foreignSpace := habitat_syntax.ConstructSpaceURI("did:plc:org", groupTp, "s1")

	revoke := func(space habitat_syntax.SpaceURI, jtis ...string) int {
		var out struct{}
		return httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.NotifyCredentialRevoked),
			comatproto.ComAtprotoSpaceNotifyCredentialsRevokedInput{
				Space: space.String(), Credentials: jtis,
			},
			&out,
		)
	}

	isRevoked := func(space habitat_syntax.SpaceURI, jti string) bool {
		revoked, err := ts.CredentialRevocations.IsRevoked(t.Context(), space, jti)
		require.NoError(t, err)
		return revoked
	}

	t.Run("space authority revokes credentials", func(t *testing.T) {
		require.Equal(t, http.StatusOK, revoke(ownedSpace, "jti-1", "jti-2"))
		// Idempotent, so an authority can retry.
		require.Equal(t, http.StatusOK, revoke(ownedSpace, "jti-1"))
		require.True(t, isRevoked(ownedSpace, "jti-1"))
		require.True(t, isRevoked(ownedSpace, "jti-2"))
		require.False(t, isRevoked(ownedSpace, "jti-other"))
	})

	t.Run("only the space authority can revoke", func(t *testing.T) {
		require.Equal(t, http.StatusUnauthorized, revoke(foreignSpace, "jti-3"))
		require.False(t, isRevoked(foreignSpace, "jti-3"))
	})

	t.Run("only service auth is taken", func(t *testing.T) {
		oauth := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
			authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: owner}},
		))
		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			oauth.Handler(spacehandler.NotifyCredentialRevoked),
			comatproto.ComAtprotoSpaceNotifyCredentialsRevokedInput{
				Space: ownedSpace.String(), Credentials: []string{"jti-4"},
			},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
		revoked, err := oauth.CredentialRevocations.IsRevoked(t.Context(), ownedSpace, "jti-4")
		require.NoError(t, err)
		require.False(t, revoked)
	})

	t.Run("requires at least one jti", func(t *testing.T) {
		require.Equal(t, http.StatusBadRequest, revoke(ownedSpace))
	})
}
