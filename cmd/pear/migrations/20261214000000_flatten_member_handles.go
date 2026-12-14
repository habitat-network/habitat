package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upFlattenMemberHandles,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upFlattenMemberHandles rewrites the handles hive minted for members from
// "<member>.<org>" to "<member>-<org>", the form hive.MemberLabel mints now.
// The nested form put each member's handle two labels under the hive's
// domain, where no wildcard certificate covers it, so those handles never
// resolved over HTTPS. Only the handle changes: an identity's DID is its
// opaque id.
//
// An org's own handle has no dot and is left alone. A member whose new handle
// is already someone's keeps the old one, which goes on working exactly as it
// did. Its down does nothing: a hyphen doesn't say whether a handle was
// rewritten here or minted that way since.
func upFlattenMemberHandles(ctx context.Context, tx *sql.Tx) error {
	postgres, err := isPostgres(ctx, tx)
	if err != nil {
		return err
	}
	// Go migrations also run in tests that apply no schema migrations first.
	exists, err := tableExists(ctx, tx, "idents", postgres)
	if err != nil || !exists {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE idents
		SET handle = replace(handle, '.', '-'), updated_at = CURRENT_TIMESTAMP
		WHERE handle LIKE '%.%'
		AND NOT EXISTS (
			SELECT 1 FROM idents taken WHERE taken.handle = replace(idents.handle, '.', '-')
		)`)
	return err
}
