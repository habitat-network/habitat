package search

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The search jobs. Their kinds and JSON fields are stored in job rows, so
// fields are added, never renamed. None is unique: River counts a running job
// as a duplicate, which would drop a change that lands while one runs.
type (
	// IndexRepoArgs indexes a repo in a space up to at least Rev.
	IndexRepoArgs struct {
		Space habitat_syntax.SpaceURI `json:"space"`
		Repo  syntax.DID              `json:"repo"`
		Rev   syntax.TID              `json:"rev"`
	}
	// RefreshAccessArgs sets the audience of a space and of the spaces whose
	// access follows it.
	RefreshAccessArgs struct {
		Space habitat_syntax.SpaceURI `json:"space"`
	}
	// PurgeSpaceArgs removes a deleted space from the index.
	PurgeSpaceArgs struct {
		Space habitat_syntax.SpaceURI `json:"space"`
	}
)

// Kind implements river.JobArgs.
func (IndexRepoArgs) Kind() string { return "search_index_repo" }

// Kind implements river.JobArgs.
func (RefreshAccessArgs) Kind() string { return "search_refresh_access" }

// Kind implements river.JobArgs.
func (PurgeSpaceArgs) Kind() string { return "search_purge_space" }

// listenerName is what the search listeners' retries are stored under.
const listenerName = "search"

// Queue inserts the search jobs for the space events that change what the
// index should hold.
type Queue struct {
	jobs *jobs.Queue
}

// NewQueue returns a Queue inserting into q.
func NewQueue(q *jobs.Queue) *Queue {
	return &Queue{jobs: q}
}

// Listen registers asynchronous listeners on events that insert the search
// jobs: IndexRepo for each repo revision written here or synced from another
// server, PurgeSpace for a space deleted, and RefreshAccess for a change in
// who may reach a space. They run after the change commits, from its
// dispatch job.
func (q *Queue) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Async(listenerName,
		func(ctx context.Context, e spaceevents.RecordsWritten) error {
			return q.insert(ctx, IndexRepoArgs{Space: e.Space, Repo: e.Repo, Rev: e.Rev})
		})
	events.RemoteRecordsSynced.Async(listenerName,
		func(ctx context.Context, e spaceevents.RemoteRecordsSynced) error {
			return q.insert(ctx, IndexRepoArgs{Space: e.Space, Repo: e.Repo, Rev: e.Rev})
		})
	events.SpaceDeleted.Async(listenerName,
		func(ctx context.Context, e spaceevents.SpaceDeleted) error {
			return q.insert(ctx, PurgeSpaceArgs{Space: e.Space})
		})
	events.AccessChanged.Async(listenerName,
		func(ctx context.Context, e spaceevents.AccessChanged) error {
			return q.insert(ctx, RefreshAccessArgs{Space: e.Space})
		})
}

func (q *Queue) insert(ctx context.Context, args river.JobArgs) error {
	_, err := q.jobs.Insert(ctx, args, nil)
	return err
}

// AddWorkers registers on q a worker for each search job, doing its work with
// x.
func AddWorkers(q *jobs.Queue, x *Indexer) {
	jobs.AddWorker(
		q,
		&worker[IndexRepoArgs]{work: func(ctx context.Context, a IndexRepoArgs) error {
			return x.IndexRepo(ctx, a.Space, a.Repo, a.Rev)
		}},
	)
	jobs.AddWorker(q, &worker[RefreshAccessArgs]{
		work: func(ctx context.Context, a RefreshAccessArgs) error {
			return x.RefreshAccess(ctx, a.Space)
		},
	})
	jobs.AddWorker(
		q,
		&worker[PurgeSpaceArgs]{work: func(ctx context.Context, a PurgeSpaceArgs) error {
			return x.PurgeSpace(ctx, a.Space)
		}},
	)
}

// worker runs one kind of search job, counting the jobs River gives up on.
type worker[T river.JobArgs] struct {
	river.WorkerDefaults[T]
	work func(ctx context.Context, args T) error
}

// Work implements river.Worker.
func (w *worker[T]) Work(ctx context.Context, job *river.Job[T]) error {
	err := w.work(ctx, job.Args)
	if err != nil && job.Attempt >= job.MaxAttempts {
		getMetrics().jobsDiscarded.Add(ctx, 1,
			metric.WithAttributes(jobKindKey.String(job.Kind)))
	}
	return err
}
