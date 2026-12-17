package relationship_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_Relationship covers the network.habitat.relationship.* endpoints
// with a single shared TestServer (caller = org, the space owner), giving each
// subtest its own distinctly-keyed space so they don't interfere on the shared
// store.
func TestServer_Relationship(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	client := httpx_testutil.NewTestXRPCClient(t)

	// newSpace creates a space owned by org with a distinct key per subtest.
	newSpace := func(t *testing.T, spaceType syntax.NSID, skey string) habitat_syntax.SpaceURI {
		t.Helper()
		uri, err := ts.SpaceStore.CreateSpace(
			t.Context(),
			org,
			spaceType,
			habitat_syntax.SpaceKey(skey), spaces.Policy{Type: spaces.PolicyRelationSpace},
		)
		require.NoError(t, err)
		return uri
	}

	t.Run("set user relation", func(t *testing.T) {
		t.Run("creates a reader relation", func(t *testing.T) {
			space := newSpace(t, docsTp, "sur-reader")
			var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetUserRelation),
				habitat.NetworkHabitatRelationshipSetUserRelationInput{
					Subject: alice.String(), Access: roleAccess("reader"), Space: space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Uri)

			allowed, err := ts.AccessQueries.Check(
				t.Context(),
				alice,
				habitat_syntax.AccessRead,
				space,
			)
			require.NoError(t, err)
			require.True(t, allowed)
		})

		t.Run("rejects a malformed body", func(t *testing.T) {
			// A malformed JSON body can't go through TestXRPCClient, which
			// marshals its input and would fail before the request is sent.
			req := httptest.NewRequest(
				http.MethodPost,
				"/xrpc/network.habitat.relationship.setUserRelation",
				strings.NewReader("{not json"),
			)
			w := httptest.NewRecorder()
			relationshiphandler.SetUserRelation(ts.Services, w, req)
			require.Equal(t, http.StatusBadRequest, w.Code)
		})

		t.Run("rejects an invalid space", func(t *testing.T) {
			var out struct{}
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetUserRelation),
				habitat.NetworkHabitatRelationshipSetUserRelationInput{
					Subject: alice.String(), Access: roleAccess("reader"), Space: "not-a-space",
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})

		t.Run("rejects unknown, duplicate or missing access", func(t *testing.T) {
			space := newSpace(t, docsTp, "sur-invalid")
			for name, access := range map[string][]string{
				"unknown":   {"bogus"},
				"a role":    {"reader"},
				"duplicate": {"read", "read"},
				"missing":   nil,
			} {
				var out struct{ Error string }
				code := client.Procedure(
					ts.Handler(relationshiphandler.SetUserRelation),
					habitat.NetworkHabitatRelationshipSetUserRelationInput{
						Subject: alice.String(), Access: access, Space: space.String(),
					},
					&out,
				)
				require.Equal(t, http.StatusBadRequest, code, name)
				require.Equal(t, "InvalidRequest", out.Error, name)
			}
		})
	})

	t.Run("set space relation", func(t *testing.T) {
		t.Run("creates a space relation", func(t *testing.T) {
			group := newSpace(t, groupTp, "ssr-team")
			space := newSpace(t, docsTp, "ssr-doc")
			var out habitat.NetworkHabitatRelationshipSetSpaceRelationOutput
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetSpaceRelation),
				habitat.NetworkHabitatRelationshipSetSpaceRelationInput{
					Subject:       group.String(),
					SubjectAccess: "read",
					Access:        roleAccess("writer"),
					Space:         space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Uri)

			allowed, err := ts.AccessQueries.CheckSpace(
				t.Context(), group, habitat_syntax.AccessRead, habitat_syntax.AccessCreate, space,
			)
			require.NoError(t, err)
			require.True(t, allowed)
		})

		t.Run("rejects an invalid subject access", func(t *testing.T) {
			group := newSpace(t, groupTp, "ssr-badteam")
			space := newSpace(t, docsTp, "ssr-baddoc")
			var out struct{}
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetSpaceRelation),
				habitat.NetworkHabitatRelationshipSetSpaceRelationInput{
					Subject:       group.String(),
					SubjectAccess: "bogus",
					Access:        roleAccess("writer"),
					Space:         space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})
	})

	t.Run("delete relation", func(t *testing.T) {
		t.Run("rejects a bad uri", func(t *testing.T) {
			var out struct{}
			code := client.Procedure(
				ts.Handler(relationshiphandler.DeleteRelation),
				habitat.NetworkHabitatRelationshipDeleteRelationInput{Uri: "not-a-uri"},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})
	})

	t.Run("list relations", func(t *testing.T) {
		group := newSpace(t, groupTp, "lr-team")
		space := newSpace(t, docsTp, "lr-doc")
		_, err := setUser(t, ts, space, alice, "reader")
		require.NoError(t, err)
		_, err = setUser(t, ts, space, bob, "writer")
		require.NoError(t, err)
		_, err = setSpace(t, ts, space, "reader", group, "reader")
		require.NoError(t, err)

		t.Run("lists all relations", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipListRelationsOutput
			code := client.Query(
				ts.Handler(relationshiphandler.ListRelations),
				url.Values{"space": {space.String()}},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.Len(t, out.Relations, 3)
		})

		t.Run("filters by subjectType", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipListRelationsOutput
			code := client.Query(
				ts.Handler(relationshiphandler.ListRelations),
				url.Values{"space": {space.String()}, "subjectType": {"user"}},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.Len(t, out.Relations, 2)
		})

		t.Run("filters by relation", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipListRelationsOutput
			code := client.Query(
				ts.Handler(relationshiphandler.ListRelations),
				url.Values{"space": {space.String()}, "access": {"create"}},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.Len(t, out.Relations, 1)
		})

		t.Run("filters by subjectDid", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipListRelationsOutput
			code := client.Query(
				ts.Handler(relationshiphandler.ListRelations),
				url.Values{"space": {space.String()}, "subjectDid": {alice.String()}},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.Len(t, out.Relations, 1)
		})

		t.Run("rejects an invalid subjectType", func(t *testing.T) {
			var out struct{}
			code := client.Query(
				ts.Handler(relationshiphandler.ListRelations),
				url.Values{"space": {space.String()}, "subjectType": {"clique"}},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})
	})

	t.Run("check user relation", func(t *testing.T) {
		space := newSpace(t, docsTp, "cur-doc")
		_, err := setUser(t, ts, space, alice, "reader")
		require.NoError(t, err)

		t.Run("allows a granted reader", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipCheckUserRelationOutput
			code := client.Query(
				ts.Handler(relationshiphandler.CheckUserRelation),
				url.Values{
					"space":   {space.String()},
					"subject": {alice.String()},
					"access":  {"read"},
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.True(t, out.Allowed)
		})

		t.Run("rejects an invalid relation", func(t *testing.T) {
			var out struct{}
			code := client.Query(
				ts.Handler(relationshiphandler.CheckUserRelation),
				url.Values{
					"space":   {space.String()},
					"subject": {alice.String()},
					"access":  {"bogus"},
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})
	})

	t.Run("check space relation", func(t *testing.T) {
		group := newSpace(t, groupTp, "csr-team")
		space := newSpace(t, docsTp, "csr-doc")
		_, err := setSpace(t, ts, space, "reader", group, "writer")
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipCheckSpaceRelationOutput
		code := client.Query(
			ts.Handler(relationshiphandler.CheckSpaceRelation),
			url.Values{
				"space": {space.String()}, "subject": {group.String()},
				"subjectAccess": {"read"}, "access": {"create"},
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.True(t, out.Allowed)
	})

	t.Run("resolve relations", func(t *testing.T) {
		space := newSpace(t, docsTp, "rr-doc")
		_, err := setUser(t, ts, space, alice, "reader")
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipResolveRelationsOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ResolveRelations),
			url.Values{"space": {space.String()}, "access": {"read"}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, out.Dids, alice.String())
	})

	t.Run("resolve spaces", func(t *testing.T) {
		source := newSpace(t, docsTp, "lis-source")
		mid := newSpace(t, docsTp, "lis-mid")
		leaf := newSpace(t, docsTp, "lis-leaf")
		_, err := setUser(t, ts, source, alice, "reader")
		require.NoError(t, err)
		_, err = setSpace(t, ts, mid, "reader", source, "reader")
		require.NoError(t, err)
		_, err = setSpace(t, ts, leaf, "reader", mid, "reader")
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipResolveSpacesOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ResolveSpaces),
			url.Values{"space": {source.String()}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.ElementsMatch(
			t,
			[]string{mid.AtSpace().String(), leaf.AtSpace().String()},
			out.Spaces,
		)
	})

	t.Run("list related spaces", func(t *testing.T) {
		space := newSpace(t, docsTp, "lrs-doc")
		_, err := setUser(t, ts, space, alice, "reader")
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipListRelatedSpacesOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ListRelatedSpaces),
			url.Values{"did": {alice.String()}, "access": {"read"}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, out.Spaces, space.AtSpace().String())
	})
}

// TestServer_ListRelatedSpaces_FiltersUnreadable uses bob as the caller, so it
// needs its own server.
func TestServer_ListRelatedSpaces_FiltersUnreadable(t *testing.T) {
	// bob can see his own access via the DID param but only spaces bob can read
	// are returned. bob is a reader of the space, so it is returned.
	ts := handlers_testutil.NewOAuthServer(t, bob)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "lrsb-doc")
	_, err := setUser(t, ts, space, bob, "reader")
	require.NoError(t, err)

	var out habitat.NetworkHabitatRelationshipListRelatedSpacesOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		ts.Handler(relationshiphandler.ListRelatedSpaces),
		url.Values{"did": {bob.String()}, "access": {"read"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, out.Spaces, space.AtSpace().String())
}

func TestServer_Unauthenticated(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "unauth-doc")
	failTS := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
		authn.ValidatorMethodOAuth, &authntest.Verifier{Err: authn.ErrNoCredential},
	))

	var out struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		failTS.Handler(relationshiphandler.CheckUserRelation),
		url.Values{"space": {space.String()}, "subject": {alice.String()}, "access": {"read"}},
		&out,
	)
	require.Equal(t, http.StatusUnauthorized, code)
}

