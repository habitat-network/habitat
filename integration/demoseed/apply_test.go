package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const testOrg = "did:web:acme.test"

// fakePear is an in-memory stand-in for the pear endpoints the seeder uses.
// Its request and response shapes follow internal/pearserver: space URIs are
// accepted in the at:// and at:space/ forms and returned in the at:space/
// form, as are relation subjects, and a missing space
// is a 400 named SpaceNotFound.
type fakePear struct {
	t        *testing.T
	mu       sync.Mutex
	spaces   map[string]*fakeSpace // by canonical at:// URI
	writes   map[string]int        // write calls by NSID
	batches  []int                 // putMembers batch sizes, in order
	applied  []applyWritesInput    // applyWrites bodies, in order
	pageSize int
	// hidden spaces answer getSpace with SpaceNotFound although they exist,
	// as pear does for a caller it will not show the space to. hideOnce
	// spaces do so for the first getSpace only.
	hidden   map[string]bool
	hideOnce map[string]bool
}

type fakeSpace struct {
	policyType string
	members    map[string]fakeMember
	users      map[string]string            // did -> role
	relations  map[string]fakeSpaceRelation // subject|subjectRole
	records    map[string]map[string]any    // collection -> rkey -> value
}

type fakeMember struct{ Read, Write bool }

type fakeSpaceRelation struct{ Subject, SubjectRole, Relation string }

type applyWritesInput struct {
	Repo     string `json:"repo"`
	Space    string `json:"space"`
	Validate bool   `json:"validate"`
	Writes   []struct {
		Type       string         `json:"$type"`
		Collection string         `json:"collection"`
		Rkey       string         `json:"rkey"`
		Value      map[string]any `json:"value"`
	} `json:"writes"`
}

func newFakePear(t *testing.T) (*fakePear, *Client) {
	f := &fakePear{
		t:        t,
		spaces:   map[string]*fakeSpace{},
		writes:   map[string]int{},
		pageSize: 2,
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &Client{Base: srv.URL, Token: "test-token", HTTP: srv.Client()}
}

func newFakeSpace(policyType string) *fakeSpace {
	return &fakeSpace{
		policyType: policyType,
		members:    map[string]fakeMember{},
		users:      map[string]string{},
		relations:  map[string]fakeSpaceRelation{},
		records:    map[string]map[string]any{},
	}
}

// canonical normalizes a space URI the way pear's ParseSpaceURI does.
func canonical(raw string) (string, bool) {
	switch {
	case strings.HasPrefix(raw, "at:space/"):
		did, rest, ok := strings.Cut(strings.TrimPrefix(raw, "at:space/"), "/")
		return "at://" + did + "/space/" + rest, ok
	case strings.HasPrefix(raw, "at://") && strings.Contains(raw, "/space/"):
		return raw, true
	}
	return "", false
}

func atSpace(canonicalURI string) string {
	did, rest, _ := strings.Cut(strings.TrimPrefix(canonicalURI, "at://"), "/space/")
	return "at:space/" + did + "/" + rest
}

func (f *fakePear) space(ref SpaceRef) *fakeSpace {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.spaces[ref.URI(testOrg)]
}

func (f *fakePear) writeCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.writes {
		n += c
	}
	return n
}

func xrpcFail(w http.ResponseWriter, status int, name, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": name, "message": msg})
}

