package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const installationGroup syntax.DID = "did:plc:group"

func TestCheckInstallationScopes(t *testing.T) {
	const channel = "space:network.habitat.slack.channel"
	for _, tc := range []struct {
		scope string
		// group is empty before the org is chosen.
		noGroup bool
		refused bool
	}{
		{scope: "atproto"},
		{scope: channel + "?action=read"},
		{scope: channel + "?action=read", noGroup: true},
		{scope: channel + "?authority=did:plc:group&action=read"},
		{scope: channel + "?authority=*&action=read", refused: true},
		{scope: channel + "?authority=*&action=read", noGroup: true, refused: true},
		{scope: channel + "?authority=did:plc:other&action=read", refused: true},
		{scope: channel + "?authority=did:plc:other&action=read", noGroup: true},
		{scope: "space:*?action=read"},
		{scope: "space:*?action=create", refused: true},
		{scope: "space:*?collection=network.habitat.note&action=create", refused: true},
		{scope: "space:org.atgrp.members?action=read"},
		{scope: "space:org.atgrp.members?collection=org.atgrp.role&action=update", refused: true},
		{
			scope:   "space:org.atgrp.members?collection=org.atgrp.role&action=update",
			noGroup: true, refused: true,
		},
		{scope: "space:org.atgrp.meta?manage=update", refused: true},
		{scope: channel + "?manage=create"},
		{scope: "rpc:network.habitat.relationship.setUserRelation?aud=*", refused: true},
		{scope: "credential:openai.com?action=proxy"},
		{scope: "credential:openai.com?action=token"},
		{scope: "credential:openai.com?action=manage", refused: true},
		{scope: "credential:*?action=proxy", refused: true},
		{scope: "credential:*?action=token", refused: true},
		// Expands to configuration writes and rpc: scopes.
		{scope: "include:org.atgrp.authManageAdmin", refused: true},
		{scope: "nonsense:x", refused: true},
		{scope: "space:not a scope", refused: true},
	} {
		group := installationGroup
		if tc.noGroup {
			group = ""
		}
		err := CheckInstallationScopes(group, []string{"atproto", tc.scope})
		if !tc.refused {
			require.NoError(t, err, "group %q: %s", group, tc.scope)
			continue
		}
		require.ErrorIs(t, err, ErrInstallationScope, "group %q: %s", group, tc.scope)
		require.ErrorContains(t, err, tc.scope)
	}
}

func TestInstallationPermissionsDropRefusedScopes(t *testing.T) {
	permissions := installationPermissions(installationGroup, []string{
		"space:*?action=create",
		"space:org.atgrp.members?collection=org.atgrp.role&action=update",
		"space:org.atgrp.meta?manage=update",
		"credential:openai.com?action=manage",
		"credential:openai.com?action=proxy",
		"space:network.habitat.slack.channel?authority=did:plc:other&action=read",
		"space:network.habitat.slack.channel?action=read",
	})

	channel := habitat_syntax.ConstructSpaceURI(
		installationGroup, "network.habitat.slack.channel", "general")
	require.True(t, permissions.AllowsRecord(channel, "", scope.ActionRead))

	other := habitat_syntax.ConstructSpaceURI(
		"did:plc:other", "network.habitat.slack.channel", "general")
	require.False(t, permissions.AllowsRecord(other, "", scope.ActionRead))

	for _, action := range []scope.Action{
		scope.ActionRead, scope.ActionCreate, scope.ActionUpdate, scope.ActionDelete,
	} {
		require.False(t, permissions.AllowsRecord(
			MembersSpace(installationGroup), RoleCollection, action), action)
	}

	meta := habitat_syntax.ConstructSpaceURI(
		installationGroup, habitat_syntax.AtgrpMetaSpaceType, "self")
	require.False(t, permissions.AllowsManage(meta, scope.ActionUpdate))
	require.True(t, permissions.AllowsCredential("openai.com", "c1", scope.CredentialProxy))
	require.False(t, permissions.AllowsCredential("openai.com", "c1", scope.CredentialManage))
}

func TestInstallationPermissionsFilterPermissionSets(t *testing.T) {
	permissions := installationPermissions(
		installationGroup, []string{"include:org.atgrp.authManageAdmin"})

	meta := habitat_syntax.ConstructSpaceURI(
		installationGroup, habitat_syntax.AtgrpMetaSpaceType, "self")
	members := MembersSpace(installationGroup)
	require.True(t, permissions.AllowsRecord(meta, "", scope.ActionRead))
	require.True(t, permissions.AllowsRecord(members, "", scope.ActionRead))
	require.False(t, permissions.AllowsRecord(meta, "org.atgrp.about", scope.ActionUpdate))
	require.False(t, permissions.AllowsRecord(members, RoleCollection, scope.ActionCreate))
	require.False(t, permissions.AllowsManage(members, scope.ActionUpdate))
	// What is left is only reads of the group's own spaces.
	for _, s := range permissions.Scopes() {
		space, ok := s.(scope.Space)
		require.True(t, ok, "%v", s)
		require.Equal(t, scope.Selector(installationGroup), space.Authority)
		require.Equal(t, scope.ActionRead, space.Action)
		require.False(t, space.Manage)
	}
}

func TestInstallationPermissionsNeedAGroup(t *testing.T) {
	permissions := installationPermissions("", []string{
		"space:network.habitat.slack.channel?authority=did:plc:other&action=read",
		"credential:openai.com?action=proxy",
	})
	require.Empty(t, permissions.Scopes())
	require.False(t, permissions.IsAll())
}
