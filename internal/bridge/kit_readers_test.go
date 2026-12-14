package bridge_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A bridged space whose policy lets anyone read is read by the group's
// members only: its readers, as search indexes them, are the group's member
// role, not the public.
func TestPublicBridgedSpaceIsReadByTheGroupsMembers(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	public := spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}
	space := createSpace(t, k, "pub", public)
	require.False(t, env.CanRead(env.Dee.DID, space), "someone outside the group")
	require.True(t, env.CanRead(env.Ana.DID, space))

	audience, err := env.Enforcer.Readers(t.Context(), space)
	require.NoError(t, err)
	require.False(t, audience.Public, "a bridged space is never searchable by anyone")
	require.Equal(t, []string{atgrp.MemberRole}, audience.Roles)
	require.Equal(t, []syntax.DID{env.Group}, audience.Users)

	// A group policy granting public read is narrowed the same way, beside
	// the roles it grants.
	role, err := k.Roles().Ensure(t.Context(), "team")
	require.NoError(t, err)
	grp := atgrpPolicyFor(role)
	grp.PublicRead = true
	org := createSpace(t, k, "org", grp)
	audience, err = env.Enforcer.Readers(t.Context(), org)
	require.NoError(t, err)
	require.False(t, audience.Public)
	require.ElementsMatch(t, []string{role, atgrp.MemberRole}, audience.Roles)
}

// Kit calls that narrow who may read tell search, once they commit, as the
// host's own changes do.
func TestKitNarrowingTellsSearch(t *testing.T) {
	r := newReadersHarness(t)
	env, ctx := r.env, t.Context()
	k := env.Kit()
	ana, bo := resolve(t, k, env.Ana), resolve(t, k, env.Bo)
	require.NoError(t, k.Members(r.a).Put(ctx, []bridge.Member{ana, bo}))
	role, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	require.NoError(t, k.Roles().Assign(ctx, ana, role))
	r.log.take()

	// Removing a member the connection never granted changes nobody.
	require.NoError(t, k.Members(r.b).Remove(ctx, []bridge.Member{ana}))
	require.Empty(t, r.log.take())
	require.NoError(t, k.Members(r.a).Remove(ctx, []bridge.Member{bo}))
	require.Equal(t, []habitat_syntax.SpaceURI{r.a}, r.log.take())
	require.NoError(t, k.Members(r.a).RemoveDIDs(ctx, []syntax.DID{env.Ana.DID}))
	require.Equal(t, []habitat_syntax.SpaceURI{r.a}, r.log.take())

	// A role may be granted on any space of the connection.
	require.NoError(t, k.Roles().Unassign(ctx, env.Ana.DID, role))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take())
	require.NoError(t, k.Roles().Delete(ctx, role))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take())

	public := spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}
	require.NoError(t, k.Spaces().SetPolicy(ctx, r.b, public))
	require.Equal(t, []habitat_syntax.SpaceURI{r.b}, r.log.take())
	require.NoError(t, k.Spaces().SetPolicy(ctx, r.b, public))
	require.Empty(t, r.log.take(), "the same policy again changes nobody")
	// Create applies the policy of a space that exists, as SetPolicy does.
	_, err = k.Spaces().Create(ctx, bridgetest.ChannelType, "b", memberPolicy(), info("b"))
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{r.b}, r.log.take())
}

func TestKitNarrowingTellsSearchOnlyAfterCommit(t *testing.T) {
	r := newReadersHarness(t)
	env, ctx := r.env, t.Context()
	k := env.Kit()
	require.NoError(t, k.Members(r.a).Put(ctx, []bridge.Member{resolve(t, k, env.Bo)}))
	r.log.take()
	crashing := kitWithMembers(env, func(real bridge.MemberLists) bridge.MemberLists {
		return failingMembers{MemberLists: real, failRemoveAfter: true}
	})
	require.ErrorIs(t,
		crashing.Members(r.a).RemoveDIDs(ctx, []syntax.DID{env.Bo.DID}), errCrash)
	require.Empty(t, r.log.take(), "a rolled-back revocation tells nobody")
	env.CloseFence()
	require.ErrorIs(t, k.Members(r.a).RemoveDIDs(ctx, []syntax.DID{env.Bo.DID}), bridge.ErrFenced)
	require.ErrorIs(t, k.Spaces().SetPolicy(ctx, r.a,
		spaces.Policy{Type: spaces.PolicyPersonalSpace}), bridge.ErrFenced)
	require.Empty(t, r.log.take(), "a fenced write tells nobody")
}
