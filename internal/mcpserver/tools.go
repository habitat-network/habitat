package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/ipfs/go-cid"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

type getRecordInput struct {
	URI string `json:"uri" jsonschema:"the space record URI of the record to fetch, e.g. at://did:plc:abc/space/network.habitat.example/3jz/did:plc:abc/network.habitat.example/3jz"`
}

type getRecordOutput struct {
	URI   string `json:"uri"`
	Value any    `json:"value"`
}

// recordURIScheme is the scheme of record resource URIs, which look like
// habitat-record:///?uri=<space record uri> and are matched by
// recordResourceTemplate.
const recordURIScheme = "habitat-record"

const recordResourceTemplate = recordURIScheme + ":///{?uri}"

// recordResourceURI builds the resource URI of the record at recordURI.
func recordResourceURI(recordURI string) string {
	q := url.Values{"uri": {recordURI}}
	return (&url.URL{Scheme: recordURIScheme, Path: "/", RawQuery: q.Encode()}).String()
}

// parseRecordResourceURI is the inverse of recordResourceURI.
func parseRecordResourceURI(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != recordURIScheme {
		return "", fmt.Errorf("not a %s uri", recordURIScheme)
	}
	return u.Query().Get("uri"), nil
}

// errRecordNotFound is what reading a record the caller may not read
// returns: the same as reading one that does not exist, so a caller can't
// learn that a record exists in a space it can't read.
var errRecordNotFound = fmt.Errorf("getting record: %w", spaces.ErrRecordNotFound)

// readRecord checks that caller may read the record (see readAccessOf), then
// reads it straight from the space store and returns it as application/json
// resource contents with the given resource uri.
func readRecord(
	ctx context.Context,
	store RecordGetter,
	policies SpaceAuthorizer,
	caller authn.Caller,
	recordURIStr string,
	resourceURI string,
) (*mcp.ResourceContents, error) {
	recordURI, err := habitat_syntax.ParseSpaceRecordURI(recordURIStr)
	if err != nil {
		return nil, fmt.Errorf("invalid uri: %w", err)
	}
	spaceURI := recordURI.SpaceURI()

	access, err := readAccessOf(ctx, caller, policies, spaceURI)
	if err != nil {
		return nil, fmt.Errorf("checking permission: %w", err)
	}
	if !access.coversRepo(recordURI.Repo()) {
		return nil, errRecordNotFound
	}

	record, err := store.GetRecord(
		ctx, spaceURI, recordURI.Repo(), recordURI.Collection(), recordURI.Rkey(),
	)
	if err != nil {
		return nil, fmt.Errorf("getting record: %w", err)
	}
	text, err := json.Marshal(record.Value)
	if err != nil {
		return nil, fmt.Errorf("encoding record: %w", err)
	}
	return &mcp.ResourceContents{
		URI: resourceURI, MIMEType: "application/json", Text: string(text),
	}, nil
}

// recordResourceHandler serves record resources (see recordResourceTemplate)
// as resources/read results, so MCP clients can read records by URI, as the
// request's session.
func recordResourceHandler(store RecordGetter, policies SpaceAuthorizer) mcp.ResourceHandler {
	return func(
		ctx context.Context, req *mcp.ReadResourceRequest,
	) (*mcp.ReadResourceResult, error) {
		session, err := sessionOf(req)
		if err != nil {
			return nil, err
		}
		recordURI, err := parseRecordResourceURI(req.Params.URI)
		if err != nil {
			return nil, fmt.Errorf("invalid record uri: %w", err)
		}
		contents, err := readRecord(
			ctx, store, policies, session.Caller, recordURI, req.Params.URI,
		)
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{contents}}, nil
	}
}

