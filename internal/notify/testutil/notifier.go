package testutil

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestNotifier records what a syncer registered for a space would be told:
// repos advancing, writers removed and spaces deleted. Register it with
// [TestNotifier.Listen].
type TestNotifier struct {
	Writes  []writeCall
	Deleted []habitat_syntax.SpaceURI
	// Removed records the repos removed from spaces, in order.
	Removed []removeCall
}

type removeCall struct {
	Space        habitat_syntax.SpaceURI
	Repo         syntax.DID
	SpaceRev     syntax.TID
	PrevSpaceRev syntax.TID
}

type writeCall struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Rev   syntax.TID
	Hash  []byte

	SpaceRev     syntax.TID
	PrevSpaceRev syntax.TID
}

// Listen registers n on events. It listens synchronously, so a test needs no
// job queue and reads what was recorded as soon as the store call returns;
// what it records includes changes whose transaction later rolls back.
func (n *TestNotifier) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.RecordsWritten) error {
			if e.AuthorityElsewhere {
				return nil
			}
			n.Writes = append(n.Writes, writeCall{
				Space: e.Space, Repo: e.Repo, Rev: e.Rev, Hash: e.Hash,
				SpaceRev: e.SpaceRev, PrevSpaceRev: e.PrevSpaceRev,
			})
			return nil
		})
	events.RemoteWriteReported.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.RemoteWriteReported) error {
			if !e.Advanced {
				return nil
			}
			n.Writes = append(n.Writes, writeCall{
				Space: e.Space, Repo: e.Repo, Rev: e.Rev, Hash: e.Hash,
				SpaceRev: e.SpaceRev, PrevSpaceRev: e.PrevSpaceRev,
			})
			return nil
		})
	events.SpaceDeleted.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.SpaceDeleted) error {
			n.Deleted = append(n.Deleted, e.Space)
			return nil
		})
	events.WriterRemoved.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.WriterRemoved) error {
			n.Removed = append(n.Removed, removeCall{
				Space: e.Space, Repo: e.Repo, SpaceRev: e.SpaceRev, PrevSpaceRev: e.PrevSpaceRev,
			})
			return nil
		})
}
