package mcpserver

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// groupSessionToken is the token [fakeTokens] verifies as a session of testOrg
// with no scopes, authorized by an account that is not one of its members.
const groupSessionToken = "group-session"

// fakeTokens is a TokenVerifier fake standing in for
// oauthserver.OAuthServer: groupSessionToken verifies as a group session, a
// token that is a DID as that account, and "invalid" or an empty token as
// nobody.
type fakeTokens struct{}

func (fakeTokens) VerifyToken(_ context.Context, token string) (authn.Caller, error) {
	if token == "" || token == "invalid" {
		return nil, authn.ErrInvalidToken
	}
	if token == groupSessionToken {
		return authn.GroupSession{Group: testOrg, Authorizer: "did:plc:former"}, nil
	}
	return authn.Account{DID: syntax.DID(token)}, nil
}

// bearerTransport adds a static bearer token to every outgoing request, so
// tests can drive the MCP client as a specific authenticated caller.
type bearerTransport struct {
	token string
	// header is added to every request too.
	header http.Header
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	for k, v := range t.header {
		req.Header[k] = v
	}
	return http.DefaultTransport.RoundTrip(req)
}

// switchingTransport authorizes each request with whatever token points at
// when it is sent.
type switchingTransport struct{ token *string }

func (t switchingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return bearerTransport{token: *t.token}.RoundTrip(req)
}

// setupStores builds a spaces.Store and the access queries over the same
// throwaway DB, as pear wires them together.
func setupStores(t *testing.T) (*spaces.Store, *access.Queries) {
	t.Helper()
	db := pear_testutil.NewPearDB(t)
	spacesStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	return spacesStore, access.NewQueries(db)
}

// enforcerFor returns the space policy enforcer over spacesStore and queries.
func enforcerFor(t *testing.T, spacesStore *spaces.Store, queries *access.Queries) SpaceAuthorizer {
	t.Helper()
	db := db_testutil.NewDB(t, memberspace.Models())
	_, enforcer, err := policies.NewHosted(
		spacesStore,
		memberspace.NewStore(db, nil),
		func(tx *gorm.DB) relationspace.AccessChecker { return queries.WithTx(tx) },
		managedspace.Disabled{},
		atgrp.NewStore(db, spacesStore),
		"did:web:pear.example.com",
	)
	require.NoError(t, err)
	return enforcer
}

// testOrg is the org every test client connects to the MCP server as scoped to.
const testOrg = syntax.DID("did:plc:org")

// testOrgHandle is a handle that resolves to testOrg in newTestDirectory.
const testOrgHandle = syntax.Handle("org.example.com")

// newTestDirectory returns an identity directory knowing testOrg by DID and handle.
func newTestDirectory() identity.Directory {
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: testOrg, Handle: testOrgHandle})
	return dir
}

// connectAs connects to testOrg's MCP endpoint on the server at serverURL.
func connectAs(
	t *testing.T,
	ctx context.Context,
	serverURL string,
	token string,
) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   serverURL + Path + "/" + testOrg.String(),
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
	}, nil)
}

