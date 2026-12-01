package migrations

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"slices"

	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/atgrp"
)

func init() {
	goose.AddMigrationContext(
		upMigrateLegacyGroups,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upMigrateLegacyGroups gives every legacy community.opensocial group its
// org.atgrp equivalent: meta and members spaces, about, config, roles,
// memberships, confirmations, group space policies, inbox invites and
// spaceRelations naming the new members space. The legacy spaces and records
// stay until the legacy code is removed. A group that already has an org.atgrp
// members space is skipped, so this is safe to run again. Its down does
// nothing: the legacy records it read are untouched.
func upMigrateLegacyGroups(ctx context.Context, tx *sql.Tx) error {
	// goose runs globally registered Go migrations for every provider, including
	// fgastore's own, which has no pear context and nothing to migrate.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	// Schema-only databases, as in tests that only need the tables, have no
	// stores and no groups.
	if mc.Spaces == nil || mc.Relations == nil {
		return nil
	}
	return migrateLegacyGroups(ctx, mc)
}

func migrateLegacyGroups(ctx context.Context, mc PearMigrationContext) error {
	reports, err := atgrp.NewLegacyMigrator(mc.DB, mc.Spaces, mc.Relations(mc.DB)).MigrateAll(ctx)
	if err != nil {
		return err
	}
	for _, report := range reports {
		if report.Skipped {
			continue
		}
		slog.InfoContext(ctx, "migrated legacy group to org.atgrp",
			"group", report.Group,
			"members", report.Members,
			"confirmed", report.Confirmed,
			"group_spaces", len(report.GroupSpaces),
			"invites", report.Invites,
			"relations", report.Relations,
			"renamed_roles", slices.Sorted(maps.Keys(report.RenamedRoles)),
		)
	}
	return nil
}
