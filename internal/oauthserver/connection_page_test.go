package oauthserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/credentials"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	slackID  = credentials.ProviderID("slack.com")
	openaiID = credentials.ProviderID("openai.com")
)

// pageGroups is testGroup with the members given, each holding manage or not.
// Any other org is one pear has never heard of.
type pageGroups struct {
	fakeGroups
	members   map[syntax.DID]bool
	aboutErr  error
	manageErr error
	// unmanaged are providers nobody may manage.
	unmanaged map[string]bool
}

func (g pageGroups) IsMember(_ context.Context, org, actor syntax.DID) (bool, error) {
	if org != testGroup {
		return false, errors.New("unknown org")
	}
	_, ok := g.members[actor]
	return ok, nil
}

func (g pageGroups) AllowsCredential(
	_ context.Context, org, actor syntax.DID, provider, _ string, action scope.CredentialAction,
) (bool, error) {
	manage, ok := g.members[actor]
	manage = manage && !g.unmanaged[provider]
	return org == testGroup && ok && (manage || action != scope.CredentialManage), g.manageErr
}

func (g pageGroups) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}, g.aboutErr
}

// connectFixture is a sessionFixture whose testGroup has alice, who manages,
// and bob, who doesn't, with a redirect provider, a form provider and a
// private one.
type connectFixture struct {
	*sessionFixture
	creds  fakeCredentials
	groups pageGroups
}

func newConnectFixture(t *testing.T) *connectFixture {
	t.Helper()
	f := &connectFixture{sessionFixture: newSessionFixture(t)}
	f.creds = fakeCredentials{
		providers: map[credentials.ProviderID]credentials.Provider{
			slackID:  {ID: slackID, Name: "Slack", App: "slack"},
			openaiID: {ID: openaiID},
			"mcp":    {ID: "mcp", Private: true},
		},
		options: map[credentials.ProviderID]credentials.ConnectOption{
			slackID: {Kind: credentials.ConnectRedirect},
			openaiID: {Kind: credentials.ConnectForm, Fields: []credentials.Field{
				{Name: "apiKey", Label: "API key", Secret: true},
			}},
		},
		st: &fakeConnectState{},
	}
	f.groups = pageGroups{
		fakeGroups: fakeGroups{member: didA, apps: []string{f.app.clientID()}},
		members:    map[syntax.DID]bool{didA: true, didB: false},
	}
	f.use()
	return f
}

// use makes the server see the fixture's creds and groups as they are now.
func (f *connectFixture) use() {
	f.o.credentials = f.creds
	f.o.groups = f.groups
}

// link is a connection-page link for the org's own Slack connection, with
// overrides applied; an empty value removes a parameter.
func link(overrides ...string) string {
	q := url.Values{
		"provider": {string(slackID)}, "org": {testGroup.String()}, "owner": {"org"},
	}
	for i := 0; i < len(overrides); i += 2 {
		if overrides[i+1] == "" {
			q.Del(overrides[i])
		} else {
			q.Set(overrides[i], overrides[i+1])
		}
	}
	return connectPagePath + "?" + q.Encode()
}

// signedIn is a new browser with dids signed in, in that order.
func (f *connectFixture) signedIn(t *testing.T, dids ...syntax.DID) *testBrowser {
	t.Helper()
	b := newTestBrowser(t, f.srv)
	for _, did := range dids {
		f.signInAs(t, b, did)
		f.now = f.now.Add(time.Minute)
	}
	return b
}

// inertiaGet is an Inertia visit to u, without following its answer.
func inertiaGet(b *testBrowser, u string) landing {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, u, nil)
	req.Header.Set("X-Inertia", "true")
	return b.do(req, false)
}

// requireError requires u to show the error page with status and message.
func requireError(b *testBrowser, u string, status int, message string) {
	b.t.Helper()
	inertiaGet(b, u).res.AssertStatus(status).
		AssertInertia("Error").
		AssertProp("error.message", message)
}

// linkQuery is u's query with login_hint set to did.
func linkQuery(t *testing.T, u string, did syntax.DID) string {
	t.Helper()
	parsed, err := url.Parse(u)
	require.NoError(t, err)
	q := parsed.Query()
	q.Set("login_hint", did.String())
	return q.Encode()
}

