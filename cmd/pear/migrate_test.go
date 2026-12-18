package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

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

	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, cmd.Run(ctx, append([]string{"pear", "migrate"}, testFlags(t, dsn)...)))

	d, err = db.New(dsn)
	require.NoError(t, err)
	var assignees int64
	require.NoError(t, d.Table("role_assignees").Where("group_did = ?", group).
		Count(&assignees).Error)
	require.NotZero(t, assignees, "the backfill projected the group's roles")
}

// pear migrate drops credential integrations without carrying data over:
// mcp connections and OAuth MCP servers go; other connections and token
// servers stay.
func TestMigrateDeletesMCPOAuthData(t *testing.T) {
	ctx := t.Context()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	d, err := db.New(dsn)
	require.NoError(t, err)
	sqlDB, err := d.DB()
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB,
		os.DirFS("migrations/sqlite"))
	require.NoError(t, err)
	// The last version before credential_clients.
	_, err = provider.UpTo(ctx, 20261218040519)
	require.NoError(t, err)

	const org = "did:web:org.example.com"
	now := time.Now()
	for _, c := range []struct{ id, provider, member string }{
		{"c-mcp", "mcp", "did:plc:member"},
		{"c-openai", "openai.com", ""},
	} {
		require.NoError(t, d.Exec(
			"INSERT INTO credential_connections (id, org_did, member_did, provider, name,"+
				" status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'active', ?, ?)",
			c.id, org, c.member, c.provider, c.id, now, now,
		).Error)
	}
	for _, s := range []struct{ name, authType string }{
		{"linear", "oauth"}, {"github", "token"},
	} {
		require.NoError(t, d.Exec(
			"INSERT INTO mcp_servers (org_did, name, url, auth_type, generation, created_at,"+
				" updated_at) VALUES (?, ?, 'https://mcp.example.com/mcp', ?, 'g', ?, ?)",
			org, s.name, s.authType, now, now,
		).Error)
	}
	require.NoError(t, sqlDB.Close())

	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, cmd.Run(ctx, append([]string{"pear", "migrate"}, testFlags(t, dsn)...)))

	d, err = db.New(dsn)
	require.NoError(t, err)
	var conns, servers []string
	require.NoError(t, d.Table("credential_connections").Pluck("id", &conns).Error)
	require.Equal(t, []string{"c-openai"}, conns)
	require.NoError(t, d.Table("mcp_servers").Pluck("name", &servers).Error)
	require.Equal(t, []string{"github"}, servers)
}

// pear migrate moves LLM connections' legacy API keys into the credential
// store, so their orgs keep chatting.
func TestMigrateMovesLegacyLLMKeys(t *testing.T) {
	ctx := t.Context()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	flags := append([]string{"pear", "migrate"}, testFlags(t, dsn)...)
	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, cmd.Run(ctx, flags))

	d, err := db.New(dsn)
	require.NoError(t, err)
	const org = "did:web:org.example.com"
	enc, err := encrypt.EncryptCBOR("sk-legacy", encrypt.TestKey)
	require.NoError(t, err)
	require.NoError(t, d.Exec(
		"INSERT INTO llm_connections (org_did, name, provider, model, api_key_enc, created_at,"+
			" updated_at) VALUES (?, 'gpt', 'openai', 'gpt-4o', ?, ?, ?)",
		org, enc, time.Now(), time.Now(),
	).Error)
	sqlDB, err := d.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	cmd = &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, cmd.Run(ctx, flags))

	d, err = db.New(dsn)
	require.NoError(t, err)
	var credID string
	require.NoError(t, d.Raw("SELECT credential_id FROM llm_connections WHERE name = 'gpt'").
		Scan(&credID).Error)
	require.NotEmpty(t, credID)
	var conns int64
	require.NoError(t, d.Table("credential_connections").
		Where("org_did = ? AND member_did = '' AND name = ?", org, "llm:gpt").
		Count(&conns).Error)
	require.EqualValues(t, 1, conns)
}
