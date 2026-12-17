package search

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/jobs/jobstest"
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
}

func newFakeIndex() *fakeIndex {
	return &fakeIndex{
		docs:    map[habitat_syntax.SpaceRecordURI]Document{},
		cursors: map[RepoCursor]bool{},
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

// hookedSource is the spaces store, with a hook that runs once, after the
// next ListRepoOps read and before the caller sees its page.
type hookedSource struct {
	*spaces.Store
	mu        sync.Mutex
	lists     int
	afterList func()
}

func (h *hookedSource) ListRepoOps(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	after spaces.OpCursor,
	limit int,
) (spaces.OpsPage, error) {
	page, err := h.Store.ListRepoOps(ctx, space, repo, after, limit)
	h.mu.Lock()
	h.lists++
	hook := h.afterList
	h.afterList = nil
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return page, err
}

func (h *hookedSource) listCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lists
}

// fakeAudience is an in-memory [AudienceSource], with a hook that runs once,
// after the next Audience read and before the caller sees it.
type fakeAudience struct {
	mu         sync.Mutex
	audiences  map[habitat_syntax.SpaceURI]access.Audience
	downstream map[habitat_syntax.SpaceURI][]habitat_syntax.SpaceURI
	// moves, when set, is called on every read and returns the audience to
	// switch to, to model one that keeps changing.
	moves     func(space habitat_syntax.SpaceURI) (access.Audience, bool)
	afterRead func()
}

func newFakeAudience() *fakeAudience {
	return &fakeAudience{
		audiences:  map[habitat_syntax.SpaceURI]access.Audience{},
		downstream: map[habitat_syntax.SpaceURI][]habitat_syntax.SpaceURI{},
	}
}

func (f *fakeAudience) set(space habitat_syntax.SpaceURI, a access.Audience) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audiences[space] = a
}

func (f *fakeAudience) Audience(
	_ context.Context,
	space habitat_syntax.SpaceURI,
) (access.Audience, error) {
	f.mu.Lock()
	got := f.audiences[space]
	if f.moves != nil {
		if next, ok := f.moves(space); ok {
			f.audiences[space] = next
		}
	}
	hook := f.afterRead
	f.afterRead = nil
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return got, nil
}

func (f *fakeAudience) Downstream(
	_ context.Context,
	space habitat_syntax.SpaceURI,
) ([]habitat_syntax.SpaceURI, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downstream[space], nil
}

// indexerTest is an indexer over a fake index and a fake audience, reading
// records from a spaces store whose events queue its jobs, as pear runs it.
type indexerTest struct {
	t        *testing.T
	queue    *jobs.Queue
	events   *spaceevents.Dispatcher
	x        *Indexer
	idx      *fakeIndex
	store    *spaces.Store
	source   *hookedSource
	audience *fakeAudience
	db       *gorm.DB
}

func setupIndexer(t *testing.T) *indexerTest {
	t.Helper()
	gdb := pear_testutil.NewPearDB(t)
	queue, err := jobs.New(gdb, jobs.WithPollInterval(100*time.Millisecond))
	require.NoError(t, err)
	events := spaceevents.New(queue)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(gdb), spaces_testutil.WithEvents(events))
	idx := newFakeIndex()
	source := &hookedSource{Store: store}
	audience := newFakeAudience()
	x := NewIndexer(idx, source, audience)
	NewQueue(queue).Listen(events)
	AddWorkers(queue, x)
	jobstest.Run(t, queue)
	return &indexerTest{
		t: t, queue: queue, events: events, x: x, idx: idx, store: store,
		source: source, audience: audience, db: gdb,
	}
}

// drain runs every job: the dispatch jobs of the store's events, and the
// search jobs they insert.
func (it *indexerTest) drain() { jobstest.Drain(it.t, it.queue) }

func (it *indexerTest) space(skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
	it.t.Helper()
	uri, err := it.store.CreateSpace(it.t.Context(), testOrg, testType, skey,
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(it.t, err)
	return uri
}

func put(
	t *testing.T,
	store *spaces.Store,
	space habitat_syntax.SpaceURI,
	rkey, text string,
) syntax.TID {
	t.Helper()
	_, _, err := store.PutRecord(t.Context(), space, testRepo, testColl, syntax.RecordKey(rkey),
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text}))
	require.NoError(t, err)
	return head(t, store, space)
}

func recordURI(space habitat_syntax.SpaceURI, rkey string) habitat_syntax.SpaceRecordURI {
	return habitat_syntax.ConstructSpaceRecordURI(space, testRepo, testColl, syntax.RecordKey(rkey))
}

func head(t *testing.T, store *spaces.Store, space habitat_syntax.SpaceURI) syntax.TID {
	t.Helper()
	heads, err := store.ListRepoHeads(t.Context())
	require.NoError(t, err)
	for _, h := range heads {
		if h.Space == space && h.Repo == testRepo {
			return h.Rev
		}
	}
	t.Fatalf("no head for %s", space)
	return ""
}