func TestConnectPageAnonymousGoesToSignInAndBack(t *testing.T) {
	f := newConnectFixture(t)
	b := newTestBrowser(t, f.srv)
	page := link("login_hint", didA.String())

	signIn := redirectOf(t, b.step(page))
	require.Equal(t, sessionSignInPath, signIn.Path)
	require.Equal(t, page, signIn.Query().Get("return"))
	require.Equal(t, didA.String(), signIn.Query().Get("login_hint"))

	callback := f.finishSignIn(t, b, signIn.Query().Get("return"), didA.String())
	back := redirectOf(t, callback)
	require.Equal(t, connectPagePath, back.Path)
	b.visit(back.String()).
		AssertInertia("connections/connect").
		AssertProp("person.did", didA.String())
}

func TestConnectPageProps(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	page := link("provider", string(openaiID), "extra", "x y")
	query := linkQuery(t, page, didA)
	// Signing out must not ask for the person who just left.
	self := withLoginHint(connectPagePath+"?"+query, "")

	b.visit(page).
		AssertInertia("connections/connect").
		AssertProp("person", connectPerson{DID: didA, Handle: handleA.String()}).
		AssertProp("org", connectOrg{DID: testGroup, Name: "Gardeners"}).
		AssertProp("provider", connectProvider{ID: openaiID, Name: string(openaiID)}).
		AssertProp("owner", "org").
		AssertProp("using", "habitat").
		AssertProp("reconnect", false).
		AssertProp("name", string(openaiID)).
		AssertProp("kind", "form").
		AssertProp("fields", []credentialField{{Name: "apiKey", Label: "API key", Secret: true}}).
		AssertProp("returnHost", "").
		AssertProp("query", query).
		AssertProp("self", self).
		AssertProp("switchAccount",
			sessionChoosePath+"?"+url.Values{"return": {self}}.Encode())
}

func TestConnectPageOrgName(t *testing.T) {
	f := newConnectFixture(t)
	f.groups.aboutErr = errors.New("no about record")
	f.use()
	b := f.signedIn(t, didA)

	b.visit(link()).AssertProp("org.name", f.o.handleOf(t.Context(), testGroup))
}

func TestConnectPageUsingOrgClient(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.orgClients = map[credentials.AppID]credentials.OrgClient{"slack": {}}
	f.use()
	b := f.signedIn(t, didA)

	b.visit(link()).
		AssertProp("using", "org").
		AssertProp("kind", "redirect").
		AssertProp("fields", []credentialField{}).
		AssertProp("provider.name", "Slack")
}

func TestConnectPageActsAsHintedPerson(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)

	b.visit(link("login_hint", didA.String())).AssertProp("person.did", didA.String())
	requireError(b, link("login_hint", didB.String()),
		http.StatusForbidden, msgAdminMustConnect)
}

func TestConnectPageTwoPeopleNoHint(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)

	choose := redirectOf(t, b.step(link()))
	require.Equal(t, sessionChoosePath, choose.Path)
	require.Equal(t, link(), choose.Query().Get("return"))

	chosen := withLoginHint(choose.Query().Get("return"), didA)
	b.visit(chosen).AssertProp("person.did", didA.String())
}

