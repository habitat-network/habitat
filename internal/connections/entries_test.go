package connections

import (
	"context"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	testGroup  = syntax.DID("did:plc:group")
	testMember = syntax.DID("did:plc:member")
)

// fakeRoles lets testMember use every credential of testGroup, and manage those
// of the providers in manages.
type fakeRoles struct {
	manages []string
	// err is what asking fails with.
	err error
}

func (f fakeRoles) AllowsCredential(
	_ context.Context, group, actor syntax.DID, provider, _ string, action scope.CredentialAction,
) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if group != testGroup || actor != testMember {
		return false, nil
	}
	return action != scope.CredentialManage || slices.Contains(f.manages, provider), nil
}

func (fakeRoles) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return actor == testMember, nil
}

func (fakeRoles) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{}, nil
}

func (fakeRoles) HasAppAccess(context.Context, syntax.DID, string) (bool, error) {
	return false, nil
}

func ids(connections []EntryConnection) []string {
	out := []string{}
	for _, c := range connections {
		out = append(out, c.ID)
	}
	return out
}

func TestCredentialEntriesStates(t *testing.T) {
	form := credentials.ConnectOption{
		Kind:   credentials.ConnectForm,
		Fields: []credentials.Field{{Name: "apiKey", Label: "API key", Secret: true}},
	}
	creds := testutil.Store{
		Conns: []credentials.Connection{testutil.Conn(testGroup, "c1", "ready.com")},
		Options: map[credentials.ProviderID]credentials.ConnectOption{
			"setup.com": form,
			"ready.com": form,
		},
		OptionErrs: map[credentials.ProviderID]error{
			"noclient.com": credentials.ErrNoClient,
			"nothing.com":  credentials.ErrNotFound,
		},
	}
	g := Grantable{
		Granted: []string{
			"credential:ready.com?action=proxy",
			"credential:setup.com?action=proxy",
			"credential:noclient.com?action=proxy",
			"credential:nothing.com?action=proxy",
		},
		Withheld: []string{"credential:withheld.com?action=proxy"},
	}
	manager := fakeRoles{manages: []string{
		"ready.com", "setup.com", "noclient.com", "nothing.com",
	}}
	s := &Service{roles: manager, store: creds}

	got, err := s.Entries(t.Context(), testGroup, testMember, g)
	require.NoError(t, err)
	byProvider := map[string]Entry{}
	var order []string
	for _, e := range got {
		byProvider[e.Provider] = e
		order = append(order, e.Provider)
	}
	require.Equal(t, []string{
		"noclient.com", "nothing.com", "ready.com", "setup.com", "withheld.com",
	}, order)

	ready := byProvider["ready.com"]
	require.Equal(t, EntryReady, ready.State)
	require.Equal(t, []EntryConnection{{ID: "c1", Name: "name c1"}}, ready.Connections)
	require.Equal(t, []string{"proxy"}, ready.Actions)
	require.Equal(t, "credential:ready.com?action=proxy", ready.Scope)
	require.Equal(t, &EntryConnect{
		Kind:   "form",
		Fields: []EntryField{{Name: "apiKey", Label: "API key", Secret: true}},
	}, ready.Connect, "a manager may connect another")

	setup := byProvider["setup.com"]
	require.Equal(t, EntryNeedsSetup, setup.State)
	require.Empty(t, setup.Connections)
	require.NotNil(t, setup.Connections)
	require.Equal(t, &EntryConnect{
		Kind:   "form",
		Fields: []EntryField{{Name: "apiKey", Label: "API key", Secret: true}},
	}, setup.Connect)

	none := byProvider["noclient.com"]
	require.Equal(t, EntryNeedsManager, none.State)
	require.Equal(t, "Set this provider up in settings first.", none.Note)
	require.Nil(t, none.Connect)

	nothing := byProvider["nothing.com"]
	require.Equal(t, EntryNeedsManager, nothing.State)
	require.Empty(t, nothing.Note)

	require.Equal(t, EntryUnavailable, byProvider["withheld.com"].State)
	require.Empty(t, byProvider["withheld.com"].Connections)
	require.Empty(t, byProvider["withheld.com"].Note, "the page says the roles can't grant it")

	t.Run("without manage a missing credential waits for a manager", func(t *testing.T) {
		s := &Service{roles: fakeRoles{}, store: creds}
		got, err := s.Entries(t.Context(), testGroup, testMember, g)
		require.NoError(t, err)
		for _, e := range got {
			switch e.Provider {
			case "setup.com":
				require.Equal(t, EntryNeedsManager, e.State)
				require.Nil(t, e.Connect)
			case "ready.com":
				require.Equal(t, EntryReady, e.State)
				require.Nil(t, e.Connect)
			}
		}
	})

	t.Run("a ready provider with no client offers no connect", func(t *testing.T) {
		creds := creds
		creds.OptionErrs = map[credentials.ProviderID]error{
			"ready.com": credentials.ErrNoClient,
		}
		s := &Service{roles: manager, store: creds}
		got, err := s.Entries(t.Context(), testGroup, testMember,
			Grantable{Granted: []string{"credential:ready.com?action=proxy"}})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, EntryReady, got[0].State)
		require.Nil(t, got[0].Connect)
		require.Empty(t, got[0].Note)
	})

	t.Run("without a store there are no entries", func(t *testing.T) {
		s := &Service{roles: fakeRoles{}}
		got, err := s.Entries(t.Context(), testGroup, testMember, g)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	})
}