func TestIndexRepoPutsAndDeletesDocuments(t *testing.T) {
	it := setupIndexer(t)
	space := it.space("a")
	put(t, it.store, space, "k1", "hello world")
	put(t, it.store, space, "k2", "goodbye")
	it.drain()
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "hello world",
		recordURI(space, "k2"): "goodbye",
	}, it.idx.texts())

	require.NoError(t, it.store.DeleteRecord(t.Context(), space, testRepo, testColl, "k2"))
	put(t, it.store, space, "k3", "")
	it.drain()
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "hello world",
	}, it.idx.texts(), "deleted, and a record with no text is not a document")
}

func TestIndexRepoSkipsReservedCollections(t *testing.T) {
	it := setupIndexer(t)
	space := it.space("a")
	_, _, err := it.store.PutRecord(t.Context(), space, testRepo,
		habitat_syntax.SpaceRelationCollection, "r",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "not a document"}))
	require.NoError(t, err)
	put(t, it.store, space, "k1", "a note")
	it.drain()
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "a note",
	}, it.idx.texts())
}

func TestIndexRepoReturnsEarlyWhenCursorPastRev(t *testing.T) {
	it := setupIndexer(t)
	space := it.space("a")
	rev := put(t, it.store, space, "k1", "hello")
	it.drain()
	before := it.source.listCount()
	require.NoError(t, it.x.IndexRepo(t.Context(), space, testRepo, rev))
	require.Equal(t, before, it.source.listCount(), "no ops were read")
}

func TestIndexRepoReadsUntilEmptyPage(t *testing.T) {
	it := setupIndexer(t)
	space := it.space("a")
	put(t, it.store, space, "k1", "hello")
	before := it.source.listCount()
	require.NoError(t, it.x.IndexRepo(t.Context(), space, testRepo, ""))
	// One page with the op, short of a full page, and then an empty one.
	require.Equal(t, before+2, it.source.listCount())
	require.Contains(t, it.idx.texts(), recordURI(space, "k1"))
}

// Worker A reads k1's put; before A writes, k1 is deleted and worker B runs to
// completion. A then writes its stale page, reads on, and ends with k1 gone.
func TestIndexRepoStalePutThenDelete(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	putRev := put(t, it.store, space, "k1", "soon deleted")
	it.source.afterList = func() {
		require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k1"))
		require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, head(t, it.store, space)))
		require.NotContains(t, it.idx.texts(), recordURI(space, "k1"))
	}
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, putRev))
	require.NotContains(t, it.idx.texts(), recordURI(space, "k1"))
}

// The audience changes after worker A read it, and a refresh runs; A then
// puts its documents with the old audience, and ends with the new one.
func TestIndexRepoAudienceChangedDuringWrite(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	old := access.Audience{Users: []syntax.DID{"did:plc:old"}}
	updated := access.Audience{Users: []syntax.DID{"did:plc:new"}}
	it.audience.set(space, old)
	put(t, it.store, space, "k1", "hello")
	it.audience.afterRead = func() {
		it.audience.set(space, updated)
		require.NoError(t, it.x.RefreshAccess(ctx, space))
	}
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, ""))
	require.Equal(t, Access{Principals: Principals{Users: updated.Users}},
		it.idx.access(t, recordURI(space, "k1")))
}

func TestIndexRepoRevTooFarStartsOver(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "k1", "hello")
	// A cursor ahead of the repo, as a space deleted and recreated leaves.
	ahead := syntax.NewTID(time.Now().Add(time.Hour).UnixMicro(), 0)
	require.NoError(t, it.idx.SetCursor(ctx,
		RepoCursor{Space: space, Repo: testRepo, Rev: string(ahead)}))
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, ""))
	require.Contains(t, it.idx.texts(), recordURI(space, "k1"))
	cursor, err := it.idx.Cursor(ctx, space, testRepo)
	require.NoError(t, err)
	require.True(t, spaces.OpCursor(cursor).Covers(head(t, it.store, space)))
}

func TestRefreshAccessSpaceAndDownstream(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	a, b, c := it.space("a"), it.space("b"), it.space("c")
	for _, s := range []habitat_syntax.SpaceURI{a, b, c} {
		put(t, it.store, s, "k1", "hello")
	}
	it.drain()
	reader := access.Audience{Users: []syntax.DID{"did:plc:reader"}}
	for _, s := range []habitat_syntax.SpaceURI{a, b, c} {
		it.audience.set(s, reader)
	}
	it.audience.downstream[a] = []habitat_syntax.SpaceURI{b, c}
	require.NoError(t, it.x.RefreshAccess(ctx, a))
	for _, s := range []habitat_syntax.SpaceURI{a, b, c} {
		require.Equal(t, Access{Principals: Principals{Users: reader.Users}},
			it.idx.access(t, recordURI(s, "k1")), s)
	}
}

