package connections

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
	telemetry_testutil "github.com/habitat-network/habitat/internal/telemetry/testutil"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

const (
	testIssuer = "https://pear.test"
	otherDID   = syntax.DID("did:plc:other")
	// returnPath is a page that shows how connecting went.
	returnPath  = "/ui/test/page?for=1"
	connectPath = "/ui/test/connect"
	signInPath  = "/ui/test/sign-in"
	callbackURL = "/oauth/credential-callback?state=s1&code=abc"
)

// connectFixture serves a Service's routes and a page that uses Connect to one
// browser. testMember is signed in to it and manages testGroup's credentials.
type connectFixture struct {
	service *Service
	// target is what the page connects for.
	target Target
	roles  *fakeRoles
	store  *testutil.ConnectState
	logins *login_testutil.PassthroughProvider
	client *webtest.Client
}

func newConnectFixture(t *testing.T, kind credentials.ConnectKind) *connectFixture {
	t.Helper()
	f := &connectFixture{
		target: Target{Org: testGroup, Member: testMember, Return: returnPath},
		roles:  &fakeRoles{manages: []string{"openai.com"}},
		store:  &testutil.ConnectState{StartURL: "https://idp.example/auth?client_id=x&state=s1"},
		logins: login_testutil.NewPassthroughProvider(t),
	}
	people, err := signin.New(
		&login.Router{Pds: f.logins}, pdsoauth.NewDummyDirectory("https://pds.example"), nil,
		func(context.Context, syntax.DID) (bool, error) { return false, nil },
		keyval_testutil.New(t), noop.Meter{}, time.Now,
	)
	require.NoError(t, err)
	f.service = New(testutil.Store{
		Options: map[credentials.ProviderID]credentials.ConnectOption{"openai.com": {Kind: kind}},
		State:   f.store,
	}, nil, f.roles, nil, people, keyval_testutil.New(t), testIssuer)
	handler := webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
		f.service.Routes(rt)
		people.Routes(rt)
		rt.Get(signInPath, func(r *web.Request) *web.Response {
			_, res, err := people.Start(r, syntax.DID(r.URL.Query().Get("did")), "/")
			if err != nil {
				return web.Abortf(http.StatusInternalServerError, "start sign-in: %w", err)
			}
			return res
		})
		rt.Post(connectPath, func(r *web.Request) *web.Response {
			form, err := r.Bind[testForm]()
			if err != nil {
				return web.Fail(err)
			}
			return f.service.Connect(r, f.target, form.Provider, form.Values)
		})
		rt.Get("/ui/test/page", func(r *web.Request) *web.Response {
			failure, failed := TakeFailure(r)
			return inertia.Render("page", inertia.Props{"failed": failed, "failure": failure})
		})
	})
	f.client = webtest.New(t, handler).WithHeader("X-Inertia", "true").WithoutRedirects()
	f.signIn(t, testMember)
	return f
}

// testForm is the page's form.
type testForm struct {
	Provider string            `json:"provider"`
	Values   map[string]string `json:"values"`
}

// signIn signs did in to the browser, beside whoever already is.
func (f *connectFixture) signIn(t *testing.T, did syntax.DID) {
	t.Helper()
	f.logins.LoginID = did.String()
	started := f.get(signInPath + "?did=" + did.String())
	provider, err := url.Parse(started.Header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	requireSentTo(t, f.get(signin.CallbackPath+"?"+provider.RawQuery), "/")
}

func (f *connectFixture) signOut(t *testing.T, did syntax.DID) {
	t.Helper()
	requireSentTo(t, f.client.PostJSON(testIssuer+signin.SignOutPath, map[string]any{
		"return": "/", "did": did.String(),
	}), "/")
}

// connect posts the page's form for provider.
func (f *connectFixture) connect(provider string, values map[string]string) *webtest.Response {
	return f.client.PostJSON(testIssuer+connectPath, map[string]any{
		"provider": provider, "values": values,
	})
}

func (f *connectFixture) get(path string) *webtest.Response {
	return f.client.Get(testIssuer + path)
}

// start sends the member to openai.com to connect it.
func (f *connectFixture) start() {
	f.connect("openai.com", nil).AssertStatus(http.StatusConflict)
}

// requireFailure requires the page to show want, and returns the page.
func (f *connectFixture) requireFailure(t *testing.T, want Failure) *webtest.Response {
	t.Helper()
	page := f.get(returnPath).AssertOK()
	require.True(t, page.Prop[bool]("failed"))
	require.Equal(t, want, page.Prop[Failure]("failure"))
	return page
}

func requireSentTo(t *testing.T, res *webtest.Response, path string) {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, res.Status, res.Body)
	require.Equal(t, path, res.Header.Get("Location"))
}

