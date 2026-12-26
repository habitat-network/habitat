package connections

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/signin"
	telemetry_testutil "github.com/habitat-network/habitat/internal/telemetry/testutil"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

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

// linkQuery is u's query with login_hint set to did.
func linkQuery(t *testing.T, u string, did syntax.DID) string {
	t.Helper()
	parsed, err := url.Parse(u)
	require.NoError(t, err)
	q := parsed.Query()
	q.Set("login_hint", did.String())
	return q.Encode()
}

func TestConnectPageProps(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	page := link("provider", string(openaiID), "extra", "x y")
	query := linkQuery(t, page, didA)
	// Signing out must not ask for the person who just left.
	self := signin.WithLoginHint(connectPagePath+"?"+query, "")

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
		AssertProp("fields", []EntryField{{Name: "apiKey", Label: "API key", Secret: true}}).
		AssertProp("returnHost", "").
		AssertProp("query", query).
		AssertProp("self", self).
		AssertProp("switchAccount",
			signin.ChoosePath+"?"+url.Values{"return": {self}}.Encode())
}

func TestConnectPageOrgName(t *testing.T) {
	f := newPageFixture(t)
	f.roles.aboutErr = errors.New("no about record")
	f.use()
	b := f.signedInAs(t, didA)

	b.visit(link()).AssertProp("org.name", testGroup.String())
}

func TestConnectPageUsingOrgClient(t *testing.T) {
	f := newPageFixture(t)
	f.store.OrgClients = map[credentials.AppID]credentials.OrgClient{"slack": {}}
	f.use()
	b := f.signedInAs(t, didA)

	b.visit(link()).
		AssertProp("using", "org").
		AssertProp("kind", "redirect").
		AssertProp("fields", []EntryField{}).
		AssertProp("provider.name", "Slack")
}

func TestConnectPageActsAsHintedPerson(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)

	b.visit(link("login_hint", didA.String())).AssertProp("person.did", didA.String())
	requireError(b, link("login_hint", didB.String()),
		http.StatusForbidden, msgAdminMustConnect)
}

func TestConnectPageTwoPeopleNoHint(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)

	choose := requireRedirect(t, b.step(link()))
	require.Equal(t, signin.ChoosePath, choose.Path)
	require.Equal(t, link(), choose.Query().Get("return"))

	chosen := signin.WithLoginHint(choose.Query().Get("return"), didA)
	b.visit(chosen).AssertProp("person.did", didA.String())
}

func TestConnectPageHintNotSignedIn(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	// A link that fails every check still shows nothing about itself.
	page := link("provider", "nope", "login_hint", didC.String())

	signIn := requireRedirect(t, b.step(page))

	require.Equal(t, signin.PagePath, signIn.Path)
	require.Equal(t, page, signIn.Query().Get("return"))
	require.Equal(t, didC.String(), signIn.Query().Get("login_hint"))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

func TestConnectPageQueryPinsPerson(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	for _, page := range []string{link(), link("login_hint", handleA.String())} {
		b.visit(page).AssertProp("query", linkQuery(t, page, didA))
	}
}

func TestConnectPagePrivateOrUnknownProvider(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	for _, provider := range []string{"mcp", "nope", ""} {
		requireError(b, link("provider", provider),
			http.StatusNotFound, msgConnectorUnavailable)
	}
}

func TestConnectPageNonMemberAndUnknownOrgLookTheSame(t *testing.T) {
	f := newPageFixture(t)
	f.roles.members = map[syntax.DID]bool{didA: true}
	f.use()
	member, outsider := f.signedInAs(t, didA), f.signedInAs(t, didB)

	requireError(outsider, link(), http.StatusNotFound, msgNoSuchOrg)
	requireError(outsider, link("owner", "member"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", "did:plc:nosuchorg"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", "gardeners.example.com"), http.StatusNotFound, msgNoSuchOrg)
	requireError(member, link("org", ""), http.StatusNotFound, msgNoSuchOrg)
}

func TestConnectPageOrgOwnerNeedsManage(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)

	requireError(b, link(), http.StatusForbidden, msgAdminMustConnect)
	for _, owner := range []string{"", "everyone"} {
		inertiaGet(b, link("owner", owner)).AssertStatus(http.StatusBadRequest)
	}
}

func TestConnectPageManageCheckedBeforeReconnect(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)

	// Someone who may not manage learns nothing of the org's connections.
	requireError(b, link("reconnect", "missing"), http.StatusForbidden, msgAdminMustConnect)
}

