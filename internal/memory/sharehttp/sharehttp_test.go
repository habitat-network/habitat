package sharehttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/memory"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/usersession"
)

const (
	testOrigin                               = "https://pear.example.com"
	org        syntax.DID                    = "did:plc:org"
	creator    syntax.DID                    = "did:plc:creator"
	alice      syntax.DID                    = "did:plc:alice"
	bob        syntax.DID                    = "did:plc:bob"
	outsider   syntax.DID                    = "did:plc:outsider"
	stageID    memory.StageID                = "stage1"
	savedURI   habitat_syntax.SpaceRecordURI = "at:space/did:plc:org/network.habitat.memory.space/self/did:plc:creator/network.habitat.memory.note/3k"
	secretText                               = "the launch code is 1234"
)

type fakeSessions struct{ did syntax.DID }

func (f fakeSessions) Read(
	context.Context, http.ResponseWriter, *http.Request,
) (usersession.Session, bool, error) {
	if f.did == "" {
		return usersession.Session{}, false, nil
	}
	return usersession.Session{DID: f.did}, true, nil
}

// fakeMemories holds one stage and checks its creator like memory.Service.
type fakeMemories struct {
	status    memory.Status
	gone      bool
	commitErr error
	commits   []memory.Audience
	discarded bool
}

func (f *fakeMemories) load(id memory.StageID, actor syntax.DID) (memory.Status, error) {
	if f.gone || id != stageID {
		return memory.Status{}, memory.ErrNotFound
	}
	if f.status.Draft.Creator != actor {
		return memory.Status{}, memory.ErrNotCreator
	}
	return f.status, nil
}

func (f *fakeMemories) Status(
	_ context.Context, id memory.StageID, actor syntax.DID,
) (memory.Status, error) {
	return f.load(id, actor)
}

func (f *fakeMemories) Commit(
	_ context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
) (habitat_syntax.SpaceRecordURI, error) {
	if _, err := f.load(id, actor); err != nil {
		return "", err
	}
	f.commits = append(f.commits, a)
	if f.commitErr != nil {
		return "", f.commitErr
	}
	return savedURI, nil
}

func (f *fakeMemories) Discard(_ context.Context, id memory.StageID, actor syntax.DID) error {
	if _, err := f.load(id, actor); err != nil {
		return err
	}
	f.discarded = true
	return nil
}

type fakeRoster map[syntax.DID][]syntax.DID

func (f fakeRoster) ListMembers(_ context.Context, group syntax.DID) ([]syntax.DID, error) {
	return f[group], nil
}

type fakeProfiles struct{}

func (fakeProfiles) ProfileViews(
	_ context.Context, dids []syntax.DID,
) []habitat.NetworkHabitatActorGetProfilesProfileView {
	views := make([]habitat.NetworkHabitatActorGetProfilesProfileView, len(dids))
	for i, did := range dids {
		views[i] = habitat.NetworkHabitatActorGetProfilesProfileView{
			Did:         did.String(),
			Handle:      strings.TrimPrefix(did.String(), "did:plc:") + ".example.com",
			DisplayName: "Name of " + did.String(),
			AvatarUrl:   "https://cdn.example.com/" + did.String(),
		}
	}
	return views
}

type fixture struct {
	memories *fakeMemories
	handler  *Handler
}

func newFixture(t *testing.T, session syntax.DID) fixture {
	t.Helper()
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: org, Handle: "acme.example.com"})
	memories := &fakeMemories{status: memory.Status{
		State: memory.StatePending,
		Draft: memory.Draft{
			Org: org, Creator: creator, Title: "Launch", Content: secretText, Client: "claude",
		},
	}}
	roster := fakeRoster{org: {creator, alice, bob}, "did:plc:other": {outsider}}
	h, err := New(memories, fakeSessions{did: session}, roster, fakeProfiles{}, dir, testOrigin)
	require.NoError(t, err)
	return fixture{memories: memories, handler: h}
}

