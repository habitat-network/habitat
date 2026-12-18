package oauthserver

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

// fakeCredentials is a credential store with the connections and connect
// options it is given. A provider supports every action but those in
// unsupported[provider].
type fakeCredentials struct {
	conns       []credentials.Connection
	options     map[credentials.ProviderID]credentials.ConnectOption
	optionErrs  map[credentials.ProviderID]error
	unsupported map[credentials.ProviderID][]credentials.Action
	// names are the providers' display names; a provider absent from it has
	// none.
	names map[credentials.ProviderID]string
	// st records the connect calls and answers them; nil answers
	// ErrNotSupported.
	st *fakeConnectState
}

// fakeConnectState is what a fakeCredentials does with connect calls.
type fakeConnectState struct {
	// formErrs are returned by successive ConnectWithForm calls, a nil
	// entry succeeding; calls past the end succeed.
	formErrs    []error
	startURL    string
	completeErr error

	forms      []credentials.ConnectInput
	formValues []map[string]string
	starts     []credentials.ConnectInput
	redirects  []string
	completes  []completeCall
	added      []credentials.Connection
}

type completeCall struct {
	caller syntax.DID
	state  string
	query  url.Values
}

func (f fakeCredentials) ListConnections(
	_ context.Context, org, member syntax.DID,
) ([]credentials.Connection, error) {
	var out []credentials.Connection
	conns := slices.Clone(f.conns)
	if f.st != nil {
		conns = append(conns, f.st.added...)
	}
	for _, c := range conns {
		if c.Org == org && c.Member == member {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f fakeCredentials) ConnectOptionFor(
	_ context.Context, _ syntax.DID, provider credentials.ProviderID,
) (credentials.ConnectOption, error) {
	if err := f.optionErrs[provider]; err != nil {
		return credentials.ConnectOption{}, err
	}
	return f.options[provider], nil
}

func (f fakeCredentials) MemberConnectOptionFor(
	ctx context.Context, org syntax.DID, provider credentials.ProviderID,
) (credentials.ConnectOption, error) {
	return f.ConnectOptionFor(ctx, org, provider)
}

func (f fakeCredentials) GetConnection(
	_ context.Context, org syntax.DID, id credentials.ConnectionID,
) (credentials.Connection, error) {
	conns := slices.Clone(f.conns)
	if f.st != nil {
		conns = append(conns, f.st.added...)
	}
	for _, c := range conns {
		if c.Org == org && c.ID == id {
			return c, nil
		}
	}
	return credentials.Connection{}, credentials.ErrNotFound
}

func (fakeCredentials) ListClients(context.Context, syntax.DID) ([]credentials.OrgClient, error) {
	return nil, nil
}

func (f fakeCredentials) ProviderName(provider credentials.ProviderID) string {
	return f.names[provider]
}

func (f fakeCredentials) Supports(provider credentials.ProviderID, action credentials.Action) bool {
	return !slices.Contains(f.unsupported[provider], action)
}

func (f fakeCredentials) ConnectWithForm(
	_ context.Context, in credentials.ConnectInput, values map[string]string,
) (credentials.Connection, error) {
	if f.st == nil {
		return credentials.Connection{}, credentials.ErrNotSupported
	}
	f.st.forms = append(f.st.forms, in)
	f.st.formValues = append(f.st.formValues, values)
	if n := len(f.st.forms) - 1; n < len(f.st.formErrs) && f.st.formErrs[n] != nil {
		return credentials.Connection{}, f.st.formErrs[n]
	}
	c := conn(in.Org, "new"+in.Name, string(in.Provider))
	c.Name = in.Name
	f.st.added = append(f.st.added, c)
	return c, nil
}

func (f fakeCredentials) StartConnection(
	_ context.Context, in credentials.ConnectInput, redirectURI string,
) (string, error) {
	if f.st == nil {
		return "", credentials.ErrNotSupported
	}
	f.st.starts = append(f.st.starts, in)
	f.st.redirects = append(f.st.redirects, redirectURI)
	return f.st.startURL, nil
}

func (f fakeCredentials) CompleteConnection(
	_ context.Context, caller syntax.DID, state string, query url.Values,
) (credentials.Connection, error) {
	if f.st == nil {
		return credentials.Connection{}, credentials.ErrNotSupported
	}
	f.st.completes = append(f.st.completes, completeCall{caller, state, query})
	if f.st.completeErr != nil {
		return credentials.Connection{}, f.st.completeErr
	}
	c := conn(testGroup, "oauth1", "openai.com")
	f.st.added = append(f.st.added, c)
	return c, nil
}

func conn(org syntax.DID, id, provider string) credentials.Connection {
	return credentials.Connection{
		ID: credentials.ConnectionID(id), Org: org, Provider: credentials.ProviderID(provider),
		Name: "name " + id, Status: credentials.StatusActive,
	}
}

func ids(connections []credentialConnection) []string {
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
	creds := fakeCredentials{
		conns: []credentials.Connection{conn(testGroup, "c1", "ready.com")},
		options: map[credentials.ProviderID]credentials.ConnectOption{
			"setup.com": form,
			"ready.com": form,
		},
		optionErrs: map[credentials.ProviderID]error{
			"noclient.com": credentials.ErrNoClient,
			"nothing.com":  credentials.ErrNotFound,
		},
	}
	g := grantable{
		Granted: []string{
			"credential:ready.com?action=proxy",
			"credential:setup.com?action=proxy",
			"credential:noclient.com?action=proxy",
			"credential:nothing.com?action=proxy",
		},
		Withheld: []string{"credential:withheld.com?action=proxy"},
	}
	o := &OAuthServer{groups: fakeGroups{manage: true}, credentials: creds}

	got, err := o.credentialEntries(t.Context(), testGroup, testMember, g)
	require.NoError(t, err)
	byProvider := map[string]credentialEntry{}
	var order []string
	for _, e := range got {
		byProvider[e.Provider] = e
		order = append(order, e.Provider)
	}
	require.Equal(t, []string{
		"noclient.com", "nothing.com", "ready.com", "setup.com", "withheld.com",
	}, order)

	ready := byProvider["ready.com"]
	require.Equal(t, entryReady, ready.State)
	require.Equal(t, []credentialConnection{{ID: "c1", Name: "name c1"}}, ready.Connections)
	require.Equal(t, []string{"proxy"}, ready.Actions)
	require.Equal(t, "credential:ready.com?action=proxy", ready.Scope)
	require.Equal(t, &credentialConnect{
		Kind:   "form",
		Fields: []credentialField{{Name: "apiKey", Label: "API key", Secret: true}},
	}, ready.Connect, "a manager may connect another")

	setup := byProvider["setup.com"]
	require.Equal(t, entryNeedsSetup, setup.State)
	require.Empty(t, setup.Connections)
	require.NotNil(t, setup.Connections)
	require.Equal(t, &credentialConnect{
		Kind:   "form",
		Fields: []credentialField{{Name: "apiKey", Label: "API key", Secret: true}},
	}, setup.Connect)

	none := byProvider["noclient.com"]
	require.Equal(t, entryNeedsManager, none.State)
	require.Equal(t, "Set this provider up in settings first.", none.Note)
	require.Nil(t, none.Connect)

	nothing := byProvider["nothing.com"]
	require.Equal(t, entryNeedsManager, nothing.State)
	require.Empty(t, nothing.Note)

	require.Equal(t, entryUnavailable, byProvider["withheld.com"].State)
	require.Empty(t, byProvider["withheld.com"].Connections)
	require.Empty(t, byProvider["withheld.com"].Note, "the page says the roles can't grant it")

	t.Run("without manage a missing credential waits for a manager", func(t *testing.T) {
		o := &OAuthServer{groups: fakeGroups{}, credentials: creds}
		got, err := o.credentialEntries(t.Context(), testGroup, testMember, g)
		require.NoError(t, err)
		for _, e := range got {
			switch e.Provider {
			case "setup.com":
				require.Equal(t, entryNeedsManager, e.State)
				require.Nil(t, e.Connect)
			case "ready.com":
				require.Equal(t, entryReady, e.State)
				require.Nil(t, e.Connect)
			}
		}
	})

	t.Run("a ready provider with no client offers no connect", func(t *testing.T) {
		creds := creds
		creds.optionErrs = map[credentials.ProviderID]error{
			"ready.com": credentials.ErrNoClient,
		}
		o := &OAuthServer{groups: fakeGroups{manage: true}, credentials: creds}
		got, err := o.credentialEntries(t.Context(), testGroup, testMember,
			grantable{Granted: []string{"credential:ready.com?action=proxy"}})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, entryReady, got[0].State)
		require.Nil(t, got[0].Connect)
		require.Empty(t, got[0].Note)
	})

	t.Run("without a store there are no entries", func(t *testing.T) {
		o := &OAuthServer{groups: fakeGroups{}}
		got, err := o.credentialEntries(t.Context(), testGroup, testMember, g)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	})
}

func TestCredentialEntriesCarryProviderNameAndAccount(t *testing.T) {
	withAccount := conn(testGroup, "c1", "drive.google.com")
	withAccount.Account = "ada@example.com"
	noAccount := conn(testGroup, "c2", "drive.google.com")
	creds := fakeCredentials{
		conns: []credentials.Connection{withAccount, noAccount},
		names: map[credentials.ProviderID]string{
			"drive.google.com": "Google Drive",
			"withheld.com":     "Withheld",
		},
	}
	g := grantable{
		Granted:  []string{"credential:drive.google.com?action=proxy"},
		Withheld: []string{"credential:withheld.com?action=proxy"},
	}
	o := &OAuthServer{groups: fakeGroups{}, credentials: creds}

	got, err := o.credentialEntries(t.Context(), testGroup, testMember, g)
	require.NoError(t, err)
	require.Len(t, got, 2)
	drive, withheld := got[0], got[1]
	require.Equal(t, "Google Drive", drive.ProviderName)
	require.Equal(t, []credentialConnection{
		{ID: "c1", Name: "name c1", Account: "ada@example.com"},
		{ID: "c2", Name: "name c2"},
	}, drive.Connections)
	require.Equal(t, "Withheld", withheld.ProviderName)
}

func TestCredentialEntriesListsOnlyLiveOrgConnections(t *testing.T) {
	revoked := conn(testGroup, "c2", "x.com")
	revoked.Status = credentials.StatusRevoked
	creds := fakeCredentials{conns: []credentials.Connection{
		conn(testGroup, "c1", "x.com"),
		revoked,
		conn("did:plc:other", "c3", "x.com"),
		conn(testGroup, "c4", "y.com"),
		func() credentials.Connection {
			c := conn(testGroup, "c5", "x.com")
			c.Member = testMember
			return c
		}(),
	}}
	o := &OAuthServer{groups: fakeGroups{}, credentials: creds}
	got, err := o.credentialEntries(t.Context(), testGroup, testMember,
		grantable{Granted: []string{"credential:x.com?action=proxy"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"c1"}, ids(got[0].Connections))
}

func TestCredentialEntriesHonoursRolePolicyConnections(t *testing.T) {
	creds := fakeCredentials{conns: []credentials.Connection{
		conn(testGroup, "c1", "adp.com"), conn(testGroup, "c2", "adp.com"),
	}}
	o := &OAuthServer{groups: fakeGroups{}, credentials: creds}
	got, err := o.credentialEntries(t.Context(), testGroup, testMember,
		grantable{Granted: []string{"credential:adp.com?action=proxy&connection=c1"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"c1"}, ids(got[0].Connections))
}

func TestCredentialEntriesDropsUnsupportedAction(t *testing.T) {
	creds := fakeCredentials{
		conns: []credentials.Connection{conn(testGroup, "c1", "x.com")},
		unsupported: map[credentials.ProviderID][]credentials.Action{
			"x.com": {credentials.ActionToken},
		},
	}
	o := &OAuthServer{groups: fakeGroups{}, credentials: creds}
	got, err := o.credentialEntries(t.Context(), testGroup, testMember,
		grantable{Granted: []string{"credential:x.com?action=proxy&action=token"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{"proxy"}, got[0].Actions)

	narrowed, err := narrowCredentials(
		[]string{"credential:x.com?action=proxy&action=token"}, got, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:x.com?action=proxy"}, narrowed)

	t.Run("a provider that serves none of them is unavailable", func(t *testing.T) {
		got, err := o.credentialEntries(t.Context(), testGroup, testMember,
			grantable{Granted: []string{"credential:x.com?action=token"}})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, entryUnavailable, got[0].State)
		require.Equal(t, "This provider can't do what the app asked.", got[0].Note)
	})
}

func TestNarrowCredentials(t *testing.T) {
	ready := func(provider string, actions []string, conns ...string) credentialEntry {
		e := credentialEntry{
			Provider: provider, Actions: actions, State: entryReady,
			Connections: []credentialConnection{},
		}
		for _, id := range conns {
			e.Connections = append(e.Connections, credentialConnection{ID: id})
		}
		return e
	}
	x := ready("x.com", []string{"proxy"}, "c1", "c2")
	tests := []struct {
		name    string
		granted []string
		entries []credentialEntry
		chosen  map[string][]string
		want    []string
		wantErr error
	}{
		{"all ticked is unchanged", []string{"atproto", "credential:x.com?action=proxy"},
			[]credentialEntry{x}, map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"atproto", "credential:x.com?action=proxy"}, nil},
		{"all ticked keeps a non-canonical request as written",
			[]string{"credential:x.com"}, []credentialEntry{x},
			map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"credential:x.com"}, nil},
		{"a subset names its connections", []string{"credential:x.com?action=proxy"},
			[]credentialEntry{x}, map[string][]string{"x.com": {"c1"}},
			[]string{"credential:x.com?action=proxy&connection=c1"}, nil},
		{"none leaves the scope out", []string{"atproto", "credential:x.com?action=proxy"},
			[]credentialEntry{x}, map[string][]string{"x.com": {}},
			[]string{"atproto"}, nil},
		{"an unoffered connection is refused", []string{"credential:x.com?action=proxy"},
			[]credentialEntry{x}, map[string][]string{"x.com": {"c9"}},
			nil, errUnknownConnection},
		{"a provider not chosen for is untouched", []string{"credential:x.com?action=proxy"},
			[]credentialEntry{x}, map[string][]string{"y.com": {"c1"}},
			[]string{"credential:x.com?action=proxy"}, nil},
		{"a role-narrowed scope is not widened",
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"},
			[]credentialEntry{x}, map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"}, nil},
		{"a role-narrowed scope is narrowed further",
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"},
			[]credentialEntry{x}, map[string][]string{"x.com": {"c2"}},
			[]string{"credential:x.com?action=proxy&connection=c2"}, nil},
		{"multiple actions keep each one", []string{"credential:x.com?action=proxy&action=token"},
			[]credentialEntry{ready("x.com", []string{"proxy", "token"}, "c1", "c2")},
			map[string][]string{"x.com": {"c2"}},
			[]string{"credential:x.com?action=proxy&action=token&connection=c2"}, nil},
		{
			"an entry that is not ready is left out",
			[]string{"atproto", "credential:x.com?action=proxy"},
			[]credentialEntry{{Provider: "x.com", State: entryNeedsSetup}},
			nil,
			[]string{"atproto"},
			nil,
		},
		{"a connection of another provider is refused", []string{"credential:x.com?action=proxy"},
			[]credentialEntry{x, ready("y.com", []string{"proxy"}, "c7")},
			map[string][]string{"x.com": {"c7"}}, nil, errUnknownConnection},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := narrowCredentials(tt.granted, tt.entries, tt.chosen)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// credentialConsent drives a group sign-in for an app that asks for scopes,
// up to the consent page.
type credentialConsent struct {
	f       browserFixture
	b       *testBrowser
	flow    pkceFlow
	request string
}

func newCredentialConsent(
	t *testing.T, groups fakeGroups, creds Credentials, requested ...string,
) credentialConsent {
	t.Helper()
	groups.member = testCreator
	return startCredentialConsent(t, testGroup, []Option{
		WithCredentialProviders(fakeCredentialProviders{"openai.com": true}),
		WithCredentials(creds),
		func(o *OAuthServer) { o.groups = groups },
	}, requested...)
}

// startCredentialConsent signs testCreator in to org on a server built with
// opts, for an app that asks for requested, up to the consent page.
func startCredentialConsent(
	t *testing.T, org syntax.DID, opts []Option, requested ...string,
) credentialConsent {
	t.Helper()
	f := newBrowserFixture(t, opts...)
	scopes := append([]string{"atproto"}, requested...)
	f.app = newTestClientApp(t, strings.Join(scopes, " "))
	flow := f.newFlow("client-state")
	flow.config.ClientID = f.app.clientID()
	flow.config.RedirectURL = f.app.redirectURI()
	flow.config.Scopes = scopes
	b := newTestBrowser(t, f.srv)

	landed := b.get(
		flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
			"&handle=" + url.QueryEscape(org.String()),
	)
	require.Equal(t, opensocialPath, landed.url.Path, landed.body)
	request := requestOf(t, landed.url)
	toProvider := b.inertiaPost("/oauth/opensocial", url.Values{
		"request": {request}, "handle": {"admin.example.com"},
	})
	require.Equal(t, http.StatusConflict, toProvider.status, toProvider.body)
	consent := b.get(toProvider.header.Get("X-Inertia-Location"))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	return credentialConsent{f: f, b: b, flow: flow, request: request}
}

// approve posts the consent form with the connections ticked, as pear-pages
// does.
func (c credentialConsent) approve(t *testing.T, chosen map[string][]string) landing {
	t.Helper()
	return c.b.inertiaPostJSON(
		"/oauth/consent",
		map[string]any{"request": c.request, "credentials": chosen},
	)
}

// grantedScope approves and returns the scope the app's token carries.
func (c credentialConsent) grantedScope(t *testing.T, chosen map[string][]string) string {
	t.Helper()
	res := c.approve(t, chosen)
	require.Equal(t, http.StatusConflict, res.status, res.body)
	loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	tok := c.f.exchange(t, c.flow, loc.Query().Get("code"))
	scope, _ := tok.Extra("scope").(string)
	return scope
}

func TestConsentPagePropsIncludeCredentials(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	creds := fakeCredentials{conns: []credentials.Connection{conn(testGroup, "c1", "openai.com")}}
	c := newCredentialConsent(t, fakeGroups{held: []string{"atproto", requested}}, creds, requested)

	entries := c.b.visit(pagePath(consentPath, c.request)).
		Prop[[]credentialEntry]("credentials")
	require.Len(t, entries, 1)
	require.Equal(t, "openai.com", entries[0].Provider)
	require.Equal(t, entryReady, entries[0].State)
	require.Equal(t, []string{"c1"}, ids(entries[0].Connections))

	t.Run("the prop is an array when there are none", func(t *testing.T) {
		f := newBrowserFixture(t)
		b := newTestBrowser(t, f.srv)
		consent := b.get(f.par(t, f.newFlow("client-state")))
		b.visit(consent.url.String()).AssertProp("credentials", []credentialEntry{})
	})
}

func TestConsentGrantsNarrowedCredentialScope(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	creds := fakeCredentials{conns: []credentials.Connection{
		conn(testGroup, "c1", "openai.com"), conn(testGroup, "c2", "openai.com"),
	}}
	groups := fakeGroups{held: []string{"atproto", requested}}

	t.Run("a subset", func(t *testing.T) {
		c := newCredentialConsent(t, groups, creds, requested)
		got := c.grantedScope(t, map[string][]string{"openai.com": {"c1"}})
		require.Contains(t, strings.Fields(got), "credential:openai.com?action=proxy&connection=c1")
		require.NotContains(t, strings.Fields(got), requested)
	})

	t.Run("every connection", func(t *testing.T) {
		c := newCredentialConsent(t, groups, creds, requested)
		got := c.grantedScope(t, map[string][]string{"openai.com": {"c1", "c2"}})
		require.Contains(t, strings.Fields(got), requested)
	})

	t.Run("none", func(t *testing.T) {
		c := newCredentialConsent(t, groups, creds, requested)
		got := c.grantedScope(t, map[string][]string{"openai.com": {}})
		require.Equal(t, []string{"atproto"}, strings.Fields(got))
	})
}

func TestConsentRejectsUnofferedConnection(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	const policy = "credential:openai.com?action=proxy&connection=c1"
	creds := fakeCredentials{conns: []credentials.Connection{
		conn(testGroup, "c1", "openai.com"),
		conn(testGroup, "c2", "openai.com"),
		conn("did:plc:other", "c3", "openai.com"),
		conn(testGroup, "c4", "other.com"),
	}}
	tests := []struct {
		name   string
		groups fakeGroups
		id     string
	}{
		{"another org's connection", fakeGroups{held: []string{"atproto", requested}}, "c3"},
		{"another provider's connection", fakeGroups{held: []string{"atproto", requested}}, "c4"},
		{"one the role policy excludes", fakeGroups{
			held: []string{"atproto"}, narrowed: map[string]string{requested: policy},
		}, "c2"},
		{"one that does not exist", fakeGroups{held: []string{"atproto", requested}}, "gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCredentialConsent(t, tt.groups, creds, requested)
			res := c.approve(t, map[string][]string{"openai.com": {tt.id}})
			require.Equal(t, http.StatusBadRequest, res.status, res.body)
			require.Empty(t, c.f.app.callbacks)
			require.NotContains(t, res.header.Get("X-Inertia-Location"), "code=")
		})
	}
}

func TestConsentReconsentAfterDisconnectListsWhatExists(t *testing.T) {
	const policy = "credential:openai.com?action=proxy&connection=c1&connection=c2"
	creds := fakeCredentials{conns: []credentials.Connection{conn(testGroup, "c2", "openai.com")}}
	const requested = "credential:openai.com?action=proxy"
	c := newCredentialConsent(t, fakeGroups{
		held: []string{"atproto"}, narrowed: map[string]string{requested: policy},
	}, creds, requested)

	entries := c.b.visit(pagePath(consentPath, c.request)).
		Prop[[]credentialEntry]("credentials")
	require.Len(t, entries, 1)
	require.Equal(t, []string{"c2"}, ids(entries[0].Connections))

	got := c.grantedScope(t, map[string][]string{"openai.com": {"c2"}})
	require.Contains(t, strings.Fields(got), "credential:openai.com?action=proxy&connection=c2")
}

func TestConsentSkipsCredentialsNotSetUp(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	groups := fakeGroups{held: []string{"atproto", requested}}
	c := newCredentialConsent(t, groups, fakeCredentials{}, requested)
	got := c.grantedScope(t, nil)
	require.Equal(t, []string{"atproto"}, strings.Fields(got))
}

func TestConsentWithoutCredentialsStoreGrantsNoCredentialScope(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	groups := fakeGroups{held: []string{"atproto", requested}}
	c := newCredentialConsent(t, groups, nil, requested)
	got := c.grantedScope(t, nil)
	require.Equal(t, []string{"atproto"}, strings.Fields(got))
}

func TestConsentRefusesAnAppWhoseOnlyAccessIsNotSetUp(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	// The app asks for nothing but a credential the org has not set up, and
	// the member cannot set it up.
	c := newCredentialConsent(
		t,
		fakeGroups{held: []string{requested}},
		fakeCredentials{},
		requested,
	)
	res := c.approve(t, nil)
	require.Equal(t, http.StatusUnauthorized, res.status, res.body)
	require.Empty(t, c.f.app.callbacks)
}

// newCredentialStore is a real credential store that knows the openai
// provider.
func newCredentialStore(t *testing.T) *credentials.Store {
	t.Helper()
	reg, err := credentials.NewRegistry(openai.New())
	require.NoError(t, err)
	store, err := credentials.NewStore(
		db_testutil.NewDB(t, credentials.Models()),
		encrypt.TestSealer(t),
		keyval_testutil.NewEncrypted(t),
		reg,
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

// connectOpenAI connects an openai.com key named name for org, and returns
// the connection's ID.
func connectOpenAI(t *testing.T, store *credentials.Store, org syntax.DID, name string) string {
	t.Helper()
	made, err := store.ConnectWithForm(
		t.Context(),
		credentials.ConnectInput{
			Org: org, Provider: openai.ID, Name: name, Actor: testCreator,
		},
		map[string]string{"apiKey": "sk-secret"},
	)
	require.NoError(t, err)
	return string(made.ID)
}

func TestConsentGrantsRequestedCredentialScope(t *testing.T) {
	store := newCredentialStore(t)
	id := connectOpenAI(t, store, testGroup, "gpt")

	const requested = "credential:openai.com?action=proxy"
	c := newCredentialConsent(t,
		fakeGroups{held: []string{"atproto", requested}}, store, requested)
	got := c.grantedScope(t, map[string][]string{"openai.com": {id}})
	require.Contains(t, strings.Fields(got), requested)
}

func TestPersonalSessionTokenCarriesNoCredentialScope(t *testing.T) {
	const requested = "credential:openai.com"
	f := newBrowserFixture(t, WithCredentialProviders(fakeCredentialProviders{"openai.com": true}))
	f.app = newTestClientApp(t, requested)
	flow := f.newFlow("client-state")
	flow.config.ClientID = f.app.clientID()
	flow.config.RedirectURL = f.app.redirectURI()
	flow.config.Scopes = []string{requested}
	b := newTestBrowser(t, f.srv)

	consent := b.get(
		flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
			"&handle=" + url.QueryEscape("did:web:example.did.com"),
	)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)

	tok := f.exchange(t, flow, f.app.callbacks[0].Get("code"))
	scope, _ := tok.Extra("scope").(string)
	require.NotContains(t, scope, credentialScopePrefix)
}

// shareableProviders is a CredentialProviders whose listed providers are
// requestable and shareable.
type shareableProviders map[credentials.ProviderID]bool

func (f shareableProviders) Requestable(id credentials.ProviderID) bool { return f[id] }

func (f shareableProviders) Get(id credentials.ProviderID) (credentials.Provider, bool) {
	return credentials.Provider{ID: id, Shareable: true}, f[id]
}

func TestCredentialEntriesShareableIsReadyWithoutOrgConnection(t *testing.T) {
	creds := fakeCredentials{
		options: map[credentials.ProviderID]credentials.ConnectOption{
			"share.com": {Kind: credentials.ConnectRedirect},
		},
	}
	o := &OAuthServer{
		groups:              fakeGroups{manage: false},
		credentials:         creds,
		credentialProviders: shareableProviders{"share.com": true},
	}
	got, err := o.credentialEntries(t.Context(), testGroup, testMember, grantable{
		Granted: []string{"credential:share.com?action=proxy"},
	})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, entryReady, got[0].State)
	require.True(t, got[0].MembersShare)
	require.Empty(t, got[0].Connections)
}

func TestNarrowCredentialsKeepsMembersShareScope(t *testing.T) {
	entry := credentialEntry{
		Provider: "share.com", Actions: []string{"proxy"}, State: entryReady,
		MembersShare: true, Connections: []credentialConnection{{ID: "c1"}},
	}
	for name, chosen := range map[string]map[string][]string{
		"nothing chosen":     nil,
		"no org connection":  {"share.com": {}},
		"one org connection": {"share.com": {"c1"}},
	} {
		got, err := narrowCredentials(
			[]string{"atproto", "credential:share.com?action=proxy"},
			[]credentialEntry{entry}, chosen)
		require.NoError(t, err, name)
		require.Equal(t, []string{"atproto", "credential:share.com?action=proxy"}, got, name)
	}
}
