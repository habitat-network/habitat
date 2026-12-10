package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"

	"github.com/ipfs/go-cid"

	"github.com/stretchr/testify/require"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeConnectedServers is an in-memory stand-in for mcpgateway.Store,
// satisfying ConnectedServers.
type fakeConnectedServers struct {
	servers    map[syntax.DID][]*mcpgateway.Server // member -> servers
	downstream map[serverKey]*mcpgateway.Downstream
	// unreachable servers fail to resolve.
	unreachable map[mcpgateway.ServerName]error
}

// serverKey identifies a server: its name is only unique within its org.
type serverKey struct {
	org  syntax.DID
	name mcpgateway.ServerName
}

func newFakeConnectedServers() *fakeConnectedServers {
	return &fakeConnectedServers{
		servers:     make(map[syntax.DID][]*mcpgateway.Server),
		downstream:  make(map[serverKey]*mcpgateway.Downstream),
		unreachable: make(map[mcpgateway.ServerName]error),
	}
}

// connect connects member to orgID's server name at url, sending headers.
func (f *fakeConnectedServers) connect(
	member syntax.DID, orgID syntax.DID, name mcpgateway.ServerName, url string,
	headers map[string]string,
) {
	f.servers[member] = append(f.servers[member], &mcpgateway.Server{OrgID: orgID, Name: name})
	f.downstream[serverKey{orgID, name}] = &mcpgateway.Downstream{URL: url, Headers: headers}
}

func (f *fakeConnectedServers) ListConnectedServers(
	_ context.Context, did syntax.DID, orgID syntax.DID,
) ([]*mcpgateway.Server, error) {
	var out []*mcpgateway.Server
	for _, server := range f.servers[did] {
		if server.OrgID == orgID {
			out = append(out, server)
		}
	}
	return out, nil
}

func (f *fakeConnectedServers) Downstream(
	_ context.Context, _ syntax.DID, orgID syntax.DID, name mcpgateway.ServerName,
) (*mcpgateway.Downstream, error) {
	if err, ok := f.unreachable[name]; ok {
		return nil, err
	}
	d, ok := f.downstream[serverKey{orgID, name}]
	if !ok {
		return nil, mcpgateway.ErrNotConnected
	}
	return d, nil
}

// newFakeMCPServer stands in for a downstream MCP server the caller has
// connected to, exposing a "ping" tool and an "echo" tool, plus the resources
// and prompt of addFakeResourcesAndPrompts.
//
// If authorization is given, requests without it as their Authorization
// header are refused.
func newFakeMCPServer(t *testing.T, authorization ...string) *httptest.Server {
	t.Helper()
	impl := &mcp.Implementation{Name: "fake-downstream-mcp", Version: "0.1.0"}
	srv := mcp.NewServer(impl, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ping",
		Description: "Replies with pong.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct {
		Message string `json:"message"`
	}, error) {
		return nil, struct {
			Message string `json:"message"`
		}{Message: "pong"}, nil
	})
	type echoInput struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "echo",
		Description: "Echoes text, failing on an empty one.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
		if in.Text == "" {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "nothing to echo"}},
			}, nil, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: in.Text}},
		}, nil, nil
	})
	addFakeResourcesAndPrompts(srv)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(authorization) > 0 && r.Header.Get("Authorization") != authorization[0] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newConnectedServerTestServer starts pear's MCP server, with servers as the
// caller's connected servers.
func newConnectedServerTestServer(
	t *testing.T,
	servers mcpgateway.ConnectedServers,
) *httptest.Server {
	t.Helper()
	spacesStore, permStore := setupStores(t)
	srv := New(
		fakeTokens{},
		spacesStore,
		enforcerFor(t, spacesStore, permStore),
		servers,
		nil,
		newTestDirectory(),
		"https://habitat.example",
		"https://habitat.example/mcp",
	)
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	result, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	names := make([]string, len(result.Tools))
	for i, tool := range result.Tools {
		names[i] = tool.Name
	}
	return names
}

func TestMCPServerToolsList_MergesConnectedServerTools(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "cloudflare", fake.URL, nil)
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	names := toolNames(t, session)
	require.Contains(t, names, "get_record")
	require.Contains(t, names, "cloudflare:ping")
}

