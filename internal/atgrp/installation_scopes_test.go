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
		{scope: "credential:openai.com?action=manage", refused: true},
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
}
