package relationship_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/groupactor"
	relationshiphandler "github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// An installed app that manages one relationspace may relate to it, and ask
// about, only spaces it may read: otherwise resolveRelations on its own space
// would tell it who reads any space it can name.
func TestInstallationRelatesOnlySpacesItReads(t *testing.T) {
	ctx := t.Context()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	group := syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", org))
	other := syntax.DID(handlers_testutil.NewTestGroup(t, ts, "neighbours", org))
	const (
		client    groupactor.ClientID = "https://installed.example.com/client-metadata.json"
		privateTp                     = syntax.NSID("com.example.private")
	)
	app, err := ts.Services.Groups.Install(ctx, atgrp.InstallInput{
		Group: group, ClientID: client, ApprovedBy: org, ApprovedAt: time.Now(),
		Scopes: []string{
			"space:" + docsTp.String() + "?collection=*",
			"space:" + docsTp.String() + "?manage=create&manage=update&manage=delete",
		},
	})
	require.NoError(t, err)
	// The token claims every space of both groups, so that only what was
	// approved holds the app back.
	const everything = "space:*?collection=*&manage=create&manage=update&manage=delete"
	installed := authn.Installation{
		Group: group, ID: app.ID, ClientID: client,
		Scopes: scope.Granted([]string{everything}, group),
	}

	// memberSpace is a space alice reads.
	memberSpace := func(authority syntax.DID, spaceType syntax.NSID) habitat_syntax.SpaceURI {
		uri, err := ts.SpaceStore.CreateSpace(ctx, authority, spaceType, "readers",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		_, err = ts.Relations.SetUserRelation(
			ctx, uri, alice, []habitat_syntax.Access{habitat_syntax.AccessRead})
		require.NoError(t, err)
		return uri
	}
	managed, err := ts.SpaceStore.CreateSpace(
		ctx, group, docsTp, "managed", spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	inSlice := memberSpace(group, docsTp)
	outside := memberSpace(group, privateTp)
	elsewhere := memberSpace(other, docsTp)

	relate := func(subject habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{
			"space": managed, "subject": subject,
			"subjectAccess": "read", "access": []string{"read"},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		ts.Handler(relationshiphandler.SetSpaceRelation)(
			w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
		return w
	}
	ask := func(h http.HandlerFunc, params url.Values) *httptest.ResponseRecorder {
		params.Set("space", managed.String())
		params.Set("access", "read")
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/?"+params.Encode(), http.NoBody))
		return w
	}
	check := func(subject habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		return ask(ts.Handler(relationshiphandler.CheckSpaceRelation), url.Values{
			"subject": {subject.String()}, "subjectAccess": {"read"},
		})
	}
	readers := func() string {
		w := ask(ts.Handler(relationshiphandler.ResolveRelations), url.Values{})
		require.Equal(t, http.StatusOK, w.Code, w.Body)
		return w.Body.String()
	}

	relations := habitat_syntax.SpaceRelationCollection
	for name, c := range map[string]struct {
		subject habitat_syntax.SpaceURI
		status  int
		code    string
	}{
		"outside the slice": {outside, http.StatusForbidden, "NotAuthorized"},
		"the members space": {
			atgrp.MembersSpace(group), http.StatusForbidden, "NotAuthorized",
		},
		"a space that never was": {
			habitat_syntax.ConstructSpaceURI(group, privateTp, "missing"),
			http.StatusForbidden, "NotAuthorized",
		},
		"another group's space": {elsewhere, http.StatusBadRequest, "SpaceNotFound"},
		"another group's members": {
			atgrp.MembersSpace(other), http.StatusBadRequest, "SpaceNotFound",
		},
	} {
		t.Run(name, func(t *testing.T) {
			caller.Caller = installed
			for method, w := range map[string]*httptest.ResponseRecorder{
				"setSpaceRelation": relate(c.subject), "checkSpaceRelation": check(c.subject),
			} {
				require.Equal(t, c.status, w.Code, "%s: %s", method, w.Body)
				var body atclient.ErrorBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				require.Equal(t, c.code, body.Name, method)
			}
			stored, err := ts.SpaceStore.ListRecords(ctx, managed, group, &relations)
			require.NoError(t, err)
			require.Empty(t, stored)
			require.NotContains(t, readers(), alice)
		})
	}

	// The group could read this one, which must not let the app name it.
	_, err = ts.Relations.SetUserRelation(
		ctx, elsewhere, group, []habitat_syntax.Access{habitat_syntax.AccessRead})
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, relate(elsewhere).Code)

	w := relate(inSlice)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.Contains(t, readers(), alice)
	w = check(inSlice)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.JSONEq(t, `{"allowed":true}`, w.Body.String())

	// Any other caller is answered as before.
	caller.Caller = authn.GroupSession{
		Group: group, Authorizer: org, Scopes: scope.Granted([]string{everything}, group),
	}
	w = check(outside)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	w = relate(outside)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
}

// Who holds a role is written in the group's members space. An app may grant
// to a role on a space it creates, which must not tell it who that is.
func TestInstallationIsNotToldWhoHoldsARole(t *testing.T) {
	ctx := t.Context()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	group := syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", org))
	const client groupactor.ClientID = "https://installed.example.com/client-metadata.json"
	readMembers := "space:" + habitat_syntax.AtgrpMembersSpaceType.String() + "?action=read"
	docs := "space:" + docsTp.String() + "?collection=*"
	as := func(scopes ...string) {
		app, err := ts.Services.Groups.Install(ctx, atgrp.InstallInput{
			Group: group, ClientID: client, ApprovedBy: org, ApprovedAt: time.Now(),
			Scopes: scopes,
		})
		require.NoError(t, err)
		caller.Caller = authn.Installation{
			Group: group, ID: app.ID, ClientID: client,
			Scopes: scope.Granted([]string{docs, readMembers}, group),
		}
	}
	resolve := func(
		space habitat_syntax.SpaceURI, access habitat_syntax.Access,
	) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ts.Handler(relationshiphandler.ResolveRelations)(w, httptest.NewRequest(
			http.MethodGet, "/?"+url.Values{
				"space": {space.String()}, "access": {string(access)},
			}.Encode(), http.NoBody))
		return w
	}
	granted, err := ts.Services.Groups.CreateSpace(ctx, group, docsTp, "granted",
		spaces.Policy{Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{
			{Role: atgrp.AdminRole, Read: true, Write: true},
		}})
	require.NoError(t, err)
	// Through another space of the slice the role is still named.
	related, err := ts.SpaceStore.CreateSpace(
		ctx, group, docsTp, "related", spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, err = ts.Relations.SetSpaceRelation(ctx, related, granted, habitat_syntax.AccessRead,
		[]habitat_syntax.Access{habitat_syntax.AccessRead})
	require.NoError(t, err)

	as(docs)
	for _, w := range []*httptest.ResponseRecorder{
		resolve(granted, habitat_syntax.AccessRead),
		resolve(granted, habitat_syntax.AccessCreate),
		resolve(related, habitat_syntax.AccessRead),
	} {
		require.Equal(t, http.StatusForbidden, w.Code, w.Body)
		require.NotContains(t, w.Body.String(), org)
	}
	// Nobody holds this through a role, so there is nothing to keep back.
	w := resolve(related, habitat_syntax.AccessCreate)
	require.Equal(t, http.StatusOK, w.Code, w.Body)

	// An app approved to read the members is told, and so is any session.
	as(docs, readMembers)
	w = resolve(granted, habitat_syntax.AccessRead)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.Contains(t, w.Body.String(), org)
	caller.Caller = authn.GroupSession{
		Group: group, Authorizer: org, Scopes: scope.Granted([]string{docs}, group),
	}
	w = resolve(granted, habitat_syntax.AccessRead)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.Contains(t, w.Body.String(), org)
}

// A relation outlives the approval it was made under, so what an app may be
// told is asked again of every space the answer comes from.
func TestInstallationIsNotToldReadersThroughSpacesItLost(t *testing.T) {
	ctx := t.Context()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)
	group := syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", org))
	const (
		client groupactor.ClientID = "https://installed.example.com/client-metadata.json"
		teamTp                     = syntax.NSID("com.example.team")
	)
	covering := func(spaceType syntax.NSID) string {
		return "space:" + spaceType.String() + "?collection=*&manage=update"
	}
	install := func(scopes ...string) {
		t.Helper()
		app, err := ts.Services.Groups.Install(ctx, atgrp.InstallInput{
			Group: group, ClientID: client, ApprovedBy: org, ApprovedAt: time.Now(),
			Scopes: scopes,
		})
		require.NoError(t, err)
		caller.Caller = authn.Installation{
			Group: group, ID: app.ID, ClientID: client,
			Scopes: scope.Granted([]string{covering(docsTp), covering(teamTp)}, group),
		}
	}
	create := func(
		spaceType syntax.NSID, skey habitat_syntax.SpaceKey,
	) habitat_syntax.SpaceURI {
		uri, err := ts.SpaceStore.CreateSpace(ctx, group, spaceType, skey,
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		return uri
	}
	resolve := func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ts.Handler(relationshiphandler.ResolveRelations)(w, httptest.NewRequest(
			http.MethodGet, "/?"+url.Values{
				"space": {space.String()}, "access": {"read"},
			}.Encode(), http.NoBody))
		return w
	}
	read := []habitat_syntax.Access{habitat_syntax.AccessRead}
	managed, between, team := create(docsTp, "managed"), create(docsTp, "between"),
		create(teamTp, "team")
	alone := create(docsTp, "alone")

	install(covering(docsTp), covering(teamTp))
	body, err := json.Marshal(map[string]any{
		"space": managed, "subject": team, "subjectAccess": "read", "access": []string{"read"},
	})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	ts.Handler(relationshiphandler.SetSpaceRelation)(
		w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	// This one reaches the team only through managed, and not by the app.
	_, err = ts.Relations.SetSpaceRelation(ctx, between, managed, habitat_syntax.AccessRead, read)
	require.NoError(t, err)
	for _, space := range []habitat_syntax.SpaceURI{team, alone} {
		_, err = ts.Relations.SetUserRelation(ctx, space, alice, read)
		require.NoError(t, err)
	}
	named := []habitat_syntax.SpaceURI{team, managed, between}
	for _, space := range named {
		w := resolve(space)
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", space, w.Body)
		require.Contains(t, w.Body.String(), alice, space)
	}

	install(covering(docsTp))
	for _, space := range named {
		w := resolve(space)
		require.Equal(t, http.StatusForbidden, w.Code, "%s: %s", space, w.Body)
		require.NotContains(t, w.Body.String(), alice, space)
	}
	w = resolve(alone)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.Contains(t, w.Body.String(), alice)

	// The group's session reads them all, and is answered as before.
	caller.Caller = authn.GroupSession{
		Group: group, Authorizer: org,
		Scopes: scope.Granted([]string{covering(docsTp)}, group),
	}
	w = resolve(managed)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	require.Contains(t, w.Body.String(), alice)
}