func TestMCPServerGetRecordTool(t *testing.T) {
	ctx := t.Context()
	spacesStore, queries := setupStores(t)

	owner := syntax.DID("did:plc:owner")
	other := syntax.DID("did:plc:other")
	collection := syntax.NSID("network.habitat.example")

	spaceURI, err := spacesStore.CreateSpace(
		ctx,
		owner,
		syntax.NSID("network.habitat.space.type"),
		habitat_syntax.SpaceKey("test"),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	recordURI, _, err := spacesStore.PutRecord(
		ctx, spaceURI, owner, collection, "abc123",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"hello": "world"}),
	)
	require.NoError(t, err)

	srv := New(
		fakeTokens{},
		spacesStore,
		enforcerFor(t, spacesStore, queries),
		nil,
		nil,
		newTestDirectory(),
		"https://habitat.example",
		"https://habitat.example/mcp",
	)
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	t.Run("owner can read their own record", func(t *testing.T) {
		session, err := connectAs(t, ctx, httpServer.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_record",
			Arguments: map[string]any{"uri": recordURI.String()},
		})
		require.NoError(t, err)
		require.False(t, result.IsError, "%+v", result)
		require.Equal(t, map[string]any{
			"uri":   recordURI.String(),
			"value": map[string]any{"hello": "world"},
		}, result.StructuredContent)
	})

	t.Run("tool also returns an embedded resource", func(t *testing.T) {
		session, err := connectAs(t, ctx, httpServer.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_record",
			Arguments: map[string]any{"uri": recordURI.String()},
		})
		require.NoError(t, err)
		require.Len(t, result.Content, 1)
		embedded, ok := result.Content[0].(*mcp.EmbeddedResource)
		require.True(t, ok)
		require.Equal(t, &mcp.ResourceContents{
			URI:      recordResourceURI(recordURI.String()),
			MIMEType: "application/json",
			Text:     `{"hello":"world"}`,
		}, embedded.Resource)
	})

	t.Run("record resource is readable by the owner only", func(t *testing.T) {
		uri := recordResourceURI(recordURI.String())
		session, err := connectAs(t, ctx, httpServer.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()
		res, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		require.NoError(t, err)
		require.Equal(t, []*mcp.ResourceContents{{
			URI: uri, MIMEType: "application/json", Text: `{"hello":"world"}`,
		}}, res.Contents)

		otherSession, err := connectAs(t, ctx, httpServer.URL, other.String())
		require.NoError(t, err)
		defer func() { _ = otherSession.Close() }()
		_, err = otherSession.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		require.Error(t, err)
	})

	t.Run("non-owner without a grant is rejected", func(t *testing.T) {
		session, err := connectAs(t, ctx, httpServer.URL, other.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_record",
			Arguments: map[string]any{"uri": recordURI.String()},
		})
		require.NoError(t, err)
		require.True(t, result.IsError)
	})

	t.Run("invalid uri is rejected", func(t *testing.T) {
		session, err := connectAs(t, ctx, httpServer.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_record",
			Arguments: map[string]any{"uri": "not-a-uri"},
		})
		require.NoError(t, err)
		require.True(t, result.IsError)
	})

	t.Run("unauthenticated request is rejected", func(t *testing.T) {
		_, err := connectAs(t, ctx, httpServer.URL, "")
		require.Error(t, err)
	})
}

func TestMCPServerInstructions(t *testing.T) {
	ctx := t.Context()
	owner := syntax.DID("did:plc:owner")
	servers := newFakeConnectedServers()
	svc, _ := newTestSearch(t)
	httpServer := newContextTestServer(t, servers, WithSearch(svc))

	t.Run("instructions and description say when to search", func(t *testing.T) {
		session, err := connectAs(t, ctx, httpServer.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()

		require.Equal(t, serverInstructions, session.InitializeResult().Instructions)
		tools, err := session.ListTools(ctx, nil)
		require.NoError(t, err)
		idx := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool {
			return tool.Name == "get_context"
		})
		require.NotEqual(t, -1, idx)
		require.Equal(t, getContextDescription, tools.Tools[idx].Description)
	})

	// textSeen connects with header set to TextOverridesHeader and returns
	// the instructions and get_context description the session sees.
	textSeen := func(
		t *testing.T, serverURL, header string,
	) (instructions, description string, err error) {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: serverURL + Path + "/" + testOrg.String(),
			HTTPClient: &http.Client{Transport: bearerTransport{
				token: owner.String(), header: http.Header{TextOverridesHeader: {header}},
			}},
		}, nil)
		if err != nil {
			return "", "", err
		}
		defer func() { _ = session.Close() }()
		tools, err := session.ListTools(ctx, nil)
		require.NoError(t, err)
		idx := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool {
			return tool.Name == "get_context"
		})
		require.NotEqual(t, -1, idx)
		return session.InitializeResult().Instructions, tools.Tools[idx].Description, nil
	}
	text := func(s string) *string { return &s }
	custom := TextOverrides{
		Instructions:       text("custom instructions"),
		ContextDescription: text("custom description"),
	}

	t.Run("text overrides apply when enabled", func(t *testing.T) {
		overridable := newContextTestServer(t, servers, WithSearch(svc), WithTextOverrides())

		instructions, description, err := textSeen(t, overridable.URL, mustEncode(t, custom))
		require.NoError(t, err)
		require.Equal(t, "custom instructions", instructions)
		require.Equal(t, "custom description", description)

		// Empty instructions send none; an unset description keeps the built-in one.
		instructions, description, err = textSeen(
			t, overridable.URL, mustEncode(t, TextOverrides{Instructions: text("")}),
		)
		require.NoError(t, err)
		require.Empty(t, instructions)
		require.Equal(t, getContextDescription, description)

		_, _, err = textSeen(t, overridable.URL, "not base64!")
		require.Error(t, err, "an invalid override is rejected, not ignored")
	})

	t.Run("text overrides are ignored unless enabled", func(t *testing.T) {
		instructions, description, err := textSeen(t, httpServer.URL, mustEncode(t, custom))
		require.NoError(t, err)
		require.Equal(t, serverInstructions, instructions)
		require.Equal(t, getContextDescription, description)
	})

	t.Run("no instructions when get_context doesn't search", func(t *testing.T) {
		noSearch := newContextTestServer(t, servers)
		session, err := connectAs(t, ctx, noSearch.URL, owner.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()
		require.Empty(t, session.InitializeResult().Instructions)
	})
}

