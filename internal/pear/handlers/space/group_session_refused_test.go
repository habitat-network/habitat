package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// former authorized a group's session and has since left the group.
const former = syntax.DID("did:plc:former")

// spaceCall is one method about one space, called for repo's records.
type spaceCall func(space habitat_syntax.SpaceURI, repo syntax.DID) *httptest.ResponseRecorder

// spaceCalls are the methods that ask the caller about a space it names,
// importSpaceMeta and createSpace aside, which make the space.
func (g *groupWrites) spaceCalls() map[string]spaceCall {
	get := func(h http.HandlerFunc, params url.Values) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/?"+params.Encode(), http.NoBody))
		return w
	}
	write := func(kind string) spaceCall {
		return func(space habitat_syntax.SpaceURI, repo syntax.DID) *httptest.ResponseRecorder {
			op := map[string]any{
				"$type":      "com.atproto.space.applyWrites#" + kind,
				"collection": noteColl, "rkey": "note",
			}
			if kind != "delete" {
				op["value"] = map[string]any{"$type": noteColl}
			}
			return g.post(g.ts.Handler(spacehandler.ApplyWrites), map[string]any{
				"space": space.String(), "repo": repo.String(), "writes": []any{op},
			})
		}
	}
	return map[string]spaceCall{
		"applyWrites create": write("create"),
		"applyWrites update": write("update"),
		"applyWrites delete": write("delete"),
		"putRecord": func(space habitat_syntax.SpaceURI, repo syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.PutRecord), map[string]any{
				"space": space.String(), "repo": repo.String(), "collection": noteColl,
				"rkey": "note", "record": map[string]any{"$type": noteColl},
			})
		},
		"deleteRecord": func(space habitat_syntax.SpaceURI, repo syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.DeleteRecord), map[string]any{
				"space": space.String(), "repo": repo.String(),
				"collection": noteColl, "rkey": "note",
			})
		},
		"deleteSpace": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.DeleteSpace), map[string]any{
				"space": space.String(),
			})
		},
		"updateSpace": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.UpdateSpace), map[string]any{
				"space":  space.String(),
				"policy": map[string]any{"$type": spaces.PolicyMemberSpace},
			})
		},
		"getSpace": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return get(g.ts.Handler(spacehandler.GetSpace), url.Values{"space": {space.String()}})
		},
		"listRecords": func(space habitat_syntax.SpaceURI, repo syntax.DID) *httptest.ResponseRecorder {
			return get(g.ts.Handler(spacehandler.ListRecords), url.Values{
				"space": {space.String()}, "repo": {repo.String()},
			})
		},
		"listMembers": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return get(
				g.ts.Handler(spacehandler.ListMembers), url.Values{"space": {space.String()}},
			)
		},
		"putMembers": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.PutMembers), map[string]any{
				"space":   space.String(),
				"members": []any{map[string]any{"did": alice, "read": true, "write": false}},
			})
		},
		"removeMembers": func(space habitat_syntax.SpaceURI, _ syntax.DID) *httptest.ResponseRecorder {
			return g.post(g.ts.Handler(spacehandler.RemoveMembers), map[string]any{
				"space": space.String(), "dids": []any{alice},
			})
		},
	}
}

// session makes the caller the group's session authorizer authorized with
// scopes in its token.
func (g *groupWrites) session(authorizer syntax.DID, scopes ...string) {
	g.caller.Caller = authn.GroupSession{
		Group: g.group, Authorizer: authorizer, Scopes: scope.Granted(scopes, g.group),
	}
}

func (g *groupWrites) memberspace(authority syntax.DID, skey string) habitat_syntax.SpaceURI {
	g.t.Helper()
	uri, err := g.ts.SpaceStore.CreateSpace(
		g.t.Context(), authority, docsTp, habitat_syntax.SpaceKey(skey),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(g.t, err)
	return uri
}

func errorName(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body atclient.ErrorBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	return body.Name
}

// A group session whose token or authorizer no longer allows an operation in
// one of its group's spaces is told so, and nothing about the space: the
// connectors read SpaceNotFound as "deleted, nothing to do".
func TestServerGroupSessionRefusedInItsOwnSpaces(t *testing.T) {
	g := newGroupWrites(t)
	ctx := t.Context()
	_, err := g.groups.CreateMembership(ctx, g.group, former, []string{atgrp.AdminRole})
	require.NoError(t, err)
	require.NoError(t, g.groups.Leave(ctx, g.group, former))

	missing := habitat_syntax.ConstructSpaceURI(g.group, docsTp, "missing")
	held := g.memberspace(g.group, "held")
	putNote(t, g.ts, held, g.group, "note")
	granted, err := g.groups.CreateSpace(ctx, g.group, docsTp, "granted", spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true, Write: true}},
	})
	require.NoError(t, err)
	deleted := g.memberspace(g.group, "deleted")
	require.NoError(t, g.ts.SpaceLifecycle.Delete(ctx, deleted))

	refused := map[string]func(){
		"the authorizer lost the role":  func() { g.session(g.plain, adminScopes...) },
		"the authorizer left the group": func() { g.session(former, adminScopes...) },
		"no authorizer":                 func() { g.session("", adminScopes...) },
		"the token lacks the scope":     func() { g.session(owner, "atproto") },
	}
	for name, call := range g.spaceCalls() {
		t.Run(name, func(t *testing.T) {
			for why, as := range refused {
				as()
				want := call(missing, g.group)
				require.Equal(t, http.StatusForbidden, want.Code, why)
				require.Equal(t, "NotAuthorized", errorName(t, want), why)
				for _, space := range []habitat_syntax.SpaceURI{held, granted, deleted} {
					got := call(space, g.group)
					require.Equal(t, want.Code, got.Code, "%s: %s", why, space)
					require.Equal(t, want.Body.String(), got.Body.String(), "%s: %s", why, space)
					require.Equal(t, want.Header(), got.Header(), "%s: %s", why, space)
				}
			}
			require.Equal(t, []string{noteColl.String() + "/note"}, g.held(held, g.group))

			g.asGroup(owner)
			for _, space := range []habitat_syntax.SpaceURI{missing, deleted} {
				w := call(space, g.group)
				require.Equal(t, http.StatusBadRequest, w.Code, "allowed, but gone: %s", space)
				require.Equal(t, "SpaceNotFound", errorName(t, w))
			}
		})
	}
}