func TestConnectByForm(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectForm)

	res := f.connect("openai.com", map[string]string{"apiKey": "sk-secret"})

	requireSentTo(t, res, returnPath)
	require.Equal(t, []credentials.ConnectInput{{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testMember,
	}}, f.store.Forms)
	require.Equal(t, []map[string]string{{"apiKey": "sk-secret"}}, f.store.FormValues)
	require.False(t, f.get(returnPath).Prop[bool]("failed"))
}

func TestConnectRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*connectFixture)
		want   int
	}{
		"a member who doesn't manage the provider": {
			func(f *connectFixture) { f.roles.manages = nil }, http.StatusForbidden,
		},
		"someone else": {
			func(f *connectFixture) { f.target.Member = otherDID }, http.StatusForbidden,
		},
		"no store": {
			func(f *connectFixture) { f.service.store = nil }, http.StatusForbidden,
		},
		"the role check fails": {
			func(f *connectFixture) { f.roles.err = errors.New("db unreachable") },
			http.StatusInternalServerError,
		},
	} {
		for _, kind := range []credentials.ConnectKind{
			credentials.ConnectForm, credentials.ConnectRedirect,
		} {
			t.Run(name+" by "+string(kind), func(t *testing.T) {
				f := newConnectFixture(t, kind)
				tc.change(f)

				res := f.connect("openai.com", map[string]string{"apiKey": "sk-secret"})

				res.AssertStatus(tc.want)
				require.NotContains(t, res.Body, "db unreachable")
				require.NotContains(t, res.Body, "sk-secret")
				require.Empty(t, f.store.Forms)
				require.Empty(t, f.store.Starts)
			})
		}
	}
}

// The provider's words about the form are for the member, but what they typed
// is a secret, and a provider may repeat it.
func TestConnectFormErrorHidesValues(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectForm)
	f.store.FormErrs = []error{errors.New("credentials: submit form: sk-secret is not a valid key")}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	res := f.connect("openai.com", map[string]string{"apiKey": "sk-secret"})

	requireSentTo(t, res, returnPath)
	page := f.requireFailure(t, Failure{
		Provider: "openai.com", Message: "… is not a valid key",
	})
	require.Contains(t, logs.String(), "is not a valid key", "the failure is logged")
	for _, seen := range []string{res.Body, page.Body, logs.String()} {
		require.NotContains(t, seen, "sk-secret")
	}
}

func TestConnectByRedirect(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)

	res := f.connect("openai.com", nil)

	require.Equal(t, http.StatusConflict, res.Status, res.Body)
	require.Equal(t, f.store.StartURL, res.Header.Get("X-Inertia-Location"))
	require.Equal(t, []credentials.ConnectInput{{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testMember,
	}}, f.store.Starts)
	require.Equal(t, []string{testIssuer + "/oauth/credential-callback"}, f.store.Redirects)

	requireSentTo(t, f.get(callbackURL), returnPath)
	require.Len(t, f.store.Completes, 1)
	require.Equal(t, testMember, f.store.Completes[0].Caller)
	require.Equal(t, "s1", f.store.Completes[0].State)
	require.Equal(t, "abc", f.store.Completes[0].Query.Get("code"))
	require.False(t, f.get(returnPath).Prop[bool]("failed"))

	// A reload makes no second connection.
	requireSentTo(t, f.get(callbackURL), returnPath)
	require.Len(t, f.store.Completes, 1)
}

func TestCallbackProviderError(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)
	f.store.CompleteErr = errors.New("access denied")
	f.start()

	requireSentTo(t, f.get(callbackURL), returnPath)

	f.requireFailure(t, Failure{Provider: "openai.com", Message: msgCredentialConnect})
}

