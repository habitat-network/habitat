package oauthserver

import (
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/scope"
)

// mintMCPToken issues an access token to the MCP client clientID for
// mcpTestDID, granted scopes, through the code exchange. Without the
// requested audience, it is the token of a grant made before MCP tokens were
// bound to an org, as such a grant's refresh token still issues.
func (ts *mcpTestServer) mintMCPToken(
	t *testing.T, clientID string, withAudience bool, scopes ...string,
) string {
	t.Helper()
	return ts.mintMCPSessionToken(t, clientID, mcpTestDID, "", withAudience, scopes...)
}

// mintMCPSessionToken is mintMCPToken for subject's session, which
// authorizer authorized when it is a group session.
func (ts *mcpTestServer) mintMCPSessionToken(
	t *testing.T,
	clientID string,
	subject, authorizer syntax.DID,
	withAudience bool,
	scopes ...string,
) string {
	t.Helper()
	ts.startAuthorize(t, clientID)
	key, pending := ts.pendingRequest(t)
	record := requestRecordFrom(pending)
	record.ResponseType = strings.Join(pending.GetResponseTypes(), " ")
	if !withAudience {
		record.Audience = nil
	}
	requester := record.toAuthorizeRequest(pending.GetClient())
	for _, s := range scopes {
		requester.GrantScope(s)
	}
	resp, err := ts.provider.NewAuthorizeResponse(t.Context(), requester, &session{
		Subject:    subject.String(),
		Authorizer: authorizer.String(),
		ClientID:   clientID,
		Scopes:     scopes,
		Audience:   requester.GetGrantedAudience(),
	})
	require.NoError(t, err)
	require.NoError(t, ts.storage.DeletePARSession(t.Context(), key))
	tok := ts.exchangeCode(t, clientID, resp.GetParameters().Get("code"))
	access, _ := tok["access_token"].(string)
	require.NotEmpty(t, access)
	return access
}

func TestVerifyMCPTokenBindsMCPClientTokenToItsOrg(t *testing.T) {
	ts := setupMCPTest(t)
	access := authn.NewAccess(nil, nil, nil)
	WithAccess(access)(ts.OAuthServer)
	clientID := ts.register(t)
	raws := []string{"mcp", "mcp_tool:slack?tools=search"}
	token := ts.mintMCPToken(t, clientID, true, raws...)

	session, err := ts.VerifyMCPToken(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, syntax.DID(mcpTestOrgDID), session.Org)
	require.Equal(t, syntax.DID(mcpTestDID), session.Actor)
	require.Equal(t, raws, session.Scopes)
	require.Equal(t, authn.ClientID(clientID), session.ClientID)
	require.True(t, session.Grant.AllowsTool("slack", "search"))
	require.False(t, session.Grant.AllowsTool("slack", "post"))
	require.Equal(t,
		access.ScopedAccount(mcpTestDID, scope.Granted(raws, mcpTestDID)), session.Caller)

	info, err := ts.ClientInfo(t.Context(), session.ClientID)
	require.NoError(t, err)
	require.Equal(t, session.ClientID, info.ID)
	require.NotEmpty(t, info.Name)
}

// An MCP client authorized as a group's session is the group session: bound
// to its group, which must be the org of its audience, and acting through its
// authorizer's connected servers.
func TestVerifyMCPTokenMCPClientGroupSession(t *testing.T) {
	ts := setupMCPTest(t)
	access := authn.NewAccess(nil, nil, nil)
	WithAccess(access)(ts.OAuthServer)
	clientID := ts.register(t)
	raws := []string{"mcp", "mcp_tool:*"}

	token := ts.mintMCPSessionToken(t, clientID, mcpTestOrgDID, testMember, true, raws...)
	session, err := ts.VerifyMCPToken(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, syntax.DID(mcpTestOrgDID), session.Org)
	require.Equal(t, testMember, session.Actor)
	require.Equal(t,
		access.GroupSession(mcpTestOrgDID, testMember, scope.Granted(raws, mcpTestOrgDID)),
		session.Caller)

	// A group session whose audience names another org is refused.
	token = ts.mintMCPSessionToken(t, clientID, testGroup, testMember, true, raws...)
	_, err = ts.VerifyMCPToken(t.Context(), token)
	require.ErrorIs(t, err, authn.ErrInvalidToken)
}

func TestVerifyMCPTokenRefusesUnboundMCPToken(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	token := ts.mintMCPToken(t, clientID, false, "mcp")

	_, err := ts.VerifyMCPToken(t.Context(), token)
	require.ErrorIs(t, err, authn.ErrInvalidToken)
}

func TestVerifyMCPTokenRefusesInvalidToken(t *testing.T) {
	ts := setupMCPTest(t)
	_, err := ts.VerifyMCPToken(t.Context(), "not-a-token")
	require.ErrorIs(t, err, authn.ErrInvalidToken)
}

// Tokens issued to any other client: a group session is bound to its group
// and uses its authorizer's connected servers; a person's own session is
// bound to no org.
func TestVerifyMCPTokenSessionsOfOtherClients(t *testing.T) {
	ts := setupMCPTest(t)
	access := authn.NewAccess(nil, nil, nil)
	WithAccess(access)(ts.OAuthServer)
	raws := []string{"atproto", "mcp_tool:*"}

	group, err := ts.mcpSession(t.Context(), &authn.CredentialInfo{
		Subject: testGroup, Authorizer: testMember, Scopes: raws,
	}, "https://client.example/metadata.json")
	require.NoError(t, err)
	require.Equal(t, testGroup, group.Org)
	require.Equal(t, testMember, group.Actor)
	require.True(t, group.Grant.AllowsTool("slack", "search"))
	require.Equal(t,
		access.GroupSession(testGroup, testMember, scope.Granted(raws, testGroup)), group.Caller)

	person := syntax.DID("did:plc:person")
	for _, clientID := range []string{"https://client.example/metadata.json", ""} {
		personal, err := ts.mcpSession(t.Context(), &authn.CredentialInfo{
			Subject: person, Scopes: raws,
		}, clientID)
		require.NoError(t, err, clientID)
		require.Empty(t, personal.Org, clientID)
		require.Equal(t, person, personal.Actor, clientID)
		require.Equal(t,
			access.ScopedAccount(person, scope.Granted(raws, person)), personal.Caller, clientID)
	}
}