func TestConnectPageMemberOwnerNeedsNoRole(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)

	b.visit(link("owner", "member")).
		AssertInertia("connections/connect").
		AssertProp("owner", "member")
}

func TestConnectPageReconnectMustMatch(t *testing.T) {
	f := newPageFixture(t)
	mine := testutil.Conn(testGroup, "mine", string(slackID))
	mine.Member = didA
	bobs := testutil.Conn(testGroup, "bobs", string(slackID))
	bobs.Member = didB
	f.store.Conns = []credentials.Connection{
		testutil.Conn(testGroup, "orgs", string(slackID)),
		testutil.Conn(testGroup, "other", string(openaiID)),
		testutil.Conn("did:plc:otherorg", "elsewhere", string(slackID)),
		mine, bobs,
	}
	f.use()
	b := f.signedInAs(t, didA)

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
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	b.visit(link("client_id", testApp, "return_to", appReturn)).
		AssertProp("returnHost", "app.example")
}

func TestConnectPageDropsBadReturn(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	for name, page := range map[string]string{
		"other origin": link(
			"client_id", testApp, "return_to", "https://evil.example/back"),
		"unknown client": link("return_to", appReturn),
		"no app access": link(
			"client_id", "https://stranger.example/client", "return_to", appReturn),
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
	f := newPageFixture(t)
	f.store.OptionErrs = map[credentials.ProviderID]error{slackID: credentials.ErrNoClient}
	f.use()
	b := f.signedInAs(t, didA)

	requireError(b, link(), http.StatusConflict, msgNoClient)
}

func TestConnectPageDefaultName(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	b.visit(link()).AssertProp("name", "slack.com")

	taken := testutil.Conn(testGroup, "c1", string(slackID))
	taken.Name = "slack.com"
	f.store.Conns = []credentials.Connection{taken}
	f.use()
	b.visit(link()).AssertProp("name", "slack.com-2")
	// The org's names don't take up a member's own.
	b.visit(link("owner", "member")).AssertProp("name", "slack.com")
}

func TestConnectPageGetChangesNothing(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	signedIn := f.probe(t, b)

	b.visit(link())
	b.visit(link("provider", string(openaiID)))

	require.Equal(t, testutil.ConnectState{}, *f.store.State)
	require.Equal(t, signedIn, f.probe(t, b))
}

// formLink is a connection-page link for the form provider.
func formLink(overrides ...string) string {
	return link(append([]string{"provider", string(openaiID)}, overrides...)...)
}

// returning is formLink with a return_to that pear accepts.
func (f *pageFixture) returning(overrides ...string) string {
	return formLink(append([]string{
		"client_id", testApp, "return_to", appReturn,
	}, overrides...)...)
}

// keyForm is a filled-in form of the form provider.
func keyForm() connectPageForm {
	return connectPageForm{Name: "work", Values: map[string]string{"apiKey": "sk-123"}}
}

// requireReturned requires res to send the browser back to the app with query.
func (f *pageFixture) requireReturned(t *testing.T, res *webtest.Response, query url.Values) {
	t.Helper()
	require.Equal(t, http.StatusConflict, res.Status, res.Body)
	require.Equal(t,
		appReturn+"?"+query.Encode(), res.Header.Get("X-Inertia-Location"))
}

func TestConnectPageFormConnects(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	res := b.inertiaPostJSON(f.returning(), keyForm())

	f.requireReturned(t, res, url.Values{
		"connection": {"newwork"}, "provider": {string(openaiID)},
	})
	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: openaiID, Name: "work", Actor: didA},
	}, f.store.State.Forms)
	require.Equal(t, []map[string]string{{"apiKey": "sk-123"}}, f.store.State.FormValues)
}

func TestConnectPageFormMemberOwner(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)

	b.inertiaPostJSON(formLink("owner", "member"), keyForm())

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Member: didB, Provider: openaiID, Name: "work", Actor: didB},
	}, f.store.State.Forms)
}

func TestConnectPageFormWithoutReturnShowsDone(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	res := b.inertiaPostJSON(formLink(), keyForm())

	res.AssertOK().
		AssertInertia("connections/done").
		AssertProp("message", "Done. You can close this tab.")
	require.Len(t, f.store.State.Added, 1)
}

