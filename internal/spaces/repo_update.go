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

// RemoteSyncQueue queues a fetch of an external writer's records: a repo in
// a space this host is authority for, kept on the writer's own PDS. The
// [Store] queues one in the transaction that records the writer's new rev
// ([Store.RegisterRemoteWrite], [Store.ImportWriters]), so a committed rev is
// never left unfetched: if the job can't be queued, the notification fails
// and the writer's PDS retries it. package remotesync implements it.
type RemoteSyncQueue interface {
	// QueueRemoteSync queues the fetch in tx.
	QueueRemoteSync(
		ctx context.Context,
		tx *gorm.DB,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) error
}

// noRemoteSyncs is the [RemoteSyncQueue] of a store given none: it fetches
// nothing.
type noRemoteSyncs struct{}

func (noRemoteSyncs) QueueRemoteSync(
	context.Context, *gorm.DB, habitat_syntax.SpaceURI, syntax.DID,
) error {
	return nil
}
