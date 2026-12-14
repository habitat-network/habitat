package spaces_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	orgID     = syntax.DID("did:plc:org")
	owner     = syntax.DID("did:plc:owner")
	alice     = syntax.DID("did:plc:alice")
	groupType = syntax.NSID("network.habitat.group")
)

func TestCreateSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"my-group",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Equal(t, "at:space/did:plc:org/network.habitat.group/my-group", uri.String())
}

func TestCreateSpace_AutoSkey(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Contains(t, uri, "at:space/did:plc:org/network.habitat.group/")
}

func TestCreateSpace_Duplicate(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	_, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	_, err = s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.ErrorIs(t, err, spaces.ErrSpaceAlreadyExists)
}

// TestStoreNilNotifier pins NewStore's contract that a nil notifier disables
// delivery: every write path that notifies still succeeds.
func TestStoreNilNotifier(t *testing.T) {
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(nil))
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "quiet", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		alice,
		"network.habitat.note",
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	require.NoError(t, s.RemoveWriter(t.Context(), uri, alice))
	require.NoError(t, s.DeleteSpace(t.Context(), uri))
}

func TestListSpaces(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	space1, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"space1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	space2, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"space2",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	// Owning or being granted access to a space alone doesn't put it on a
	// member's listing: listSpaces reports the spaces the caller holds a
	// permissioned repo in — the ones it has written to — and consults no
	// access store.
	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		space1,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		space2,
		alice,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	// Owner sees the space it wrote to, not the one it was merely granted read
	// access to.
	spaces, err := s.ListSpaces(t.Context(), owner, nil, nil)
	require.NoError(t, err)
	require.Len(t, spaces, 1)
	require.Equal(t, space1, spaces[0])

	// Alice sees the space she wrote to.
	spaces, err = s.ListSpaces(t.Context(), alice, nil, nil)
	require.NoError(t, err)
	require.Len(t, spaces, 1)
	require.Equal(t, space2, spaces[0])
}

func TestListSpaces_OwningASpaceIsNotWritingToIt(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	space1, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"space1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	space2, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"space2",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	// Owning a space is not writing to it: the org holds no repo in either
	// space yet, so it lists neither.
	spaces, err := s.ListSpaces(t.Context(), orgID, nil, nil)
	require.NoError(t, err)
	require.Empty(t, spaces)

	// A write on the org's behalf — how relationship tuples land in a space —
	// puts that one space, and only that one, on its listing.
	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		space1,
		orgID,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	spaces, err = s.ListSpaces(t.Context(), orgID, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{space1}, spaces)
	require.NotContains(t, spaces, space2)
}

func TestListSpaces_LeavesListingAfterSpaceIsDeleted(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"space1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	// Deleting the space drops its permissioned repos, so it leaves the
	// listings of everyone who had written to it.
	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	spaces, err := s.ListSpaces(t.Context(), owner, nil, nil)
	require.NoError(t, err)
	require.Empty(t, spaces)
}

func TestListSpaces_LeavesListingAfterDeletingAllRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	spaces, err := s.ListSpaces(t.Context(), owner, nil, nil)
	require.NoError(t, err)
	require.Len(t, spaces, 1)

	// Deleting the only record leaves the caller an empty repo in the space.
	// It stays in the writer set, but an empty repo is no repo, so the space
	// leaves their listing.
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "k1"))
	spaces, err = s.ListSpaces(t.Context(), owner, nil, nil)
	require.NoError(t, err)
	require.Empty(t, spaces)
	writers, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, writers, 1)

	// Writing again lists it again.
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)
	spaces, err = s.ListSpaces(t.Context(), owner, nil, nil)
	require.NoError(t, err)
	require.Len(t, spaces, 1)
}

func TestListSpaces_FilterByType(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	personal := syntax.NSID("network.habitat.personal")

	group1, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"group1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	personal1, err := s.CreateSpace(
		t.Context(),
		orgID,
		personal,
		"personal1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		group1,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		personal1,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	spaces, err := s.ListSpaces(t.Context(), owner, nil, &groupType)
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{group1}, spaces)
}

// The owner filter matches the DID inside the stored URI, so a DID carrying a
// LIKE wildcard — a did:web percent-encodes the port it holds — must not match
// any other owner.
func TestListSpaces_FilterByOwnerWithWildcardInDID(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	orgWithPort := syntax.DID("did:web:example.com%3A8080")
	// Differs from orgWithPort only where the % sits, so it matches if the %
	// is left to act as a wildcard.
	otherOrg := syntax.DID("did:web:example.comZZ3A8080")

	wanted, err := s.CreateSpace(
		t.Context(),
		orgWithPort,
		groupType,
		"space1",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	other, err := s.CreateSpace(
		t.Context(),
		otherOrg,
		groupType,
		"space2",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		wanted,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		other,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	spaces, err := s.ListSpaces(t.Context(), owner, &orgWithPort, nil)
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{wanted}, spaces)
}

func TestListSpaces_NilOwnerFilterSpansAllOrgs(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	orgA := syntax.DID("did:plc:org-a")
	orgB := syntax.DID("did:plc:org-b")
	member := syntax.DID("did:plc:cross-org-member")

	spaceA, err := s.CreateSpace(
		t.Context(),
		orgA,
		groupType,
		"space-a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	spaceB, err := s.CreateSpace(
		t.Context(),
		orgB,
		groupType,
		"space-b",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		spaceA,
		member,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		spaceB,
		member,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	// With no owner filter, the member sees spaces across every org they
	// belong to, not just one.
	spaces, err := s.ListSpaces(t.Context(), member, nil, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{spaceA, spaceB}, spaces)

	// Filtering by a specific org owner restricts the results to that org.
	spaces, err = s.ListSpaces(t.Context(), member, &orgA, nil)
	require.NoError(t, err)
	require.Len(t, spaces, 1)
	require.Equal(t, spaceA, spaces[0])
}

func TestListRepos_Empty(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	repos, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	require.Empty(t, repos)
}

func TestListRepos_WithRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		alice,
		coll,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)

	repos, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, repos, 2)

	dids := make([]syntax.DID, len(repos))
	for i, r := range repos {
		dids[i] = r.DID
	}
	require.ElementsMatch(t, []syntax.DID{owner, alice}, dids)
	require.NotEmpty(t, repos[0].Rev)
}

// TestListRepos_HashMatchesLtHash verifies the reported repo hash equals an
// independently computed LtHash over the repo's (collection/rkey/cid) elements.
func TestListRepos_HashMatchesLtHash(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, cid1, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, cid2, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)

	repos, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, repos, 1)

	var expected spacecommit.LtHash
	expected.Add(spacecommit.RecordElement(coll, "k1", cid1.String()))
	expected.Add(spacecommit.RecordElement(coll, "k2", cid2.String()))
	require.Equal(t, expected.Sum(), repos[0].Hash)
}