func TestMCPServerToolsList_SkipsUnreachableConnectedServer(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "cloudflare", fake.URL, nil)
	servers.connect(caller, testOrg, "broken", fake.URL, nil)
	servers.unreachable["broken"] = errors.New("token refresh failed")
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	names := toolNames(t, session)
	require.Contains(t, names, "cloudflare:ping")
	require.NotContains(t, names, "broken:ping")
}

func TestMCPServerToolsList_NoConnectedServers(t *testing.T) {
	ctx := t.Context()
	httpServer := newConnectedServerTestServer(t, nil)

	session, err := connectAs(t, ctx, httpServer.URL, "did:plc:caller")
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	require.Equal(t, []string{"get_blob", "get_record"}, toolNames(t, session))
}

func TestMCPServerToolsCall_ProxiesToConnectedServer(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "cloudflare", fake.URL, nil)
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cloudflare:ping"})
	require.NoError(t, err)
	require.False(t, result.IsError, "%+v", result)
	require.Equal(t, map[string]any{"message": "pong"}, result.StructuredContent)
}

func TestMCPServerToolsCall_UnknownNamespacedToolFallsThrough(t *testing.T) {
	ctx := t.Context()
	httpServer := newConnectedServerTestServer(t, newFakeConnectedServers())

	session, err := connectAs(t, ctx, httpServer.URL, "did:plc:caller")
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "unknown-server:ping"})
	require.Error(t, err)
}

func TestMCPServerTools_OAuthServer(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	// The downstream server rejects calls without the caller's token.
	protected := newFakeMCPServer(t, "Bearer secret")

	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "linear", protected.URL,
		map[string]string{"Authorization": "Bearer secret"})
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	require.Contains(t, toolNames(t, session), "linear:ping")
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "linear:ping"})
	require.NoError(t, err)
	require.False(t, res.IsError)
}

// The endpoint of one org offers only that org's connected servers' tools, and
// calls go to that org's server even when another of the caller's orgs has one
// of the same name.
func TestMCPServerTools_ScopedToEndpointOrg(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")
	otherOrg := syntax.DID("did:plc:other-org")

	ours := newFakeMCPServer(t, "Bearer ours")
	theirs := newFakeMCPServer(t, "Bearer theirs")
	servers := newFakeConnectedServers()
	servers.connect(caller, otherOrg, "github", theirs.URL,
		map[string]string{"Authorization": "Bearer theirs"})
	servers.connect(caller, otherOrg, "slack", theirs.URL,
		map[string]string{"Authorization": "Bearer theirs"})
	servers.connect(caller, testOrg, "github", ours.URL,
		map[string]string{"Authorization": "Bearer ours"})
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	names := toolNames(t, session)
	require.Equal(t, 1, countOf(names, "github:ping"), names)
	require.NotContains(t, names, "slack:ping")

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "github:ping"})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res)
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "slack:ping"})
	require.Error(t, err)
}

func countOf(names []string, name string) int {
	n := 0
	for _, got := range names {
		if got == name {
			n++
		}
	}
	return n
}

// Arguments reach the connected server as given, and its results, including
// tool errors, come back as it sent them.
func TestMCPServerToolsCall_PassesThroughArgumentsAndToolErrors(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "cloudflare", fake.URL, nil)
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "cloudflare:echo", Arguments: map[string]any{"text": "hello"},
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "hello", res.Content[0].(*mcp.TextContent).Text)

	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "cloudflare:echo", Arguments: map[string]any{"text": ""},
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, "nothing to echo", res.Content[0].(*mcp.TextContent).Text)

	// A tool the connected server doesn't have is its error to report.
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "cloudflare:nope"})
	require.Error(t, err)
}

// A call to a connected server pear can't reach on the caller's behalf (say
// their sign-in expired) fails, without affecting pear's own tools.
func TestMCPServerToolsCall_UnreachableConnectedServer(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "linear", fake.URL, nil)
	servers.unreachable["linear"] = mcpgateway.ErrNotConnected
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "linear:ping"})
	require.ErrorContains(t, err, "not connected")
	require.Contains(t, toolNames(t, session), "get_record")
}

