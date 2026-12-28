package credentials_test

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

// habitatClients is Habitat's client for the fake provider's app.
func habitatClients() credentials.Option {
	return credentials.WithClients(map[credentials.AppID]credentials.Client{
		"fake": {ID: "habitat", Secrets: map[string]string{"client_secret": "habitat-5ecret"}},
	})
}

func orgClient(clientID string) credentials.NewClient {
	return credentials.NewClient{
		App: "fake", ClientID: clientID,
		Secrets: map[string]string{"client_secret": "org-5ecret"}, Actor: alice,
	}
}

// begun connects in by redirect and returns the client Begin received and the
// connection made.
func begun(
	t *testing.T,
	s *credentials.Store,
	fake *credtest.FakeProvider,
	in credentials.ConnectInput,
) (credentials.BeginInput, credentials.Connection) {
	t.Helper()
	var got credentials.BeginInput
	fake.BeginFunc = func(b credentials.BeginInput) { got = b }
	state := startAndState(t, s, in)
	conn, err := s.CompleteConnection(t.Context(), in.Actor, state, url.Values{"code": {"c"}})
	require.NoError(t, err)
	return got, conn
}

func TestOrgClientBeatsHabitats(t *testing.T) {
	s, _, fake := newStore(t, habitatClients())
	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)

	got, conn := begun(t, s, fake, orgFormInput())
	require.Equal(t, "org", got.Client.ID)
	require.Equal(t, map[string]string{"client_secret": "org-5ecret"}, got.Client.Secrets)
	require.Equal(t, oc.ID, conn.Client)
}

func TestHabitatClientWhenOrgHasNone(t *testing.T) {
	s, _, fake := newStore(t, habitatClients())
	// Another org's client is not this org's.
	_, err := s.PutClient(t.Context(), orgB, orgClient("other"))
	require.NoError(t, err)

	got, conn := begun(t, s, fake, orgFormInput())
	require.Equal(t, "habitat", got.Client.ID)
	require.Empty(t, conn.Client)
}

func TestConnectionKeepsItsClient(t *testing.T) {
	s, _, fake := newStore(t, habitatClients())
	_, old := begun(t, s, fake, orgFormInput())

	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)

	// An expiring credential, so it can be refreshed.
	require.NoError(t, s.SaveCredential(t.Context(), old.ID, credentials.Credential{
		Data: []byte("t"), ExpiresAt: time.Now().Add(time.Hour),
	}))
	var refreshed credentials.Source
	fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		refreshed = src
		return src.Credential, nil
	}
	_, _, err = s.Fresh(t.Context(), orgA, old.ID, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, fake.RefreshCalls.Load())
	require.Equal(t, "habitat", refreshed.Client.ID)

	in := orgFormInput()
	in.Name = "second"
	got, second := begun(t, s, fake, in)
	require.Equal(t, "org", got.Client.ID)
	require.Equal(t, oc.ID, second.Client)
	_, src, err := s.LoadSource(t.Context(), orgA, second.ID)
	require.NoError(t, err)
	require.Equal(t, "org", src.Client.ID)
}

func TestNoClient(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithClients(nil))
	_, err := s.StartConnection(t.Context(), orgFormInput(), "https://pear/cb")
	require.ErrorIs(t, err, credentials.ErrNoClient)
	_, err = s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNoClient)
}

