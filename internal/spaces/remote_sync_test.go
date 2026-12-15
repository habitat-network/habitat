package spaces_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func TestRegisterRemoteWriteQueuesRemoteSync(t *testing.T) {
	ctx := t.Context()
	log := &spaces_testutil.RemoteSyncLog{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(log.Listen))
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "external", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	external := syntax.DID("did:plc:external")
	clock := syntax.NewTIDClock(0)
	rev1, rev2 := clock.Next(), clock.Next()

	require.NoError(t, s.RegisterRemoteWrite(ctx, space, external, rev2, []byte("digest")))
	// A notification the writer's PDS retries, or one that arrives late, is
	// stale, but still queues a fetch, in case an earlier one gave up.
	require.NoError(t, s.RegisterRemoteWrite(ctx, space, external, rev2, []byte("digest")))
	require.NoError(t, s.RegisterRemoteWrite(ctx, space, external, rev1, []byte("digest")))

	want := spaces_testutil.RemoteSync{Space: space, Repo: external}
	require.Equal(t, []spaces_testutil.RemoteSync{want, want, want}, log.Syncs())
	remote, err := s.GetRemoteRepo(ctx, space, external)
	require.NoError(t, err)
	require.Equal(t, rev2, remote.ReportedRev, "a stale rev doesn't roll the writer back")
}

// failingRemoteSyncs fails every report of an external writer's head inside
// the report's transaction, as happens when its event can't be dispatched.
func failingRemoteSyncs(events *spaceevents.Dispatcher) {
	events.RemoteWriteReported.Sync(
		func(context.Context, *gorm.DB, spaceevents.RemoteWriteReported) error {
			return errors.New("queue is down")
		})
}

func TestRegisterRemoteWriteFailsWithoutRemoteSync(t *testing.T) {
	ctx := t.Context()
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(failingRemoteSyncs))
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "external", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	external := syntax.DID("did:plc:external")

	// The notification fails, so the writer's PDS retries it, and nothing
	// is recorded that no fetch would follow.
	err = s.RegisterRemoteWrite(ctx, space, external, syntax.NewTIDClock(0).Next(), []byte("d"))
	require.Error(t, err)
	_, err = s.GetRemoteRepo(ctx, space, external)
	require.ErrorIs(t, err, spaces.ErrRepoNotRemote)
}

func TestImportWritersQueuesRemoteSync(t *testing.T) {
	ctx := t.Context()
	log := &spaces_testutil.RemoteSyncLog{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(log.Listen))
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "migrated", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	// A writer already tracked here is left as it is.
	putNote(t, s, space, alice, noteCollection, "a", "local")

	clock := syntax.NewTIDClock(0)
	require.NoError(t, s.ImportWriters(ctx, space, []spaces.MetaWriter{
		{DID: alice, RepoRev: clock.Next(), Data: []byte("a"), SpaceRev: clock.Next()},
		{DID: "did:plc:external", RepoRev: clock.Next(), Data: []byte("e"), SpaceRev: clock.Next()},
	}))
	require.Equal(t, []spaces_testutil.RemoteSync{
		{Space: space, Repo: "did:plc:external"},
	}, log.Syncs(), "only writers the migration adds are fetched")
}
