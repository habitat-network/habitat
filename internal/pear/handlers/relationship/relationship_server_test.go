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
			habitat_syntax.SpaceKey(skey), spaces.Policy{Type: spaces.PolicyMemberSpace},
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
					Subject: alice.String(), Relation: "reader", Space: space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Uri)

			allowed, err := ts.PermStore.CheckUserHasSpaceRole(
				t.Context(), alice, space, habitat_syntax.SpaceRoleReader,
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
					Subject: alice.String(), Relation: "reader", Space: "not-a-space",
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})

		t.Run("rejects an invalid relation", func(t *testing.T) {
			space := newSpace(t, docsTp, "sur-invalid")
			var out struct{}
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetUserRelation),
				habitat.NetworkHabitatRelationshipSetUserRelationInput{
					Subject: alice.String(), Relation: "bogus", Space: space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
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
					Subject:     group.String(),
					SubjectRole: "reader",
					Relation:    "writer",
					Space:       space.String(),
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)
			require.NotEmpty(t, out.Uri)

			allowed, err := ts.PermStore.CheckSpaceRelationHasSpaceRole(
				t.Context(),
				group, habitat_syntax.SpaceRoleReader,
				space, habitat_syntax.SpaceRoleWriter,
			)
			require.NoError(t, err)
			require.True(t, allowed)
		})

		t.Run("rejects an invalid subject role", func(t *testing.T) {
			group := newSpace(t, groupTp, "ssr-badteam")
			space := newSpace(t, docsTp, "ssr-baddoc")
			var out struct{}
			code := client.Procedure(
				ts.Handler(relationshiphandler.SetSpaceRelation),
				habitat.NetworkHabitatRelationshipSetSpaceRelationInput{
					Subject:     group.String(),
					SubjectRole: "bogus",
					Relation:    "writer",
					Space:       space.String(),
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
		_, err := ts.PermStore.SetUserRelation(
			t.Context(),
			alice,
			space,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)
		_, err = ts.PermStore.SetUserRelation(
			t.Context(),
			bob,
			space,
			habitat_syntax.SpaceRoleWriter,
		)
		require.NoError(t, err)
		_, err = ts.PermStore.SetSpaceRoleRelation(
			t.Context(),
			group, habitat_syntax.SpaceRoleReader,
			space, habitat_syntax.SpaceRoleReader,
		)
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
				url.Values{"space": {space.String()}, "relation": {"writer"}},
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
		_, err := ts.PermStore.SetUserRelation(
			t.Context(),
			alice,
			space,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)

		t.Run("allows a granted reader", func(t *testing.T) {
			var out habitat.NetworkHabitatRelationshipCheckUserRelationOutput
			code := client.Query(
				ts.Handler(relationshiphandler.CheckUserRelation),
				url.Values{
					"space":    {space.String()},
					"subject":  {alice.String()},
					"relation": {"reader"},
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
					"space":    {space.String()},
					"subject":  {alice.String()},
					"relation": {"bogus"},
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})
	})

	t.Run("check space relation", func(t *testing.T) {
		group := newSpace(t, groupTp, "csr-team")
		space := newSpace(t, docsTp, "csr-doc")
		_, err := ts.PermStore.SetSpaceRoleRelation(
			t.Context(),
			group, habitat_syntax.SpaceRoleReader,
			space, habitat_syntax.SpaceRoleWriter,
		)
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipCheckSpaceRelationOutput
		code := client.Query(
			ts.Handler(relationshiphandler.CheckSpaceRelation),
			url.Values{
				"space": {space.String()}, "subject": {group.String()},
				"subjectRole": {"reader"}, "relation": {"writer"},
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.True(t, out.Allowed)
	})

	t.Run("resolve relations", func(t *testing.T) {
		space := newSpace(t, docsTp, "rr-doc")
		_, err := ts.PermStore.SetUserRelation(
			t.Context(),
			alice,
			space,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipResolveRelationsOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ResolveRelations),
			url.Values{"space": {space.String()}, "relation": {"reader"}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, out.Dids, alice.String())
	})

	t.Run("resolve spaces", func(t *testing.T) {
		source := newSpace(t, docsTp, "lis-source")
		mid := newSpace(t, docsTp, "lis-mid")
		leaf := newSpace(t, docsTp, "lis-leaf")
		_, err := ts.PermStore.SetUserRelation(
			t.Context(), alice, source, habitat_syntax.SpaceRoleReader)
		require.NoError(t, err)
		_, err = ts.PermStore.SetSpaceRoleRelation(
			t.Context(),
			source,
			habitat_syntax.SpaceRoleReader,
			mid,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)
		_, err = ts.PermStore.SetSpaceRoleRelation(
			t.Context(), mid, habitat_syntax.SpaceRoleReader, leaf, habitat_syntax.SpaceRoleReader)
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
		_, err := ts.PermStore.SetUserRelation(
			t.Context(),
			alice,
			space,
			habitat_syntax.SpaceRoleReader,
		)
		require.NoError(t, err)

		var out habitat.NetworkHabitatRelationshipListRelatedSpacesOutput
		code := client.Query(
			ts.Handler(relationshiphandler.ListRelatedSpaces),
			url.Values{"did": {alice.String()}, "relation": {"reader"}},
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
	space := handlers_testutil.NewSpace(t, ts, docsTp, "lrsb-doc")
	_, err := ts.PermStore.SetUserRelation(t.Context(), bob, space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)

	var out habitat.NetworkHabitatRelationshipListRelatedSpacesOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		ts.Handler(relationshiphandler.ListRelatedSpaces),
		url.Values{"did": {bob.String()}, "relation": {"reader"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, out.Spaces, space.AtSpace().String())
}

func TestServer_Unauthenticated(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, org)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "unauth-doc")
	failTS := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
		authn.ValidatorMethodOAuth, &authntest.Verifier{Err: authn.ErrNoCredential},
	))

	var out struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		failTS.Handler(relationshiphandler.CheckUserRelation),
		url.Values{"space": {space.String()}, "subject": {alice.String()}, "relation": {"reader"}},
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
		space := handlers_testutil.NewSpace(t, ts, docsTp, "awc-org")
		makeManager(t, ts, space, alice)

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: org.String(), Relation: "reader", Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
		require.True(t, holds(t, ts, space, org, habitat_syntax.SpaceRoleOwner))
	})
	t.Run("caller is not space owner but role is", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, alice)
		space := handlers_testutil.NewSpace(t, ts, docsTp, "awc-role")
		makeManager(t, ts, space, alice)

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Relation: "owner", Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
	t.Run("caller is space owner but subject isn't", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, org)
		space := handlers_testutil.NewSpace(t, ts, docsTp, "awc-subject")

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Relation: "owner", Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})
	t.Run("caller and subject are space owner", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, org)
		space := handlers_testutil.NewSpace(t, ts, docsTp, "awc-owner")

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: org.String(), Relation: "reader", Space: space.String(),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})
	t.Run("caller and subject are not space owner", func(t *testing.T) {
		ts := handlers_testutil.NewOAuthServer(t, alice)
		space := handlers_testutil.NewSpace(t, ts, docsTp, "awc-nonowner")
		makeManager(t, ts, space, alice)

		var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(relationshiphandler.SetUserRelation),
			habitat.NetworkHabitatRelationshipSetUserRelationInput{
				Subject: alice.String(), Relation: "reader", Space: space.String(),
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
	_, err := ts.PermStore.SetUserRelation(
		t.Context(), did, space, habitat_syntax.SpaceRoleManager,
	)
	require.NoError(t, err)
}

func holds(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	role habitat_syntax.SpaceRole,
) bool {
	t.Helper()
	ok, err := ts.PermStore.CheckUserHasSpaceRole(t.Context(), did, space, role)
	require.NoError(t, err)
	return ok
}

// The relationship methods answer the caller's own roles: nobody reads or
// changes the roles of a space they hold nothing on.
func TestServer_RelationshipMethodsNeedTheCallersRole(t *testing.T) {
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	as := func(did syntax.DID) { caller.Caller = authn.Account{DID: did} }
	space := handlers_testutil.NewSpace(t, ts, docsTp, "roles")
	_, err := ts.PermStore.SetUserRelation(
		t.Context(), alice, space, habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)
	client := httpx_testutil.NewTestXRPCClient(t)
	query := url.Values{
		"space": {space.String()}, "subject": {alice.String()}, "relation": {"reader"},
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
				Subject: subject.String(), Relation: relation, Space: space.String(),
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
	require.False(t, holds(t, ts, space, alice, habitat_syntax.SpaceRoleManager))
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
	space := handlers_testutil.NewSpace(t, ts, docsTp, "owners")
	team := handlers_testutil.NewSpace(t, ts, groupTp, "owners-team")
	makeManager(t, ts, space, alice)
	ownerRelation, err := ts.PermStore.SetUserRelation(
		t.Context(), bob, space, habitat_syntax.SpaceRoleOwner,
	)
	require.NoError(t, err)
	teamOwns, err := ts.PermStore.SetSpaceRoleRelation(
		t.Context(), team, habitat_syntax.SpaceRoleReader, space, habitat_syntax.SpaceRoleOwner,
	)
	require.NoError(t, err)
	writerRelation, err := ts.PermStore.SetUserRelation(
		t.Context(), "did:plc:writer", space, habitat_syntax.SpaceRoleWriter,
	)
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
	require.True(t, holds(t, ts, space, bob, habitat_syntax.SpaceRoleOwner))
	require.Equal(t, http.StatusOK, remove(writerRelation), "a manager removing a writer")
	require.False(t, holds(t, ts, space, "did:plc:writer", habitat_syntax.SpaceRoleWriter))

	as(org)
	require.Equal(t, http.StatusOK, remove(ownerRelation), "an owner removing an owner")
	require.Equal(t, http.StatusOK, remove(teamOwns))
	require.False(t, holds(t, ts, space, bob, habitat_syntax.SpaceRoleOwner))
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
	space := handlers_testutil.NewSpace(t, ts, docsTp, "proxied")
	var out habitat.NetworkHabitatRelationshipSetUserRelationOutput
	require.Equal(t, http.StatusOK, httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(relationshiphandler.SetUserRelation),
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Subject: alice.String(), Relation: "manager", Space: space.String(),
		},
		&out,
	))
	require.True(t, holds(t, ts, space, alice, habitat_syntax.SpaceRoleManager))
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
	space := handlers_testutil.NewSpace(t, ts, docsTp, "synced")
	other := handlers_testutil.NewSpace(t, ts, docsTp, "unsynced")
	_, err := ts.PermStore.SetUserRelation(
		t.Context(), alice, space, habitat_syntax.SpaceRoleReader,
	)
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
		url.Values{"space": {space.String()}, "subject": {alice.String()}, "relation": {"reader"}},
		&out,
	))
	require.Equal(t, http.StatusUnauthorized, client.Procedure(
		ts.Handler(relationshiphandler.SetUserRelation),
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Subject: alice.String(), Relation: "manager", Space: space.String(),
		},
		&out,
	))
}
