package oauthserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
)

const (
	testGroup  = syntax.DID("did:plc:group")
	testMember = syntax.DID("did:plc:member")
)

// fakeGroups is one group whose member may hold only the scopes in held.
type fakeGroups struct{ held []string }

func (fakeGroups) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return did == testGroup, nil
}

func (fakeGroups) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return actor == testMember, nil
}

func (fakeGroups) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}, nil
}

func (f fakeGroups) AuthorizeGroupScopes(
	_ context.Context, _, actor syntax.DID, requested []string,
) ([]string, error) {
	if actor != testMember {
		return nil, nil
	}
	var granted []string
	for _, scope := range requested {
		if slices.Contains(f.held, scope) {
			granted = append(granted, scope)
		}
	}
	return granted, nil
}

func (fakeGroups) RecordAppAccess(context.Context, syntax.DID, string, []string) error {
	return nil
}

func TestGrantableScopesNarrowsGroupSessions(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{held: []string{"atproto", "rpc:a"}}}
	requested := []string{"atproto", "rpc:a", "rpc:b"}

	t.Run("a group session gets what its authorizer holds", func(t *testing.T) {
		w := httptest.NewRecorder()
		scopes, ok := o.grantableScopes(t.Context(), w, testGroup, testMember, requested)
		require.True(t, ok)
		require.Equal(t, []string{"atproto", "rpc:a"}, scopes)
	})

	t.Run("it is refused when nothing requested remains", func(t *testing.T) {
		w := httptest.NewRecorder()
		_, ok := o.grantableScopes(
			t.Context(), w, testGroup, testMember, []string{"rpc:b"},
		)
		require.False(t, ok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("any other session gets what it requested", func(t *testing.T) {
		w := httptest.NewRecorder()
		scopes, ok := o.grantableScopes(t.Context(), w, "did:plc:person", "", requested)
		require.True(t, ok)
		require.Equal(t, requested, scopes)
	})
}

func TestGroupSessionCarriesItsAuthorizer(t *testing.T) {
	record := requestRecord{
		ClientID: "https://client", Subject: testGroup.String(),
		Authorizer: testMember.String(), Scopes: "atproto rpc:a",
	}
	rebuilt := record.toAuthorizeRequest(nil)
	require.Equal(t, testMember.String(), authorizerOf(rebuilt.GetSession()))

	claims := (&session{Authorizer: testMember.String()}).GetJWTClaims().ToMapClaims()
	require.Equal(t, testMember.String(), claims[authorizerClaim])

	plain := (&session{Subject: "did:plc:person"}).GetJWTClaims().ToMapClaims()
	require.NotContains(t, plain, authorizerClaim)
}