func TestRefreshAccessRepeatsWhenAudienceMoves(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "k1", "hello")
	it.drain()

	// It moves once after the first read: the refresh catches up with it.
	settled := access.Audience{Users: []syntax.DID{"did:plc:settled"}}
	it.audience.afterRead = func() { it.audience.set(space, settled) }
	require.NoError(t, it.x.RefreshAccess(ctx, space))
	require.Equal(t, Access{Principals: Principals{Users: settled.Users}},
		it.idx.access(t, recordURI(space, "k1")))

	// It never settles: the refresh gives up, so River retries it.
	n := 0
	it.audience.moves = func(habitat_syntax.SpaceURI) (access.Audience, bool) {
		n++
		return access.Audience{Users: []syntax.DID{syntax.DID(fmt.Sprintf("did:plc:u%d", n))}}, true
	}
	require.Error(t, it.x.RefreshAccess(ctx, space))
}

func TestRefreshAccessKeepsRolesAsCommunityRoles(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "k1", "hello")
	it.drain()
	it.audience.set(space, access.Audience{
		Public: true,
		Users:  []syntax.DID{testOrg},
		Roles:  []access.RoleRef{{Group: "did:plc:group", Role: "member"}},
	})
	require.NoError(t, it.x.RefreshAccess(ctx, space))
	require.Equal(t, Access{
		Public: true,
		Principals: Principals{
			Users:          []syntax.DID{testOrg},
			CommunityRoles: []CommunityRole{{Community: "did:plc:group", Role: "member"}},
		},
	}, it.idx.access(t, recordURI(space, "k1")))
}

func TestPurgeSpaceDeletesDocumentsAndCursors(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "k1", "hello")
	it.drain()
	require.NotEmpty(t, it.idx.texts())
	require.NoError(t, it.store.DeleteSpace(ctx, space))
	it.drain()
	require.Empty(t, it.idx.texts())
	cursor, err := it.idx.Cursor(ctx, space, testRepo)
	require.NoError(t, err)
	require.Empty(t, cursor)
}

// A space deleted and recreated at the same URI: the new space is indexed,
// and then the old space's purge runs. The new documents stay.
func TestPurgeSpaceAfterRecreateRestoresNewDocuments(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "old", "old note")
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, ""))
	require.NoError(t, it.store.DeleteSpace(ctx, space))
	require.Equal(t, space, it.space("a"))
	put(t, it.store, space, "new", "new note")
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, ""))
	require.NoError(t, it.x.PurgeSpace(ctx, space))
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "new"): "new note",
	}, it.idx.texts())
}

// The oplog holds every op, so one page can write a record several times.
// Only its last state is indexed: an earlier version must not be put, and
// must not delete the document either.
func TestIndexRepoAppliesARecordsLastOpInAPage(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	put(t, it.store, space, "k1", "first draft")
	put(t, it.store, space, "k1", "final draft")
	put(t, it.store, space, "k2", "written")
	require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k2"))
	put(t, it.store, space, "k2", "written again")
	put(t, it.store, space, "k3", "short lived")
	require.NoError(t, it.store.DeleteRecord(ctx, space, testRepo, testColl, "k3"))
	require.NoError(t, it.x.IndexRepo(ctx, space, testRepo, ""))
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "final draft",
		recordURI(space, "k2"): "written again",
	}, it.idx.texts())
}

func TestCatchUpIndexesWhatTheJobsMissed(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := it.space("a")
	gone := it.space("gone")
	put(t, it.store, space, "k1", "hello")
	put(t, it.store, gone, "k1", "bye")
	it.drain()
	// A fresh index, as a reindex builds, and a space deleted meanwhile.
	fresh := newFakeIndex()
	require.NoError(
		t,
		fresh.Put(ctx, Document{URI: recordURI(gone, "k1"), Space: gone, Text: "bye"}),
	)
	require.NoError(t, fresh.SetCursor(ctx, RepoCursor{Space: gone, Repo: testRepo, Rev: "x"}))
	require.NoError(t, it.store.DeleteSpace(ctx, gone))
	reader := access.Audience{Users: []syntax.DID{"did:plc:reader"}}
	it.audience.set(space, reader)

	require.NoError(t, NewIndexer(fresh, it.source, it.audience).CatchUp(ctx))
	require.Equal(t, map[habitat_syntax.SpaceRecordURI]string{
		recordURI(space, "k1"): "hello",
	}, fresh.texts())
	require.Equal(t, Access{Principals: Principals{Users: reader.Users}},
		fresh.access(t, recordURI(space, "k1")))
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
	it.drain()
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
		it.drain()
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
