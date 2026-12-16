package handlers_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
)

// TestServerCreateRecordConcurrentCreatesOneWins sends two creates of the same
// rkey at once. The store refuses a create of an existing record inside the
// write's transaction, so exactly one may succeed, whichever lands first, and
// the loser can't overwrite it.
func TestServerCreateRecordConcurrentCreatesOneWins(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(t.Context(), org, groupTp, "create-race",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.PutMember(
		t.Context(), uri, owner, memberspace.Member{Read: true, Write: true},
	))

	texts := []string{"first", "second"}
	codes := make([]int, len(texts))
	var wg sync.WaitGroup
	for i, text := range texts {
		wg.Go(func() {
			var out comatproto.ComAtprotoSpacePutRecordOutput
			codes[i] = httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Handler(spacehandler.CreateRecord),
				comatproto.ComAtprotoSpacePutRecordInput{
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
