// Package remotesync fetches the records of a space's external writers onto
// the space host. An external writer is a member whose records live on its
// own PDS rather than on this host (a Remote repo in package spaces): its PDS
// only tells the space host, through notifyWrite, that it advanced. To carry
// those records in the space's event log (network.habitat.space.subscribe),
// the space host pulls them itself.
//
// The space host is the space's authority, so it needs no one's delegation to
// read the space: it mints its own space credential, signed with the space
// owner's #atproto key and bound to a P-256 key the [Syncer] holds, and reads
// the writer's ops from its PDS with com.atproto.space.listRepoOps, like any
// other syncer. Each page asks for a MAC keyed to the writer's #atproto_kem
// key, and the ops are folded into the writer's LtHash, which must match the
// MAC-authenticated commit at the head of the oplog before any of them is
// stored.
//
// The oplog may be compacted (pear's keeps only each record's latest op), so
// it can't be replayed from its start. A writer fetched for the first time,
// or whose ops don't add up, is instead read whole with
// com.atproto.space.getRepo, and followed through its oplog from there.
package remotesync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpsig"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
	"github.com/habitat-network/habitat/internal/utils"
)

var tracer = otel.Tracer("github.com/habitat-network/habitat/internal/remotesync")

// Store is the part of [spaces.Store] the [Syncer] keeps external writers'
// records in.
type Store interface {
	GetRemoteRepo(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (spaces.RemoteRepo, error)
	ListRemoteReposBehind(ctx context.Context) ([]spaces.RemoteRepo, error)
	ApplyRemoteSync(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		sync spaces.RemoteSync,
	) error
}

// OwnerKeys resolves the private key of a space owner hosted here, which
// signs the owner's space credentials. hive.Hive satisfies it.
type OwnerKeys interface {
	PrivateKeyForDID(ctx context.Context, did syntax.DID) (atcrypto.PrivateKey, error)
}

// ErrInvalidOps is returned by [Syncer.Sync] when a writer's ops, or the repo
// read whole, don't match the commit its PDS authenticated.
var ErrInvalidOps = errors.New("remote ops do not match the repo's commit")

const (
	// DefaultSweepInterval is how often the sweep job looks for writers that
	// are behind, such as those whose fetches kept failing or whose
	// notifyWrite came in while pear was down.
	DefaultSweepInterval = 5 * time.Minute
	// maxSyncAttempts is how many times a writer's fetch is attempted before
	// it is left to the next sweep.
	maxSyncAttempts = 8
	// pageSize is how many ops one listRepoOps page asks for.
	pageSize = 500
	// maxOps bounds how many ops one sync fetches before it stores any, since
	// none is stored until the whole run is verified against the commit.
	maxOps      = 100_000
	listRepoOps = "com.atproto.space.listRepoOps"
	getRepo     = "com.atproto.space.getRepo"
)

// SyncArgs is the job that fetches one external writer's records into one
// space. Every notifyWrite queues one, after the write it reports is
// registered, so the job sees it. Jobs for the same writer take turns (see
// [Syncer.Work]), and one that finds the writer caught up does nothing.
//
// They aren't River unique jobs: River's uniqueness also covers a running
// job, so a notifyWrite arriving as a fetch finishes would be dropped.
type SyncArgs struct {
	Space habitat_syntax.SpaceURI `json:"space"`
	Repo  syntax.DID              `json:"repo"`
}

// Kind implements [river.JobArgs].
func (SyncArgs) Kind() string { return "remote_sync" }

// InsertOpts implements [river.JobArgsWithInsertOpts].
func (SyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: maxSyncAttempts}
}

// SweepArgs is the periodic job that queues a [SyncArgs] for every writer
// that is behind.
type SweepArgs struct{}

// Kind implements [river.JobArgs].
func (SweepArgs) Kind() string { return "remote_sync_sweep" }

// Jobs inserts sync jobs. jobs.Queue satisfies it.
type Jobs interface {
	Insert(
		ctx context.Context,
		args river.JobArgs,
		opts *river.InsertOpts,
	) (*rivertype.JobInsertResult, error)
}

