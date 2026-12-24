package space_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// adminScopes is the token of a group session that asked for everything an
// admin's roles hold.
var adminScopes = []string{
	"space:*?collection=*&manage=create&manage=update&manage=delete",
	"include:org.atgrp.authManageMembers",
}

// groupWrites is a server with a group whose creator, owner, is its admin
// and plain is a member with the member role alone. The caller of each
// request is whatever as, asGroup or asAccount last set.
type groupWrites struct {
	t      *testing.T
	ts     *handlers_testutil.TestServer
	groups *atgrp.Store
	group  syntax.DID
	plain  syntax.DID
	caller *authntest.Verifier
}

func newGroupWrites(t *testing.T) *groupWrites {
	t.Helper()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		t.Context(),
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	g := &groupWrites{
		t: t, ts: ts, groups: atgrp.NewStore(ts.DB, ts.SpaceStore), group: group,
		plain: "did:plc:plain", caller: caller,
	}
	_, err = g.groups.CreateMembership(t.Context(), group, g.plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	return g
}

// asGroup makes the caller the group's session that authorizer authorized,
// with the admin token.
func (g *groupWrites) asGroup(authorizer syntax.DID) {
	g.caller.Caller = authn.GroupSession{
		Group: g.group, Authorizer: authorizer, Scopes: scope.Granted(adminScopes, g.group),
	}
}

// asAccount makes the caller did's own session.
func (g *groupWrites) asAccount(did syntax.DID) {
	g.caller.Caller = authn.Account{DID: did}
}

func (g *groupWrites) post(h http.HandlerFunc, in any) *httptest.ResponseRecorder {
	g.t.Helper()
	body, err := json.Marshal(in)
	require.NoError(g.t, err)
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	return w
}

func (g *groupWrites) put(
	space habitat_syntax.SpaceURI, repo syntax.DID, collection syntax.NSID, rkey string,
) int {
	g.t.Helper()
	return g.post(g.ts.Handler(spacehandler.PutRecord), map[string]any{
		"space": space.String(), "repo": repo.String(),
		"collection": collection, "rkey": rkey,
		"record": map[string]any{
			"$type": collection, "displayName": "Helper",
			"createdAt": time.Now().UTC().Format(time.RFC3339),
		},
	}).Code
}

func (g *groupWrites) delete(
	space habitat_syntax.SpaceURI, repo syntax.DID, collection syntax.NSID, rkey string,
) int {
	g.t.Helper()
	return g.post(g.ts.Handler(spacehandler.DeleteRecord), map[string]any{
		"space": space.String(), "repo": repo.String(), "collection": collection, "rkey": rkey,
	}).Code
}

func (g *groupWrites) clear(space habitat_syntax.SpaceURI, repo syntax.DID) int {
	g.t.Helper()
	return g.post(g.ts.Handler(spacehandler.ClearRecords), map[string]any{
		"space": space.String(), "repo": repo.String(),
	}).Code
}

// held lists the rkeys repo holds in space.
func (g *groupWrites) held(space habitat_syntax.SpaceURI, repo syntax.DID) []string {
	g.t.Helper()
	records, err := g.ts.SpaceStore.ListRecords(g.t.Context(), space, repo, nil)
	require.NoError(g.t, err)
	rkeys := make([]string, len(records))
	for i, record := range records {
		rkeys[i] = record.Collection.String() + "/" + record.Rkey.String()
	}
	return rkeys
}

func TestServerAtgrpGroupSessionWritesAreCheckedAgainstTheAuthorizer(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)

	// A plain member's roles let the group write nothing here.
	g.asGroup(g.plain)
	require.Equal(t, http.StatusForbidden, g.put(members, g.group, atgrp.RoleCollection, "helper"))
	g.asGroup(owner)
	require.Equal(t, http.StatusOK, g.put(members, g.group, atgrp.RoleCollection, "helper"))
	g.asGroup("")
	require.Equal(t, http.StatusForbidden, g.put(members, g.group, atgrp.RoleCollection, "other"))
	// Not as some other repo, whoever authorized the session.
	g.asGroup(owner)
	require.Equal(t, http.StatusBadRequest, g.put(members, owner, atgrp.RoleCollection, "other"))
	require.NotContains(t, g.held(members, g.group), "org.atgrp.role/other")
}

