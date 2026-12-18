package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upGrantCredentialMethods,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantCredentialMethods adds the credential methods (listProviders,
// listConnections, disconnect, listClients and deleteClient) to every group's
// admin and member roles, which were saved before those methods existed. A
// role that already grants them, or that the group has deleted, is left alone,
// so this is safe to run again. Its down does nothing: the grant is also what
// new groups' roles are created with.
func upGrantCredentialMethods(ctx context.Context, tx *sql.Tx) error {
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
