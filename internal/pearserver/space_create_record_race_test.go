package pearserver_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// interleavingStore holds each GetRecord the space handlers make until a
// second one arrives, so two requests that read before they write both read
// before either writes.
type interleavingStore struct {
	*spaces.Store
	ctx     context.Context
	mu      sync.Mutex
	waiting int
	release chan struct{}
}

func (s *interleavingStore) GetRecord(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
) (*spaces.Record, error) {
	s.mu.Lock()
	s.waiting++
	if s.waiting == 2 {
		close(s.release)
	}
	s.mu.Unlock()
	select {
	case <-s.release:
	case <-s.ctx.Done():
	}
	return s.Store.GetRecord(ctx, space, repo, collection, rkey)
}

func TestServerCreateRecordConcurrentCreatesOneWins(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	ts.Server.SetSpaceStore(&interleavingStore{
		Store:   ts.SpaceStore,
		ctx:     t.Context(),
		release: make(chan struct{}),
	})
	uri, err := ts.SpaceStore.CreateSpace(t.Context(), org, groupTp, "create-race",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)

	texts := []string{"first", "second"}
	codes := make([]int, len(texts))
	var wg sync.WaitGroup
	for i, text := range texts {
		wg.Go(func() {
			var out habitat.NetworkHabitatSpacePutRecordOutput
			codes[i] = httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.CreateRecord,
				habitat.NetworkHabitatSpacePutRecordInput{
					Space: uri.String(), Repo: owner.String(),
					Collection: "network.habitat.note", Rkey: "contested",
					Record: map[string]any{"text": text},
				},
				&out,
			)
		})
	}
	wg.Wait()

	require.ElementsMatch(t, []int{http.StatusOK, http.StatusConflict}, codes,
		"exactly one create of an rkey may succeed")
	got, err := ts.SpaceStore.GetRecord(
		t.Context(), uri, owner, "network.habitat.note", "contested")
	require.NoError(t, err)
	require.Equal(t, texts[slices.Index(codes, http.StatusOK)], got.Value["text"],
		"the record is the winner's, not overwritten by the loser")
}