func TestServerAtgrpGuardRefusesUnsupportedWriters(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)

	// The group writes only through a session a member authorized.
	g.asAccount(g.group)
	require.Equal(t, http.StatusBadRequest, g.put(members, g.group, atgrp.RoleCollection, "helper"))

	// A member in their own name writes nothing but a confirmation.
	g.asAccount(owner)
	require.Equal(t, http.StatusForbidden, g.put(members, owner, atgrp.RoleCollection, "helper"))
}

// Only pear writes installations: an admin's session can neither make one nor
// delete the record that keeps a removed app out.
func TestInstallationRecordIsReserved(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)
	const app = "https://app.example.com/client-metadata.json"
	rkey, err := habitat_syntax.AppAccessRkey(app)
	require.NoError(t, err)

	g.asGroup(owner)
	for _, collection := range []syntax.NSID{
		habitat_syntax.AppAccessCollection, habitat_syntax.InstallationCollection,
	} {
		w := g.post(g.ts.Handler(spacehandler.PutRecord), map[string]any{
			"space": members.String(), "repo": g.group.String(),
			"collection": collection, "rkey": rkey,
			"record": map[string]any{"$type": collection, "clientId": app},
		})
		require.Equal(t, http.StatusBadRequest, w.Code, collection)
		require.Contains(t, w.Body.String(), "must be managed via", collection)
	}

	_, err = g.groups.Install(t.Context(), atgrp.InstallInput{
		Group: g.group, ClientID: app, Scopes: []string{"space:com.example.docs?action=read"},
		ApprovedBy: owner, ApprovedAt: time.Now(),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest,
		g.delete(members, g.group, habitat_syntax.InstallationCollection, rkey.String()))
	_, err = g.groups.InstalledApp(t.Context(), g.group, app)
	require.NoError(t, err)
}

func TestServerAtgrpGroupSessionDeletesAreChecked(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)

	// A member who can't manage roles can't delete one through the group.
	g.asGroup(g.plain)
	require.Equal(t,
		http.StatusForbidden, g.delete(members, g.group, atgrp.RoleCollection, atgrp.AdminRole))
	// Deleting a membership ejects its member, but never the last
	// administrator.
	g.asGroup(owner)
	require.Equal(t,
		http.StatusBadRequest,
		g.delete(members, g.group, atgrp.MembershipCollection, owner.String()))
	// A role still held by a member can't be deleted.
	require.Equal(t,
		http.StatusBadRequest, g.delete(members, g.group, atgrp.RoleCollection, atgrp.MemberRole))
	// An unused role is deleted when the authorizer may manage roles.
	_, _, err := g.ts.SpaceStore.PutRecord(
		t.Context(), members, g.group, atgrp.RoleCollection, "helper",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": atgrp.RoleCollection, "displayName": "Helper",
		}),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, g.delete(members, g.group, atgrp.RoleCollection, "helper"))
	_, err = g.ts.SpaceStore.GetRecord(
		t.Context(),
		members,
		g.group,
		atgrp.RoleCollection,
		"helper",
	)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	access, err := g.groups.LoadAccess(t.Context(), g.group, owner)
	require.NoError(t, err)
	require.Contains(t, access.Roles, atgrp.AdminRole)
	membership, err := g.groups.GetMembership(t.Context(), g.group, g.plain)
	require.NoError(t, err)
	require.Equal(t, []string{atgrp.MemberRole}, membership.Roles)

	// A plain member can't eject anyone; an administrator can eject them.
	g.asGroup(g.plain)
	require.NotEqual(t,
		http.StatusOK, g.delete(members, g.group, atgrp.MembershipCollection, owner.String()))
	g.asGroup(owner)
	require.Equal(t,
		http.StatusOK, g.delete(members, g.group, atgrp.MembershipCollection, g.plain.String()))
	_, err = g.groups.GetMembership(t.Context(), g.group, g.plain)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}