func TestConnectPageHintNotSignedIn(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	// A link that fails every check still shows nothing about itself.
	page := link("provider", "nope", "login_hint", didC.String())

	signIn := redirectOf(t, b.step(page))

	require.Equal(t, sessionSignInPath, signIn.Path)
	require.Equal(t, page, signIn.Query().Get("return"))
	require.Equal(t, didC.String(), signIn.Query().Get("login_hint"))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

func TestConnectPageQueryPinsPerson(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	for _, page := range []string{link(), link("login_hint", handleA.String())} {
		b.visit(page).AssertProp("query", linkQuery(t, page, didA))
	}
}

func TestConnectPagePrivateOrUnknownProvider(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	for _, provider := range []string{"mcp", "nope", ""} {
		requireError(b, link("provider", provider),
			http.StatusNotFound, msgConnectorUnavailable)
	}
}

func TestConnectPageNonMemberAndUnknownOrgLookTheSame(t *testing.T) {
	f := newConnectFixture(t)
	f.groups.members = map[syntax.DID]bool{didA: true}
	f.use()
	member, outsider := f.signedIn(t, didA), f.signedIn(t, didB)

	requireError(outsider, link(), http.StatusNotFound, msgNoSuchOrg)
	requireError(outsider, link("owner", "member"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", "did:plc:nosuchorg"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", "gardeners.example.com"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", ""), http.StatusNotFound, msgNoSuchOrg)
}

func TestConnectPageOrgOwnerNeedsManage(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didB)

	requireError(b, link(), http.StatusForbidden, msgAdminMustConnect)
	for _, owner := range []string{"", "everyone"} {
		inertiaGet(b, link("owner", owner)).res.AssertStatus(http.StatusBadRequest)
	}
}

func TestConnectPageManageCheckedBeforeReconnect(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didB)

	// Someone who may not manage learns nothing of the org's connections.
	requireError(b, link("reconnect", "missing"), http.StatusForbidden, msgAdminMustConnect)
}

func TestConnectPageMemberOwnerNeedsNoRole(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didB)

	b.visit(link("owner", "member")).
		AssertInertia("connections/connect").
		AssertProp("owner", "member")
}

func TestConnectPageReconnectMustMatch(t *testing.T) {
	f := newConnectFixture(t)
	mine := conn(testGroup, "mine", string(slackID))
	mine.Member = didA
	bobs := conn(testGroup, "bobs", string(slackID))
	bobs.Member = didB
	f.creds.conns = []credentials.Connection{
		conn(testGroup, "orgs", string(slackID)),
		conn(testGroup, "other", string(openaiID)),
		conn("did:plc:otherorg", "elsewhere", string(slackID)),
		mine, bobs,
	}
	f.use()
	b := f.signedIn(t, didA)

	for owner, id := range map[string]string{"org": "orgs", "member": "mine"} {
		b.visit(link("owner", owner, "reconnect", id)).
			AssertProp("reconnect", true).
			AssertProp("name", "")
	}
	for _, tc := range []struct{ owner, id string }{
		{"org", "missing"},
		{"org", "other"},
		{"org", "elsewhere"},
		{"org", "mine"},
		{"member", "orgs"},
		{"member", "bobs"},
	} {
		requireError(b, link("owner", tc.owner, "reconnect", tc.id),
			http.StatusNotFound, msgNoSuchConnection)
	}
}

func TestConnectPageReturn(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	returnTo, err := url.Parse(f.app.redirectURI())
	require.NoError(t, err)

	b.visit(link("client_id", f.app.clientID(), "return_to", f.app.redirectURI())).
		AssertProp("returnHost", returnTo.Host)
}

func TestConnectPageDropsBadReturn(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	stranger := newTestClientApp(t, "atproto")

	for name, page := range map[string]string{
		"other origin": link(
			"client_id", f.app.clientID(), "return_to", "https://evil.example/back"),
		"unknown client": link("return_to", f.app.redirectURI()),
		"no app access": link(
			"client_id", stranger.clientID(), "return_to", stranger.redirectURI()),
	} {
		t.Run(name, func(t *testing.T) {
			b.t = t
			b.visit(page).
				AssertInertia("connections/connect").
				AssertProp("returnHost", "")
		})
	}
}

func TestConnectPageNoClient(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.optionErrs = map[credentials.ProviderID]error{slackID: credentials.ErrNoClient}
	f.use()
	b := f.signedIn(t, didA)

	requireError(b, link(), http.StatusConflict, msgNoClient)
}

func TestConnectPageDefaultName(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	b.visit(link()).AssertProp("name", "slack.com")

	taken := conn(testGroup, "c1", string(slackID))
	taken.Name = "slack.com"
	f.creds.conns = []credentials.Connection{taken}
	f.use()
	b.visit(link()).AssertProp("name", "slack.com-2")
	// The org's names don't take up a member's own.
	b.visit(link("owner", "member")).AssertProp("name", "slack.com")
}

