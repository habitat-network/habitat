package atgrp

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const joiner = syntax.DID("did:plc:joiner")

func newGroup(t *testing.T, policy JoinPolicy) (*Store, *spaces.Store, syntax.DID) {
	t.Helper()
	p, store, repo := newProvisioner(t)
	group, err := p.CreateGroup(t.Context(), CreateGroupInput{
		Handle:     "gardeners",
		Creator:    creator,
		About:      atgrp_api.About{DisplayName: "Gardeners"},
		JoinPolicy: policy,
	})
	require.NoError(t, err)
	return store, repo, group
}

// putInvite writes an invite into member's inbox as the group, creating the
// inbox if needed, and returns its URI.
func putInvite(
	t *testing.T,
	repo *spaces.Store,
	group, member syntax.DID,
	key syntax.RecordKey,
	expires string,
) string {
	t.Helper()
	inbox := InboxSpace(member)
	if _, err := repo.GetSpacePolicy(t.Context(), inbox); err != nil {
		_, err := repo.CreateSpace(t.Context(), member, InboxSpaceType, "self", spaces.Policy{
			Type: spaces.PolicyMemberSpace, PublicWrite: true,
		})
		require.NoError(t, err)
	}
	record := atgrp_api.Invite{CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if expires != "" {
		record.ExpiresAt = opt.String(expires)
	}
	value, err := spaces.MarshalRecord(record)
	require.NoError(t, err)
	uri, _, err := repo.PutRecord(t.Context(), inbox, group, InviteCollection, key, value)
	require.NoError(t, err)
	return uri.AtSpace().String()
}

// inviteAndJoin has group invite member and member redeem it.
func inviteAndJoin(
	t *testing.T,
	store *Store,
	repo *spaces.Store,
	group, member syntax.DID,
	key syntax.RecordKey,
) {
	t.Helper()
	invite := putInvite(t, repo, group, member, key, "")
	_, err := store.Join(t.Context(), group, member, invite)
	require.NoError(t, err)
}

func TestJoinAdmitsOnInviteWhateverTheJoinPolicy(t *testing.T) {
	for _, policy := range []JoinPolicy{JoinPolicyInvite, JoinPolicyApproval, JoinPolicyOpen} {
		t.Run(string(policy), func(t *testing.T) {
			store, repo, group := newGroup(t, policy)
			ctx := t.Context()

			_, err := store.Join(ctx, group, joiner, "")
			require.ErrorIs(t, err, ErrJoinClosed, "joining needs an invite")

			invite := putInvite(t, repo, group, joiner, "3jzfcijpj2z2a", "")
			ref, err := store.Join(ctx, group, joiner, invite)
			require.NoError(t, err)
			membership, err := store.GetMembership(ctx, group, joiner)
			require.NoError(t, err)
			require.Equal(t, ref, membership.Ref)
			require.Equal(
				t,
				[]string{MemberRole},
				membership.Roles,
				"admitted with the default roles",
			)

			again, err := store.Join(ctx, group, joiner, invite)
			require.NoError(t, err)
			require.Equal(t, ref, again, "joining again returns the existing membership")
		})
	}
}

func TestJoinInviteRules(t *testing.T) {
	store, repo, group := newGroup(t, JoinPolicyInvite)
	ctx := t.Context()

	t.Run("an invite redeems once", func(t *testing.T) {
		invite := putInvite(t, repo, group, joiner, "3jzfcijpj2z2a", "")
		_, err := store.Join(ctx, group, joiner, invite)
		require.NoError(t, err)
		require.NoError(t, store.Leave(ctx, group, joiner))
		_, err = store.Join(ctx, group, joiner, invite)
		require.ErrorIs(t, err, ErrInvalidInvite)
	})

	t.Run("an invite is bound to its recipient and group", func(t *testing.T) {
		other := syntax.DID("did:plc:other")
		invite := putInvite(t, repo, group, other, "3jzfcijpj2z2b", "")
		_, err := store.Join(ctx, group, joiner, invite)
		require.ErrorIs(t, err, ErrInvalidInvite)
		_, err = store.Join(ctx, group, joiner, "garbage")
		require.ErrorIs(t, err, ErrInvalidInvite)
	})

	t.Run("an expired invite does not admit", func(t *testing.T) {
		past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		late := syntax.DID("did:plc:late")
		invite := putInvite(t, repo, group, late, "3jzfcijpj2z2c", past)
		_, err := store.Join(ctx, group, late, invite)
		require.ErrorIs(t, err, ErrInvalidInvite)
	})
}

func TestLeaveRemovesMembershipAndWriters(t *testing.T) {
	store, repo, group := newGroup(t, JoinPolicyInvite)
	ctx := t.Context()
	inviteAndJoin(t, store, repo, group, joiner, "3jzfcijpj2z2a")

	space, err := store.CreateSpace(ctx, group, "com.example.docs", "notes", spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true, Write: true}},
	})
	require.NoError(t, err)
	value, err := spaces.MarshalRecord(map[string]any{"$type": "com.example.note", "text": "hi"})
	require.NoError(t, err)
	_, _, err = repo.PutRecord(ctx, space, joiner, "com.example.note", "a", value)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{joiner}, writerDIDs(t, repo, space, group))

	require.NoError(t, store.Leave(ctx, group, joiner))
	_, err = store.GetMembership(ctx, group, joiner)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	require.Empty(t, writerDIDs(t, repo, space, group),
		"a former member no longer writes to the group's spaces")

	require.NoError(t, store.Leave(ctx, group, joiner), "leaving again is a no-op")
}

func TestLeaveKeepsTheLastAdministrator(t *testing.T) {
	store, _, group := newGroup(t, JoinPolicyInvite)
	require.ErrorIs(t, store.Leave(t.Context(), group, creator), ErrLastAdmin)
	_, err := store.GetMembership(t.Context(), group, creator)
	require.NoError(t, err)
}

// writerDIDs lists the repos of space other than the group's own.
func writerDIDs(
	t *testing.T, repo *spaces.Store, space habitat_syntax.SpaceURI, group syntax.DID,
) []syntax.DID {
	t.Helper()
	repos, err := repo.ListRepos(t.Context(), space)
	require.NoError(t, err)
	var writers []syntax.DID
	for _, r := range repos {
		if r.DID != group {
			writers = append(writers, r.DID)
		}
	}
	return writers
}

func TestJoinRedeemsAnInviteInAnInboxHostedElsewhere(t *testing.T) {
	// A member on another PDS keeps their inbox there: this host holds only
	// the group's repo in it, which the invite was written to.
	store, repo, group := newGroup(t, JoinPolicyInvite)
	ctx := t.Context()
	remote := syntax.DID("did:plc:remotemember")
	inbox := InboxSpace(remote)
	value, err := spaces.MarshalRecord(atgrp_api.Invite{
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	require.NoError(t, err)
	results, err := repo.ApplyWrites(ctx, inbox, group, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: InviteCollection,
		Rkey:       "3jzfcijpj2z2a",
		Value:      value,
	}})
	require.NoError(t, err)
	invite := results[0].URI.AtSpace().String()

	_, err = store.Join(ctx, group, remote, invite)
	require.NoError(t, err)
	_, err = store.GetMembership(ctx, group, remote)
	require.NoError(t, err)

	_, err = repo.GetRecord(ctx, inbox, group, InviteCollection, "3jzfcijpj2z2a")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound, "the invite is consumed")
}