// TestServer_SetUserRelation_authorizeCanWrite pins the authorization logic
// in authorizeCanWrite (previously exercised directly via the unexported
// helper) through the public SetUserRelation handler.
func TestServer_SetUserRelation_authorizeCanWrite(t *testing.T) {
	t.Run("caller is not space owner but subject is", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, alice)
		space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "awc-org")
		makeManager(t, ts, space, alice)

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: org.String(), Access: roleAccess("reader"), Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
		require.True(t, holds(t, ts, space, org, "owner"))
	})
	t.Run("caller is not space owner but role is", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, alice)
		space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "awc-role")
		makeManager(t, ts, space, alice)

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Access: roleAccess("owner"), Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
	t.Run("caller is space owner but subject isn't", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, org)
		space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "awc-subject")

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Access: roleAccess("owner"), Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})
	t.Run("caller and subject are space owner", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, org)
		space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "awc-owner")

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: org.String(), Access: roleAccess("reader"), Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})
	t.Run("caller and subject are not space owner", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, alice)
		space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "awc-nonowner")
		makeManager(t, ts, space, alice)

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Access: roleAccess("reader"), Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})
}

// makeManager gives did the manager role on space.
func makeManager(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) {
	t.Helper()
	_, err := setUser(t, ts, space, did, "manager")
	require.NoError(t, err)
}

