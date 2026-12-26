package authorize

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
)

const connectScope = "credential:openai.com?action=proxy"

// The connections package's own values, which these tests see from outside.
const (
	connectionNameTries   = 9
	credentialScopePrefix = "credential:"
	msgCredentialConnect  = "We couldn't connect this account. Try again."
)

var apiKeyOption = credentials.ConnectOption{
	Kind:   credentials.ConnectForm,
	Fields: []credentials.Field{{Name: "apiKey", Label: "API key", Secret: true}},
}

// newConnectConsent is a consent for an app asking for connectScope, from a
// member who holds it and may manage credentials as manage says, of an org
// that has not connected openai.com.
func newConnectConsent(
	t *testing.T, manage bool, st *testutil.ConnectState, option credentials.ConnectOption,
) credentialConsent {
	t.Helper()
	creds := testutil.Store{
		Options: map[credentials.ProviderID]credentials.ConnectOption{"openai.com": option},
		State:   st,
	}
	return newCredentialConsent(
		t, fakeGroups{held: []string{"atproto", connectScope}, manage: manage}, creds, connectScope,
	)
}

// connect posts the connect form as pear-pages does, for the group and member
// the consent page is shown for unless fields names others.
func (c credentialConsent) connect(
	t *testing.T, b *testBrowser, fields map[string]any,
) landing {
	t.Helper()
	fields = maps.Clone(fields)
	for field, did := range map[string]syntax.DID{"account": testGroup, "member": testCreator} {
		if _, ok := fields[field]; !ok {
			fields[field] = did
		}
	}
	return b.inertiaPostJSON(connectPath, fields)
}

func (c credentialConsent) entries(t *testing.T) []connections.Entry {
	t.Helper()
	return c.b.visit(pagePath(consentPath, c.request)).Prop[[]connections.Entry]("credentials")
}

// A credential typed into a page shown for one group or member isn't kept for
// another.
func TestOldConsentPageConnectsNothing(t *testing.T) {
	st := &testutil.ConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	for _, field := range []string{"account", "member"} {
		res := c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "sk-secret"}, field: "did:plc:someone-else",
		})
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))
		require.Empty(t, st.Forms, field)
	}
}

func TestCredentialConnectForm(t *testing.T) {
	st := &testutil.ConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	require.Equal(t, connections.EntryNeedsSetup, c.entries(t)[0].State)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))

	require.Len(t, st.Forms, 1)
	require.Equal(t, credentials.ConnectInput{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testCreator,
	}, st.Forms[0])
	require.Equal(t, map[string]string{"apiKey": "sk-secret"}, st.FormValues[0])

	entries := c.entries(t)
	require.Equal(t, connections.EntryReady, entries[0].State)
	require.Equal(t, []string{"newopenai.com"}, ids(entries[0].Connections))
	require.NotNil(t, entries[0].Connect, "a manager may connect another")
}

func TestCredentialConnectAnotherWhenReady(t *testing.T) {
	ready := func(manage bool) (credentialConsent, *testutil.ConnectState) {
		st := &testutil.ConnectState{
			Added: []credentials.Connection{testutil.Conn(testGroup, "c1", "openai.com")},
		}
		return newConnectConsent(t, manage, st, apiKeyOption), st
	}
	add := func(c credentialConsent) landing {
		return c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "sk-other"},
		})
	}

	c, st := ready(true)
	entry := c.entries(t)[0]
	require.Equal(t, connections.EntryReady, entry.State)
	require.NotNil(t, entry.Connect)
	res := add(c)
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Len(t, st.Forms, 1)
	require.Len(t, c.entries(t)[0].Connections, 2)

	t.Run("not without manage", func(t *testing.T) {
		c, st := ready(false)
		entry := c.entries(t)[0]
		require.Equal(t, connections.EntryReady, entry.State)
		require.Nil(t, entry.Connect)
		res := add(c)
		require.Equal(t, http.StatusForbidden, res.status, res.body)
		require.Empty(t, st.Forms)
	})
}