// getRecordHandler implements the "get_record" MCP tool: read the record as
// readRecord does, returning it both as structured output and as an embedded
// resource matching what reading the record resource returns.
func getRecordHandler(
	store RecordGetter,
	policies SpaceAuthorizer,
) mcp.ToolHandlerFor[getRecordInput, getRecordOutput] {
	return func(
		ctx context.Context,
		req *mcp.CallToolRequest,
		input getRecordInput,
	) (*mcp.CallToolResult, getRecordOutput, error) {
		session, err := sessionOf(req)
		if err != nil {
			return nil, getRecordOutput{}, err
		}
		contents, err := readRecord(
			ctx, store, policies, session.Caller, input.URI, recordResourceURI(input.URI),
		)
		if err != nil {
			return nil, getRecordOutput{}, err
		}
		var value any
		if err := json.Unmarshal([]byte(contents.Text), &value); err != nil {
			return nil, getRecordOutput{}, fmt.Errorf("decoding record: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.EmbeddedResource{Resource: contents}},
		}, getRecordOutput{URI: input.URI, Value: value}, nil
	}
}

// maxBlobContentBytes is the largest blob whose content the blob resource
// and the "get_blob" tool return; larger blobs are not served. It matches the
// upload limit so every uploaded blob can be read back.
const maxBlobContentBytes = spaces.MaxBlobBytes

// blobURIScheme is the scheme of blob resource URIs, which look like
// habitat-blob:///?space=<space uri>&cid=<cid> and are matched by
// blobResourceTemplate.
const blobURIScheme = "habitat-blob"

const blobResourceTemplate = blobURIScheme + ":///{?space,cid}"

// blobResourceURI builds the resource URI of the blob c in space.
func blobResourceURI(space habitat_syntax.SpaceURI, c cid.Cid) string {
	q := url.Values{"space": {space.String()}, "cid": {c.String()}}
	return (&url.URL{Scheme: blobURIScheme, Path: "/", RawQuery: q.Encode()}).String()
}

// parseBlobResourceURI is the inverse of blobResourceURI.
func parseBlobResourceURI(raw string) (habitat_syntax.SpaceURI, cid.Cid, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != blobURIScheme {
		return "", cid.Undef, fmt.Errorf("not a %s uri", blobURIScheme)
	}
	spaceURI, err := habitat_syntax.ParseSpaceURI(u.Query().Get("space"))
	if err != nil {
		return "", cid.Undef, fmt.Errorf("invalid space: %w", err)
	}
	c, err := cid.Parse(u.Query().Get("cid"))
	if err != nil {
		return "", cid.Undef, fmt.Errorf("invalid cid: %w", err)
	}
	return spaceURI, c, nil
}

// isTextMimeType reports whether blobs of mimeType are returned as text rather
// than binary.
func isTextMimeType(mimeType string) bool {
	mt, _, err := mime.ParseMediaType(mimeType)
	if err != nil {
		return false
	}
	return strings.HasPrefix(mt, "text/") ||
		mt == "application/json" || strings.HasSuffix(mt, "+json") ||
		mt == "application/xml" || strings.HasSuffix(mt, "+xml")
}

// readBlob checks that caller may read space (see readAccessOf), then reads
// the blob from blobs, which only returns a blob that space references, or
// for a caller that may read only its own repo, that its own records there
// reference. A blob that is missing, that caller may not read, or that
// belongs to another space (spaces.ErrBlobNotFound) or is larger than
// maxBlobContentBytes yields an error, and the returned contents carry the
// blob as text if it is text-like and valid UTF-8, else as binary.
func readBlob(
	ctx context.Context,
	blobs BlobGetter,
	policies SpaceAuthorizer,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	c cid.Cid,
	uri string,
) (*mcp.ResourceContents, error) {
	access, err := readAccessOf(ctx, caller, policies, space)
	if err != nil {
		return nil, fmt.Errorf("checking permission: %w", err)
	}
	var (
		mimeType string
		data     []byte
	)
	switch access.read {
	case scope.ReadAll:
		mimeType, data, err = blobs.GetBlob(ctx, space, c)
	case scope.ReadSelf:
		mimeType, data, err = blobs.GetRepoBlob(ctx, space, access.self, c)
	default:
		return nil, spaces.ErrBlobNotFound
	}
	if errors.Is(err, spaces.ErrBlobNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("getting blob: %w", err)
	}
	if len(data) > maxBlobContentBytes {
		return nil, fmt.Errorf(
			"blob is %d bytes, larger than the %d byte limit", len(data), maxBlobContentBytes,
		)
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	contents := &mcp.ResourceContents{URI: uri, MIMEType: mimeType}
	if isTextMimeType(mimeType) && utf8.Valid(data) {
		contents.Text = string(data)
	} else {
		contents.Blob = data
	}
	return contents, nil
}

// blobResourceHandler serves blob resources (see blobResourceTemplate) as
// resources/read results, so MCP clients can read blobs by URI. The Blob of a
// binary blob is base64-encoded on the wire by the SDK.
func blobResourceHandler(blobs BlobGetter, policies SpaceAuthorizer) mcp.ResourceHandler {
	return func(
		ctx context.Context, req *mcp.ReadResourceRequest,
	) (*mcp.ReadResourceResult, error) {
		session, err := sessionOf(req)
		if err != nil {
			return nil, err
		}
		space, c, err := parseBlobResourceURI(req.Params.URI)
		if err != nil {
			return nil, fmt.Errorf("invalid blob uri: %w", err)
		}
		contents, err := readBlob(
			ctx, blobs, policies, session.Caller, space, c, req.Params.URI,
		)
		if errors.Is(err, spaces.ErrBlobNotFound) {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{contents}}, nil
	}
}

type getBlobInput struct {
	Space string `json:"space" jsonschema:"the space URI the blob belongs to, e.g. at://did:plc:abc/space/network.habitat.example/3jz"`
	CID   string `json:"cid"   jsonschema:"the CID of the blob to fetch"`
}

// getBlobHandler implements the "get_blob" MCP tool, for clients that only
// support tools: it returns the same contents as reading the blob resource, as
// an embedded resource.
func getBlobHandler(
	blobs BlobGetter,
	policies SpaceAuthorizer,
) mcp.ToolHandlerFor[getBlobInput, any] {
	return func(
		ctx context.Context,
		req *mcp.CallToolRequest,
		input getBlobInput,
	) (*mcp.CallToolResult, any, error) {
		session, err := sessionOf(req)
		if err != nil {
			return nil, nil, err
		}
		space, err := habitat_syntax.ParseSpaceURI(input.Space)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid space: %w", err)
		}
		c, err := cid.Parse(input.CID)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid cid: %w", err)
		}
		contents, err := readBlob(
			ctx, blobs, policies, session.Caller, space, c, blobResourceURI(space, c),
		)
		if errors.Is(err, spaces.ErrBlobNotFound) {
			return nil, nil, fmt.Errorf("blob not found")
		}
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.EmbeddedResource{Resource: contents}},
		}, nil, nil
	}
}