func TestCredentialEntriesCarryProviderNameAndAccount(t *testing.T) {
	withAccount := testutil.Conn(testGroup, "c1", "drive.google.com")
	withAccount.Account = "ada@example.com"
	noAccount := testutil.Conn(testGroup, "c2", "drive.google.com")
	creds := testutil.Store{
		Conns: []credentials.Connection{withAccount, noAccount},
		Names: map[credentials.ProviderID]string{
			"drive.google.com": "Google Drive",
			"withheld.com":     "Withheld",
		},
	}
	g := Grantable{
		Granted:  []string{"credential:drive.google.com?action=proxy"},
		Withheld: []string{"credential:withheld.com?action=proxy"},
	}
	s := &Service{roles: fakeRoles{}, store: creds}

	got, err := s.Entries(t.Context(), testGroup, testMember, g)
	require.NoError(t, err)
	require.Len(t, got, 2)
	drive, withheld := got[0], got[1]
	require.Equal(t, "Google Drive", drive.ProviderName)
	require.Equal(t, []EntryConnection{
		{ID: "c1", Name: "name c1", Account: "ada@example.com"},
		{ID: "c2", Name: "name c2"},
	}, drive.Connections)
	require.Equal(t, "Withheld", withheld.ProviderName)
}

func TestCredentialEntriesListsOnlyLiveOrgConnections(t *testing.T) {
	revoked := testutil.Conn(testGroup, "c2", "x.com")
	revoked.Status = credentials.StatusRevoked
	creds := testutil.Store{Conns: []credentials.Connection{
		testutil.Conn(testGroup, "c1", "x.com"),
		revoked,
		testutil.Conn("did:plc:other", "c3", "x.com"),
		testutil.Conn(testGroup, "c4", "y.com"),
		func() credentials.Connection {
			c := testutil.Conn(testGroup, "c5", "x.com")
			c.Member = testMember
			return c
		}(),
	}}
	s := &Service{roles: fakeRoles{}, store: creds}
	got, err := s.Entries(t.Context(), testGroup, testMember,
		Grantable{Granted: []string{"credential:x.com?action=proxy"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"c1"}, ids(got[0].Connections))
}

func TestCredentialEntriesHonoursRolePolicyConnections(t *testing.T) {
	creds := testutil.Store{Conns: []credentials.Connection{
		testutil.Conn(testGroup, "c1", "adp.com"), testutil.Conn(testGroup, "c2", "adp.com"),
	}}
	s := &Service{roles: fakeRoles{}, store: creds}
	got, err := s.Entries(t.Context(), testGroup, testMember,
		Grantable{Granted: []string{"credential:adp.com?action=proxy&connection=c1"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"c1"}, ids(got[0].Connections))
}

func TestCredentialEntriesDropsUnsupportedAction(t *testing.T) {
	creds := testutil.Store{
		Conns: []credentials.Connection{testutil.Conn(testGroup, "c1", "x.com")},
		Unsupported: map[credentials.ProviderID][]credentials.Action{
			"x.com": {credentials.ActionToken},
		},
	}
	s := &Service{roles: fakeRoles{}, store: creds}
	got, err := s.Entries(t.Context(), testGroup, testMember,
		Grantable{Granted: []string{"credential:x.com?action=proxy&action=token"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"proxy"}, got[0].Actions)

	narrowed, err := narrowCredentials(
		[]string{"credential:x.com?action=proxy&action=token"}, got, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:x.com?action=proxy"}, narrowed)

	t.Run("a provider that serves none of them is unavailable", func(t *testing.T) {
		got, err := s.Entries(t.Context(), testGroup, testMember,
			Grantable{Granted: []string{"credential:x.com?action=token"}})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, EntryUnavailable, got[0].State)
		require.Equal(t, "This provider can't do what the app asked.", got[0].Note)
	})
}

func TestCredentialEntriesShareableIsReadyWithoutOrgConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		provider credentials.Provider
		scope    string
		want     bool
	}{
		"shareable":     {credentials.Provider{Shareable: true}, "credential:x.com?action=proxy", true},
		"not shareable": {credentials.Provider{}, "credential:x.com?action=proxy", false},
		"without proxying": {
			credentials.Provider{Shareable: true}, "credential:x.com?action=verify", false,
		},
		"named connections only": {
			credentials.Provider{Shareable: true},
			"credential:x.com?action=proxy&connection=gone", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Service{roles: fakeRoles{}, store: testutil.Store{
				ProviderInfo: map[credentials.ProviderID]credentials.Provider{"x.com": tc.provider},
			}}
			got, err := s.Entries(
				t.Context(), testGroup, testMember, Grantable{Granted: []string{tc.scope}})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, tc.want, got[0].State == EntryReady)
			require.Equal(t, tc.want, got[0].MembersShare)
			require.Empty(t, got[0].Connections)
		})
	}
}
