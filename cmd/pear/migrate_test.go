package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// pear migrate brings a database from before the access tables up to date,
// though older Go migrations write records on the way, and leaves the access
// tables filled.
func TestMigrateFromBeforeAccessTables(t *testing.T) {
	ctx := t.Context()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	d, err := db.New(dsn)
	require.NoError(t, err)
	sqlDB, err := d.DB()
	require.NoError(t, err)
	// Up to the last version before grantBuiltinMethods, which writes role
	// records through pear's spaces store.
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB,
		os.DirFS("migrations/sqlite"))
	require.NoError(t, err)
	_, err = provider.UpTo(ctx, 20261211195959)
	require.NoError(t, err)

	// A group whose member role predates the built-in methods.
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	groups := atgrp.NewStore(d, store)
	const group, member = syntax.DID("did:plc:group"), syntax.DID("did:plc:member")
	_, err = store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	require.NoError(t, groups.Bootstrap(ctx, group, member))
	_, _, err = store.PutRecord(ctx, atgrp.MembersSpace(group), group,
		atgrp.RoleCollection, atgrp.MemberRole,
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
			DisplayName: "Member", Default: true,
		}))
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	key := base64.StdEncoding.EncodeToString(encrypt.TestKey)
	signingKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, cmd.Run(ctx, []string{
		"pear", "migrate",
		"--domain=localhost",
		"--db=" + dsn,
		"--pds_cred_encrypt_key=" + key,
		"--oauth_server_secret=" + key,
		"--oauth_client_secret=" + key,
		"--space_signing_key=" + signingKey.Multibase(),
	}))

	d, err = db.New(dsn)
	require.NoError(t, err)
	var assignees int64
	require.NoError(t, d.Table("role_assignees").Where("group_did = ?", group).
		Count(&assignees).Error)
	require.NotZero(t, assignees, "the backfill projected the group's roles")
}
