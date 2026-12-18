package migrations

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
)

// Gemini connections, stored under google.com, move to ai.google.dev; other
// providers' connections are untouched, and a second run changes nothing.
// Down moves them back.
func TestRenameGeminiProviderMigration(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))

	now := time.Now().UTC()
	for _, row := range []struct{ id, provider string }{
		{"gemini", "google.com"},
		{"openai", "openai.com"},
	} {
		require.NoError(t, d.Exec(
			`INSERT INTO credential_connections
			 (id, org_did, provider, name, status, created_at, updated_at)
			 VALUES (?, 'did:plc:org', ?, ?, 'active', ?, ?)`,
			row.id, row.provider, row.id, now, now,
		).Error)
	}

	for range 2 {
		require.NoError(t, renameProvider(ctx, d, "google.com", "ai.google.dev"))
	}
	require.Equal(t, map[string]string{"gemini": "ai.google.dev", "openai": "openai.com"},
		connectionProviders(t, d))
	require.NoError(t, renameProvider(ctx, d, "ai.google.dev", "google.com"))
	require.Equal(t, map[string]string{"gemini": "google.com", "openai": "openai.com"},
		connectionProviders(t, d))
}

// connectionProviders maps each connection's ID to its provider.
func connectionProviders(t *testing.T, d *gorm.DB) map[string]string {
	t.Helper()
	providers := map[string]string{}
	rows, err := d.Raw(`SELECT id, provider FROM credential_connections`).Rows()
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	for rows.Next() {
		var id, provider string
		require.NoError(t, rows.Scan(&id, &provider))
		providers[id] = provider
	}
	require.NoError(t, rows.Err())
	return providers
}
