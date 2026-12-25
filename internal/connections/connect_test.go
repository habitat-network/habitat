package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

const (
	testIssuer = "https://pear.test"
	// testRequest is the one consent request fakeConsents knows.
	testRequest = "req-1"
	// returnPath is testRequest's consent page. It isn't pear's own, which is
	// where a record without a return path leads.
	returnPath  = "/ui/test/consent?request=req-1"
	connectPath = "/oauth/consent/credential"
	callbackURL = "/oauth/credential-callback?state=s1&code=abc"
)

// fakeConsents holds one consent request, testRequest. Once stopped, it answers
// with that beside a stop, as Consents says of an expired request.
type fakeConsents struct {
	consent Consent
	stopped bool
}

func (f *fakeConsents) Consent(_ *web.Request, key string) (Consent, *web.Response) {
	if key != testRequest {
		return Consent{}, web.Abortf(http.StatusNotFound, "no such request")
	}
	if f.stopped {
		return f.consent, web.Abortf(http.StatusGone, "the request is over")
	}
	return f.consent, nil
}

func (f *fakeConsents) Grantable(_ context.Context, c Consent) (Grantable, *web.Response) {
	return Grantable{Granted: c.Requested}, nil
}

// connectFixture serves a Service's routes to one browser, whose person may
// connect openai.com for testGroup.
type connectFixture struct {
	consents *fakeConsents
	roles    *fakeRoles
	store    *testutil.ConnectState
	kv       keyval.Store
	client   *webtest.Client
	// browser is the ID of whichever browser last loaded the consent page.
	browser signin.BrowserID
}

func newConnectFixture(t *testing.T, kind credentials.ConnectKind) *connectFixture {
	t.Helper()
	f := &connectFixture{
		consents: &fakeConsents{consent: Consent{
			Return: returnPath, Org: testGroup, Member: testMember,
			Requested: []string{"credential:openai.com?action=proxy"},
		}},
		roles: &fakeRoles{manage: true},
		store: &testutil.ConnectState{StartURL: "https://idp.example/auth?client_id=x&state=s1"},
		kv:    keyval_testutil.New(t),
	}
	s := New(testutil.Store{
		Options: map[credentials.ProviderID]credentials.ConnectOption{"openai.com": {Kind: kind}},
		State:   f.store,
	}, nil, f.roles, nil, f.consents, nil, f.kv, testIssuer)
	handler := webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
		s.Routes(rt)
		rt.Get("/ui/test/consent", func(r *web.Request) *web.Response {
			f.browser = signin.Browser(r)
			failure, failed := TakeFailure(r)
			return inertia.Render("consent", inertia.Props{"failed": failed, "failure": failure})
		})
	})
	f.client = webtest.New(t, handler).WithHeader("X-Inertia", "true").WithoutRedirects()
	return f
}

// connect posts the connect form for provider.
func (f *connectFixture) connect(provider string, values map[string]string) *webtest.Response {
	return f.client.PostJSON(testIssuer+connectPath, map[string]any{
		"request": testRequest, "provider": provider, "values": values,
	})
}

func (f *connectFixture) get(path string) *webtest.Response {
	return f.client.Get(testIssuer + path)
}

// start sends the member to openai.com to connect it.
func (f *connectFixture) start() {
	f.connect("openai.com", nil).AssertStatus(http.StatusConflict)
}

// requireFailure requires the consent page to show want, and returns the page.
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

func TestConnectNotOffered(t *testing.T) {
	for name, tc := range map[string]struct {
		provider string
		change   func(*connectFixture)
		want     int
	}{
		"a member who doesn't manage it": {
			"openai.com", func(f *connectFixture) { f.roles.manage = false }, http.StatusForbidden,
		},
		"a provider the app didn't ask for": {
			"other.com", func(*connectFixture) {}, http.StatusForbidden,
		},
		"a request that is over": {
			"openai.com", func(f *connectFixture) { f.consents.stopped = true }, http.StatusGone,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t, credentials.ConnectForm)
			tc.change(f)

			f.connect(tc.provider, nil).AssertStatus(tc.want)

			require.Empty(t, f.store.Forms)
		})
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

// A stop keeps the connection only if Consents still vouches for the member.
func TestCallbackStopped(t *testing.T) {
	t.Run("with the member", func(t *testing.T) {
		f := newConnectFixture(t, credentials.ConnectRedirect)
		f.start()
		f.consents.stopped = true
		f.consents.consent = Consent{Org: testGroup, Member: testMember}

		f.get(callbackURL).AssertStatus(http.StatusGone)

		require.Len(t, f.store.Completes, 1)
		require.Equal(t, testMember, f.store.Completes[0].Caller)
	})

	t.Run("without the member", func(t *testing.T) {
		f := newConnectFixture(t, credentials.ConnectRedirect)
		f.start()
		f.consents.stopped = true
		f.consents.consent = Consent{}

		f.get(callbackURL).AssertStatus(http.StatusGone)

		require.Empty(t, f.store.Completes)
	})
}

// A connection started before records had a return path may finish after.
func TestCallbackRecordWithoutReturnPath(t *testing.T) {
	f := newConnectFixture(t, credentials.ConnectRedirect)
	f.start()
	f.get(returnPath).AssertOK()
	record, err := json.Marshal(map[string]any{
		"b": f.browser, "v": map[string]string{"r": testRequest, "p": "openai.com"},
	})
	require.NoError(t, err)
	require.NoError(t, f.kv.Namespace("oauth_flows").Put(
		t.Context(), "cred:s1", json.RawMessage(record), flowTTL,
	))

	requireSentTo(t, f.get(callbackURL), returnPath)
	require.Len(t, f.store.Completes, 1)

	// Only a reload needs the path from the record.
	requireSentTo(t, f.get(callbackURL), "/ui/login/consent?request=req-1")
	require.Len(t, f.store.Completes, 1)
}

// An admin can lose manage between leaving for the provider and returning.
func TestCallbackRechecksManage(t *testing.T) {
	for name, tc := range map[string]struct {
		stopped bool
		want    int
	}{
		"at consent":                {false, http.StatusForbidden},
		"after the request expired": {true, http.StatusGone},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t, credentials.ConnectRedirect)
			f.start()
			f.roles.manage = false
			f.consents.stopped = tc.stopped

			f.get(callbackURL).AssertStatus(tc.want)

			require.Empty(t, f.store.Completes)
		})
	}
}

// A provider's error may quote the callback, whose code is a secret.
func TestCallbackDoesNotLogTheCode(t *testing.T) {
	for name, stopped := range map[string]bool{"at consent": false, "request expired": true} {
		t.Run(name, func(t *testing.T) {
			f := newConnectFixture(t, credentials.ConnectRedirect)
			f.store.CompleteErr = errors.New("exchange of code c0de-secret failed")
			f.start()
			f.consents.stopped = stopped
			logs := captureLogs(t)

			f.get("/oauth/credential-callback?state=s1&code=c0de-secret")

			require.Len(t, f.store.Completes, 1)
			require.Contains(t, logs.String(), "exchange of code")
			require.NotContains(t, logs.String(), "c0de-secret")
		})
	}
}