// The tests name a few common access sets after the roles relations once
// held: roleGrants is what each grants, roleCheck the access only it and
// those above it grant.
var (
	roleGrants = map[string][]habitat_syntax.Access{
		"reader":  habitat_syntax.AllAccess[:1],
		"writer":  habitat_syntax.AllAccess[:4],
		"manager": habitat_syntax.AllAccess[:5],
		"owner":   habitat_syntax.AllAccess,
	}
	roleCheck = map[string]habitat_syntax.Access{
		"reader":  habitat_syntax.AccessRead,
		"writer":  habitat_syntax.AccessCreate,
		"manager": habitat_syntax.AccessManageUpdate,
		"owner":   habitat_syntax.AccessManageDelete,
	}
)

// roleAccess is roleGrants[role] as the relationship methods take it.
func roleAccess(role string) []string {
	names := make([]string, 0, len(roleGrants[role]))
	for _, a := range roleGrants[role] {
		names = append(names, string(a))
	}
	return names
}

func holds(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	role string,
) bool {
	t.Helper()
	a, ok := roleCheck[role]
	require.True(t, ok, role)
	held, err := ts.AccessQueries.Check(t.Context(), did, a, space)
	require.NoError(t, err)
	return held
}

// setUser relates did to space in role, as setUserRelation does.
func setUser(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	role string,
) (habitat_syntax.SpaceRecordURI, error) {
	t.Helper()
	access, ok := roleGrants[role]
	require.True(t, ok, role)
	return ts.Relations.SetUserRelation(t.Context(), space, did, access)
}