func TestConnectPageGetChangesNothing(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	signedIn := f.probe(t, b)

	b.visit(link())
	b.visit(link("provider", string(openaiID)))

	require.Equal(t, fakeConnectState{}, *f.creds.st)
	require.Equal(t, signedIn, f.probe(t, b))
}

// formLink is a connection-page link for the form provider.
func formLink(overrides ...string) string {
	return link(append([]string{"provider", string(openaiID)}, overrides...)...)
}

// returning is formLink with a return_to that pear accepts.
func (f *connectFixture) returning(overrides ...string) string {
	return formLink(append([]string{
		"client_id", f.app.clientID(), "return_to", f.app.redirectURI(),
	}, overrides...)...)
}

// keyForm is a filled-in form of the form provider.
func keyForm() connectPageForm {
	return connectPageForm{Name: "work", Values: map[string]string{"apiKey": "sk-123"}}
}

// requireReturned requires res to send the browser back to the app with query.
func (f *connectFixture) requireReturned(t *testing.T, res landing, query url.Values) {
	t.Helper()
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t,
		f.app.redirectURI()+"?"+query.Encode(), res.header.Get("X-Inertia-Location"))
}

// requireRedirect requires res to be pear's 303 to a path, and returns it.
func requireRedirect(t *testing.T, res landing) *url.URL {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	return redirectOf(t, res)
}

func TestConnectPageFormConnects(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	res := b.inertiaPostJSON(f.returning(), keyForm())

	f.requireReturned(t, res, url.Values{
		"connection": {"newwork"}, "provider": {string(openaiID)},
	})
	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: openaiID, Name: "work", Actor: didA},
	}, f.creds.st.forms)
	require.Equal(t, []map[string]string{{"apiKey": "sk-123"}}, f.creds.st.formValues)
}

func TestConnectPageFormMemberOwner(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didB)

	b.inertiaPostJSON(formLink("owner", "member"), keyForm())

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Member: didB, Provider: openaiID, Name: "work", Actor: didB},
	}, f.creds.st.forms)
}

func TestConnectPageFormWithoutReturnShowsDone(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	res := b.inertiaPostJSON(formLink(), keyForm())

	res.res.AssertOK().
		AssertInertia("connections/done").
		AssertProp("message", "Done. You can close this tab.")
	require.Len(t, f.creds.st.added, 1)
}

func TestConnectPageFormErrorKeepsNonSecretValues(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.options[openaiID] = credentials.ConnectOption{
		Kind: credentials.ConnectForm,
		Fields: []credentials.Field{
			{Name: "label", Label: "Label"},
			{Name: "apiKey", Label: "API key", Secret: true},
		},
	}
	f.creds.st.formErrs = []error{
		fmt.Errorf("%s%w", submitFormPrefix, errors.New("api key sk-123 is invalid")),
	}
	f.use()
	b := f.signedIn(t, didA)
	page := formLink()

	posted := b.inertiaPostJSON(page, connectPageForm{
		Name: "work",
		Values: map[string]string{
			// A short value inside the key must not leave the rest of it.
			"label": "sk", "apiKey": "sk-123", "unknown": "sk-123",
		},
	})
	back := requireRedirect(t, posted)
	require.Equal(t, connectPagePath+"?"+linkQuery(t, page, didA), back.RequestURI())
	require.NotContains(t, posted.body+back.String(), "sk-123")

	shown := inertiaGet(b, back.RequestURI())
	shown.res.AssertOK().
		AssertInertia("connections/connect").
		AssertProp("error", "api key … is invalid").
		AssertProp("values", map[string]string{"label": "sk"})
	require.NotContains(t, shown.body, "sk-123")

	// The failure is shown once.
	again := inertiaGet(b, back.RequestURI())
	require.NotContains(t, again.body, "is invalid")
}

func TestConnectPageFormOtherErrorIsGeneric(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.st.formErrs = []error{errors.New("database is down: sk-123")}
	b := f.signedIn(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(f.returning(), keyForm()))

	shown := inertiaGet(b, back.RequestURI())
	shown.res.AssertOK().AssertProp("error", msgCredentialConnect)
	require.NotContains(t, shown.body, "sk-123")
}

