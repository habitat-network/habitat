package oauthserver

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/fakechat"
	"github.com/habitat-network/habitat/internal/credentials/providers/salesforce"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

const (
	// vendorID is a redirect provider that can be shared, signing in through
	// Habitat's client for its app.
	vendorID credentials.ProviderID = "vendor.example"
	// unsetID is a redirect provider whose app has no client at all.
	unsetID credentials.ProviderID = "unset.example"
	// privateID serves pear's own gateways only.
	privateID credentials.ProviderID = "private.example"
)

// fakeVendor is a vendor's OAuth: Begin sends the member to its authorize
// URL, and Complete takes any callback with a code.
type fakeVendor struct{}

func (fakeVendor) Begin(
	_ context.Context, in credentials.BeginInput,
) (string, []byte, error) {
	return "https://vendor.example/authorize?" +
		url.Values{"state": {in.State}, "client_id": {in.Client.ID}}.Encode(), []byte("flow"), nil
}

func (fakeVendor) Complete(
	_ context.Context, in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	if in.Callback.Get("code") == "" {
		return credentials.Credential{}, nil, errors.New("no code")
	}
	return credentials.Credential{Data: []byte("vendor-token")},
		credentials.Params{credentials.AccountParam: "alice@vendor"}, nil
}

func (fakeVendor) Authorize(*http.Request, credentials.Source) error { return nil }

func vendorHosts(credentials.Params) ([]credentials.HostRule, error) {
	return []credentials.HostRule{"api.vendor.example"}, nil
}

// pageGroups is fakeGroups with only testGroup existing.
type pageGroups struct{ fakeGroups }

func (g pageGroups) IsMember(ctx context.Context, group, actor syntax.DID) (bool, error) {
	if group != testGroup {
		return false, nil
	}
	return g.fakeGroups.IsMember(ctx, group, actor)
}

// connectionPage is a signed-in member of testGroup, testCreator, in a
// browser, on a server with real credential providers and store.
type connectionPage struct {
	f     browserFixture
	b     *testBrowser
	store *credentials.Store
}