func TestListRepos_SpaceNotFound(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	_, err := s.ListRepos(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestListRepos_RemoteWrite verifies a repo registered via RegisterRemoteWrite
// (a repo host reporting its own write, rather than a local PutRecord) shows
// up in ListRepos with the reported rev and digest, alongside a locally
// written repo.
func TestListRepos_RemoteWrite(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(), uri, owner, coll, "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	digest := []byte(strings.Repeat("d", 32))
	err = s.RegisterRemoteWrite(t.Context(), uri, alice, "3lrev", digest)
	require.NoError(t, err)

	repos, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, repos, 2)

	byDID := make(map[syntax.DID]spaces.RepoInfo, len(repos))
	for _, r := range repos {
		byDID[r.DID] = r
	}
	require.Equal(t, "3lrev", byDID[alice].Rev)
	require.Equal(t, digest, byDID[alice].Hash)
	require.NotEqual(t, digest, byDID[owner].Hash)

	// The remote writer's records live on its own host, so the space is on
	// its listing although this host holds none of them.
	listed, err := s.ListSpaces(t.Context(), alice, nil, nil)
	require.NoError(t, err)
	require.Len(t, listed, 1)
}

// TestRegisterRemoteWrite_IgnoresStaleRev verifies a notification at or
// behind the tracked rev doesn't roll the repo back or advance the space rev.
func TestRegisterRemoteWrite_IgnoresStaleRev(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	newer := []byte(strings.Repeat("n", 32))
	require.NoError(t, s.RegisterRemoteWrite(t.Context(), uri, alice, "3lrev2", newer))
	spaceRev, _, err := s.ListReposSince(t.Context(), uri, "")
	require.NoError(t, err)

	for _, rev := range []syntax.TID{"3lrev1", "3lrev2"} {
		err = s.RegisterRemoteWrite(t.Context(), uri, alice, rev, []byte(strings.Repeat("o", 32)))
		require.NoError(t, err)
	}

	gotSpaceRev, repos, err := s.ListReposSince(t.Context(), uri, "")
	require.NoError(t, err)
	require.Equal(t, spaceRev, gotSpaceRev)
	require.Len(t, repos, 1)
	require.Equal(t, "3lrev2", repos[0].Rev)
	require.Equal(t, newer, repos[0].Hash)
}

func TestRegisterRemoteWrite_SpaceNotFound(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	err := s.RegisterRemoteWrite(t.Context(), uri, alice, "3lrev", []byte("hash"))
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestRegisterRemoteWrite_NoLocalRecords verifies a remotely-registered repo
// reports as holding no local records: its data lives on its own PDS, not in
// this space's own tables, so the space host must not serve stale/empty data
// as if it were authoritative.
func TestRegisterRemoteWrite_NoLocalRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.RegisterRemoteWrite(t.Context(), uri, alice, "3lrev", []byte(strings.Repeat("d", 32)))
	require.NoError(t, err)

	rev, hash, found, err := s.RepoHead(t.Context(), uri, alice)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, rev)
	require.Nil(t, hash)

	commit, blocks, err := s.RepoSnapshot(t.Context(), uri, alice)
	require.NoError(t, err)
	require.Nil(t, commit)
	require.Empty(t, blocks)
}

// TestLocalWriteAfterRemoteWriteCommitsToItsRecords covers a repo that was
// written here, then reported by its own PDS (a Remote row), then written
// here again. The local records written before the remote report are still
// served, so the new commit must cover them: a commit over only the new
// write would never match the repo's records, and no syncer could verify it.
func TestLocalWriteAfterRemoteWriteCommitsToItsRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(t.Context(), orgID, groupType, "moved",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")
	put := func(rkey syntax.RecordKey) {
		t.Helper()
		_, _, err := s.PutRecord(t.Context(), uri, alice, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"k": rkey.String()}))
		require.NoError(t, err)
	}

	put("k1")
	put("k2")
	require.NoError(t, s.RegisterRemoteWrite(t.Context(), uri, alice,
		syntax.NewTIDClock(0).Next(), []byte(strings.Repeat("d", 32))))
	put("k3")
	require.NoError(t, s.DeleteRecord(t.Context(), uri, alice, coll, "k1"))

	commit, blocks, err := s.RepoSnapshot(t.Context(), uri, alice)
	require.NoError(t, err)
	require.NotNil(t, commit)
	require.Len(t, blocks, 2)
	var held spacecommit.LtHash
	for _, b := range blocks {
		held.Add(spacecommit.RecordElement(b.Collection, b.Rkey, b.Cid.String()))
	}
	require.Equal(t, held.Sum(), commit.Data, "the commit covers the records served")
}

func TestPutAndGetRecord(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	val := map[string]any{"text": "hello world"}

	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"my-rkey",
		spaces_testutil.MustMarshalRecord(t, val),
	)
	require.NoError(t, err)

	rec, err := s.GetRecord(t.Context(), uri, owner, coll, "my-rkey")
	require.NoError(t, err)
	require.Equal(t, val, rec.Value)
	require.Equal(t, syntax.RecordKey("my-rkey"), rec.Rkey)
}

// TestPutRecord_SpaceNotFound pins that PutRecord refuses to write into a
// space that was never created, rather than silently creating an orphaned
// record row.
func TestPutRecord_SpaceNotFound(t *testing.T) {
	// The authority is hosted here, so its missing space is not one elsewhere.
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{owner}))

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	coll := syntax.NSID("network.habitat.note")
	_, _, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestPutRecord_UpdateExisting(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")

	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"rkey",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)

	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"rkey",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 2}),
	)
	require.NoError(t, err)

	rec, err := s.GetRecord(t.Context(), uri, owner, coll, "rkey")
	require.NoError(t, err)
	require.Equal(t, int64(2), rec.Value["v"])
}

// blobValue returns a record value with a single atproto blob field
// referencing cidStr, in the raw JSON shape ExtractBlobs recognizes.
func blobValue(cidStr string) map[string]any {
	return map[string]any{
		"$type": "network.habitat.note",
		"image": map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": cidStr},
			"mimeType": "image/png",
			"size":     float64(42),
		},
	}
}

func TestPutRecord_TracksBlobReferences(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	blobCID := "bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"

	_, _, err = s.PutRecord(
		t.Context(), uri, owner, coll, "rkey",
		spaces_testutil.MustMarshalRecord(t, blobValue(blobCID)),
	)
	require.NoError(t, err)

	c, err := cid.Decode(blobCID)
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.True(t, referenced)
}

// TestPutRecord_ClearsStaleBlobReferences pins that overwriting a record
// drops its prior blob references rather than accumulating them: a blob
// referenced by an old value must not stay authorized once the record no
// longer references it.
func TestPutRecord_ClearsStaleBlobReferences(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	blobCID := "bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"

	_, _, err = s.PutRecord(
		t.Context(), uri, owner, coll, "rkey",
		spaces_testutil.MustMarshalRecord(t, blobValue(blobCID)),
	)
	require.NoError(t, err)

	_, _, err = s.PutRecord(
		t.Context(), uri, owner, coll, "rkey",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "no blob"}),
	)
	require.NoError(t, err)

	c, err := cid.Decode(blobCID)
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.False(t, referenced)
}

