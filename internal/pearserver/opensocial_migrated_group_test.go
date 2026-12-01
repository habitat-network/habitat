package pearserver_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	opensocial_api "github.com/habitat-network/habitat/api/opensocial"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/opensocial"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_LegacyWritesOnMigratedGroup checks that the legacy
// community.opensocial mutation endpoints refuse a group the legacy migrator
// has converted to org.atgrp. The migration is additive, so a legacy write
// would change only the legacy records while access to the group's converted
// spaces is decided by the org.atgrp ones.
func TestServer_LegacyWritesOnMigratedGroup(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ctx := t.Context()
	ts := newOpenSocialServer(t, admin)
	orgStr, err := ts.OpenSocialStore.NewOrg(ctx, "acme", admin)
	require.NoError(t, err)
	group := syntax.DID(orgStr)
	require.NoError(t, ts.OpenSocialStore.AssignRoles(
		ctx, group, alice, []string{opensocial.MemberRoleRkey},
	))
	space, err := ts.OpenSocialStore.CreateSpace(
		ctx, group, []string{opensocial.MemberRoleRkey}, "com.example.files", "shared",
		spaces.Policy{Type: spaces.PolicyRelationSpace},
	)
	require.NoError(t, err)
	invite, err := ts.OpenSocialStore.CreateInvite(ctx, group, bob, nil)
	require.NoError(t, err)

	report, err := atgrp.NewLegacyMigrator(ts.DB, ts.SpaceStore, ts.PermStore).Migrate(ctx, group)
	require.NoError(t, err)
	require.Contains(t, report.GroupSpaces, space)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)

	// bob still holds the legacy invite, which the migration also copied to his
	// inbox as an org.atgrp invite.
	bobTS := newOpenSocialServerAs(t, ts, bob, authn.ValidatorMethodServiceAuth)

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		input   any
	}{
		{"ejectMember", ts.Server.EjectMember, opensocial_api.CommunityOpensocialEjectMemberInput{
			Org: group.String(), Member: alice.String(),
		}},
		{"assignRoles", ts.Server.AssignRoles, opensocial_api.CommunityOpensocialAssignRolesInput{
			Org: group.String(), Member: alice.String(),
			Roles: []string{opensocial.MemberRoleRkey, opensocial.AdminRoleRkey},
		}},
		{"putRole", ts.Server.PutRole, opensocial_api.CommunityOpensocialPutRoleInput{
			Org: group.String(), Role: "moderator", Name: "Moderator",
		}},
		{"deleteRole", ts.Server.DeleteRole, opensocial_api.CommunityOpensocialDeleteRoleInput{
			Org: group.String(), Role: "moderator",
		}},
		{
			"updatePermissions", ts.Server.UpdatePermissions,
			opensocial_api.CommunityOpensocialUpdatePermissionsInput{
				Org: group.String(),
				Bindings: []opensocial_api.CommunityOpensocialPermissionsActionBinding{{
					Action: string(opensocial.ActionEject),
					Roles:  []string{opensocial.MemberRoleRkey},
				}},
			},
		},
		{
			"updateSpace", ts.Server.UpdateOpensocialSpace,
			opensocial_api.CommunityOpensocialUpdateSpaceInput{
				Space: space.String(), Roles: []string{opensocial.AdminRoleRkey},
			},
		},
		{"createInvite", ts.Server.CreateInvite, opensocial_api.CommunityOpensocialCreateInviteInput{
			Org: group.String(), Invitee: owner.String(),
		}},
		{"requestJoin", bobTS.Server.RequestJoin, opensocial_api.CommunityOpensocialRequestJoinInput{
			Org: group.String(),
		}},
		{"revokeInvite", ts.Server.RevokeInvite, opensocial_api.CommunityOpensocialRevokeInviteInput{
			Org: group.String(), Id: invite.ID,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacyBefore := legacySnapshot(t, ts, group, space)
			var out atclient.ErrorBody
			code := client.Procedure(tc.handler, tc.input, &out)

			// Nothing legacy-only may change: it would diverge from org.atgrp.
			require.Equal(t, legacyBefore, legacySnapshot(t, ts, group, space),
				"legacy records changed on a migrated group")
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "GroupMigrated", out.Name)
		})
	}

	// alice keeps exactly her migrated access on both sides.
	member, err := groups.IsMember(ctx, group, alice)
	require.NoError(t, err)
	require.True(t, member)
	roles, err := ts.OpenSocialStore.GetUserRoles(ctx, group, alice)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.MemberRoleRkey}, roles)
}

// legacyState is what the legacy endpoints can change for a group: its
// members' roles, its role and permission records, its pending invites and
// the access record of its spaces.
type legacyState struct {
	AliceRoles  []string
	BobRoles    []string
	Roles       []syntax.RecordKey
	Permissions opensocial_api.CommunityOpensocialPermissions
	Invites     []opensocial.Invite
	Access      map[string]any
}

func legacySnapshot(
	t *testing.T,
	ts *pearserver_testutil.TestServer,
	group syntax.DID,
	space habitat_syntax.SpaceURI,
) legacyState {
	t.Helper()
	ctx := t.Context()
	var state legacyState
	var err error
	state.AliceRoles, err = ts.OpenSocialStore.GetUserRoles(ctx, group, alice)
	require.NoError(t, err)
	state.BobRoles, err = ts.OpenSocialStore.GetUserRoles(ctx, group, bob)
	require.NoError(t, err)
	state.Permissions, err = ts.OpenSocialStore.GetPermissions(ctx, group)
	require.NoError(t, err)
	roleCollection := syntax.NSID(opensocial.RoleCollection)
	members := habitat_syntax.ConstructSpaceURI(group, opensocial.MembersSpaceType, "self")
	roles, err := ts.SpaceStore.ListRecords(ctx, members, group, &roleCollection)
	require.NoError(t, err)
	for _, role := range roles {
		state.Roles = append(state.Roles, role.Rkey)
	}
	state.Invites, err = ts.OpenSocialStore.ListPendingInvites(ctx, group)
	require.NoError(t, err)
	access, err := ts.SpaceStore.GetRecord(ctx, space, group, "community.opensocial.access", "self")
	require.NoError(t, err)
	state.Access = access.Value
	return state
}
