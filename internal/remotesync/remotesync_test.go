package remotesync

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256K signing method

	"github.com/habitat-network/habitat/api/comatproto"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/httpsig"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/star"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	org      = syntax.DID("did:plc:org")
	member   = syntax.DID("did:plc:member")
	noteNSID = syntax.NSID("network.habitat.note")
)

// fakeOp is one entry of the fake PDS's oplog.
type fakeOp struct {
	rev   syntax.TID
	rkey  syntax.RecordKey
	cid   string
	prev  string
	value map[string]any
	// badValue serves a value that doesn't match cid.
	badValue bool
}

// fakePDS is a member's PDS serving com.atproto.space.listRepoOps and
// com.atproto.space.getRepo for one space repo, checking the space credential
// and request signature the way a repo host does and authenticating its
// commit with a MAC.
type fakePDS struct {
	t        *testing.T
	space    habitat_syntax.SpaceURI
	orgKey   atcrypto.PublicKey
	kem      *atcrypto.PrivateKeyP256
	clock    *syntax.TIDClock
	pageSize int

	mu      sync.Mutex
	ops     []fakeOp
	current map[syntax.RecordKey]string
	// badMAC serves a commit MAC under the wrong secret.
	badMAC bool
	// compact serves only each record's latest op, as a truncated oplog
	// does: an op's prev may name a version that was never served.
	compact bool
	// full serves every op, as pear's oplog does: one that wrote a version
	// since replaced comes without its value, and a page's cursor is a
	// position that since can't express.
	full bool
}

func newFakePDS(t *testing.T, space habitat_syntax.SpaceURI, orgKey atcrypto.PublicKey) *fakePDS {
	kem, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	return &fakePDS{
		t:        t,
		space:    space,
		orgKey:   orgKey,
		kem:      kem,
		clock:    syntax.NewTIDClock(0),
		pageSize: 2,
		current:  map[syntax.RecordKey]string{},
	}
}

func recordCBOR(t *testing.T, value map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	data, err := atdata.UnmarshalJSON(raw)
	require.NoError(t, err)
	encoded, err := atdata.MarshalCBOR(data)
	require.NoError(t, err)
	return encoded
}

func recordCID(t *testing.T, value map[string]any) string {
	t.Helper()
	c, err := cid.NewPrefixV1(cid.DagCBOR, multihash.SHA2_256).Sum(recordCBOR(t, value))
	require.NoError(t, err)
	return c.String()
}

// put writes a record, or deletes it when text is empty, and returns the rev.
func (p *fakePDS) put(rkey syntax.RecordKey, text string) syntax.TID {
	p.mu.Lock()
	defer p.mu.Unlock()
	op := fakeOp{rev: p.clock.Next(), rkey: rkey, prev: p.current[rkey]}
	if text != "" {
		op.value = map[string]any{"$type": noteNSID.String(), "text": text}
		op.cid = recordCID(p.t, op.value)
		p.current[rkey] = op.cid
	} else {
		delete(p.current, rkey)
	}
	p.ops = append(p.ops, op)
	return op.rev
}

func (p *fakePDS) head() (syntax.TID, []byte) {
	var lt spacecommit.LtHash
	for rkey, c := range p.current {
		lt.Add(spacecommit.RecordElement(noteNSID, rkey, c))
	}
	return p.ops[len(p.ops)-1].rev, lt.Sum()
}

