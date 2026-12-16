package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	llmhandler "github.com/habitat-network/habitat/internal/pear/handlers/llm"
	mcphandler "github.com/habitat-network/habitat/internal/pear/handlers/mcp"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_GetDelegationToken(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newRelationshipServer(t, owner)
	space := newSpace(t, ts, docsTp, "delegation")

	var out comatproto.ComAtprotoSpaceGetDelegationTokenOutput
	code := client.Query(
		ts.Handler(spacehandler.GetDelegationToken),
		url.Values{"space": {space.String()}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.NotEmpty(t, out.Token)

	code = client.Query(
		ts.Handler(spacehandler.GetDelegationToken),
		url.Values{"space": {"not-a-space"}},
		&struct{}{},
	)
	require.Equal(t, http.StatusBadRequest, code)
}

// Connecting and disconnecting servers is covered in mcp_test.go.
func TestServer_McpDisconnectServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)

	t.Run("requires an id", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.DisconnectServer),
			habitat.NetworkHabitatMcpDisconnectServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_GetBlobErrors(t *testing.T) {
	ts := newRelationshipServer(t, owner)
	space := newSpace(t, ts, docsTp, "blob-errors")
	otherSpace := newSpace(t, ts, docsTp, "blob-errors-other")
	client := httpx_testutil.NewTestXRPCClient(t)

	upReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("blob"))
	upW := httptest.NewRecorder()
	spacehandler.UploadBlob(ts.Services, upW, upReq)
	require.Equal(t, http.StatusOK, upW.Code)
	var uploaded habitat.NetworkHabitatRepoUploadBlobOutput
	require.NoError(t, json.NewDecoder(upW.Body).Decode(&uploaded))

	t.Run("rejects a malformed cid", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetBlob),
			url.Values{"space": {space.String()}, "cid": {"not-a-cid"}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects a blob the space does not reference", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetBlob),
			url.Values{"space": {otherSpace.String()}, "cid": {uploaded.Cid}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_GetRecordErrors(t *testing.T) {
	ts := newRelationshipServer(t, owner)
	space := newSpace(t, ts, docsTp, "record-errors")
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("rejects a malformed rkey", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetRecord),
			url.Values{
				"space":      {space.String()},
				"repo":       {org.String()},
				"collection": {docsTp.String()},
				"rkey":       {"not a rkey!"},
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("missing record is not found", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetRecord),
			url.Values{
				"space":      {space.String()},
				"repo":       {org.String()},
				"collection": {docsTp.String()},
				"rkey":       {"missing"},
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_RelationshipErrors(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newRelationshipServer(t, org)
	space := newSpace(t, ts, docsTp, "relationship-errors")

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
	ts := newRelationshipServer(t, org)
	space := newSpace(t, ts, docsTp, "delete-relation")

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

func TestServer_HandlerValidationErrors(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("mcp update requires an id", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.UpdateServer),
			habitat.NetworkHabitatMcpUpdateServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("mcp remove requires an id", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.RemoveServer),
			habitat.NetworkHabitatMcpRemoveServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("llm update requires an id", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(llmhandler.UpdateConnection),
			habitat.NetworkHabitatLlmUpdateConnectionInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_LlmAuthenticationErrors(t *testing.T) {
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)

	do := func(server *handlers_testutil.TestServer, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		server.Server.ServeHTTP(w, req)
		return w.Code
	}

	t.Run("rejects an invalid org in the path", func(t *testing.T) {
		code := do(ts, http.MethodGet, "/llm/not-a-did/v1/models", "")
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects a non-member", func(t *testing.T) {
		aliceTS := newTestServerAs(t, ts, alice, authn.ValidatorMethodServiceAuth)
		code := do(aliceTS, http.MethodGet, "/llm/"+orgDID+"/v1/models", "")
		require.Equal(t, http.StatusForbidden, code)
	})

	t.Run("rejects a malformed completion body", func(t *testing.T) {
		code := do(
			ts, http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions", "{not json",
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_LlmUpdateConnectionNotFound(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)

	var out struct{}
	code := client.Procedure(
		ts.Handler(llmhandler.UpdateConnection),
		habitat.NetworkHabitatLlmUpdateConnectionInput{Org: orgDID, Id: "missing"},
		&out,
	)
	require.Equal(t, http.StatusBadRequest, code)
}