func TestConnectPageFormErrorKeepsNonSecretValues(t *testing.T) {
	f := newPageFixture(t)
	f.store.Options[openaiID] = credentials.ConnectOption{
		Kind: credentials.ConnectForm,
		Fields: []credentials.Field{
			{Name: "label", Label: "Label"},
			{Name: "apiKey", Label: "API key", Secret: true},
		},
	}
	f.store.State.FormErrs = []error{
		fmt.Errorf("%s%w", submitFormPrefix, errors.New("api key sk-123 is invalid")),
	}
	f.use()
	b := f.signedInAs(t, didA)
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
	require.NotContains(t, posted.Body+back.String(), "sk-123")

	shown := inertiaGet(b, back.RequestURI())
	shown.AssertOK().
		AssertInertia("connections/connect").
		AssertProp("error", "api key … is invalid").
		AssertProp("values", map[string]string{"label": "sk"})
	require.NotContains(t, shown.Body, "sk-123")

	// The failure is shown once.
	again := inertiaGet(b, back.RequestURI())
	require.NotContains(t, again.Body, "is invalid")
}

func TestConnectPageFormOtherErrorIsGeneric(t *testing.T) {
	f := newPageFixture(t)
	f.store.State.FormErrs = []error{errors.New("database is down: sk-123")}
	b := f.signedInAs(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(f.returning(), keyForm()))

	shown := inertiaGet(b, back.RequestURI())
	shown.AssertOK().AssertProp("error", msgCredentialConnect)
	require.NotContains(t, shown.Body, "sk-123")
}

func TestConnectPageFormNameTaken(t *testing.T) {
	f := newPageFixture(t)
	f.store.State.FormErrs = []error{nil, credentials.ErrNameTaken}
	b := f.signedInAs(t, didA)
	b.inertiaPostJSON(formLink(), keyForm()).AssertOK()

	back := requireRedirect(t, b.inertiaPostJSON(formLink(), keyForm()))

	inertiaGet(b, back.RequestURI()).AssertOK().
		AssertInertia("connections/connect").
		AssertProp("error", "A connection with this name already exists.")
}