func get(f fixture, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, Path+"?id="+id, http.NoBody)
	w := httptest.NewRecorder()
	f.handler.HandleGet(w, r)
	return w
}

func post(
	f fixture,
	handle http.HandlerFunc,
	path, body string,
	header http.Header,
) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	handle(w, r)
	return w
}

func commit(f fixture, body string) *httptest.ResponseRecorder {
	return post(f, f.handler.HandleCommit, Path, body, nil)
}

func TestShareGetNoSession(t *testing.T) {
	f := newFixture(t, "")
	w := get(f, string(stageID))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestShareGetWrongUser(t *testing.T) {
	f := newFixture(t, alice)
	w := get(f, string(stageID))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.NotContains(t, w.Body.String(), secretText)
	require.NotContains(t, w.Body.String(), "Launch")
}

func TestShareGetPending(t *testing.T) {
	f := newFixture(t, creator)
	w := get(f, string(stageID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.JSONEq(t, `{
		"status": "pending",
		"draft": {"title": "Launch", "content": "the launch code is 1234"},
		"org": {"did": "did:plc:org", "name": "acme.example.com"},
		"members": [
			{"did": "did:plc:alice", "handle": "alice.example.com",
			 "displayName": "Name of did:plc:alice", "avatar": "https://cdn.example.com/did:plc:alice"},
			{"did": "did:plc:bob", "handle": "bob.example.com",
			 "displayName": "Name of did:plc:bob", "avatar": "https://cdn.example.com/did:plc:bob"}
		]
	}`, w.Body.String())
}

func TestShareGetOrgNameFallsBackToDID(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.status.Draft.Org = "did:plc:unknown"
	w := get(f, string(stageID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Org struct{ Name string } `json:"org"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "did:plc:unknown", resp.Org.Name)
}

func TestShareGetCommitted(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.status.State = memory.StateCommitted
	f.memories.status.URI = savedURI
	f.memories.status.Draft.Content = ""
	w := get(f, string(stageID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{
		"status": "committed",
		"uri": "`+string(savedURI)+`",
		"org": {"did": "did:plc:org", "name": "acme.example.com"}
	}`, w.Body.String())
}

func TestShareGetExpired(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.gone = true
	w := get(f, string(stageID))
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestShareGetCrossOrigin(t *testing.T) {
	f := newFixture(t, creator)
	r := httptest.NewRequest(http.MethodGet, Path+"?id="+string(stageID), http.NoBody)
	r.Header.Set("Origin", "https://evil.example.com")
	w := httptest.NewRecorder()
	f.handler.HandleGet(w, r)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.NotContains(t, w.Body.String(), secretText)
}

func TestShareCommitEveryone(t *testing.T) {
	f := newFixture(t, creator)
	w := commit(f, `{"id":"stage1","audience":{"kind":"everyone"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"uri":"`+string(savedURI)+`"}`, w.Body.String())
	require.Equal(t, []memory.Audience{memory.Everyone{}}, f.memories.commits)
}

func TestShareCommitPrivate(t *testing.T) {
	f := newFixture(t, creator)
	w := commit(f, `{"id":"stage1","audience":{"kind":"private"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []memory.Audience{memory.Private{}}, f.memories.commits)
}

func TestShareCommitMembers(t *testing.T) {
	f := newFixture(t, creator)
	w := commit(
		f,
		`{"id":"stage1","audience":{"kind":"members","members":["did:plc:alice","did:plc:bob"]}}`,
	)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t,
		[]memory.Audience{memory.Members{DIDs: []syntax.DID{alice, bob}}},
		f.memories.commits,
	)
}

func TestShareRejectsNonMember(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.commitErr = memory.ErrNotMember
	w := commit(f, `{"id":"stage1","audience":{"kind":"members","members":["did:plc:outsider"]}}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestShareCommitServiceRejections(t *testing.T) {
	for name, err := range map[string]error{
		"no members":       memory.ErrNoMembers,
		"too many members": memory.ErrTooManyMembers,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, creator)
			f.memories.commitErr = err
			w := commit(f, `{"id":"stage1","audience":{"kind":"members","members":[]}}`)
			require.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

func TestShareCommitBadRequests(t *testing.T) {
	for name, body := range map[string]string{
		"bad json":          `{"id":`,
		"unknown kind":      `{"id":"stage1","audience":{"kind":"public"}}`,
		"missing kind":      `{"id":"stage1","audience":{}}`,
		"invalid did":       `{"id":"stage1","audience":{"kind":"members","members":["alice"]}}`,
		"members elsewhere": `{"id":"stage1","audience":{"kind":"everyone","members":["did:plc:alice"]}}`,
		"missing id":        `{"audience":{"kind":"everyone"}}`,
		"too large":         `{"id":"stage1","pad":"` + strings.Repeat("x", 5000) + `","audience":{"kind":"everyone"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, creator)
			w := commit(f, body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Empty(t, f.memories.commits)
		})
	}
}

func TestShareCommitNoSession(t *testing.T) {
	f := newFixture(t, "")
	w := commit(f, `{"id":"stage1","audience":{"kind":"everyone"}}`)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Empty(t, f.memories.commits)
}

func TestShareCommitWrongUser(t *testing.T) {
	f := newFixture(t, alice)
	w := commit(f, `{"id":"stage1","audience":{"kind":"everyone"}}`)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, f.memories.commits)
}

func TestShareCommitInProgress(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.commitErr = memory.ErrCommitInProgress
	w := commit(f, `{"id":"stage1","audience":{"kind":"everyone"}}`)
	require.Equal(t, http.StatusConflict, w.Code)
}

func TestShareCrossSitePost(t *testing.T) {
	f := newFixture(t, creator)
	w := post(f, f.handler.HandleCommit, Path,
		`{"id":"stage1","audience":{"kind":"everyone"}}`,
		http.Header{"Sec-Fetch-Site": {"cross-site"}},
	)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, f.memories.commits)

	w = post(f, f.handler.HandleCancel, CancelPath, `{"id":"stage1"}`,
		http.Header{"Sec-Fetch-Site": {"cross-site"}},
	)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.False(t, f.memories.discarded)
}

func TestShareSameOriginPost(t *testing.T) {
	f := newFixture(t, creator)
	w := post(f, f.handler.HandleCommit, Path,
		`{"id":"stage1","audience":{"kind":"everyone"}}`,
		http.Header{"Sec-Fetch-Site": {"same-origin"}, "Origin": {testOrigin}},
	)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestShareNonJSONPost(t *testing.T) {
	f := newFixture(t, creator)
	w := post(f, f.handler.HandleCommit, Path,
		`{"id":"stage1","audience":{"kind":"everyone"}}`,
		http.Header{"Content-Type": {"text/plain"}},
	)
	require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	require.Empty(t, f.memories.commits)

	w = post(f, f.handler.HandleCancel, CancelPath, `{"id":"stage1"}`,
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
	)
	require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	require.False(t, f.memories.discarded)
}

func TestShareCancel(t *testing.T) {
	f := newFixture(t, creator)
	w := post(f, f.handler.HandleCancel, CancelPath, `{"id":"stage1"}`, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.True(t, f.memories.discarded)
}

func TestShareCancelExpired(t *testing.T) {
	f := newFixture(t, creator)
	f.memories.gone = true
	w := post(f, f.handler.HandleCancel, CancelPath, `{"id":"stage1"}`, nil)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestShareNewRejectsBadOrigin(t *testing.T) {
	_, err := New(&fakeMemories{}, fakeSessions{}, fakeRoster{}, fakeProfiles{},
		identity.NewMockDirectory(), "pear.example.com/ui")
	require.Error(t, err)
}
