package oauthserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

const (
	connectScope = "credential:openai.com?action=proxy"
	connectPath  = "/oauth/consent/credential"
)

var apiKeyOption = credentials.ConnectOption{
	Kind:   credentials.ConnectForm,
	Fields: []credentials.Field{{Name: "apiKey", Label: "API key", Secret: true}},
}

// newConnectConsent is a consent for an app asking for connectScope, from a
// member who holds it and may manage credentials as manage says, of an org
// that has not connected openai.com.
func newConnectConsent(
	t *testing.T, manage bool, st *fakeConnectState, option credentials.ConnectOption,
) credentialConsent {
	t.Helper()
	creds := fakeCredentials{
		options: map[credentials.ProviderID]credentials.ConnectOption{"openai.com": option},
		st:      st,
	}
	return newCredentialConsent(
		t, fakeGroups{held: []string{"atproto", connectScope}, manage: manage}, creds, connectScope,
	)
}

// connect posts the connect form as pear-pages does.
func (c credentialConsent) connect(
	t *testing.T, b *testBrowser, fields map[string]any,
) landing {
	t.Helper()
	return b.inertiaPostJSON(connectPath, fields)
}

func (c credentialConsent) entries(t *testing.T) []credentialEntry {
	t.Helper()
	return c.b.visit(pagePath(consentPath, c.request)).Prop[[]credentialEntry]("credentials")
}

func TestCredentialConnectForm(t *testing.T) {
	st := &fakeConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	require.Equal(t, entryNeedsSetup, c.entries(t)[0].State)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Equal(t, pagePath(consentPath, c.request), res.header.Get("Location"))

	require.Len(t, st.forms, 1)
	require.Equal(t, credentials.ConnectInput{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testCreator,
	}, st.forms[0])
	require.Equal(t, map[string]string{"apiKey": "sk-secret"}, st.formValues[0])

	entries := c.entries(t)
	require.Equal(t, entryReady, entries[0].State)
	require.Equal(t, []string{"newopenai.com"}, ids(entries[0].Connections))
	require.NotNil(t, entries[0].Connect, "a manager may connect another")
}

func TestCredentialConnectAnotherWhenReady(t *testing.T) {
	ready := func(manage bool) (credentialConsent, *fakeConnectState) {
		st := &fakeConnectState{
			added: []credentials.Connection{conn(testGroup, "c1", "openai.com")},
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
	require.Equal(t, entryReady, entry.State)
	require.NotNil(t, entry.Connect)
	res := add(c)
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Len(t, st.forms, 1)
	require.Len(t, c.entries(t)[0].Connections, 2)

	t.Run("not without manage", func(t *testing.T) {
		c, st := ready(false)
		entry := c.entries(t)[0]
		require.Equal(t, entryReady, entry.State)
		require.Nil(t, entry.Connect)
		res := add(c)
		require.Equal(t, http.StatusForbidden, res.status, res.body)
		require.Empty(t, st.forms)
	})
}

func TestCredentialConnectFormError(t *testing.T) {
	st := &fakeConnectState{
		formErrs: []error{errors.New("credentials: submit form: api key is required sk-secret")},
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
	got := page.Prop[credentialError]("credentialError")
	require.Equal(t, "openai.com", got.Provider)
	require.NotEmpty(t, got.Message)
	require.Equal(t, entryNeedsSetup, c.entries(t)[0].State)
}

func TestCredentialConnectRequiresManage(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, false, st, apiKeyOption)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusForbidden, res.status, res.body)
	require.Empty(t, st.forms)
	require.Empty(t, st.starts)

	t.Run("a provider the app did not request", func(t *testing.T) {
		m := newConnectConsent(t, true, &fakeConnectState{}, apiKeyOption)
		res := m.connect(t, m.b, map[string]any{"request": m.request, "provider": "other.com"})
		require.Equal(t, http.StatusForbidden, res.status, res.body)
	})
}

func TestCredentialConnectRequiresConsentInProgress(t *testing.T) {
	st := &fakeConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	other := newTestBrowser(t, c.f.srv)

	res := c.connect(t, other, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "sk-secret"},
	})
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, st.forms)
}