func TestCallbackInAnotherBrowser(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)
	f.start()

	f.client.NewBrowser().Get(testIssuer + callbackURL).AssertBadRequest()
	require.Empty(t, f.store.Completes)

	// The browser that started it can still finish.
	requireSentTo(t, f.get(callbackURL), returnPath)
	require.Len(t, f.store.Completes, 1)
}

func TestCallbackRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*testing.T, *connectFixture)
		want   int
	}{
		"the member signed out": {
			func(t *testing.T, f *connectFixture) {
				// Someone else stays signed in, so the browser's session does too.
				f.signIn(t, otherDID)
				f.signOut(t, testMember)
			},
			http.StatusForbidden,
		},
		// This ends the session, so the browser is no longer the one that
		// started it.
		"everyone signed out": {
			func(t *testing.T, f *connectFixture) { f.signOut(t, testMember) },
			http.StatusBadRequest,
		},
		"the member no longer manages the provider": {
			func(_ *testing.T, f *connectFixture) { f.roles.manages = nil },
			http.StatusForbidden,
		},
		"the role check fails": {
			func(_ *testing.T, f *connectFixture) { f.roles.err = errors.New("db unreachable") },
			http.StatusInternalServerError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t, credentials.ConnectRedirect)
			f.start()
			tc.change(t, f)

			res := f.get(callbackURL)

			res.AssertStatus(tc.want)
			require.NotContains(t, res.Body, "db unreachable")
			require.Empty(t, f.store.Completes)
		})
	}
}

// The connection is the one that was started, though the page may since be gone
// or be about something else.
func TestCallbackCompletesWhatWasStarted(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)
	f.target.Return = "/ui/test/gone"
	f.start()
	f.signIn(t, otherDID)
	f.target = Target{Org: "did:plc:other-group", Member: otherDID, Return: returnPath}

	requireSentTo(t, f.get(callbackURL), "/ui/test/gone")

	require.Len(t, f.store.Completes, 1)
	require.Equal(t, testMember, f.store.Completes[0].Caller)
	require.Len(t, f.store.Added, 1)
	require.Equal(t, testGroup, f.store.Added[0].Org)
}

func TestConnectReturnsOnlyToPear(t *testing.T) {
	const elsewhere = "https://evil.example/ui"

	t.Run("by form", func(t *testing.T) {
		f := newConnectFixture(t, credentials.ConnectForm)
		f.target.Return = elsewhere
		requireSentTo(t, f.connect("openai.com", nil), "/")
	})

	t.Run("by redirect", func(t *testing.T) {
		f := newConnectFixture(t, credentials.ConnectRedirect)
		f.target.Return = elsewhere
		f.start()
		// The second is a reload.
		for range 2 {
			requireSentTo(t, f.get(callbackURL), "/")
		}
	})
}

// A provider's error may quote the callback, whose code is a secret.
func TestCallbackDoesNotLogTheCode(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)
	f.store.CompleteErr = errors.New("exchange of code c0de-secret failed")
	f.start()
	logs := telemetry_testutil.CaptureLogs(t)

	f.get("/oauth/credential-callback?state=s1&code=c0de-secret")

	require.Len(t, f.store.Completes, 1)
	require.Contains(t, logs.String(), "exchange of code")
	require.NotContains(t, logs.String(), "c0de-secret")
}

// A connection started before a deploy that added the owner may finish after
// it. Those were all the org's.
func TestCallbackOfARecordWithoutOwner(t *testing.T) {
	for name, tc := range map[string]struct {
		manages   []string
		want      int
		connected int
	}{
		"a manager":     {[]string{"openai.com"}, http.StatusSeeOther, 1},
		"not a manager": {nil, http.StatusForbidden, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t, credentials.ConnectRedirect)
			f.start()
			var rec struct {
				Browser string         `json:"b"`
				Value   map[string]any `json:"v"`
			}
			flows := f.service.flows
			require.NoError(t, flows.Get(t.Context(), credentialStateKey("s1"), &rec))
			require.Contains(t, rec.Value, "w")
			delete(rec.Value, "w")
			require.NoError(t, flows.Put(t.Context(), credentialStateKey("s1"), rec, flowTTL))
			f.roles.manages = tc.manages

			f.get(callbackURL).AssertStatus(tc.want)
			require.Len(t, f.store.Added, tc.connected)
		})
	}
}