// TestDeleteRecord_ClearsBlobReferences pins that deleting the only record
// referencing a blob revokes read access to that blob within the space.
func TestDeleteRecord_ClearsBlobReferences(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	blobCID := "bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"

	_, _, err = s.PutRecord(
		t.Context(), uri, owner, coll, "rkey",
		spaces_testutil.MustMarshalRecord(t, blobValue(blobCID)),
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "rkey"))

	c, err := cid.Decode(blobCID)
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.False(t, referenced)
}

func TestBlobReferenced_UnreferencedCidIsFalse(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	c, err := cid.Decode("bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq")
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.False(t, referenced)
}

func TestGetRecord_NotFound(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, err = s.GetRecord(t.Context(), uri, owner, coll, "nonexistent")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}

// A missing record is an expected outcome, so its span is not marked errored.
func TestGetRecord_NotFoundSpanNotErrored(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, err = s.GetRecord(
		t.Context(),
		uri,
		owner,
		syntax.NSID("network.habitat.note"),
		"nonexistent",
	)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	var found bool
	for _, span := range rec.Ended() {
		if span.Name() == "spaces.GetRecord" {
			found = true
			require.NotEqual(t, codes.Error, span.Status().Code)
		}
	}
	require.True(t, found)
}

func TestGetRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	bob := syntax.DID("did:plc:bob")

	_, _, err = s.PutRecord(
		t.Context(), uri, alice, coll, "self",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"name": "Alice"}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(), uri, bob, coll, "self",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"name": "Bob"}),
	)
	require.NoError(t, err)
	// owner never writes a record in coll.

	records, err := s.GetRecords(t.Context(), []habitat_syntax.SpaceRecordURI{
		habitat_syntax.ConstructSpaceRecordURI(uri, alice, coll, "self"),
		habitat_syntax.ConstructSpaceRecordURI(uri, bob, coll, "self"),
		habitat_syntax.ConstructSpaceRecordURI(uri, owner, coll, "self"),
	})
	require.NoError(t, err)
	require.Len(t, records, 2)

	byOwner := make(map[syntax.DID]spaces.Record, len(records))
	for _, rec := range records {
		byOwner[rec.Owner] = rec
		require.Equal(t, uri, rec.Space)
	}
	require.Equal(t, "Alice", byOwner[alice].Value["name"])
	require.Equal(t, "Bob", byOwner[bob].Value["name"])
	_, ok := byOwner[owner]
	require.False(t, ok)
}

func TestGetRecords_Empty(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	records, err := s.GetRecords(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, records)
}

func TestListRecords(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	collA := syntax.NSID("network.habitat.alpha")
	collB := syntax.NSID("network.habitat.beta")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		collA,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		collA,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		collB,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 3}),
	)
	require.NoError(t, err)

	// All records
	records, err := s.ListRecords(t.Context(), uri, owner, nil)
	require.NoError(t, err)
	require.Len(t, records, 3)

	// Filter by collection
	records, err = s.ListRecords(t.Context(), uri, owner, &collA)
	require.NoError(t, err)
	require.Len(t, records, 2)
	for _, r := range records {
		require.Equal(t, collA, r.Collection)
	}
}

func TestListRecordsPage(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	collA := syntax.NSID("network.habitat.alpha")
	collB := syntax.NSID("network.habitat.beta")
	for _, w := range []struct {
		coll syntax.NSID
		key  syntax.RecordKey
	}{{collA, "k1"}, {collA, "k2"}, {collA, "k3"}, {collB, "k1"}, {collB, "k2"}} {
		_, _, err = s.PutRecord(
			t.Context(), uri, owner, w.coll, w.key,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
		)
		require.NoError(t, err)
	}

	collect := func(coll *syntax.NSID, limit int, reverse bool) (keys []string, pages int) {
		cursor := ""
		for {
			recs, next, err := s.ListRecordsPage(
				t.Context(),
				uri,
				owner,
				coll,
				limit,
				cursor,
				reverse,
			)
			require.NoError(t, err)
			pages++
			for _, r := range recs {
				keys = append(keys, r.Collection.String()+"/"+r.Rkey.String())
			}
			if next == "" {
				return keys, pages
			}
			cursor = next
		}
	}

	keys, pages := collect(nil, 2, false)
	require.Equal(t, []string{
		"network.habitat.alpha/k1", "network.habitat.alpha/k2", "network.habitat.alpha/k3",
		"network.habitat.beta/k1", "network.habitat.beta/k2",
	}, keys)
	require.Equal(t, 3, pages)

	// An exact multiple of the limit ends without a trailing empty page.
	_, pages = collect(&collA, 3, false)
	require.Equal(t, 1, pages)

	rev, _ := collect(nil, 2, true)
	require.Equal(t, []string{
		"network.habitat.beta/k2", "network.habitat.beta/k1", "network.habitat.alpha/k3",
		"network.habitat.alpha/k2", "network.habitat.alpha/k1",
	}, rev)

	_, _, err = s.ListRecordsPage(t.Context(), uri, owner, nil, 2, "!!notacursor", false)
	require.ErrorIs(t, err, spaces.ErrInvalidCursor)
}

func TestDeleteRecord(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"rkey",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	err = s.DeleteRecord(t.Context(), uri, owner, coll, "rkey")
	require.NoError(t, err)

	_, err = s.GetRecord(t.Context(), uri, owner, coll, "rkey")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	ops, _, err := listRepoOps(t.Context(), s, uri, owner, "", 100)
	require.NoError(t, err)
	require.Len(t, ops, 2, "the create and the delete")
	require.True(t, ops[1].Deletes())
}

// TestRepoHash_IncrementalOnUpdateAndDelete verifies the cached LtHash is
// maintained in the write path: an update folds the old cid out (not just the
// new one in), and deleting the last record leaves the repo empty.
func TestRepoHash_IncrementalOnUpdateAndDelete(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")

	_, cid1, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)
	var want1 spacecommit.LtHash
	want1.Add(spacecommit.RecordElement(coll, "k1", cid1.String()))
	_, hash, found, err := s.RepoHead(t.Context(), uri, owner)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, want1.Sum(), hash)

	// Update the same rkey: the old element must be folded out and the new in.
	_, cid2, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 2}),
	)
	require.NoError(t, err)
	require.NotEqual(t, cid1.String(), cid2.String())
	var want2 spacecommit.LtHash
	want2.Add(spacecommit.RecordElement(coll, "k1", cid2.String()))
	_, hash, _, err = s.RepoHead(t.Context(), uri, owner)
	require.NoError(t, err)
	require.Equal(t, want2.Sum(), hash, "update must not leave the old cid folded in")

	// Delete the last record: the repo stays in the writer set, at a new rev,
	// with the empty repo's digest.
	rev2, _, _, err := s.RepoHead(t.Context(), uri, owner)
	require.NoError(t, err)
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "k1"))
	requireEmptyRepo(t, s, uri, owner, rev2)
}