func TestCredentialConnectNameCollision(t *testing.T) {
	st := &fakeConnectState{formErrs: []error{credentials.ErrNameTaken}}
	c := newConnectConsent(t, true, st, apiKeyOption)

	res := c.connect(t, c.b, map[string]any{
		"request": c.request, "provider": "openai.com",
		"values": map[string]string{"apiKey": "k"},
	})
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	require.Len(t, st.forms, 2)
	require.Equal(t, "openai.com", st.forms[0].Name)
	require.Equal(t, "openai.com-2", st.forms[1].Name)

	t.Run("gives up after -9", func(t *testing.T) {
		taken := make([]error, 20)
		for i := range taken {
			taken[i] = credentials.ErrNameTaken
		}
		st := &fakeConnectState{formErrs: taken}
		c := newConnectConsent(t, true, st, apiKeyOption)
		res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Len(t, st.forms, 9)
		require.Equal(t, "openai.com-9", st.forms[8].Name)
		got := c.b.visit(res.header.Get("Location")).
			Prop[credentialError]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

var redirectOption = credentials.ConnectOption{Kind: credentials.ConnectRedirect}

func TestCredentialConnectRedirectRoundTrip(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?client_id=x&state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, st.startURL, res.header.Get("X-Inertia-Location"))
	require.Len(t, st.starts, 1)
	require.Equal(t, credentials.ConnectInput{
		Org: testGroup, Provider: "openai.com", Name: "openai.com", Actor: testCreator,
	}, st.starts[0])
	require.Equal(t, "https://habitat.example/oauth/credential-callback", st.redirects[0])

	back := c.b.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusSeeOther, back.status, back.body)
	require.Equal(t, pagePath(consentPath, c.request), back.header.Get("Location"))
	require.Len(t, st.completes, 1)
	require.Equal(t, testCreator, st.completes[0].caller)
	require.Equal(t, "s1", st.completes[0].state)
	require.Equal(t, "abc", st.completes[0].query.Get("code"))
	require.Equal(t, entryReady, c.entries(t)[0].State)

	t.Run("the provider failing sends the member back with the error", func(t *testing.T) {
		st := &fakeConnectState{
			startURL: "https://idp.example/auth?state=s3", completeErr: errors.New("access denied"),
		}
		c := newConnectConsent(t, true, st, redirectOption)
		c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		back := c.b.step("/oauth/credential-callback?state=s3&error=access_denied")
		require.Equal(t, http.StatusSeeOther, back.status, back.body)
		got := c.b.visit(back.header.Get("Location")).
			Prop[credentialError]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

func TestCredentialCallbackFromOtherSession(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})

	other := newTestBrowser(t, c.f.srv)
	res := other.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, st.completes)

	unknown := c.b.step("/oauth/credential-callback?state=nope&code=abc")
	require.Equal(t, http.StatusBadRequest, unknown.status, unknown.body)
	require.Empty(t, st.completes)
}

func TestCredentialConnectCSRF(t *testing.T) {
	st := &fakeConnectState{}
	c := newConnectConsent(t, true, st, apiKeyOption)
	req := c.b.newRequest(http.MethodPost, connectPath, url.Values{
		"request": {c.request}, "provider": {"openai.com"},
	})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	require.Equal(t, http.StatusForbidden, c.b.do(req, false).status)
	require.Empty(t, st.forms)
}

func TestCredentialCallbackAfterRequestExpired(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.NoError(t, c.f.o.storage.DeletePARSession(t.Context(), c.request))

	res := c.b.step("/oauth/credential-callback?state=s1&code=abc")
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Contains(t, res.body, "This sign-in request expired.")
	require.Len(t, st.completes, 1, "the connection is kept")

	t.Run("not for a member who has since left the org", func(t *testing.T) {
		st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
		c := newConnectConsent(t, true, st, redirectOption)
		c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		require.NoError(t, c.f.o.storage.DeletePARSession(t.Context(), c.request))
		c.f.o.groups = fakeGroups{member: "did:plc:someone-else", manage: true}

		res := c.b.step("/oauth/credential-callback?state=s1&code=abc")
		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		require.Contains(t, res.body, "This sign-in request expired.")
		require.Empty(t, st.completes)
	})
}

func TestCredentialConnectRedirectUsesAtprotoCallbackForMCPClient(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)

	// Re-bind the pending request to a dynamically registered MCP client.
	body, err := json.Marshal(map[string]any{
		"redirect_uris": []string{"https://mcp.example/cb"}, "client_name": "MCP",
	})
	require.NoError(t, err)
	reg, err := c.f.srv.Client().Post(
		c.f.srv.URL+MCPRegisterPath, "application/json", strings.NewReader(string(body)))
	require.NoError(t, err)
	defer func() { _ = reg.Body.Close() }()
	require.Equal(t, http.StatusCreated, reg.StatusCode)
	var client struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.NewDecoder(reg.Body).Decode(&client))
	var rec requestRecord
	require.NoError(t, c.f.o.storage.kv.Get(t.Context(), requestEntryKey(c.request), &rec))
	rec.ClientID = client.ClientID
	require.NoError(
		t,
		c.f.o.storage.kv.Put(t.Context(), requestEntryKey(c.request), rec, parSessionTTL),
	)
	requester, err := c.f.o.storage.GetPARSession(t.Context(), c.request)
	require.NoError(t, err)
	require.NotEqual(t, c.f.o.issuer, c.f.o.issuerFor(requester.GetClient()), "an MCP client")

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, []string{"https://habitat.example/oauth/credential-callback"}, st.redirects)
}

