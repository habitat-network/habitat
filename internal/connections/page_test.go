package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
	"go.opentelemetry.io/otel/metric/noop"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

const (
	didA    = syntax.DID("did:plc:alice")
	didB    = syntax.DID("did:plc:bob")
	didC    = syntax.DID("did:plc:carol")
	handleA = syntax.Handle("alice.example.com")
	handleB = syntax.Handle("bob.example.com")

	slackID  = credentials.ProviderID("slack.com")
	openaiID = credentials.ProviderID("openai.com")

	// testApp is an app testGroup uses, and appReturn its redirect URI.
	testApp   = "https://app.example/client-metadata.json"
	appReturn = "https://app.example/oauth-callback"

	// signInAsPath starts signing in the person its did names.
	signInAsPath = "/ui/test/sign-in-as"
	probePath    = "/ui/test/probe"
)

// pageRoles is testGroup with the members given, each holding manage or not.
// Any other org is one pear has never heard of.
type pageRoles struct {
	members map[syntax.DID]bool
	// apps are the client IDs testGroup has app-access records for.
	apps      []string
	appsErr   error
	aboutErr  error
	manageErr error
	// unmanaged are providers nobody may manage.
	unmanaged map[string]bool
}

func (g pageRoles) IsMember(_ context.Context, org, actor syntax.DID) (bool, error) {
	if org != testGroup {
		return false, errors.New("unknown org")
	}
	_, ok := g.members[actor]
	return ok, nil
}

func (g pageRoles) AllowsCredential(
	_ context.Context, org, actor syntax.DID, provider, _ string, action scope.CredentialAction,
) (bool, error) {
	manage, ok := g.members[actor]
	manage = manage && !g.unmanaged[provider]
	return org == testGroup && ok && (manage || action != scope.CredentialManage), g.manageErr
}

func (g pageRoles) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}, g.aboutErr
}

func (g pageRoles) HasAppAccess(
	_ context.Context, org syntax.DID, clientID string,
) (bool, error) {
	return org == testGroup && slices.Contains(g.apps, clientID), g.appsErr
}

// fakeClients are the redirect URIs of clients, counting how often each is
// looked up.
type fakeClients struct {
	uris    map[string][]string
	lookups map[string]int
}

func (f *fakeClients) redirectURIs(_ context.Context, clientID string) ([]string, error) {
	if f.lookups == nil {
		f.lookups = map[string]int{}
	}
	f.lookups[clientID]++
	uris, ok := f.uris[clientID]
	if !ok {
		return nil, errors.New("client is gone")
	}
	return uris, nil
}

// pageFixture serves the connection and client pages, and the sign-in pages,
// on a clock the test moves. Its testGroup has alice, who manages, and bob, who
// doesn't, with a redirect provider, a form provider and a private one.
type pageFixture struct {
	s       *Service
	handler http.Handler
	store   testutil.Store
	roles   pageRoles
	clients *fakeClients
	logins  *login_testutil.PassthroughProvider
	now     time.Time

	// What the probe route last saw.
	browser  signin.BrowserID
	signedIn []syntax.DID
}

func newPageFixture(t *testing.T) *pageFixture {
	t.Helper()
	f := &pageFixture{
		now: time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC),
		store: testutil.Store{
			ProviderInfo: map[credentials.ProviderID]credentials.Provider{
				slackID:  {ID: slackID, Name: "Slack", App: "slack"},
				openaiID: {ID: openaiID},
				"mcp":    {ID: "mcp", Private: true},
			},
			Options: map[credentials.ProviderID]credentials.ConnectOption{
				slackID: {Kind: credentials.ConnectRedirect},
				openaiID: {Kind: credentials.ConnectForm, Fields: []credentials.Field{
					{Name: "apiKey", Label: "API key", Secret: true},
				}},
			},
			State: &testutil.ConnectState{},
		},
		roles: pageRoles{
			members: map[syntax.DID]bool{didA: true, didB: false}, apps: []string{testApp},
		},
		clients: &fakeClients{uris: map[string][]string{testApp: {appReturn}}},
		logins:  login_testutil.NewPassthroughProvider(t),
	}
	directory := identity.NewMockDirectory()
	directory.Insert(identity.Identity{DID: didA, Handle: handleA})
	directory.Insert(identity.Identity{DID: didB, Handle: handleB})
	people, err := signin.New(
		&login.Router{Pds: f.logins}, directory, nil,
		func(context.Context, syntax.DID) (bool, error) { return false, nil },
		keyval_testutil.New(t), noop.Meter{}, func() time.Time { return f.now },
	)
	require.NoError(t, err)
	f.s = New(f.store, nil, f.roles, f.clients.redirectURIs,
		people, keyval_testutil.New(t), testIssuer)
	f.handler = webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
		f.s.Routes(rt)
		people.Routes(rt)
		rt.Get(signInAsPath, func(r *web.Request) *web.Response {
			_, res, err := people.Start(r, syntax.DID(r.URL.Query().Get("did")), "/")
			if err != nil {
				return web.Abortf(http.StatusInternalServerError, "start sign-in: %w", err)
			}
			return res
		})
		rt.Get(probePath, func(r *web.Request) *web.Response {
			f.browser, f.signedIn = signin.Browser(r), []syntax.DID{}
			for _, a := range people.Accounts(r) {
				f.signedIn = append(f.signedIn, a.DID)
			}
			return web.Text("ok")
		})
	})
	return f
}