// emptyRepoDigest is the commit data of a repo holding no records: sha256 of
// the all-zero LtHash state, as the spaces proposal gives it.
const emptyRepoDigest = "e5a00aa9991ac8a5ee3109844d84a55583bd20572ad3ffcd42792f3c36b183ad"

// requireEmptyRepo checks that repo, whose records have all been deleted
// since prevRev, still exists in uri: it answers a head commit past prevRev
// with the empty digest, a snapshot with no records, and stays a writer.
func requireEmptyRepo(
	t *testing.T,
	s *spaces.Store,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	prevRev string,
) {
	t.Helper()
	rev, hash, found, err := s.RepoHead(t.Context(), uri, repo)
	require.NoError(t, err)
	require.True(t, found, "a cleared repo still has a head")
	require.Greater(t, rev, prevRev)
	require.Equal(t, emptyRepoDigest, fmt.Sprintf("%x", hash))

	commit, blocks, err := s.RepoSnapshot(t.Context(), uri, repo)
	require.NoError(t, err)
	require.NotNil(t, commit, "getRepo answers a cleared repo with its commit")
	require.Equal(t, rev, commit.Rev)
	require.Empty(t, blocks)

	_, head, err := listRepoOps(t.Context(), s, uri, repo, spaces.OpCursor(prevRev), 100)
	require.NoError(t, err)
	require.NotNil(t, head, "the ops reaching the head carry the empty commit")
	require.Equal(t, rev, head.Rev)

	repos, err := s.ListRepos(t.Context(), uri)
	require.NoError(t, err)
	var writer *spaces.RepoInfo
	for i := range repos {
		if repos[i].DID == repo {
			writer = &repos[i]
		}
	}
	require.NotNil(t, writer, "a cleared repo stays in the writer set")
	require.Equal(t, rev, writer.Rev)
	require.Equal(t, hash, writer.Hash)
}

// TestApplyWritesDeletingEveryRecordKeepsRepo checks that a batch deleting a
// repo's last records, as clearRecords sends, leaves the repo in place.
func TestApplyWritesDeletingEveryRecordKeepsRepo(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(t.Context(), orgID, groupType, "clear",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")
	for _, rkey := range []syntax.RecordKey{"k1", "k2"} {
		_, _, err = s.PutRecord(t.Context(), uri, owner, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
	}
	rev, _, _, err := s.RepoHead(t.Context(), uri, owner)
	require.NoError(t, err)

	require.NoError(t, s.ClearRepo(t.Context(), uri, owner))
	requireEmptyRepo(t, s, uri, owner, rev)
}

func TestDeleteRecord_Nonexistent(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	// Deleting a nonexistent record should not error
	err = s.DeleteRecord(
		t.Context(),
		uri,
		owner,
		syntax.NSID("network.habitat.note"),
		"nonexistent",
	)
	require.NoError(t, err)
}

func TestSpaceURI(t *testing.T) {
	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "my-key")
	require.Equal(t, "at:space/did:plc:owner/network.habitat.group/my-key", uri.String())
	require.Equal(t, owner, uri.SpaceAuthority())
	require.Equal(t, groupType, uri.SpaceType())
	require.Equal(t, habitat_syntax.SpaceKey("my-key"), uri.SpaceKey())

	parsed, err := habitat_syntax.ParseSpaceURI(
		"at:space/did:plc:owner/network.habitat.group/my-key",
	)
	require.NoError(t, err)
	require.Equal(t, uri, parsed)
}

func TestParseSpaceURI_Invalid(t *testing.T) {
	tests := []struct {
		input string
		name  string
	}{
		{"", "empty"},
		{"at:space/notadid/network.habitat.group/key", "invalid did"},
		{"notaspace", "no scheme"},
		{"at://did:plc:abc", "missing type and key"},
		{"at:space/did:plc:abc/notansid/key", "invalid type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := habitat_syntax.ParseSpaceURI(tt.input)
			require.Error(t, err)
		})
	}
}

func TestDeleteSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"to-delete",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"r1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"r2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)

	err = s.DeleteSpace(t.Context(), uri)
	require.NoError(t, err)

	// space should be gone
	_, err = s.ListRepos(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)

	// records should be gone
	records, err := s.ListRecords(t.Context(), uri, owner, nil)
	require.NoError(t, err)
	require.Len(t, records, 0)
}

func TestDeleteSpace_TombstoneUntilRecreated(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"tombstone",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	deleted, err := s.IsSpaceDeleted(t.Context(), uri)
	require.NoError(t, err)
	require.False(t, deleted, "a live space is not deleted")

	require.NoError(t, s.DeleteSpace(t.Context(), uri))
	deleted, err = s.IsSpaceDeleted(t.Context(), uri)
	require.NoError(t, err)
	require.True(t, deleted)

	// Recreating it under the same type and skey makes it a new space.
	_, err = s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"tombstone",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	deleted, err = s.IsSpaceDeleted(t.Context(), uri)
	require.NoError(t, err)
	require.False(t, deleted)

	// And deleting it again leaves a fresh tombstone.
	require.NoError(t, s.DeleteSpace(t.Context(), uri))
	deleted, err = s.IsSpaceDeleted(t.Context(), uri)
	require.NoError(t, err)
	require.True(t, deleted)

	never := habitat_syntax.ConstructSpaceURI(orgID, groupType, "never")
	deleted, err = s.IsSpaceDeleted(t.Context(), never)
	require.NoError(t, err)
	require.False(t, deleted, "a space that never existed is not deleted")
}

