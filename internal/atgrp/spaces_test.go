package atgrp

import (
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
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

func TestMoveBridgeSpaceToGroupPolicy(t *testing.T) {
	p, store, repo := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	old := spaces.Policy{Type: spaces.PolicyMemberSpace, PublishPolicy: true}
	uri, err := repo.CreateSpace(ctx, group, bridgedType, "room", old)
	require.NoError(t, err)
	modality, err := repo.CreateSpace(ctx, group, docsType, "docs", old)
	require.NoError(t, err)
	stored := func(uri habitat_syntax.SpaceURI) spaces.Policy {
		t.Helper()
		policy, err := repo.GetSpacePolicy(ctx, uri)
		require.NoError(t, err)
		return policy
	}

	var discarded []spaces.Policy
	discard := func(tx *gorm.DB) error {
		// The old kind discards inside the move's transaction, before the
		// new policy replaces it.
		policy, err := repo.WithTx(tx).GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		discarded = append(discarded, policy)
		return nil
	}
	read := spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true}},
	}

	// Refused before anything is discarded.
	tooMany := spaces.Policy{Type: spaces.PolicyAtgrp}
	for i := range 101 {
		tooMany.Grants = append(tooMany.Grants,
			spaces.AtgrpGrant{Role: fmt.Sprintf("role-%d", i), Read: true})
	}
	unknown := spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: "nobody-has", Read: true}},
	}
	writes := spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true, Write: true}},
	}
	for name, policy := range map[string]spaces.Policy{
		"over 100 grants": tooMany, "an unknown role": unknown, "a write grant": writes,
	} {
		require.ErrorIs(t, store.MoveBridgeSpaceToGroupPolicy(ctx, uri, policy, discard),
			spaces.ErrInvalidPolicy, name)
	}
	require.ErrorIs(t, store.MoveBridgeSpaceToGroupPolicy(ctx, uri, old, discard),
		spaces.ErrUnsupportedPolicy, "not a group policy")
	require.ErrorIs(t, store.MoveBridgeSpaceToGroupPolicy(ctx, modality, read, discard),
		spaces.ErrUnsupportedPolicy, "not a bridged space")
	require.Empty(t, discarded)
	require.Equal(t, old, stored(uri))
	require.Equal(t, old, stored(modality))

	// A failing discard rolls the move back.
	boom := errors.New("boom")
	require.ErrorIs(t, store.MoveBridgeSpaceToGroupPolicy(ctx, uri, read,
		func(*gorm.DB) error { return boom }), boom)
	require.Equal(t, old, stored(uri))

	require.NoError(t, store.MoveBridgeSpaceToGroupPolicy(ctx, uri, read, discard))
	require.Equal(t, []spaces.Policy{old}, discarded)
	want := read
	want.Unlisted = true
	require.Equal(t, want, stored(uri))
	require.Empty(t, indexed(t, repo, group), "bridged spaces stay off the index")
	record, err := repo.GetRecord(ctx, uri, group, habitat_syntax.SpacePolicyCollection, "self")
	require.NoError(t, err)
	raw, err := json.Marshal(record.Value["policy"])
	require.NoError(t, err)
	published, err := spaces.ParsePolicy(raw)
	require.NoError(t, err)
	require.Equal(t, want, published)
}