func (p *fakePDS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := p.t
	// The credential must be the org's, for this space, bound to the key
	// that signed the request.
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), httpsig.CredentialScheme+" ")
	require.True(t, ok)
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return p.orgKey, nil
	})
	require.NoError(t, err)
	require.Equal(t, org.String(), claims["iss"])
	require.Equal(t, p.space.AtSpace().String(), claims["sub"])
	cnf, ok := claims["cnf"].(map[string]any)
	require.True(t, ok)
	kid, ok := cnf["kid"].(string)
	require.True(t, ok)
	require.NoError(t, httpsig.VerifyBound(r, kid, "authorization", "atproto-space-audience"))
	require.Equal(t, member.String(), r.Header.Get(httpsig.AudienceHeader))
	require.Equal(t, p.space.AtSpace().String(), r.URL.Query().Get("space"))
	require.Equal(t, member.String(), r.URL.Query().Get("repo"))

	macReq, err := spacecommit.ParseMACRequest(r.Header, spacecommit.CommitMACType)
	require.NoError(t, err)
	require.NotNil(t, macReq)
	secret, err := spacecommit.Decapsulate(p.kem, macReq.KeyShare)
	require.NoError(t, err)

	macSecret := secret
	if p.badMAC {
		macSecret = []byte("not the secret")
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.URL.Path {
	case "/xrpc/com.atproto.space.listRepoOps":
		p.listRepoOps(w, r, *macReq, macSecret)
	case "/xrpc/com.atproto.space.getRepo":
		p.getRepo(w, *macReq, macSecret)
	default:
		t.Errorf("unexpected request %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *fakePDS) listRepoOps(
	w http.ResponseWriter,
	r *http.Request,
	macReq spacecommit.MACRequest,
	macSecret []byte,
) {
	t := p.t
	since := syntax.TID(r.URL.Query().Get("since"))
	// The full oplog's cursor is how many ops the caller has read.
	skip := 0
	if cursor := r.URL.Query().Get("cursor"); p.full && cursor != "" {
		var err error
		skip, err = strconv.Atoi(strings.TrimPrefix(cursor, "read:"))
		require.NoError(t, err, "cursor %q", cursor)
		since = ""
	} else if cursor != "" {
		// Otherwise the cursor is the last rev read. It wins over since.
		since = syntax.TID(cursor)
	}
	latest := map[syntax.RecordKey]syntax.TID{}
	for _, op := range p.ops {
		latest[op.rkey] = op.rev
	}
	var page []comatproto.ComAtprotoSpaceListRepoOpsOpEntry
	rest := 0
	read := 0
	for i, op := range p.ops {
		if i < skip || op.rev <= since || (p.compact && latest[op.rkey] != op.rev) {
			continue
		}
		if len(page) == p.pageSize {
			rest++
			continue
		}
		entry := comatproto.ComAtprotoSpaceListRepoOpsOpEntry{
			Rev:        op.rev.String(),
			Collection: noteNSID.String(),
			Rkey:       op.rkey.String(),
		}
		if op.cid != "" {
			entry.Cid = new(op.cid)
		}
		if op.prev != "" {
			entry.Prev = new(op.prev)
		}
		if op.value != nil && (!p.full || latest[op.rkey] == op.rev) {
			entry.Value = op.value
			if op.badValue {
				entry.Value = map[string]any{"$type": noteNSID.String(), "text": "forged"}
			}
		}
		page = append(page, entry)
		read = i + 1
	}
	out := comatproto.ComAtprotoSpaceListRepoOpsOutput{Ops: page}
	if len(page) > 0 {
		out.Cursor = page[len(page)-1].Rev
		if p.full {
			out.Cursor = "read:" + strconv.Itoa(read)
		}
	}
	if len(p.ops) > 0 {
		rev, data := p.head()
		commit := spacecommit.New(p.space, member, rev.String(), data)
		require.NoError(t, spacecommit.SetCommitMAC(w.Header(), commit, macReq, macSecret))
		out.Commit = commit.ToXRPC()
	}
	w.Header().Set("Content-Type", "application/json")
	require.NoError(t, json.NewEncoder(w).Encode(out))
}

// getRepo serves the repo's current records as a STAR archive.
func (p *fakePDS) getRepo(
	w http.ResponseWriter,
	macReq spacecommit.MACRequest,
	macSecret []byte,
) {
	t := p.t
	paths := map[string][]byte{}
	for _, op := range p.ops {
		path := noteNSID.String() + "/" + op.rkey.String()
		value := op.value
		if op.badValue {
			value = map[string]any{"$type": noteNSID.String(), "text": "forged"}
		}
		if value == nil {
			delete(paths, path)
		} else {
			paths[path] = recordCBOR(t, value)
		}
	}
	rev, data := p.head()
	commit := spacecommit.New(p.space, member, rev.String(), data)
	w.Header().Set("Content-Type", "application/vnd.dasl.star")
	require.NoError(t, spacecommit.SetCommitMAC(w.Header(), commit, macReq, macSecret))
	sw, err := star.NewWriter(w, map[string]any{
		"$type": spaces.RepoStarType,
		"ver":   int64(commit.Ver),
		"repo":  member.String(),
		"space": p.space.AtSpace().String(),
		"rev":   commit.Rev,
		"data":  atdata.Bytes(commit.Data),
	})
	require.NoError(t, err)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		require.NoError(t, sw.WritePair([]byte(path), paths[path]))
	}
	require.NoError(t, sw.Close())
}

// ownerKeys is the org's key, the only space owner hosted here.
type ownerKeys struct {
	key atcrypto.PrivateKey
}

func (k ownerKeys) PrivateKeyForDID(
	_ context.Context,
	did syntax.DID,
) (atcrypto.PrivateKey, error) {
	if did != org {
		return nil, identity.ErrDIDNotFound
	}
	return k.key, nil
}

// countingNotifier counts the writes it is told of.
type countingNotifier struct {
	mu     sync.Mutex
	writes int
}

func (n *countingNotifier) NotifyWrite(
	context.Context,
	habitat_syntax.SpaceURI,
	syntax.DID,
	syntax.TID,
	[]byte,
	syntax.TID,
	syntax.TID,
) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.writes++
}