func TestDeleteSpace_NonExistent(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	err := s.DeleteSpace(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestListRepoOps(t *testing.T) {
	ctx := t.Context()
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")

	t.Run("empty", func(t *testing.T) {
		records, _, err := listRepoOps(ctx, s, uri, "did:web:unknown", "", 100)
		require.NoError(t, err)
		require.Len(t, records, 0)
	})
	t.Run("multiple", func(t *testing.T) {
		_, _, err = s.PutRecord(
			ctx,
			uri,
			owner,
			coll,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
		)
		require.NoError(t, err)
		_, _, err = s.PutRecord(
			ctx,
			uri,
			alice,
			coll,
			"k2",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
		)
		require.NoError(t, err)
		_, _, err = s.PutRecord(
			ctx,
			uri,
			owner,
			coll,
			"k3",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 3}),
		)
		require.NoError(t, err)

		records, commit, err := listRepoOps(ctx, s, uri, owner, "", 1)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, syntax.RecordKey("k1"), records[0].Rkey)
		// A page short of the head still carries the current commit.
		head, _, _, err := s.RepoHead(ctx, uri, owner)
		require.NoError(t, err)
		require.NotNil(t, commit)
		require.Equal(t, head, commit.Rev)

		records, _, err = listRepoOps(ctx, s, uri, owner, spaces.OpsAfter(records[0].Rev), 100)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, syntax.RecordKey("k3"), records[0].Rkey)

		ownerLastRev := records[0].Rev

		records, _, err = listRepoOps(ctx, s, uri, alice, "", 100)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, syntax.RecordKey("k2"), records[0].Rkey)

		aliceLastRev := records[0].Rev

		require.NoError(t, s.DeleteRecord(ctx, uri, owner, coll, "k1"))
		require.NoError(t, s.DeleteRecord(ctx, uri, alice, coll, "k2"))

		records, _, err = listRepoOps(ctx, s, uri, owner, spaces.OpsAfter(ownerLastRev), 100)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, syntax.RecordKey("k1"), records[0].Rkey)
		require.Empty(t, records[0].Cid)

		records, _, err = listRepoOps(ctx, s, uri, alice, spaces.OpsAfter(aliceLastRev), 100)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, syntax.RecordKey("k2"), records[0].Rkey)
		require.Empty(t, records[0].Cid)
	})

	t.Run("includes value", func(t *testing.T) {
		owner := syntax.DID("did:web:bob")
		_, _, err = s.PutRecord(
			ctx,
			uri,
			owner,
			coll,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "hello"}),
		)
		require.NoError(t, err)

		records, _, err := listRepoOps(t.Context(), s, uri, owner, "", 100)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, "hello", records[0].Value["text"])
		require.NotEmpty(t, records[0].Rev)
	})
}

func TestPutRecordTriggersNotify(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"notify-space",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	require.Len(t, notifier.Writes, 1)
	require.Equal(t, uri, notifier.Writes[0].Space)
	require.Equal(t, owner, notifier.Writes[0].Repo)
	require.NotEmpty(t, notifier.Writes[0].Rev)
}

func TestPutRecordSkipsNotifyWhenCidUnchanged(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"notify-space",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 1)

	// Writing the exact same value again produces the same CID.
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 1, "no-op write should not trigger another notify")

	// A write that actually changes the content still notifies.
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 2)
}

func TestDeleteSpaceTriggersNotify(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"doomed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteSpace(t.Context(), uri))
	require.Equal(t, []habitat_syntax.SpaceURI{uri}, notifier.Deleted)
}

func TestDeleteRecordTriggersNotify(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"notify-space",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")
	for _, rkey := range []syntax.RecordKey{"k1", "k2"} {
		_, _, err = s.PutRecord(t.Context(), uri, owner, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
	}

	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "k1"))
	require.Len(t, notifier.Writes, 3)
	rev, hash, found, err := s.RepoHead(t.Context(), uri, owner)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, rev, notifier.Writes[2].Rev.String())
	require.Equal(t, hash, notifier.Writes[2].Hash)

	// Deleting the last record notifies the repo's new, empty head.
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "k2"))
	require.Len(t, notifier.Writes, 4)
	require.Greater(t, notifier.Writes[3].Rev.String(), rev)

	// Deleting a record that doesn't exist changes nothing, so doesn't notify.
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "missing"))
	require.Len(t, notifier.Writes, 4)
}

func TestNotifiersNotifiesEach(t *testing.T) {
	a, b := &notify_testutil.TestNotifier{}, &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(spaces.Notifiers{a, b}))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"fanout",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(t.Context(), uri, owner, "network.habitat.note", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
	require.NoError(t, err)
	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	for _, n := range []*notify_testutil.TestNotifier{a, b} {
		require.Len(t, n.Writes, 1)
		require.Equal(t, []habitat_syntax.SpaceURI{uri}, n.Deleted)
	}
}

func TestListRepoHeadsCountsDeletions(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	heads, err := s.ListRepoHeads(t.Context())
	require.NoError(t, err)
	require.Empty(t, heads)

	a, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	b, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"b",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")
	put := func(space habitat_syntax.SpaceURI, repo syntax.DID, rkey syntax.RecordKey) {
		t.Helper()
		_, _, err := s.PutRecord(t.Context(), space, repo, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"rkey": rkey}))
		require.NoError(t, err)
	}
	put(a, owner, "k1")
	put(a, owner, "k2")
	put(a, alice, "k1")
	put(b, owner, "k1")
	// Alice's only record in a is deleted: her repo has no head, but the
	// deletion is still the latest revision to sync.
	require.NoError(t, s.DeleteRecord(t.Context(), a, alice, coll, "k1"))

	heads, err = s.ListRepoHeads(t.Context())
	require.NoError(t, err)
	// Each repo's head is the revision it was last notified at.
	latest := map[spaces.RepoHead]syntax.TID{}
	for _, w := range notifier.Writes {
		latest[spaces.RepoHead{Space: w.Space, Repo: w.Repo}] = w.Rev
	}
	require.Len(t, heads, len(latest))
	for _, h := range heads {
		require.Equal(t, latest[spaces.RepoHead{Space: h.Space, Repo: h.Repo}], h.Rev, h)
	}
}

// TestListRepoOpsPrev tracks the previous cid of each op so a syncer can fold
// the prior element out of its LtHash on updates and deletes.
func TestListRepoOpsPrev(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, cid1, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)
	_, cid2, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 2}),
	)
	require.NoError(t, err)

	// An update is a second op, whose prev is the old cid.
	ops, _, err := listRepoOps(t.Context(), s, uri, owner, "", 100)
	require.NoError(t, err)
	require.Len(t, ops, 2)
	require.Equal(t, *cid1, ops[1].Prev)
	require.Equal(t, *cid2, ops[1].Cid)
	require.NotNil(t, ops[1].Value)

	// A delete is a third, whose prev is the last cid, with no cid and no
	// value.
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "k1"))
	ops, _, err = listRepoOps(t.Context(), s, uri, owner, "", 100)
	require.NoError(t, err)
	require.Len(t, ops, 3)
	require.Equal(t, *cid2, ops[2].Prev)
	require.True(t, ops[2].Deletes())
	require.Nil(t, ops[2].Value)
}

// TestListRepoOpsPrevCreateIsEmpty pins that a create op has no prev.
func TestListRepoOpsPrevCreateIsEmpty(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)

	ops, _, err := listRepoOps(t.Context(), s, uri, owner, "", 100)
	require.NoError(t, err)
	require.Len(t, ops, 1)
	require.Empty(t, ops[0].Prev)
}

// TestPutRecordNotifiesRepoHash pins that the notifier receives the repo's
// LtHash state so syncers can detect writes that arrive with the same rev but
// a different hash (i.e. a write we missed).
func TestPutRecordNotifiesRepoHash(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, cid1, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)
	_, cid2, err := s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 2}),
	)
	require.NoError(t, err)

	require.Len(t, notifier.Writes, 2)

	var expected spacecommit.LtHash
	expected.Add(spacecommit.RecordElement(coll, "k1", cid1.String()))
	expected.Add(spacecommit.RecordElement(coll, "k2", cid2.String()))
	require.Equal(t, expected.Sum(), notifier.Writes[1].Hash)
}

