package notify

import (
	"context"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256/ES256K signing methods jwt.GetSigningMethod resolves below

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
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
// queueing a job per endpoint for a [Sender]. It satisfies the
// spaces.Notifier interface.
type Deliverer struct {
	store Store
	jobs  Jobs
	now   func() time.Time
	// queueing tracks the background inserts, for tests to wait on.
	queueing sync.WaitGroup
}

// deliveryTimeout bounds a single delivery attempt.
const deliveryTimeout = 10 * time.Second

// NewNotifier returns a Deliverer that reads registrations from store and
// queues their deliveries on jobs.
func NewNotifier(store Store, jobs Jobs) *Deliverer {
	return &Deliverer{store: store, jobs: jobs, now: time.Now}
}

// NotifyWrite tells the endpoints registered for space that repo advanced to
// rev. Delivery is queued, so it survives the originating request.
func (d *Deliverer) NotifyWrite(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	hash []byte,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	d.notifyWebhooks(
		ctx,
		space,
		spaceRev,
		repoWriteUpdate(repo, rev, hash, spaceRev, prevSpaceRev),
		false,
	)
}

// NotifySpaceDeleted tells every endpoint registered for space, lapsed ones
// included, that the space was deleted. A syncer that misses it learns of the
// deletion when authorizeSpaceSync answers SpaceDeleted.
func (d *Deliverer) NotifySpaceDeleted(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) {
	d.notifyWebhooks(ctx, space, "", spaceDeletedUpdate(), true)
}
