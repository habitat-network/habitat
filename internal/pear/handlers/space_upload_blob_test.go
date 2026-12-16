package handlers_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func TestServer_UploadBlob(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore
	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"blobs",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))

	// TestServer_UploadAndGetBlob exercises the raw-body upload/download
	// endpoints, which carry non-JSON payloads and thus can't go through
	// TestXRPCClient.
	t.Run("uploads and downloads a blob through the space", func(t *testing.T) {
		// Upload a blob.
		upReq := httptest.NewRequest(
			http.MethodPost,
			"/xrpc/network.habitat.repo.uploadBlob",
			strings.NewReader("hello blobs"),
		)
		upReq.Header.Set("Content-Type", "text/plain")
		upW := httptest.NewRecorder()
		spacehandler.UploadBlob(ts.Services, upW, upReq)
		require.Equal(t, http.StatusOK, upW.Code)

		var out habitat.NetworkHabitatRepoUploadBlobOutput
		require.NoError(t, json.NewDecoder(upW.Body).Decode(&out))
		require.NotEmpty(t, out.Cid)

		// GetBlob authorizes by checking the requested cid is referenced by some
		// record in the space, so put one that references the uploaded blob.
		_, _, err = store.PutRecord(
			t.Context(),
			uri,
			org,
			groupTp,
			"",
			spaces_testutil.MustMarshalRecord(
				t, map[string]any{
					"$type": groupTp.String(),
					"image": map[string]any{
						"$type":    "blob",
						"ref":      map[string]any{"$link": out.Cid},
						"mimeType": "text/plain",
						"size":     float64(len("hello blobs")),
					},
				},
			),
		)
		require.NoError(t, err)

		// Get it back through the space.
		getW := httptest.NewRecorder()
		spacehandler.GetBlob(ts.Services,
			getW,
			httptest.NewRequest(http.MethodGet, "/xrpc/com.atproto.space.getBlob?space="+
				url.QueryEscape(uri.String())+"&cid="+out.Cid, http.NoBody),
		)

		require.Equal(t, http.StatusOK, getW.Code)
		require.Equal(t, "text/plain", getW.Header().Get("Content-Type"))
		body, err := io.ReadAll(getW.Body)
		require.NoError(t, err)
		require.Equal(t, "hello blobs", string(body))
	})

	t.Run("rejects an oversized blob", func(t *testing.T) {
		// 5 MiB upload limit + 1 byte must be rejected.
		oversized := make([]byte, 5<<20+1)
		upReq := httptest.NewRequest(
			http.MethodPost,
			"/xrpc/network.habitat.repo.uploadBlob",
			bytes.NewReader(oversized),
		)
		upReq.Header.Set("Content-Type", "application/octet-stream")
		upW := httptest.NewRecorder()
		spacehandler.UploadBlob(ts.Services, upW, upReq)

		require.Equal(t, http.StatusRequestEntityTooLarge, upW.Code)
	})
}

func TestServer_ListBlobs(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore
	uri, err := store.CreateSpace(
		t.Context(), org, groupTp, "list-blobs", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))

	var cids []string
	for _, body := range []string{"one", "two", "three"} {
		upW := httptest.NewRecorder()
		spacehandler.UploadBlob(ts.Services,
			upW,
			httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)),
		)
		require.Equal(t, http.StatusOK, upW.Code)
		var up habitat.NetworkHabitatRepoUploadBlobOutput
		require.NoError(t, json.NewDecoder(upW.Body).Decode(&up))
		cids = append(cids, up.Cid)
		_, _, err = store.PutRecord(
			t.Context(),
			uri,
			org,
			groupTp,
			"",
			spaces_testutil.MustMarshalRecord(
				t, map[string]any{
					"$type": groupTp.String(),
					"image": map[string]any{
						"$type":    "blob",
						"ref":      map[string]any{"$link": up.Cid},
						"mimeType": "text/plain",
						"size":     float64(len(body)),
					},
				},
			),
		)
		require.NoError(t, err)
	}

	list := func(extra url.Values) comatproto.ComAtprotoSpaceListBlobsOutput {
		q := url.Values{"space": {uri.String()}, "repo": {org.String()}}
		for k, v := range extra {
			q[k] = v
		}
		w := httptest.NewRecorder()
		spacehandler.ListBlobs(ts.Services, w, httptest.NewRequest(
			http.MethodGet, "/xrpc/com.atproto.space.listBlobs?"+q.Encode(), http.NoBody))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceListBlobsOutput
		require.NoError(t, json.NewDecoder(w.Body).Decode(&out))
		return out
	}

	all := list(nil)
	require.ElementsMatch(t, cids, all.Cids)
	require.Empty(t, all.Cursor)

	p1 := list(url.Values{"limit": {"2"}})
	require.Len(t, p1.Cids, 2)
	require.NotEmpty(t, p1.Cursor)
	p2 := list(url.Values{"limit": {"2"}, "cursor": {p1.Cursor}})
	require.Len(t, p2.Cids, 1)
	require.Empty(t, p2.Cursor)
	require.ElementsMatch(t, cids, append(p1.Cids, p2.Cids...))
}
