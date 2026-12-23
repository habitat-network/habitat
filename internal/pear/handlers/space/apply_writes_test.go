package space_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
)

func TestServer_ApplyWrites(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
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

	apply := func(writes ...any) (int, comatproto.ComAtprotoSpaceApplyWritesOutput) {
		var out comatproto.ComAtprotoSpaceApplyWritesOutput
		code := client.Procedure(ts.Handler(spacehandler.ApplyWrites),
			comatproto.ComAtprotoSpaceApplyWritesInput{
				Space: uri.String(), Repo: "did:plc:owner", Writes: writes,
			}, &out)
		return code, out
	}

	t.Run("applies a batch and returns typed results", func(t *testing.T) {
		code, out := apply(
			comatproto.ComAtprotoSpaceApplyWritesCreate{
				Collection: "network.habitat.note", Rkey: "a",
				Value: map[string]any{"text": "one"},
			},
			comatproto.ComAtprotoSpaceApplyWritesCreate{
				Collection: "network.habitat.note", Rkey: "b",
				Value: map[string]any{"text": "two"},
			},
			comatproto.ComAtprotoSpaceApplyWritesUpdate{
				Collection: "network.habitat.note", Rkey: "a",
				Value: map[string]any{"text": "uno"},
			},
			comatproto.ComAtprotoSpaceApplyWritesDelete{
				Collection: "network.habitat.note", Rkey: "b",
			},
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Results, 4)
		first, ok := out.Results[0].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "com.atproto.space.applyWrites#createResult", first["$type"])
		require.Contains(t, first["uri"], "/network.habitat.note/a")
		last, ok := out.Results[3].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "com.atproto.space.applyWrites#deleteResult", last["$type"])

		var got comatproto.ComAtprotoSpaceGetRecordOutput
		code = client.Query(ts.Handler(spacehandler.GetRecord), url.Values{
			"space": {uri.String()}, "collection": {"network.habitat.note"},
			"rkey": {"a"}, "repo": {"did:plc:owner"},
		}, &got)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, map[string]any{"text": "uno"}, got.Value)
	})

	t.Run("rejects creating an existing record", func(t *testing.T) {
		create := comatproto.ComAtprotoSpaceApplyWritesCreate{
			Collection: "network.habitat.note", Rkey: "dup",
			Value: map[string]any{"text": "x"},
		}
		code, _ := apply(create)
		require.Equal(t, http.StatusOK, code)
		code, _ = apply(create)
		require.Equal(t, http.StatusConflict, code)
	})

	t.Run("rejects updating a missing record", func(t *testing.T) {
		code, _ := apply(comatproto.ComAtprotoSpaceApplyWritesUpdate{
			Collection: "network.habitat.note", Rkey: "missing",
			Value: map[string]any{"text": "x"},
		})
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects an unknown write type and a missing rkey", func(t *testing.T) {
		code, _ := apply(
			map[string]any{"$type": "bogus#nope", "collection": "network.habitat.note"},
		)
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = apply(
			comatproto.ComAtprotoSpaceApplyWritesDelete{Collection: "network.habitat.note"},
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("names the write whose record is invalid", func(t *testing.T) {
		create := func(rkey string, x any) comatproto.ComAtprotoSpaceApplyWritesCreate {
			return comatproto.ComAtprotoSpaceApplyWritesCreate{
				Collection: "network.habitat.note", Rkey: rkey, Value: map[string]any{"x": x},
			}
		}
		var out struct{ Error, Message string }
		code := client.Procedure(ts.Handler(spacehandler.ApplyWrites),
			comatproto.ComAtprotoSpaceApplyWritesInput{
				Space: uri.String(), Repo: "did:plc:owner",
				Writes: []any{create("good", 1), create("bad", 0.15)},
			}, &out)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "InvalidRequest", out.Error)
		// The connectors rely on this wording to leave out that record alone.
		require.Regexp(t, `^writes\[1\]: invalid record: `, out.Message)
	})

	t.Run("rejects writing to another repo", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(ts.Handler(spacehandler.ApplyWrites),
			comatproto.ComAtprotoSpaceApplyWritesInput{
				Space: uri.String(), Repo: "did:plc:alice", Writes: []interface{}{},
			}, &out)
		require.Equal(t, http.StatusBadRequest, code)
	})
}