// use makes the service see the fixture's store and roles as they are now.
func (f *pageFixture) use() {
	f.s.store = f.store
	f.s.roles = f.roles
}

// testBrowser is one browser, with its own cookies. It doesn't follow
// redirects.
type testBrowser struct {
	t      *testing.T
	client *webtest.Client
}

func (f *pageFixture) newBrowser(t *testing.T) *testBrowser {
	t.Helper()
	return &testBrowser{t: t, client: webtest.New(t, f.handler).WithoutRedirects()}
}

// signInAs signs did in to b.
func (f *pageFixture) signInAs(t *testing.T, b *testBrowser, did syntax.DID) {
	t.Helper()
	f.logins.LoginID = did.String()
	started := b.step(signInAsPath + "?" + url.Values{"did": {did.String()}}.Encode())
	provider, err := url.Parse(started.Header.Get("Location"))
	require.NoError(t, err)
	callback := requireRedirect(t, b.step(signin.CallbackPath+"?"+provider.RawQuery))
	require.Equal(t, "/", callback.Path)
}

// signedInAs is a new browser with dids signed in, in that order.
func (f *pageFixture) signedInAs(t *testing.T, dids ...syntax.DID) *testBrowser {
	t.Helper()
	b := f.newBrowser(t)
	for _, did := range dids {
		f.signInAs(t, b, did)
		f.now = f.now.Add(time.Minute)
	}
	return b
}

// probe returns who is signed in to b, newest first.
func (f *pageFixture) probe(t *testing.T, b *testBrowser) []syntax.DID {
	t.Helper()
	b.step(probePath).AssertOK()
	return f.signedIn
}

func (b *testBrowser) newRequest(method, path string, form url.Values) *http.Request {
	var body io.Reader = http.NoBody
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, testIssuer+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return req
}

// step requests path.
func (b *testBrowser) step(path string) *webtest.Response {
	b.t.Helper()
	return b.client.Do(b.newRequest(http.MethodGet, path, nil))
}

// post submits a native form.
func (b *testBrowser) post(path string, form url.Values) *webtest.Response {
	b.t.Helper()
	return b.client.Do(b.newRequest(http.MethodPost, path, form))
}

// inertiaPostJSON submits fields as Inertia's useForm().post does.
func (b *testBrowser) inertiaPostJSON(path string, fields any) *webtest.Response {
	b.t.Helper()
	body, err := json.Marshal(fields)
	require.NoError(b.t, err)
	req := httptest.NewRequest(http.MethodPost, testIssuer+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Inertia", "true")
	return b.client.Do(req)
}

// inertiaGet is an Inertia visit to path.
func inertiaGet(b *testBrowser, path string) *webtest.Response {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Inertia", "true")
	return b.client.Do(req)
}

// visit is an Inertia visit to a page that opens.
func (b *testBrowser) visit(path string) *webtest.Response {
	b.t.Helper()
	return inertiaGet(b, path).AssertOK()
}

// requireError requires path to show the error page with status and message.
func requireError(b *testBrowser, path string, status int, message string) {
	b.t.Helper()
	inertiaGet(b, path).AssertStatus(status).
		AssertInertia("Error").
		AssertProp("error.message", message)
}

// requireRedirect requires res to be pear's 303 to a path, and returns it.
func requireRedirect(t *testing.T, res *webtest.Response) *url.URL {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, res.Status, res.Body)
	loc, err := url.Parse(res.Header.Get("Location"))
	require.NoError(t, err)
	return loc
}