// newConnectionPage signs testCreator in. groups decides what they may do;
// its member is testCreator unless set.
func newConnectionPage(t *testing.T, groups fakeGroups) connectionPage {
	t.Helper()
	sf := salesforce.New(salesforce.Config{})
	sf.AfterConnect = nil // It asks Salesforce who connected.
	reg, err := credentials.NewRegistry(
		fakechat.New(),
		sf,
		credentials.Provider{
			ID: vendorID, Name: "Vendor", App: "vendor", Shareable: true,
			Hosts: vendorHosts, Authorizer: fakeVendor{}, Redirect: fakeVendor{},
		},
		credentials.Provider{
			ID: unsetID, Name: "Unset", App: "unset",
			Hosts: vendorHosts, Authorizer: fakeVendor{}, Redirect: fakeVendor{},
		},
		credentials.Provider{
			ID: privateID, Private: true,
			Hosts: vendorHosts, Authorizer: fakeVendor{}, Redirect: fakeVendor{},
		},
	)
	require.NoError(t, err)
	store, err := credentials.NewStore(
		db_testutil.NewDB(t, credentials.Models()),
		encrypt.TestSealer(t),
		keyval_testutil.NewEncrypted(t),
		reg,
		credentials.WithClients(map[credentials.AppID]credentials.Client{
			"vendor":       {ID: "habitat-vendor"},
			salesforce.App: {ID: "habitat-salesforce"},
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	if groups.member == "" {
		groups.member = testCreator
	}
	var f browserFixture
	f = newBrowserFixture(t,
		WithCredentialProviders(reg),
		WithCredentials(store),
		func(o *OAuthServer) { o.groups = pageGroups{groups} },
	)
	b := newTestBrowser(t, f.srv)
	signInAs(t, b, testCreator.String(), "/")
	return connectionPage{f: f, b: b, store: store}
}

// link is a connection page link for testGroup.
func (p connectionPage) link(provider credentials.ProviderID, owner string, extra url.Values) string {
	q := url.Values{"provider": {string(provider)}, "org": {testGroup.String()}, "owner": {owner}}
	for k, v := range extra {
		q[k] = v
	}
	return connectionPagePath + "?" + q.Encode()
}

// returning is extra link parameters naming the fixture's app and a
// return_to on its origin.
func (p connectionPage) returning() url.Values {
	return url.Values{
		"client_id": {p.f.app.clientID()}, "return_to": {p.f.app.URL + "/connectors?tab=1"},
	}
}

// submit posts the page's form as pear-pages does.
func (p connectionPage) submit(
	provider credentials.ProviderID, owner string, extra url.Values, fields map[string]any,
) landing {
	body := map[string]any{"provider": string(provider), "org": testGroup.String(), "owner": owner}
	for k := range extra {
		body[k] = extra.Get(k)
	}
	for k, v := range fields {
		body[k] = v
	}
	return p.b.inertiaPostJSON(connectionPagePath, body)
}

func (p connectionPage) memberConnections(t *testing.T) []credentials.Connection {
	t.Helper()
	conns, err := p.store.ListConnections(t.Context(), testGroup, testCreator)
	require.NoError(t, err)
	return conns
}

var chatValues = map[string]string{
	"host": "chat.example.com", "apiKey": "sk-very-secret", "webhookSecret": "whsec-very-secret",
}

func TestConnectionPageAnonymousSignsInAndComesBack(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	anon := newTestBrowser(t, p.f.srv)
	link := p.link(fakechat.ID, "member", url.Values{"login_hint": {testCreator.String()}})

	res := anon.step(link)
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	loc, err := url.Parse(res.header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, sessionSignInPath, loc.Path)
	require.Equal(t, testCreator.String(), loc.Query().Get("login_hint"))

	back := signInAs(t, anon, testCreator.String(), loc.Query().Get("return"))
	require.Equal(t, connectionPagePath, back.url.Path, back.body)
	require.Equal(t, fakechat.ID, credentials.ProviderID(back.url.Query().Get("provider")))
	back.res.AssertInertia("connections/connect")
}

func TestConnectionPageWrongPerson(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	page := p.b.visit(p.link(fakechat.ID, "member", url.Values{"login_hint": {"did:plc:bob"}}))
	page.AssertInertia("connections/wrong-person").
		AssertProp("signedInAs", "example.handle.com").
		AssertPropMissing("fields")
	switchTo, err := url.Parse(page.Prop[string]("switchTo"))
	require.NoError(t, err)
	require.Equal(t, sessionSignInPath, switchTo.Path)
	require.Equal(t, "did:plc:bob", switchTo.Query().Get("login_hint"))
}

func TestConnectionPageRefusesBadLinksAlike(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	other := newConnectionPage(t, fakeGroups{member: "did:plc:someone-else"})
	for name, res := range map[string]landing{
		"unknown org": p.b.step(connectionPagePath + "?" + url.Values{
			"provider": {string(fakechat.ID)}, "org": {"did:plc:nope"}, "owner": {"member"},
		}.Encode()),
		"not a member":     other.b.step(other.link(fakechat.ID, "member", nil)),
		"unknown provider": p.b.step(p.link("nope.example", "member", nil)),
		"private provider": p.b.step(p.link(privateID, "member", nil)),
		"bad owner":        p.b.step(p.link(fakechat.ID, "everyone", nil)),
		"unknown reconnect": p.b.step(p.link(fakechat.ID, "member",
			url.Values{"reconnect": {"nope"}})),
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, http.StatusNotFound, res.status, res.body)
			res.res.AssertInertia("Error").AssertProp("error.message", msgConnectionLink)
		})
	}
}

func TestConnectionPageOrgNeedsManage(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{manage: false})
	p.b.get(p.link(fakechat.ID, "org", nil)).res.
		AssertForbidden().
		AssertInertia("connections/notice").
		AssertProp("kind", "adminRequired")

	res := p.submit(fakechat.ID, "org", nil, map[string]any{"values": chatValues})
	require.Equal(t, http.StatusForbidden, res.status, res.body)
	conns, err := p.store.ListConnections(t.Context(), testGroup, "")
	require.NoError(t, err)
	require.Empty(t, conns)
}