func TestConnectPageFormNameTaken(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.st.formErrs = []error{nil, credentials.ErrNameTaken}
	b := f.signedIn(t, didA)
	b.inertiaPostJSON(formLink(), keyForm()).res.AssertOK()

	back := requireRedirect(t, b.inertiaPostJSON(formLink(), keyForm()))

	inertiaGet(b, back.RequestURI()).res.AssertOK().
		AssertInertia("connections/connect").
		AssertProp("error", "A connection with this name already exists.")
}

func TestConnectPageSubmitRechecksManage(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didB)

	res := b.inertiaPostJSON(formLink(), keyForm())

	res.res.AssertStatus(http.StatusForbidden).AssertProp("error.message", msgAdminMustConnect)
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageSubmitNeedsCSRF(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	req := b.newRequest(http.MethodPost, formLink(), url.Values{"name": {"work"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res := b.do(req, false)

	require.Equal(t, http.StatusForbidden, res.status, res.body)
	require.Equal(t, "token-mismatch", res.header.Get("X-Csrf-Error"))
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageSubmitAnonymous(t *testing.T) {
	f := newConnectFixture(t)
	b := newTestBrowser(t, f.srv)

	signIn := requireRedirect(t, b.inertiaPostJSON(formLink(), keyForm()))

	require.Equal(t, sessionSignInPath, signIn.Path)
	require.Equal(t, formLink(), signIn.Query().Get("return"))
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageSubmitActsAsPagePerson(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)
	page := formLink("login_hint", didA.String())
	b.visit(page).AssertProp("person.did", didA.String())
	f.signInAs(t, b, didB)

	b.inertiaPostJSON(page, keyForm())

	require.Len(t, f.creds.st.forms, 1)
	require.Equal(t, didA, f.creds.st.forms[0].Actor)
}

func TestConnectPageSubmitAfterPersonSignedOut(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)
	page := formLink("login_hint", didA.String())
	b.visit(page).AssertProp("person.did", didA.String())
	b.post(sessionSignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	signIn := requireRedirect(t, b.inertiaPostJSON(page, keyForm()))

	require.Equal(t, sessionSignInPath, signIn.Path)
	require.Equal(t, didA.String(), signIn.Query().Get("login_hint"))
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageSubmitUnreadableForm(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	res := b.inertiaPostJSON(formLink(), map[string]any{
		"name": "work", "values": map[string]any{"apiKey": 123456},
	})

	// Not sent back with its input flashed, which would store the secret.
	res.res.AssertStatus(http.StatusBadRequest).AssertProp("error.message", msgBadForm)
	require.NotContains(t, res.body, "123456")
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageCancel(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	cancel := connectPageForm{Cancel: true}

	f.requireReturned(t, b.inertiaPostJSON(f.returning(), cancel),
		url.Values{"error": {"cancelled"}})
	b.inertiaPostJSON(formLink(), cancel).res.AssertOK().
		AssertInertia("connections/done").
		AssertProp("heading", "Cancelled").
		AssertProp("message", "Cancelled. You can close this tab.")
	require.Equal(t, fakeConnectState{}, *f.creds.st)
}

func TestConnectPageReconnect(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.conns = []credentials.Connection{conn(testGroup, "orgs", string(openaiID))}
	f.use()
	b := f.signedIn(t, didA)

	b.inertiaPostJSON(formLink("reconnect", "orgs"), keyForm()).res.AssertOK()

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: openaiID, Reconnect: "orgs", Actor: didA},
	}, f.creds.st.forms)
}

func TestFinishWithoutReturnShowsFailure(t *testing.T) {
	f := newConnectFixture(t)
	browser := newBrowserWith(t, keyval_testutil.New(t), func(rt *routing.Router) {
		rt.Get("/finish", func(r *web.Request) *web.Response {
			code := returnCode(r.URL.Query().Get("code"))
			return f.o.finish("", credentials.Connection{}, code)
		})
	})
	b := newTestBrowser(t, serveOAuth(t, f.o, browser, nil))

	for code, message := range map[returnCode]string{
		returnDenied:  "The connection was refused.",
		returnExpired: "This sign-in expired. Start again from the app.",
		returnFailed:  "We couldn't connect this account. Try again.",
	} {
		requireError(b, "/finish?code="+string(code), http.StatusBadRequest, message)
	}
}

const slackAuthURL = "https://slack.example/authorize?client_id=x&state=s1"

// vendorCallback is where the provider of slackAuthURL sends the browser back.
const vendorCallback = credentialCallbackPath + "?state=s1&code=abc"

// startRedirect posts b's connect form on page, for a redirect provider.
func (f *connectFixture) startRedirect(t *testing.T, b *testBrowser, page string) {
	t.Helper()
	f.creds.st.startURL = slackAuthURL
	res := b.inertiaPostJSON(page, connectPageForm{Name: "work"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, slackAuthURL, res.header.Get("X-Inertia-Location"))
}

// slackReturning is link with a return_to that pear accepts.
func (f *connectFixture) slackReturning() string {
	return link("client_id", f.app.clientID(), "return_to", f.app.redirectURI())
}

// requireSentBack requires res, the answer to a plain request, to send the
// browser to the app with query.
func (f *connectFixture) requireSentBack(t *testing.T, res landing, query url.Values) {
	t.Helper()
	require.Equal(t, http.StatusFound, res.status, res.body)
	require.Equal(t, f.app.redirectURI()+"?"+query.Encode(), res.header.Get("Location"))
}

func connected() url.Values {
	return url.Values{"connection": {"oauth1"}, "provider": {string(slackID)}}
}

func errorCode(code returnCode) url.Values {
	return url.Values{"error": {string(code)}}
}

func TestConnectPageRedirectRoundTrip(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	f.startRedirect(t, b, f.slackReturning())

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: slackID, Name: "work", Actor: didA},
	}, f.creds.st.starts)
	require.Equal(t,
		[]string{"https://habitat.example/oauth/credential-callback"}, f.creds.st.redirects)

	f.requireSentBack(t, b.step(vendorCallback), connected())
	require.Len(t, f.creds.st.completes, 1)
	require.Equal(t, didA, f.creds.st.completes[0].caller)
	require.Equal(t, "s1", f.creds.st.completes[0].state)
	require.Equal(t, "abc", f.creds.st.completes[0].query.Get("code"))
}

func TestConnectPageRedirectReconnect(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.conns = []credentials.Connection{conn(testGroup, "orgs", string(slackID))}
	f.use()
	b := f.signedIn(t, didA)

	f.startRedirect(t, b, link("reconnect", "orgs"))

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: slackID, Reconnect: "orgs", Actor: didA},
	}, f.creds.st.starts)
}

