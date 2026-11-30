package migrations

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/logger"

	"github.com/habitat-network/habitat/internal/db"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestDialectMigrations(t *testing.T) {
	for _, dialect := range []db.Dialect{db.Postgres, db.Sqlite} {
		migrations, err := dialectMigrations(dialect)
		require.NoError(t, err)
		files, err := fs.Glob(migrations, "*.sql")
		require.NoError(t, err)
		require.NotEmpty(t, files, dialect)
	}
	_, err := dialectMigrations("mysql")
	require.Error(t, err)
}

func TestPearMigrationContext(t *testing.T) {
	for _, start := range []string{"fresh", "upgrade"} {
		t.Run(start, func(t *testing.T) {
			ctx := t.Context()
			d := db_testutil.NewDB(t)
			trace := &migrationTrace{Interface: d.Logger}
			d.Logger = trace
			sqlDB, err := d.DB()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

			const (
				owner      = "did:web:migration.test"
				collection = "network.habitat.note"
				seed       = 20990101000000
				probe      = 20990101000001
			)
			registered := habitat_syntax.ConstructSpaceURI(owner, collection, "registered")
			if start == "upgrade" {
				// Apply the real chain up to the version before the legacy
				// URI columns were dropped, and seed an existing space.
				schema, err := dialectMigrations(db.Sqlite)
				require.NoError(t, err)
				provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, schema)
				require.NoError(t, err)
				_, err = provider.UpTo(
					context.WithValue(ctx, pearMigrationContextKey{}, d),
					20261127194156,
				)
				require.NoError(t, err)
				require.True(t, d.Migrator().HasColumn("space_records", "space"))
				require.NoError(t, d.Exec(
					`INSERT INTO spaces (owner, type, skey) VALUES (?, ?, 'existing')`,
					owner,
					collection,
				).Error)
			}

			// A committed sync registration makes the deletion path eligible
			// for live delivery. The probe must neither queue it nor remove
			// the registration, even when its data changes commit.
			setup := goose.NewGoMigration(
				seed,
				&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
					mc, err := GetPearMigrationContext(ctx, tx)
					require.NoError(t, err)
					_, err = mc.Spaces.CreateSpace(
						ctx,
						owner,
						collection,
						"registered",
						spaces.Policy{Type: spaces.PolicyRelationSpace},
					)
					require.NoError(t, err)
					store, err := notify.NewStore(mc.DB)
					require.NoError(t, err)
					const endpoint = "https://syncer.test"
					before := trace.notificationQueries.Load()
					require.NoError(t, store.Register(
						ctx,
						notify.NamespaceHabitat,
						registered,
						"",
						endpoint,
						endpoint,
						time.Now().Add(time.Hour),
					))
					require.Greater(t, trace.notificationQueries.Load(), before)
					return nil
				}},
				nil,
			)

			payload, err := spaces.MarshalRecord(
				map[string]any{"$type": collection, "text": "synthetic"},
			)
			require.NoError(t, err)
			errRollback := errors.New("roll back probe")
			rollback := true
			migration := goose.NewGoMigration(
				probe,
				&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
					mc, err := GetPearMigrationContext(ctx, tx)
					require.NoError(t, err)
					queriesBefore := trace.notificationQueries.Load()
					// Both SQL and spaces methods must use the same transaction.
					require.NoError(
						t,
						mc.DB.Exec(
							`INSERT INTO spaces (owner, type, skey, policy) VALUES (?, ?, 'probe', ?)`,
							owner,
							collection,
							[]byte(`{"$type":"network.habitat.relationspace.policy"}`),
						).Error,
					)
					space := habitat_syntax.ConstructSpaceURI(owner, collection, "probe")
					_, _, err = mc.Spaces.PutRecord(ctx, space, owner, collection, "test", payload)
					require.NoError(t, err)
					require.NoError(t, mc.Spaces.RemoveWriter(ctx, space, owner))
					require.NoError(t, mc.Spaces.DeleteSpace(ctx, registered))
					require.Equal(t, queriesBefore, trace.notificationQueries.Load(),
						"store operations must not look up registrations or queue live delivery")
					var count int64
					require.NoError(
						t,
						mc.DB.Table("space_records").Where("rkey = 'test'").Count(&count).Error,
					)
					require.EqualValues(t, 1, count, "SQL sees the store write before commit")
					if rollback {
						return errRollback
					}
					return nil
				}},
				nil,
			)

			count := func(table, predicate string, want int, args ...any) {
				t.Helper()
				var got int64
				require.NoError(t, d.Table(table).Where(predicate, args...).Count(&got).Error)
				require.EqualValues(t, want, got, table, predicate)
			}
			require.ErrorIs(t, run(ctx, d, setup, migration), errRollback)
			require.False(t, d.Migrator().HasColumn("space_records", "space"))
			count("spaces", "skey = 'probe'", 0)
			count("spaces", "skey = 'registered'", 1)
			count("space_records", "rkey = 'test'", 0)
			count("space_repos", "space_skey = 'probe'", 0)
			count("deleted_spaces", "skey = 'registered'", 0)
			count("goose_db_version", "version_id = ?", 0, probe)
			count("space_deleted_deliveries", "1 = 1", 0)

			rollback = false
			require.NoError(t, run(ctx, d, setup, migration))
			count("spaces", "skey = 'probe'", 1)
			count("spaces", "skey = 'registered'", 0)
			count("space_records", "rkey = 'test'", 1)
			count("space_repos", "space_skey = 'probe' AND removed", 1)
			count("deleted_spaces", "skey = 'registered'", 1)
			count("goose_db_version", "version_id = ? AND is_applied", 1, probe)
			count("registrations", "space_skey = 'registered'", 1)
			count("space_deleted_deliveries", "1 = 1", 0)
			if start == "upgrade" {
				count("spaces", "skey = 'existing'", 1)
				store, err := spaces.NewStore(d, spaces.Notifiers{})
				require.NoError(t, err)
				existing := habitat_syntax.ConstructSpaceURI(owner, collection, "existing")
				policy, err := store.GetSpacePolicy(ctx, existing)
				require.NoError(t, err)
				require.Equal(t, spaces.PolicyRelationSpace, policy.Type)
			}
		})
	}
}

// Watch for notification work even if no delivery is ultimately queued.
type migrationTrace struct {
	logger.Interface
	notificationQueries atomic.Int64
}

func (l *migrationTrace) Trace(
	ctx context.Context,
	begin time.Time,
	fc func() (string, int64),
	err error,
) {
	query, rows := fc()
	if strings.Contains(query, "registrations") || strings.Contains(query, "space_webhooks") ||
		strings.Contains(query, "space_deleted_deliveries") {
		l.notificationQueries.Add(1)
	}
	l.Interface.Trace(ctx, begin, func() (string, int64) { return query, rows }, err)
}

func TestGetPearMigrationContextOutsideRun(t *testing.T) {
	_, err := GetPearMigrationContext(t.Context(), nil)
	require.Error(t, err)
}
