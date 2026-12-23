package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	groupAdmin  syntax.DID = "did:plc:admin"
	groupMember syntax.DID = "did:plc:member"
	spaceOwner  syntax.DID = "did:plc:owner"

	notesType  = syntax.NSID("com.example.notes")
	secretType = syntax.NSID("com.example.secret")

	readEverything = "space:*?authority=*&action=read"
	readNotes      = "space:com.example.notes?authority=*&action=read"
)

// callerTokens verifies each of its tokens as a fixed caller.
type callerTokens map[string]authn.Caller

func (c callerTokens) VerifyToken(_ context.Context, token string) (authn.Caller, error) {
	caller, ok := c[token]
	if !ok {
		return nil, authn.ErrInvalidToken
	}
	return caller, nil
}

// fixture is a space holding one record that references one blob.
type fixture struct {
	space  habitat_syntax.SpaceURI
	record habitat_syntax.SpaceRecordURI
	blob   cid.Cid
}

// callerHost is pear's MCP server over real stores, with one group and one
// person who owns spaces. tokens may be added to while it runs.
type callerHost struct {
	url     string
	tokens  callerTokens
	servers *fakeConnectedServers
	group   syntax.DID
	// Spaces of the group: members may read shared, only admins adminOnly.
	shared, adminOnly fixture
	// Spaces of spaceOwner.
	notes, secret fixture
}

func setupCallerHost(t *testing.T) callerHost {
	t.Helper()
	ctx := t.Context()
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	blobs := spaces_testutil.NewTestBlobStore(t)
	queries := access.NewQueries(db)
	groups := atgrp.NewStore(db, store)
	_, enforcer, err := policies.NewHosted(
		store, memberspace.NewStore(db, nil),
		func(tx *gorm.DB) relationspace.AccessChecker { return queries.WithTx(tx) },
		managedspace.Disabled{}, groups, "did:web:pear.example.com",
	)
	require.NoError(t, err)
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	group, err := atgrp.NewProvisioner(db, store, hve).CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle: "gardeners", Creator: groupAdmin,
		About: atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	_, err = groups.CreateMembership(ctx, group, groupMember, []string{atgrp.MemberRole})
	require.NoError(t, err)

	fill := func(space habitat_syntax.SpaceURI, repo syntax.DID) fixture {
		c, _, err := blobs.PutBlob(ctx, "text/plain", []byte("blob of "+space.String()))
		require.NoError(t, err)
		record, _, err := store.PutRecord(
			ctx, space, repo, "network.habitat.note", "note",
			spaces_testutil.MustMarshalRecord(t, map[string]any{
				"$type": "network.habitat.note",
				"file": map[string]any{
					"$type": "blob", "ref": map[string]any{"$link": c.String()},
					"mimeType": "text/plain", "size": float64(1),
				},
			}),
		)
		require.NoError(t, err)
		return fixture{space: space, record: record, blob: c}
	}
	groupSpace := func(key habitat_syntax.SpaceKey, role string) fixture {
		space, err := groups.CreateSpace(ctx, group, notesType, key, spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{{
				Role: role, Read: true, Write: true,
				Permissions: []string{"space:" + notesType.String() + "?collection=*"},
			}},
		})
		require.NoError(t, err)
		return fill(space, group)
	}
	ownedSpace := func(spaceType syntax.NSID) fixture {
		space, err := store.CreateSpace(
			ctx, spaceOwner, spaceType, "self", spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		return fill(space, spaceOwner)
	}
	h := callerHost{
		tokens: callerTokens{}, servers: newFakeConnectedServers(), group: group,
		shared:    groupSpace("shared", atgrp.MemberRole),
		adminOnly: groupSpace("admin-only", atgrp.AdminRole),
		notes:     ownedSpace(notesType),
		secret:    ownedSpace(secretType),
	}

	// Search finds the record of every space, as an index that only knows
	// the caller's DID would for the owner of them all.
	found := &fakeBackend{id: "records"}
	for _, f := range []fixture{h.shared, h.adminOnly, h.notes, h.secret} {
		data, err := json.Marshal(search.RecordData{
			Space: f.space, Collection: "network.habitat.note", Value: map[string]any{"x": "y"},
		})
		require.NoError(t, err)
		found.results = append(found.results, fedsearch.Result{
			Kind: search.ResultKind, ID: f.record.String(), Title: "1", URL: f.record.String(),
			Snippet: "found", Data: data,
		})
	}
	svc, _ := newTestSearch(t, found)

	srv := New(
		h.tokens, store,
		authn.NewAccess(enforcer, queries, groups, authn.EnforceNarrowedAccountScopes()),
		h.servers,
		spaces.NewSpaceBlobs(store, blobs), newTestDirectory(),
		"https://habitat.example", "https://habitat.example/mcp", WithSearch(svc),
	)
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	h.url = httpServer.URL
	return h
}