func TestConnectionPageOrgFormConnect(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{manage: true})
	p.b.visit(p.link(fakechat.ID, "org", nil)).
		AssertProp("owner", "org").
		AssertProp("shareable", false)

	res := p.submit(fakechat.ID, "org", nil, map[string]any{"values": chatValues})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, connectionDonePath+"?provider=fakechat.test", res.header.Get("Location"))
	conns, err := p.store.ListConnections(t.Context(), testGroup, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.Equal(t, "fakechat.test", conns[0].Name)
	require.NoError(t, p.store.Flush(t.Context()))
	events, err := p.store.ListEvents(t.Context(), testGroup, "", 0, time.Time{})
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, testCreator, events[0].Actor, "the signed-in person is the actor")
}

func TestConnectionPageMemberFormConnectShared(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{apps: nil})
	page := p.b.visit(p.link(fakechat.ID, "member", url.Values{"share": {"1"}}))
	page.AssertInertia("connections/connect").
		AssertProp("owner", "member").
		AssertProp("kind", "form").
		AssertProp("shareable", true).
		AssertProp("share", true).
		AssertProp("name", "fakechat.test").
		AssertProp("using", "")
	fields := page.Prop[[]connectionField]("fields")
	require.Len(t, fields, 3)
	require.True(t, fields[1].Secret)

	res := p.submit(fakechat.ID, "member", nil, map[string]any{
		"values": chatValues, "shared": true, "name": "my chat",
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.NotContains(t, res.body, "very-secret")
	conns := p.memberConnections(t)
	require.Len(t, conns, 1)
	require.Equal(t, "my chat", conns[0].Name)
	require.True(t, conns[0].Shared)
	require.Equal(t, testCreator, conns[0].Member)
}

func TestConnectionPageFormErrorKeepsNoSecret(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	link := p.link(fakechat.ID, "member", nil)
	bad := map[string]string{"host": "bad/host", "apiKey": "sk-very-secret"}

	res := p.submit(fakechat.ID, "member", nil, map[string]any{"values": bad})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, link, res.header.Get("Location"))
	page := p.b.visit(link).AssertDontSee("very-secret")
	got := page.Prop[connectionError]("error")
	require.Equal(t, "host must be a bare hostname", got.Message)
	require.Equal(t, map[string]string{"host": "bad/host"}, got.Values)
	require.Empty(t, p.memberConnections(t))
}

func TestConnectionPageCSRF(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	req := p.b.newRequest(http.MethodPost, connectionPagePath, url.Values{
		"provider": {string(fakechat.ID)}, "org": {testGroup.String()}, "owner": {"member"},
	})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	require.Equal(t, http.StatusForbidden, p.b.do(req, false).status)
	require.Empty(t, p.memberConnections(t))
}

func TestConnectionPageReturnTo(t *testing.T) {
	p := approvedPage(t)
	page := p.b.visit(p.link(fakechat.ID, "member", p.returning()))
	appURL, err := url.Parse(p.f.app.URL)
	require.NoError(t, err)
	page.AssertProp("returnHost", appURL.Host).
		AssertProp("cancel", p.f.app.URL+"/connectors?error=cancelled&tab=1")

	dropped := map[string]url.Values{
		"another origin": {
			"client_id": {p.f.app.clientID()}, "return_to": {"https://evil.example/connectors"},
		},
		"not http":  {"client_id": {p.f.app.clientID()}, "return_to": {"javascript:alert(1)"}},
		"no client": {"return_to": {p.f.app.URL + "/connectors"}},
		"unknown client": {
			"client_id": {"https://other.example/client.json"},
			"return_to": {p.f.app.URL + "/connectors"},
		},
	}
	for name, extra := range dropped {
		t.Run(name, func(t *testing.T) {
			p.b.visit(p.link(fakechat.ID, "member", extra)).
				AssertProp("returnHost", "").
				AssertProp("cancel", connectionDonePath)
		})
	}
	t.Run("a client the org never approved", func(t *testing.T) {
		p := newConnectionPage(t, fakeGroups{})
		p.b.visit(p.link(fakechat.ID, "member", p.returning())).AssertProp("returnHost", "")
	})

	t.Run("finishing returns there", func(t *testing.T) {
		res := p.submit(fakechat.ID, "member", p.returning(), map[string]any{"values": chatValues})
		require.Equal(t, http.StatusConflict, res.status, res.body)
		back, err := url.Parse(res.header.Get("X-Inertia-Location"))
		require.NoError(t, err)
		require.Equal(t, "/connectors", back.Path)
		require.Equal(t, "1", back.Query().Get("tab"))
		require.Equal(t, string(fakechat.ID), back.Query().Get("provider"))
		require.Equal(t, string(p.memberConnections(t)[0].ID), back.Query().Get("connection"))
	})
}