func TestConnectPageRedirectStartFails(t *testing.T) {
	f := newConnectFixture(t)
	f.creds.st.startURL = slackAuthURL
	f.creds.st.startErr = errors.New("vendor is down")
	b := f.signedIn(t, didA)

	f.requireReturned(t,
		b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: "work"}),
		errorCode(returnFailed))
	b.inertiaPostJSON(link(), connectPageForm{Name: "work"}).res.
		AssertStatus(http.StatusBadRequest).
		AssertProp("error.message", msgCredentialConnect)
}

func TestConnectPageCallbackAnonymousIsExpired(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.now = f.now.Add(12*time.Hour + time.Second)

	f.requireSentBack(t, b.step(vendorCallback), errorCode(returnExpired))
	require.Empty(t, f.creds.st.completes)
}

func TestConnectPageCallbackCompletesAsStarter(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.signInAs(t, b, didB)

	f.requireSentBack(t, b.step(vendorCallback), connected())
	require.Len(t, f.creds.st.completes, 1)
	require.Equal(t, didA, f.creds.st.completes[0].caller)
}

func TestConnectPageCallbackStarterSignedOut(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)
	f.startRedirect(t, b, f.slackReturning()+"&login_hint="+url.QueryEscape(didA.String()))
	b.post(sessionSignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	f.requireSentBack(t, b.step(vendorCallback), errorCode(returnExpired))
	require.Empty(t, f.creds.st.completes)
}