// Connected servers' tools are listed in the order the servers are, however
// long each takes to list.
func TestMCPServerToolsList_KeepsServerOrder(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")

	servers := newFakeConnectedServers()
	names := []mcpgateway.ServerName{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for _, name := range names {
		servers.connect(caller, testOrg, name, newFakeMCPServer(t).URL, nil)
	}
	httpServer := newConnectedServerTestServer(t, servers)

	session, err := connectAs(t, ctx, httpServer.URL, caller.String())
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	var pings []string
	for _, name := range toolNames(t, session) {
		if strings.HasSuffix(name, ":ping") {
			pings = append(pings, name)
		}
	}
	want := make([]string, len(names))
	for i, name := range names {
		want[i] = string(name) + ":ping"
	}
	require.Equal(t, want, pings)
}

func TestValidOutputSchema(t *testing.T) {
	object := map[string]any{"type": "object"}
	require.Equal(t, object, validOutputSchema(object))
	require.Nil(t, validOutputSchema(nil))
	require.Nil(t, validOutputSchema(map[string]any{"type": "array"}))
	require.Nil(t, validOutputSchema(map[string]any{"anyOf": []any{object}}))
}

func TestObjectOrNil(t *testing.T) {
	object := map[string]any{"a": 1}
	require.Equal(t, object, objectOrNil(object))
	require.Nil(t, objectOrNil(nil))
	require.Nil(t, objectOrNil([]any{object}))
	require.Nil(t, objectOrNil("text"))
}

// scopeFixture is a host whose group has a docs space only its admins read,
// in which admin and the group each wrote a record, a notes space its
// members read, with a record of admin's, and admin's own personal space,
// with one record. Each record references its own blob. Its server verifies
// the tokens named below.
type scopeFixture struct {
	host   testHost
	tokens fakeTokens
	blobs  BlobGetter
	server *httptest.Server

	docs     habitat_syntax.SpaceURI
	notes    habitat_syntax.SpaceURI
	personal habitat_syntax.SpaceURI

	// mine is admin's record in docs, theirs the group's, note admin's in
	// notes, and private admin's record in personal. missing is in docs but
	// was never written.
	mine, theirs, note, private, missing habitat_syntax.SpaceRecordURI
	// The blob each record references, and one no record does.
	mineBlob, theirsBlob, privateBlob, missingBlob cid.Cid
}

const (
	// orgToken is an MCP client's token for admin, bound to the group and
	// reading every space of the group.
	orgToken = "org"
	// selfToken is the same reading only admin's own repo in them.
	selfToken = "self"
	// docsToken is the same reading only the group's docs spaces.
	docsToken = "docs"
	// groupToken is the group's own session, which admin authorized,
	// reading every space.
	groupToken = "group"
	// memberGroupToken is the group's own session, which a plain member
	// authorized, reading every space.
	memberGroupToken = "member-group"
)

const (
	// docsType is the type of the group's docs space.
	docsType = syntax.NSID("network.habitat.docs")
	// member holds only the member role in the fixture's group.
	member = syntax.DID("did:plc:member")
)

func setupScopeFixture(t *testing.T) scopeFixture {
	t.Helper()
	ctx := t.Context()
	h := setupHost(t)
	f := scopeFixture{host: h}

	var err error
	f.docs, err = h.groups.CreateSpace(ctx, h.group, docsType, "docs", spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true, Write: true}},
	})
	require.NoError(t, err)
	notesPolicy := spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: atgrp.MemberRole, Read: true,
			Permissions: []string{"space:network.habitat.notes?action=read"},
		}},
	}
	f.notes, err = h.groups.CreateSpace(ctx, h.group, "network.habitat.notes", "notes", notesPolicy)
	require.NoError(t, err)
	_, err = h.groups.CreateMembership(ctx, h.group, member, []string{atgrp.MemberRole})
	require.NoError(t, err)
	// Both confirm their memberships, so search counts them as members.
	for _, did := range []syntax.DID{h.admin, member} {
		_, _, err = h.spaces.PutRecord(
			ctx, atgrp.MembersSpace(h.group), did, atgrp.ConfirmationCollection, "self",
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpConfirmation{
				CreatedAt: "2026-12-01T00:00:00Z",
			}),
		)
		require.NoError(t, err)
	}
	f.personal, err = h.spaces.CreateSpace(
		ctx, h.admin, "network.habitat.space.type", "personal",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	blobStore := spaces_testutil.NewTestBlobStore(t)
	put := func(
		space habitat_syntax.SpaceURI, repo syntax.DID, rkey syntax.RecordKey,
	) (habitat_syntax.SpaceRecordURI, cid.Cid) {
		c, _, err := blobStore.PutBlob(ctx, "text/plain", []byte("blob of "+string(rkey)))
		require.NoError(t, err)
		uri, _, err := h.spaces.PutRecord(ctx, space, repo, "network.habitat.note", rkey,
			spaces_testutil.MustMarshalRecord(t, map[string]any{
				"$type": "network.habitat.note",
				"text":  "garden " + string(rkey),
				"file": map[string]any{
					"$type":    "blob",
					"ref":      map[string]any{"$link": c.String()},
					"mimeType": "text/plain",
					"size":     float64(1),
				},
			}),
		)
		require.NoError(t, err)
		return uri, c
	}
	f.mine, f.mineBlob = put(f.docs, h.admin, "mine")
	f.theirs, f.theirsBlob = put(f.docs, h.group, "theirs")
	f.note, _ = put(f.notes, h.admin, "note")
	f.private, f.privateBlob = put(f.personal, h.admin, "private")
	f.missing = habitat_syntax.ConstructSpaceRecordURI(
		f.docs, h.admin, "network.habitat.note", "missing",
	)
	f.missingBlob, err = cid.Decode("bafkreigh2akiscaildcqabsyg3dfr6chu3fgpregiymsck7e7aqa4s52zy")
	require.NoError(t, err)

	f.tokens = fakeTokens{access: h.access, sessions: map[string]authn.MCPSession{
		orgToken: scopedSession(h.access, h.admin, h.group,
			"space:*?authority="+h.group.String()+"&action=read"),
		selfToken: scopedSession(h.access, h.admin, h.group,
			"space:*?authority="+h.group.String()+"&action=read_self"),
		docsToken: scopedSession(h.access, h.admin, h.group,
			"space:"+docsType.String()+"?authority="+h.group.String()+"&action=read"),
		groupToken:       scopedGroupSession(h.access, h.group, h.admin, readEverything),
		memberGroupToken: scopedGroupSession(h.access, h.group, member, readEverything),
	}}
	f.blobs = spaces.NewSpaceBlobs(h.spaces, blobStore)
	f.server = f.serve(t)
	return f
}