// toolNamespaceSep separates a connected server's name from its tool's own
// name in the namespaced tool name this server exposes for it, e.g.
// "cloudflare:docs". Connected servers' tool names are opaque to us, so
// every one is namespaced by its server's name to avoid collisions between
// servers (and with this server's own tools). ":" can't appear in a server
// name (see mcpgateway.validateServerName), so splitting on the first one
// is always unambiguous.
const toolNamespaceSep = ":"

func namespaceTool(serverName, toolName string) string {
	return serverName + toolNamespaceSep + toolName
}

// splitNamespacedTool reverses namespaceTool. ok is false if name doesn't
// look namespaced, meaning it's one of this server's own tools.
func splitNamespacedTool(name string) (serverName, toolName string, ok bool) {
	before, after, found := strings.Cut(name, toolNamespaceSep)
	if !found || before == "" || after == "" {
		return "", "", false
	}
	return before, after, true
}

// mergeConnectedToolsMiddleware merges every tool the session's grant allows
// of its actor's connected MCP servers in org into this server's own
// tools/list response, namespaced by server name. A server that can't be
// reached is skipped rather than failing the whole listing.
func mergeConnectedToolsMiddleware(
	connectedServers mcpgateway.ConnectedServers,
	org syntax.DID,
) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if method != "tools/list" || err != nil {
				return result, err
			}
			listResult, ok := result.(*mcp.ListToolsResult)
			if !ok {
				return result, nil
			}
			// The session is read per request: the token, and so the grant,
			// may change within one MCP session.
			session, err := sessionAt(req, org)
			if err != nil {
				return nil, err
			}

			servers := allowedServers(ctx, connectedServers, session, scope.MCPTool)
			for i, tools := range listToolsForServers(ctx, connectedServers, session.Actor, servers) {
				for _, tool := range tools {
					if !allowTool(session, servers[i].Name, tool.Name) {
						continue
					}
					namespaced := *tool
					namespaced.Name = namespaceTool(string(servers[i].Name), tool.Name)
					namespaced.OutputSchema = validOutputSchema(tool.OutputSchema)
					listResult.Tools = append(listResult.Tools, &namespaced)
				}
			}
			return listResult, nil
		}
	}
}

