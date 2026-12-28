package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upGrantSetShared,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantSetShared gives every group's member role the rpc: permission for
// network.habitat.credential.setShared, which new groups' member roles are
// created with, so members of existing groups can share their own
// connections with the group's connectors. It is safe to run again, and its
// down does nothing, as in upGrantBuiltinMethods.
func upGrantSetShared(ctx context.Context, tx *sql.Tx) error {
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
