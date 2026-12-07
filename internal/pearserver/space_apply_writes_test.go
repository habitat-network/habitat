package pearserver_test

import (
	"net/http"
	"net/url"
	"testing"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/stretchr/testify/require"

	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spaces"
)

func TestServer_ApplyWrites(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"apply",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
	client := httpx_testutil.NewTestXRPCClient(t)

	apply := func(writes ...map[string]any) (int, comatproto.SpaceApplyWrites_Output) {
		var out comatproto.SpaceApplyWrites_Output
		code := client.Procedure(ts.Server.ApplyWrites,
			map[string]any{"space": uri.String(), "repo": "did:plc:owner", "writes": writes}, &out)
		return code, out
	}
	write := func(kind, rkey string, value map[string]any) map[string]any {
		w := map[string]any{
			"$type":      "com.atproto.space.applyWrites#" + kind,
			"collection": "network.habitat.note",
		}
		if rkey != "" {
			w["rkey"] = rkey
		}
		if value != nil {
			w["value"] = value
		}
		return w
	}

	t.Run("applies a batch and returns typed results", func(t *testing.T) {
		code, out := apply(
			write("create", "a", map[string]any{"text": "one"}),
			write("create", "b", map[string]any{"text": "two"}),
			write("update", "a", map[string]any{"text": "uno"}),
			write("delete", "b", nil),
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Results, 4)
		first := out.Results[0].SpaceApplyWrites_CreateResult
		require.NotNil(t, first)
		require.Contains(t, first.Uri, "/network.habitat.note/a")
		require.NotNil(t, out.Results[3].SpaceApplyWrites_DeleteResult)

		var got recordwire.SpaceGetRecordOutput
		code = client.Query(ts.Server.GetRecord, url.Values{
			"space": {uri.String()}, "collection": {"network.habitat.note"},
			"rkey": {"a"}, "repo": {"did:plc:owner"},
		}, &got)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, map[string]any{"text": "uno"}, got.Value)
	})

	t.Run("rejects creating an existing record", func(t *testing.T) {
		create := write("create", "dup", map[string]any{"text": "x"})
		code, _ := apply(create)
		require.Equal(t, http.StatusOK, code)
		code, _ = apply(create)
		require.Equal(t, http.StatusConflict, code)
	})

	t.Run("rejects updating a missing record", func(t *testing.T) {
		code, _ := apply(write("update", "missing", map[string]any{"text": "x"}))
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("rejects an unknown write type and a missing rkey", func(t *testing.T) {
		code, _ := apply(
			map[string]any{"$type": "bogus#nope", "collection": "network.habitat.note"},
		)
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = apply(write("delete", "", nil))
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects writing to another repo", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(ts.Server.ApplyWrites,
			comatproto.SpaceApplyWrites_Input{
				Space: uri.String(), Repo: "did:plc:alice",
				Writes: []*comatproto.SpaceApplyWrites_Input_Writes_Elem{},
			}, &out)
		require.Equal(t, http.StatusBadRequest, code)
	})
}
