package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/groupactor"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/search/searchtest"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

const (
	installedApp groupactor.ClientID = "https://installed.example.com/client-metadata.json"

	slackTp  = syntax.NSID("com.example.slack")
	githubTp = syntax.NSID("com.example.github")
)

// slackSlice is all an app can do in Slack spaces, writing only notes.
var slackSlice = []string{
	"space:" + slackTp.String() + "?collection=" + noteColl.String(),
	"space:" + slackTp.String() + "?manage=create&manage=update&manage=delete",
}

// installedPear is a server with an app installed on a group, whose requests
// are the app's.
type installedPear struct {
	t      *testing.T
	ts     *handlers_testutil.TestServer
	caller *authntest.Verifier
	group  syntax.DID
	app    authn.Installation
}

func newInstalledPear(
	t *testing.T, opts ...utils.Opt[handlers_testutil.TestServer],
) *installedPear {
	t.Helper()
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(t, append(
		opts, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller))...)
	p := &installedPear{
		t: t, ts: ts, caller: caller,
		group: syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", owner)),
	}
	app, err := ts.Services.Groups.Install(t.Context(), atgrp.InstallInput{
		Group: p.group, ClientID: installedApp, Scopes: slackSlice,
		ApprovedBy: owner, ApprovedAt: time.Now(),
	})
	require.NoError(t, err)
	p.app = authn.Installation{
		Group: p.group, ID: app.ID, ClientID: app.ClientID, Scopes: p.everything(),
	}
	caller.Caller = p.app
	return p
}

// everything is a token that claims all a group's spaces, so that only what
// was approved holds the app back.
func (p *installedPear) everything() scope.Set {
	return scope.Granted([]string{
		"space:*?action=read",
		"space:" + slackTp.String() + "?collection=*",
		"space:" + slackTp.String() + "?manage=create&manage=update&manage=delete",
		"space:" + githubTp.String() + "?collection=*",
		"space:" + githubTp.String() + "?manage=create&manage=update&manage=delete",
	}, p.group)
}

// session is the group's ordinary session through client.
func (p *installedPear) session(client groupactor.ClientID) authn.GroupSession {
	return authn.GroupSession{
		Group: p.group, Authorizer: owner, Scopes: p.everything(), ClientID: string(client),
	}
}

