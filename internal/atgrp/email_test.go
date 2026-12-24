package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spaces"
)

func TestStoreAdmitWithEmailRecordsTheVerifiedEmail(t *testing.T) {
	store, repo, group := newGroup(t)
	ctx := t.Context()
	member := syntax.DID("did:plc:emailmember")

	require.NoError(t, store.AdmitWithEmail(ctx, group, member, "Ada@Acme.com"))
	membership, err := store.GetMembership(ctx, group, member)
	require.NoError(t, err)
	require.NotEmpty(t, membership.Roles)

	// The group's repo in its metadata space holds it, keyed by the member,
	// and every member may read that space.
	policy, err := repo.GetSpacePolicy(ctx, MetadataSpace(group))
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyAtgrp, policy.Type)
	require.Contains(t, policy.Grants, spaces.AtgrpGrant{Role: MemberRole, Read: true})
	rec, err := repo.GetRecord(
		ctx,
		MetadataSpace(group),
		group,
		EmailCollection,
		syntax.RecordKey(member),
	)
	require.NoError(t, err)
	var email habitat.NetworkHabitatMemberEmail
	require.NoError(t, decodeRecord(rec.Value, EmailCollection, &email))
	require.Equal(t, "ada@acme.com", email.Email)

	// Admitting again is a no-op that keeps it.
	require.NoError(t, store.AdmitWithEmail(ctx, group, member, "ada@acme.com"))

	// A second member's email goes in the same space.
	require.NoError(t, store.AdmitWithEmail(ctx, group, "did:plc:second", "bo@acme.com"))

	// Leaving removes it with the membership.
	require.NoError(t, store.DeleteMembership(ctx, group, member))
	_, err = repo.GetRecord(
		ctx,
		MetadataSpace(group),
		group,
		EmailCollection,
		syntax.RecordKey(member),
	)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}
