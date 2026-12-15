// Package repoupdate tells the authority of a space that a repo this host
// keeps in it has changed. When the authority is another host, it learns of
// each write from the repo's host with com.atproto.space.notifyRepoUpdate.
// The spaces store queues a job for each such write, in the write's own
// transaction, through [Queue]; the [Sender] works those jobs.
package repoupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

const (
	method syntax.NSID = "com.atproto.space.notifyRepoUpdate"
	// maxAttempts is how many times an update is attempted before it is
	// dropped.
	maxAttempts = 8
	// backoff is the wait after the first failed attempt; each further
	// failure doubles it.
	backoff = 15 * time.Second
	// attemptTimeout bounds one delivery.
	attemptTimeout = 10 * time.Second
	// tokenTTL is how long a service-auth token lives; it is minted per attempt.
	tokenTTL = 30 * time.Second
	// maxResponse bounds the response body read from an authority.
	maxResponse = 8 << 10
)

// Args is the job that tells a space's authority that repo reached rev in
// space. Every write queues one, so a job whose rev is no longer the repo's
// head has been superseded and does nothing: the newer write's job sends the
// newer head.
type Args struct {
	Space habitat_syntax.SpaceURI `json:"space"`
	Repo  syntax.DID              `json:"repo"`
	Rev   syntax.TID              `json:"rev"`
}

// Kind implements [river.JobArgs].
func (Args) Kind() string { return "notify_repo_update" }

// InsertOpts implements [river.JobArgsWithInsertOpts].
func (Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: maxAttempts}
}

// Queue queues repo updates as jobs on a [jobs.Queue]. It hears of writes as
// a listener of space events; see [Queue.Listen].
type Queue struct {
	jobs *jobs.Queue
}

// NewQueue returns a Queue inserting into q, which must have a [Sender]
// registered with jobs.AddWorker before anything is queued.
func NewQueue(q *jobs.Queue) *Queue { return &Queue{jobs: q} }

// Listen registers q for writes to repos kept here in spaces hosted
// elsewhere: after each is committed, q queues telling the space's authority.
// The event is in the write's transaction, so a committed write is never left
// unannounced and a rolled back one is never announced. If the event is
// dispatched twice the authority is told twice, which it ignores: the second
// names a head it already has.
func (q *Queue) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Async(func(ctx context.Context, e spaceevents.RecordsWritten) error {
		if !e.AuthorityElsewhere {
			return nil
		}
		_, err := q.jobs.Insert(ctx, Args{Space: e.Space, Repo: e.Repo, Rev: e.Rev}, nil)
		return err
	})
}

