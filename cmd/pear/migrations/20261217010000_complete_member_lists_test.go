package migrations

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	legacyOwner  = syntax.DID("did:plc:owner")
	legacyReader = syntax.DID("did:plc:reader")
	legacyWriter = syntax.DID("did:plc:writer")
	legacyListed = syntax.DID("did:plc:listed")
	legacyOther  = syntax.DID("did:plc:other")
)

// Members OpenFGA held a role for join the member list with what the role
// let them do; entries the list already has are left as they are.
func TestCompleteMemberLists(t *testing.T) {
	for name, newLegacy := range map[string]func(t *testing.T) *gorm.DB{
		"sqlite":   func(t *testing.T) *gorm.DB { return db_testutil.NewDB(t) },
		"postgres": keyvaltest.NewDB,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			d := db_testutil.NewDB(t)
			require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
			store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
			members := memberspace.NewStore(d, nil)

			space, err := store.CreateSpace(ctx, legacyOwner, "com.example.team", "a",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			other, err := store.CreateSpace(ctx, legacyOwner, "com.example.docs", "b",
				spaces.Policy{Type: spaces.PolicyRelationSpace})
			require.NoError(t, err)
			require.NoError(t, members.AddMemberIfMissing(ctx, space, legacyListed,
				memberspace.Member{Read: true}))

			legacy := newLegacy(t)
			seedLegacyFGA(t, legacy, map[habitat_syntax.SpaceURI][][2]string{
				space: {
					{"can_read", string(legacyReader)},
					{"can_write", string(legacyWriter)},
					{"can_read", string(legacyWriter)},
					{"can_write", string(legacyListed)},
					{"owner", string(legacyOwner)},
				},
				other: {{"can_read", string(legacyOther)}},
			})

			require.NoError(t, completeMemberLists(ctx, PearMigrationContext{
				DB: d, Spaces: store, Access: newProjector(t, d, store), LegacyFGA: legacy,
			}))
			require.Contains(t, grantRows(t, d), "read "+string(legacyReader),
				"the access tables take the added members")

			entries, err := members.ListMembers(ctx, space)
			require.NoError(t, err)
			list := map[syntax.DID]memberspace.Member{}
			for _, e := range entries {
				list[e.DID] = e.Member
			}
			require.Equal(t, map[syntax.DID]memberspace.Member{
				legacyReader: {Read: true},
				legacyWriter: {Read: true, Write: true},
				legacyListed: {Read: true},
			}, list)
			_, ok, err := members.GetMember(ctx, other, legacyOther)
			require.NoError(t, err)
			require.False(t, ok, "only memberspaces have member lists")
		})
	}
}

func TestCompleteMemberListsWithoutLegacyStore(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	require.NoError(t, completeMemberLists(ctx, PearMigrationContext{DB: d}))
	// A database OpenFGA never wrote to has no tuple table.
	require.NoError(t, completeMemberLists(ctx,
		PearMigrationContext{DB: d, LegacyFGA: db_testutil.NewDB(t)}))
}

func TestOpenLegacyFGA(t *testing.T) {
	main := db_testutil.NewDB(t)
	got, err := OpenLegacyFGA("postgres://example/pear", main)
	require.NoError(t, err)
	require.Same(t, main, got)

	path := filepath.Join(t.TempDir(), "pear.db")
	got, err = OpenLegacyFGA("sqlite://"+path, main)
	require.NoError(t, err)
	require.Nil(t, got)

	require.NoError(t, os.WriteFile(path+".fga.db", nil, 0o600))
	got, err = OpenLegacyFGA("sqlite://"+path, main)
	require.NoError(t, err)
	require.NotNil(t, got)
	sqlDB, err := got.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
}

// seedLegacyFGA creates OpenFGA's store and tuple tables in d, in the shape
// OpenFGA gives them on d's dialect, holding tuples (relation, user DID) on
// each space in the habitat store, and one in another store.
func seedLegacyFGA(t *testing.T, d *gorm.DB, tuples map[habitat_syntax.SpaceURI][][2]string) {
	t.Helper()
	sqlite := db.DialectOf(d) == db.Sqlite
	require.NoError(t, d.Exec(`CREATE TABLE store (id TEXT PRIMARY KEY, name TEXT NOT NULL)`).Error)
	if sqlite {
		require.NoError(t, d.Exec(`CREATE TABLE tuple (
			store TEXT, object_type TEXT, object_id TEXT, relation TEXT,
			user_object_type TEXT, user_object_id TEXT, user_relation TEXT, user_type TEXT)`).Error)
	} else {
		require.NoError(t, d.Exec(`CREATE TABLE tuple (
			store TEXT, object_type TEXT, object_id TEXT, relation TEXT,
			_user TEXT, user_type TEXT)`).Error)
	}
	require.NoError(
		t,
		d.Exec(`INSERT INTO store (id, name) VALUES ('h', 'habitat'), ('x', 'other')`).Error,
	)
	insert := func(store string, space habitat_syntax.SpaceURI, relation, did string) {
		object := url.QueryEscape(space.Legacy().String())
		user := url.QueryEscape(did)
		if sqlite {
			require.NoError(
				t,
				d.Exec(`INSERT INTO tuple VALUES (?, 'space', ?, ?, 'user', ?, '', 'user')`,
					store, object, relation, user).Error,
			)
			return
		}
		require.NoError(t, d.Exec(`INSERT INTO tuple VALUES (?, 'space', ?, ?, ?, 'user')`,
			store, object, relation, "user:"+user).Error)
	}
	for space, ts := range tuples {
		for _, tuple := range ts {
			insert("h", space, tuple[0], tuple[1])
		}
		insert("x", space, "can_read", "did:plc:elsewhere")
	}
}
