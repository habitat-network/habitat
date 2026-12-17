package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_ListRepoOps(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore

	// newSpace creates a fresh space within the shared store, so each subtest
	// operates on isolated data while reusing the single TestServer.
	newSpace := func(t *testing.T, name string) habitat_syntax.SpaceURI {
		t.Helper()
		uri, err := store.CreateSpace(
			t.Context(),
			org,
			groupTp,
			habitat_syntax.SpaceKey(name),
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
		return uri
	}

	putRecord := func(t *testing.T, uri habitat_syntax.SpaceURI, coll syntax.NSID, rkey string, rec map[string]any) {
		t.Helper()
		_, _, err := store.PutRecord(
			t.Context(), uri, owner, coll, syntax.RecordKey(rkey),
			spaces_testutil.MustMarshalRecord(t, rec),
		)
		require.NoError(t, err)
	}

	// The proposal: every listRepoOps response carries the member's current
	// commit, and the last page is the one without a cursor.
	t.Run("every page carries the commit and the last has no cursor", func(t *testing.T) {
		uri := newSpace(t, "pages")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"x": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"x": 2})
		putRecord(t, uri, coll, "k3", map[string]any{"x": 3})
		head, _, _, err := store.RepoHead(t.Context(), uri, owner)
		require.NoError(t, err)

		type page struct {
			Ops    []map[string]any `json:"ops"`
			Cursor string           `json:"cursor"`
			Commit *struct {
				Rev string `json:"rev"`
			} `json:"commit"`
		}
		nsid := "com.atproto.space.listRepoOps"
		// Two full pages of two, then a short last page of one.
		var cursor string
		var pages []page
		for {
			params := url.Values{
				"space": {uri.String()}, "repo": {owner.String()}, "limit": {"2"},
			}
			if cursor != "" {
				params.Set("cursor", cursor)
			}
			req := httptest.NewRequest(http.MethodGet,
				"/xrpc/"+nsid+"?"+params.Encode(), http.NoBody)
			res := httpx_testutil.NewTestXRPCClient(t).Do(ts.Handler(spacehandler.ListRepoOps), req)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			var out page
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &out))
			pages = append(pages, out)
			if out.Cursor == "" {
				break
			}
			require.Less(t, len(pages), 5, nsid)
			cursor = out.Cursor
		}
		require.Len(t, pages, 2, nsid)
		require.Len(t, pages[0].Ops, 2, nsid)
		require.Len(t, pages[1].Ops, 1, nsid)
		for i, p := range pages {
			require.NotNil(t, p.Commit, "%s page %d", nsid, i)
			require.Equal(t, head, p.Commit.Rev, "%s page %d", nsid, i)
		}

	})

	t.Run("lists ops in order", func(t *testing.T) {
		uri := newSpace(t, "order")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"x": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"x": 2})

		var output comatproto.ComAtprotoSpaceListRepoOpsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {"did:plc:owner"}}, &output,
		)
		require.Equal(t, http.StatusOK, code)

		require.Len(t, output.Ops, 2)
		require.Equal(t, "k1", output.Ops[0].Rkey)
		require.Equal(t, "k2", output.Ops[1].Rkey)
		require.Equal(t, coll.String(), output.Ops[0].Collection)
		require.NotEmpty(t, output.Ops[0].Rev)
		require.Empty(t, output.Cursor, "a short page is the last")
	})

	// TestServer_ListRepoOps_IncludesCommit verifies that at the head of the
	// oplog the commit is returned, and that it carries the repo's LtHash.
	t.Run("includes the commit at head", func(t *testing.T) {
		uri := newSpace(t, "head-commit")
		putRecord(t, uri, groupTp, "k1", map[string]any{"x": 1})

		var out comatproto.ComAtprotoSpaceListRepoOpsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}}, &out,
		)
		require.Equal(t, http.StatusOK, code)

		require.Len(t, out.Ops, 1)
		require.Equal(t, int64(spacecommit.Version), out.Commit.Ver)
		require.Equal(t, out.Ops[0].Rev, out.Commit.Rev)
		require.Equal(t, owner.String(), out.Commit.Repo)

		_, wantHash, found, err := store.RepoHead(t.Context(), uri, owner)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, wantHash, []byte(out.Commit.Data))
	})

	t.Run("a delete's op has no value", func(t *testing.T) {
		// The lexicon makes value optional: a delete omits it rather than
		// sending null, which clients that validate the response refuse.
		uri := newSpace(t, "delete")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"x": 1})
		require.NoError(t, store.DeleteRecord(t.Context(), uri, owner, coll, "k1"))

		nsid := "com.atproto.space.listRepoOps"
		req := httptest.NewRequest(http.MethodGet, "/xrpc/"+nsid+"?"+url.Values{
			"space": {uri.String()}, "repo": {owner.String()},
		}.Encode(), http.NoBody)
		res := httpx_testutil.NewTestXRPCClient(t).Do(ts.Handler(spacehandler.ListRepoOps), req)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var out struct {
			Ops []map[string]any `json:"ops"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &out))
		require.Len(t, out.Ops, 2, nsid)
		// Neither the delete nor the create it undid carries a value.
		require.NotContains(t, out.Ops[0], "value", nsid)
		require.NotContains(t, out.Ops[1], "value", nsid)
		require.Nil(t, out.Ops[1]["cid"], nsid)

	})

	t.Run("since cursor excludes prior ops", func(t *testing.T) {
		uri := newSpace(t, "since")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"x": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"x": 2})

		client := httpx_testutil.NewTestXRPCClient(t)

		var first comatproto.ComAtprotoSpaceListRepoOpsOutput
		client.Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {"did:plc:owner"}},
			&first,
		)
		require.Len(t, first.Ops, 2)

		var second comatproto.ComAtprotoSpaceListRepoOpsOutput
		client.Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{
				"space": {uri.String()},
				"repo":  {"did:plc:owner"},
				"since": {first.Ops[1].Rev},
			},
			&second,
		)
		require.Len(t, second.Ops, 0)
	})

	t.Run("cursor continues a paginated response", func(t *testing.T) {
		uri := newSpace(t, "cursor")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"x": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"x": 2})

		client := httpx_testutil.NewTestXRPCClient(t)
		query := func(cursor string) comatproto.ComAtprotoSpaceListRepoOpsOutput {
			var out comatproto.ComAtprotoSpaceListRepoOpsOutput
			params := url.Values{"space": {uri.String()}, "repo": {owner.String()}, "limit": {"1"}}
			if cursor != "" {
				params.Set("cursor", cursor)
			}
			require.Equal(
				t,
				http.StatusOK,
				client.Query(ts.Handler(spacehandler.ListRepoOps), params, &out),
			)
			return out
		}

		first := query("")
		require.Len(t, first.Ops, 1)
		require.Equal(t, "k1", first.Ops[0].Rkey)
		second := query(first.Cursor)
		require.Len(t, second.Ops, 1)
		require.Equal(t, "k2", second.Ops[0].Rkey)
		// A full page may still be the last; the next one is empty and ends
		// the listing.
		third := query(second.Cursor)
		require.Empty(t, third.Ops)
		require.Empty(t, third.Cursor)
		require.NotNil(t, third.Commit)
	})

	t.Run("includes record values by default", func(t *testing.T) {
		uri := newSpace(t, "values")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"text": "hello"})

		var output comatproto.ComAtprotoSpaceListRepoOpsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {"did:plc:owner"}}, &output,
		)
		require.Equal(t, http.StatusOK, code)

		require.Len(t, output.Ops, 1)
		val, ok := output.Ops[0].Value.(map[string]any)
		require.True(t, ok)
		require.Equal(t, "hello", val["text"])
	})

	t.Run("excludes values when requested", func(t *testing.T) {
		uri := newSpace(t, "exclude")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"text": "hello"})

		var output comatproto.ComAtprotoSpaceListRepoOpsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{
				"space": {uri.String()}, "repo": {"did:plc:owner"}, "excludeValues": {"true"},
			},
			&output,
		)
		require.Equal(t, http.StatusOK, code)

		require.Len(t, output.Ops, 1)
		require.Equal(t, "k1", output.Ops[0].Rkey)
		require.Nil(t, output.Ops[0].Value)
	})

	// A create has no previous cid, which the lexicon says is null: a client
	// that validates the response (the app's space syncer) rejects "" as an
	// invalid CID.
	t.Run("encodes a missing prev as null", func(t *testing.T) {
		uri := newSpace(t, "null-prev")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"v": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"v": 1})
		putRecord(t, uri, coll, "k2", map[string]any{"v": 2})

		var output struct {
			Ops []map[string]any `json:"ops"`
		}
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}},
			&output,
		)
		require.Equal(t, http.StatusOK, code)

		require.Len(t, output.Ops, 3)
		require.Contains(t, output.Ops[0], "prev")
		require.Nil(t, output.Ops[0]["prev"])
		require.NotEmpty(t, output.Ops[0]["cid"])
		// The create of k2 was replaced since, so it has no value to give.
		require.NotContains(t, output.Ops[1], "value")
		// The update of k2 does carry its prev.
		require.Equal(t, output.Ops[1]["cid"], output.Ops[2]["prev"])
		require.Contains(t, output.Ops[2], "value")
	})

	// TestServer_ListRepoOpsSinceAheadRejects pins that a since beyond the repo
	// head is an error (not an empty page), so an ahead-of-host syncer falls back
	// to a full recovery instead of silently stopping.
	t.Run("rejects a since cursor beyond the head", func(t *testing.T) {
		uri := newSpace(t, "ahead")
		coll := syntax.NSID("network.habitat.note")
		putRecord(t, uri, coll, "k1", map[string]any{"v": 1})

		ahead := syntax.NewTIDFromTime(time.Now().Add(time.Hour), 0).String()
		var body atclient.ErrorBody
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.ListRepoOps),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}, "since": {ahead}},
			&body,
		)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "RevNotFound", body.Name)
	})
}

// TestServer_ListRepoOpsPagesThroughABatch pins the cursor: a batch is one
// rev, so a page that ends inside it must hand out a cursor that resumes at
// the batch's next op, which a rev alone could not say.
func TestServer_ListRepoOpsPagesThroughABatch(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore
	uri, err := store.CreateSpace(t.Context(), org, groupTp, "batch",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
	coll := syntax.NSID("network.habitat.note")
	var writes []spaces.Write
	for _, rkey := range []syntax.RecordKey{"a", "b", "c"} {
		writes = append(writes, spaces.Write{
			Action: spaces.WritePut, Collection: coll, Rkey: rkey,
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"k": rkey.String()}),
		})
	}
	_, err = store.ApplyWrites(t.Context(), uri, owner, writes)
	require.NoError(t, err)

	client := httpx_testutil.NewTestXRPCClient(t)
	var rkeys []string
	params := url.Values{"space": {uri.String()}, "repo": {owner.String()}, "limit": {"2"}}
	for {
		var out comatproto.ComAtprotoSpaceListRepoOpsOutput
		require.Equal(
			t,
			http.StatusOK,
			client.Query(ts.Handler(spacehandler.ListRepoOps), params, &out),
		)
		for _, op := range out.Ops {
			rkeys = append(rkeys, op.Rkey)
		}
		if out.Cursor == "" {
			break
		}
		params.Set("cursor", out.Cursor)
	}
	require.Equal(t, []string{"a", "b", "c"}, rkeys)

	params.Set("cursor", "not-a-cursor")
	var body atclient.ErrorBody
	require.Equal(
		t,
		http.StatusBadRequest,
		client.Query(ts.Handler(spacehandler.ListRepoOps), params, &body),
	)
	require.Equal(t, "InvalidCursor", body.Name)
}