// Heads reads a repo's current head. spaces.Store satisfies it.
type Heads interface {
	// RepoHead returns the repo's head revision and commit digest; found is
	// false if the repo has never been written in the space.
	RepoHead(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (rev string, sum []byte, found bool, err error)
}

// Keys resolves the signing key of an account hosted here. hive.Hive satisfies
// it, returning [identity.ErrDIDNotFound] for any other account.
type Keys interface {
	PrivateKeyForDID(ctx context.Context, did syntax.DID) (atcrypto.PrivateKey, error)
}

// Sender is the River worker that delivers repo updates to the authorities
// of their spaces.
type Sender struct {
	river.WorkerDefaults[Args]

	heads Heads
	dir   identity.Directory
	keys  Keys
	httpc *http.Client
}

// New creates a Sender. heads reads the head it sends, dir resolves a space
// authority to its PDS, which is its space host, and httpc makes the calls:
// it should refuse non-public addresses, as [httpx.NewPublicClient] does,
// since an authority's endpoint comes from its DID document.
func New(heads Heads, dir identity.Directory, keys Keys, httpc *http.Client) *Sender {
	// An authority's host must answer the call itself.
	client := *httpc
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Sender{heads: heads, dir: dir, keys: keys, httpc: &client}
}

// NextRetry implements [river.Worker]: a retry waits 15 seconds, doubling
// with each further failure.
func (s *Sender) NextRetry(job *river.Job[Args]) time.Time {
	return time.Now().Add(backoff << max(0, job.Attempt-1))
}

// Timeout implements [river.Worker].
func (s *Sender) Timeout(*river.Job[Args]) time.Duration { return attemptTimeout }

// Work implements [river.Worker]: it sends the repo's head to the space's
// authority, unless a newer write has superseded the job. A failure that may
// pass is retried; any other is final.
func (s *Sender) Work(ctx context.Context, job *river.Job[Args]) error {
	rev, sum, found, err := s.heads.RepoHead(ctx, job.Args.Space, job.Args.Repo)
	if err != nil {
		return err
	}
	if !found || rev != job.Args.Rev.String() {
		return nil
	}
	retry, err := s.send(ctx, job.Args, sum)
	if err != nil && !retry {
		return river.JobCancel(err)
	}
	return err
}

// send makes one delivery attempt of the head data for update. The error
// says why an attempt that didn't deliver didn't, and retry whether another
// attempt could.
func (s *Sender) send(ctx context.Context, update Args, data []byte) (retry bool, err error) {
	// Only a repo hosted here can be signed for.
	key, err := s.keys.PrivateKeyForDID(ctx, update.Repo)
	if errors.Is(err, identity.ErrDIDNotFound) {
		return false, fmt.Errorf("no key for %s: %w", update.Repo, err)
	} else if err != nil {
		return true, fmt.Errorf("key for %s: %w", update.Repo, err)
	}

	authority := update.Space.SpaceAuthority()
	ident, err := s.dir.LookupDID(ctx, authority)
	if errors.Is(err, identity.ErrDIDNotFound) {
		return false, fmt.Errorf("resolve %s: %w", authority, err)
	} else if err != nil {
		return true, fmt.Errorf("resolve %s: %w", authority, err)
	}
	endpoint, err := url.Parse(ident.PDSEndpoint())
	if err != nil || endpoint.Host == "" {
		return false, fmt.Errorf("%s has no usable PDS", authority)
	}

	body, err := json.Marshal(comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
		Space:   update.Space.AtSpace().String(),
		Repo:    update.Repo.String(),
		RepoRev: update.Rev.String(),
		Data:    atdata.Bytes(data),
	})
	if err != nil {
		return false, err
	}
	token, err := utils.ServiceAuthToken(
		key, update.Repo, authority.String()+"#atproto_pds", new(method), new(tokenTTL),
	)
	if err != nil {
		return false, fmt.Errorf("sign service auth: %w", err)
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, endpoint.JoinPath("xrpc", method.String()).String(),
		bytes.NewReader(body),
	)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpc.Do(req)
	if errors.Is(err, httpx.ErrNonPublicAddress) {
		return false, err
	} else if err != nil {
		// The authority may have taken the update before the response was lost,
		// and a repeat is harmless: it ignores a revision it already has.
		return true, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	var xrpcErr struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(respBody, &xrpcErr)
	return outcomeOf(resp.StatusCode, xrpcErr.Error)
}

// errSpaceNotFound is the XRPC error an authority answers for a space it
// doesn't have.
const errSpaceNotFound = "SpaceNotFound"

// outcomeOf classifies the authority's HTTP status and XRPC error name:
// transient ones are tried again, and any other refusal is final, since
// sending the same update again can't change it. A space the authority
// doesn't have yet is transient too: an org.atgrp inbox is created when its
// member first signs in, which can be after a group writes an invite into it.
func outcomeOf(status int, xrpcError string) (retry bool, err error) {
	switch {
	case status >= 200 && status < 300:
		return false, nil
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests,
		status >= 500:
		return true, fmt.Errorf("authority answered %d", status)
	case status == http.StatusBadRequest && xrpcError == errSpaceNotFound:
		return true, fmt.Errorf("authority has no such space yet")
	default:
		return false, fmt.Errorf("authority answered %d", status)
	}
}
