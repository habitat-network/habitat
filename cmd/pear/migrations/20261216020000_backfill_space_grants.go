package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upBackfillSpaceGrants,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upBackfillSpaceGrants fills the access tables, created empty by the
// access_tables schema migration, from every space's policy, member list,
// relation records and group roles. From here on the access projector keeps
// them in step inside each change's transaction.
//
// It rebuilds the tables whole, so it is safe to run again. Its down does
// nothing: the schema migration's down drops the tables.
func upBackfillSpaceGrants(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	return backfillSpaceGrants(ctx, mc)
}

func backfillSpaceGrants(ctx context.Context, mc PearMigrationContext) error {
	if mc.Access == nil {
		return nil
	}
	return mc.Access.ProjectAll(ctx, mc.DB)
}