func TestConnectPageSubmitRechecksManage(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)

	res := b.inertiaPostJSON(formLink(), keyForm())

	res.AssertStatus(http.StatusForbidden).AssertProp("error.message", msgAdminMustConnect)
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageSubmitNeedsCSRF(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	req := b.newRequest(http.MethodPost, formLink(), url.Values{"name": {"work"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res := b.client.Do(req)

	require.Equal(t, http.StatusForbidden, res.Status, res.Body)
	require.Equal(t, "token-mismatch", res.Header.Get("X-Csrf-Error"))
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageSubmitAnonymous(t *testing.T) {
	f := newPageFixture(t)
	b := f.newBrowser(t)

	signIn := requireRedirect(t, b.inertiaPostJSON(formLink(), keyForm()))

	require.Equal(t, signin.PagePath, signIn.Path)
	require.Equal(t, formLink(), signIn.Query().Get("return"))
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageSubmitActsAsPagePerson(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)
	page := formLink("login_hint", didA.String())
	b.visit(page).AssertProp("person.did", didA.String())
	f.signInAs(t, b, didB)

	b.inertiaPostJSON(page, keyForm())

	require.Len(t, f.store.State.Forms, 1)
	require.Equal(t, didA, f.store.State.Forms[0].Actor)
}

func TestConnectPageSubmitAfterPersonSignedOut(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)
	page := formLink("login_hint", didA.String())
	b.visit(page).AssertProp("person.did", didA.String())
	b.post(signin.SignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	signIn := requireRedirect(t, b.inertiaPostJSON(page, keyForm()))

	require.Equal(t, signin.PagePath, signIn.Path)
	require.Equal(t, didA.String(), signIn.Query().Get("login_hint"))
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageSubmitUnreadableForm(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	res := b.inertiaPostJSON(formLink(), map[string]any{
		"name": "work", "values": map[string]any{"apiKey": 123456},
	})

	// Not sent back with its input flashed, which would store the secret.
	res.AssertStatus(http.StatusBadRequest).AssertProp("error.message", msgBadForm)
	require.NotContains(t, res.Body, "123456")
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageCancel(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	cancel := connectPageForm{Cancel: true}

	f.requireReturned(t, b.inertiaPostJSON(f.returning(), cancel),
		url.Values{"error": {"cancelled"}})
	b.inertiaPostJSON(formLink(), cancel).AssertOK().
		AssertInertia("connections/done").
		AssertProp("heading", "Cancelled").
		AssertProp("message", "Cancelled. You can close this tab.")
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageReconnect(t *testing.T) {
	f := newPageFixture(t)
	f.store.Conns = []credentials.Connection{testutil.Conn(testGroup, "orgs", string(openaiID))}
	f.use()
	b := f.signedInAs(t, didA)

	b.inertiaPostJSON(formLink("reconnect", "orgs"), keyForm()).AssertOK()

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: openaiID, Reconnect: "orgs", Actor: didA},
	}, f.store.State.Forms)
}

func TestFinishWithoutReturnShowsFailure(t *testing.T) {
	f := newPageFixture(t)
	f.handler = webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
		rt.Get("/finish", func(r *web.Request) *web.Response {
			code := returnCode(r.URL.Query().Get("code"))
			return f.s.finish("", credentials.Connection{}, code)
		})
	})
	b := f.newBrowser(t)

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

// fromVendor is where the callback at path sends b: the finish step.
func fromVendor(t *testing.T, b *testBrowser, path string) string {
	t.Helper()
	loc := requireRedirect(t, b.step(path))
	require.Equal(t, finishPath, loc.Path)
	return loc.RequestURI()
}

// startRedirect posts b's connect form on page, for a redirect provider.
func (f *pageFixture) startRedirect(t *testing.T, b *testBrowser, page string) {
	t.Helper()
	f.store.State.StartURL = slackAuthURL
	res := b.inertiaPostJSON(page, connectPageForm{Name: "work"})
	require.Equal(t, http.StatusConflict, res.Status, res.Body)
	require.Equal(t, slackAuthURL, res.Header.Get("X-Inertia-Location"))
}

// slackReturning is link with a return_to that pear accepts.
func (f *pageFixture) slackReturning() string {
	return link("client_id", testApp, "return_to", appReturn)
}

// requireSentBack requires res, the answer to a plain request, to send the
// browser to the app with query.
func (f *pageFixture) requireSentBack(t *testing.T, res *webtest.Response, query url.Values) {
	t.Helper()
	require.Equal(t, http.StatusFound, res.Status, res.Body)
	require.Equal(t, appReturn+"?"+query.Encode(), res.Header.Get("Location"))
}

func connected() url.Values {
	return url.Values{"connection": {"oauth1"}, "provider": {string(slackID)}}
}

func errorCode(code returnCode) url.Values {
	return url.Values{"error": {string(code)}}
}

func TestConnectPageRedirectRoundTrip(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	f.startRedirect(t, b, f.slackReturning())

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: slackID, Name: "work", Actor: didA},
	}, f.store.State.Starts)
	require.Equal(t,
		[]string{testIssuer + "/oauth/credential-callback"}, f.store.State.Redirects)

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	require.Len(t, f.store.State.Completes, 1)
	require.Equal(t, didA, f.store.State.Completes[0].Caller)
	require.Equal(t, "s1", f.store.State.Completes[0].State)
	require.Equal(t, "abc", f.store.State.Completes[0].Query.Get("code"))
}

func TestConnectPageRedirectReconnect(t *testing.T) {
	f := newPageFixture(t)
	f.store.Conns = []credentials.Connection{testutil.Conn(testGroup, "orgs", string(slackID))}
	f.use()
	b := f.signedInAs(t, didA)

	f.startRedirect(t, b, link("reconnect", "orgs"))

	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Provider: slackID, Reconnect: "orgs", Actor: didA},
	}, f.store.State.Starts)
}

func TestConnectPageRedirectStartFails(t *testing.T) {
	f := newPageFixture(t)
	f.store.State.StartURL = slackAuthURL
	f.store.State.StartErr = errors.New("vendor is down")
	b := f.signedInAs(t, didA)

	f.requireReturned(t,
		b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: "work"}),
		errorCode(returnFailed))
	b.inertiaPostJSON(link(), connectPageForm{Name: "work"}).
		AssertStatus(http.StatusBadRequest).
		AssertProp("error.message", msgCredentialConnect)
}

func TestConnectPageCallbackAnonymousIsExpired(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.now = f.now.Add(12*time.Hour + time.Second)

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), errorCode(returnExpired))
	require.Empty(t, f.store.State.Completes)
}

func TestConnectPageCallbackCompletesAsStarter(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.signInAs(t, b, didB)

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	require.Len(t, f.store.State.Completes, 1)
	require.Equal(t, didA, f.store.State.Completes[0].Caller)
}

