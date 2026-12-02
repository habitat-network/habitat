package notify

import (
	"context"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	_ "github.com/bluesky-social/indigo/atproto/auth" // registers the ES256/ES256K signing methods jwt.GetSigningMethod resolves below

	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Deliverer delivers com.atproto.space.notifySpaceUpdate to the endpoints
// syncers registered through com.atproto.space.authorizeSpaceSync. It
// satisfies the spaces.Notifier interface.
type Deliverer struct {
	store Store
	now   func() time.Time
	// webhookClient delivers notifySpaceUpdate to the registered endpoints;
	// see [Deliverer.WithWebhookClient].
	webhookClient *http.Client
}

// deliveryTimeout bounds a single delivery attempt.
const deliveryTimeout = 10 * time.Second

func NewNotifier(store Store) *Deliverer {
	return &Deliverer{store: store, now: time.Now, webhookClient: httpx.NewPublicClient()}
}

// NotifyWrite tells the endpoints registered for space that repo advanced to
// rev, in the background and best-effort. Delivery is decoupled from ctx's
// cancellation so it survives the originating request.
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
// included, that the space was deleted. Delivery is best-effort: a syncer that
// misses it learns of the deletion when authorizeSpaceSync answers
// SpaceDeleted.
func (d *Deliverer) NotifySpaceDeleted(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) {
	d.notifyWebhooks(ctx, space, "", spaceDeletedUpdate(), true)
}