// space makes a memberspace of the group holding one note.
func (p *installedPear) space(spaceType syntax.NSID, skey string) habitat_syntax.SpaceURI {
	p.t.Helper()
	uri, err := p.ts.SpaceStore.CreateSpace(
		p.t.Context(), p.group, spaceType, habitat_syntax.SpaceKey(skey),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(p.t, err)
	putNote(p.t, p.ts, uri, p.group, "note")
	return uri
}

func (p *installedPear) post(method string, in map[string]any) *httptest.ResponseRecorder {
	p.t.Helper()
	body, err := json.Marshal(in)
	require.NoError(p.t, err)
	w := httptest.NewRecorder()
	p.ts.Server.ServeHTTP(w, httptest.NewRequest(
		http.MethodPost, "/xrpc/"+method, strings.NewReader(string(body))))
	return w
}

func (p *installedPear) get(method string, params url.Values) *httptest.ResponseRecorder {
	p.t.Helper()
	w := httptest.NewRecorder()
	p.ts.Server.ServeHTTP(w, httptest.NewRequest(
		http.MethodGet, "/xrpc/"+method+"?"+params.Encode(), http.NoBody))
	return w
}

func (p *installedPear) requireRefused(w *httptest.ResponseRecorder, msg string) {
	p.t.Helper()
	require.Equal(p.t, http.StatusForbidden, w.Code, "%s: %s", msg, w.Body)
	require.Equal(p.t, "NotAuthorized", errorName(p.t, w), msg)
	require.NotContains(p.t, w.Body.String(), "group session", msg)
}

func TestInstallationWritesItsOwnSpaces(t *testing.T) {
	memberPolicy := map[string]any{"$type": spaces.PolicyMemberSpace}
	groupPolicy := map[string]any{
		"$type":  spaces.PolicyAtgrp,
		"grants": []any{map[string]any{"role": atgrp.MemberRole, "read": true, "write": true}},
	}
	for name, policy := range map[string]map[string]any{
		"memberspace": memberPolicy, "group policy": groupPolicy,
	} {
		t.Run(name, func(t *testing.T) {
			p := newInstalledPear(t)
			github := p.space(githubTp, "issues")
			slack := habitat_syntax.ConstructSpaceURI(p.group, slackTp, "general")
			note := func(space habitat_syntax.SpaceURI, collection syntax.NSID) map[string]any {
				return map[string]any{
					"space": space, "repo": p.group, "collection": collection, "rkey": "hello",
					"record": map[string]any{"$type": collection, "text": "hello"},
				}
			}
			create := func(spaceType syntax.NSID) *httptest.ResponseRecorder {
				return p.post("com.atproto.space.createSpace", map[string]any{
					"spaceType": spaceType, "skey": "general", "policy": policy,
				})
			}
			putMembers := func(space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
				return p.post("com.atproto.memberspace.putMembers", map[string]any{
					"space": space, "members": []any{map[string]any{"did": alice, "read": true}},
				})
			}
			requireOK := func(w *httptest.ResponseRecorder) {
				t.Helper()
				require.Equal(t, http.StatusOK, w.Code, w.Body)
			}
			apply := func(space habitat_syntax.SpaceURI, op map[string]any) map[string]any {
				return map[string]any{"space": space, "repo": p.group, "writes": []any{op}}
			}
			otherRecord := apply(slack, map[string]any{
				"$type": "com.atproto.space.applyWrites#create", "collection": "com.example.other",
				"rkey": "hello", "value": map[string]any{"$type": "com.example.other"},
			})

			requireOK(create(slackTp))
			if name == "memberspace" {
				requireOK(putMembers(slack))
			}
			requireOK(p.post("com.atproto.space.putRecord", note(slack, noteColl)))
			_, err := p.ts.SpaceStore.GetRecord(t.Context(), slack, p.group, noteColl, "hello")
			require.NoError(t, err)

			// The slice names the collections too, whatever the space's policy.
			p.requireRefused(p.post(
				"com.atproto.space.putRecord", note(slack, "com.example.other")), "collection")
			p.requireRefused(p.post("com.atproto.space.applyWrites", otherRecord), "applyWrites")
			p.requireRefused(p.post(
				"com.atproto.space.deleteRecord", note(slack, "com.example.other")), "delete")
			// Another account's repo is not the group's to write.
			others := note(slack, noteColl)
			others["repo"] = alice
			require.Equal(
				t, http.StatusBadRequest, p.post("com.atproto.space.putRecord", others).Code)

			p.requireRefused(create(githubTp), "createSpace")
			p.requireRefused(putMembers(github), "putMembers")
			p.requireRefused(
				p.post("com.atproto.space.putRecord", note(github, noteColl)),
				"putRecord",
			)
			p.requireRefused(
				p.post("com.atproto.space.deleteRecord", note(github, noteColl)), "deleteRecord")
			p.requireRefused(p.post(
				"com.atproto.space.deleteSpace", map[string]any{"space": github}), "deleteSpace")
			// Outside the group nothing is said of the space.
			elsewhere := habitat_syntax.ConstructSpaceURI(org, slackTp, "general")
			w := p.post("com.atproto.space.putRecord", note(elsewhere, noteColl))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
			require.Equal(t, "SpaceNotFound", errorName(t, w))

			// Paused, it may do nothing until it is resumed.
			require.NoError(t, p.ts.Services.Groups.SetInstallationPaused(
				t.Context(), p.group, installedApp, true))
			p.requireRefused(p.post("com.atproto.space.putRecord", note(slack, noteColl)), "paused")
			require.NoError(t, p.ts.Services.Groups.SetInstallationPaused(
				t.Context(), p.group, installedApp, false))

			requireOK(p.post("com.atproto.space.updateSpace", map[string]any{
				"space": slack, "policy": policy,
			}))
			requireOK(p.post("com.atproto.space.deleteRecord", note(slack, noteColl)))
			_, err = p.ts.SpaceStore.GetRecord(t.Context(), slack, p.group, noteColl, "hello")
			require.ErrorIs(t, err, spaces.ErrRecordNotFound)
			requireOK(p.post("com.atproto.space.deleteSpace", map[string]any{"space": slack}))
			_, err = p.ts.SpaceStore.GetSpacePolicy(t.Context(), slack)
			require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
		})
	}
}

// A relation naming a deleted space stays, so whoever makes a space with its
// key decides who reads what trusted the old one.
func TestInstallationDoesNotRecreateATrustedSpace(t *testing.T) {
	for name, policy := range map[string]map[string]any{
		"group policy": {"$type": spaces.PolicyAtgrp, "grants": []any{}, "publicRead": true},
		"memberspace":  {"$type": spaces.PolicyMemberSpace, "publicRead": true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newInstalledPear(t)
			ctx := t.Context()
			trusted := p.space(slackTp, "trusted")
			private, err := p.ts.SpaceStore.CreateSpace(ctx, p.group, githubTp, "private",
				spaces.Policy{Type: spaces.PolicyRelationSpace})
			require.NoError(t, err)
			read := habitat_syntax.AccessRead
			bond, err := p.ts.Relations.SetSpaceRelation(
				ctx, private, trusted, read, []habitat_syntax.Access{read})
			require.NoError(t, err)
			create := func(skey string) *httptest.ResponseRecorder {
				return p.post("com.atproto.space.createSpace", map[string]any{
					"spaceType": slackTp, "skey": skey, "policy": policy,
				})
			}
			reads := func() bool {
				t.Helper()
				ok, err := p.ts.AccessQueries.Check(ctx, alice, read, private)
				require.NoError(t, err)
				return ok
			}

			w := create("trusted")
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
			require.Equal(t, "SpaceAlreadyExists", errorName(t, w))

			require.NoError(t, p.ts.SpaceStore.DeleteSpace(ctx, trusted))
			p.requireRefused(create("trusted"), "trusted")
			_, err = p.ts.SpaceStore.GetSpacePolicy(ctx, trusted)
			require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
			require.False(t, reads())

			// Nobody names these, the second by a key made for it.
			for _, skey := range []string{"fresh", ""} {
				w = create(skey)
				require.Equal(t, http.StatusOK, w.Code, w.Body)
			}

			// Anyone else may make it again, as before.
			p.caller.Caller = p.session("https://other.example.com/client-metadata.json")
			w = create("trusted")
			require.Equal(t, http.StatusOK, w.Code, w.Body)
			require.True(t, reads())

			// Once nothing names it, so may the app.
			require.NoError(t, p.ts.SpaceStore.DeleteSpace(ctx, trusted))
			require.NoError(t, p.ts.Relations.DeleteRelation(ctx, bond))
			p.caller.Caller = p.app
			w = create("trusted")
			require.Equal(t, http.StatusOK, w.Code, w.Body)
		})
	}
}