// as connects to h as caller.
func (h callerHost) as(t *testing.T, caller authn.Caller) *mcp.ClientSession {
	t.Helper()
	h.tokens[t.Name()] = caller
	session, err := connectAs(t, t.Context(), h.url, t.Name())
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// requireReads checks that every way of reading a space over MCP agrees that
// session may read f, or may not.
func requireReads(t *testing.T, session *mcp.ClientSession, f fixture, want bool) {
	t.Helper()
	for name, call := range map[string]*mcp.CallToolParams{
		"get_record": {Name: "get_record", Arguments: map[string]any{"uri": f.record.String()}},
		"get_blob": {Name: "get_blob", Arguments: map[string]any{
			"space": f.space.String(), "cid": f.blob.String(),
		}},
	} {
		res, err := session.CallTool(t.Context(), call)
		require.NoError(t, err)
		require.Equal(t, want, !res.IsError, "%s of %s: %+v", name, f.space, res)
	}
	for name, uri := range map[string]string{
		"record resource": recordResourceURI(f.record.String()),
		"blob resource":   blobResourceURI(f.space, f.blob),
	} {
		_, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
		require.Equal(t, want, err == nil, "%s of %s: %v", name, f.space, err)
	}
}

func resultURLs(out getContextOutput) []string {
	urls := []string{}
	for _, r := range out.Results {
		urls = append(urls, r.URL)
	}
	return urls
}

func TestMCPServerGroupSessionReadsWithinScopesAndRoles(t *testing.T) {
	h := setupCallerHost(t)
	session := func(authorizer syntax.DID, scopes ...string) authn.Caller {
		return authn.GroupSession{
			Group: h.group, Authorizer: authorizer, Scopes: scope.Granted(scopes, h.group),
		}
	}

	t.Run("a member's session reads what their roles do", func(t *testing.T) {
		s := h.as(t, session(groupMember, readEverything))
		requireReads(t, s, h.shared, true)
		requireReads(t, s, h.adminOnly, false)
	})
	t.Run("an admin's session reads more", func(t *testing.T) {
		s := h.as(t, session(groupAdmin, readEverything))
		requireReads(t, s, h.adminOnly, true)
	})
	t.Run("narrow scopes limit even an admin's session", func(t *testing.T) {
		s := h.as(
			t,
			session(groupAdmin, "atproto", "space:com.example.secret?authority=*&action=read"),
		)
		requireReads(t, s, h.shared, false)
		requireReads(t, s, h.adminOnly, false)
	})
	t.Run("a session without space scopes reads nothing", func(t *testing.T) {
		requireReads(t, h.as(t, session(groupAdmin, "atproto")), h.shared, false)
	})
	t.Run("a session of someone who is not a member reads nothing", func(t *testing.T) {
		requireReads(t, h.as(t, session(spaceOwner, readEverything)), h.shared, false)
	})
	t.Run("the group's bare account reads nothing", func(t *testing.T) {
		requireReads(t, h.as(t, authn.Account{
			DID: h.group, Scopes: scope.Granted([]string{readEverything}, h.group),
		}), h.shared, false)
	})
	t.Run("a session does not search across spaces", func(t *testing.T) {
		res, err := h.as(t, session(groupMember, readEverything)).CallTool(
			t.Context(),
			&mcp.CallToolParams{Name: "get_context", Arguments: map[string]any{"query": "x"}},
		)
		require.NoError(t, err)
		require.True(t, res.IsError, "%+v", res)
	})
}

func TestMCPServerPersonalTokenReadsWithinScopes(t *testing.T) {
	h := setupCallerHost(t)
	account := func(scopes ...string) authn.Caller {
		return authn.Account{DID: spaceOwner, Scopes: scope.Granted(scopes, spaceOwner)}
	}

	t.Run("a narrow token reads only what it names", func(t *testing.T) {
		s := h.as(t, account("atproto", readNotes))
		requireReads(t, s, h.notes, true)
		requireReads(t, s, h.secret, false)

		out, err := callGetContext(t, s, map[string]any{"query": "x"})
		require.NoError(t, err)
		require.Equal(t, []string{h.notes.record.String()}, resultURLs(out))
	})
	t.Run("a token reading every space reads what the person may", func(t *testing.T) {
		s := h.as(t, account("atproto", readEverything))
		requireReads(t, s, h.notes, true)
		requireReads(t, s, h.secret, true)
		requireReads(t, s, h.shared, false)
	})
}

// TestMCPServerUnscopedTokenReadsAsThePerson checks that MCP clients, which
// are told of no scope to request, keep reading what their person may.
func TestMCPServerUnscopedTokenReadsAsThePerson(t *testing.T) {
	h := setupCallerHost(t)
	s := h.as(t, authn.Account{DID: spaceOwner, Unscoped: true})
	requireReads(t, s, h.notes, true)
	requireReads(t, s, h.secret, true)
	requireReads(t, s, h.shared, false)

	out, err := callGetContext(t, s, map[string]any{"query": "x"})
	require.NoError(t, err)
	require.Equal(
		t, []string{h.notes.record.String(), h.secret.record.String()}, resultURLs(out),
	)
}

// TestMCPServerGroupSessionReachesNoConnectedApps checks that a group's
// session does not act through apps the group's own account could reach, as
// a member of another org.
func TestMCPServerGroupSessionReachesNoConnectedApps(t *testing.T) {
	h := setupCallerHost(t)
	h.servers.connect(h.group, testOrg, "cloudflare", newFakeMCPServer(t).URL, "")
	s := h.as(t, authn.GroupSession{
		Group: h.group, Authorizer: groupAdmin,
		Scopes: scope.Granted([]string{readEverything}, h.group),
	})
	require.NotContains(t, toolNames(t, s), "cloudflare:ping")
	for _, params := range []*mcp.CallToolParams{
		{Name: "cloudflare:ping"},
		{Name: "call_tool", Arguments: map[string]any{"name": "cloudflare:ping"}},
	} {
		res, err := s.CallTool(t.Context(), params)
		require.True(t, err != nil || res.IsError, "%s: %+v", params.Name, res)
	}
}

// TestMCPServerChecksEachRequestsToken checks that a session opened with one
// token is not a way to read with another of the same account.
func TestMCPServerChecksEachRequestsToken(t *testing.T) {
	h := setupCallerHost(t)
	h.tokens["wide"] = authn.Account{
		DID: spaceOwner, Scopes: scope.Granted([]string{readEverything}, spaceOwner),
	}
	h.tokens["narrow"] = authn.Account{
		DID: spaceOwner, Scopes: scope.Granted([]string{readNotes}, spaceOwner),
	}
	header := http.Header{"Authorization": {"Bearer wide"}}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   h.url + Path + "/" + testOrg.String(),
		HTTPClient: &http.Client{Transport: bearerTransport{header: header}},
		// No stream held open, so nothing reads header while it changes.
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	requireReads(t, session, h.secret, true)

	header.Set("Authorization", "Bearer narrow")
	requireReads(t, session, h.secret, false)
	requireReads(t, session, h.notes, true)
}