func (f *fakePear) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-token" {
		xrpcFail(w, http.StatusUnauthorized, "AuthMissing", "bad token")
		return
	}
	nsid := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	var body map[string]json.RawMessage
	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			xrpcFail(w, 400, "InvalidRequest", "decode request body")
			return
		}
		f.writes[nsid]++
		if nsid == "com.atproto.space.applyWrites" {
			var in applyWritesInput
			require.NoError(f.t, json.Unmarshal(raw, &in))
			f.applied = append(f.applied, in)
		}
	}
	str := func(key string) string {
		if r.Method == http.MethodGet {
			return r.URL.Query().Get(key)
		}
		var s string
		_ = json.Unmarshal(body[key], &s)
		return s
	}
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	// existing resolves the "space" input to a stored space.
	existing := func() (string, *fakeSpace, bool) {
		uri, ok := canonical(str("space"))
		if !ok {
			xrpcFail(w, 400, "InvalidRequest", "invalid space uri")
			return "", nil, false
		}
		s, ok := f.spaces[uri]
		if !ok {
			xrpcFail(w, 400, "SpaceNotFound", "")
			return "", nil, false
		}
		return uri, s, true
	}
	// page returns keys[cursor:cursor+pageSize] and the next cursor.
	page := func(keys []string) ([]string, string) {
		sort.Strings(keys)
		start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		end := min(start+f.pageSize, len(keys))
		next := ""
		if end < len(keys) {
			next = strconv.Itoa(end)
		}
		return keys[start:end], next
	}

	switch nsid {
	case "com.atproto.space.getSpace":
		uri, s, ok := existing()
		if !ok {
			return
		}
		if f.hidden[uri] || f.hideOnce[uri] {
			delete(f.hideOnce, uri)
			xrpcFail(w, 400, "SpaceNotFound", "")
			return
		}
		reply(
			map[string]any{"space": atSpace(uri), "policy": map[string]any{"$type": s.policyType}},
		)

	case "com.atproto.space.createSpace":
		var policy struct {
			Type string `json:"$type"`
		}
		if err := json.Unmarshal(body["policy"], &policy); err != nil || policy.Type == "" {
			xrpcFail(w, 400, "InvalidRequest", "policy is required")
			return
		}
		uri := "at://" + testOrg + "/space/" + str("spaceType") + "/" + str("skey")
		if _, ok := f.spaces[uri]; ok {
			xrpcFail(w, 400, "SpaceAlreadyExists", "")
			return
		}
		f.spaces[uri] = newFakeSpace(policy.Type)
		reply(map[string]any{"space": atSpace(uri)})

	case "com.atproto.memberspace.listMembers":
		_, s, ok := existing()
		if !ok {
			return
		}
		if s.policyType != PolicyMemberSpace {
			xrpcFail(w, 400, "InvalidRequest", "space does not use the memberspace policy")
			return
		}
		dids := make([]string, 0, len(s.members))
		for did := range s.members {
			dids = append(dids, did)
		}
		dids, next := page(dids)
		members := []map[string]any{}
		for _, did := range dids {
			members = append(members, map[string]any{
				"did": did, "read": s.members[did].Read, "write": s.members[did].Write,
			})
		}
		reply(map[string]any{"members": members, "cursor": next})

	case "com.atproto.memberspace.putMembers":
		_, s, ok := existing()
		if !ok {
			return
		}
		if s.policyType != PolicyMemberSpace {
			xrpcFail(w, 400, "PolicyMismatch", "the space does not have a memberspace policy")
			return
		}
		var members []struct {
			Did         string `json:"did"`
			Read, Write bool
		}
		require.NoError(f.t, json.Unmarshal(body["members"], &members))
		f.batches = append(f.batches, len(members))
		if len(members) > 100 {
			xrpcFail(w, 400, "InvalidRequest", "too many members")
			return
		}
		for _, m := range members {
			s.members[m.Did] = fakeMember{m.Read, m.Write}
		}

	case "network.habitat.relationship.listRelations":
		uri, s, ok := existing()
		if !ok {
			return
		}
		relations := []map[string]any{}
		for did, role := range s.users {
			relations = append(relations, map[string]any{
				"$type":    "network.habitat.relationship.listRelations#userRelationView",
				"subject":  did,
				"relation": role,
				"object":   atSpace(uri),
				"uri": atSpace(
					uri,
				) + "/" + testOrg + "/network.habitat.relationship.userRelation/x",
			})
		}
		for _, rel := range s.relations {
			relations = append(relations, map[string]any{
				"$type":       "network.habitat.relationship.listRelations#spaceRelationView",
				"subject":     atSpace(rel.Subject),
				"subjectRole": rel.SubjectRole,
				"relation":    rel.Relation,
				"object":      atSpace(uri),
				"uri": atSpace(
					uri,
				) + "/" + testOrg + "/network.habitat.relationship.spaceRelation/x",
			})
		}
		reply(map[string]any{"relations": relations})

	case "network.habitat.relationship.setUserRelation":
		uri, s, ok := existing()
		if !ok {
			return
		}
		s.users[str("subject")] = str("relation")
		reply(map[string]any{"uri": atSpace(uri) + "/x"})

	case "network.habitat.relationship.setSpaceRelation":
		uri, s, ok := existing()
		if !ok {
			return
		}
		subject, ok := canonical(str("subject"))
		if !ok {
			xrpcFail(w, 400, "InvalidRequest", "invalid subject")
			return
		}
		s.relations[subject+"|"+str("subjectRole")] = fakeSpaceRelation{
			subject, str("subjectRole"), str("relation"),
		}
		reply(map[string]any{"uri": atSpace(uri) + "/x"})

	case "com.atproto.space.listRecords":
		_, s, ok := existing()
		if !ok {
			return
		}
		if str("repo") != testOrg {
			reply(map[string]any{"records": []any{}})
			return
		}
		collection := str("collection")
		keys := make([]string, 0, len(s.records[collection]))
		for rkey := range s.records[collection] {
			keys = append(keys, rkey)
		}
		keys, next := page(keys)
		records := []map[string]any{}
		for _, rkey := range keys {
			records = append(records, map[string]any{
				"collection": collection, "rkey": rkey, "cid": "bafyfake",
				"value": s.records[collection][rkey],
			})
		}
		reply(map[string]any{"records": records, "cursor": next})

	case "com.atproto.space.applyWrites":
		_, s, ok := existing()
		if !ok {
			return
		}
		in := f.applied[len(f.applied)-1]
		if in.Validate {
			xrpcFail(w, 400, "MethodNotImplemented", "validate is not yet supported")
			return
		}
		if in.Repo != testOrg {
			xrpcFail(w, 400, "InvalidRequest", "can't write to other repo")
			return
		}
		results := []map[string]any{}
		for _, op := range in.Writes {
			_, action, _ := strings.Cut(op.Type, "#")
			if action != "create" && action != "update" {
				xrpcFail(w, 400, "InvalidRequest", fmt.Sprintf("unknown write type %q", op.Type))
				return
			}
			if s.records[op.Collection] == nil {
				s.records[op.Collection] = map[string]any{}
			}
			s.records[op.Collection][op.Rkey] = op.Value
			results = append(results, map[string]any{
				"$type": "com.atproto.space.applyWrites#" + action + "Result",
				"uri":   "x", "cid": "bafyfake",
			})
		}
		reply(map[string]any{"results": results})

	default:
		xrpcFail(w, 404, "MethodNotImplemented", nsid)
	}
}

