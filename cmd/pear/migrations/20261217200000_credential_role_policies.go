package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upCredentialRolePolicies,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upCredentialRolePolicies gives every group's admin role the credential
// policy new groups are created with, so its admins can grant credentials as
// soon as apps may ask for them. An admin role that already has a policy, even
// an empty one, or that the group has deleted, is left alone, so this is safe
// to run again. Its down does nothing: the policy is also what new groups get.
func upCredentialRolePolicies(ctx context.Context, tx *sql.Tx) error {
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
