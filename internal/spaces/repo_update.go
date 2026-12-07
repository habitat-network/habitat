package spaces

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// RepoUpdateQueue queues com.atproto.space.notifyRepoUpdate for a repo kept
// here in a space hosted elsewhere, so the space's authority learns the repo
// advanced. The [Store] queues one in the transaction of each such write, so
// a committed write is never left unannounced and a rolled back one is never
// announced. package repoupdate implements it.
type RepoUpdateQueue interface {
	// QueueRepoUpdate queues the update in tx. rev is the repo's head after
	// the write.
	QueueRepoUpdate(
		ctx context.Context,
		tx *gorm.DB,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		rev syntax.TID,
	) error
}

// noRepoUpdates is the [RepoUpdateQueue] of a store given none: it drops
// every update.
type noRepoUpdates struct{}

func (noRepoUpdates) QueueRepoUpdate(
	context.Context, *gorm.DB, habitat_syntax.SpaceURI, syntax.DID, syntax.TID,
) error {
	return nil
}