func TestListSpacesShowsAnInstallationItsSlice(t *testing.T) {
	p := newInstalledPear(t)
	slack := p.space(slackTp, "general").AtSpace().String()
	github := p.space(githubTp, "issues").AtSpace().String()
	list := func(params url.Values) []string {
		t.Helper()
		w := p.get("com.atproto.space.listSpaces", params)
		require.Equal(t, http.StatusOK, w.Code, w.Body)
		var out comatproto.ComAtprotoSpaceListSpacesOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		uris := []string{}
		for _, s := range out.Spaces {
			uris = append(uris, s.Space)
		}
		return uris
	}

	require.Equal(t, []string{slack}, list(nil))
	require.Empty(t, list(url.Values{"spaceType": {githubTp.String()}}))

	p.caller.Caller = p.session("https://other.example.com/client-metadata.json")
	all := list(nil)
	require.Contains(t, all, slack)
	require.Contains(t, all, github)

	// Paused, it is refused rather than told there are no spaces.
	p.caller.Caller = p.app
	require.NoError(t, p.ts.Services.Groups.SetInstallationPaused(
		t.Context(), p.group, installedApp, true))
	p.requireRefused(p.get("com.atproto.space.listSpaces", nil), "paused")
}

// An app's ordinary session on a group ends once the app is installed there,
// also for the methods that ask only which account is calling.
func TestInstalledAppsOldSessionIsRefused(t *testing.T) {
	p := newInstalledPear(t)
	calls := map[string]func() *httptest.ResponseRecorder{
		"listSpaces": func() *httptest.ResponseRecorder {
			return p.get("com.atproto.space.listSpaces", nil)
		},
		"uploadBlob": func() *httptest.ResponseRecorder {
			return p.post("com.atproto.repo.uploadBlob", map[string]any{})
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			for _, client := range []groupactor.ClientID{
				"", "https://other.example.com/client-metadata.json",
			} {
				p.caller.Caller = p.session(client)
				require.Equal(t, http.StatusOK, call().Code, client)
			}
			p.caller.Caller = p.session(installedApp)
			p.requireRefused(call(), "installed")
		})
	}
	require.NoError(t, p.ts.Services.Groups.RemoveInstallation(
		t.Context(), p.group, installedApp))
	for name, call := range calls {
		p.requireRefused(call(), name+" after the app is removed")
	}
	// A member signed in to the app as themselves is unaffected.
	p.caller.Caller = authn.Account{DID: owner}
	for name, call := range calls {
		require.Equal(t, http.StatusOK, call().Code, name)
	}
}

