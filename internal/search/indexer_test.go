package search

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/jobs/jobstest"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	testOrg  = syntax.DID("did:plc:org")
	testRepo = syntax.DID("did:plc:alice")
	testType = syntax.NSID("network.habitat.group")
	testColl = syntax.NSID("network.habitat.note")
)

// fakeIndex is an in-memory [Index] holding the latest document per URI.
type fakeIndex struct {
	mu      sync.Mutex
	docs    map[habitat_syntax.SpaceRecordURI]Document
	cursors map[RepoCursor]bool
	// puts receives a value after each Put, for tests that index in the
	// background.
	puts chan struct{}
}

func newFakeIndex() *fakeIndex {
	return &fakeIndex{
		docs:    map[habitat_syntax.SpaceRecordURI]Document{},
		cursors: map[RepoCursor]bool{},
		puts:    make(chan struct{}, 1000),
	}
}

// waitForPut blocks until the next Put.
func (f *fakeIndex) waitForPut(t *testing.T) {
	t.Helper()
	select {
	case <-f.puts:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the index to be written")
	}
}

func (f *fakeIndex) Put(_ context.Context, docs ...Document) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range docs {
		if old, ok := f.docs[d.URI]; !ok || old.Rev < d.Rev {
			f.docs[d.URI] = d
		}
	}
	f.puts <- struct{}{}
	return nil
}

func (f *fakeIndex) Delete(_ context.Context, uris ...habitat_syntax.SpaceRecordURI) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range uris {
		delete(f.docs, u)
	}
	return nil
}

func (f *fakeIndex) DeleteSpace(_ context.Context, space habitat_syntax.SpaceURI) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for u, d := range f.docs {
		if d.Space == space {
			delete(f.docs, u)
		}
	}
	for c := range f.cursors {
		if c.Space == space {
			delete(f.cursors, c)
		}
	}
	return nil
}

func (f *fakeIndex) SetSpaceAccess(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	access Access,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for u, d := range f.docs {
		if d.Space == space {
			d.Access = access
			f.docs[u] = d
		}
	}
	return nil
}

func (f *fakeIndex) Search(context.Context, Query) (Result, error) {
	return Result{}, nil
}

func (f *fakeIndex) Cursor(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.cursors {
		if c.Space == space && c.Repo == repo {
			return c.Rev, nil
		}
	}
	return "", nil
}

func (f *fakeIndex) SetCursor(_ context.Context, cursor RepoCursor) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.cursors {
		if c.Space == cursor.Space && c.Repo == cursor.Repo {
			delete(f.cursors, c)
		}
	}
	f.cursors[cursor] = true
	return nil
}

func (f *fakeIndex) Cursors(context.Context) ([]RepoCursor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []RepoCursor
	for c := range f.cursors {
		out = append(out, c)
	}
	return out, nil
}

// texts returns the indexed text of each document with its blobs' text, by
// URI.
func (f *fakeIndex) texts() map[habitat_syntax.SpaceRecordURI]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[habitat_syntax.SpaceRecordURI]string{}
	for u, d := range f.docs {
		text := d.Text
		for _, b := range d.Blobs {
			text += " " + b.Text
		}
		out[u] = text
	}
	return out
}

// access returns the indexed access of a document.
func (f *fakeIndex) access(t *testing.T, uri habitat_syntax.SpaceRecordURI) Access {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[uri]
	require.True(t, ok, "%s is not indexed", uri)
	return d.Access
}

// indexerTest is an indexer over a fake index, fed by a spaces store that
// notifies it, with a perms store over the same data.
type indexerTest struct {
	t      *testing.T
	queue  *jobs.Queue
	x      *Indexer
	idx    *fakeIndex
	store  *spaces.Store
	perms  perms.Store
	access AccessSource
	db     *gorm.DB
}

// setupIndexer returns an indexerTest. Nothing is indexed until the test
// drains or sweeps.
func setupIndexer(t *testing.T) *indexerTest {
	t.Helper()
	gdb := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })
	idx := newFakeIndex()
	x := NewIndexer(idx)
	// The indexer hears of writes as pear runs it: from the dispatch jobs of
	// the store's events.
	queue, err := jobs.New(gdb, jobs.WithPollInterval(100*time.Millisecond))
	require.NoError(t, err)
	events := spaceevents.New(queue)
	x.Listen(events)
	jobstest.Run(t, queue)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(gdb), spaces_testutil.WithFGA(fga),
		spaces_testutil.WithEvents(events))
	permStore := perms.NewStore(gdb, store, fga, atgrp.NewStore(gdb, store))
	enforcer := testEnforcer(t, store, gdb, permStore)
	return &indexerTest{
		t:      t,
		queue:  queue,
		x:      x,
		idx:    idx,
		store:  store,
		perms:  permStore,
		access: NewAccessSource(permStore, enforcer),
		db:     gdb,
	}
}