// A role's credential policy is a record the group writes like the role
// itself: through a session whose authorizer may manage it.
func TestServerAtgrpGroupSessionWritesRolePolicies(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)
	putPolicy := func(permissions ...string) int {
		t.Helper()
		return g.post(g.ts.Handler(spacehandler.PutRecord), map[string]any{
			"space": members.String(), "repo": g.group.String(),
			"collection": atgrp.CredentialRolePolicyCollection, "rkey": atgrp.MemberRole,
			"record": map[string]any{
				"$type":       atgrp.CredentialRolePolicyCollection,
				"permissions": permissions,
			},
		}).Code
	}
	allows := func() bool {
		t.Helper()
		allowed, err := g.groups.AllowsCredential(
			t.Context(), g.group, g.plain, "openai.com", "c1", scope.CredentialProxy)
		require.NoError(t, err)
		return allowed
	}
	const proxy = "credential:openai.com?action=proxy"

	// A plain member's roles let the group write nothing in the space.
	g.asGroup(g.plain)
	require.Equal(t, http.StatusForbidden, putPolicy(proxy))
	require.False(t, allows())

	g.asGroup(owner)
	require.Equal(t, http.StatusOK, putPolicy(proxy))
	require.True(t, allows())
	// Not a credential permission.
	require.Equal(t, http.StatusBadRequest, putPolicy("rpc:app.example.method?aud=*"))
	require.True(t, allows())

	g.asGroup(g.plain)
	require.Equal(t, http.StatusForbidden,
		g.delete(members, g.group, atgrp.CredentialRolePolicyCollection, atgrp.MemberRole))
	require.True(t, allows())
	g.asGroup(owner)
	require.Equal(t, http.StatusOK,
		g.delete(members, g.group, atgrp.CredentialRolePolicyCollection, atgrp.MemberRole))
	require.False(t, allows())
}

// Clearing or importing the group's repo was a way around every rule its
// records are written under: both passed on subject == repo alone.
func TestServerGroupSessionCannotClearOrImportAroundTheWriteRules(t *testing.T) {
	g := newGroupWrites(t)
	members := atgrp.MembersSpace(g.group)
	before := g.held(members, g.group)
	require.NotEmpty(t, before)

	g.asGroup(g.plain)
	require.Equal(t, http.StatusForbidden, g.clear(members, g.group))
	require.ElementsMatch(t, before, g.held(members, g.group))

	// An admin's clear is the deletes it stands for, which would remove
	// the last admin and roles still in use: all of it is refused.
	g.asGroup(owner)
	require.NotEqual(t, http.StatusOK, g.clear(members, g.group))
	require.ElementsMatch(t, before, g.held(members, g.group))
	access, err := g.groups.LoadAccess(t.Context(), g.group, owner)
	require.NoError(t, err)
	require.Contains(t, access.Roles, atgrp.AdminRole)

	archive := repoArchive(t, g.ts, members, g.group)
	w := postStar(g.ts.Handler(spacehandler.ImportRepo), archive)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.ElementsMatch(t, before, g.held(members, g.group))
}

// An invite is the group's record in someone else's inbox, a space the
// group's policy does not govern: it is still the authorizer's to send.
func TestServerGroupSessionInvitesAreCheckedAgainstTheAuthorizer(t *testing.T) {
	g := newGroupWrites(t)
	hosted, err := g.ts.SpaceStore.CreateSpace(
		t.Context(), alice, atgrp.InboxSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true},
	)
	require.NoError(t, err)
	for name, inbox := range map[string]habitat_syntax.SpaceURI{
		"an inbox hosted here":      hosted,
		"an inbox hosted elsewhere": atgrp.InboxSpace("did:plc:elsewhere"),
	} {
		t.Run(name, func(t *testing.T) {
			g.asGroup(g.plain)
			require.Equal(
				t,
				http.StatusBadRequest,
				g.put(inbox, g.group, atgrp.InviteCollection, "3jzfcijpj2z2a"),
			)
			g.asGroup("")
			require.Equal(
				t,
				http.StatusBadRequest,
				g.put(inbox, g.group, atgrp.InviteCollection, "3jzfcijpj2z2a"),
			)
			g.asAccount(g.group)
			require.Equal(
				t,
				http.StatusBadRequest,
				g.put(inbox, g.group, atgrp.InviteCollection, "3jzfcijpj2z2a"),
			)
			require.Empty(t, g.held(inbox, g.group))

			g.asGroup(owner)
			require.Equal(t,
				http.StatusOK, g.put(inbox, g.group, atgrp.InviteCollection, "3jzfcijpj2z2a"))
			// Managing members is inviting, and nothing else in an inbox.
			require.Equal(t, http.StatusForbidden, g.put(inbox, g.group, noteColl, "note"))
			require.Equal(t,
				[]string{"org.atgrp.invite/3jzfcijpj2z2a"}, g.held(inbox, g.group))

			// Revoking is the authorizer's too, by delete or by clear.
			g.asGroup(g.plain)
			require.Equal(t,
				http.StatusBadRequest,
				g.delete(inbox, g.group, atgrp.InviteCollection, "3jzfcijpj2z2a"))
			require.Equal(t, http.StatusBadRequest, g.clear(inbox, g.group))
			require.Len(t, g.held(inbox, g.group), 1)
			g.asGroup(owner)
			require.Equal(t, http.StatusOK, g.clear(inbox, g.group))
			require.Empty(t, g.held(inbox, g.group))
		})
	}
}

