package authorize

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

func ids(connections []connections.EntryConnection) []string {
	out := []string{}
	for _, c := range connections {
		out = append(out, c.ID)
	}
	return out
}

// credentialConsent drives a group sign-in for an app that asks for scopes,
// up to the consent page.
type credentialConsent struct {
	f       browserFixture
	b       *testBrowser
	flow    pkceFlow
	request string
	// groups is what the server and its connections ask about members. A test
	// may change it.
	groups *fakeGroups
}

func newCredentialConsent(
	t *testing.T, groups fakeGroups, creds connections.Store, requested ...string,
) credentialConsent {
	t.Helper()
	groups.member = testCreator
	c := startCredentialConsent(t, testGroup, pearSetup{
		providers:   fakeCredentialProviders{"openai.com": true},
		credentials: creds,
		groups:      &groups,
	}, requested...)
	c.groups = &groups
	return c
}

// startCredentialConsent signs testCreator in to org on the pear s describes,
// for an app that asks for requested, up to the consent page.
func startCredentialConsent(
	t *testing.T, org syntax.DID, s pearSetup, requested ...string,
) credentialConsent {
	t.Helper()
	f := newBrowserFixtureWith(t, s)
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
	return consentOfMember(t, f, b, flow, landed)
}

// consentOfMember signs testCreator in at landed, the page that asks who signs
// in for an org, and goes on to the consent page of flow's request.
func consentOfMember(
	t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow, landed landing,
) credentialConsent {
	t.Helper()
	require.Equal(t, memberPath, landed.url.Path, landed.body)
	request := requestOf(t, landed.url)
	toProvider := b.inertiaPost(memberPath, url.Values{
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
	shown := consentFields(c.b, c.request)
	return c.b.inertiaPostJSON(consentPath, map[string]any{
		"request": c.request, "credentials": chosen,
		"account": shown.Get("account"), "member": shown.Get("member"),
	})
}

// token approves and returns the app's token.
func (c credentialConsent) token(t *testing.T, chosen map[string][]string) *oauth2.Token {
	t.Helper()
	res := c.approve(t, chosen)
	require.Equal(t, http.StatusConflict, res.status, res.body)
	loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	return c.f.exchange(t, c.flow, loc.Query().Get("code"))
}

// grantedScope approves and returns the scope the app's token carries.
func (c credentialConsent) grantedScope(t *testing.T, chosen map[string][]string) string {
	t.Helper()
	scope, _ := c.token(t, chosen).Extra("scope").(string)
	return scope
}

func TestConsentPagePropsIncludeCredentials(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	creds := testutil.Store{
		Conns: []credentials.Connection{testutil.Conn(testGroup, "c1", "openai.com")},
	}
	c := newCredentialConsent(t, fakeGroups{held: []string{"atproto", requested}}, creds, requested)

	entries := c.b.visit(pagePath(consentPath, c.request)).
		Prop[[]connections.Entry]("credentials")
	require.Len(t, entries, 1)
	require.Equal(t, "openai.com", entries[0].Provider)
	require.Equal(t, connections.EntryReady, entries[0].State)
	require.Equal(t, []string{"c1"}, ids(entries[0].Connections))

	t.Run("the prop is an array when there are none", func(t *testing.T) {
		f := newBrowserFixture(t)
		b := newTestBrowser(t, f.srv)
		consent := b.get(f.par(t, f.newFlow("client-state")))
		b.visit(consent.url.String()).AssertProp("credentials", []connections.Entry{})
	})
}

func TestConsentGrantsNarrowedCredentialScope(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	creds := testutil.Store{Conns: []credentials.Connection{
		testutil.Conn(testGroup, "c1", "openai.com"), testutil.Conn(testGroup, "c2", "openai.com"),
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
	creds := testutil.Store{Conns: []credentials.Connection{
		testutil.Conn(testGroup, "c1", "openai.com"),
		testutil.Conn(testGroup, "c2", "openai.com"),
		testutil.Conn("did:plc:other", "c3", "openai.com"),
		testutil.Conn(testGroup, "c4", "other.com"),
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
	creds := testutil.Store{
		Conns: []credentials.Connection{testutil.Conn(testGroup, "c2", "openai.com")},
	}
	const requested = "credential:openai.com?action=proxy"
	c := newCredentialConsent(t, fakeGroups{
		held: []string{"atproto"}, narrowed: map[string]string{requested: policy},
	}, creds, requested)

	entries := c.b.visit(pagePath(consentPath, c.request)).
		Prop[[]connections.Entry]("credentials")
	require.Len(t, entries, 1)
	require.Equal(t, []string{"c2"}, ids(entries[0].Connections))

	got := c.grantedScope(t, map[string][]string{"openai.com": {"c2"}})
	require.Contains(t, strings.Fields(got), "credential:openai.com?action=proxy&connection=c2")
}

func TestConsentSkipsCredentialsNotSetUp(t *testing.T) {
	const requested = "credential:openai.com?action=proxy"
	groups := fakeGroups{held: []string{"atproto", requested}}
	c := newCredentialConsent(t, groups, testutil.Store{}, requested)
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
		testutil.Store{},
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
	const requested = "atproto credential:openai.com"
	f := newBrowserFixtureWith(t, pearSetup{providers: fakeCredentialProviders{"openai.com": true}})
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
	done := b.post(consentPath, consentFields(b, requestOf(t, consent.url)))
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)

	tok := f.exchange(t, flow, f.app.callbacks[0].Get("code"))
	scope, _ := tok.Extra("scope").(string)
	require.NotContains(t, scope, credentialScopePrefix)
}
