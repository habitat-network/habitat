package pearserver_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// No caller reads the group's identity space through getRecord or
// listRecords: not the admin's own account, not the admin's group session,
// not a plain member, even while the space still carries the admin read
// grant it was first created with.
func TestServer_IdentitySpaceIsNotReadable(t *testing.T) {
	g := newGroupWrites(t)
	ctx := t.Context()
	uri, err := g.groups.EnsureIdentitySpace(ctx, g.group)
	require.NoError(t, err)
	_, _, err = g.ts.SpaceStore.PutRecord(ctx, uri, g.group,
		habitat_syntax.IdentityLinkCollection, "abc",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
	require.NoError(t, err)
	query := url.Values{
		"space": {uri.String()}, "repo": {g.group.String()},
		"collection": {habitat_syntax.IdentityLinkCollection.String()}, "rkey": {"abc"},
	}
	refused := func(name string) {
		t.Helper()
		var list comatproto.ComAtprotoSpaceListRecordsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(g.ts.Server.ListRecords, query, &list)
		require.NotEqual(t, http.StatusOK, code, "%s listRecords", name)
		require.Empty(t, list.Records, name)
		var got map[string]any
		code = httpx_testutil.NewTestXRPCClient(t).Query(g.ts.Server.GetRecord, query, &got)
		require.NotEqual(t, http.StatusOK, code, "%s getRecord", name)
	}
	callers := func() {
		t.Helper()
		g.asAccount(owner)
		refused("admin account")
		g.asAccount(g.plain)
		refused("plain member")
		g.caller.Caller = authn.GroupSession{
			Group: g.group, Authorizer: owner,
			Scopes: scope.Granted([]string{"space:*?authority=*&action=read"}, g.group),
		}
		refused("admin's group session")
	}
	callers()

	// A space stored before the grant was dropped.
	require.NoError(t, g.groups.WithGroupTx(ctx, g.group, func(tx *gorm.DB) error {
		return spaces.SetGroupSpacePolicy(ctx, g.ts.SpaceStore.WithTx(tx), uri, spaces.Policy{
			Type: spaces.PolicyAtgrp, Unlisted: true,
			Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true}},
		})
	}))
	callers()
}