// serve starts pear's MCP server over the fixture's host with opts.
func (f scopeFixture) serve(t *testing.T, opts ...Option) *httptest.Server {
	t.Helper()
	srv := New(
		f.tokens, f.host.spaces, f.host.enforcer, newFakeConnectedServers(), f.blobs,
		f.host.dir, "https://habitat.example", "https://habitat.example/mcp", opts...,
	)
	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)
	return server
}

// scopedSession is an MCP client's session for actor bound to org, granted
// raws and checked against access.
func scopedSession(
	access *authn.Access, actor, org syntax.DID, raws ...string,
) authn.MCPSession {
	s := boundSession(actor, org, raws...)
	s.Caller = access.ScopedAccount(actor, scope.Granted(raws, actor))
	return s
}

// scopedGroupSession is group's session, authorized by authorizer, granted
// raws and checked against access.
func scopedGroupSession(
	access *authn.Access, group, authorizer syntax.DID, raws ...string,
) authn.MCPSession {
	s := groupSession(group, authorizer, raws...)
	s.Caller = access.GroupSession(group, authorizer, scope.Granted(raws, group))
	return s
}

// getRecord reads uri with token through the get_record tool and through the
// record resource, requires both to agree, and returns the record's value,
// or the error both returned.
func (f scopeFixture) getRecord(
	t *testing.T, token string, uri habitat_syntax.SpaceRecordURI,
) (map[string]any, string) {
	t.Helper()
	session := connectTo(t, f.server.URL, f.host.group, token)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_record", Arguments: map[string]any{"uri": uri.String()},
	})
	require.NoError(t, err)
	resource, resErr := session.ReadResource(t.Context(), &mcp.ReadResourceParams{
		URI: recordResourceURI(uri.String()),
	})
	if result.IsError {
		require.Error(t, resErr, "the tool refused %s but the resource did not", uri)
		require.Len(t, result.Content, 1)
		text, ok := result.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		require.Contains(t, resErr.Error(), text.Text)
		return nil, text.Text
	}
	require.NoError(t, resErr, "the resource refused %s but the tool did not", uri)
	var fromResource map[string]any
	require.NoError(t, json.Unmarshal([]byte(resource.Contents[0].Text), &fromResource))
	value, ok := result.StructuredContent.(map[string]any)["value"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, fromResource["text"], value["text"])
	return value, ""
}