func TestCredentialConnectFormError(t *testing.T) {
	st := &testutil.ConnectState{
		FormErrs: []error{errors.New("credentials: submit form: api key is required sk-secret")},
	}
	c := newConnectConsent(t, true, st, apiKeyOption)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.NotContains(t, res.body, "sk-secret")
	require.Contains(t, logs.String(), "api key is required", "the failure is logged")
	require.NotContains(t, logs.String(), "sk-secret")

	page := c.b.visit(res.header.Get("Location")).AssertDontSee("sk-secret")
	got := page.Prop[connections.Failure]("credentialError")
	require.Equal(t, "openai.com", got.Provider)
	require.NotEmpty(t, got.Message)
	require.Equal(t, connections.EntryNeedsSetup, c.entries(t)[0].State)
}

func TestCredentialConnectRequiresManage(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, false, st, apiKeyOption)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusForbidden, res.status, res.body)
	require.Empty(t, st.Forms)
	require.Empty(t, st.Starts)

	t.Run("a provider the app did not request", func(t *testing.T) {
		m := newConnectConsent(t, true, &testutil.ConnectState{}, apiKeyOption)
		res := m.connect(t, m.b, map[string]any{"request": m.request, "provider": "other.com"})
		require.Equal(t, http.StatusForbidden, res.status, res.body)
	})
}

func TestCredentialConnectRequiresConsentInProgress(t *testing.T) {
	st := &testutil.ConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	other := newTestBrowser(t, c.f.srv)

	res := c.connect(t, other, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, st.Forms)
}

func TestCredentialConnectNameCollision(t *testing.T) {
	st := &testutil.ConnectState{FormErrs: []error{credentials.ErrNameTaken}}
	c := newConnectConsent(t, true, st, apiKeyOption)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "k"},
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Len(t, st.Forms, 2)
	require.Equal(t, "openai.com", st.Forms[0].Name)
	require.Equal(t, "openai.com-2", st.Forms[1].Name)

	t.Run("gives up after -9", func(t *testing.T) {
		taken := make([]error, 20)
		for i := range taken {
			taken[i] = credentials.ErrNameTaken
		}
		st := &testutil.ConnectState{FormErrs: taken}
		c := newConnectConsent(t, true, st, apiKeyOption)
		res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Len(t, st.Forms, 9)
		require.Equal(t, "openai.com-9", st.Forms[8].Name)
		got := c.b.visit(res.header.Get("Location")).
			Prop[connections.Failure]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

var redirectOption = credentials.ConnectOption{Kind: credentials.ConnectRedirect}

func TestCredentialConnectRedirectRoundTrip(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?client_id=x&state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, st.StartURL, res.header.Get("X-Inertia-Location"))
	require.Len(t, st.Starts, 1)
	require.Equal(t, credentials.ConnectInput{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testCreator,
	}, st.Starts[0])
	require.Equal(t, "https://habitat.example/oauth/credential-callback", st.Redirects[0])

	back := c.b.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusSeeOther, back.status, back.body)
	require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	require.Len(t, st.Completes, 1)
	require.Equal(t, testCreator, st.Completes[0].Caller)
	require.Equal(t, "s1", st.Completes[0].State)
	require.Equal(t, "abc", st.Completes[0].Query.Get("code"))
	require.Equal(t, connections.EntryReady, c.entries(t)[0].State)

	t.Run("the provider failing sends the member back with the error", func(t *testing.T) {
		st := &testutil.ConnectState{
			StartURL: "https://idp.example/auth?state=s3", CompleteErr: errors.New("access denied"),
		}
		c := newConnectConsent(t, true, st, redirectOption)
		c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		back := c.b.step("/oauth/credential-callback?state=s3&error=access_denied")
		require.Equal(t, http.StatusSeeOther, back.status, back.body)
		got := c.b.visit(back.header.Get("Location")).
			Prop[connections.Failure]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

func TestCredentialCallbackFromOtherSession(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})

	other := newTestBrowser(t, c.f.srv)
	res := other.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, st.Completes)

	unknown := c.b.step("/oauth/credential-callback?state=nope&code=abc")
	require.Equal(t, http.StatusBadRequest, unknown.status, unknown.body)
	require.Empty(t, st.Completes)
}

func TestCredentialConnectCSRF(t *testing.T) {
	st := &testutil.ConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	req := c.b.newRequest(http.MethodPost, connectPath, url.Values{
		"request": {c.request}, "provider": {"openai.com"},
	})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	require.Equal(t, http.StatusForbidden, c.b.do(req, false).status)
	require.Empty(t, st.Forms)
}

