package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestGroupSessionDoesNotOfferModerationOrDirectAdmission(t *testing.T) {
	group := syntax.DID("did:plc:group")
	space := habitat_syntax.ConstructSpaceURI(group, "org.atgrp.members", "self")
	admin := groupPermissions(group, []string{"include:org.atgrp.authManageAdmin"})
	result := groupPermissions(group, narrowScopes(group, admin.Scopes()))
	require.True(t, result.AllowsRecord(space, "org.atgrp.membership", scope.ActionUpdate))
	require.True(t, result.AllowsManage(space, scope.ActionUpdate))
	require.False(t, result.AllowsRecord(space, "org.atgrp.membership", scope.ActionCreate))
	require.False(t, result.AllowsRecord(space, "org.atgrp.membership", scope.ActionDelete))
	require.False(t, result.AllowsRecord(space, "com.atproto.label.record", scope.ActionCreate))
	require.False(t, result.Allows(
		scope.RPC{Method: "org.atgrp.mod.querySubjects", Aud: scope.Any}))
}

func TestGroupScopeRejectsOtherResources(t *testing.T) {
	group := syntax.DID("did:plc:group")
	for _, raw := range []string{
		"atproto", "org:*", "repo:com.example.post", "space:*?action=bogus",
	} {
		_, err := parseGroupScope(group, raw)
		require.Error(t, err, raw)
	}
	parsed, err := parseGroupScope(group, RPCPermission(ConfigureMethods...))
	require.NoError(t, err)
	require.NotEmpty(t, parsed)
}