// Only a group session asking about its own group's space is told it is
// refused: everyone else is still told the space is not there.
func TestServerOtherRefusedCallersAreToldTheSpaceIsNotThere(t *testing.T) {
	g := newGroupWrites(t)
	own := g.memberspace(g.group, "own")
	foreign := g.memberspace(alice, "foreign")

	type refusal struct {
		as    func()
		space habitat_syntax.SpaceURI
		repo  syntax.DID
	}
	for who, tc := range map[string]refusal{
		"a group session in another authority's space": {
			as: func() { g.asGroup(g.plain) }, space: foreign, repo: g.group,
		},
		"the group's bare account": {
			as: func() { g.asAccount(g.group) }, space: own, repo: g.group,
		},
	} {
		for name, call := range g.spaceCalls() {
			t.Run(who+"/"+name, func(t *testing.T) {
				tc.as()
				w := call(tc.space, tc.repo)
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.JSONEq(t, `{"error":"SpaceNotFound"}`, w.Body.String())
			})
		}
	}
	t.Run("a member in their own name", func(t *testing.T) {
		g.asAccount(g.plain)
		w := g.spaceCalls()["listRecords"](own, g.plain)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.JSONEq(t, `{"error":"SpaceNotFound"}`, w.Body.String())
	})
}

// A role a space's own policy grants lets the session act there and nowhere
// else, so once that space is deleted the session is refused rather than
// told it is gone: saying so would tell every refused session which spaces
// exist.
func TestServerGroupSessionAllowedByASpacesOwnGrant(t *testing.T) {
	g := newGroupWrites(t)
	shared, err := g.groups.CreateSpace(t.Context(), g.group, docsTp, "shared", spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: atgrp.MemberRole, Read: true,
			Permissions: []string{"space:" + docsTp.String() + "?action=read"},
		}},
	})
	require.NoError(t, err)
	missing := habitat_syntax.ConstructSpaceURI(g.group, docsTp, "missing")
	calls := g.spaceCalls()

	g.asGroup(g.plain)
	require.Equal(t, http.StatusOK, calls["listRecords"](shared, g.group).Code)
	// What the grant does not cover is refused as in a space never made.
	for _, name := range []string{
		"applyWrites create", "applyWrites delete", "deleteRecord", "deleteSpace", "listMembers",
	} {
		got, want := calls[name](shared, g.group), calls[name](missing, g.group)
		require.Equal(t, http.StatusForbidden, got.Code, name)
		require.Equal(t, want.Body.String(), got.Body.String(), name)
	}

	g.asGroup(owner)
	require.Equal(t, http.StatusOK, calls["deleteSpace"](shared, g.group).Code)
	g.asGroup(g.plain)
	require.Equal(t, "NotAuthorized", errorName(t, calls["listRecords"](shared, g.group)))
}

// importSpaceMeta asks a different question of a space that exists (replace
// it) than of one that does not (create it); a refused session must not be
// able to tell which it was asked.
func TestServerGroupSessionRefusedImportHidesTheSpace(t *testing.T) {
	g := newGroupWrites(t)
	held := g.memberspace(g.group, "held")
	missing := habitat_syntax.ConstructSpaceURI(g.group, docsTp, "missing")
	importMeta := func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		archive, err := spaces.WriteSpaceMetaStar(spaces.SpaceMeta{
			Space: space, Policy: spaces.Policy{Type: spaces.PolicyMemberSpace},
		})
		require.NoError(t, err)
		return postStar(g.ts.Handler(spacehandler.ImportSpaceMeta), archive)
	}

	g.asGroup(g.plain)
	got, want := importMeta(held), importMeta(missing)
	require.Equal(t, http.StatusForbidden, got.Code, got.Body.String())
	require.Equal(t, "NotAuthorized", errorName(t, got))
	require.Equal(t, want.Code, got.Code)
	require.Equal(t, want.Body.String(), got.Body.String())
}
