package oauthserver

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/emaildomain"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
)

// mcpSessionTest is a session test server (see newSessionTestServer) whose
// browser signed in as alice through an atproto client, so it holds alice's
// session, with an MCP client registered on it.
type mcpSessionTest struct {
	*mcpTestServer
	pds      *login_testutil.PassthroughProvider
	clientID string
}

func setupMCPSessionTest(t *testing.T) *mcpSessionTest {
	t.Helper()
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	require.NotNil(t, jarSession(t, client, server.URL))
	ts := &mcpTestServer{OAuthServer: oauthServer, http: server, client: client}
	return &mcpSessionTest{mcpTestServer: ts, pds: pds, clientID: ts.register(t)}
}

// authorizeHop GETs the MCP authorize URL with extra parameters set and
// returns where its 303 sends the browser.
func (ts *mcpSessionTest) authorizeHop(t *testing.T, extra url.Values) *url.URL {
	t.Helper()
	q := mcpAuthorizeQuery(mcpTestOrigin, ts.clientID)
	maps.Copy(q, extra)
	loc, err := url.Parse(authorizeHop(t, ts.client, ts.http.URL+MCPAuthorizePath+"?"+q.Encode()))
	require.NoError(t, err)
	return loc
}

// consentFinishes approves the pending request with no connected servers and
// requires that it redirects back to the MCP client with a code.
func (ts *mcpSessionTest) consentFinishes(t *testing.T) {
	t.Helper()
	status, loc := ts.consent(t)
	require.Equal(t, http.StatusSeeOther, status, "the session should count as the sign-in")
	require.True(t, strings.HasPrefix(loc.String(), mcpTestRedirect), "got %s", loc)
	require.NotEmpty(t, loc.Query().Get("code"))
}

func (ts *mcpSessionTest) sessionKept(t *testing.T) bool {
	t.Helper()
	cookie := jarSession(t, ts.client, ts.http.URL)
	if cookie == nil {
		return false
	}
	_, ok := readSession(t, ts.OAuthServer, cookie.Value)
	return ok
}

func TestMCPAuthorizeSkipsPromptWithSession(t *testing.T) {
	ts := setupMCPSessionTest(t)
	calls := ts.pds.AuthorizeCalls.Load()

	loc := ts.authorizeHop(t, nil)

	require.Equal(t, consentPath, loc.String())
	require.Equal(t, calls, ts.pds.AuthorizeCalls.Load())
	require.Equal(t, "did:plc:alice", pendingSubject(t, ts.OAuthServer, ts.client, ts.http.URL))
	ts.consentFinishes(t)
}

func TestMCPAuthorizeSessionHintSkipsPrompt(t *testing.T) {
	ts := setupMCPSessionTest(t)

	loc := ts.authorizeHop(t, url.Values{"login_hint": {"did:plc:alice"}})

	require.Equal(t, consentPath, loc.String())
	require.Equal(t, "did:plc:alice", pendingSubject(t, ts.OAuthServer, ts.client, ts.http.URL))
}

func TestMCPAuthorizeHintForOtherAccountShowsPrompt(t *testing.T) {
	ts := setupMCPSessionTest(t)
	ts.pds.SignedOut = map[string]bool{"did:plc:alice": true}

	loc := ts.authorizeHop(t, url.Values{"login_hint": {"did:plc:bob"}})

	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	require.Equal(t, "did:plc:bob", loc.Query().Get("login_hint"))
	require.Empty(t, pendingSubject(t, ts.OAuthServer, ts.client, ts.http.URL))
	require.True(t, ts.sessionKept(t), "a request for bob should leave alice's session alone")
}

func TestMCPAuthorizeUnresolvedHintShowsPrompt(t *testing.T) {
	ts := setupMCPSessionTest(t)

	loc := ts.authorizeHop(t, url.Values{"login_hint": {"not a handle"}})

	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	require.Empty(t, pendingSubject(t, ts.OAuthServer, ts.client, ts.http.URL))
}

func TestMCPAuthorizePromptLoginShowsPrompt(t *testing.T) {
	for _, prompt := range []string{"login", "select_account"} {
		t.Run(prompt, func(t *testing.T) {
			ts := setupMCPSessionTest(t)

			loc := ts.authorizeHop(t, url.Values{"prompt": {prompt}})

			require.Equal(t, MCPAuthorizePagePath, loc.Path)
		})
	}
}

func TestMCPAuthorizeSignedOutSessionShowsPrompt(t *testing.T) {
	ts := setupMCPSessionTest(t)
	ts.pds.SignedOut = map[string]bool{"did:plc:alice": true}

	loc := ts.authorizeHop(t, nil)

	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	require.False(t, ts.sessionKept(t), "the session should be ended")
}

func TestMCPAuthorizeSignInCheckErrorShowsPrompt(t *testing.T) {
	ts := setupMCPSessionTest(t)
	ts.pds.SignedInErr = errors.New("no email provisioned")

	loc := ts.authorizeHop(t, nil)

	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	require.True(t, ts.sessionKept(t))
}