// testEnforcer returns the enforcer for store's spaces, with relationspace
// roles from permStore.
func testEnforcer(
	t *testing.T,
	store *spaces.Store,
	gdb *gorm.DB,
	permStore perms.Store,
) *spacepolicy.Enforcer {
	t.Helper()
	_, enforcer, err := policies.NewHosted(
		store, memberspace.NewStore(gdb, nil), permStore, managedspace.Disabled{},
		atgrp.NewStore(gdb, store), "did:plc:host")
	require.NoError(t, err)
	return enforcer
}

// groupSpace creates a testOrg space with an org.atgrp policy, which, as when
// a group creates one, is set after the space exists.
func groupSpace(
	t *testing.T, store *spaces.Store, skey habitat_syntax.SpaceKey, policy spaces.Policy,
) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := store.CreateSpace(
		t.Context(), testOrg, testType, skey, spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, spaces.SetGroupSpacePolicy(t.Context(), store, uri, policy))
	return uri
}

func (it *indexerTest) drain(ctx context.Context) {
	// Events reach the indexer once their dispatch jobs have run.
	jobstest.Drain(it.t, it.queue)
	it.x.drain(ctx, it.store, it.access)
}

func put(t *testing.T, store *spaces.Store, space habitat_syntax.SpaceURI, rkey, text string) {
	t.Helper()
	_, _, err := store.PutRecord(t.Context(), space, testRepo, testColl, syntax.RecordKey(rkey),
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text}))
	require.NoError(t, err)
}

func recordURI(space habitat_syntax.SpaceURI, rkey string) habitat_syntax.SpaceRecordURI {
	return habitat_syntax.ConstructSpaceRecordURI(space, testRepo, testColl, syntax.RecordKey(rkey))
}

func TestIndexerFollowsWritesAndDeletes(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	put(t, it.store, space, "k1", "first draft")
	put(t, it.store, space, "k2", "second note")
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "first draft",
		recordURI(space, "k2"): "second note",
	}, it.idx.texts())

	put(t, it.store, space, "k1", "final draft")
	require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k2"))
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "final draft",
	}, it.idx.texts())

	require.NoError(t, it.store.DeleteSpace(ctx, space))
	it.drain(ctx)
	require.Empty(t, it.idx.texts())
	cursors, err := it.idx.Cursors(ctx)
	require.NoError(t, err)
	require.Empty(t, cursors)
}

func TestIndexerSkipsRecordsWithoutText(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	put(t, it.store, space, "k1", "has text")
	put(t, it.store, space, "k2", "later cleared")
	put(t, it.store, space, "k3", "")
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "has text",
		recordURI(space, "k2"): "later cleared",
	}, it.idx.texts())

	// A record that loses its text leaves the index.
	put(t, it.store, space, "k2", "")
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "has text",
	}, it.idx.texts())
}

func TestIndexerPagesThroughRepo(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	writes := make([]spaces.Write, opsPageSize+5)
	for i := range writes {
		writes[i] = spaces.Write{
			Action:     spaces.WriteCreate,
			Collection: testColl,
			Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "note"}),
		}
	}
	_, err = it.store.ApplyWrites(ctx, space, testRepo, writes)
	require.NoError(t, err)
	it.drain(ctx)
	require.Len(t, it.idx.texts(), len(writes))
}

func TestIndexerSkipsReservedCollections(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	_, _, err = it.store.PutRecord(ctx, space, testRepo, habitat_syntax.AppAccessCollection, "app",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "not searchable"}))
	require.NoError(t, err)
	_, err = it.perms.SetUserRelation(ctx, "did:plc:bob", space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	put(t, it.store, space, "k1", "searchable")
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "searchable",
	}, it.idx.texts())
}

