package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(upBackfillSpaceRecordValueJSON, downBackfillSpaceRecordValueJSON)
}

// backfillBatchSize bounds how many rows are held in memory at once.
const backfillBatchSize = 500

// upBackfillSpaceRecordValueJSON fills space_records.value_json from the CBOR
// in space_records.value for rows written before the column existed. Soft
// deleted rows are included, since reads that include them need the value too.
// Each pass converts the next batch of rows still missing a JSON value, so
// the migration is idempotent and rows written since the column was added
// are left alone.
func upBackfillSpaceRecordValueJSON(ctx context.Context, tx *sql.Tx) error {
	return backfillSpaceRecordValueJSON(ctx, tx, []string{"space", "repo", "collection", "rkey"})
}

// backfillSpaceRecordValueJSON is the backfill keyed by the given columns,
// which must identify a space_records row. Later schema migrations change
// which columns those are.
func backfillSpaceRecordValueJSON(ctx context.Context, tx *sql.Tx, key []string) error {
	postgres, err := isPostgres(ctx, tx)
	if err != nil {
		return err
	}
	// Go migrations also run in tests that apply no schema migrations first.
	exists, err := tableExists(ctx, tx, "space_records", postgres)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	set := "?"
	if postgres {
		set = "$1::jsonb"
	}
	for {
		n, err := backfillBatch(ctx, tx, set, postgres, key)
		if err != nil {
			return err
		}
		if n < backfillBatchSize {
			return nil
		}
	}
}

// backfillBatch converts one batch of rows and returns how many it converted.
func backfillBatch(
	ctx context.Context, tx *sql.Tx, set string, postgres bool, key []string,
) (int, error) {
	type row struct {
		key   []any
		value []byte
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT "+strings.Join(key, ", ")+", value FROM space_records "+
			"WHERE value_json IS NULL AND value IS NOT NULL LIMIT "+fmt.Sprint(backfillBatchSize))
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var batch []row
	for rows.Next() {
		r := row{key: make([]any, len(key))}
		dest := make([]any, 0, len(key)+1)
		for i := range r.key {
			dest = append(dest, &r.key[i])
		}
		dest = append(dest, &r.value)
		if err := rows.Scan(dest...); err != nil {
			return 0, err
		}
		batch = append(batch, r)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	_ = rows.Close()

	conds := make([]string, len(key))
	for i, col := range key {
		conds[i] = col + " = " + bind(postgres, i+2)
	}
	update := "UPDATE space_records SET value_json = " + set + " WHERE " +
		strings.Join(conds, " AND ")
	for _, r := range batch {
		record, err := atdata.UnmarshalCBOR(r.value)
		if err != nil {
			return 0, fmt.Errorf("decode cbor of %v: %w", r.key, err)
		}
		out, err := json.Marshal(record)
		if err != nil {
			return 0, fmt.Errorf("encode json of %v: %w", r.key, err)
		}
		if _, err := tx.ExecContext(
			ctx,
			update,
			append([]any{string(out)}, r.key...)...); err != nil {
			return 0, err
		}
	}
	return len(batch), nil
}

// downBackfillSpaceRecordValueJSON does nothing: the CBOR value is still
// stored, and the column's own migration drops value_json on the way down.
func downBackfillSpaceRecordValueJSON(context.Context, *sql.Tx) error { return nil }