func (n *countingNotifier) NotifySpaceDeleted(context.Context, habitat_syntax.SpaceURI) {}

func (n *countingNotifier) NotifyWriterRemoved(
	context.Context, habitat_syntax.SpaceURI, syntax.DID, syntax.TID, syntax.TID,
) {
}

type testEnv struct {
	queue    *jobs.Queue
	store    *spaces.Store
	pds      *fakePDS
	syncer   *Syncer
	notifier *countingNotifier
	space    habitat_syntax.SpaceURI
}

// setupSyncer returns a space owned by org, with member as an external writer
// whose PDS is a fakePDS, and a Syncer for it.
func setupSyncer(t *testing.T) (*testEnv, func()) {
	t.Helper()
	return setupSyncerWith(
		t,
		func(pds *fakePDS) http.Handler { return pds },
		func(server *httptest.Server) *http.Client { return server.Client() },
	)
}

// setupSyncerWith is setupSyncer with the member's PDS endpoint answered by
// serve's handler, and the Syncer calling it with client's client.
func setupSyncerWith(
	t *testing.T,
	serve func(*fakePDS) http.Handler,
	client func(*httptest.Server) *http.Client,
) (*testEnv, func()) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models())
	require.NoError(t, jobs.Migrate(t.Context(), db))
	queue, err := jobs.New(db, jobs.WithPollInterval(200*time.Millisecond))
	require.NoError(t, err)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithRemoteSyncs(NewQueue(queue)),
	)
	space, err := store.CreateSpace(
		t.Context(),
		org,
		"network.habitat.group",
		"external",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	orgKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	orgPub, err := orgKey.PublicKey()
	require.NoError(t, err)
	pds := newFakePDS(t, space, orgPub)
	server := httptest.NewServer(serve(pds))

	kemPub, err := pds.kem.PublicKey()
	require.NoError(t, err)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: member,
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: server.URL},
		},
		Keys: map[string]identity.VerificationMethod{
			spacecommit.KEMFragment: {Type: "Multikey", PublicKeyMultibase: kemPub.Multibase()},
		},
	})
	hostKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	notifier := &countingNotifier{}
	syncer, err := New(
		store, dir, ownerKeys{key: orgKey}, hostKey, client(server), notifier,
	)
	require.NoError(t, err)
	// The store queues jobs from the start; tests that want them worked
	// run the queue.
	jobs.AddWorker(queue, syncer)
	return &testEnv{
		queue: queue, store: store, pds: pds, syncer: syncer, notifier: notifier, space: space,
	}, server.Close
}

// notifyWrite reports the member's PDS head to the space host, as the PDS's
// notifyWrite does.
func (e *testEnv) notifyWrite(t *testing.T) {
	t.Helper()
	e.pds.mu.Lock()
	rev, data := e.pds.head()
	e.pds.mu.Unlock()
	require.NoError(t, e.store.RegisterRemoteWrite(t.Context(), e.space, member, rev, data))
}

// commits sequences the log and summarizes the member's commits in it as
// "<rkey> <op> <text>".
func (e *testEnv) commits(t *testing.T) []string {
	t.Helper()
	_, err := e.store.SequenceEvents(t.Context())
	require.NoError(t, err)
	events, err := e.store.ListEvents(t.Context(), spaces.EventFilter{
		Repos: []syntax.DID{member},
	}, 0, 1000)
	require.NoError(t, err)
	var out []string
	for _, event := range events {
		commit, ok := event.(spaces.CommitEvent)
		require.True(t, ok)
		text, _ := commit.Value["text"].(string)
		out = append(out, commit.Rkey.String()+" "+string(commit.Operation)+" "+text)
	}
	return out
}