// setSpace relates the holders of holdersRole on subject to space in role, as
// setSpaceRelation does.
func setSpace(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	holdersRole string,
	subject habitat_syntax.SpaceURI,
	role string,
) (habitat_syntax.SpaceRecordURI, error) {
	t.Helper()
	subjectAccess, ok := roleCheck[holdersRole]
	require.True(t, ok, holdersRole)
	access, ok := roleGrants[role]
	require.True(t, ok, role)
	return ts.Relations.SetSpaceRelation(t.Context(), space, subject, subjectAccess, access)
}

// The relationship methods answer the caller's own roles: nobody reads or
// changes the roles of a space they hold nothing on.
func TestServer_RelationshipMethodsNeedTheCallersRole(t *testing.T) {
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	as := func(did syntax.DID) { caller.Caller = authn.Account{DID: did} }
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "roles")
	_, err := setUser(t, ts, space, alice, "reader")
	require.NoError(t, err)
	client := httpx_testutil.NewTestXRPCClient(t)
	query := url.Values{
		"space": {space.String()}, "subject": {alice.String()}, "access": {"read"},
	}
	check := func() int {
		var out habitat.NetworkHabitatRelationshipCheckUserRelationOutput
		return client.Query(ts.Handler(relationshiphandler.CheckUserRelation), query, &out)
	}
	set := func(subject syntax.DID, relation string) int {
		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		return client.Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: subject.String(), Access: roleAccess(relation), Space: space.String(),
			},
			&out,
		)
	}

	as(bob)
	require.Equal(t, http.StatusBadRequest, check(), "a stranger")
	require.Equal(t, http.StatusBadRequest, set(bob, "manager"))
	as(alice)
	require.Equal(t, http.StatusOK, check(), "a reader reads the roles")
	require.Equal(t, http.StatusBadRequest, set(alice, "manager"), "and changes none")
	require.False(t, holds(t, ts, space, alice, "manager"))
	as(org)
	require.Equal(t, http.StatusOK, set(bob, "writer"), "the owner")
}