func TestMCPServerGetBlobTool(t *testing.T) {
	ctx := t.Context()
	spacesStore, queries := setupStores(t)
	blobs := spaces_testutil.NewTestBlobStore(t)

	owner := syntax.DID("did:plc:owner")
	other := syntax.DID("did:plc:other")
	spaceURI, err := spacesStore.CreateSpace(
		ctx,
		owner,
		syntax.NSID("network.habitat.space.type"),
		habitat_syntax.SpaceKey("test"),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	textCid, _, err := blobs.PutBlob(ctx, "text/plain; charset=utf-8", []byte("hello blob"))
	require.NoError(t, err)
	binData := []byte{0x00, 0x01, 0xfe, 0xff}
	binCid, _, err := blobs.PutBlob(ctx, "image/png", binData)
	require.NoError(t, err)
	bigCid, _, err := blobs.PutBlob(
		ctx, "text/plain", bytes.Repeat([]byte("a"), maxBlobContentBytes+1),
	)
	require.NoError(t, err)
	missingCid, err := cid.Decode("bafkreigh2akiscaildcqabsyg3dfr6chu3fgpregiymsck7e7aqa4s52zy")
	require.NoError(t, err)
	// A blob is readable through a space only once a record there references it.
	for i, c := range []cid.Cid{textCid, binCid, bigCid} {
		_, _, err = spacesStore.PutRecord(
			ctx,
			spaceURI,
			owner,
			"network.habitat.note",
			syntax.RecordKey(fmt.Sprintf("blob%d", i)),
			spaces_testutil.MustMarshalRecord(t, map[string]any{
				"$type": "network.habitat.note",
				"file": map[string]any{
					"$type":    "blob",
					"ref":      map[string]any{"$link": c.String()},
					"mimeType": "application/octet-stream",
					"size":     float64(1),
				},
			}),
		)
		require.NoError(t, err)
	}
	// The owner can read this space too, but nothing in it references a blob.
	otherSpaceURI, err := spacesStore.CreateSpace(
		ctx,
		owner,
		syntax.NSID("network.habitat.space.type"),
		habitat_syntax.SpaceKey("other"),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	srv := New(
		fakeTokens{}, spacesStore, enforcerFor(t, spacesStore, queries),
		nil, spaces.NewSpaceBlobs(spacesStore, blobs),
		newTestDirectory(), "https://habitat.example", "https://habitat.example/mcp",
	)
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	callTool := func(t *testing.T, caller syntax.DID, space string, c string) *mcp.CallToolResult {
		t.Helper()
		session, err := connectAs(t, ctx, httpServer.URL, caller.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_blob",
			Arguments: map[string]any{"space": space, "cid": c},
		})
		require.NoError(t, err)
		return result
	}
	readResource := func(t *testing.T, caller syntax.DID, uri string) (*mcp.ReadResourceResult, error) {
		t.Helper()
		session, err := connectAs(t, ctx, httpServer.URL, caller.String())
		require.NoError(t, err)
		defer func() { _ = session.Close() }()
		return session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	}

	t.Run("resource read returns text", func(t *testing.T) {
		uri := blobResourceURI(spaceURI, textCid)
		res, err := readResource(t, owner, uri)
		require.NoError(t, err)
		require.Equal(t, []*mcp.ResourceContents{{
			URI: uri, MIMEType: "text/plain; charset=utf-8", Text: "hello blob",
		}}, res.Contents)
	})

	t.Run("resource read returns binary", func(t *testing.T) {
		uri := blobResourceURI(spaceURI, binCid)
		res, err := readResource(t, owner, uri)
		require.NoError(t, err)
		require.Equal(t, []*mcp.ResourceContents{{
			URI: uri, MIMEType: "image/png", Blob: binData,
		}}, res.Contents)
	})

	t.Run("resource read rejects oversized, ungranted and missing blobs", func(t *testing.T) {
		_, err := readResource(t, owner, blobResourceURI(spaceURI, bigCid))
		require.Error(t, err)
		_, err = readResource(t, other, blobResourceURI(spaceURI, textCid))
		require.Error(t, err)
		_, err = readResource(t, owner, blobResourceURI(spaceURI, missingCid))
		var rpcErr *jsonrpc.Error
		require.ErrorAs(t, err, &rpcErr)
		require.Equal(t, int64(jsonrpc.CodeInvalidParams), rpcErr.Code)
	})

	t.Run("a blob is not readable through a space that does not reference it", func(t *testing.T) {
		// The answers match those for a blob that does not exist.
		_, err := readResource(t, owner, blobResourceURI(otherSpaceURI, textCid))
		var rpcErr *jsonrpc.Error
		require.ErrorAs(t, err, &rpcErr)
		require.Equal(t, int64(jsonrpc.CodeInvalidParams), rpcErr.Code)

		unreferenced := callTool(t, owner, otherSpaceURI.String(), textCid.String())
		require.True(t, unreferenced.IsError)
		require.Equal(
			t,
			callTool(t, owner, otherSpaceURI.String(), missingCid.String()).Content,
			unreferenced.Content,
		)
	})

	t.Run("tool returns an embedded resource", func(t *testing.T) {
		result := callTool(t, owner, spaceURI.String(), binCid.String())
		require.False(t, result.IsError, "%+v", result)
		require.Len(t, result.Content, 1)
		embedded, ok := result.Content[0].(*mcp.EmbeddedResource)
		require.True(t, ok)
		require.Equal(t, &mcp.ResourceContents{
			URI: blobResourceURI(spaceURI, binCid), MIMEType: "image/png", Blob: binData,
		}, embedded.Resource)

		result = callTool(t, owner, spaceURI.String(), textCid.String())
		require.False(t, result.IsError, "%+v", result)
		embedded, ok = result.Content[0].(*mcp.EmbeddedResource)
		require.True(t, ok)
		require.Equal(t, "hello blob", embedded.Resource.Text)
	})

	t.Run("tool rejects ungranted, invalid, oversized and missing", func(t *testing.T) {
		require.True(t, callTool(t, other, spaceURI.String(), textCid.String()).IsError)
		require.True(t, callTool(t, owner, "not-a-uri", textCid.String()).IsError)
		require.True(t, callTool(t, owner, spaceURI.String(), "not-a-cid").IsError)
		require.True(t, callTool(t, owner, spaceURI.String(), bigCid.String()).IsError)
		require.True(t, callTool(t, owner, spaceURI.String(), missingCid.String()).IsError)
	})
}

func TestMCPServerRejectsInvalidOrgPath(t *testing.T) {
	spacesStore, queries := setupStores(t)
	srv := New(
		fakeTokens{}, spacesStore, enforcerFor(t, spacesStore, queries),
		nil, nil,
		newTestDirectory(), "https://habitat.example", "https://habitat.example/mcp",
	)

	for _, path := range []string{Path, Path + "/", Path + "/not-a-did!"} {
		req := httptest.NewRequest(http.MethodPost, path, http.NoBody)
		req.Header.Set("Authorization", "Bearer did:plc:owner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		require.Equal(t, http.StatusNotFound, rec.Code, path)
	}
}

// atproto OAuth clients send their access token under the DPoP scheme; the
// endpoint accepts it like a bearer token and still rejects unknown ones.
func TestMCPServerAcceptsDPoPScheme(t *testing.T) {
	spacesStore, queries := setupStores(t)
	srv := New(
		fakeTokens{}, spacesStore, enforcerFor(t, spacesStore, queries),
		nil, nil,
		newTestDirectory(), "https://habitat.example", "https://habitat.example/mcp",
	)

	status := func(authorization string) int {
		req := httptest.NewRequest(http.MethodPost, Path+"/did:plc:owner", http.NoBody)
		req.Header.Set("Authorization", authorization)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	require.NotEqual(t, http.StatusUnauthorized, status("DPoP did:plc:owner"))
	require.NotEqual(t, http.StatusUnauthorized, status("dpop did:plc:owner"))
	require.NotEqual(t, http.StatusUnauthorized, status("Bearer did:plc:owner"))
	require.Equal(t, http.StatusUnauthorized, status("DPoP invalid"))
	require.Equal(t, http.StatusUnauthorized, status("Basic did:plc:owner"))
}

// The space policy always admits a space's authority, so a group session
// acting as its group would read every space of the group whatever its scopes
// and its authorizer's roles. The endpoint is used by members in their own
// name, and refuses it before any tool or resource is reached.
func TestMCPServerRefusesGroupSessions(t *testing.T) {
	ctx := t.Context()
	spacesStore, queries := setupStores(t)
	spaceURI, err := spacesStore.CreateSpace(
		ctx,
		testOrg,
		syntax.NSID("network.habitat.space.type"),
		habitat_syntax.SpaceKey("test"),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	recordURI, _, err := spacesStore.PutRecord(
		ctx, spaceURI, testOrg, "network.habitat.example", "abc123",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"hello": "world"}),
	)
	require.NoError(t, err)
	srv := New(
		fakeTokens{}, spacesStore, enforcerFor(t, spacesStore, queries),
		nil, nil,
		newTestDirectory(), "https://habitat.example", "https://habitat.example/mcp",
	)

	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	// The group's session is refused outright, under either scheme.
	for _, scheme := range []string{"Bearer", "DPoP"} {
		req := httptest.NewRequest(http.MethodPost, Path+"/"+testOrg.String(), http.NoBody)
		req.Header.Set("Authorization", scheme+" "+groupSessionToken)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, scheme)
		require.Contains(t, rec.Body.String(), "sign in as a member", scheme)
	}

	// Nor can it get in on a session a member opened: every request is
	// authenticated, so no tool or resource is reached.
	token := "did:plc:member"
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             httpServer.URL + Path + "/" + testOrg.String(),
		HTTPClient:           &http.Client{Transport: switchingTransport{token: &token}},
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	token = groupSessionToken
	_, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_record", Arguments: map[string]any{"uri": recordURI.String()},
	})
	require.Error(t, err)
}