func TestMCPSubmitSkipsProviderWithSession(t *testing.T) {
	ts := setupMCPSessionTest(t)
	loc := ts.authorizeHop(t, url.Values{"login_hint": {"did:plc:bob"}})
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	calls := ts.pds.AuthorizeCalls.Load()

	status, out := ts.submitHandle(t, "did:plc:alice")

	require.Equal(t, http.StatusOK, status, out)
	require.Equal(t, consentPath, out["redirect"])
	require.Equal(t, calls, ts.pds.AuthorizeCalls.Load(), "the provider should not be asked")
	ts.consentFinishes(t)
}

func TestMCPSubmitOtherAccountTakesProvider(t *testing.T) {
	ts := setupMCPSessionTest(t)
	ts.pds.SignedOut = map[string]bool{"did:plc:alice": true}
	loc := ts.authorizeHop(t, url.Values{"login_hint": {"did:plc:bob"}})
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	calls := ts.pds.AuthorizeCalls.Load()

	status, out := ts.submitHandle(t, "did:plc:bob")

	require.Equal(t, http.StatusOK, status, out)
	require.True(
		t,
		strings.HasPrefix(out["redirect"], ts.pds.Server.URL),
		"should go to the provider, got %s",
		out["redirect"],
	)
	require.Equal(t, calls+1, ts.pds.AuthorizeCalls.Load())
	require.True(t, ts.sessionKept(t), "a sign-in as bob should leave alice's session alone")
	// No login proof for bob without the provider's word for it.
	status, _ = ts.consent(t)
	require.Equal(t, http.StatusUnauthorized, status)
}

func TestMCPSubmitPromptLoginTakesProvider(t *testing.T) {
	ts := setupMCPSessionTest(t)
	loc := ts.authorizeHop(t, url.Values{"prompt": {"login"}})
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	calls := ts.pds.AuthorizeCalls.Load()

	status, out := ts.submitHandle(t, "did:plc:alice")

	require.Equal(t, http.StatusOK, status, out)
	require.True(
		t,
		strings.HasPrefix(out["redirect"], ts.pds.Server.URL),
		"got %s",
		out["redirect"],
	)
	require.Equal(t, calls+1, ts.pds.AuthorizeCalls.Load())
}

func TestMCPSubmitSignedOutSessionTakesProvider(t *testing.T) {
	ts := setupMCPSessionTest(t)
	loc := ts.authorizeHop(t, url.Values{"login_hint": {"did:plc:bob"}})
	require.Equal(t, MCPAuthorizePagePath, loc.Path)
	ts.pds.SignedOut = map[string]bool{"did:plc:alice": true}

	status, out := ts.submitHandle(t, "did:plc:alice")

	require.Equal(t, http.StatusOK, status, out)
	require.True(
		t,
		strings.HasPrefix(out["redirect"], ts.pds.Server.URL),
		"got %s",
		out["redirect"],
	)
	require.False(t, ts.sessionKept(t), "the session should be ended")
}

// countingEmails is an EmailIdentityResolver that counts its lookups and
// finds no one.
type countingEmails struct {
	calls atomic.Int64
}

func (c *countingEmails) ResolveEmailIdentity(
	context.Context, emaildomain.Email,
) (*identity.Identity, error) {
	c.calls.Add(1)
	return nil, errors.New("no such email")
}

// TestMCPAuthorizeResolvesHintOnlyForSession: the login hint is only
// resolved (which for a work email may provision an identity) when a session
// could be used for it.
func TestMCPAuthorizeResolvesHintOnlyForSession(t *testing.T) {
	hint := url.Values{"login_hint": {"bob@example.com"}}

	t.Run("no session", func(t *testing.T) {
		oauthServer, server, client, pds := newSessionTestServer(t)
		emails := &countingEmails{}
		oauthServer.emailResolver = emails
		mts := &mcpTestServer{OAuthServer: oauthServer, http: server, client: client}
		ts := &mcpSessionTest{mcpTestServer: mts, pds: pds, clientID: mts.register(t)}

		loc := ts.authorizeHop(t, hint)

		require.Equal(t, MCPAuthorizePagePath, loc.Path)
		require.Zero(t, emails.calls.Load())
	})
	t.Run("prompt=login", func(t *testing.T) {
		ts := setupMCPSessionTest(t)
		emails := &countingEmails{}
		ts.emailResolver = emails

		loc := ts.authorizeHop(t, url.Values{
			"login_hint": hint["login_hint"], "prompt": {"login"},
		})

		require.Equal(t, MCPAuthorizePagePath, loc.Path)
		require.Zero(t, emails.calls.Load())
	})
	t.Run("session", func(t *testing.T) {
		ts := setupMCPSessionTest(t)
		emails := &countingEmails{}
		ts.emailResolver = emails

		loc := ts.authorizeHop(t, hint)

		require.Equal(t, MCPAuthorizePagePath, loc.Path)
		require.Equal(t, int64(1), emails.calls.Load())
	})
}
