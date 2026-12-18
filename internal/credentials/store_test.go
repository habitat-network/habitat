package credentials_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

const (
	orgA = syntax.DID("did:web:a.example.com")
	orgB = syntax.DID("did:web:b.example.com")
)

func newStore(
	t *testing.T,
	opts ...credentials.Option,
) (*credentials.Store, *gorm.DB, *credtest.FakeProvider) {
	t.Helper()
	fake := credtest.NewFake("fake.example", "api.example.com")
	reg, err := credentials.NewRegistry(fake.Provider())
	require.NoError(t, err)
	s, db := newStoreOn(t, reg, opts...)
	return s, db, fake
}

func newStoreWithRegistry(
	t *testing.T,
	reg *credentials.Registry,
	opts ...credentials.Option,
) *credentials.Store {
	t.Helper()
	s, _ := newStoreOn(t, reg, opts...)
	return s
}

func newStoreOn(
	t *testing.T,
	reg *credentials.Registry,
	opts ...credentials.Option,
) (*credentials.Store, *gorm.DB) {
	t.Helper()
	db := testutil.NewDB(t, credentials.Models())
	// Habitat has a client for the fake provider's app unless opts say
	// otherwise.
	s, err := credentials.NewStore(
		db,
		encrypt.TestSealer(t),
		kvtestutil.NewEncrypted(t),
		reg,
		append([]credentials.Option{habitatClients()}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s, db
}

func TestConnectionOrgIsolation(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "c", nil,
		credentials.Credential{Data: []byte("tok")})
	require.NoError(t, err)

	got, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.True(t, got.HasCredential)
	require.Equal(t, credentials.StatusActive, got.Status)

	_, err = s.GetConnection(t.Context(), orgB, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	require.ErrorIs(t, s.DeleteConnection(t.Context(), orgB, id, alice), credentials.ErrNotFound)
	list, err := s.ListConnections(t.Context(), orgB, "")
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestListConnectionsByMember(t *testing.T) {
	s, _, _ := newStore(t)
	member := syntax.DID("did:plc:alice")
	_, err := s.InsertConnection(
		t.Context(),
		orgA,
		"",
		"fake.example",
		"",
		"org",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)
	_, err = s.InsertConnection(
		t.Context(),
		orgA,
		member,
		"fake.example",
		"",
		"mine",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)
	_, err = s.InsertConnection(
		t.Context(),
		orgA,
		member,
		"fake.example",
		"",
		"mine",
		nil,
		credentials.Credential{},
	)
	require.ErrorIs(t, err, credentials.ErrNameTaken)

	orgConns, err := s.ListConnections(t.Context(), orgA, "")
	require.NoError(t, err)
	require.Len(t, orgConns, 1)
	require.Equal(t, "org", orgConns[0].Name)
	mine, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Len(t, mine, 1)
	require.Equal(t, "mine", mine[0].Name)
}

func TestCiphertextBoundToRow(t *testing.T) {
	s, db, _ := newStore(t)
	a, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "a", nil,
		credentials.Credential{Data: []byte("tok-a")})
	require.NoError(t, err)
	b, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "b", nil,
		credentials.Credential{Data: []byte("tok-b")})
	require.NoError(t, err)

	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET credential_enc = (SELECT credential_enc FROM credential_connections WHERE id = ?) WHERE id = ?",
		a,
		b,
	).Error)

	_, _, err = s.LoadSource(t.Context(), orgA, b)
	require.Error(t, err)
	_, _, err = s.LoadSource(t.Context(), orgA, a)
	require.NoError(t, err)
}

func TestDeleteConnection(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.InsertConnection(
		t.Context(),
		orgA,
		"",
		"fake.example",
		"",
		"c",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)
	require.NoError(t, s.DeleteConnection(t.Context(), orgA, id, alice))
	_, err = s.GetConnection(t.Context(), orgA, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}