func TestCredentialCallbackAfterRequestExpired(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	c.dropRequest(t)

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))
	require.Len(t, st.Completes, 1, "the connection is kept")
	c.requireRequestExpired(t)

	t.Run("not for a member who has since left the org", func(t *testing.T) {
		st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
		c := newConnectConsent(t, true, st, redirectOption)
		c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		c.dropRequest(t)
		*c.groups = fakeGroups{member: "did:plc:someone-else", manage: true}

		res := c.b.step("/oauth/credential-callback?state=s1&code=abc")
		require.Equal(t, http.StatusForbidden, res.status, res.body)
		require.Empty(t, st.Completes)
	})
}

// dropRequest makes c's request expire.
func (c credentialConsent) dropRequest(t *testing.T) {
	t.Helper()
	require.NoError(t, c.f.o.authorize.interactions.kv.Delete(t.Context(), c.request))
}

// requireRequestExpired requires the consent page to say its request expired.
func (c credentialConsent) requireRequestExpired(t *testing.T) {
	t.Helper()
	page := inertiaGet(c.b, pagePath(consentPath, c.request))
	require.Equal(t, http.StatusBadRequest, page.status, page.body)
	require.Contains(t, page.body, "This sign-in request expired.")
}

// The MCP door has an issuer of its own, but credentials come back to the one
// callback.
func TestCredentialConnectRedirectUsesAtprotoCallbackAtTheMCPDoor(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	started := newConnectConsent(t, true, st, redirectOption)
	f, flow, b := started.f, started.flow, newTestBrowser(t, started.f.srv)
	account := b.get(unpushedURL(t, f.atMCPDoor(flow), nil))
	require.Equal(t, accountPath, account.url.Path, account.body)
	member := b.post(accountPath, url.Values{
		"request": {requestOf(t, account.url)}, "handle": {testGroup.String()},
	})
	c := consentOfMember(t, f, b, flow, member)

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, []string{"https://habitat.example/oauth/credential-callback"}, st.Redirects)
}

func TestCredentialConnectRedirectPicksFreeName(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	st.Added = []credentials.Connection{
		testutil.Conn(testGroup, "a", "openai.com"), testutil.Conn(testGroup, "b", "openai.com"),
	}
	st.Added[0].Name, st.Added[1].Name = "openai.com", "openai.com-2"
	st.Added[0].Status = credentials.StatusRevoked

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, "openai.com-3", st.Starts[0].Name)

	t.Run("none free is refused before the provider", func(t *testing.T) {
		st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s2"}
		c := newConnectConsent(t, true, st, redirectOption)
		for i := 1; i <= connectionNameTries; i++ {
			name := "openai.com"
			if i > 1 {
				name += "-" + string(rune('0'+i))
			}
			cn := testutil.Conn(testGroup, name, "other.com")
			cn.Name = name
			st.Added = append(st.Added, cn)
		}
		res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Empty(t, st.Starts)
		got := c.b.visit(res.header.Get("Location")).
			Prop[connections.Failure]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

func TestCredentialConnectDoesNotShowInternalErrors(t *testing.T) {
	for _, cause := range []error{
		credentials.ErrDenied, credentials.ErrFlowNotFound,
		errors.New("pq: connection refused to db-host-7"),
	} {
		st := &testutil.ConnectState{FormErrs: []error{fmt.Errorf("wrapped: %w", cause)}}
		c := newConnectConsent(t, true, st, apiKeyOption)
		res := c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "k"},
		})
		got := c.b.visit(res.header.Get("Location")).
			Prop[connections.Failure]("credentialError")
		require.Equal(t, msgCredentialConnect, got.Message)
	}
}

func TestCredentialCallbackReloadReturnsToConsent(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})

	// Another browser learning the state does not burn the owner's.
	other := newTestBrowser(t, c.f.srv)
	require.Equal(
		t,
		http.StatusBadRequest,
		other.step("/oauth/credential-callback?state=s1").status,
	)

	for range 2 {
		back := c.b.step("/oauth/credential-callback?state=s1&code=abc")
		require.Equal(t, http.StatusSeeOther, back.status, back.body)
		require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	}
	require.Len(t, st.Completes, 1)
}

func TestCredentialConnectUnreadableForm(t *testing.T) {
	st := &testutil.ConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]any{"apiKey": "sk-secret", "other": 123456},
	})

	// Not sent back with its input flashed, which would store the secret.
	res.res.AssertStatus(http.StatusBadRequest).AssertProp("error.message", msgBadForm)
	next := inertiaGet(c.b, pagePath(consentPath, c.request))
	next.res.AssertOK()
	for _, body := range []string{res.body, next.body} {
		require.NotContains(t, body, "sk-secret")
		require.NotContains(t, body, "123456")
	}
	require.Empty(t, st.Forms)
}