func TestSyncerFetchesExternalWriterRecords(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	ctx := t.Context()

	env.pds.put("a", "one")
	env.pds.put("b", "two")
	env.pds.put("c", "three")
	env.notifyWrite(t)
	remote, err := env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	require.True(t, remote.Behind())

	// The first fetch reads the whole oplog, across pages.
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.Equal(t, []string{"a create one", "b create two", "c create three"}, env.commits(t))
	require.Equal(t, 1, env.notifier.writes)
	remote, err = env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	require.False(t, remote.Behind())

	// Up to date: nothing is fetched.
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.Equal(t, 1, env.notifier.writes)

	// Later writes are fetched from where the last fetch ended.
	env.pds.put("a", "one, edited")
	env.pds.put("b", "")
	env.notifyWrite(t)
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.Equal(t, []string{"c create three", "a update one, edited", "b delete "},
		env.commits(t))
}

func TestSyncerRebuildsWhenOpsDontAddUp(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	ctx := t.Context()

	env.pds.put("a", "one")
	env.pds.put("b", "two")
	env.pds.put("c", "three")
	env.notifyWrite(t)
	// A stored position that doesn't lead to the repo's head: a record the
	// repo doesn't hold, a stale version of b, and c as the repo holds it,
	// folded into the stored state.
	stored := spaces.RemoteSync{Rev: "2222222222222"}
	for rkey, text := range map[syntax.RecordKey]string{"ghost": "ghost", "b": "zero", "c": "three"} {
		value := map[string]any{"$type": noteNSID.String(), "text": text}
		stored.State.Add(spacecommit.RecordElement(noteNSID, rkey, recordCID(t, value)))
		stored.Ops = append(stored.Ops, spaces.RemoteOp{
			Rev: stored.Rev, Collection: noteNSID, Rkey: rkey,
			Cid: recordCID(t, value), Value: recordCBOR(t, value),
		})
	}
	require.NoError(t, env.store.ApplyRemoteSync(ctx, env.space, member, stored))
	require.Len(t, env.commits(t), 3)

	// The incremental fetch doesn't match the commit, so the repo is read
	// whole: the record it doesn't hold is deleted, b is updated, and c,
	// unchanged, isn't written again.
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	commits := env.commits(t)
	require.ElementsMatch(t,
		[]string{"c create three", "a create one", "b update two", "ghost delete "}, commits)
	require.Equal(t, "c create three", commits[0], "c keeps its place in the log")
	remote, err := env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	require.False(t, remote.Behind())
}

func TestSyncerRecoversFromCompactedOplog(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	ctx := t.Context()
	env.pds.compact = true

	// Ops the oplog no longer holds: a's create, b's create.
	env.pds.put("a", "one")
	env.pds.put("b", "two")
	env.pds.put("a", "one, edited")
	env.pds.put("b", "")
	env.pds.put("c", "three")
	env.notifyWrite(t)

	// A syncer starting from scratch can't replay the oplog: it reads the
	// whole repo.
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.ElementsMatch(t, []string{"a create one, edited", "c create three"}, env.commits(t))
	remote, err := env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	require.False(t, remote.Behind())
	_, head := env.pds.head()
	require.Equal(t, head, remote.State.Sum())

	// From there, it follows the oplog.
	env.pds.put("c", "three, edited")
	env.pds.put("a", "")
	env.notifyWrite(t)
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.Equal(t, []string{"c update three, edited", "a delete "}, env.commits(t))
	remote, err = env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	_, head = env.pds.head()
	require.Equal(t, head, remote.State.Sum())
}

func TestSyncerRejectsUnverifiedOps(t *testing.T) {
	tests := []struct {
		name   string
		tamper func(p *fakePDS)
	}{
		{
			name:   "value that doesn't match its cid",
			tamper: func(p *fakePDS) { p.ops[0].badValue = true },
		},
		{
			name:   "commit with a bad mac",
			tamper: func(p *fakePDS) { p.badMAC = true },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, teardown := setupSyncer(t)
			defer teardown()
			env.pds.put("a", "one")
			env.notifyWrite(t)
			tt.tamper(env.pds)
			require.Error(t, env.syncer.Sync(t.Context(), env.space, member))
			require.Empty(t, env.commits(t), "nothing unverified is stored")
			remote, err := env.store.GetRemoteRepo(t.Context(), env.space, member)
			require.NoError(t, err)
			require.True(t, remote.Behind(), "the repo is left for a retry")
		})
	}
}