// Signing out everyone drops the browser ID, and with it what the browser had
// in progress.
func TestConnectPageCallbackSoleStarterSignedOut(t *testing.T) {
	for name, did := range map[string]string{"one": didA.String(), "everyone": ""} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t)
			b := f.signedIn(t, didA)
			f.startRedirect(t, b, f.slackReturning())
			b.post(sessionSignOutPath, url.Values{"did": {did}, "return": {"/"}})
			require.Empty(t, f.probe(t, b))

			requireError(b, vendorCallback, http.StatusBadRequest, msgRequestExpired)
			require.Empty(t, f.creds.st.completes)
		})
	}
}

func TestConnectPageCallbackRechecksPermission(t *testing.T) {
	for name, tc := range map[string]struct {
		owner  string
		change func(*connectFixture)
		code   returnCode
	}{
		"lost manage": {"org", func(f *connectFixture) { f.groups.members[didA] = false }, returnDenied},
		"left org":    {"org", func(f *connectFixture) { delete(f.groups.members, didA) }, returnDenied},
		"left org, own connection": {
			"member", func(f *connectFixture) { delete(f.groups.members, didA) }, returnDenied,
		},
		"manage unknown": {
			"org",
			func(f *connectFixture) { f.groups.manageErr = errors.New("policy store is down") },
			returnFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t)
			b := f.signedIn(t, didA)
			f.startRedirect(t, b, f.slackReturning()+"&owner="+tc.owner)
			tc.change(f)
			f.use()

			f.requireSentBack(t, b.step(vendorCallback), errorCode(tc.code))
			require.Empty(t, f.creds.st.completes)
		})
	}
}

func TestConnectPageCallbackDeniedWithoutReturn(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, link())
	f.groups.members[didA] = false
	f.use()

	requireError(b, vendorCallback, http.StatusBadRequest, msgConnectDenied)
	require.Empty(t, f.creds.st.completes)
}

func TestConnectPageRedirectNameTaken(t *testing.T) {
	f := newConnectFixture(t)
	taken := conn(testGroup, "c1", string(openaiID))
	taken.Name = "work"
	f.creds.conns = []credentials.Connection{taken}
	f.creds.st.startURL = slackAuthURL
	f.use()
	b := f.signedIn(t, didA)

	posted := b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: "work"})

	back := requireRedirect(t, posted)
	require.Equal(t,
		connectPagePath+"?"+linkQuery(t, f.slackReturning(), didA), back.RequestURI())
	b.visit(back.String()).
		AssertInertia("connections/connect").
		AssertProp("error", msgNameTaken).
		AssertProp("name", "work")
	require.Empty(t, f.creds.st.starts)

	// Names are the owner's: the org's don't take up a member's own.
	f.startRedirect(t, b, link("owner", "member"))
}

func TestConnectPageCallbackReload(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())

	first := b.step(vendorCallback)
	f.requireSentBack(t, first, connected())

	f.requireSentBack(t, b.step(vendorCallback), connected())
	require.Len(t, f.creds.st.completes, 1)
}

func TestConnectPageCallbackReloadAfterFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		query   string
		message string
		code    returnCode
	}{
		"denied": {"&error=access_denied", msgConnectDenied, returnDenied},
		"failed": {"&error=server_error", msgCredentialConnect, returnFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t)
			b := f.signedIn(t, didA)

			f.startRedirect(t, b, link())
			for range 2 {
				requireError(b, vendorCallback+tc.query, http.StatusBadRequest, tc.message)
			}

			f.startRedirect(t, b, f.slackReturning())
			for range 2 {
				f.requireSentBack(t, b.step(vendorCallback+tc.query), errorCode(tc.code))
			}
			require.Empty(t, f.creds.st.completes)
		})
	}
}

func TestConnectPageCallbackReloadAfterExpired(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, link())
	f.now = f.now.Add(signedInLifetime + time.Second)

	for range 2 {
		requireError(b, vendorCallback, http.StatusBadRequest, msgSignInExpired)
	}
	require.Empty(t, f.creds.st.completes)
}

// A second hit while the first is still completing knows no outcome to give.
func TestConnectPageCallbackStillCompleting(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.probe(t, b)
	_, ok := f.o.flows.credentialState(t.Context(), f.browser, "s1")
	require.True(t, ok)

	requireError(b, vendorCallback, http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.creds.st.completes)
}

