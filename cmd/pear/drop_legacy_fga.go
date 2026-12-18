package main

import (
	"context"

	"github.com/urfave/cli/v3"

	"github.com/habitat-network/habitat/cmd/pear/migrations"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// dropLegacyFGACommand deletes OpenFGA's tables (on SQLite, its database file)
// once no migration reads them. Run it by hand, once, after a release in
// which `pear migrate` has completed the member lists from them (see
// migrations/README.md); running it again does nothing.
func dropLegacyFGACommand() *cli.Command {
	return &cli.Command{
		Name:   "drop-legacy-fga",
		Usage:  "Delete the tables OpenFGA kept pear's relationship tuples in",
		Action: withTaskServices(dropLegacyFGA),
	}
}

func dropLegacyFGA(ctx context.Context, _ *cli.Command, s *services.Services) error {
	return migrations.DropLegacyFGA(ctx, s.Config.DB, s.DB)
}