// TestListRepoOps_RevTooFar pins that a since cursor beyond the repo's actual
// head is rejected rather than treated as an empty page — a caller ahead of
// the host (e.g. after a host rollback) must fall back to a full resync
// instead of silently stalling.
func TestListRepoOps_RevTooFar(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"v": 1}),
	)
	require.NoError(t, err)

	// A TID-like string that sorts after any real TID (base32 is a-z + 2-7).
	ahead := strings.Repeat("z", 13)
	_, _, err = listRepoOps(t.Context(), s, uri, owner, spaces.OpCursor(ahead), 100)
	require.ErrorIs(t, err, spaces.ErrRevTooFar)
}

// TestRepoSnapshot_SpaceNotFound pins that RepoSnapshot — the read path
// behind getRepo — reports ErrSpaceNotFound for a space that was never
// created, distinct from an empty repo within an existing space.
func TestRepoSnapshot_SpaceNotFound(t *testing.T) {
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{owner}))

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	_, _, err := s.RepoSnapshot(t.Context(), uri, owner)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestApplyWrites(t *testing.T) {
	coll := syntax.NSID("network.habitat.note")
	newStore := func(t *testing.T) (*spaces.Store, habitat_syntax.SpaceURI) {
		t.Helper()
		s := spaces_testutil.NewTestStore(t)
		uri, err := s.CreateSpace(
			t.Context(),
			orgID,
			groupType,
			"batch",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		return s, uri
	}
	val := func(t *testing.T, text string) spaces.MarshaledRecord {
		return spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text})
	}

	t.Run("creates, updates, and deletes in one batch", func(t *testing.T) {
		s, uri := newStore(t)
		_, _, err := s.PutRecord(t.Context(), uri, alice, coll, "upd", val(t, "old"))
		require.NoError(t, err)
		_, _, err = s.PutRecord(t.Context(), uri, alice, coll, "del", val(t, "gone"))
		require.NoError(t, err)

		results, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "new", Value: val(t, "new")},
			{Action: spaces.WriteCreate, Collection: coll, Value: val(t, "auto")},
			{Action: spaces.WriteUpdate, Collection: coll, Rkey: "upd", Value: val(t, "new")},
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "del"},
		})
		require.NoError(t, err)
		require.Len(t, results, 4)
		require.NotNil(t, results[0].Cid)
		require.NotEmpty(t, results[1].URI)
		require.Nil(t, results[3].Cid)

		rec, err := s.GetRecord(t.Context(), uri, alice, coll, "upd")
		require.NoError(t, err)
		require.Equal(t, map[string]any{"text": "new"}, rec.Value)
		_, err = s.GetRecord(t.Context(), uri, alice, coll, "del")
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
		recs, err := s.ListRecords(t.Context(), uri, alice, &coll)
		require.NoError(t, err)
		require.Len(t, recs, 3)
	})

	t.Run("put creates a missing record and updates an existing one", func(t *testing.T) {
		s, uri := newStore(t)
		_, oldCid, err := s.PutRecord(t.Context(), uri, alice, coll, "upd", val(t, "old"))
		require.NoError(t, err)

		results, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WritePut, Collection: coll, Rkey: "upd", Value: val(t, "new")},
			{Action: spaces.WritePut, Collection: coll, Rkey: "fresh", Value: val(t, "fresh")},
			{Action: spaces.WritePut, Collection: coll, Value: val(t, "auto")},
		})
		require.NoError(t, err)
		require.Len(t, results, 3)
		require.NotEmpty(t, results[2].URI, "a put without rkey gets one")
		require.NotNil(t, results[2].Cid)

		ops, _, err := listRepoOps(t.Context(), s, uri, alice, "", 100)
		require.NoError(t, err)
		require.Len(t, ops, 4, "the first put, then the batch")
		prevs := map[syntax.RecordKey]string{}
		for _, op := range ops[1:] {
			prevs[op.Rkey] = cidString(op.Prev)
		}
		require.Equal(t, oldCid.String(), prevs["upd"], "an existing record is updated")
		require.Empty(t, prevs["fresh"], "a missing record is created")
		rec, err := s.GetRecord(t.Context(), uri, alice, coll, "upd")
		require.NoError(t, err)
		require.Equal(t, map[string]any{"text": "new"}, rec.Value)
	})

	t.Run("put sees earlier writes in the batch", func(t *testing.T) {
		s, uri := newStore(t)
		_, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "k", Value: val(t, "1")},
			{Action: spaces.WritePut, Collection: coll, Rkey: "k", Value: val(t, "2")},
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "k"},
			{Action: spaces.WritePut, Collection: coll, Rkey: "k", Value: val(t, "3")},
		})
		require.NoError(t, err)
		rec, err := s.GetRecord(t.Context(), uri, alice, coll, "k")
		require.NoError(t, err)
		require.Equal(t, map[string]any{"text": "3"}, rec.Value)
	})

	t.Run("put of an unchanged record writes nothing", func(t *testing.T) {
		s, uri := newStore(t)
		_, written, err := s.PutRecord(t.Context(), uri, alice, coll, "k", val(t, "same"))
		require.NoError(t, err)
		rev, _, _, err := s.RepoHead(t.Context(), uri, alice)
		require.NoError(t, err)

		results, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WritePut, Collection: coll, Rkey: "k", Value: val(t, "same")},
		})
		require.NoError(t, err)
		require.Equal(t, written, results[0].Cid)
		again, _, _, err := s.RepoHead(t.Context(), uri, alice)
		require.NoError(t, err)
		require.Equal(t, rev, again)
	})

	t.Run("keeps the repo hash consistent with individual writes", func(t *testing.T) {
		s1, uri1 := newStore(t)
		_, err := s1.ApplyWrites(t.Context(), uri1, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "a", Value: val(t, "a")},
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "b", Value: val(t, "b")},
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "a"},
		})
		require.NoError(t, err)

		s2, uri2 := newStore(t)
		_, _, err = s2.PutRecord(t.Context(), uri2, alice, coll, "b", val(t, "b"))
		require.NoError(t, err)

		_, h1, found, err := s1.RepoHead(t.Context(), uri1, alice)
		require.NoError(t, err)
		require.True(t, found)
		_, h2, _, err := s2.RepoHead(t.Context(), uri2, alice)
		require.NoError(t, err)
		require.Equal(t, h2, h1)
	})

	t.Run("is atomic: a failing write rolls back the batch", func(t *testing.T) {
		s, uri := newStore(t)
		_, _, err := s.PutRecord(t.Context(), uri, alice, coll, "exists", val(t, "x"))
		require.NoError(t, err)

		_, err = s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "first", Value: val(t, "1")},
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "exists", Value: val(t, "2")},
		})
		require.ErrorIs(t, err, spaces.ErrRecordAlreadyExists)
		_, err = s.GetRecord(t.Context(), uri, alice, coll, "first")
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	})

	t.Run("update and delete of a missing record fail", func(t *testing.T) {
		s, uri := newStore(t)
		_, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteUpdate, Collection: coll, Rkey: "nope", Value: val(t, "x")},
		})
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
		_, err = s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "nope"},
		})
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	})

	t.Run("later writes see earlier writes in the batch", func(t *testing.T) {
		s, uri := newStore(t)
		_, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "k", Value: val(t, "1")},
			{Action: spaces.WriteUpdate, Collection: coll, Rkey: "k", Value: val(t, "2")},
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "k"},
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "k", Value: val(t, "3")},
		})
		require.NoError(t, err)
		rec, err := s.GetRecord(t.Context(), uri, alice, coll, "k")
		require.NoError(t, err)
		require.Equal(t, map[string]any{"text": "3"}, rec.Value)
	})

	t.Run("deleting every record leaves the repo empty", func(t *testing.T) {
		s, uri := newStore(t)
		_, err := s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: coll, Rkey: "k", Value: val(t, "1")},
			{Action: spaces.WriteDelete, Collection: coll, Rkey: "k"},
		})
		require.NoError(t, err)
		requireEmptyRepo(t, s, uri, alice, "")
	})

	t.Run("space not found", func(t *testing.T) {
		s := spaces_testutil.NewTestStore(t,
			spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{"did:plc:org"}))
		_, err := s.ApplyWrites(
			t.Context(),
			"at:space/did:plc:org/network.habitat.group/none",
			alice,
			nil,
		)
		require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
	})
}

