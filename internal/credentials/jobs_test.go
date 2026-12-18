package credentials_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

func TestRefreshIdle(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		if string(src.Credential.Data) == "fails" {
			return credentials.Credential{}, errors.New("source down")
		}
		return newCredential(src)
	}
	s := e.store(t)

	soon := e.conn(s, 2*time.Minute)
	// Within twice the five-minute margin, though not within the margin.
	withinTwice := e.conn(s, 7*time.Minute)
	later := e.conn(s, time.Hour)
	reauth := e.conn(s, 2*time.Minute)
	require.NoError(t, e.db.Table("credential_connections").Where("id = ?", reauth).
		Update("status", string(credentials.StatusNeedsReauth)).Error)
	failing, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "failing", nil,
		credentials.Credential{Data: []byte("fails"), ExpiresAt: refreshNow.Add(time.Minute)})
	require.NoError(t, err)

	refreshed, err := s.RefreshIdle(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, refreshed)

	data := func(id credentials.ConnectionID) string {
		t.Helper()
		_, src, err := s.LoadSource(t.Context(), orgA, id)
		require.NoError(t, err)
		return string(src.Credential.Data)
	}
	require.Equal(t, "new:"+oldRefreshToken, data(soon))
	require.Equal(t, "new:"+oldRefreshToken, data(withinTwice))
	require.Equal(t, oldRefreshToken, data(later))
	require.Equal(t, oldRefreshToken, data(reauth))
	require.Equal(t, "fails", data(failing))
	// soon, withinTwice and failing were tried; reauth and later were not.
	require.EqualValues(t, 3, e.fake.RefreshCalls.Load())
	conn, err := s.GetConnection(t.Context(), orgA, failing)
	require.NoError(t, err)
	require.Equal(t, "transient", conn.LastRefreshError)
}

func TestReencrypt(t *testing.T) {
	ctx := t.Context()
	db := testutil.NewDB(t, credentials.Models())
	flows := kvtestutil.NewEncrypted(t)
	fake := credtest.NewFake("fake.example", "api.example.com")
	reg, err := credentials.NewRegistry(fake.Provider())
	require.NoError(t, err)

	k, err := encrypt.GenerateKeyset()
	require.NoError(t, err)
	oldSealer, err := encrypt.NewSealer(k)
	require.NoError(t, err)
	old, err := credentials.NewStore(db, oldSealer, flows, reg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, old.Close()) })

	in, err := old.PutIntegration(ctx, orgA, credentials.NewIntegration{
		Provider: "fake.example", Name: "app", ClientID: "cid",
		Secret: credentials.IntegrationSecret("client-5ecret"),
	})
	require.NoError(t, err)
	var conns []credentials.ConnectionID
	for _, name := range []string{"a", "b", "c"} {
		id, err := old.InsertConnection(ctx, orgA, "", "fake.example", in.ID, name, nil,
			credentials.Credential{Data: []byte("token-" + name)})
		require.NoError(t, err)
		conns = append(conns, id)
	}
	// A ciphertext copied from another row cannot be opened: it is skipped.
	var donor string
	require.NoError(t, db.Table("credential_connections").Where("id = ?", conns[0]).
		Pluck("credential_enc", &donor).Error)
	broken, err := old.InsertConnection(ctx, orgA, "", "fake.example", "", "broken", nil,
		credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)
	require.NoError(t, db.Table("credential_connections").Where("id = ?", broken).
		Update("credential_enc", donor).Error)

	rotated, err := encrypt.RotateKeyset(k)
	require.NoError(t, err)
	sealer, err := encrypt.NewSealer(rotated)
	require.NoError(t, err)
	s, err := credentials.NewStore(db, sealer, flows, reg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })

	rewritten, err := s.Reencrypt(ctx)
	require.NoError(t, err)
	require.Equal(t, 4, rewritten, "three connections and one integration")

	var connEncs, secretEncs []string
	require.NoError(t, db.Table("credential_connections").Where("id <> ?", broken).
		Pluck("credential_enc", &connEncs).Error)
	require.NoError(t, db.Table("credential_integrations").
		Pluck("secret_enc", &secretEncs).Error)
	for _, enc := range append(connEncs, secretEncs...) {
		require.True(t, sealer.SealedWithPrimary(enc))
	}
	for i, id := range conns {
		_, src, err := s.LoadSource(ctx, orgA, id)
		require.NoError(t, err)
		require.Equal(t, "token-"+[]string{"a", "b", "c"}[i], string(src.Credential.Data))
		require.Equal(t, credentials.IntegrationSecret("client-5ecret"), src.Integration.Secret)
	}

	rewritten, err = s.Reencrypt(ctx)
	require.NoError(t, err)
	require.Zero(t, rewritten)
}