func applyTiny(t *testing.T, c *Client) Summary {
	t.Helper()
	s, err := Apply(t.Context(), c, testOrg, buildTiny(t), io.Discard)
	require.NoError(t, err)
	return s
}

func TestApplyCreatesEverything(t *testing.T) {
	f, c := newFakePear(t)
	var log strings.Builder
	sum, err := Apply(t.Context(), c, testOrg, buildTiny(t), &log)
	require.NoError(t, err)

	require.Len(t, f.spaces, 7)
	require.Equal(t, 7, sum.SpacesCreated)
	require.Equal(t, 0, sum.SpacesExisting)

	team := f.space(SpaceRef{TypeTeam, "runtime"})
	require.Equal(t, PolicyRelationSpace, team.policyType)
	require.Equal(t, map[string]string{didAva: "manager", didMaria: "reader"}, team.users)

	priv := f.space(SpaceRef{TypeChannel, "C01PRIV"})
	require.Equal(t, PolicyMemberSpace, priv.policyType)
	require.Equal(t, map[string]fakeMember{
		didAva: {true, true}, didMaria: {true, true},
	}, priv.members)
	require.Contains(t, priv.records[CollectionThread], "1700000001")
	require.Contains(t, priv.records[TypeChannel+".info"], "self")
	require.Len(t, f.space(SpaceRef{TypeChannel, "C02PUB"}).members, 4)

	drive := f.space(SpaceRef{TypeDrive, "0ADRIVE1"})
	require.Len(t, drive.relations, 2)
	runtime := SpaceRef{TypeTeam, "runtime"}.URI(testOrg)
	require.Equal(t,
		fakeSpaceRelation{runtime, "reader", "writer"}, drive.relations[runtime+"|reader"])
	require.Len(t, drive.records[CollectionFile], 1)

	shared := f.space(SpaceRef{TypeSharedFile, "F2"})
	require.Len(t, shared.relations, 3)
	require.Equal(t, map[string]string{didSam: "reader"}, shared.users)
	require.Contains(t, shared.records[CollectionFile], "F2")

	project := f.space(SpaceRef{TypeProject, "INT"})
	require.Contains(t, project.records[CollectionIssue], "INT-1")
	require.Equal(t, "INT-1", project.records[CollectionIssue]["INT-1"].(map[string]any)["key"])

	// 2+4 members; 2+1 team users, 1 share, 2+3+1 space relations; 7 info + 5 documents.
	require.Equal(t, 6, sum.MembersAdded)
	require.Equal(t, 10, sum.RelationsSet)
	require.Equal(t, 11, sum.RecordsCreated)
	require.Equal(t, 0, sum.RecordsUpdated)
	require.Equal(t, 7+6+10+11, sum.Writes())
	require.Equal(t, 7, strings.Count(log.String(), "\n"), log.String())
	require.Contains(t, log.String(), "network.habitat.demo.slack.channel/C01PRIV")
}

