package relationship_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// allowed asks the server's enforcer whether did may take action on space,
// as the next request would.
func allowed(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	action spacepolicy.Action,
) bool {
	t.Helper()
	decision, err := ts.Enforcer.Authorize(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: did}, Action: action,
	})
	require.NoError(t, err)
	return decision.Allowed
}

// A relation set or deleted through the API decides the very next check: the
// grant rows change in the transaction of the record.
func TestRelationTakesEffectOnNextCheck(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	client := httpx_testutil.NewTestXRPCClient(t)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "next-check")
	require.False(t, allowed(t, ts, space, alice, spacepolicy.ActionRead))

	var set habitat.NetworkHabitatRelationshipSetUserRelationOutput
	require.Equal(t, http.StatusOK, client.Procedure(
		ts.Handler(relationshiphandler.SetUserRelation),
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Subject: alice.String(), Access: roleAccess("writer"), Space: space.String(),
		},
		&set,
	))
	require.True(t, allowed(t, ts, space, alice, spacepolicy.ActionRead))
	require.True(t, allowed(t, ts, space, alice, spacepolicy.ActionWrite))

	var out struct{}
	require.Equal(t, http.StatusOK, client.Procedure(
		ts.Handler(relationshiphandler.DeleteRelation),
		habitat.NetworkHabitatRelationshipDeleteRelationInput(set),
		&out,
	))
	require.False(t, allowed(t, ts, space, alice, spacepolicy.ActionRead), "revoked at once")
	require.False(t, allowed(t, ts, space, alice, spacepolicy.ActionWrite))
}

// A manager holds manage:update, which relationspace now asks for to manage
// the space itself (updateSpace); deleting it stays the owner's.
func TestManagerUpdateSpaceAllowedForManager(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "managed")
	require.False(t, allowed(t, ts, space, alice, spacepolicy.ActionManage))
	makeManager(t, ts, space, alice)
	require.True(t, allowed(t, ts, space, alice, spacepolicy.ActionManage))
	require.False(t, holds(t, ts, space, alice, "owner"))
}

// A spaceRelation naming a group's members space reaches whoever holds a
// role the members space grants read to.
func TestSpaceRelationReachesGroupMembers(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	ctx := t.Context()
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(ctx,
		atgrp.CreateGroupInput{
			Handle:  "editors",
			Creator: org,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Editors"},
		})
	require.NoError(t, err)
	docs, err := ts.SpaceStore.CreateSpace(ctx, org, docsTp, "group-docs",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, err = setSpace(t, ts, docs, "reader", atgrp.MembersSpace(group), "reader")
	require.NoError(t, err)
	require.False(t, allowed(t, ts, docs, alice, spacepolicy.ActionRead))

	require.NoError(t, ts.Services.Groups.Admit(ctx, group, alice))
	require.True(t, allowed(t, ts, docs, alice, spacepolicy.ActionRead), "a member reads")
	require.False(t, allowed(t, ts, docs, alice, spacepolicy.ActionWrite))
	require.NoError(t, ts.Services.Groups.DeleteMembership(ctx, group, alice))
	require.False(t, allowed(t, ts, docs, alice, spacepolicy.ActionRead), "a former member")
}
