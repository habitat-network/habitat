package migrations

import (
	"context"
	"database/sql"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/atgrp"
)

func init() {
	goose.AddMigrationContext(
		upGrantSetShared,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// memberMethodsBeforeSetShared are the methods member roles were created with
// until network.habitat.credential.setShared was added to them.
var memberMethodsBeforeSetShared = []string{
	"network.habitat.credential.disconnect",
	"network.habitat.credential.listConnections",
	"network.habitat.credential.listProviders",
	"network.habitat.llm.listConnections",
	"network.habitat.mcp.debug",
	"network.habitat.mcp.disconnectServer",
	"network.habitat.mcp.listServers",
	"network.habitat.mcp.search",
	"network.habitat.mcp.startAuthorization",
	"network.habitat.relationship.checkSpaceRelation",
	"network.habitat.relationship.checkUserRelation",
	"network.habitat.relationship.deleteRelation",
	"network.habitat.relationship.listRelatedSpaces",
	"network.habitat.relationship.listRelations",
	"network.habitat.relationship.resolveRelations",
	"network.habitat.relationship.resolveSpaces",
	"network.habitat.relationship.setSpaceRelation",
	"network.habitat.relationship.setUserRelation",
}

// upGrantSetShared gives the member role of every group the rpc: permission
// for network.habitat.credential.setShared, which new groups' member roles are
// created with, so members of existing groups can share their own connections
// with the group's connectors. Every member, admins too, holds that role. One
// that its group took a method from is left as it is, so nobody regains what
// an admin took away. It is safe to run again, and its down does nothing.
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
	groups := atgrp.NewStore(mc.DB, mc.Spaces)
	return eachGroup(ctx, mc, func(group syntax.DID) error {
		return groups.GrantMemberMethod(ctx, group,
			"network.habitat.credential.setShared", memberMethodsBeforeSetShared)
	})
}
