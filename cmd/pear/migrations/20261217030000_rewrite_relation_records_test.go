package migrations

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/access"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	relOrg   = syntax.DID("did:plc:org")
	relAlice = syntax.DID("did:plc:alice")
	relBob   = syntax.DID("did:plc:bob")
)

// relationHarness is a migrated database whose spaces store sends its writes
// to the access projector once listen is called, as pear's does.
type relationHarness struct {
	db        *gorm.DB
	store     *spaces.Store
	projector *access.Projector
	listen    func()
}

func newRelationHarness(t *testing.T) relationHarness {
	t.Helper()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(t.Context(), PearMigrationContext{DB: d}))
	events := spaceevents.New(nil)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(d), spaces_testutil.WithEvents(events))
	projector := newProjectorWithEvents(t, d, store, events)
	return relationHarness{db: d, store: store, projector: projector, listen: projector.Listen}
}

func (h relationHarness) context() PearMigrationContext {
	return PearMigrationContext{DB: h.db, Spaces: h.store, Access: h.projector}
}

func (h relationHarness) put(
	t *testing.T,
	space habitat_syntax.SpaceURI,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value map[string]any,
) {
	t.Helper()
	_, _, err := h.store.PutRecord(t.Context(), space, space.SpaceAuthority(), collection, rkey,
		spaces_testutil.MustMarshalRecord(t, value))
	require.NoError(t, err)
}

// records returns the authority's records in space's collection, by rkey.
func (h relationHarness) records(
	t *testing.T,
	space habitat_syntax.SpaceURI,
	collection syntax.NSID,
) map[syntax.RecordKey]map[string]any {
	t.Helper()
	list, err := h.store.ListRecords(t.Context(), space, space.SpaceAuthority(), &collection)
	require.NoError(t, err)
	out := map[syntax.RecordKey]map[string]any{}
	for _, r := range list {
		out[r.Rkey] = r.Value
	}
	return out
}

// spaceGrantRows lists every grant row, in a stable order.
func spaceGrantRows(t *testing.T, d *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		SpaceType, Access, SubjectKind, Subject, SubjectType, SubjectSkey, Detail string
	}
	require.NoError(t, d.Table("space_grants").Find(&rows).Error)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %s %s:%s/%s/%s#%s", r.SpaceType, r.Access,
			r.SubjectKind, r.Subject, r.SubjectType, r.SubjectSkey, r.Detail))
	}
	slices.Sort(out)
	return out
}

// Records that name a role are rewritten to list the access the role granted,
// at the key relationspace gives them; the grants don't change.
func TestRewriteRelationRecords(t *testing.T) {
	ctx := t.Context()
	h := newRelationHarness(t)
	docs, err := h.store.CreateSpace(ctx, relOrg, "com.example.docs", "a",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	team, err := h.store.CreateSpace(ctx, relOrg, "com.example.team", "eng",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)

	user := habitat_syntax.UserRelationCollection
	spaceRel := habitat_syntax.SpaceRelationCollection
	aliceKey := relationspace.UserRelationRkey(relAlice)
	h.put(t, docs, user, aliceKey, map[string]any{
		"subject": string(relAlice), "relation": "manager", "createdAt": "2026-01-01T00:00:00Z",
	})
	// Written with a tid key, before keys were derived.
	h.put(t, docs, user, "3jzfcijpj2z2a", map[string]any{
		"subject": string(relBob), "relation": "reader",
	})
	legacySpaceKey := syntax.RecordKey("legacyspacekey")
	h.put(t, docs, spaceRel, legacySpaceKey, map[string]any{
		"subject": team.String(), "subjectRole": "writer", "relation": "reader",
	})
	current := map[string]any{
		"subject": team.String(), "subjectAccess": "read", "access": []any{"update"},
	}
	currentKey := relationspace.SpaceRelationRkey(team, habitat_syntax.AccessRead)
	h.put(t, docs, spaceRel, currentKey, current)

	// As in pear migrate, the projector isn't listening yet.
	mc := h.context()
	for range 2 {
		require.NoError(t, rewriteRelationRecords(ctx, mc))
	}

	require.Equal(t, map[syntax.RecordKey]map[string]any{
		aliceKey: {
			"$type":     string(user),
			"subject":   string(relAlice),
			"access":    []any{"read", "create", "update", "delete", "manage:update"},
			"createdAt": "2026-01-01T00:00:00Z",
		},
		relationspace.UserRelationRkey(relBob): {
			"$type":     string(user),
			"subject":   string(relBob),
			"access":    []any{"read"},
			"createdAt": h.records(t, docs, user)[relationspace.UserRelationRkey(relBob)]["createdAt"],
		},
	}, h.records(t, docs, user))

	spaceRecords := h.records(t, docs, spaceRel)
	require.Len(t, spaceRecords, 2, "the legacy key is gone")
	require.Equal(
		t,
		current,
		spaceRecords[currentKey],
		"a record already listing access is untouched",
	)
	createKey := relationspace.SpaceRelationRkey(team, habitat_syntax.AccessCreate)
	require.Equal(t, team.String(), spaceRecords[createKey]["subject"])
	require.Equal(t, "create", spaceRecords[createKey]["subjectAccess"])
	require.Equal(t, []any{"read"}, spaceRecords[createKey]["access"])

	// The grants are what the roles granted.
	writes := []string{"read", "create", "update", "delete", "manage:update"}
	var want []string
	for _, a := range writes {
		want = append(want, "com.example.docs "+a+" user:did:plc:alice//#")
	}
	want = append(want,
		"com.example.docs * user:did:plc:org//#",
		"com.example.docs read user:did:plc:bob//#",
		"com.example.docs read space:did:plc:org/com.example.team/eng#create",
		"com.example.docs update space:did:plc:org/com.example.team/eng#read",
		"com.example.team * user:did:plc:org//#",
	)
	slices.Sort(want)
	require.Equal(t, want, spaceGrantRows(t, h.db))
}

// The userRelation records pear wrote into memberspaces as a mirror of their
// member lists are deleted; relationspaces keep theirs, and no grant changes.
func TestDeleteMemberspaceRelationMirror(t *testing.T) {
	ctx := t.Context()
	h := newRelationHarness(t)
	h.listen()
	team, err := h.store.CreateSpace(ctx, relOrg, "com.example.team", "eng",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	docs, err := h.store.CreateSpace(ctx, relOrg, "com.example.docs", "a",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	require.NoError(t, memberspace.NewStore(h.db, nil).AddMemberIfMissing(ctx, team, relAlice,
		memberspace.Member{Read: true}))
	mirror := map[string]any{"subject": string(relAlice), "access": []any{"read"}}
	h.put(t, team, habitat_syntax.UserRelationCollection,
		relationspace.UserRelationRkey(relAlice), mirror)
	h.put(t, docs, habitat_syntax.UserRelationCollection,
		relationspace.UserRelationRkey(relAlice), mirror)
	require.NoError(t, h.projector.ProjectAll(ctx, h.db))
	before := spaceGrantRows(t, h.db)

	require.NoError(t, deleteMemberspaceRelationMirror(ctx, h.context()))

	require.Empty(t, h.records(t, team, habitat_syntax.UserRelationCollection))
	require.Len(t, h.records(t, docs, habitat_syntax.UserRelationCollection), 1)
	require.Equal(t, before, spaceGrantRows(t, h.db))
	require.Contains(t, before, "com.example.team read user:did:plc:alice//#",
		"the member list still grants")
}
