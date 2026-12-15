package pearserver_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	clientmetadata_testutil "github.com/habitat-network/habitat/internal/clientmetadata/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// credentialKid returns a fresh P-256 did:key to bind a credential to.
func credentialKid(t *testing.T) string {
	t.Helper()
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	pub, err := key.PublicKey()
	require.NoError(t, err)
	return pub.DIDKey()
}

// delegationToken mints a delegation token for space, acting for user, signed
// by the test server's host key.
func delegationToken(
	t *testing.T,
	ts *pearserver_testutil.TestServer,
	user syntax.DID,
	space habitat_syntax.SpaceURI,
) string {
	t.Helper()
	token, err := utils.DelegationToken(ts.HostKey, user, "#habitat", space)
	require.NoError(t, err)
	return token
}

func TestServer_AuthorizeSpaceSyncCredential(t *testing.T) {
	t.Run("deleted space answers SpaceDeleted", func(t *testing.T) {
		ts := pearserver_testutil.NewTestServer(t)
		uri, err := ts.SpaceStore.CreateSpace(
			t.Context(),
			owner,
			groupTp,
			"deleted",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.SpaceStore.DeleteSpace(t.Context(), uri))

		// With or without a delegation token, before any authorization.
		for _, token := range []string{"", delegationToken(t, ts, owner, uri)} {
			var apiErr atclient.ErrorBody
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:           uri.String(),
					CredentialKey:   credentialKid(t),
					DelegationToken: token,
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "SpaceDeleted", apiErr.Name)
		}
	})

	t.Run("open space", func(t *testing.T) {
		ts := pearserver_testutil.NewTestServer(t)
		// owner is not an opensocial org, so no attestation is required.
		uri, err := ts.SpaceStore.CreateSpace(
			t.Context(),
			owner,
			groupTp,
			"test",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)

		request := func(in comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput, out any) int {
			return httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync, in, out,
			)
		}

		t.Run("credential is bound to credentialKid", func(t *testing.T) {
			kid := credentialKid(t)
			var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   kid,
				DelegationToken: delegationToken(t, ts, owner, uri),
			}, &out)
			require.Equal(t, http.StatusOK, code)
			claims := jwt.MapClaims{}
			_, _, err := jwt.NewParser().ParseUnverified(out.Credential, claims)
			require.NoError(t, err)
			require.Equal(t, map[string]any{"kid": kid}, claims["cnf"])
		})

		t.Run("missing credentialKid is rejected", func(t *testing.T) {
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				DelegationToken: delegationToken(t, ts, owner, uri),
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidRequest", apiErr.Name)
		})

		t.Run("non-P-256 credentialKid is rejected", func(t *testing.T) {
			k256, err := atcrypto.GeneratePrivateKeyK256()
			require.NoError(t, err)
			pub, err := k256.PublicKey()
			require.NoError(t, err)
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   pub.DIDKey(),
				DelegationToken: delegationToken(t, ts, owner, uri),
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidRequest", apiErr.Name)
		})

		t.Run("no delegation token answers SpaceNotFound", func(t *testing.T) {
			// Habitat has no public spaces.
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space: uri.String(), CredentialKey: credentialKid(t),
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "SpaceNotFound", apiErr.Name)
		})

		t.Run("bad delegation token is rejected", func(t *testing.T) {
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   credentialKid(t),
				DelegationToken: "not-a-jwt",
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidDelegationToken", apiErr.Name)
		})

		t.Run("delegation token for another space is rejected", func(t *testing.T) {
			other := habitat_syntax.ConstructSpaceURI(owner, groupTp, "other")
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   credentialKid(t),
				DelegationToken: delegationToken(t, ts, owner, other),
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidDelegationToken", apiErr.Name)
		})

		t.Run("user without access is rejected", func(t *testing.T) {
			var apiErr atclient.ErrorBody
			code := request(comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   credentialKid(t),
				DelegationToken: delegationToken(t, ts, "did:web:stranger.example", uri),
			}, &apiErr)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "AccountNotAuthorized", apiErr.Name)
		})

		t.Run("valid attestation is accepted", func(t *testing.T) {
			clientID, priv := clientmetadata_testutil.AttestationTestClient(t, "key-1")
			attestation := clientmetadata_testutil.SignAttestation(
				t,
				priv,
				"key-1",
				clientID,
				owner,
				nil,
			)

			var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:             uri.String(),
					CredentialKey:     credentialKid(t),
					DelegationToken:   delegationToken(t, ts, owner, uri),
					ClientAttestation: attestation,
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Credential)
		})
	})

	t.Run("org-owned space", func(t *testing.T) {
		ts := pearserver_testutil.NewTestServer(t)
		// AuthorizeSpaceSync verifies the attestation's aud against the space
		// owner DID, which org's CreateSpace call below makes owner==org.
		clientID, priv := clientmetadata_testutil.AttestationTestClient(t, "key-1")
		// A public space that only the listed app may read without being a member.
		uri, err := ts.SpaceStore.CreateSpace(
			t.Context(),
			org,
			groupTp,
			"test",
			spaces.Policy{
				Type: spaces.PolicyMemberSpace, PublicRead: true, AllowedApps: []string{clientID},
			},
		)
		require.NoError(t, err)

		t.Run("no attestation is refused", func(t *testing.T) {
			// A public client can't attest, so it can't be an allowed app.
			var apiErr atclient.ErrorBody
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:         uri.String(),
					CredentialKey: credentialKid(t),
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})

		t.Run("granted client with valid attestation is accepted", func(t *testing.T) {
			attestation := clientmetadata_testutil.SignAttestation(
				t,
				priv,
				"key-1",
				clientID,
				org,
				nil,
			)
			var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:             uri.String(),
					CredentialKey:     credentialKid(t),
					ClientAttestation: attestation,
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Credential)
		})

		t.Run("non-granted client is rejected", func(t *testing.T) {
			otherClientID, otherPriv := clientmetadata_testutil.AttestationTestClient(t, "key-1")
			attestation := clientmetadata_testutil.SignAttestation(
				t,
				otherPriv,
				"key-1",
				otherClientID,
				org,
				nil,
			)
			var apiErr atclient.ErrorBody
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:             uri.String(),
					CredentialKey:     credentialKid(t),
					ClientAttestation: attestation,
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "AppNotAuthorized", apiErr.Name)
		})

		t.Run("invalid attestation is rejected", func(t *testing.T) {
			var apiErr atclient.ErrorBody
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:             uri.String(),
					CredentialKey:     credentialKid(t),
					ClientAttestation: "not-a-jwt",
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidClientAttestation", apiErr.Name)
		})
	})
}