func TestApplyTwiceWritesNothing(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	before := f.writeCalls()
	require.Positive(t, before)

	sum := applyTiny(t, c)
	require.Equal(t, before, f.writeCalls())
	require.Equal(t, 0, sum.Writes())
	require.Equal(t, 7, sum.SpacesExisting)
	require.Equal(t, 11, sum.RecordsUnchanged)
}

func TestApplyUpdatesChangedRecordOnly(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	thread := f.space(SpaceRef{TypeChannel, "C01PRIV"}).records[CollectionThread]["1700000001"]
	thread.(map[string]any)["text"] = "edited behind the seeder's back"
	f.applied = nil

	sum := applyTiny(t, c)
	require.Equal(t, 1, sum.RecordsUpdated)
	require.Equal(t, 0, sum.RecordsCreated)
	require.Equal(t, 1, sum.Writes())
	require.Len(t, f.applied, 1)
	require.Len(t, f.applied[0].Writes, 1)
	op := f.applied[0].Writes[0]
	require.Equal(t, "com.atproto.space.applyWrites#update", op.Type)
	require.Equal(t, CollectionThread, op.Collection)
	require.Equal(t, "1700000001", op.Rkey)
	require.Contains(t, op.Value["text"], "canary")
}

func TestApplyCreateWritesCarryTypeAndRepo(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	require.Len(t, f.applied, 7) // one applyWrites per space
	for _, in := range f.applied {
		require.Equal(t, testOrg, in.Repo)
		require.False(t, in.Validate)
		for _, op := range in.Writes {
			require.Equal(t, "com.atproto.space.applyWrites#create", op.Type)
			require.Equal(t, op.Collection, op.Value["$type"])
		}
	}
}

func TestApplyChangesRole(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	shared := f.space(SpaceRef{TypeSharedFile, "F2"})
	shared.users[didSam] = "writer"

	sum := applyTiny(t, c)
	require.Equal(t, 1, sum.RelationsSet)
	require.Equal(t, 1, sum.Writes())
	require.Equal(t, "reader", shared.users[didSam])
}

func TestApplyChangesSpaceRelationRole(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	drive := f.space(SpaceRef{TypeDrive, "0ADRIVE1"})
	sales := SpaceRef{TypeTeam, "sales"}.URI(testOrg)
	drive.relations[sales+"|reader"] = fakeSpaceRelation{sales, "reader", "manager"}

	sum := applyTiny(t, c)
	require.Equal(t, 1, sum.RelationsSet)
	require.Equal(t, "reader", drive.relations[sales+"|reader"].Relation)
}

func TestApplyRestoresMemberAccess(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	priv := f.space(SpaceRef{TypeChannel, "C01PRIV"})
	priv.members[didAva] = fakeMember{Read: true, Write: false}

	sum := applyTiny(t, c)
	require.Equal(t, 1, sum.MembersAdded)
	require.Equal(t, fakeMember{true, true}, priv.members[didAva])
}

func TestApplyLeavesExtrasAlone(t *testing.T) {
	f, c := newFakePear(t)
	applyTiny(t, c)
	priv := f.space(SpaceRef{TypeChannel, "C01PRIV"})
	priv.members["did:web:extra.test"] = fakeMember{true, false}
	team := f.space(SpaceRef{TypeTeam, "runtime"})
	team.users[testOrg] = "owner"
	team.records["network.habitat.other"] = map[string]any{"k": map[string]any{"a": "b"}}

	sum := applyTiny(t, c)
	require.Equal(t, 0, sum.Writes())
	require.Contains(t, priv.members, "did:web:extra.test")
	require.Equal(t, "owner", team.users[testOrg])
}

