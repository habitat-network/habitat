package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/hive"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/memory"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/search/searchtest"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestSearchMemoryScopedToAudience saves memories through the memory service
// on pear's real stores, lets the indexer index them with the access their
// spaces' policies give, and searches as three members of the org: a memory
// is found only by those it was shared with.
func TestSearchMemoryScopedToAudience(t *testing.T) {
	ctx := t.Context()
	const (
		author = syntax.DID("did:plc:author")
		// reader is the member a Members memory is shared with.
		reader = syntax.DID("did:plc:reader")
		// outsider is a member no memory is shared with.
		outsider = syntax.DID("did:plc:outsider")
	)

	db := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })
	idx := searchtest.NewIndex(t)
	indexer := search.NewIndexer(idx)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga),
		spaces_testutil.WithNotifier(indexer))
	groups := atgrp.NewStore(db, store)
	permStore := perms.NewStore(db, store, fga, groups)
	registry, enforcer, err := policies.NewHosted(
		store, memberspace.NewStore(db), permStore, managedspace.Disabled{}, groups,
		"did:web:pear.example.com",
	)
	require.NoError(t, err)
	memories := memory.New(
		keyval_testutil.New(t), groups,
		spacepolicy.NewLifecycle(db, store, registry, perms.SpaceCleanup(permStore)),
		permStore, store, time.Now,
	)

	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	org, err := atgrp.NewProvisioner(db, store, hve).CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  "gardeners",
		Creator: "did:plc:admin",
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	for _, did := range []syntax.DID{author, reader, outsider} {
		_, err := groups.CreateMembership(ctx, org, did, []string{atgrp.MemberRole})
		require.NoError(t, err)
		// A confirmed membership is what search counts as belonging to the
		// org.
		_, _, err = store.PutRecord(
			ctx, atgrp.MembersSpace(org), did, atgrp.ConfirmationCollection, "self",
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpConfirmation{
				CreatedAt: "2026-12-01T00:00:00Z",
			}),
		)
		require.NoError(t, err)
	}

	save := func(content string, audience memory.Audience) habitat_syntax.SpaceRecordURI {
		t.Helper()
		id, err := memories.Stage(ctx, memory.Draft{Org: org, Creator: author, Content: content})
		require.NoError(t, err)
		uri, err := memories.Commit(ctx, id, author, audience)
		require.NoError(t, err)
		return uri
	}
	private := save("the zucchini seeds are in the shed", memory.Private{})
	everyone := save("zucchini goes in the north bed", memory.Everyone{})
	shared := save("water the zucchini on fridays",
		memory.Members{DIDs: []syntax.DID{reader}})

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- indexer.Run(runCtx, store, search.NewAccessSource(permStore, enforcer))
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		caughtUp, err := indexer.CaughtUp(ctx, store)
		require.NoError(c, err)
		require.True(c, caughtUp, "the index has not caught up")
	}, 30*time.Second, 50*time.Millisecond)

	searcher := search.NewSearcher(idx, groups, store)
	found := func(caller syntax.DID) []habitat_syntax.SpaceRecordURI {
		t.Helper()
		page, err := searcher.Search(ctx, caller, search.Query{Text: "zucchini"})
		require.NoError(t, err)
		return matchURIs(page)
	}
	require.ElementsMatch(t,
		[]habitat_syntax.SpaceRecordURI{private, everyone, shared}, found(author))
	require.ElementsMatch(t, []habitat_syntax.SpaceRecordURI{everyone, shared}, found(reader))
	require.Equal(t, []habitat_syntax.SpaceRecordURI{everyone}, found(outsider))
}
