package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upGrantBridgeLinkMethods,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantBridgeLinkMethods gives every group's admin and member roles the
// bridge account-link methods (network.habitat.bridge.startAccountLink,
// unlinkAccount and listAccountLinks), which member roles are now created
// with. Without it, members of groups made before could not link their source
// accounts. It runs upGrantBuiltinMethods's grant again, which leaves alone a
// role that holds the permission already or that the group has deleted.
func upGrantBridgeLinkMethods(ctx context.Context, tx *sql.Tx) error {
	return upGrantBuiltinMethods(ctx, tx)
}
