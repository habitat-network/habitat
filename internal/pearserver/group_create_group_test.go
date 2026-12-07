package pearserver_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/opt"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_CreateGroup(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	create := func(ts *pearserver_testutil.TestServer, handle, name string) (
		int, habitat.GroupCreateGroup_Output,
	) {
		var out habitat.GroupCreateGroup_Output
		code := client.Procedure(ts.Server.CreateGroup, habitat.GroupCreateGroup_Input{
			Handle: handle, DisplayName: name, Description: opt.String("a group"),
		}, &out)
		return code, out
	}

	t.Run("creates an org.atgrp group with the caller as admin", func(t *testing.T) {
		ts := newTestServer(t, alice)
		code, out := create(ts, "acme", "Acme")
		require.Equal(t, http.StatusOK, code)

		group := syntax.DID(out.Group)
		groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
		membership, err := groups.GetMembership(t.Context(), group, alice)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{atgrp.AdminRole, atgrp.MemberRole}, membership.Roles)

		meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
		about, err := ts.SpaceStore.GetRecord(
			t.Context(), meta, group, atgrp.AboutCollection, "self",
		)
		require.NoError(t, err)
		require.Equal(t, "Acme", about.Value["displayName"])
	})

	t.Run("rejects a taken handle with a conflict", func(t *testing.T) {
		ts := newTestServer(t, alice)
		code, _ := create(ts, "taken", "One")
		require.Equal(t, http.StatusOK, code)
		code, _ = create(ts, "taken", "Two")
		require.Equal(t, http.StatusConflict, code)
	})

	t.Run("rejects a bad handle or a missing name", func(t *testing.T) {
		ts := newTestServer(t, alice)
		code, _ := create(ts, "sub.acme", "Acme")
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = create(ts, "noname", "")
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("requires auth", func(t *testing.T) {
		ts := pearserver_testutil.NewTestServer(
			t, pearserver_testutil.WithValidator(authntest.NewFailureValidator()),
		)
		code, _ := create(ts, "acme", "Acme")
		require.Equal(t, http.StatusUnauthorized, code)
	})
}