func TestConnectPageRedirectNeedsName(t *testing.T) {
	for _, name := range []string{"", "  \t"} {
		f := newConnectFixture(t)
		f.creds.st.startURL = slackAuthURL
		b := f.signedIn(t, didA)

		back := requireRedirect(t,
			b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: name}))

		b.visit(back.String()).
			AssertInertia("connections/connect").
			AssertProp("error", msgCredentialConnect)
		require.Empty(t, f.creds.st.starts)
	}
}

func TestConnectPageCallbackWithoutReturn(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, link())

	for range 2 {
		inertiaGet(b, vendorCallback).res.AssertOK().
			AssertInertia("connections/done").
			AssertProp("message", "Done. You can close this tab.")
	}
	require.Len(t, f.creds.st.completes, 1)
}

func TestConnectPageCallbackFromOtherSession(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	other := f.signedIn(t, didA)

	requireError(other, vendorCallback, http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.creds.st.completes)

	f.requireSentBack(t, b.step(vendorCallback), connected())
}

func TestConnectPageCallbackVendorDenied(t *testing.T) {
	for vendorError, code := range map[string]returnCode{
		"access_denied": returnDenied,
		"server_error":  returnFailed,
	} {
		t.Run(vendorError, func(t *testing.T) {
			f := newConnectFixture(t)
			b := f.signedIn(t, didA)
			f.startRedirect(t, b, f.slackReturning())

			res := b.step(credentialCallbackPath + "?state=s1&error=" + vendorError)

			f.requireSentBack(t, res, errorCode(code))
			require.Empty(t, f.creds.st.completes)
		})
	}
}

func TestConnectPageCallbackFails(t *testing.T) {
	for _, cause := range []error{
		credentials.ErrDenied, credentials.ErrFlowCaller,
		errors.New("exchange of code abc failed"),
	} {
		f := newConnectFixture(t)
		f.creds.st.completeErr = cause
		b := f.signedIn(t, didA)
		f.startRedirect(t, b, f.slackReturning())
		logs := captureLogs(t)

		f.requireSentBack(t, b.step(vendorCallback), errorCode(returnFailed))
		require.NotContains(t, logs.String(), "code abc")
	}
}

func TestConnectPageCallbackAfterFlowExpired(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	require.NoError(t, f.o.flows.kv.Delete(t.Context(), credentialStateKey("s1")))

	requireError(b, vendorCallback, http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.creds.st.completes)
}

func TestConsentCallbackUnchanged(t *testing.T) {
	st := &fakeConnectState{startURL: slackAuthURL}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})

	back := c.b.step(vendorCallback)

	require.Equal(t, http.StatusSeeOther, back.status, back.body)
	require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	require.Len(t, st.completes, 1)
}

// failedSubmit fails a submit of page's form, leaving its flash for the next
// page b loads, which it returns.
func (f *connectFixture) failedSubmit(t *testing.T, b *testBrowser, page string) string {
	t.Helper()
	f.creds.st.formErrs = append(f.creds.st.formErrs, credentials.ErrNameTaken)
	return requireRedirect(t, b.inertiaPostJSON(page, keyForm())).RequestURI()
}

func TestConnectPageFormErrorKeepsTypedName(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA)

	back := f.failedSubmit(t, b, formLink())

	b.visit(back).AssertProp("name", "work")
	b.visit(back).AssertProp("name", string(openaiID))
}

func TestConnectPageFlashBelongsToItsLink(t *testing.T) {
	f := newConnectFixture(t)
	b := f.signedIn(t, didA, didB)
	page := formLink("owner", "member", "login_hint", didA.String())

	for name, other := range map[string]string{
		"provider": link("owner", "member", "login_hint", didA.String()),
		"person":   formLink("owner", "member", "login_hint", didB.String()),
		"owner":    formLink("owner", "org", "login_hint", didA.String()),
	} {
		t.Run(name, func(t *testing.T) {
			b.t = t
			f.failedSubmit(t, b, page)

			shown := inertiaGet(b, other)

			shown.res.AssertOK().AssertInertia("connections/connect")
			require.NotContains(t, shown.body, "already exists")
			require.NotContains(t, shown.body, `"work"`)
		})
	}
}

// captureLogs collects what is logged for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}
