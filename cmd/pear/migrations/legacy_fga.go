package migrations

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
)

// legacyFGATables are the tables OpenFGA created in pear's Postgres database:
// its own schema, and the table its goose migrations were tracked in.
var legacyFGATables = []string{
	"tuple",
	"authorization_model",
	"store",
	"assertion",
	"changelog",
	"fga_goose_db_version",
}

// legacyFGAPath is the file OpenFGA kept its SQLite store in, beside pear's
// database at dsn.
func legacyFGAPath(dsn string) string {
	return strings.TrimPrefix(dsn, "sqlite://") + ".fga.db"
}

// DropLegacyFGA deletes what OpenFGA left behind once pear no longer reads it:
// on Postgres its tables in main, on SQLite its own database file. It is run by
// hand after the release whose migrations last read those tables, never by
// `pear migrate`, and a second run finds nothing left to delete.
func DropLegacyFGA(ctx context.Context, dsn string, main *gorm.DB) error {
	if db.ParseDialect(dsn) == db.Sqlite {
		path := legacyFGAPath(dsn)
		// SQLite's write-ahead log and shared memory files go with it.
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove legacy fga store %q: %w", p, err)
			}
		}
		return nil
	}
	return main.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, table := range legacyFGATables {
			if err := tx.Exec(`DROP TABLE IF EXISTS "` + table + `"`).Error; err != nil {
				return fmt.Errorf("drop legacy fga table %s: %w", table, err)
			}
		}
		return nil
	})
}
