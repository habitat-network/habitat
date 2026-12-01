package atgrp

import (
	"fmt"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const docsType = syntax.NSID("community.lexicon.docs")

// indexed returns the spaces the group's members-space index lists.
func indexed(t *testing.T, repo *spaces.Store, group syntax.DID) []string {
	t.Helper()
	collection := habitat_syntax.AtgrpSpaceCollection
	entries, err := repo.ListRecords(t.Context(), MembersSpace(group), group, &collection)
	require.NoError(t, err)
	var out []string
	for _, entry := range entries {
		out = append(out, fmt.Sprint(entry.Value["space"]))
	}
	return out
}

func writers(t *testing.T, repo *spaces.Store, uri habitat_syntax.SpaceURI) []syntax.DID {
	t.Helper()
	repos, err := repo.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	var out []syntax.DID
	for _, r := range repos {
		out = append(out, r.DID)
	}
	return out
}

func TestGroupSpaceLifecycleKeepsIndexAndWriters(t *testing.T) {
	p, store, repo := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	require.Empty(t, indexed(t, repo, group), "configuration spaces are never indexed")

	// A member joins and confirms, so the member role applies to them.
	_, err = store.CreateMembership(ctx, group, member, []string{MemberRole})
	require.NoError(t, err)

	writable := spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true, Write: true}},
	}
	uri, err := store.CreateSpace(ctx, group, docsType, "docs", writable)
	require.NoError(t, err)
	require.Equal(t, []string{uri.AtSpace().String()}, indexed(t, repo, group))
	policy, err := repo.GetSpacePolicy(ctx, uri)
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyAtgrp, policy.Type)

	// The member writes a record, so they join the space's writer set.
	value, err := spaces.MarshalRecord(map[string]any{"$type": "community.lexicon.doc", "n": 1})
	require.NoError(t, err)
	_, _, err = repo.PutRecord(ctx, uri, member, "community.lexicon.doc", "one", value)
	require.NoError(t, err)
	require.Contains(t, writers(t, repo, uri), member)

	t.Run("unlisting removes the index entry and drops writers without write", func(t *testing.T) {
		readOnly := spaces.Policy{
			Type:     spaces.PolicyAtgrp,
			Unlisted: true,
			Grants:   []spaces.AtgrpGrant{{Role: MemberRole, Read: true}},
		}
		require.NoError(t, store.SetSpacePolicy(ctx, uri, readOnly))
		require.Empty(t, indexed(t, repo, group))
		require.NotContains(t, writers(t, repo, uri), member)
	})

	t.Run("listing again restores the entry once", func(t *testing.T) {
		require.NoError(t, store.SetSpacePolicy(ctx, uri, writable))
		require.NoError(t, store.SetSpacePolicy(ctx, uri, writable))
		require.Equal(t, []string{uri.AtSpace().String()}, indexed(t, repo, group))
	})

	t.Run("losing the role removes the member as a writer", func(t *testing.T) {
		_, _, err = repo.PutRecord(ctx, uri, member, "community.lexicon.doc", "two", value)
		require.NoError(t, err)
		require.Contains(t, writers(t, repo, uri), member)
		require.NoError(t, store.DeleteMembership(ctx, group, member))
		require.NoError(t, store.ReconcileMemberWriters(ctx, group, member))
		require.NotContains(t, writers(t, repo, uri), member)
	})

	t.Run("deleting the space removes its entry", func(t *testing.T) {
		require.NoError(t, store.DeleteSpace(ctx, uri))
		require.Empty(t, indexed(t, repo, group))
	})
}

func TestGroupSpacesRefuseReservedAndNonGroupPolicies(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)

	_, err = store.CreateSpace(ctx, group, habitat_syntax.AtgrpMetaSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{}})
	require.ErrorIs(t, err, spaces.ErrReservedSpace)
	_, err = store.CreateSpace(ctx, group, docsType, "docs",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.ErrorIs(t, err, spaces.ErrUnsupportedPolicy)
	require.ErrorIs(t, store.DeleteSpace(ctx, MembersSpace(group)), spaces.ErrReservedSpace)
}

func TestMembersSpacePolicyStaysFixed(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	members := MembersSpace(group)

	for name, policy := range map[string]spaces.Policy{
		"member loses write": {
			Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true}},
		},
		"member grant missing": {
			Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true}},
		},
		"public": {
			Type: spaces.PolicyAtgrp, PublicRead: true,
			Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true, Write: true}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, store.SetSpacePolicy(ctx, members, policy), ErrMembersSpaceFixed)
		})
	}

	require.NoError(t, store.SetSpacePolicy(ctx, members, spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{
			{Role: MemberRole, Read: true, Write: true},
			{Role: AdminRole, Read: true, Write: true},
		},
	}))
}