// Syncer fetches external writers' records. It is the River worker for
// [SyncArgs]; [Register] sets it up on a queue.
type Syncer struct {
	river.WorkerDefaults[SyncArgs]

	store    Store
	dir      identity.Directory
	keys     OwnerKeys
	hostKey  atcrypto.PrivateKey
	httpc    *http.Client
	notifier spaces.Notifier
	jobs     Jobs
	// bindKey is the P-256 key the syncer's space credentials are bound to
	// (cnf.kid): every request presenting one is signed with it.
	bindKey *atcrypto.PrivateKeyP256
	// fetching holds a lock per writer, so its jobs take turns: two fetches
	// from the same position would store its ops twice. pear runs as a
	// single process, so an in-process lock is enough.
	fetching *keyedMutex
}

// writerKey names one external writer of one space.
type writerKey struct {
	space habitat_syntax.SpaceURI
	repo  syntax.DID
}

// keyedMutex is a mutex per writer, dropped once nobody holds or waits on it.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[writerKey]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key writerKey) func() {
	k.mu.Lock()
	l, ok := k.locks[key]
	if !ok {
		l = &keyedLock{}
		k.locks[key] = l
	}
	l.refs++
	k.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}

// New returns a Syncer storing into store. It resolves writers' PDSes and
// keys with dir, signs space credentials with the owner's key from keys, or
// with hostKey for spaces the host itself owns (as authorizeSpaceSync does),
// tells notifier of every write it stores, so subscribe streams wake, and
// queues its fetches on jobs.
func New(
	store Store,
	dir identity.Directory,
	keys OwnerKeys,
	hostKey atcrypto.PrivateKey,
	httpc *http.Client,
	notifier spaces.Notifier,
	jobs Jobs,
) (*Syncer, error) {
	bindKey, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		return nil, fmt.Errorf("generate credential key: %w", err)
	}
	return &Syncer{
		store:    store,
		dir:      dir,
		keys:     keys,
		hostKey:  hostKey,
		httpc:    httpc,
		notifier: notifier,
		jobs:     jobs,
		bindKey:  bindKey,
		fetching: &keyedMutex{locks: map[writerKey]*keyedLock{}},
	}, nil
}

// Register adds s's workers to q and schedules the sweep every interval,
// starting when q starts.
func Register(q *jobs.Queue, s *Syncer, interval time.Duration) {
	jobs.AddWorker(q, s)
	jobs.AddWorker(q, &sweeper{store: s.store, jobs: s.jobs})
	jobs.AddPeriodic(q, interval, SweepArgs{})
}

// Queue asks for repo's records in space to be fetched.
func (s *Syncer) Queue(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	_, err := s.jobs.Insert(ctx, SyncArgs{Space: space, Repo: repo}, nil)
	return err
}

// Work implements [river.Worker]: it fetches the writer, after any other
// job fetching it. A failed fetch is retried with backoff.
func (s *Syncer) Work(ctx context.Context, job *river.Job[SyncArgs]) error {
	unlock := s.fetching.lock(writerKey{space: job.Args.Space, repo: job.Args.Repo})
	defer unlock()
	return s.Sync(ctx, job.Args.Space, job.Args.Repo)
}

// sweeper is the River worker for [SweepArgs].
type sweeper struct {
	river.WorkerDefaults[SweepArgs]

	store Store
	jobs  Jobs
}

// Work implements [river.Worker]: it queues every writer that is behind.
func (w *sweeper) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	repos, err := w.store.ListRemoteReposBehind(ctx)
	if err != nil {
		return fmt.Errorf("list writers behind: %w", err)
	}
	for _, r := range repos {
		if _, err := w.jobs.Insert(ctx, SyncArgs{Space: r.Space, Repo: r.Repo}, nil); err != nil {
			return fmt.Errorf("queue %s in %s: %w", r.Repo, r.Space, err)
		}
	}
	return nil
}

