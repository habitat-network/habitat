package relationship_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A group session refused a relationship method in its group's space is told
// so, the same for a space that exists and one that never did.
func TestServerGroupSessionRefusedRelations(t *testing.T) {
	ctx := t.Context()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	group := syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", org))
	handlers_testutil.AdmitToGroup(t, ts, group.String(), bob)
	as := func(authorizer syntax.DID, scopes ...string) {
		caller.Caller = authn.GroupSession{
			Group: group, Authorizer: authorizer, Scopes: scope.Granted(scopes, group),
		}
	}
	const read = "space:*?action=read"
	const update = "space:*?collection=*&action=read&manage=update"
	const everything = "space:*?collection=*&manage=create&manage=update&manage=delete"

	relationSpace := func(authority syntax.DID, skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
		uri, err := ts.SpaceStore.CreateSpace(
			ctx, authority, docsTp, skey, spaces.Policy{Type: spaces.PolicyRelationSpace},
		)
		require.NoError(t, err)
		return uri
	}
	held := relationSpace(group, "held")
	foreign := relationSpace(alice, "foreign")
	missing := habitat_syntax.ConstructSpaceURI(group, docsTp, "missing")
	readers := relationSpace(group, "readers")

	post := func(h http.HandlerFunc, in map[string]any) *httptest.ResponseRecorder {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
		return w
	}
	setUserTo := func(space habitat_syntax.SpaceURI, access ...string) *httptest.ResponseRecorder {
		return post(ts.Handler(relationshiphandler.SetUserRelation), map[string]any{
			"space": space.String(), "subject": alice, "access": access,
		})
	}
	remove := func(uri string) *httptest.ResponseRecorder {
		return post(ts.Handler(relationshiphandler.DeleteRelation), map[string]any{"uri": uri})
	}
	nameOf := func(t *testing.T, w *httptest.ResponseRecorder) string {
		t.Helper()
		var body atclient.ErrorBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
		return body.Name
	}

	for name, call := range map[string]func(habitat_syntax.SpaceURI) *httptest.ResponseRecorder{
		"listRelations": func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			ts.Handler(relationshiphandler.ListRelations)(w, httptest.NewRequest(
				http.MethodGet, "/?"+url.Values{"space": {space.String()}}.Encode(), http.NoBody,
			))
			return w
		},
		"setUserRelation": func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
			return setUserTo(space, "read")
		},
		"setSpaceRelation": func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
			return post(ts.Handler(relationshiphandler.SetSpaceRelation), map[string]any{
				"space": space.String(), "subject": readers.String(),
				"subjectAccess": "read", "access": []string{"read"},
			})
		},
		"deleteRelation": func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
			return remove(habitat_syntax.ConstructSpaceRecordURI(
				space, space.SpaceAuthority(), habitat_syntax.UserRelationCollection, "gone",
			).AtSpace().String())
		},
	} {
		t.Run(name, func(t *testing.T) {
			for why, refuse := range map[string]func(){
				"the authorizer lacks the role": func() { as(bob, everything) },
				"the authorizer never joined":   func() { as("did:plc:stranger", everything) },
				"the token lacks the scope":     func() { as(org, "atproto") },
			} {
				refuse()
				got, want := call(held), call(missing)
				require.Equal(t, http.StatusForbidden, got.Code, why)
				require.Equal(t, "NotAuthorized", nameOf(t, got), why)
				require.Equal(t, want.Code, got.Code, why)
				require.Equal(t, want.Body.String(), got.Body.String(), why)
				require.Equal(t, want.Header(), got.Header(), why)

				other := call(foreign)
				require.Equal(t, http.StatusBadRequest, other.Code, why)
				require.JSONEq(t, `{"error":"SpaceNotFound"}`, other.Body.String(), why)
			}

			as(org, everything)
			gone := call(missing)
			require.Equal(t, http.StatusBadRequest, gone.Code, "allowed, and there is no space")
			require.Equal(t, "SpaceNotFound", nameOf(t, gone))

			caller.Caller = authn.Account{DID: bob}
			account := call(held)
			require.Equal(t, http.StatusBadRequest, account.Code, "a member in their own name")
			require.JSONEq(t, `{"error":"SpaceNotFound"}`, account.Body.String())
		})
	}

	t.Run("ownership without manage:delete", func(t *testing.T) {
		as(org, everything)
		w := setUserTo(held, "read", "manage:delete")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var owned struct {
			Uri string `json:"uri"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &owned))

		as(org, read, update)
		for name, w := range map[string]*httptest.ResponseRecorder{
			"granting it":           setUserTo(held, "read", "manage:delete"),
			"changing an owner":     setUserTo(held, "read"),
			"removing the relation": remove(owned.Uri),
		} {
			require.Equal(t, http.StatusForbidden, w.Code, name)
			require.Equal(t, "NotAuthorized", nameOf(t, w), name)
		}
		require.True(t, holds(t, ts, held, alice, "owner"))
	})
}