func TestConnectPageCallbackStarterSignedOut(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)
	f.startRedirect(t, b, f.slackReturning()+"&login_hint="+url.QueryEscape(didA.String()))
	b.post(signin.SignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), errorCode(returnExpired))
	require.Empty(t, f.store.State.Completes)
}

// Signing out everyone drops the browser ID, and with it what the browser had
// in progress.
func TestConnectPageCallbackSoleStarterSignedOut(t *testing.T) {
	for name, did := range map[string]string{"one": didA.String(), "everyone": ""} {
		t.Run(name, func(t *testing.T) {
			f := newPageFixture(t)
			b := f.signedInAs(t, didA)
			f.startRedirect(t, b, f.slackReturning())
			b.post(signin.SignOutPath, url.Values{"did": {did}, "return": {"/"}})
			require.Empty(t, f.probe(t, b))

			requireError(b, vendorCallback, http.StatusBadRequest, msgRequestExpired)
			require.Empty(t, f.store.State.Completes)
		})
	}
}

func TestConnectPageCallbackRechecksPermission(t *testing.T) {
	for name, tc := range map[string]struct {
		owner  string
		change func(*pageFixture)
		code   returnCode
	}{
		"lost manage": {"org", func(f *pageFixture) { f.roles.members[didA] = false }, returnDenied},
		"left org":    {"org", func(f *pageFixture) { delete(f.roles.members, didA) }, returnDenied},
		"left org, own connection": {
			"member", func(f *pageFixture) { delete(f.roles.members, didA) }, returnDenied,
		},
		"manage unknown": {
			"org",
			func(f *pageFixture) { f.roles.manageErr = errors.New("policy store is down") },
			returnFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPageFixture(t)
			b := f.signedInAs(t, didA)
			f.startRedirect(t, b,
				link("owner", tc.owner, "client_id", testApp, "return_to", appReturn))
			tc.change(f)
			f.use()

			f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), errorCode(tc.code))
			require.Empty(t, f.store.State.Completes)
		})
	}
}

// Any member may connect their own account, without manage.
func TestConnectPageCallbackOwnConnection(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didB)
	f.startRedirect(t, b,
		link("owner", "member", "client_id", testApp, "return_to", appReturn))
	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Member: didB, Provider: slackID, Name: "work", Actor: didB},
	}, f.store.State.Starts)

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	require.Len(t, f.store.State.Completes, 1)
	require.Equal(t, didB, f.store.State.Completes[0].Caller)
}

func TestConnectPageCallbackDeniedWithoutReturn(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, link())
	f.roles.members[didA] = false
	f.use()

	requireError(
		b, fromVendor(t, b, vendorCallback), http.StatusBadRequest, msgConnectDenied)
	require.Empty(t, f.store.State.Completes)
}

func TestConnectPageRedirectNameTaken(t *testing.T) {
	f := newPageFixture(t)
	taken := testutil.Conn(testGroup, "c1", string(openaiID))
	taken.Name = "work"
	f.store.Conns = []credentials.Connection{taken}
	f.store.State.StartURL = slackAuthURL
	f.use()
	b := f.signedInAs(t, didA)

	posted := b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: "work"})

	back := requireRedirect(t, posted)
	require.Equal(t,
		connectPagePath+"?"+linkQuery(t, f.slackReturning(), didA), back.RequestURI())
	b.visit(back.String()).
		AssertInertia("connections/connect").
		AssertProp("error", msgNameTaken).
		AssertProp("name", "work")
	require.Empty(t, f.store.State.Starts)

	// Names are the owner's: the org's don't take up a member's own.
	f.startRedirect(t, b, link("owner", "member"))
}

func TestConnectPageCallbackReload(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())

	first := b.step(fromVendor(t, b, vendorCallback))
	f.requireSentBack(t, first, connected())

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	require.Len(t, f.store.State.Completes, 1)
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
			f := newPageFixture(t)
			b := f.signedInAs(t, didA)

			f.startRedirect(t, b, link())
			for range 2 {
				requireError(
					b,
					fromVendor(t, b, vendorCallback+tc.query),
					http.StatusBadRequest,
					tc.message,
				)
			}

			f.startRedirect(t, b, f.slackReturning())
			for range 2 {
				f.requireSentBack(
					t,
					b.step(fromVendor(t, b, vendorCallback+tc.query)),
					errorCode(tc.code),
				)
			}
			require.Empty(t, f.store.State.Completes)
		})
	}
}

