package notify

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256/ES256K signing methods jwt.GetSigningMethod resolves below

	"github.com/habitat-network/habitat/internal/spaceevents"
)

// Jobs inserts the jobs that deliver notifications. jobs.Queue satisfies it;
// a [Sender] must be registered on it to work them.
type Jobs interface {
	Insert(
		ctx context.Context,
		args river.JobArgs,
		opts *river.InsertOpts,
	) (*rivertype.JobInsertResult, error)
}

// Deliverer delivers com.atproto.space.notifySpaceUpdate to the endpoints
// syncers registered through com.atproto.space.authorizeSpaceSync, by
// queueing a job per endpoint for a [Sender]. It hears of changes as a
// listener of space events; see [Deliverer.Listen].
type Deliverer struct {
	store Store
	jobs  Jobs
	now   func() time.Time
}

// listenerName names the Deliverer among a topic's listeners. It is stored in
// jobs: never rename it.
const listenerName = "notify"

// deliveryTimeout bounds a single delivery attempt.
const deliveryTimeout = 10 * time.Second

// NewNotifier returns a Deliverer that reads registrations from store and
// queues their deliveries on jobs.
func NewNotifier(store Store, jobs Jobs) *Deliverer {
	return &Deliverer{store: store, jobs: jobs, now: time.Now}
}

// Listen registers d for the changes syncers follow in spaces hosted here:
// a repo advancing, a writer's removal and a space's deletion. Each runs
// after its change is committed and queues the deliveries. If queueing
// fails part-way it is tried again, so an endpoint may be sent an update
// twice; an update names its revisions, so a syncer recognises the repeat.
func (d *Deliverer) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Async(listenerName, d.recordsWritten)
	events.RemoteWriteReported.Async(listenerName, d.remoteWriteReported)
	events.WriterRemoved.Async(listenerName, d.writerRemoved)
	events.SpaceDeleted.Async(listenerName, d.spaceDeleted)
}

// recordsWritten tells the endpoints registered for the space that a repo
// kept here advanced.
func (d *Deliverer) recordsWritten(ctx context.Context, e spaceevents.RecordsWritten) error {
	if e.AuthorityElsewhere {
		// Syncers register with a space's authority, which is told of this
		// write by package repoupdate.
		return nil
	}
	return d.notifyWebhooks(
		ctx,
		e.Space,
		e.SpaceRev,
		repoWriteUpdate(e.Repo, e.Rev, e.Hash, e.SpaceRev, e.PrevSpaceRev),
		false,
	)
}

// remoteWriteReported tells the endpoints registered for the space that an
// external writer's repo advanced, the same as a write made here.
func (d *Deliverer) remoteWriteReported(
	ctx context.Context,
	e spaceevents.RemoteWriteReported,
) error {
	if !e.Advanced {
		return nil
	}
	return d.notifyWebhooks(
		ctx,
		e.Space,
		e.SpaceRev,
		repoWriteUpdate(e.Repo, e.Rev, e.Hash, e.SpaceRev, e.PrevSpaceRev),
		false,
	)
}

// spaceDeleted tells every endpoint registered for the space, lapsed ones
// included, that the space was deleted. A syncer that misses it learns of the
// deletion when authorizeSpaceSync answers SpaceDeleted.
func (d *Deliverer) spaceDeleted(ctx context.Context, e spaceevents.SpaceDeleted) error {
	return d.notifyWebhooks(ctx, e.Space, "", spaceDeletedUpdate(), true)
}
