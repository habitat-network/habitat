package oauthserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// TestRolePolicyCredentialConsentEndToEnd runs a member's role policy, as the
// group store holds it, through consent to the token, and then checks the
// session against the member's live roles.
func TestRolePolicyCredentialConsentEndToEnd(t *testing.T) {
	ctx := t.Context()
	groups, spaceStore, org := newTestGroup(t, "did:plc:someone-else")
	_, err := groups.CreateMembership(ctx, org, testCreator, []string{atgrp.MemberRole})
	require.NoError(t, err)

	creds := newCredentialStore(t)
	c1 := connectOpenAI(t, creds, org, "a")
	c2 := connectOpenAI(t, creds, org, "b")
	connectOpenAI(t, creds, org, "c")
	policy := fmt.Sprintf(
		"credential:openai.com?action=proxy&action=token&connection=%s&connection=%s", c1, c2,
	)
	// The group's admin writes the policy as a record, through the group.
	_, err = groups.ApplyGroupWrites(
		ctx, atgrp.MembersSpace(org), groupactor.Member{DID: "did:plc:someone-else"},
		scope.Granted([]string{
			"space:org.atgrp.members?skey=self&collection=network.habitat.credential.rolePolicy",
		}, org),
		[]spaces.Write{{
			Action: spaces.WritePut, Collection: atgrp.CredentialRolePolicyCollection,
			Rkey: atgrp.MemberRole,
			Value: spaces_testutil.MustMarshalRecord(t, habitat.NetworkHabitatCredentialRolePolicy{
				Permissions: []string{policy},
			}),
		}},
	)
	require.NoError(t, err)

	const requested = "credential:openai.com?action=proxy&action=token"
	c := startCredentialConsent(t, org, []Option{
		WithCredentialProviders(fakeCredentialProviders{"openai.com": true}),
		WithCredentials(creds),
		func(o *OAuthServer) { o.groups = groups },
	}, requested)

	entries := c.b.visit(pagePath(consentPath, c.request)).
		Prop[[]credentialEntry]("credentials")
	require.Len(t, entries, 1)
	require.Equal(t, entryReady, entries[0].State)
	require.Equal(t, []string{c1, c2}, ids(entries[0].Connections), "c3 is outside the policy")
	// openai.com keys are only proxied: the provider cannot export a token.
	require.Equal(t, []string{"proxy"}, entries[0].Actions)

	got := strings.Fields(c.grantedScope(t, map[string][]string{"openai.com": {c1}}))
	want := "credential:openai.com?action=proxy&connection=" + c1
	require.Equal(t, []string{"atproto", want}, got)

	token, err := scope.ParseSet(got, org)
	require.NoError(t, err)
	live, err := groups.SessionPermissions(ctx, org, groupactor.Member{DID: testCreator}, token, "")
	require.NoError(t, err)
	require.True(t, live.AllowsCredential("openai.com", c1, scope.CredentialProxy))
	require.False(t, live.AllowsCredential("openai.com", c2, scope.CredentialProxy),
		"the member ticked only c1")
	require.False(t, live.AllowsCredential("openai.com", c1, scope.CredentialToken))

	// Take the member's role away: the session no longer reaches the key.
	_, _, err = spaceStore.PutRecord(
		ctx, atgrp.MembersSpace(org), org, atgrp.MembershipCollection,
		syntax.RecordKey(testCreator),
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpMembership{
			CreatedAt: time.Now().UTC().Format(time.RFC3339), Roles: []string{},
		}),
	)
	require.NoError(t, err)
	live, err = groups.SessionPermissions(ctx, org, groupactor.Member{DID: testCreator}, token, "")
	require.NoError(t, err)
	require.False(t, live.AllowsCredential("openai.com", c1, scope.CredentialProxy))
}