func TestConnectPageCallbackReloadAfterExpired(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, link())
	f.now = f.now.Add(12*time.Hour + time.Second)

	for range 2 {
		requireError(
			b, fromVendor(t, b, vendorCallback), http.StatusBadRequest, msgSignInExpired)
	}
	require.Empty(t, f.store.State.Completes)
}

// A second hit while the first is still completing knows no outcome to give.
func TestConnectPageCallbackStillCompleting(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.probe(t, b)
	_, ok := f.s.credentialState(t.Context(), f.browser, "s1")
	require.True(t, ok)

	requireError(b, fromVendor(t, b, vendorCallback), http.StatusConflict, msgStillConnecting)
	require.Empty(t, f.store.State.Completes)
}

// Reloading while the first visit is still connecting drops that visit's
// request, but not what it is doing.
func TestConnectPageCallbackDropped(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	ctx, drop := context.WithCancel(t.Context())
	f.store.State.OnComplete = drop

	b.client.Do(b.newRequest(http.MethodGet, vendorCallback, nil).WithContext(ctx))

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	require.Len(t, f.store.State.Completes, 1)
}

func TestConnectPageRedirectNeedsName(t *testing.T) {
	for _, name := range []string{"", "  \t"} {
		f := newPageFixture(t)
		f.store.State.StartURL = slackAuthURL
		b := f.signedInAs(t, didA)

		back := requireRedirect(t,
			b.inertiaPostJSON(f.slackReturning(), connectPageForm{Name: name}))

		b.visit(back.String()).
			AssertInertia("connections/connect").
			AssertProp("error", msgCredentialConnect)
		require.Empty(t, f.store.State.Starts)
	}
}

func TestConnectPageCallbackWithoutReturn(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, link())

	for range 2 {
		inertiaGet(b, fromVendor(t, b, vendorCallback)).AssertOK().
			AssertInertia("connections/done").
			AssertProp("message", "Done. You can close this tab.")
	}
	require.Len(t, f.store.State.Completes, 1)
}

func TestConnectPageCallbackFromOtherSession(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	other := f.signedInAs(t, didA)

	requireError(other, vendorCallback, http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.store.State.Completes)

	f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
}

func TestConnectPageCallbackVendorDenied(t *testing.T) {
	for vendorError, code := range map[string]returnCode{
		"access_denied": returnDenied,
		"server_error":  returnFailed,
	} {
		t.Run(vendorError, func(t *testing.T) {
			f := newPageFixture(t)
			b := f.signedInAs(t, didA)
			f.startRedirect(t, b, f.slackReturning())

			res := b.step(
				fromVendor(t, b, credentialCallbackPath+"?state=s1&error="+vendorError))

			f.requireSentBack(t, res, errorCode(code))
			require.Empty(t, f.store.State.Completes)
		})
	}
}

func TestConnectPageCallbackFails(t *testing.T) {
	for _, cause := range []error{
		credentials.ErrDenied, credentials.ErrFlowCaller,
		errors.New("exchange of code abc failed"),
	} {
		f := newPageFixture(t)
		f.store.State.CompleteErr = cause
		b := f.signedInAs(t, didA)
		f.startRedirect(t, b, f.slackReturning())
		logs := telemetry_testutil.CaptureLogs(t)

		f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), errorCode(returnFailed))
		require.NotContains(t, logs.String(), "code abc")
	}
}

func TestConnectPageCallbackAfterFlowExpired(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	require.NoError(t, f.s.flows.Delete(t.Context(), credentialStateKey("s1")))

	requireError(b, vendorCallback, http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.store.State.Completes)
}

// failedSubmit fails a submit of page's form, leaving its flash for the next
// page b loads, which it returns.
func (f *pageFixture) failedSubmit(t *testing.T, b *testBrowser, page string) string {
	t.Helper()
	f.store.State.FormErrs = append(f.store.State.FormErrs, credentials.ErrNameTaken)
	return requireRedirect(t, b.inertiaPostJSON(page, keyForm())).RequestURI()
}

func TestConnectPageFormErrorKeepsTypedName(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)

	back := f.failedSubmit(t, b, formLink())

	b.visit(back).AssertProp("name", "work")
	b.visit(back).AssertProp("name", string(openaiID))
}

func TestConnectPageFlashBelongsToItsLink(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA, didB)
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

			shown.AssertOK().AssertInertia("connections/connect")
			require.NotContains(t, shown.Body, "already exists")
			require.NotContains(t, shown.Body, `"work"`)
		})
	}
}