func TestRecordedClientGoneIsNotFound(t *testing.T) {
	s, db, _ := newStore(t)
	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)
	conn, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Equal(t, oc.ID, conn.Client)
	require.NoError(t, db.Exec("DELETE FROM credential_clients").Error)
	_, _, err = s.LoadSource(t.Context(), orgA, conn.ID)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestPutClientUpdate(t *testing.T) {
	s, db, _ := newStore(t)
	first, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)
	conn, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)

	rotated := orgClient("org")
	rotated.Secrets = map[string]string{"client_secret": "rotated"}
	rotated.Config = credentials.Params{"k": "v"}
	second, err := s.PutClient(t.Context(), orgA, rotated)
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, credentials.Params{"k": "v"}, second.Config)
	require.Equal(t, "client_update", lastEvent(t, s, orgA).Action)
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"client_secret": "rotated"}, src.Client.Secrets)

	// An empty secret keeps the stored one.
	_, err = s.PutClient(t.Context(), orgA, credentials.NewClient{App: "fake", ClientID: "org"})
	require.NoError(t, err)
	_, src, err = s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"client_secret": "rotated"}, src.Client.Secrets)

	_, err = s.PutClient(t.Context(), orgA, orgClient("another"))
	require.ErrorIs(t, err, credentials.ErrClientInUse)
	var n int64
	require.NoError(t, db.Table("credential_clients").Count(&n).Error)
	require.EqualValues(t, 1, n)
	list, err := s.ListClients(t.Context(), orgA)
	require.NoError(t, err)
	require.Equal(t, "org", list[0].ClientID)

	// Unused, the client ID may change.
	require.NoError(t, s.DeleteConnection(t.Context(), orgA, conn.ID, alice))
	moved, err := s.PutClient(t.Context(), orgA, orgClient("another"))
	require.NoError(t, err)
	require.Equal(t, "another", moved.ClientID)
}

func TestPutClientNeedsApp(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.PutClient(t.Context(), orgA, credentials.NewClient{ClientID: "x"})
	require.Error(t, err)
}

func TestDeleteClientInUse(t *testing.T) {
	s, _, _ := newStore(t)
	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)
	conn, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)

	require.ErrorIs(t, s.DeleteClient(t.Context(), orgA, oc.ID, alice), credentials.ErrClientInUse)
	require.ErrorIs(t, s.DeleteClient(t.Context(), orgB, oc.ID, alice), credentials.ErrNotFound)

	require.NoError(t, s.DeleteConnection(t.Context(), orgA, conn.ID, alice))
	require.NoError(t, s.DeleteClient(t.Context(), orgA, oc.ID, alice))
	ev := lastEvent(t, s, orgA)
	require.Equal(t, "client_delete", ev.Action)
	require.Equal(t, alice, ev.Actor)
	list, err := s.ListClients(t.Context(), orgA)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestListClientsNeverReturnsSecret(t *testing.T) {
	s, db, _ := newStore(t)
	secret := "hunter2-5ecret"
	created, err := s.PutClient(t.Context(), orgA, credentials.NewClient{
		App: "fake", ClientID: "org", Secrets: map[string]string{"client_secret": secret},
		Config: credentials.Params{"k": "v"}, Actor: alice,
	})
	require.NoError(t, err)
	require.True(t, created.HasSecret)
	require.Equal(t, "client_create", lastEvent(t, s, orgA).Action)

	list, err := s.ListClients(t.Context(), orgA)
	require.NoError(t, err)
	require.Len(t, list, 1)
	c := list[0]
	require.Equal(t, created, c)
	require.Equal(t, orgA, c.Org)
	require.Equal(t, credentials.AppID("fake"), c.App)
	require.Equal(t, "org", c.ClientID)
	require.True(t, c.HasSecret)
	require.NotContains(t, fmt.Sprintf("%#v", c), secret)

	var enc string
	require.NoError(t, db.Raw(
		"SELECT secret_enc FROM credential_clients WHERE id = ?", c.ID,
	).Scan(&enc).Error)
	require.NotEmpty(t, enc)
	require.NotContains(t, enc, secret)
}

func TestBeginReceivesMember(t *testing.T) {
	s, _, fake := newStore(t, habitatClients())
	org := formInput()
	org.Member, org.Actor = "", alice
	got, _ := begun(t, s, fake, org)
	require.Equal(t, syntax.DID(""), got.Member)

	got, _ = begun(t, s, fake, formInput())
	require.Equal(t, member, got.Member)
}