func TestApplyRejectsPolicyMismatch(t *testing.T) {
	f, c := newFakePear(t)
	uri := SpaceRef{TypeChannel, "C01PRIV"}.URI(testOrg)
	f.spaces[uri] = newFakeSpace(PolicyRelationSpace)

	_, err := Apply(t.Context(), c, testOrg, buildTiny(t), io.Discard)
	require.ErrorContains(t, err, "C01PRIV")
	require.ErrorContains(t, err, "policy")
	// Found before anything is written, to this space or any other.
	require.Equal(t, 0, f.writeCalls())
	require.Empty(t, f.spaces[uri].records)
}

func TestApplyChunksMembers(t *testing.T) {
	f, c := newFakePear(t)
	f.pageSize = 100
	space := Space{Ref: SpaceRef{TypeChannel, "CBIG"}, MemberSpace: true}
	for i := range 250 {
		space.Members = append(space.Members, fmt.Sprintf("did:web:u%03d.test", i))
	}
	d := &Desired{Spaces: []Space{space}}

	sum, err := Apply(t.Context(), c, testOrg, d, io.Discard)
	require.NoError(t, err)
	require.Equal(t, []int{100, 100, 50}, f.batches)
	require.Equal(t, 250, sum.MembersAdded)
	require.Len(t, f.space(space.Ref).members, 250)

	// The second run reads all 250 back across pages and adds nobody.
	sum, err = Apply(t.Context(), c, testOrg, d, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 0, sum.Writes())
}

func TestApplyStopsOnUnauthorized(t *testing.T) {
	f, c := newFakePear(t)
	c.Token = "wrong"
	_, err := Apply(t.Context(), c, testOrg, buildTiny(t), io.Discard)
	var xerr *XRPCError
	require.True(t, errors.As(err, &xerr), "%v", err)
	require.Equal(t, http.StatusUnauthorized, xerr.Status)
	require.Equal(t, "AuthMissing", xerr.Name)
	require.Empty(t, f.spaces)
}

// Pear returns a space relation's subject in the at:space/ form; the seeder
// compares it with the at:// form it builds.
func TestCanonicalSpaceURI(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"at:space form", "at:space/did:web:acme.test/network.habitat.demo.team/runtime",
			"at://did:web:acme.test/space/network.habitat.demo.team/runtime"},
		{"already canonical", "at://did:web:acme.test/space/network.habitat.demo.team/runtime",
			"at://did:web:acme.test/space/network.habitat.demo.team/runtime"},
		{"not a space uri", "did:web:ava.test", "did:web:ava.test"},
		{"truncated", "at:space/did:web:acme.test", "at:space/did:web:acme.test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, canonicalSpaceURI(tt.in))
		})
	}
}

// A space the first look missed (created meanwhile, or not shown to this
// session) still has its policy checked before anything is written into it.
func TestApplyChecksPolicyOfSpaceFoundOnCreate(t *testing.T) {
	f, c := newFakePear(t)
	uri := SpaceRef{TypeChannel, "C01PRIV"}.URI(testOrg)
	f.spaces[uri] = newFakeSpace(PolicyRelationSpace)
	f.hideOnce = map[string]bool{uri: true}

	_, err := Apply(t.Context(), c, testOrg, buildTiny(t), io.Discard)
	require.ErrorContains(t, err, "C01PRIV")
	require.ErrorContains(t, err, "policy")
	require.Empty(t, f.spaces[uri].records)
	require.Empty(t, f.spaces[uri].members)
	require.Empty(t, f.batches)
}

func TestApplyStopsAtSpaceItCannotRead(t *testing.T) {
	f, c := newFakePear(t)
	uri := SpaceRef{TypeChannel, "C01PRIV"}.URI(testOrg)
	f.spaces[uri] = newFakeSpace(PolicyMemberSpace)
	f.hidden = map[string]bool{uri: true}

	_, err := Apply(t.Context(), c, testOrg, buildTiny(t), io.Discard)
	require.ErrorContains(t, err, "C01PRIV")
	require.ErrorContains(t, err, "cannot read")
	require.Empty(t, f.spaces[uri].records)
	require.Empty(t, f.batches)
}