func TestCredentialConnectRedirectPicksFreeName(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
	c := newConnectConsent(t, true, st, redirectOption)
	st.added = []credentials.Connection{
		conn(testGroup, "a", "openai.com"), conn(testGroup, "b", "openai.com"),
	}
	st.added[0].Name, st.added[1].Name = "openai.com", "openai.com-2"
	st.added[0].Status = credentials.StatusRevoked

	res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, "openai.com-3", st.starts[0].Name)

	t.Run("none free is refused before the provider", func(t *testing.T) {
		st := &fakeConnectState{startURL: "https://idp.example/auth?state=s2"}
		c := newConnectConsent(t, true, st, redirectOption)
		for i := 1; i <= connectionNameTries; i++ {
			name := "openai.com"
			if i > 1 {
				name += "-" + string(rune('0'+i))
			}
			cn := conn(testGroup, name, "other.com")
			cn.Name = name
			st.added = append(st.added, cn)
		}
		res := c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Empty(t, st.starts)
		got := c.b.visit(res.header.Get("Location")).
			Prop[credentialError]("credentialError")
		require.Equal(t, "openai.com", got.Provider)
	})
}

func TestCredentialConnectDoesNotShowInternalErrors(t *testing.T) {
	for _, cause := range []error{
		credentials.ErrDenied, credentials.ErrFlowNotFound,
		errors.New("pq: connection refused to db-host-7"),
	} {
		st := &fakeConnectState{formErrs: []error{fmt.Errorf("wrapped: %w", cause)}}
		c := newConnectConsent(t, true, st, apiKeyOption)
		res := c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "k"},
		})
		got := c.b.visit(res.header.Get("Location")).
			Prop[credentialError]("credentialError")
		require.Equal(t, msgCredentialConnect, got.Message)
	}
}

func TestCredentialCallbackReloadReturnsToConsent(t *testing.T) {
	st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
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
	require.Len(t, st.completes, 1)
}

func TestCredentialConnectUnreadableForm(t *testing.T) {
	st := &fakeConnectState{}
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
	require.Empty(t, st.forms)
}

