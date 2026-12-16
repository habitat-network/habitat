package search_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	searchhandler "github.com/habitat-network/habitat/internal/pear/handlers/search"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/searchconfig"
)

func TestServer_SearchCollections(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	// The add and remove endpoints return no body.
	var none struct{}

	t.Run("requires community.configure", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

		var out habitat.NetworkHabitatSearchListCollectionsOutput
		require.Equal(t, http.StatusUnauthorized, client.Query(
			ts.Handler(searchhandler.ListCollections), url.Values{"org": {orgDID}}, &out,
		))
		require.Equal(t, http.StatusUnauthorized, client.Procedure(
			ts.Handler(searchhandler.AddCollection),
			habitat.NetworkHabitatSearchAddCollectionInput{
				Org: orgDID, Collection: "com.example.post",
			},
			&none,
		))
		require.Equal(t, http.StatusUnauthorized, client.Procedure(
			ts.Handler(searchhandler.RemoveCollection),
			habitat.NetworkHabitatSearchRemoveCollectionInput{
				Org: orgDID, Collection: "com.example.post",
			},
			&none,
		))
	})

	t.Run("rejects an invalid collection", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

		require.Equal(t, http.StatusBadRequest, client.Procedure(
			ts.Handler(searchhandler.AddCollection),
			habitat.NetworkHabitatSearchAddCollectionInput{Org: orgDID, Collection: "nope"},
			&none,
		))
	})

	t.Run("admin adds, lists and removes collections", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

		list := func() habitat.NetworkHabitatSearchListCollectionsOutput {
			var out habitat.NetworkHabitatSearchListCollectionsOutput
			require.Equal(t, http.StatusOK, client.Query(
				ts.Handler(searchhandler.ListCollections), url.Values{"org": {orgDID}}, &out,
			))
			return out
		}
		add := func(collection string) {
			require.Equal(t, http.StatusOK, client.Procedure(
				ts.Handler(searchhandler.AddCollection),
				habitat.NetworkHabitatSearchAddCollectionInput{
					Org: orgDID, Collection: collection,
				},
				&none,
			))
		}

		out := list()
		require.Empty(t, out.Collections)
		// Defaults are always reported.
		require.Len(t, out.Defaults, len(searchconfig.DefaultCollections))

		add("com.example.post")
		add("com.example.post")
		add("com.example.note")
		require.Equal(t, []string{"com.example.note", "com.example.post"}, list().Collections)

		require.Equal(t, http.StatusOK, client.Procedure(
			ts.Handler(searchhandler.RemoveCollection),
			habitat.NetworkHabitatSearchRemoveCollectionInput{
				Org: orgDID, Collection: "com.example.post",
			},
			&none,
		))
		require.Equal(t, []string{"com.example.note"}, list().Collections)
	})
}

// TestServer_SearchCollections_AtgrpGroup checks an org.atgrp group's
// configuration against the caller's rpc: permissions: the admin role grants
// it, and someone else is refused.
func TestServer_SearchCollections_AtgrpGroup(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	creator := handlers_testutil.NewServiceAuthServer(t, admin)
	group, err := atgrp.NewProvisioner(creator.DB, creator.SpaceStore, creator.Hive).
		CreateGroup(t.Context(), atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: admin,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		})
	require.NoError(t, err)
	query := url.Values{"org": {group.String()}}

	var out habitat.NetworkHabitatSearchListCollectionsOutput
	require.Equal(
		t,
		http.StatusOK,
		client.Query(creator.Handler(searchhandler.ListCollections), query, &out),
	)

	outsider := handlers_testutil.NewTestServerAs(
		t,
		creator,
		alice,
		authn.ValidatorMethodServiceAuth,
	)
	require.Equal(t, http.StatusUnauthorized,
		client.Query(outsider.Handler(searchhandler.ListCollections), query, &out))
}