// expireSignIns moves c's clock past every sign-in's limit, leaving the
// request.
func (c credentialConsent) expireSignIns() {
	c.f.o.now = func() time.Time { return time.Now().Add(signedInLifetime + time.Second) }
}

// A group's consent is proven by the member who signed in for it, so it ends
// with their sign-in, and they sign in again.
func TestGroupConsentNeedsAuthorizerSignedIn(t *testing.T) {
	t.Run("approve", func(t *testing.T) {
		c := newConnectConsent(t, true, &testutil.ConnectState{}, apiKeyOption)
		c.expireSignIns()

		done := c.b.do(c.b.newRequest(
			http.MethodPost, consentPath, url.Values{"request": {c.request}},
		), false)

		require.Equal(t, "/authorize", redirectOf(t, done).Path)
		require.Empty(t, c.f.app.callbacks)
	})

	t.Run("connect", func(t *testing.T) {
		st := &testutil.ConnectState{}
		c := newConnectConsent(t, true, st, apiKeyOption)
		c.expireSignIns()

		res := c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "sk-secret"},
		})

		require.Contains(t, res.header.Get("X-Inertia-Location"), "/authorize?state=")
		require.Empty(t, st.Forms)
	})

	for name, requestGone := range map[string]bool{"callback": false, "expired request": true} {
		t.Run(name, func(t *testing.T) {
			st := &testutil.ConnectState{
				StartURL: "https://slack.example/authorize?client_id=x&state=s1",
			}
			c := newConnectConsent(t, true, st, redirectOption)
			c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
			c.expireSignIns()
			if requestGone {
				c.dropRequest(t)
			}

			res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

			require.Equal(t, http.StatusForbidden, res.status, res.body)
			require.Empty(t, st.Completes)
		})
	}
}

// Scopes are checked when a connection starts and again at approval, not when
// the provider sends the member back.
func TestCallbackDoesNotRecheckScopes(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	// Still manages the provider, but holds none of the scopes asked for.
	*c.groups = fakeGroups{member: testCreator, manage: true}

	back := c.b.step("/oauth/credential-callback?state=s1&code=abc")

	require.Equal(t, http.StatusSeeOther, back.status, back.body)
	require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	require.Len(t, st.Completes, 1)
}

// Someone who left the organization connects nothing for it.
func TestCredentialCallbackAfterLeavingOrg(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	*c.groups = fakeGroups{member: "did:plc:someone-else", manage: true}

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

	require.Equal(t, http.StatusForbidden, res.status, res.body)
	require.Empty(t, st.Completes)
}

// The connection is for the organization it was started for, whoever the
// request is for since.
func TestCredentialCallbackAfterSubjectChanged(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	kv := c.f.o.authorize.interactions.kv
	var i interaction
	require.NoError(t, kv.Get(t.Context(), c.request, &i))
	i.setAccount("did:plc:someone-else")
	require.NoError(t, kv.Put(t.Context(), c.request, i, interactionTTL))

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))
	require.Len(t, st.Completes, 1)
	require.Equal(t, testCreator, st.Completes[0].Caller)
	require.Len(t, st.Added, 1)
	require.Equal(t, testGroup, st.Added[0].Org)
}

func TestCredentialCallbackMembershipCheckFails(t *testing.T) {
	st := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	*c.groups = fakeGroups{
		member: testCreator, manage: true, memberErr: errors.New("db unreachable"),
	}

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

	require.Equal(t, http.StatusInternalServerError, res.status, res.body)
	require.NotContains(t, res.body, "db unreachable")
	require.Empty(t, st.Completes)
}

func TestCredentialCallbackAfterRequestExpiredFails(t *testing.T) {
	st := &testutil.ConnectState{
		StartURL: "https://idp.example/auth?state=s1", CompleteErr: errors.New("access denied"),
	}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	c.dropRequest(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))
	require.Len(t, st.Completes, 1)
	require.Contains(t, logs.String(), "access denied")
	c.requireRequestExpired(t)

	// A reload goes to the consent page even though the request is gone.
	back := c.b.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusSeeOther, back.status, back.body)
	require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	require.Len(t, st.Completes, 1)
}
