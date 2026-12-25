package oauthserver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	testGroup  = syntax.DID("did:plc:group")
	testMember = syntax.DID("did:plc:member")
)

// fakeGroups is one group whose member (testMember, or member if set) may hold
// only the scopes in held, and manage credentials if manage is set.
type fakeGroups struct {
	held []string
	// narrowed maps a requested scope to what the member's role policy
	// narrows it to.
	narrowed map[string]string
	member   syntax.DID
	manage   bool
	// apps is the client IDs the group has app access records for.
	apps []string
	// memberErr is what checking membership fails with.
	memberErr error
}

func (f fakeGroups) memberDID() syntax.DID {
	if f.member != "" {
		return f.member
	}
	return testMember
}

func (fakeGroups) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return did == testGroup, nil
}

func (f fakeGroups) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return f.memberErr == nil && actor == f.memberDID(), f.memberErr
}

func (f fakeGroups) AllowsCredential(
	_ context.Context, _, actor syntax.DID, _, _ string, action scope.CredentialAction,
) (bool, error) {
	return actor == f.memberDID() && (f.manage || action != scope.CredentialManage), nil
}

func (fakeGroups) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}, nil
}

func (f fakeGroups) AuthorizeGroupScopes(
	_ context.Context, _, actor syntax.DID, requested []string,
) ([]string, error) {
	if actor != f.memberDID() {
		return nil, nil
	}
	var granted []string
	for _, scope := range requested {
		if slices.Contains(f.held, scope) {
			granted = append(granted, scope)
		} else if n, ok := f.narrowed[scope]; ok {
			granted = append(granted, n)
		}
	}
	return granted, nil
}

func (fakeGroups) RecordAppAccess(context.Context, syntax.DID, string, []string) error {
	return nil
}

func (f fakeGroups) HasAppAccess(
	_ context.Context, group syntax.DID, clientID string,
) (bool, error) {
	return group == testGroup && slices.Contains(f.apps, clientID), nil
}

func TestGrantableScopesNarrowsGroupSessions(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{held: []string{"atproto", "rpc:a"}}}
	requested := []string{"atproto", "rpc:a", "rpc:b"}

	t.Run("a group session gets what its authorizer holds", func(t *testing.T) {
		got, stop := o.grantableScopes(t.Context(), testGroup, testMember, requested)
		require.Nil(t, stop)
		require.Equal(t, []string{"atproto", "rpc:a"}, got.Granted)
	})

	t.Run("it is refused when nothing requested remains", func(t *testing.T) {
		_, stop := o.grantableScopes(t.Context(), testGroup, testMember, []string{"rpc:b"})
		require.NotNil(t, stop)
		require.Equal(t, http.StatusUnauthorized, stop.Status)
	})

	t.Run("any other session gets what it requested", func(t *testing.T) {
		got, stop := o.grantableScopes(t.Context(), "did:plc:person", "", requested)
		require.Nil(t, stop)
		require.Equal(t, requested, got.Granted)
	})
}

func TestGrantableScopesWithholdsCredentials(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{held: []string{"rpc:a"}}}
	got, stop := o.grantableScopes(
		t.Context(), testGroup, testMember, []string{"rpc:a", "credential:adp.com"},
	)
	require.Nil(t, stop)
	require.Equal(t, []string{"rpc:a"}, got.Granted)
	require.Equal(t, []string{"credential:adp.com"}, got.Withheld)
}

func TestGrantableScopesKeepsRoleNarrowedCredential(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{held: []string{"credential:adp.com?action=proxy"}}}
	got, stop := o.grantableScopes(
		t.Context(), testGroup, testMember,
		[]string{"credential:adp.com?action=proxy", "credential:adp.com?action=token"},
	)
	require.Nil(t, stop)
	require.Equal(t, []string{"credential:adp.com?action=proxy"}, got.Granted)
	require.Empty(t, got.Withheld)
}

func TestGrantableScopesDropsCredentialsForPersonalSessions(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{}}
	got, stop := o.grantableScopes(
		t.Context(), "did:plc:person", "", []string{"atproto", "credential:adp.com"},
	)
	require.Nil(t, stop)
	require.Equal(t, []string{"atproto"}, got.Granted)
	require.Empty(t, got.Withheld)
}

func TestGroupSessionCarriesItsAuthorizer(t *testing.T) {
	record := requestRecord{
		ClientID: "https://client", Subject: testGroup.String(),
		Authorizer: testMember.String(), Scopes: "atproto rpc:a",
	}
	rebuilt := record.toAuthorizeRequest(nil, true)
	require.Equal(t, testMember.String(), authorizerOf(rebuilt.GetSession()))

	claims := (&session{Authorizer: testMember.String()}).GetJWTClaims().ToMapClaims()
	require.Equal(t, testMember.String(), claims[authorizerClaim])

	plain := (&session{Subject: "did:plc:person"}).GetJWTClaims().ToMapClaims()
	require.NotContains(t, plain, authorizerClaim)
}

func TestSessionScopeIsWhatTheRolesGrant(t *testing.T) {
	const (
		kept    = "rpc:com.example.kept?aud=*"
		dropped = "rpc:com.example.dropped?aud=*"
	)
	t.Run("a group session omits what its roles do not hold", func(t *testing.T) {
		c := newCredentialConsent(
			t,
			fakeGroups{held: []string{"atproto", kept}},
			nil,
			kept,
			dropped,
		)
		got := strings.Fields(c.grantedScope(t, nil))
		require.Contains(t, got, kept)
		require.NotContains(t, got, dropped)
	})

	t.Run("a personal session gets what it requested", func(t *testing.T) {
		f := newBrowserFixture(t)
		f.app = newTestClientApp(t, "atproto "+kept+" "+dropped)
		flow := f.newFlow("client-state")
		flow.config.ClientID = f.app.clientID()
		flow.config.RedirectURL = f.app.redirectURI()
		flow.config.Scopes = []string{"atproto", kept, dropped}
		b := newTestBrowser(t, f.srv)
		consent := b.get(
			flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
				"&login_hint=did:web:example.did.com",
		)
		require.Equal(t, consentPath, consent.url.Path, consent.body)
		c := credentialConsent{f: f, b: b, flow: flow, request: requestOf(t, consent.url)}
		got := strings.Fields(c.grantedScope(t, nil))
		require.Contains(t, got, kept)
		require.Contains(t, got, dropped)
	})
}