func TestSyncerIgnoresLocalWriters(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	_, _, err := env.store.PutRecord(t.Context(), env.space, member, noteNSID, "a",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "local"}))
	require.NoError(t, err)
	require.NoError(t, env.syncer.Sync(t.Context(), env.space, member))
	require.Zero(t, env.notifier.writes)
}

func TestSyncerJobsFollowNotifications(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- env.queue.Run(ctx) }()

	// Each notification queues a fetch in its own transaction.
	env.pds.put("a", "one")
	env.notifyWrite(t)
	require.Eventually(t, func() bool { return len(env.commits(t)) == 1 },
		waitFor, tick)
	env.pds.put("b", "two")
	env.notifyWrite(t)
	require.Eventually(t, func() bool { return len(env.commits(t)) == 2 },
		waitFor, tick)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

func TestKeyedMutexSerializesAWriter(t *testing.T) {
	k := &keyedMutex{locks: map[writerKey]*keyedLock{}}
	a := writerKey{space: "at:space/did:plc:org/t/a", repo: member}
	b := writerKey{space: "at:space/did:plc:org/t/b", repo: member}

	unlockA := k.lock(a)
	// Another writer isn't held up.
	k.lock(b)()

	acquired := make(chan struct{})
	go func() {
		k.lock(a)()
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("a second fetch of the same writer didn't wait its turn")
	default:
	}
	unlockA()
	<-acquired
	require.Empty(t, k.locks, "released locks are dropped")
}

// Run's goroutine talks to a real HTTP server, so it can't run in a synctest
// bubble; these bound how long the test waits for it.
const (
	waitFor = 5 * time.Second
	tick    = 10 * time.Millisecond
)

// A writer's PDS endpoint comes from its DID document, and each request
// carries a space credential: the PDS must answer itself, not send the
// request on to another host.
func TestSyncerDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	env, teardown := setupSyncerWith(
		t,
		func(*fakePDS) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
			})
		},
		func(server *httptest.Server) *http.Client { return server.Client() },
	)
	defer teardown()

	env.pds.put("a", "one")
	env.notifyWrite(t)
	require.Error(t, env.syncer.Sync(t.Context(), env.space, member))
	require.Zero(t, redirected.Load())
	require.Zero(t, env.notifier.writes)
}

// With the client pear gives it by default, the Syncer does not call a PDS
// endpoint at a non-public address.
func TestSyncerPublicClientRefusesPrivateAddress(t *testing.T) {
	var requests atomic.Int64
	env, teardown := setupSyncerWith(
		t,
		func(*fakePDS) http.Handler {
			return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests.Add(1)
			})
		},
		func(*httptest.Server) *http.Client { return httpx.NewPublicClient() },
	)
	defer teardown()

	env.pds.put("a", "one")
	env.notifyWrite(t)
	require.ErrorIs(t,
		env.syncer.Sync(t.Context(), env.space, member), httpx.ErrNonPublicAddress)
	require.Zero(t, requests.Load())
	require.Zero(t, env.notifier.writes)
}

// A full oplog, as pear serves: every op is listed, the ones whose version
// was since replaced without a value, and pages are followed by cursor.
func TestSyncerFollowsAFullOplog(t *testing.T) {
	env, teardown := setupSyncer(t)
	defer teardown()
	ctx := t.Context()
	env.pds.full = true

	env.pds.put("a", "one")
	env.notifyWrite(t)
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	require.Equal(t, []string{"a create one"}, env.commits(t))

	// Between two fetches: a is edited twice, b comes and goes, c is written
	// twice from nothing.
	env.pds.put("a", "one, edited")
	env.pds.put("b", "two")
	env.pds.put("a", "one, edited again")
	env.pds.put("b", "")
	env.pds.put("c", "three")
	env.pds.put("c", "three, edited")
	env.notifyWrite(t)
	require.NoError(t, env.syncer.Sync(ctx, env.space, member))
	// a's update replaces the version stored here, and c is new here.
	require.Equal(t, []string{"a update one, edited again", "c create three, edited"},
		env.commits(t))
	remote, err := env.store.GetRemoteRepo(ctx, env.space, member)
	require.NoError(t, err)
	require.False(t, remote.Behind())
	_, head := env.pds.head()
	require.Equal(t, head, remote.State.Sum())
}