func TestMCPServerProtectedResourceMetadataIsPerOrg(t *testing.T) {
	spacesStore, queries := setupStores(t)
	srv := New(
		fakeTokens{}, spacesStore, enforcerFor(t, spacesStore, queries),
		nil, nil,
		newTestDirectory(), "https://habitat.example", "https://habitat.example/mcp",
	)

	req := httptest.NewRequest(
		http.MethodGet, ProtectedResourceMetadataPath+"/"+testOrg.String(), http.NoBody,
	)
	rec := httptest.NewRecorder()
	srv.ProtectedResourceMetadataHandler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"resource":"https://habitat.example/mcp/did:plc:org"`)

	// An unauthenticated request is pointed at its own org's metadata.
	req = httptest.NewRequest(http.MethodPost, Path+"/"+testOrg.String(), http.NoBody)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Contains(t, rec.Header().Get("WWW-Authenticate"),
		"https://habitat.example"+ProtectedResourceMetadataPath+"/"+testOrg.String())
}

func TestMCPServerOrgByHandle(t *testing.T) {
	ctx := t.Context()
	svc, resolver := newTestSearch(t)
	httpServer := newContextTestServer(t, newFakeConnectedServers(), WithSearch(svc))

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   httpServer.URL + Path + "/" + testOrgHandle.String(),
		HTTPClient: &http.Client{Transport: bearerTransport{token: "did:plc:owner"}},
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	_, err = callGetContext(t, session, map[string]any{"query": "hello"})
	require.NoError(t, err)
	require.Equal(t, testOrg, resolver.org)
}
