package main

import (
	"context"

	"github.com/urfave/cli/v3"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/pear/services"
)

// reprojectAccessCommand rebuilds the access tables from every space's policy,
// member list, relation records and group roles, in one transaction. pear
// keeps them in step as things change; run this after fixing a bug in how a
// policy states its grants, or to repair tables that drifted.
func reprojectAccessCommand() *cli.Command {
	return &cli.Command{
		Name:   "reproject-access",
		Usage:  "Rebuild the access tables from every space's current policy and records",
		Action: withTaskServices(reprojectAccess),
	}
}

func reprojectAccess(ctx context.Context, _ *cli.Command, s *services.Services) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.Access.ProjectAll(ctx, tx)
	})
}