func TestIndexerIndexesAccess(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"doc",
		spaces.Policy{Type: spaces.PolicyRelationSpace},
	)
	require.NoError(t, err)
	team, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"team",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	put(t, it.store, space, "k1", "plans")
	it.drain(ctx)
	doc := recordURI(space, "k1")
	// The owner reads its own space.
	require.Equal(t, Access{Principals: Principals{Users: []syntax.DID{testOrg}}},
		it.idx.access(t, doc))

	t.Run("a userRelation adds a reader", func(t *testing.T) {
		_, err := it.perms.SetUserRelation(
			ctx,
			"did:plc:bob",
			space,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)
		it.drain(ctx)
		require.ElementsMatch(t, []syntax.DID{testOrg, "did:plc:bob"},
			it.idx.access(t, doc).Users)
	})

	t.Run("a spaceRelation's users are flattened", func(t *testing.T) {
		_, err := it.perms.SetSpaceRoleRelation(
			ctx, team, habitat_syntax.SpaceRoleWriter, space, habitat_syntax.SpaceRoleReader)
		require.NoError(t, err)
		it.drain(ctx)
		// Joining the team gives read access to the space.
		_, err = it.perms.SetUserRelation(
			ctx,
			"did:plc:carol",
			team,
			habitat_syntax.SpaceRoleWriter,
		)
		require.NoError(t, err)
		it.drain(ctx)
		require.ElementsMatch(t, []syntax.DID{testOrg, "did:plc:bob", "did:plc:carol"},
			it.idx.access(t, doc).Users)
	})

	t.Run("revoking removes the reader", func(t *testing.T) {
		require.NoError(t, it.perms.RevokeUser(ctx, "did:plc:bob", space))
		it.drain(ctx)
		require.ElementsMatch(t, []syntax.DID{testOrg, "did:plc:carol"},
			it.idx.access(t, doc).Users)
	})

	t.Run("an org.atgrp policy adds the group roles it grants read", func(t *testing.T) {
		groupSpace := groupSpace(t, it.store, "group", spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{
				{Role: "staff", Read: true},
				{Role: "board", Read: true, Write: true},
				{Role: "guest", Write: true},
			},
		})
		put(t, it.store, groupSpace, "k1", "hello")
		it.drain(ctx)
		require.Equal(t, []CommunityRole{
			{Community: testOrg, Role: "staff"}, {Community: testOrg, Role: "board"},
		}, it.idx.access(t, recordURI(groupSpace, "k1")).CommunityRoles)
	})

	t.Run("a public-read org.atgrp space is public", func(t *testing.T) {
		public := groupSpace(t, it.store, "public", spaces.Policy{
			Type:       spaces.PolicyAtgrp,
			PublicRead: true,
			Grants:     []spaces.AtgrpGrant{{Role: "staff", Read: true}},
		})
		put(t, it.store, public, "k1", "hello")
		it.drain(ctx)
		require.Equal(t, Access{Public: true}, it.idx.access(t, recordURI(public, "k1")))
	})
}

func TestIndexerSweepCatchesUp(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	gone, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"gone",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	put(t, it.store, space, "k1", "kept")
	put(t, it.store, gone, "k1", "deleted with its space")
	it.drain(ctx)
	require.Len(t, it.idx.texts(), 2)

	// Changes whose notifications never reach the indexer, as when pear
	// stopped before indexing them.
	unnotified := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(it.db))
	put(t, unnotified, space, "k2", "missed")
	require.NoError(t, unnotified.DeleteSpace(ctx, gone))
	it.drain(ctx)
	require.Len(t, it.idx.texts(), 2)

	it.x.sweep(ctx, it.store)
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "kept",
		recordURI(space, "k2"): "missed",
	}, it.idx.texts())

	// Once caught up, a sweep finds nothing to do.
	it.x.sweep(ctx, it.store)
	_, _, pending := it.x.next()
	require.False(t, pending)
}