func TestReconnectUsesOrgClient(t *testing.T) {
	s, _, _ := newStore(t)
	conn, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Empty(t, conn.Client)
	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)

	in := orgFormInput()
	in.Reconnect = conn.ID
	again, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t2"})
	require.NoError(t, err)
	require.Equal(t, conn.ID, again.ID)
	require.Equal(t, oc.ID, again.Client)
}

// orgFormInput is formInput for the org's connection: a member's form on a
// provider with a redirect too uses no client unless it names one.
func orgFormInput() credentials.ConnectInput {
	in := formInput()
	in.Member = ""
	return in
}

func TestPutClientOverlaysSecrets(t *testing.T) {
	s, _, _ := newStore(t)
	in := orgClient("org")
	in.Secrets = map[string]string{"client_secret": "cs", "signing_secret": "sign"}
	_, err := s.PutClient(t.Context(), orgA, in)
	require.NoError(t, err)
	conn, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)

	// One secret is rotated; the other, not sent or sent empty, is kept.
	in.Secrets = map[string]string{"client_secret": "rotated", "signing_secret": ""}
	_, err = s.PutClient(t.Context(), orgA, in)
	require.NoError(t, err)
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t,
		map[string]string{"client_secret": "rotated", "signing_secret": "sign"},
		src.Client.Secrets)
}

func TestOrgClientSecretNames(t *testing.T) {
	s, _, _ := newStore(t)
	in := orgClient("org")
	in.Secrets = map[string]string{"signing_secret": "sign", "client_secret": "cs"}
	oc, err := s.PutClient(t.Context(), orgA, in)
	require.NoError(t, err)

	names, err := s.OrgClientSecretNames(t.Context(), orgA, oc.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"client_secret", "signing_secret"}, names)

	// Another org's client is not this org's.
	_, err = s.OrgClientSecretNames(t.Context(), orgB, oc.ID)
	require.ErrorIs(t, err, credentials.ErrNotFound)

	bare, err := s.PutClient(t.Context(), orgB, credentials.NewClient{App: "fake", ClientID: "x"})
	require.NoError(t, err)
	names, err = s.OrgClientSecretNames(t.Context(), orgB, bare.ID)
	require.NoError(t, err)
	require.Empty(t, names)
}

// A different client ID is a different app at the vendor, whose secrets the
// old ones are not.
func TestPutClientNewIDDropsSecrets(t *testing.T) {
	for name, tc := range map[string]struct{ sent, want map[string]string }{
		"blank secrets": {sent: nil, want: nil},
		"one secret": {
			sent: map[string]string{"client_secret": "new"},
			want: map[string]string{"client_secret": "new"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, fake := newStore(t)
			in := orgClient("org")
			in.Secrets = map[string]string{"client_secret": "cs", "signing_secret": "sign"}
			_, err := s.PutClient(t.Context(), orgA, in)
			require.NoError(t, err)

			in.ClientID, in.Secrets = "another", tc.sent
			moved, err := s.PutClient(t.Context(), orgA, in)

			require.NoError(t, err)
			require.Equal(t, tc.want != nil, moved.HasSecret)
			got, _ := begun(t, s, fake, orgFormInput())
			require.Equal(t, "another", got.Client.ID)
			require.Equal(t, tc.want, got.Client.Secrets)
		})
	}
}

func TestPutClientReplacesUnreadableSecrets(t *testing.T) {
	s, db, fake := newStore(t)
	oc, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE credential_clients SET secret_enc = 'garbage'").Error)
	_, err = s.OrgClientSecretNames(t.Context(), orgA, oc.ID)
	require.ErrorIs(t, err, credentials.ErrSecretUnreadable)

	in := orgClient("org")
	in.Secrets = map[string]string{"client_secret": "repaired"}
	_, err = s.PutClient(t.Context(), orgA, in)

	require.NoError(t, err)
	got, _ := begun(t, s, fake, orgFormInput())
	require.Equal(t, in.Secrets, got.Client.Secrets)
}
