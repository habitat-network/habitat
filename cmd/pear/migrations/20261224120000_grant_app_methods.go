package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upGrantAppMethods,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantAppMethods gives every group's admin role the rpc: permissions to
// install, pause and remove apps, and its admin and member roles the one to
// list them, which new groups' roles are created with. It is safe to run
// again, and its down does nothing, as in upGrantBuiltinMethods.
func upGrantAppMethods(ctx context.Context, tx *sql.Tx) error {
	// As in upGrantBuiltinMethods: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	if mc.Spaces == nil {
		return nil
	}
	return grantBuiltinMethods(ctx, mc)
}