// The identity space is the host's alone: authorizeSpaceSync mints no
// credential for it to anyone, admin or plain member, even while it still
// carries the admin read grant it was first created with.
func TestServer_AuthorizeSpaceSyncIdentitySpace(t *testing.T) {
	g := newGroupWrites(t)
	ctx := t.Context()
	uri, err := g.groups.EnsureIdentitySpace(ctx, g.group)
	require.NoError(t, err)
	refused := func(user syntax.DID) {
		t.Helper()
		var apiErr atclient.ErrorBody
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			g.ts.Server.AuthorizeSpaceSync,
			comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           uri.String(),
				CredentialKey:   credentialKid(t),
				DelegationToken: delegationToken(t, g.ts, user, uri),
			},
			&apiErr,
		)
		require.Equal(t, http.StatusBadRequest, code, user)
		require.Equal(t, "AccountNotAuthorized", apiErr.Name, user)
	}
	refused(owner)
	refused(g.plain)

	require.NoError(t, g.groups.WithGroupTx(ctx, g.group, func(tx *gorm.DB) error {
		return spaces.SetGroupSpacePolicy(ctx, g.ts.SpaceStore.WithTx(tx), uri, spaces.Policy{
			Type: spaces.PolicyAtgrp, Unlisted: true,
			Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true}},
		})
	}))
	refused(owner)
}
