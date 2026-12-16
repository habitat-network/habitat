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
	fake := credtest.NewFake("fake", "api.example.com")
	reg, err := credentials.NewRegistry(fake)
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
	s, err := credentials.NewStore(
		db,
		encrypt.TestSealer(t),
		kvtestutil.NewEncrypted(t),
		reg,
		opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s, db
}

func TestPutIntegrationHidesSecret(t *testing.T) {
	s, db, _ := newStore(t)
	in, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake",
		Name:     "app",
		ClientID: "cid",
		Scopes:   []string{"a", "b"},
		Config: credentials.Params{
			"k": "v",
		},
		Secret: credentials.IntegrationSecret("hunter2-secret"),
	})
	require.NoError(t, err)
	require.True(t, in.HasSecret)
	require.Equal(t, []string{"a", "b"}, in.Scopes)

	list, err := s.ListIntegrations(t.Context(), orgA)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.True(t, list[0].HasSecret)
	require.Equal(t, credentials.Params{"k": "v"}, list[0].Config)

	var enc string
	require.NoError(t, db.Raw("SELECT secret_enc FROM credential_integrations WHERE id = ?", in.ID).
		Scan(&enc).Error)
	require.NotEmpty(t, enc)
	require.NotContains(t, enc, "hunter2-secret")
}

func TestPutIntegrationKeepsSecretWhenEmpty(t *testing.T) {
	s, db, _ := newStore(t)
	first, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake", Name: "app", ClientID: "one", Secret: credentials.IntegrationSecret("s"),
	})
	require.NoError(t, err)
	second, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake", Name: "app", ClientID: "two",
	})
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "two", second.ClientID)
	require.True(t, second.HasSecret)

	var n int64
	require.NoError(t, db.Table("credential_integrations").Count(&n).Error)
	require.EqualValues(t, 1, n)

	id, err := s.InsertConnection(t.Context(), orgA, "", "fake", second.ID, "c", nil,
		credentials.Credential{Data: []byte("tok")})
	require.NoError(t, err)
	_, src, err := s.LoadSource(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, credentials.IntegrationSecret("s"), src.Integration.Secret)
	require.Equal(t, "two", src.Integration.ClientID)
	require.Equal(t, []byte("tok"), src.Credential.Data)
}

func TestIntegrationUnknownProvider(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "nope", Name: "app",
	})
	require.ErrorIs(t, err, credentials.ErrUnknownProvider)
}

func TestConnectionOrgIsolation(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.InsertConnection(t.Context(), orgA, "", "fake", "", "c", nil,
		credentials.Credential{Data: []byte("tok")})
	require.NoError(t, err)

	got, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.True(t, got.HasCredential)
	require.Equal(t, credentials.StatusActive, got.Status)

	_, err = s.GetConnection(t.Context(), orgB, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	require.ErrorIs(t, s.DeleteConnection(t.Context(), orgB, id), credentials.ErrNotFound)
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
		"fake",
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
		"fake",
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
		"fake",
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
	a, err := s.InsertConnection(t.Context(), orgA, "", "fake", "", "a", nil,
		credentials.Credential{Data: []byte("tok-a")})
	require.NoError(t, err)
	b, err := s.InsertConnection(t.Context(), orgA, "", "fake", "", "b", nil,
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

func TestDeleteIntegrationInUse(t *testing.T) {
	s, _, _ := newStore(t)
	in, err := s.PutIntegration(
		t.Context(),
		orgA,
		credentials.NewIntegration{Provider: "fake", Name: "app"},
	)
	require.NoError(t, err)
	id, err := s.InsertConnection(
		t.Context(),
		orgA,
		"",
		"fake",
		in.ID,
		"c",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)

	require.ErrorIs(
		t,
		s.DeleteIntegration(t.Context(), orgA, in.ID),
		credentials.ErrIntegrationInUse,
	)
	require.ErrorIs(t, s.DeleteIntegration(t.Context(), orgB, in.ID), credentials.ErrNotFound)

	require.NoError(t, s.DeleteConnection(t.Context(), orgA, id))
	require.NoError(t, s.DeleteIntegration(t.Context(), orgA, in.ID))
}

func TestPresetUsedWithoutIntegration(t *testing.T) {
	s, _, _ := newStore(
		t,
		credentials.WithPresets(map[credentials.ProviderID]credentials.IntegrationConfig{
			"fake": {ClientID: "preset", Secret: credentials.IntegrationSecret("ps")},
		}),
	)
	id, err := s.InsertConnection(
		t.Context(),
		orgA,
		"",
		"fake",
		"",
		"c",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)
	_, src, err := s.LoadSource(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, "preset", src.Integration.ClientID)
}

func TestDeleteConnectionRemovesGrants(t *testing.T) {
	s, db, _ := newStore(t)
	id, err := s.InsertConnection(
		t.Context(),
		orgA,
		"",
		"fake",
		"",
		"c",
		nil,
		credentials.Credential{},
	)
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO credential_grants (connection_id, consumer, actions, granted_by, created_at) VALUES (?, 'pear:mcp-gateway', '[]', '', CURRENT_TIMESTAMP)",
		id,
	).Error)
	require.NoError(t, s.DeleteConnection(t.Context(), orgA, id))
	var n int64
	require.NoError(t, db.Table("credential_grants").Count(&n).Error)
	require.EqualValues(t, 0, n)
	_, err = s.GetConnection(t.Context(), orgA, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}