// Sync fetches the ops repo has written to space since it was last fetched,
// verifies them against the commit its PDS authenticates, and stores them. A
// repo that is up to date, or isn't an external writer of space, is left
// alone.
func (s *Syncer) Sync(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) (err error) {
	ctx, span := tracer.Start(ctx, "remotesync.Sync", trace.WithAttributes(
		telemetry.Space(space),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	remote, err := s.store.GetRemoteRepo(ctx, space, repo)
	if errors.Is(err, spaces.ErrRepoNotRemote) {
		return nil
	} else if err != nil {
		return err
	}
	if !remote.Behind() {
		return nil
	}
	reader, err := s.reader(ctx, space, repo)
	if err != nil {
		return err
	}

	var result spaces.RemoteSync
	if remote.SyncedRev == "" {
		// Nothing to fetch from: the oplog may not reach back to the
		// repo's first write, so read the repo whole.
		result, err = reader.getRepo(ctx)
	} else {
		result, err = reader.fetch(ctx, remote.SyncedRev, remote.State)
		if errors.Is(err, errRevNotFound) || errors.Is(err, ErrInvalidOps) {
			// The stored position doesn't lead to the repo's head: read
			// the repo whole.
			span.AddEvent(
				"rebuild",
				trace.WithAttributes(attribute.String("habitat.cause", err.Error())),
			)
			result, err = reader.getRepo(ctx)
		}
	}
	if err != nil {
		return err
	}
	if result.Rev == "" {
		// An empty repo: nothing to store.
		return nil
	}
	span.SetAttributes(attribute.Int("habitat.ops", len(result.Ops)))
	if err := s.store.ApplyRemoteSync(ctx, space, repo, result); err != nil {
		return err
	}
	s.notifier.NotifyWrite(ctx, space, repo, result.Rev, result.State.Sum(), "", "")
	return nil
}

// reader prepares the requests for repo's ops in space: its PDS, its KEM
// key, and a fresh space credential.
func (s *Syncer) reader(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) (*repoReader, error) {
	ident, err := s.dir.LookupDID(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", repo, err)
	}
	pds := ident.PDSEndpoint()
	if pds == "" {
		return nil, fmt.Errorf("%s has no PDS", repo)
	}
	// The writer's PDS keys MACs with the writer's own KEM key.
	kem, err := ident.GetPublicKey(spacecommit.KEMFragment)
	if err != nil {
		return nil, fmt.Errorf("%s kem key: %w", repo, err)
	}
	ownerKey, err := s.keys.PrivateKeyForDID(ctx, space.SpaceAuthority())
	if errors.Is(err, identity.ErrDIDNotFound) {
		// Spaces owned by the pear host itself are signed with the host key.
		ownerKey = s.hostKey
	} else if err != nil {
		return nil, fmt.Errorf("space owner key: %w", err)
	}
	bindPub, err := s.bindKey.PublicKey()
	if err != nil {
		return nil, err
	}
	credential, err := utils.SpaceCredential(
		ownerKey, space, utils.WithConfirmationKey(bindPub.DIDKey()),
	)
	if err != nil {
		return nil, fmt.Errorf("mint space credential: %w", err)
	}
	return &repoReader{
		httpc:      s.httpc,
		pds:        pds,
		space:      space,
		repo:       repo,
		kem:        kem,
		credential: credential,
		bindKey:    s.bindKey,
	}, nil
}

// errRevNotFound is a listRepoOps RevNotFound: since is past the repo's
// head, so the stored position is no good.
var errRevNotFound = errors.New("since revision is ahead of the repo head")

// repoReader reads one writer's ops from its PDS.
type repoReader struct {
	httpc      *http.Client
	pds        string
	space      habitat_syntax.SpaceURI
	repo       syntax.DID
	kem        atcrypto.PublicKey
	credential string
	bindKey    *atcrypto.PrivateKeyP256
}

// fetch reads every op after since, folding them into state, and returns
// them once the folded state matches the repo's authenticated commit. Each
// op's prev is the version it replaced, which state holds only if it is the
// repo's state at since: a compacted oplog read from further back doesn't
// add up.
func (r *repoReader) fetch(
	ctx context.Context,
	since syntax.TID,
	state spacecommit.LtHash,
) (spaces.RemoteSync, error) {
	result := spaces.RemoteSync{Rev: since, State: state}
	var head *spacecommit.Commit
	for {
		page, commit, err := r.listRepoOps(ctx, result.Rev)
		if err != nil {
			return spaces.RemoteSync{}, err
		}
		for _, entry := range page.Ops {
			op, err := remoteOp(entry)
			if err != nil {
				return spaces.RemoteSync{}, err
			}
			if op.Prev != "" {
				result.State.Remove(spacecommit.RecordElement(op.Collection, op.Rkey, op.Prev))
			}
			if op.Cid != "" {
				result.State.Add(spacecommit.RecordElement(op.Collection, op.Rkey, op.Cid))
			}
			result.Ops = append(result.Ops, op)
			result.Rev = op.Rev
		}
		if len(result.Ops) > maxOps {
			return spaces.RemoteSync{}, fmt.Errorf("more than %d ops to fetch", maxOps)
		}
		if commit != nil {
			head = commit
		}
		if page.Cursor == "" || len(page.Ops) == 0 {
			break
		}
	}
	if head == nil {
		// The oplog's head was never reached: the repo has no commit yet.
		return result, nil
	}
	if !head.Matches(&result.State) {
		return spaces.RemoteSync{}, ErrInvalidOps
	}
	if rev, err := syntax.ParseTID(head.Rev); err == nil && rev > result.Rev {
		result.Rev = rev
	}
	return result, nil
}

// listRepoOps reads one page of ops after since, returning the commit when
// the page reaches the oplog's head, authenticated by the page's MAC.
func (r *repoReader) listRepoOps(
	ctx context.Context,
	since syntax.TID,
) (comatproto.ComAtprotoSpaceListRepoOpsOutput, *spacecommit.Commit, error) {
	var out comatproto.ComAtprotoSpaceListRepoOpsOutput
	q := url.Values{"limit": {strconv.Itoa(pageSize)}}
	if since != "" {
		q.Set("since", since.String())
	}
	resp, keyShare, secret, err := r.do(ctx, listRepoOps, q, "application/json")
	if err != nil {
		return out, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, nil, fmt.Errorf("decode list repo ops: %w", err)
	}
	commit := spacecommit.FromXRPC(out.Commit)
	if err := commit.Verify(r.space, r.repo, resp.Header, keyShare, secret); err != nil {
		return out, nil, err
	}
	return out, &commit, nil
}

// getRepo reads the whole repo, as a STAR archive whose records must match
// its MAC-authenticated commit, and returns it as a rebuild at the commit:
// every record the repo holds, so any other stored record is deleted.
func (r *repoReader) getRepo(ctx context.Context) (spaces.RemoteSync, error) {
	resp, keyShare, secret, err := r.do(ctx, getRepo, url.Values{}, "application/vnd.dasl.star")
	if err != nil {
		return spaces.RemoteSync{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	archive, err := spaces.ReadRepoStar(resp.Body)
	if errors.Is(err, spaces.ErrInvalidRepoArchive) {
		return spaces.RemoteSync{}, fmt.Errorf("%w: %w", ErrInvalidOps, err)
	} else if err != nil {
		return spaces.RemoteSync{}, fmt.Errorf("read repo: %w", err)
	}
	if err := archive.Commit.Verify(r.space, r.repo, resp.Header, keyShare, secret); err != nil {
		return spaces.RemoteSync{}, err
	}
	rev, err := syntax.ParseTID(archive.Commit.Rev)
	if err != nil {
		return spaces.RemoteSync{}, fmt.Errorf("commit rev %q: %w", archive.Commit.Rev, err)
	}
	result := spaces.RemoteSync{Rev: rev, Rebuild: true}
	for _, rec := range archive.Records {
		result.State.Add(spacecommit.RecordElement(rec.Collection, rec.Rkey, rec.Cid.String()))
		result.Ops = append(result.Ops, spaces.RemoteOp{
			Rev:        rev,
			Collection: rec.Collection,
			Rkey:       rec.Rkey,
			Cid:        rec.Cid.String(),
			Value:      rec.Value.CBOR(),
		})
	}
	return result, nil
}

// do sends a GET for one of the repo's sync methods, with q's parameters,
// presenting the space credential and asking for the response's commit to
// be MACed. It returns the OK response, with the key share and secret its
// MAC is checked with.
func (r *repoReader) do(
	ctx context.Context,
	method string,
	q url.Values,
	accept string,
) (*http.Response, string, []byte, error) {
	keyShare, secret, err := spacecommit.Encapsulate(r.kem)
	if err != nil {
		return nil, "", nil, fmt.Errorf("encapsulate: %w", err)
	}
	// Alpha PDSes require the at:space/ form.
	q.Set("space", r.space.AtSpace().String())
	q.Set("repo", r.repo.String())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		r.pds+"/xrpc/"+method+"?"+q.Encode(), http.NoBody)
	if err != nil {
		return nil, "", nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", httpsig.CredentialScheme+" "+r.credential)
	// Repo methods are presented to the repo they name.
	req.Header.Set(httpsig.AudienceHeader, r.repo.String())
	req.Header.Set(spacecommit.AcceptSignatureHeader,
		spacecommit.FormatMACRequest(spacecommit.CommitMACType, keyShare))
	if err := httpsig.Sign(req, r.bindKey, "authorization", "atproto-space-audience"); err != nil {
		return nil, "", nil, fmt.Errorf("sign request: %w", err)
	}
	resp, err := r.httpc.Do(req)
	if err != nil {
		return nil, "", nil, fmt.Errorf("%s: %w", method, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		if body.Error == "RevNotFound" {
			return nil, "", nil, errRevNotFound
		}
		return nil, "", nil, fmt.Errorf("%s: %s: %s %s",
			method, resp.Status, body.Error, body.Message)
	}
	return resp, keyShare, secret, nil
}

// remoteOp parses one listRepoOps entry, checking that a record's value is
// the one its CID names, since only the CIDs are covered by the commit.
func remoteOp(entry comatproto.ComAtprotoSpaceListRepoOpsOpEntry) (spaces.RemoteOp, error) {
	rev, err := syntax.ParseTID(entry.Rev)
	if err != nil {
		return spaces.RemoteOp{}, fmt.Errorf("op rev %q: %w", entry.Rev, err)
	}
	collection, err := syntax.ParseNSID(entry.Collection)
	if err != nil {
		return spaces.RemoteOp{}, fmt.Errorf("op collection %q: %w", entry.Collection, err)
	}
	rkey, err := syntax.ParseRecordKey(entry.Rkey)
	if err != nil {
		return spaces.RemoteOp{}, fmt.Errorf("op rkey %q: %w", entry.Rkey, err)
	}
	op := spaces.RemoteOp{
		Rev:        rev,
		Collection: collection,
		Rkey:       rkey,
	}
	// cid is null for a delete, and prev for a create.
	if entry.Prev != nil {
		op.Prev = *entry.Prev
	}
	if entry.Cid == nil || *entry.Cid == "" {
		return op, nil
	}
	if entry.Value == nil {
		return spaces.RemoteOp{}, fmt.Errorf("op %s/%s has no value", collection, rkey)
	}
	raw, err := json.Marshal(entry.Value)
	if err != nil {
		return spaces.RemoteOp{}, err
	}
	data, err := atdata.UnmarshalJSON(raw)
	if err != nil {
		return spaces.RemoteOp{}, fmt.Errorf("op %s/%s value: %w", collection, rkey, err)
	}
	encoded, err := atdata.MarshalCBOR(data)
	if err != nil {
		return spaces.RemoteOp{}, fmt.Errorf("op %s/%s value: %w", collection, rkey, err)
	}
	sum, err := cid.NewPrefixV1(cid.DagCBOR, multihash.SHA2_256).Sum(encoded)
	if err != nil {
		return spaces.RemoteOp{}, err
	}
	op.Cid = *entry.Cid
	if sum.String() != op.Cid {
		return spaces.RemoteOp{}, fmt.Errorf("%w: op %s/%s value doesn't match its cid",
			ErrInvalidOps, collection, rkey)
	}
	op.Value = encoded
	return op, nil
}