// getBlob reads the blob c of space with token through the get_blob tool and
// through the blob resource, requires both to agree, and returns its text, or
// the error both returned.
func (f scopeFixture) getBlob(
	t *testing.T, token string, space habitat_syntax.SpaceURI, c cid.Cid,
) (string, string) {
	t.Helper()
	session := connectTo(t, f.server.URL, f.host.group, token)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_blob", Arguments: map[string]any{"space": space.String(), "cid": c.String()},
	})
	require.NoError(t, err)
	resource, resErr := session.ReadResource(t.Context(), &mcp.ReadResourceParams{
		URI: blobResourceURI(space, c),
	})
	if result.IsError {
		require.Error(t, resErr, "the tool refused %s but the resource did not", c)
		var rpcErr *jsonrpc.Error
		require.ErrorAs(t, resErr, &rpcErr)
		require.EqualValues(t, jsonrpc.CodeInvalidParams, rpcErr.Code, "not found")
		text, ok := result.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		return "", text.Text
	}
	require.NoError(t, resErr, "the resource refused %s but the tool did not", c)
	embedded, ok := result.Content[0].(*mcp.EmbeddedResource)
	require.True(t, ok)
	require.Equal(t, resource.Contents[0].Text, embedded.Resource.Text)
	return embedded.Resource.Text, ""
}

func TestGetRecordNeedsSpaceScope(t *testing.T) {
	f := setupScopeFixture(t)
	_, notFound := f.getRecord(t, orgToken, f.missing)
	require.NotEmpty(t, notFound)

	t.Run("a token reads a record in a space of its org", func(t *testing.T) {
		value, refused := f.getRecord(t, orgToken, f.theirs)
		require.Empty(t, refused)
		require.Equal(t, "garden theirs", value["text"])
	})

	t.Run("the same token is refused another authority's space as not found", func(t *testing.T) {
		_, refused := f.getRecord(t, orgToken, f.private)
		require.Equal(t, notFound, refused)
	})

	t.Run("a read_self token reads only its own repo", func(t *testing.T) {
		value, refused := f.getRecord(t, selfToken, f.mine)
		require.Empty(t, refused)
		require.Equal(t, "garden mine", value["text"])

		_, refused = f.getRecord(t, selfToken, f.theirs)
		require.Equal(t, notFound, refused)
	})

	t.Run("a group session can't read its authorizer's personal space", func(t *testing.T) {
		value, refused := f.getRecord(t, groupToken, f.theirs)
		require.Empty(t, refused)
		require.Equal(t, "garden theirs", value["text"])

		_, refused = f.getRecord(t, groupToken, f.private)
		require.Equal(t, notFound, refused)
	})
}

func TestGetBlobNeedsSpaceScope(t *testing.T) {
	f := setupScopeFixture(t)
	_, notFound := f.getBlob(t, orgToken, f.docs, f.missingBlob)
	require.NotEmpty(t, notFound)

	t.Run("a token reads a blob in a space of its org", func(t *testing.T) {
		text, refused := f.getBlob(t, orgToken, f.docs, f.theirsBlob)
		require.Empty(t, refused)
		require.Equal(t, "blob of theirs", text)
	})

	t.Run("the same token is refused another authority's space as not found", func(t *testing.T) {
		_, refused := f.getBlob(t, orgToken, f.personal, f.privateBlob)
		require.Equal(t, notFound, refused)
	})

	t.Run("a read_self token reads only its own repo's blobs", func(t *testing.T) {
		text, refused := f.getBlob(t, selfToken, f.docs, f.mineBlob)
		require.Empty(t, refused)
		require.Equal(t, "blob of mine", text)

		_, refused = f.getBlob(t, selfToken, f.docs, f.theirsBlob)
		require.Equal(t, notFound, refused)
	})

	t.Run("a group session can't read its authorizer's personal space", func(t *testing.T) {
		text, refused := f.getBlob(t, groupToken, f.docs, f.theirsBlob)
		require.Empty(t, refused)
		require.Equal(t, "blob of theirs", text)

		_, refused = f.getBlob(t, groupToken, f.personal, f.privateBlob)
		require.Equal(t, notFound, refused)
	})
}