func TestIndexerRunIndexesUntilCancelled(t *testing.T) {
	it := setupIndexer(t)
	ctx, cancel := context.WithCancel(t.Context())
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	// Written before Run starts, so only the startup sweep finds it.
	put(t, it.store, space, "k1", "before")

	done := make(chan error, 1)
	go func() { done <- it.x.Run(ctx, it.store, it.access) }()
	it.idx.waitForPut(t)
	require.Len(t, it.idx.texts(), 1)

	put(t, it.store, space, "k2", "after")
	it.idx.waitForPut(t)
	require.Len(t, it.idx.texts(), 2)

	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

func TestIndexerIndexesBlobContent(t *testing.T) {
	it := setupIndexer(t)
	blobs := spaces_testutil.NewTestBlobStore(t)
	it.x.blobs = blobs
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx,
		testOrg,
		testType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	upload := func(mimeType, body string) map[string]any {
		c, size, err := blobs.PutBlob(ctx, mimeType, []byte(body))
		require.NoError(t, err)
		return map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": c.String()},
			"mimeType": mimeType,
			"size":     size,
		}
	}
	putBlobs := func(rkey string, refs ...map[string]any) {
		attachments := make([]any, len(refs))
		for i, r := range refs {
			attachments[i] = r
		}
		_, _, err := it.store.PutRecord(ctx, space, testRepo, testColl, syntax.RecordKey(rkey),
			spaces_testutil.MustMarshalRecord(t, map[string]any{
				"text":        "note",
				"attachments": attachments,
			}))
		require.NoError(t, err)
	}

	htmlBody := "<html><style>.x{}</style><body><p>html words</p>" +
		"<script>nope()</script></body></html>"
	putBlobs(
		"k1",
		upload("text/plain; charset=utf-8", "plain words"),
		upload("text/html", htmlBody),
		upload("application/json", `{"title":"json words"}`),
		upload("application/pdf", minimalPDF("pdf words")),
		upload("text/csv", "name,csvword"),
		upload("application/yaml", "key: yamlword"),
		upload("application/xml", "<a><b>xmlword</b></a>"),
		upload("text/x-python", "# pyword"),
		upload("application/ld+json", `{"name":"ldword"}`),
		upload("image/png", "not indexed"),
	)
	it.drain(ctx)
	text := it.idx.texts()[recordURI(space, "k1")]
	require.Contains(t, text, "note")
	require.Contains(t, text, "plain words")
	require.Contains(t, text, "html words")
	require.Contains(t, text, "json words")
	require.Contains(t, text, "pdf words")
	for _, w := range []string{"csvword", "yamlword", "xmlword", "pyword", "ldword"} {
		require.Contains(t, text, w)
	}
	require.NotContains(t, text, "nope")
	require.NotContains(t, text, ".x{}")
	require.NotContains(t, text, "not indexed")

	t.Run("oversized and missing blobs are skipped", func(t *testing.T) {
		big := upload("text/plain", strings.Repeat("a", maxBlobBytes+1))
		missing := map[string]any{
			"$type": "blob",
			"ref": map[string]any{
				"$link": "bafkreiaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
			"mimeType": "text/plain",
			"size":     5,
		}
		putBlobs("k2", big, missing)
		it.drain(ctx)
		require.Equal(t, "note", it.idx.texts()[recordURI(space, "k2")])
	})
}

// minimalPDF returns a one-page PDF whose only content is text.
func minimalPDF(text string) string {
	stream := "BT /F1 12 Tf 72 720 Td (" + text + ") Tj ET"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] " +
			"/Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var sb strings.Builder
	sb.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = sb.Len()
		fmt.Fprintf(&sb, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := sb.Len()
	fmt.Fprintf(&sb, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&sb, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(
		&sb,
		"trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n",
		len(objs)+1,
		xref,
	)
	return sb.String()
}

func TestTextFromPDF(t *testing.T) {
	require.Contains(t, textFromPDF(t.Context(), []byte(minimalPDF("hello pdf"))), "hello pdf")
	require.Empty(t, textFromPDF(t.Context(), []byte("%PDF-1.4 garbage")))
	require.Empty(t, textFromPDF(t.Context(), nil))
}

// The oplog holds every op, so one page can write a record several times.
// Only its last state is indexed: an earlier version must not be put, and
// must not delete the document either.
func TestIndexerAppliesARecordsLastOpInAPage(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space, err := it.store.CreateSpace(
		ctx, testOrg, testType, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)

	put(t, it.store, space, "k1", "first draft")
	put(t, it.store, space, "k1", "final draft")
	put(t, it.store, space, "k2", "written")
	require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k2"))
	put(t, it.store, space, "k2", "written again")
	put(t, it.store, space, "k3", "short lived")
	require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k3"))
	it.drain(ctx)
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "final draft",
		recordURI(space, "k2"): "written again",
	}, it.idx.texts())

	// The cursor covers the head, so the sweep finds nothing to do.
	stale, _, err := it.x.staleWork(ctx, it.store)
	require.NoError(t, err)
	require.Empty(t, stale)
}
