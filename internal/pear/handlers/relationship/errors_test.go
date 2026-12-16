package relationship_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_RelationshipErrors(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewOAuthServer(t, org)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "relationship-errors")

	t.Run("check space relation rejects an invalid relation", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(relationshiphandler.CheckSpaceRelation),
			url.Values{
				"space": {space.String()}, "subject": {space.String()},
				"subjectRole": {"reader"}, "relation": {"bogus"},
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("resolve spaces rejects an invalid relation", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(relationshiphandler.ResolveSpaces),
			url.Values{"space": {space.String()}, "relation": {"bogus"}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("list related spaces rejects an invalid relation", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(relationshiphandler.ListRelatedSpaces),
			url.Values{"did": {org.String()}, "relation": {"bogus"}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_DeleteRelationSuccess(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewOAuthServer(t, org)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "delete-relation")

	uri, err := ts.PermStore.SetUserRelation(
		t.Context(), alice, space, habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)

	t.Run("deletes an existing relation", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(
			ts.Handler(relationshiphandler.DeleteRelation),
			habitat.NetworkHabitatRelationshipDeleteRelationInput{Uri: uri.String()},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("missing relation is not found", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(
			ts.Handler(relationshiphandler.DeleteRelation),
			habitat.NetworkHabitatRelationshipDeleteRelationInput{Uri: uri.String()},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects a malformed body", func(t *testing.T) {
		req := httptest.NewRequest(
			http.MethodPost,
			"/xrpc/network.habitat.relationship.deleteRelation",
			strings.NewReader("{not json"),
		)
		w := httptest.NewRecorder()
		relationshiphandler.DeleteRelation(ts.Services, w, req)
		require.Equal(t, http.StatusBadRequest, w.Code)
	})
}