// TestBackfillBlobRefs pins that records written before blob references were
// tracked get their refs rebuilt from their stored values, and that running it
// again changes nothing.
func TestBackfillBlobRefs(t *testing.T) {
	d := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	blobCID := "bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"
	_, _, err = s.PutRecord(
		t.Context(), uri, owner, "network.habitat.note", "rkey",
		spaces_testutil.MustMarshalRecord(t, blobValue(blobCID)),
	)
	require.NoError(t, err)
	// Simulate a record written before refs were tracked.
	require.NoError(t, d.Exec("DELETE FROM blob_refs").Error)

	c, err := cid.Decode(blobCID)
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.False(t, referenced)

	for range 2 {
		require.NoError(t, spaces.BackfillBlobRefs(d))
		referenced, err = s.BlobReferenced(t.Context(), uri, c)
		require.NoError(t, err)
		require.True(t, referenced)
	}
}

func TestSpaceRevSequencesWrites(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"seq",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	put := func(repo syntax.DID, rkey syntax.RecordKey) {
		t.Helper()
		_, _, err := s.PutRecord(t.Context(), uri, repo, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"rkey": rkey}))
		require.NoError(t, err)
	}
	put(owner, "a")
	put(alice, "b")
	require.NoError(t, s.DeleteRecord(t.Context(), uri, owner, coll, "a"))
	require.NoError(
		t,
		s.RegisterRemoteWrite(t.Context(), uri, alice, syntax.NewTIDNow(0), []byte("d")),
	)

	// Each write advances the space revision, and names the revision it
	// replaced as its previous one, so a receiver can spot a gap.
	require.Len(t, notifier.Writes, 4)
	require.Empty(t, notifier.Writes[0].PrevSpaceRev)
	for i, w := range notifier.Writes {
		require.NotEmpty(t, w.SpaceRev)
		if i > 0 {
			require.Equal(t, notifier.Writes[i-1].SpaceRev, w.PrevSpaceRev)
			require.Greater(t, string(w.SpaceRev), string(w.PrevSpaceRev))
		}
	}

	spaceRev, _, err := s.ListReposSince(t.Context(), uri, "")
	require.NoError(t, err)
	require.Equal(t, notifier.Writes[3].SpaceRev, spaceRev)
}

func TestListReposSince(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"since",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	for _, repo := range []syntax.DID{owner, alice} {
		_, _, err := s.PutRecord(t.Context(), uri, repo, coll, "k",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
	}
	afterBoth := notifier.Writes[1].SpaceRev
	_, _, err = s.PutRecord(t.Context(), uri, owner, coll, "k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}))
	require.NoError(t, err)

	// Only the repo written after the given revision comes back.
	spaceRev, repos, err := s.ListReposSince(t.Context(), uri, afterBoth)
	require.NoError(t, err)
	require.Equal(t, notifier.Writes[2].SpaceRev, spaceRev)
	require.Len(t, repos, 1)
	require.Equal(t, owner, repos[0].DID)
	require.Equal(t, spaceRev, repos[0].SpaceRev)

	// At the current revision there is nothing new.
	_, repos, err = s.ListReposSince(t.Context(), uri, spaceRev)
	require.NoError(t, err)
	require.Empty(t, repos)

	_, _, err = s.ListReposSince(
		t.Context(),
		"at:space/did:plc:org/network.habitat.group/nope",
		"",
	)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestListReposSinceAscendingSpaceRev pins that repos come back in ascending
// spaceRev order (what clients validate), not DID order.
func TestListReposSinceAscendingSpaceRev(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"ordered",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	// Write in the reverse of DID order so the two orderings disagree.
	repos := []syntax.DID{owner, alice}
	if alice < owner {
		repos = []syntax.DID{alice, owner}
	}
	for i := len(repos) - 1; i >= 0; i-- {
		_, _, err := s.PutRecord(t.Context(), uri, repos[i], coll, "k",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
	}

	_, listed, err := s.ListReposSince(t.Context(), uri, "")
	require.NoError(t, err)
	require.Len(t, listed, 2)
	require.Equal(t, repos[len(repos)-1], listed[0].DID)
	require.Less(t, string(listed[0].SpaceRev), string(listed[1].SpaceRev))
}

// TestBackfillBlobRefs_PagesThroughAllRecords pins that the backfill covers
// more records than one batch.
func TestBackfillBlobRefs_PagesThroughAllRecords(t *testing.T) {
	d := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	value := spaces_testutil.MustMarshalRecord(
		t, blobValue("bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"))
	const records = 1100
	for i := range records {
		_, _, err := s.PutRecord(
			t.Context(), uri, owner, "network.habitat.note",
			syntax.RecordKey(fmt.Sprintf("rkey%d", i)), value,
		)
		require.NoError(t, err)
	}
	require.NoError(t, d.Exec("DELETE FROM blob_refs").Error)

	require.NoError(t, spaces.BackfillBlobRefs(d))

	var count int64
	require.NoError(t, d.Table("blob_refs").Count(&count).Error)
	require.EqualValues(t, records, count)
}

// TestDeleteSpace_ClearsBlobReferences pins that deleting a space drops the
// blob references of its records.
func TestDeleteSpace_ClearsBlobReferences(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	blobCID := "bafkreihdwdcefgh4dqkjv67uzcmw37nwqfknnagwmjb44agkh4lphqzgxq"
	_, _, err = s.PutRecord(
		t.Context(), uri, owner, "network.habitat.note", "rkey",
		spaces_testutil.MustMarshalRecord(t, blobValue(blobCID)),
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	c, err := cid.Decode(blobCID)
	require.NoError(t, err)
	referenced, err := s.BlobReferenced(t.Context(), uri, c)
	require.NoError(t, err)
	require.False(t, referenced)
}

func TestStoreRemoveWriterNotifiesWithAdvancedSpaceRev(t *testing.T) {
	n := &notify_testutil.TestNotifier{}
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(n))
	uri, err := store.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"removed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = store.PutRecord(t.Context(), uri, owner, "network.habitat.note", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
	require.NoError(t, err)
	before, err := store.SpaceRev(t.Context(), uri)
	require.NoError(t, err)

	require.NoError(t, store.RemoveWriter(t.Context(), uri, owner))

	after, err := store.SpaceRev(t.Context(), uri)
	require.NoError(t, err)
	require.NotEqual(t, before, after)
	require.Len(t, n.Removed, 1)
	require.Equal(t, owner, n.Removed[0].Repo)
	require.Equal(t, before, n.Removed[0].PrevSpaceRev)
	require.Equal(t, after, n.Removed[0].SpaceRev)
}

// TestWritesStoreValueJSON checks that PutRecord and ApplyWrites write the
// record's JSON.
func TestWritesStoreValueJSON(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"json",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")

	_, _, err = s.PutRecord(t.Context(), uri, alice, coll, "put",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "put", "n": 1}))
	require.NoError(t, err)
	_, err = s.ApplyWrites(t.Context(), uri, alice, []spaces.Write{{
		Action: spaces.WriteCreate, Collection: coll, Rkey: "batch",
		Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "batch"}),
	}})
	require.NoError(t, err)

	for rkey, want := range map[string]string{
		"put":   `{"n":1,"text":"put"}`,
		"batch": `{"text":"batch"}`,
	} {
		var got string
		require.NoError(t, db.Raw(
			"SELECT value_json FROM space_records WHERE rkey = ?", rkey).Scan(&got).Error)
		require.JSONEq(t, want, got, rkey)
		// The column is queryable with the database's JSON functions.
		var text string
		require.NoError(t, db.Raw(
			"SELECT json_extract(value_json, '$.text') FROM space_records WHERE rkey = ?",
			rkey).Scan(&text).Error)
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(want), &parsed))
		require.Equal(t, parsed["text"], text)
	}
}