// startVendor submits the vendor page and returns the state the vendor got.
func (p connectionPage) startVendor(t *testing.T, extra url.Values, fields map[string]any) string {
	t.Helper()
	res := p.submit(vendorID, "member", extra, fields)
	require.Equal(t, http.StatusConflict, res.status, res.body)
	to, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	require.Equal(t, "vendor.example", to.Host)
	require.Equal(t, "habitat-vendor", to.Query().Get("client_id"))
	return to.Query().Get("state")
}

func approvedPage(t *testing.T) connectionPage {
	t.Helper()
	p := newConnectionPage(t, fakeGroups{})
	p.f.o.groups = pageGroups{fakeGroups{member: testCreator, apps: []string{p.f.app.clientID()}}}
	return p
}

func TestConnectionPageMemberRedirectConnectShared(t *testing.T) {
	p := approvedPage(t)
	p.b.visit(p.link(vendorID, "member", nil)).
		AssertProp("kind", "redirect").
		AssertProp("using", "habitat").
		AssertProp("shareable", true).
		AssertProp("share", false)

	state := p.startVendor(t, p.returning(), map[string]any{"shared": true})
	for range 2 {
		back := p.b.step(credentialCallbackPath + "?" + url.Values{
			"state": {state}, "code": {"abc"},
		}.Encode())
		require.Equal(t, http.StatusSeeOther, back.status, back.body)
		loc, err := url.Parse(back.header.Get("Location"))
		require.NoError(t, err)
		require.Equal(t, "/connectors", loc.Path)
		conns := p.memberConnections(t)
		require.Len(t, conns, 1, "a reload connects nothing twice")
		require.Equal(t, string(conns[0].ID), loc.Query().Get("connection"))
		require.True(t, conns[0].Shared)
		require.Equal(t, "alice@vendor", conns[0].Account)
	}
}

func TestConnectionPageCallbackInAnotherBrowser(t *testing.T) {
	p := approvedPage(t)
	state := p.startVendor(t, p.returning(), nil)
	other := newTestBrowser(t, p.f.srv)
	signInAs(t, other, testCreator.String(), "/")
	res := other.step(credentialCallbackPath + "?state=" + url.QueryEscape(state) + "&code=abc")
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, p.memberConnections(t))
}

func TestConnectionPageCallbackOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		query url.Values
		later time.Duration
		want  connectCode
	}{
		"the vendor refused":      {url.Values{"error": {"access_denied"}}, 0, codeDenied},
		"the sign-in ran out":     {url.Values{"code": {"abc"}}, signedInLifetime, codeExpired},
		"the vendor's code fails": {url.Values{}, 0, codeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			p := approvedPage(t)
			now := time.Now()
			p.f.o.now = func() time.Time { return now }
			state := p.startVendor(t, p.returning(), nil)
			now = now.Add(tt.later)
			tt.query.Set("state", state)
			back := p.b.step(credentialCallbackPath + "?" + tt.query.Encode())
			require.Equal(t, http.StatusSeeOther, back.status, back.body)
			loc, err := url.Parse(back.header.Get("Location"))
			require.NoError(t, err)
			require.Equal(t, string(tt.want), loc.Query().Get("error"))
			require.Empty(t, loc.Query().Get("connection"))
			require.Empty(t, p.memberConnections(t))
		})
	}

	t.Run("without a return address, the error page", func(t *testing.T) {
		p := approvedPage(t)
		state := p.startVendor(t, nil, nil)
		back := p.b.step(credentialCallbackPath + "?state=" + url.QueryEscape(state) + "&error=x")
		require.Equal(t, http.StatusBadRequest, back.status, back.body)
		back.res.AssertInertia("Error")
	})
}

