package writers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const testSpace = habitat_syntax.SpaceURI(
	"at:space/did:plc:org/network.habitat.group/self",
)

// fakeHost serves listWriters from pages keyed by the request's cursor, and
// records the cursors it was asked for.
type fakeHost struct {
	pages   map[string]any
	cursors []string
}

func (h *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/xrpc/com.atproto.space.listWriters" {
		http.NotFound(w, r)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	h.cursors = append(h.cursors, cursor)
	page, ok := h.pages[cursor]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "InvalidCursor"})
		return
	}
	_ = json.NewEncoder(w).Encode(page)
}

func setupHost(t *testing.T, pages map[string]any) (*fakeHost, *atclient.APIClient) {
	host := &fakeHost{pages: pages}
	srv := httptest.NewServer(host)
	t.Cleanup(srv.Close)
	return host, atclient.NewAPIClient(srv.URL)
}

func repoWrite(i int) map[string]any {
	return map[string]any{
		"$type":   TypeRepoWrite,
		"repo":    fmt.Sprintf("did:plc:writer%d", i),
		"repoRev": "3l2y4ybswng2a",
	}
}

func TestListPagesUntilAShortPage(t *testing.T) {
	full := make([]any, pageLimit)
	for i := range full {
		full[i] = repoWrite(i)
	}
	host, client := setupHost(t, map[string]any{
		"3l2y4ybswng2a": map[string]any{"repos": full, "cursor": "3l2y4ybswng2b"},
		"3l2y4ybswng2b": map[string]any{
			"repos": []any{
				map[string]any{"$type": TypeRepoRemoved, "repo": "did:plc:gone"},
				map[string]any{"$type": "com.atproto.space.defs#future", "repo": "did:plc:x"},
			},
			"cursor": "3l2y4ybswng2c",
		},
	})

	updates, rev, err := List(t.Context(), client, testSpace, "3l2y4ybswng2a")
	require.NoError(t, err)
	require.Equal(t, syntax.TID("3l2y4ybswng2c"), rev)
	require.Equal(t, []string{"3l2y4ybswng2a", "3l2y4ybswng2b"}, host.cursors)
	// The unknown variant is skipped; the removal is kept and reported.
	require.Len(t, updates, pageLimit+1)
	require.False(t, updates[0].Removed())
	require.Equal(t, "did:plc:writer0", updates[0].Repo)
	require.True(t, updates[pageLimit].Removed())
	require.Equal(t, "did:plc:gone", updates[pageLimit].Repo)
}

func TestListFromAHostWithoutSpaceRevisions(t *testing.T) {
	_, client := setupHost(t, map[string]any{
		"": map[string]any{"repos": []any{repoWrite(1)}},
	})

	updates, rev, err := List(t.Context(), client, testSpace, "")
	require.NoError(t, err)
	require.Empty(t, rev)
	require.Len(t, updates, 1)
}

func TestListReturnsTheHostsError(t *testing.T) {
	_, client := setupHost(t, map[string]any{})

	_, _, err := List(t.Context(), client, testSpace, "3l2y4ybswng2a")
	require.ErrorContains(t, err, "list writers")
}