func TestPutRecord_StoresSpaceURIParts(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))

	space, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"k",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(
		t.Context(), space, orgID, "network.habitat.note", "r1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	for _, table := range []string{"space_records", "space_repos"} {
		var owner, spaceType, skey string
		require.NoError(t, db.Raw(
			"SELECT space_owner, space_type, space_skey FROM "+table,
		).Row().Scan(&owner, &spaceType, &skey), table)
		require.Equal(t, orgID.String(), owner, table)
		require.Equal(t, groupType.String(), spaceType, table)
		require.Equal(t, "k", skey, table)
	}
}

// TestReadsUseValueJSON checks that reads come from the JSON column and that
// the repo snapshot rebuilds CBOR blocks matching each record's CID from it.
func TestReadsUseValueJSON(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"json",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	coll := syntax.NSID("network.habitat.note")

	rich := map[string]any{
		"text":   "héllo ☃ \"quoted\"",
		"n":      int64(9007199254740991),
		"neg":    -3,
		"flag":   true,
		"nested": map[string]any{"list": []any{"a", 1, map[string]any{"k": nil}}},
		"bytes":  map[string]any{"$bytes": "AAEC"},
		"link": map[string]any{
			"$link": "bafyreigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzdi",
		},
	}
	_, putCid, err := s.PutRecord(t.Context(), uri, alice, coll, "rich",
		spaces_testutil.MustMarshalRecord(t, rich))
	require.NoError(t, err)
	_, _, err = s.PutRecord(t.Context(), uri, alice, coll, "plain",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "cbor"}))
	require.NoError(t, err)

	// The snapshot's blocks are rebuilt from JSON and must hash to the CID the
	// record was stored under.
	commit, blocks, err := s.RepoSnapshot(t.Context(), uri, alice)
	require.NoError(t, err)
	require.NotNil(t, commit)
	require.Len(t, blocks, 2)

	// A record read back from JSON equals what was written.
	got, err := s.GetRecord(t.Context(), uri, alice, coll, "rich")
	require.NoError(t, err)
	require.Equal(t, putCid.String(), got.Cid.String())
	want, err := atdata.UnmarshalJSON(mustJSON(t, rich))
	require.NoError(t, err)
	require.Equal(t, want, got.Value)

	// Reads come from the JSON column, not the CBOR value.
	require.NoError(t, db.Exec(
		`UPDATE space_records SET value_json = '{"text":"from json"}' WHERE rkey = 'plain'`).Error)
	got, err = s.GetRecord(t.Context(), uri, alice, coll, "plain")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"text": "from json"}, got.Value)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func TestListSpacesExcept(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	coll := syntax.NSID("network.habitat.note")
	value := spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1})
	policy := spaces.Policy{Type: spaces.PolicyMemberSpace}

	create := func(spaceType syntax.NSID, skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
		uri, err := s.CreateSpace(ctx, orgID, spaceType, skey, policy)
		require.NoError(t, err)
		_, _, err = s.PutRecord(ctx, uri, orgID, coll, "k", value)
		require.NoError(t, err)
		return uri
	}
	docs := create("network.habitat.docs", "a")
	bridged := create("network.habitat.bridge.fake.room", "b")
	// The prefix is literal: a type that only matches it as a LIKE pattern
	// is kept.
	lookalike := create("network.habitatXbridgeY.docs", "c")
	other := create("network.habitat.docs", "d")
	_ = create("network.habitat.bridge.other", "e")

	t.Run("excludes the prefix", func(t *testing.T) {
		got, err := s.ListSpacesExcept(ctx, orgID, &orgID, habitat_syntax.BridgeSpaceTypePrefix)
		require.NoError(t, err)
		require.ElementsMatch(t, []habitat_syntax.SpaceURI{docs, lookalike, other}, got)
		require.NotContains(t, got, bridged)
	})
	t.Run("excludes exact types too", func(t *testing.T) {
		got, err := s.ListSpacesExcept(ctx, orgID, &orgID, habitat_syntax.BridgeSpaceTypePrefix,
			"network.habitat.docs")
		require.NoError(t, err)
		require.Equal(t, []habitat_syntax.SpaceURI{lookalike}, got)
	})
	t.Run("wildcards in the prefix are literal", func(t *testing.T) {
		got, err := s.ListSpacesExcept(ctx, orgID, &orgID, "network.habitat_bridge%")
		require.NoError(t, err)
		require.Len(t, got, 5)
	})
	t.Run("empty prefix excludes nothing", func(t *testing.T) {
		got, err := s.ListSpacesExcept(ctx, orgID, &orgID, "")
		require.NoError(t, err)
		all, err := s.ListSpaces(ctx, orgID, &orgID, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, all, got)
		require.Len(t, got, 5)
	})
}