// Removing a relation follows the rule for granting one: a manager changes
// the roles below ownership, and only an owner removes an owner.
func TestServer_DeleteRelationNeedsOwnerToRemoveAnOwner(t *testing.T) {
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	as := func(did syntax.DID) { caller.Caller = authn.Account{DID: did} }
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "owners")
	team := handlers_testutil.NewRelationSpace(t, ts, groupTp, "owners-team")
	makeManager(t, ts, space, alice)
	ownerRelation, err := setUser(t, ts, space, bob, "owner")
	require.NoError(t, err)
	teamOwns, err := setSpace(t, ts, space, "reader", team, "owner")
	require.NoError(t, err)
	writerRelation, err := setUser(t, ts, space, "did:plc:writer", "writer")
	require.NoError(t, err)
	remove := func(uri habitat_syntax.SpaceRecordURI) int {
		var out struct{}
		return httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.DeleteRelation),
			habitat.NetworkHabitatRelationshipDeleteRelationInput{Uri: uri.AtSpace().String()},
			&out,
		)
	}

	as("did:plc:stranger")
	require.Equal(t, http.StatusBadRequest, remove(writerRelation))
	as(alice)
	require.Equal(t, http.StatusBadRequest, remove(ownerRelation), "a manager removing an owner")
	require.Equal(t, http.StatusBadRequest, remove(teamOwns))
	require.True(t, holds(t, ts, space, bob, "owner"))
	require.Equal(t, http.StatusOK, remove(writerRelation), "a manager removing a writer")
	require.False(t, holds(t, ts, space, "did:plc:writer", "writer"))

	as(org)
	require.Equal(t, http.StatusOK, remove(ownerRelation), "an owner removing an owner")
	require.Equal(t, http.StatusOK, remove(teamOwns))
	require.False(t, holds(t, ts, space, bob, "owner"))
}

// The app shares a group's doc as the group through Atproto-Proxy, so the
// call arrives as service auth signed for the group's DID.
func TestServer_GroupSetsRelationsThroughTheProxy(t *testing.T) {
	ts := handlers_testutil.NewTestServer(
		t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, noCredential{}),
		handlers_testutil.WithVerifier(
			authn.ValidatorMethodServiceAuth, &authntest.Verifier{Caller: authn.Service{DID: org}},
		),
	)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "proxied")
	var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
	require.Equal(t, http.StatusOK, httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(relationshiphandler.SetUserRelation),
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Subject: alice.String(), Access: roleAccess("manager"), Space: space.String(),
		},
		&out,
	))
	require.True(t, holds(t, ts, space, alice, "manager"))
}

// noCredential is a verifier for a method the request does not use.
type noCredential struct{}

func (noCredential) CanHandle(*http.Request) bool { return false }

func (noCredential) Authenticate(*http.Request) (authn.Caller, error) {
	return nil, authn.ErrNoCredential
}

// A service syncing a space holds only its space credential, and reads the
// space's relations with it. It reads no other space's, and changes none.
func TestServer_ListRelationsWithASpaceCredential(t *testing.T) {
	cred := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, noCredential{}),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth, noCredential{}),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, cred),
	)
	space := handlers_testutil.NewRelationSpace(t, ts, docsTp, "synced")
	other := handlers_testutil.NewRelationSpace(t, ts, docsTp, "unsynced")
	_, err := setUser(t, ts, space, alice, "reader")
	require.NoError(t, err)
	cred.Caller = authn.SpaceCredential{Space: space}
	client := httpx_testutil.NewTestXRPCClient(t)
	list := func(of habitat_syntax.SpaceURI) (int, int) {
		var out habitat.NetworkHabitatRelationshipListRelationsOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ListRelations),
			url.Values{"space": {of.String()}},
			&out,
		)
		return code, len(out.Relations)
	}

	code, relations := list(space)
	require.Equal(t, http.StatusOK, code)
	require.NotZero(t, relations)
	code, _ = list(other)
	require.Equal(t, http.StatusUnauthorized, code)

	// The methods that take an account do not take the credential at all.
	var out struct{}
	require.Equal(t, http.StatusUnauthorized, client.Query(
		ts.Handler(relationshiphandler.CheckUserRelation),
		url.Values{"space": {space.String()}, "subject": {alice.String()}, "access": {"read"}},
		&out,
	))
	require.Equal(t, http.StatusUnauthorized, client.Procedure(
		ts.Handler(relationshiphandler.SetUserRelation),
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Subject: alice.String(), Access: roleAccess("manager"), Space: space.String(),
		},
		&out,
	))
}
