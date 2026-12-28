package space_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_GroupSpaces drives createSpace, updateSpace and deleteSpace as a
// group's own account, which manages every space of the group.
func TestServer_GroupSpaces(t *testing.T) {
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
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
	session.Caller = authn.GroupSession{
		Group:      group,
		Authorizer: owner,
		Scopes: scope.Granted(
			[]string{"space:*?collection=*&manage=create&manage=update&manage=delete"}, group,
		),
	}

	call := func(t *testing.T, h http.HandlerFunc, nsid string, in any) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	policy := func(unlisted bool) map[string]any {
		return map[string]any{
			"$type": "org.atgrp.policy",
			"grants": []any{
				map[string]any{"role": "member", "read": true, "write": true},
			},
			"unlisted": unlisted,
		}
	}

	code, body := call(t, ts.Handler(spacehandler.CreateSpace), "com.atproto.space.createSpace",
		map[string]any{"spaceType": "com.example.docs", "skey": "notes", "policy": policy(false)})
	require.Equal(t, http.StatusOK, code, body)
	var created struct {
		Space string `json:"space"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	uri := habitat_syntax.ConstructSpaceURI(group, "com.example.docs", "notes")
	stored, err := ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyAtgrp, stored.Type)
	require.False(t, stored.Unlisted)

	code, body = call(t, ts.Handler(spacehandler.CreateSpace), "com.atproto.space.createSpace",
		map[string]any{"spaceType": "com.example.docs", "skey": "notes", "policy": policy(false)})
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "SpaceAlreadyExists")

	code, body = call(t, ts.Handler(spacehandler.UpdateSpace), "com.atproto.space.updateSpace",
		map[string]any{"space": created.Space, "policy": policy(true)})
	require.Equal(t, http.StatusOK, code, body)
	stored, err = ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.True(t, stored.Unlisted)

	code, body = call(t, ts.Handler(spacehandler.UpdateSpace), "com.atproto.space.updateSpace",
		map[string]any{
			"space":  created.Space,
			"policy": map[string]any{"$type": "com.atproto.memberspace.policy"},
		})
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "UnsupportedPolicy")

	members := habitat_syntax.ConstructSpaceURI(group, atgrp.MembersSpaceType, "self")
	code, body = call(t, ts.Handler(spacehandler.DeleteSpace), "com.atproto.space.deleteSpace",
		map[string]any{"space": members.String()})
	require.Equal(t, http.StatusForbidden, code, body)

	code, body = call(t, ts.Handler(spacehandler.DeleteSpace), "com.atproto.space.deleteSpace",
		map[string]any{"space": created.Space})
	require.Equal(t, http.StatusOK, code, body)
	_, err = ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestServer_GroupSpacesCheckTheSession checks createSpace and deleteSpace
// made as a group against the session's scopes and its authorizer's live
// roles.
func TestServer_GroupSpacesCheckTheSession(t *testing.T) {
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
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
	plain := syntax.DID("did:plc:plain")
	_, err = atgrp.NewStore(ts.DB, ts.SpaceStore).CreateMembership(
		t.Context(), group, plain, []string{atgrp.MemberRole},
	)
	require.NoError(t, err)
	manage := []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}
	readOnly := []string{"space:*?collection=*"}
	// as makes the next request the group's session authorized by authorizer
	// with scopes in its token.
	as := func(authorizer syntax.DID, scopes []string) {
		session.Caller = authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(scopes, group),
		}
	}

	call := func(t *testing.T, h http.HandlerFunc, nsid string, in any) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	uriOf := func(skey string) habitat_syntax.SpaceURI {
		return habitat_syntax.ConstructSpaceURI(
			group, "com.example.docs", habitat_syntax.SpaceKey(skey),
		)
	}
	create := func(t *testing.T, skey string) (int, string) {
		t.Helper()
		return call(
			t,
			ts.Handler(spacehandler.CreateSpace),
			"com.atproto.space.createSpace",
			map[string]any{
				"spaceType": "com.example.docs", "skey": skey,
				"policy": map[string]any{
					"$type": "org.atgrp.policy",
					"grants": []any{
						map[string]any{"role": "member", "read": true, "write": true},
					},
				},
			},
		)
	}
	remove := func(t *testing.T, skey string) (int, string) {
		t.Helper()
		return call(t, ts.Handler(spacehandler.DeleteSpace), "com.atproto.space.deleteSpace",
			map[string]any{"space": uriOf(skey).String()})
	}
	exists := func(t *testing.T, skey string) bool {
		t.Helper()
		_, err := ts.SpaceStore.GetSpacePolicy(t.Context(), uriOf(skey))
		if errors.Is(err, spaces.ErrSpaceNotFound) {
			return false
		}
		require.NoError(t, err)
		return true
	}

	// A member whose roles don't manage spaces can't make one, even with a
	// token that asks for it.
	as(plain, manage)
	code, body := create(t, "plain")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "plain"))
	// An administrator's token must hold manage=create.
	as(owner, readOnly)
	code, body = create(t, "narrow")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "narrow"))
	// A group session needs an authorizer.
	as("", manage)
	code, body = create(t, "nobody")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "nobody"))

	as(owner, manage)
	code, body = create(t, "notes")
	require.Equal(t, http.StatusOK, code, body)

	// A session that may not delete the space is told that, not that the
	// space is not there.
	for _, refused := range []struct {
		authorizer syntax.DID
		scopes     []string
	}{{plain, manage}, {owner, readOnly}, {"", manage}} {
		as(refused.authorizer, refused.scopes)
		code, body = remove(t, "notes")
		require.Equal(t, http.StatusForbidden, code, body)
		require.Contains(t, body, "NotAuthorized")
	}
	require.True(t, exists(t, "notes"))

	as(owner, manage)
	code, body = remove(t, "notes")
	require.Equal(t, http.StatusOK, code, body)
	require.False(t, exists(t, "notes"))
}

// TestServer_GroupSessionReads checks reads made with a group's session: its
// authorizer must still be a member, and its token and their current roles
// must both allow reading. The sessions carry what the OAuth server would
// issue for the scopes the app requests when a member connects a group
// (GROUP_SCOPE in typescript/apps/app/src/server/oauth.ts).
func TestServer_GroupSessionReads(t *testing.T) {
	ctx := t.Context()
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		ctx,
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	_, err = groups.CreateMembership(ctx, group, admin, []string{atgrp.AdminRole})
	require.NoError(t, err)
	// The policy the app gives a group's spaces: members read, in their own
	// name.
	docs, err := groups.CreateSpace(ctx, group, docsTp, "notes", spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.MemberRole, Read: true}},
	})
	require.NoError(t, err)
	_, _, err = ts.SpaceStore.PutRecord(ctx, docs, group, "network.habitat.docs.doc", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"title": "Notes"}))
	require.NoError(t, err)

	requested := []string{
		"atproto",
		"space:*?authority=*&action=read",
		"space:network.habitat.docs?authority=*&collection=*" +
			"&action=create&action=update&action=delete" +
			"&manage=create&manage=update&manage=delete",
	}
	// connectedBy is the session the group gets when authorizer connects it.
	connectedBy := func(t *testing.T, authorizer syntax.DID) authn.GroupSession {
		t.Helper()
		granted, err := groups.AuthorizeGroupScopes(ctx, group, authorizer, requested)
		require.NoError(t, err)
		return authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(granted, group),
		}
	}
	read := func(t *testing.T, h http.HandlerFunc, params url.Values) (int, string) {
		t.Helper()
		params.Set("space", docs.String())
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/?"+params.Encode(), http.NoBody))
		var body atclient.ErrorBody
		if w.Code != http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		}
		return w.Code, body.Name
	}
	record := url.Values{
		"repo": {group.String()}, "collection": {"network.habitat.docs.doc"}, "rkey": {"k1"},
	}
	blob := url.Values{
		"repo": {group.String()},
		"cid":  {"bafkreigh2akiscaildcqabsyg3dfr6chu3fgpregiymsck7e7aqa4s52zy"},
	}
	// reads reports whether the caller got past authorization on the two
	// read methods the app calls with a group's session, and checks that a
	// refused one is answered refusal.
	reads := func(t *testing.T, status int, refusal string) bool {
		t.Helper()
		recordCode, recordErr := read(t, ts.Handler(spacehandler.GetRecord), record)
		blobCode, blobErr := read(t, ts.Handler(spacehandler.GetBlob), blob)
		if recordCode == http.StatusOK {
			require.Equal(t, http.StatusBadRequest, blobCode)
			require.Equal(t, "BlobNotFound", blobErr)
			return true
		}
		require.Equal(t, status, recordCode)
		require.Equal(t, refusal, recordErr)
		require.Equal(t, status, blobCode)
		require.Equal(t, refusal, blobErr)
		return false
	}

	session.Caller = connectedBy(t, owner)
	require.True(t, reads(t, 0, ""), "connected by an administrator")
	code, _ := read(t, ts.Handler(spacehandler.GetSpace), url.Values{})
	require.Equal(t, http.StatusOK, code)

	// A member whose roles grant the group's account nothing gets a session
	// that reads nothing, though they read the space in their own name.
	session.Caller = connectedBy(t, plain)
	require.False(
		t, reads(t, http.StatusForbidden, "NotAuthorized"), "connected by a member",
	)
	session.Caller = authn.Account{DID: plain}
	require.True(t, reads(t, 0, ""), "a member's own session")

	// A token issued to an administrator is narrowed to their roles now.
	stale := connectedBy(t, owner)
	require.NoError(t, groups.Leave(ctx, group, owner))
	session.Caller = stale
	require.False(
		t, reads(t, http.StatusForbidden, "NotAuthorized"),
		"connected by an administrator who left",
	)

	// The group's account never reads without a member behind it.
	session.Caller = authn.Account{DID: group}
	require.False(
		t, reads(t, http.StatusBadRequest, "SpaceNotFound"), "the group's bare account",
	)
}

// TestServer_GroupSessionDelegationToken checks a delegation token is signed
// as a group only for a session whose authorizer may read the space now.
func TestServer_GroupSessionDelegationToken(t *testing.T) {
	ctx := t.Context()
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		ctx,
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	// The token is signed without looking the space up, as for a space
	// hosted elsewhere, so this one is never created.
	notes := habitat_syntax.ConstructSpaceURI(group, docsTp, "notes")

	requested := []string{"atproto", "space:*?authority=*&action=read"}
	connectedBy := func(t *testing.T, authorizer syntax.DID) authn.GroupSession {
		t.Helper()
		granted, err := groups.AuthorizeGroupScopes(ctx, group, authorizer, requested)
		require.NoError(t, err)
		return authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(granted, group),
		}
	}
	token := func(t *testing.T) (int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		spacehandler.GetDelegationToken(ts.Services, w, httptest.NewRequest(
			http.MethodGet, "/?"+url.Values{"space": {notes.String()}}.Encode(), http.NoBody,
		))
		return w.Code, w.Body.String()
	}

	session.Caller = connectedBy(t, owner)
	code, body := token(t)
	require.Equal(t, http.StatusOK, code, body)

	t.Run("a member whose roles do not read the space", func(t *testing.T) {
		session.Caller = connectedBy(t, plain)
		code, body := token(t)
		require.Equal(t, http.StatusForbidden, code, body)
		require.Contains(t, body, "NotAuthorized")
	})

	t.Run("an authorizer who left the group", func(t *testing.T) {
		left := connectedBy(t, owner)
		left.Authorizer = plain
		require.NoError(t, groups.Leave(ctx, group, plain))
		session.Caller = left
		code, body := token(t)
		require.Equal(t, http.StatusForbidden, code, body)
	})

	t.Run("the group's bare account", func(t *testing.T) {
		session.Caller = authn.Account{DID: group}
		code, body := token(t)
		require.Equal(t, http.StatusBadRequest, code, body)
	})

	t.Run("no credential", func(t *testing.T) {
		session.Err = authn.ErrNoCredential
		code, _ := token(t)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

// TestServer_GroupSessionSnapshot checks the group's stream, which the app
// follows with the group's session: it carries what the member who
// authorized the session may read now, and is refused once they have left.
func TestServer_GroupSessionSnapshot(t *testing.T) {
	ctx := t.Context()
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		ctx,
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	// Admins alone read the board through the group's session. The notes
	// grant that to members too: Read alone would let them read only in
	// their own name.
	space := func(skey habitat_syntax.SpaceKey, role string) habitat_syntax.SpaceURI {
		uri, err := groups.CreateSpace(ctx, group, docsTp, skey, spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{{
				Role: role, Read: true,
				Permissions: []string{"space:" + docsTp.String() + "?action=read"},
			}},
		})
		require.NoError(t, err)
		return uri
	}
	const collection = syntax.NSID("network.habitat.docs.doc")
	for rkey, in := range map[syntax.RecordKey]habitat_syntax.SpaceURI{
		"board": space("board", atgrp.AdminRole),
		"notes": space("notes", atgrp.MemberRole),
	} {
		_, _, err = ts.SpaceStore.PutRecord(ctx, in, group, collection, rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{"title": rkey}))
		require.NoError(t, err)
	}

	requested := []string{"atproto", "space:*?authority=*&action=read"}
	connectedBy := func(t *testing.T, authorizer syntax.DID) authn.GroupSession {
		t.Helper()
		granted, err := groups.AuthorizeGroupScopes(ctx, group, authorizer, requested)
		require.NoError(t, err)
		return authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(granted, group),
		}
	}
	// snapshot returns the record keys of the group's snapshot.
	snapshot := func(t *testing.T) (int, []string) {
		t.Helper()
		w := httptest.NewRecorder()
		spacehandler.GetSnapshot(ts.Services, w, httptest.NewRequest(
			http.MethodGet,
			"/?"+url.Values{"collections": {collection.String()}}.Encode(),
			http.NoBody,
		))
		var out struct {
			Events []struct {
				Rkey string `json:"rkey"`
			} `json:"events"`
		}
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		rkeys := make([]string, len(out.Events))
		for i, event := range out.Events {
			rkeys[i] = event.Rkey
		}
		return w.Code, rkeys
	}

	session.Caller = connectedBy(t, owner)
	code, rkeys := snapshot(t)
	require.Equal(t, http.StatusOK, code)
	require.ElementsMatch(t, []string{"board", "notes"}, rkeys)

	t.Run("a member's session carries only what the member reads", func(t *testing.T) {
		byPlain := connectedBy(t, owner)
		byPlain.Authorizer = plain
		session.Caller = byPlain
		code, rkeys := snapshot(t)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"notes"}, rkeys)
	})

	t.Run("refused once the authorizer has left", func(t *testing.T) {
		left := connectedBy(t, owner)
		left.Authorizer = plain
		require.NoError(t, groups.Leave(ctx, group, plain))
		session.Caller = left
		code, _ := snapshot(t)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("refused for the group's bare account", func(t *testing.T) {
		session.Caller = authn.Account{
			DID: group, Scopes: scope.Granted(requested, group),
		}
		code, _ := snapshot(t)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

// TestServer_GroupSessionManagesMemberspace checks the lifecycle and member
// methods on a group's space that is not under a group policy, such as an
// invite inbox. The space's policy admits the group as its authority, so
// only the session's scopes and its authorizer's roles stand in the way.
func TestServer_GroupSessionManagesMemberspace(t *testing.T) {
	ctx := t.Context()
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		ctx,
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	inbox, err := ts.SpaceStore.CreateSpace(
		ctx, group, "com.example.inbox", "self", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	manage := []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}
	readOnly := []string{"space:*?collection=*"}
	as := func(authorizer syntax.DID, scopes []string) {
		session.Caller = authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(scopes, group),
		}
	}
	post := func(h http.HandlerFunc, in any) int {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
		return w.Code
	}
	get := func(h http.HandlerFunc) int {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(
			http.MethodGet, "/?"+url.Values{"space": {inbox.String()}}.Encode(), http.NoBody,
		))
		return w.Code
	}
	// Each method, in an order that leaves the space for the next.
	methods := []struct {
		name string
		call func() int
	}{
		{"putMembers", func() int {
			return post(ts.Handler(spacehandler.PutMembers), map[string]any{
				"space":   inbox.String(),
				"members": []any{map[string]any{"did": alice.String(), "read": true}},
			})
		}},
		{"listMembers", func() int { return get(ts.Handler(spacehandler.ListMembers)) }},
		{"removeMembers", func() int {
			return post(ts.Handler(spacehandler.RemoveMembers), map[string]any{
				"space": inbox.String(), "dids": []string{alice.String()},
			})
		}},
		{"removeWriter", func() int {
			return post(ts.Handler(spacehandler.RemoveWriter), map[string]any{
				"space": inbox.String(), "repo": alice.String(),
			})
		}},
		{"exportSpaceMeta", func() int { return get(ts.Handler(spacehandler.ExportSpaceMeta)) }},
		{"updateSpace", func() int {
			return post(ts.Handler(spacehandler.UpdateSpace), map[string]any{
				"space": inbox.String(),
				"policy": map[string]any{
					"$type": "com.atproto.memberspace.policy", "publicRead": true,
				},
			})
		}},
		{"deleteSpace", func() int {
			return post(
				ts.Handler(spacehandler.DeleteSpace),
				map[string]any{"space": inbox.String()},
			)
		}},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			as(plain, manage)
			require.Equal(
				t, http.StatusForbidden, method.call(), "the member's roles do not manage spaces",
			)
			as(owner, readOnly)
			require.Equal(t, http.StatusForbidden, method.call(), "the token does not manage")
			session.Caller = authn.Account{DID: group}
			require.Equal(t, http.StatusBadRequest, method.call(), "the group's bare account")
			as(owner, manage)
			require.Equal(t, http.StatusOK, method.call(), "an admin's session that manages")
		})
	}
}