// expireSignIns moves c's clock past every sign-in's limit, leaving the
// request and its flows.
func (c credentialConsent) expireSignIns() {
	c.f.o.now = func() time.Time { return time.Now().Add(signedInLifetime + time.Second) }
}

// A group's consent is proven by the member who signed in for it, so it ends
// with their sign-in.
func TestGroupConsentNeedsAuthorizerSignedIn(t *testing.T) {
	t.Run("approve", func(t *testing.T) {
		c := newConnectConsent(t, true, &fakeConnectState{}, apiKeyOption)
		c.expireSignIns()

		done := c.b.post("/oauth/consent", url.Values{"request": {c.request}})

		require.Equal(t, http.StatusUnauthorized, done.status, done.body)
		require.Empty(t, c.f.app.callbacks)
	})

	t.Run("connect", func(t *testing.T) {
		st := &fakeConnectState{}
		c := newConnectConsent(t, true, st, apiKeyOption)
		c.expireSignIns()

		res := c.connect(t, c.b, map[string]any{
			"request": c.request, "provider": "openai.com",
			"values": map[string]string{"apiKey": "sk-secret"},
		})

		require.Equal(t, http.StatusUnauthorized, res.status, res.body)
		require.Empty(t, st.forms)
	})

	for name, requestGone := range map[string]bool{"callback": false, "expired request": true} {
		t.Run(name, func(t *testing.T) {
			st := &fakeConnectState{startURL: slackAuthURL}
			c := newConnectConsent(t, true, st, redirectOption)
			c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
			c.expireSignIns()
			want := http.StatusUnauthorized
			if requestGone {
				require.NoError(t, c.f.o.storage.DeletePARSession(t.Context(), c.request))
				want = http.StatusBadRequest
			}

			res := c.b.step(vendorCallback)

			require.Equal(t, want, res.status, res.body)
			require.Empty(t, st.completes)
		})
	}
}

// An admin can lose manage between leaving for the provider and returning.
func TestCredentialCallbackRechecksManage(t *testing.T) {
	// started is a consent whose member has left to connect, and has since lost
	// manage.
	started := func(t *testing.T) (credentialConsent, *fakeConnectState) {
		st := &fakeConnectState{startURL: "https://idp.example/auth?state=s1"}
		c := newConnectConsent(t, true, st, redirectOption)
		c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
		c.f.o.groups = fakeGroups{
			held: []string{"atproto", connectScope}, member: testCreator,
		}
		return c, st
	}

	t.Run("at consent", func(t *testing.T) {
		c, st := started(t)

		res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

		require.Equal(t, http.StatusForbidden, res.status, res.body)
		require.Contains(t, res.body, msgCantConnectHere)
		require.Empty(t, st.completes)
	})

	t.Run("after the request expired", func(t *testing.T) {
		c, st := started(t)
		require.NoError(t, c.f.o.storage.DeletePARSession(t.Context(), c.request))

		res := c.b.step("/oauth/credential-callback?state=s1&code=abc")

		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		require.Contains(t, res.body, "This sign-in request expired.")
		require.Empty(t, st.completes)
	})
}

// A provider's error may quote the callback, whose code is a secret.
func TestCredentialCallbackDoesNotLogTheCode(t *testing.T) {
	for name, expired := range map[string]bool{"at consent": false, "request expired": true} {
		t.Run(name, func(t *testing.T) {
			st := &fakeConnectState{
				startURL:    "https://idp.example/auth?state=s1",
				completeErr: errors.New("exchange of code c0de-secret failed"),
			}
			c := newConnectConsent(t, true, st, redirectOption)
			c.connect(t, c.b, map[string]any{"request": c.request, "provider": "openai.com"})
			if expired {
				require.NoError(t, c.f.o.storage.DeletePARSession(t.Context(), c.request))
			}
			logs := captureLogs(t)

			c.b.step("/oauth/credential-callback?state=s1&code=c0de-secret")

			require.Len(t, st.completes, 1)
			require.Contains(t, logs.String(), "exchange of code")
			require.NotContains(t, logs.String(), "c0de-secret")
		})
	}
}
