package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upBackfillSpaceRecordValueJSONAgain,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upBackfillSpaceRecordValueJSONAgain re-runs the backfill right before the
// CBOR column is dropped, so rows written by an older binary between the first
// backfill and this release (which left value_json NULL) don't lose their
// value. The table is keyed by the space's parts by now.
func upBackfillSpaceRecordValueJSONAgain(ctx context.Context, tx *sql.Tx) error {
	return backfillSpaceRecordValueJSON(ctx, tx, []string{
		"space_owner", "space_type", "space_skey", "repo", "collection", "rkey",
	})
}