// objectOrNil returns v if it's a JSON object, else nil. A tool result's
// structuredContent must be an object, and strict clients reject the whole
// result over one that isn't (GitHub's sends arrays); the result's content
// still carries the same data as text.
func objectOrNil(v any) any {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	return v
}

// validOutputSchema returns schema if it's usable as a tool's outputSchema,
// else nil. The MCP spec requires its root to be an object schema, and strict
// clients (the TypeScript SDK) reject the whole tools/list response over one
// that isn't, which some servers (for example GitHub's) send. A tool without
// an outputSchema is still callable, just without structured results.
func validOutputSchema(schema any) any {
	if schema == nil {
		return nil
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var root struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &root); err != nil || root.Type != "object" {
		return nil
	}
	return schema
}

// listToolsForServers lists each of servers' tools, unnamespaced, in the
// same order as servers. Each server is a round trip or more (connecting,
// maybe refreshing a token, listing), so they're listed concurrently, and
// tools/list takes as long as the slowest rather than all of them together,
// and no longer than mcpgateway.DefaultServerTimeout. A server that can't be
// listed is logged and has no tools.
func listToolsForServers(
	ctx context.Context,
	connectedServers mcpgateway.ConnectedServers,
	caller syntax.DID,
	servers []*mcpgateway.Server,
) [][]*mcp.Tool {
	out := make([][]*mcp.Tool, len(servers))
	mcpgateway.ForEach(ctx, servers, mcpgateway.DefaultServerTimeout,
		func(ctx context.Context, i int, server *mcpgateway.Server) {
			tools, err := ListToolsForServer(ctx, connectedServers, caller, server)
			if err != nil {
				slog.WarnContext(
					ctx, "mcp: listing tools for connected server",
					"server", string(server.Name), "err", err,
				)
				return
			}
			out[i] = tools
		})
	return out
}

// ListToolsForServer lists server's tools, unnamespaced, as caller.
func ListToolsForServer(
	ctx context.Context,
	connectedServers mcpgateway.ConnectedServers,
	caller syntax.DID,
	server *mcpgateway.Server,
) ([]*mcp.Tool, error) {
	tools := make([]*mcp.Tool, 0)
	err := mcpgateway.WithSession(ctx, connectedServers, caller, server,
		func(ctx context.Context, session *mcp.ClientSession) error {
			for tool, err := range session.Tools(ctx, nil) {
				if err != nil {
					return fmt.Errorf("list tools: %w", err)
				}
				tools = append(tools, tool)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return tools, nil
}

// proxyConnectedToolCallMiddleware routes a tools/call for a namespaced tool
// (see namespaceTool) the session's grant allows straight through to its
// actor's connected server that owns it. Any other call is left to this
// server's own dispatch, which reports a namespaced tool as unknown.
func proxyConnectedToolCallMiddleware(
	connectedServers mcpgateway.ConnectedServers,
	org syntax.DID,
) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok {
				return next(ctx, method, req)
			}
			serverName, toolName, ok := splitNamespacedTool(params.Name)
			if !ok {
				return next(ctx, method, req)
			}
			session, err := sessionAt(req, org)
			if err != nil {
				return nil, err
			}
			servers := allowedServers(ctx, connectedServers, session, scope.MCPTool)
			server := serverNamed(servers, serverName)
			if server == nil || !allowTool(session, server.Name, toolName) {
				// Not a tool the session may call: fall through to the
				// normal dispatch, which will report the tool as not found.
				return next(ctx, method, req)
			}
			return callConnectedTool(
				ctx, connectedServers, session.Actor, server, toolName, params.Arguments,
			)
		}
	}
}

// discoverTool lists session's tools up to toolName. A client only learns a
// tool's definition from a listing, and needs it to send the Mcp-Param-*
// headers the tool's x-mcp-header annotations require (SEP-2243), which
// servers like GitHub's reject a call without. A listing that fails is
// ignored: the call that follows reports the real error.
func discoverTool(ctx context.Context, session *mcp.ClientSession, toolName string) {
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil || tool.Name == toolName {
			return
		}
	}
}