func TestConnectionPageNotSetUp(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	p.b.visit(p.link(unsetID, "member", nil)).
		AssertInertia("connections/notice").
		AssertProp("kind", "notSetUp")
}

func TestConnectionPageReconnect(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{manage: true})
	made, err := p.store.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: testGroup, Provider: fakechat.ID, Name: "org chat", Actor: testCreator,
	}, chatValues)
	require.NoError(t, err)
	reconnect := url.Values{"reconnect": {string(made.ID)}}

	// Not as the member's own connection.
	res := p.b.step(p.link(fakechat.ID, "member", reconnect))
	require.Equal(t, http.StatusNotFound, res.status, res.body)

	p.b.visit(p.link(fakechat.ID, "org", reconnect)).
		AssertProp("reconnect", true).
		AssertProp("shareable", false)
	done := p.submit(fakechat.ID, "org", reconnect, map[string]any{"values": chatValues})
	require.Equal(t, http.StatusSeeOther, done.status, done.body)
	conns, err := p.store.ListConnections(t.Context(), testGroup, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.Equal(t, "org chat", conns[0].Name)
}

// signInHost submits the Salesforce page and returns the host it sends the
// member to.
func (p connectionPage) signInHost(t *testing.T, extra url.Values) string {
	t.Helper()
	res := p.submit(salesforce.ID, "member", extra, nil)
	require.Equal(t, http.StatusConflict, res.status, res.body)
	to, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	return to.Host
}

func TestConnectionPageCarriesTheLoginHost(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	sandbox := url.Values{"login_host": {"Test.salesforce.com"}}
	page := p.b.visit(p.link(salesforce.ID, "member", sandbox)).
		AssertInertia("connections/connect").
		AssertProp("loginHost", "test.salesforce.com")
	// Signing out and in again comes back to the same link.
	back, err := url.Parse(page.Prop[string]("signOutReturn"))
	require.NoError(t, err)
	require.Contains(t, back.Query().Get("return"), "login_host=")
	require.Equal(t, "test.salesforce.com", p.signInHost(t, sandbox))

	p.b.visit(p.link(salesforce.ID, "member", nil)).AssertProp("loginHost", "")
	require.Equal(t, salesforce.DefaultHost, p.signInHost(t, nil))
}

func TestConnectionPageRefusesALoginHostOffSalesforce(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	p.refusesLoginHost(t, salesforce.ID, "evil.example.com")
}

func TestConnectionPageRefusesALoginHostForOtherProviders(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	p.refusesLoginHost(t, vendorID, "test.salesforce.com")
}

// refusesLoginHost checks that neither the page nor its form takes host.
func (p connectionPage) refusesLoginHost(
	t *testing.T, provider credentials.ProviderID, host string,
) {
	t.Helper()
	extra := url.Values{"login_host": {host}}
	for _, res := range []landing{
		p.b.step(p.link(provider, "member", extra)),
		p.submit(provider, "member", extra, nil),
	} {
		require.Equal(t, http.StatusNotFound, res.status, res.body)
		res.res.AssertInertia("Error").AssertProp("error.message", msgConnectionLink)
	}
}

func TestConnectionPageReconnectShowsTheConnectionsOwnHost(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	made, err := p.store.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: testGroup, Member: testCreator, Provider: salesforce.ID, Name: "sandbox",
		Actor: testCreator,
		Params: credentials.Params{
			credentials.LoginHostParam:  "test.salesforce.com",
			salesforce.InstanceURLParam: "https://acme--dev.sandbox.my.salesforce.com",
		},
	}, credentials.Credential{Data: []byte("token")})
	require.NoError(t, err)
	reconnect := url.Values{"reconnect": {string(made.ID)}}
	p.b.visit(p.link(salesforce.ID, "member", reconnect)).
		AssertProp("loginHost", "test.salesforce.com")
	require.Equal(t, "test.salesforce.com", p.signInHost(t, reconnect))
}

func TestConnectionPageDone(t *testing.T) {
	p := newConnectionPage(t, fakeGroups{})
	p.b.visit(connectionDonePath+"?provider=fakechat.test").
		AssertInertia("connections/done").
		AssertProp("providerName", "Fake chat")
}