// In the group's own spaces under another policy, such as a doc's, the
// session answers for writing in the space, not yet for each collection.
func TestServerGroupSessionWritesItsOtherSpaces(t *testing.T) {
	g := newGroupWrites(t)
	docs, err := g.ts.SpaceStore.CreateSpace(
		t.Context(), g.group, "network.habitat.docs", "doc",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	g.asGroup(g.plain)
	require.Equal(t, http.StatusForbidden, g.put(docs, g.group, noteColl, "self"))
	g.asGroup("")
	require.Equal(t, http.StatusForbidden, g.put(docs, g.group, noteColl, "self"))
	g.asGroup(owner)
	// A token for one collection of the space's type, as the app's is.
	g.caller.Caller = authn.GroupSession{
		Group: g.group, Authorizer: owner,
		Scopes: scope.Granted([]string{
			"space:network.habitat.docs?collection=network.habitat.docs.crdt",
		}, g.group),
	}
	require.Equal(t, http.StatusOK, g.put(docs, g.group, noteColl, "self"))
	// A token that writes nothing in the space's type is refused.
	g.caller.Caller = authn.GroupSession{
		Group: g.group, Authorizer: owner,
		Scopes: scope.Granted([]string{"space:org.atgrp.members?collection=*"}, g.group),
	}
	require.Equal(t, http.StatusForbidden, g.put(docs, g.group, noteColl, "other"))
}

// An account takes its own records out of a space that no longer lets it
// write, and writes nothing new there.
func TestServerAccountDeletesItsRecordsWithoutWriteAccess(t *testing.T) {
	g := newGroupWrites(t)
	space, err := g.ts.SpaceStore.CreateSpace(
		t.Context(), org, groupTp, "left", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, g.ts.MemberManager.PutMember(
		t.Context(), space, alice, memberspace.Member{Read: true, Write: true},
	))
	g.asAccount(alice)
	for _, rkey := range []string{"a", "b", "c"} {
		require.Equal(t, http.StatusOK, g.put(space, alice, noteColl, rkey))
	}
	require.NoError(t, g.ts.MemberManager.RemoveMember(t.Context(), space, alice))

	require.Equal(t, http.StatusBadRequest, g.put(space, alice, noteColl, "d"))
	require.Equal(t, http.StatusOK, g.delete(space, alice, noteColl, "a"))
	deleteB := map[string]any{
		"space": space.String(), "repo": alice.String(),
		"writes": []any{map[string]any{
			"$type": "com.atproto.space.applyWrites#delete", "collection": noteColl, "rkey": "b",
		}},
	}
	require.Equal(t, http.StatusOK, g.post(g.ts.Handler(spacehandler.ApplyWrites), deleteB).Code)
	withCreate := map[string]any{
		"space": space.String(), "repo": alice.String(),
		"writes": []any{
			map[string]any{
				"$type":      "com.atproto.space.applyWrites#delete",
				"collection": noteColl,
				"rkey":       "c",
			},
			map[string]any{
				"$type": "com.atproto.space.applyWrites#create", "collection": noteColl,
				"rkey": "e", "value": map[string]any{"k": "e"},
			},
		},
	}
	require.Equal(
		t,
		http.StatusBadRequest,
		g.post(g.ts.Handler(spacehandler.ApplyWrites), withCreate).Code,
	)
	require.Equal(t, []string{"network.habitat.note/c"}, g.held(space, alice))
	require.Equal(t, http.StatusOK, g.clear(space, alice))
	require.Empty(t, g.held(space, alice))
}