// callConnectedTool calls toolName on server as caller. It's bounded only by
// ctx, the caller's own request, since a tool may legitimately run long.
func callConnectedTool(
	ctx context.Context,
	connectedServers mcpgateway.ConnectedServers,
	caller syntax.DID,
	server *mcpgateway.Server,
	toolName string,
	arguments any,
) (mcp.Result, error) {
	var res *mcp.CallToolResult
	err := mcpgateway.WithSession(ctx, connectedServers, caller, server,
		func(ctx context.Context, session *mcp.ClientSession) (err error) {
			discoverTool(ctx, session, toolName)
			res, err = session.CallTool(ctx, &mcp.CallToolParams{
				Name:      toolName,
				Arguments: arguments,
			})
			return err
		})
	if err != nil {
		// Avoid returning a typed-nil *CallToolResult as a non-nil mcp.Result.
		return nil, err
	}
	res.StructuredContent = objectOrNil(res.StructuredContent)
	return res, nil
}

// BlobGetter reads a blob that a space, or one repo in it, references,
// yielding spaces.ErrBlobNotFound for one it does not. [spaces.SpaceBlobs]
// implements it.
type BlobGetter interface {
	GetBlob(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		c cid.Cid,
	) (mimeType string, data []byte, err error)
	GetRepoBlob(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		c cid.Cid,
	) (mimeType string, data []byte, err error)
}

// RecordGetter reads one record. [spaces.Store] implements it.
type RecordGetter interface {
	GetRecord(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
	) (*spaces.Record, error)
}

// SpaceAuthorizer decides whether a user may read a space, under the space's
// policy. [spacepolicy.Enforcer] implements it.
type SpaceAuthorizer interface {
	Authorize(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error)
}

// readAccess is how much of one space a caller may read.
type readAccess struct {
	read scope.Read
	// self is the repo a caller limited to scope.ReadSelf reads.
	self syntax.DID
}

// coversRepo reports whether a holds repo's records.
func (a readAccess) coversRepo(repo syntax.DID) bool {
	return a.read == scope.ReadAll || a.read == scope.ReadSelf && repo == a.self
}

// readAccessOf answers how much of space caller may read: all of it when
// caller may read the space, as getRecord's endpoint asks; else only its
// reader's own repo when its token's scopes grant read_self there and the
// space's policy lets that reader read; else nothing. A space that doesn't
// exist can't be read.
func readAccessOf(
	ctx context.Context,
	caller authn.Caller,
	policies SpaceAuthorizer,
	space habitat_syntax.SpaceURI,
) (readAccess, error) {
	err := caller.ReadSpace(ctx, space)
	switch {
	case err == nil:
		return readAccess{read: scope.ReadAll}, nil
	case errors.Is(err, authn.ErrSpaceNotFound):
		return readAccess{}, nil
	case !errors.Is(err, authn.ErrDenied):
		return readAccess{}, err
	}
	// ReadSpace asks for every repo. A read_self scope reads one, as a read
	// across spaces does (see authn.ReadGrant).
	grant, err := caller.Reads(ctx)
	if errors.Is(err, authn.ErrDenied) {
		return readAccess{}, nil
	}
	if err != nil {
		return readAccess{}, err
	}
	if grant.Reader == "" || grant.Limit == nil {
		return readAccess{}, nil
	}
	read, err := grant.Limit.ReadAccess(ctx, space)
	if err != nil || read != scope.ReadSelf {
		return readAccess{}, err
	}
	decision, err := policies.Authorize(ctx, spacepolicy.Request{
		Space:  space,
		Actor:  spacepolicy.UserActor{DID: grant.Reader},
		Action: spacepolicy.ActionRead,
	})
	if errors.Is(err, spaces.ErrSpaceNotFound) || errors.Is(err, spacepolicy.ErrSpaceDeleted) {
		return readAccess{}, nil
	}
	if err != nil || !decision.Allowed {
		return readAccess{}, err
	}
	return readAccess{read: scope.ReadSelf, self: grant.Reader}, nil
}