func TestSearchAsInstallation(t *testing.T) {
	p := newInstalledPear(t,
		handlers_testutil.WithSearchIndex(searchtest.NewIndex(t)),
		handlers_testutil.WithSearchIndexing())
	require.NoError(t, p.ts.SearchConfig.Add(t.Context(), p.group, noteColl))
	slack, github := p.space(slackTp, "general"), p.space(githubTp, "issues")
	p.ts.WaitForSearch(t)
	search := func(params url.Values) *httptest.ResponseRecorder {
		params.Set("q", "note")
		return p.get("network.habitat.space.searchRecords", params)
	}

	for name, params := range map[string]url.Values{
		"nothing named": {}, "only the org": {"org": {p.group.String()}},
	} {
		w := search(params)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body)
		require.Equal(t, "InvalidRequest", errorName(t, w), name)
	}

	w := search(url.Values{"space": {slack.String()}})
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	var out habitat.NetworkHabitatSpaceSearchRecordsOutput
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Len(t, out.Records, 1)
	require.Equal(t, slack.AtSpace().String(), out.Records[0].Space)

	p.requireRefused(search(url.Values{"space": {github.String()}}), "outside the slice")
	require.NoError(t, p.ts.Services.Groups.RemoveInstallation(
		t.Context(), p.group, installedApp))
	p.requireRefused(search(url.Values{"space": {slack.String()}}), "removed")
}

func TestStreamEndsForARemovedApp(t *testing.T) {
	p := newInstalledPear(t)
	slack, github := p.space(slackTp, "general"), p.space(githubTp, "issues")
	u, closeServer := setupSubscribe(t, p.ts, url.Values{
		"cursor": {"0"}, "collections": {noteColl.String()},
	})
	defer closeServer()
	dial := func(as authn.Caller) *websocket.Conn {
		p.caller.Caller = as
		conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), u, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close(); _ = resp.Body.Close() })
		return conn
	}
	app := dial(p.app)
	member := dial(p.session("https://other.example.com/client-metadata.json"))
	next := func(conn *websocket.Conn) (space, rkey string) {
		t.Helper()
		payload := readFrame(t, conn).Payload
		return payload.Space, payload.Rkey
	}
	requireNext := func(conn *websocket.Conn, space habitat_syntax.SpaceURI, rkey string) {
		t.Helper()
		gotSpace, gotRkey := next(conn)
		require.Equal(t, space.AtSpace().String(), gotSpace)
		require.Equal(t, rkey, gotRkey)
	}
	requireNext(app, slack, "note")
	requireNext(member, slack, "note")
	requireNext(member, github, "note")

	// The app's next event is the one after what it may not see.
	putNote(t, p.ts, github, p.group, "private")
	putNote(t, p.ts, slack, p.group, "open")
	requireNext(member, github, "private")
	requireNext(member, slack, "open")
	requireNext(app, slack, "open")
	// Nor does naming the other space show it to the app.
	p.caller.Caller = p.app
	w := p.get("network.habitat.space.getSnapshot", url.Values{"spaces": {github.String()}})
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	var snapshot habitat.NetworkHabitatSpaceGetSnapshotOutput
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &snapshot))
	require.Empty(t, snapshot.Events)

	require.NoError(t, p.ts.Services.Groups.RemoveInstallation(
		t.Context(), p.group, installedApp))
	putNote(t, p.ts, slack, p.group, "late")

	// The stream still open to someone else carries it, so it was sent out.
	requireNext(member, slack, "late")
	require.NoError(t, app.SetReadDeadline(time.Now().Add(200*time.Millisecond)))
	_, _, err := app.ReadMessage()
	require.Error(t, err)
}

// A client takes SpaceNotFound to mean its data is gone, so a paused or
// removed app reading across spaces must not be told that.
func TestInactiveInstallationIsRefusedReadsAcrossSpaces(t *testing.T) {
	p := newInstalledPear(t)
	groups := p.ts.Services.Groups
	reads := []string{"network.habitat.space.getSnapshot", "network.habitat.space.subscribe"}
	require.NoError(t, groups.SetInstallationPaused(t.Context(), p.group, installedApp, true))
	for _, method := range reads {
		p.requireRefused(p.get(method, nil), method+" paused")
	}
	require.NoError(t, groups.RemoveInstallation(t.Context(), p.group, installedApp))
	for _, method := range reads {
		p.requireRefused(p.get(method, nil), method+" removed")
	}
	// An ended group session is answered as before.
	p.caller.Caller = p.session(installedApp)
	for _, method := range reads {
		w := p.get(method, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, method)
		require.Equal(t, "SpaceNotFound", errorName(t, w), method)
	}
}
