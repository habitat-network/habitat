package bridgetest

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
)

func newMinter(t *testing.T) (*FakeMinter, *emaildomain.Store, *gorm.DB) {
	t.Helper()
	db := db_testutil.NewDB(t, emaildomain.Models())
	emails, err := emaildomain.NewStore(db)
	require.NoError(t, err)
	require.NoError(t, emails.CreateDomainMapping(t.Context(), Domain, "did:plc:org",
		emaildomain.LoginMethodGoogle))
	return NewFakeMinter(emails), emails, db
}

func TestFakeMinterMintsUnderTheMappedOrg(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, emails, _ := newMinter(t)
	email := emaildomain.Email("new@" + Domain)

	id, err := m.ResolveEmailIdentity(ctx, email)
	require.NoError(t, err)
	did, ok, err := emails.GetDID(ctx, email)
	require.NoError(t, err)
	require.True(t, ok, "the minted identity is provisioned")
	require.Equal(t, did, id.DID)

	again, err := m.ResolveEmailIdentity(ctx, email)
	require.NoError(t, err)
	require.Equal(t, id.DID, again.DID, "a second call returns the same identity")
	require.Equal(t, 2, m.Calls())
}

func TestFakeMinterReturnsProvisionedIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, emails, _ := newMinter(t)
	email := emaildomain.Email("ana@elsewhere.org")
	require.NoError(t, emails.Provision(ctx, email, "did:plc:otherorg", "did:plc:ana"))

	id, err := m.ResolveEmailIdentity(ctx, email)
	require.NoError(t, err)
	require.Equal(t, "did:plc:ana", id.DID.String(), "whatever its org")
}

func TestFakeMinterRefusesUnmappedDomain(t *testing.T) {
	t.Parallel()
	m, _, _ := newMinter(t)
	_, err := m.ResolveEmailIdentity(t.Context(), "someone@unmapped.org")
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
	require.Equal(t, 1, m.Calls())
}

func TestFakeMinterReturnsStoreErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, table := range []string{"member_emails", "domain_mappings"} {
		m, _, db := newMinter(t)
		require.NoError(t, db.Migrator().DropTable(table))
		_, err := m.ResolveEmailIdentity(ctx, "someone@"+Domain)
		require.Error(t, err, "without %s", table)
	}
}
