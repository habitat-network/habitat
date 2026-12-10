package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/memory"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// memoryMember is the member who saves memories in these tests.
const memoryMember = syntax.DID("did:plc:member")

// memoryRecord is the URI fakeMemories commits every memory to.
const memoryRecord = habitat_syntax.SpaceRecordURI(
	"at:space/did:plc:org/network.habitat.memory.space/self/did:plc:member/network.habitat.memory.note/3kabc",
)

// fakeCommit is one call to fakeMemories.Commit.
type fakeCommit struct {
	id       memory.StageID
	actor    syntax.DID
	audience memory.Audience
}

// fakeMemories is a Memories fake keeping drafts in memory. status, when
// set, answers Status.
type fakeMemories struct {
	mu       sync.Mutex
	drafts   map[memory.StageID]memory.Draft
	commits  []fakeCommit
	discards []memory.StageID
	status   func(memory.StageID) (memory.Status, error)
	// commitErr, when set, is Commit's error for an audience.
	commitErr func(memory.Audience) error
}

func newFakeMemories() *fakeMemories {
	return &fakeMemories{drafts: map[memory.StageID]memory.Draft{}}
}

func (f *fakeMemories) Stage(_ context.Context, d memory.Draft) (memory.StageID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.Content == "" {
		return "", fmt.Errorf("%w: no content", memory.ErrInvalidDraft)
	}
	id := memory.StageID(fmt.Sprintf("STAGE%d", len(f.drafts)+1))
	f.drafts[id] = d
	return id, nil
}

func (f *fakeMemories) Commit(
	_ context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
) (habitat_syntax.SpaceRecordURI, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.drafts[id]; !ok {
		return "", memory.ErrNotFound
	}
	if f.commitErr != nil {
		if err := f.commitErr(a); err != nil {
			return "", err
		}
	}
	f.commits = append(f.commits, fakeCommit{id: id, actor: actor, audience: a})
	return memoryRecord, nil
}

func (f *fakeMemories) Status(
	_ context.Context, id memory.StageID, _ syntax.DID,
) (memory.Status, error) {
	f.mu.Lock()
	status := f.status
	draft, ok := f.drafts[id]
	f.mu.Unlock()
	if status != nil {
		return status(id)
	}
	if !ok {
		return memory.Status{}, memory.ErrNotFound
	}
	return memory.Status{State: memory.StatePending, Draft: draft}, nil
}

func (f *fakeMemories) Discard(_ context.Context, id memory.StageID, _ syntax.DID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discards = append(f.discards, id)
	delete(f.drafts, id)
	return nil
}

func (f *fakeMemories) recordedCommits() []fakeCommit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCommit(nil), f.commits...)
}

func (f *fakeMemories) recordedDiscards() []memory.StageID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]memory.StageID(nil), f.discards...)
}

func (f *fakeMemories) onlyDraft(t *testing.T) memory.Draft {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.drafts, 1)
	for _, d := range f.drafts {
		return d
	}
	return memory.Draft{}
}

// memoryTokens verifies "member" as memoryMember's session bound to testOrg,
// and "group" as testOrg's group session authorized by memoryMember.
var memoryTokens = fakeTokens{sessions: map[string]authn.MCPSession{
	"member": boundSession(memoryMember, testOrg, "mcp_tool:*"),
	"group":  groupSession(testOrg, memoryMember, "mcp_tool:*"),
}}

// newMemoryTestServer starts pear's MCP server with no record or blob store,
// which create_memory doesn't use, so these tests need no database.
func newMemoryTestServer(t *testing.T, opts ...Option) *httptest.Server {
	t.Helper()
	srv := New(
		memoryTokens, nil, nil, nil, nil, newTestDirectory(),
		"https://habitat.example", "https://habitat.example/mcp", opts...,
	)
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newStatelessMemoryServer serves create_memory alone, statelessly, behind
// the same bearer check as pear's endpoint. pear's own endpoint is stateful,
// and go-sdk serves the 2026-07-28 protocol only statelessly, so pear's
// clients speak 2025-11-25, and the server elicits for them; this server is
// where create_memory's own multi-round-trip results reach the client.
func newStatelessMemoryServer(t *testing.T, mems Memories) *httptest.Server {
	t.Helper()
	tool := &memoryTool{
		memories: mems, dir: newTestDirectory(), origin: "https://habitat.example", org: testOrg,
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "memory-test", Version: "0"}, nil)
		addMemoryTool(s, tool)
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	authed := auth.RequireBearerToken(verifyToken(memoryTokens), &auth.RequireBearerTokenOptions{
		AllowMissingExpiration: true,
	})(handler)
	httpServer := httptest.NewServer(authed)
	t.Cleanup(httpServer.Close)
	return httpServer
}

// connectWith connects to org's MCP endpoint on the server at serverURL as
// token, with the client options opts and session options sessionOpts.
func connectWith(
	t *testing.T,
	serverURL string,
	org syntax.DID,
	token string,
	opts *mcp.ClientOptions,
	sessionOpts *mcp.ClientSessionOptions,
) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, opts)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   serverURL + Path + "/" + org.String(),
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
	}, sessionOpts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// elicitHandler is a client's elicitation handler.
type elicitHandler func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error)

// formOnly is the options of a client eliciting forms with h.
func formOnly(h elicitHandler) *mcp.ClientOptions {
	return &mcp.ClientOptions{ElicitationHandler: h}
}

// formAndURL is the options of a client eliciting forms and URLs with h.
func formAndURL(h elicitHandler) *mcp.ClientOptions {
	return &mcp.ClientOptions{
		ElicitationHandler: h,
		Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
			Form: &mcp.FormElicitationCapabilities{},
			URL:  &mcp.URLElicitationCapabilities{},
		}},
	}
}

// answer accepts a form with audience as its answer.
func answer(audience string) *mcp.ElicitResult {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"audience": audience}}
}

// callCreateMemory calls create_memory on session with content and title.
func callCreateMemory(
	t *testing.T, session *mcp.ClientSession, content, title string,
) *mcp.CallToolResult {
	t.Helper()
	args := map[string]any{"content": content}
	if title != "" {
		args["title"] = title
	}
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "create_memory", Arguments: args,
	})
	require.NoError(t, err)
	return res
}

// memoryOutput decodes create_memory's structured output from res.
func memoryOutput(t *testing.T, res *mcp.CallToolResult) createMemoryOutput {
	t.Helper()
	require.False(t, res.IsError, "%s", toolText(res))
	raw, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	var out createMemoryOutput
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// toolText joins the text content of res.
func toolText(res *mcp.CallToolResult) string {
	var text []string
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			text = append(text, c.Text)
		default:
		}
	}
	return strings.Join(text, "\n")
}

// schemaOf decodes the form schema of an elicitation.
func schemaOf(t *testing.T, params *mcp.ElicitParams) elicitSchema {
	t.Helper()
	raw, err := json.Marshal(params.RequestedSchema)
	require.NoError(t, err)
	var schema elicitSchema
	require.NoError(t, json.Unmarshal(raw, &schema))
	return schema
}

// memoryServers are the servers every elicitation test runs against: pear's
// endpoint, which speaks 2025-11-25 and elicits for the tool, and the
// stateless one, which speaks 2026-07-28 and returns the tool's input
// requests to the client.
var memoryServers = []struct {
	protocol string
	start    func(t *testing.T, mems Memories) *httptest.Server
}{
	{"2025-11-25", func(t *testing.T, mems Memories) *httptest.Server {
		return newMemoryTestServer(t, WithMemories(mems))
	}},
	{"2026-07-28", newStatelessMemoryServer},
}

func TestCreateMemoryNoElicitationSavesPrivate(t *testing.T) {
	mems := newFakeMemories()
	srv := newMemoryTestServer(t, WithMemories(mems))
	session := connectWith(t, srv.URL, testOrg, "member", nil, nil)

	out := memoryOutput(t, callCreateMemory(t, session, "the wifi password is hunter2", ""))

	require.True(t, out.Saved)
	require.Equal(t, "private", out.Audience)
	require.Equal(t, string(memoryRecord), out.URI)
	require.Contains(t, out.Message, "privately")
	commits := mems.recordedCommits()
	require.Len(t, commits, 1)
	require.Equal(t, memory.Private{}, commits[0].audience)
	require.Equal(t, memoryMember, commits[0].actor)
}

func TestCreateMemoryFormEveryone(t *testing.T) {
	testCreateMemoryForm(t, "everyone", memory.Everyone{})
}

func TestCreateMemoryFormPrivate(t *testing.T) {
	testCreateMemoryForm(t, "private", memory.Private{})
}

func testCreateMemoryForm(t *testing.T, choice string, want memory.Audience) {
	for _, server := range memoryServers {
		t.Run(server.protocol, func(t *testing.T) {
			mems := newFakeMemories()
			srv := server.start(t, mems)
			var asked *mcp.ElicitParams
			session := connectWith(t, srv.URL, testOrg, "member", formOnly(
				func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked = req.Params
					return answer(choice), nil
				}), nil)
			require.Equal(t, server.protocol, session.InitializeResult().ProtocolVersion)

			out := memoryOutput(t, callCreateMemory(t, session, "standup is at 10", "standup"))

			require.NotNil(t, asked)
			require.Equal(t, "Who should be able to see this memory?", asked.Message)
			require.True(t, out.Saved)
			require.Equal(t, choice, out.Audience)
			require.Equal(t, string(memoryRecord), out.URI)
			commits := mems.recordedCommits()
			require.Len(t, commits, 1)
			require.Equal(t, want, commits[0].audience)
			require.Equal(t, memoryMember, commits[0].actor)
			draft := mems.onlyDraft(t)
			require.Equal(t, "standup is at 10", draft.Content)
			require.Equal(t, "standup", draft.Title)
			require.Equal(t, "test-client", draft.Client)
		})
	}
}

func TestCreateMemoryFormOffersSpecificOnlyWithURL(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options func(elicitHandler) *mcp.ClientOptions
		want    []titledConst
	}{
		{"form only", formOnly, []titledConst{
			{Const: "everyone", Title: "Everyone in org.example.com"},
			{Const: "private", Title: "Private"},
		}},
		{"form and url", formAndURL, []titledConst{
			{Const: "everyone", Title: "Everyone in org.example.com"},
			{Const: "private", Title: "Private"},
			{Const: "specific", Title: "Specific people…"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMemoryTestServer(t, WithMemories(newFakeMemories()))
			var schema elicitSchema
			session := connectWith(t, srv.URL, testOrg, "member", tc.options(
				func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					schema = schemaOf(t, req.Params)
					return answer("private"), nil
				}), nil)

			memoryOutput(t, callCreateMemory(t, session, "note", ""))

			require.Equal(t, []string{"audience"}, schema.Required)
			require.Equal(t, tc.want, schema.Properties["audience"].OneOf)
		})
	}
}

func TestCreateMemoryDecline(t *testing.T) {
	for _, server := range memoryServers {
		for _, action := range []string{"decline", "cancel"} {
			t.Run(server.protocol+"/"+action, func(t *testing.T) {
				mems := newFakeMemories()
				srv := server.start(t, mems)
				session := connectWith(t, srv.URL, testOrg, "member", formOnly(
					func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
						return &mcp.ElicitResult{Action: action}, nil
					}), nil)

				out := memoryOutput(t, callCreateMemory(t, session, "note", ""))

				require.False(t, out.Saved)
				require.Equal(t, "Nothing was saved.", out.Message)
				require.Empty(t, mems.recordedCommits())
				require.Len(t, mems.recordedDiscards(), 1)
			})
		}
	}
}

func TestCreateMemorySpecificPeopleURL(t *testing.T) {
	for _, server := range memoryServers {
		t.Run(server.protocol, func(t *testing.T) {
			mems := newFakeMemories()
			srv := server.start(t, mems)
			var shared *mcp.ElicitParams
			session := connectWith(t, srv.URL, testOrg, "member", formAndURL(
				func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					if req.Params.Mode != "url" {
						return answer("specific"), nil
					}
					shared = req.Params
					// The member picks people on the share page, which commits.
					mems.mu.Lock()
					mems.status = func(memory.StageID) (memory.Status, error) {
						return memory.Status{
							State: memory.StateCommitted,
							Draft: memory.Draft{Org: testOrg, Creator: memoryMember},
							URI:   memoryRecord,
						}, nil
					}
					mems.mu.Unlock()
					return &mcp.ElicitResult{Action: "accept"}, nil
				}), nil)
			require.Equal(t, server.protocol, session.InitializeResult().ProtocolVersion)

			out := memoryOutput(t, callCreateMemory(t, session, "note", ""))

			require.NotNil(t, shared)
			require.Equal(t, "url", shared.Mode)
			require.Equal(t, "STAGE1", shared.ElicitationID)
			require.Equal(t,
				"https://habitat.example/ui/memory/share?id="+shared.ElicitationID, shared.URL)
			require.Equal(t, "Choose who can see this memory", shared.Message)
			require.True(t, out.Saved)
			require.Equal(t, string(memoryRecord), out.URI)
			require.Empty(t, mems.recordedCommits(), "the share page commits, not the tool")
		})
	}
}

func TestCreateMemoryURLStageExpires(t *testing.T) {
	for _, server := range memoryServers {
		t.Run(server.protocol, func(t *testing.T) {
			mems := newFakeMemories()
			srv := server.start(t, mems)
			session := connectWith(t, srv.URL, testOrg, "member", formAndURL(
				func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					if req.Params.Mode != "url" {
						return answer("specific"), nil
					}
					mems.mu.Lock()
					mems.status = func(memory.StageID) (memory.Status, error) {
						return memory.Status{}, memory.ErrNotFound
					}
					mems.mu.Unlock()
					return &mcp.ElicitResult{Action: "accept"}, nil
				}), nil)

			start := time.Now()
			out := memoryOutput(t, callCreateMemory(t, session, "note", ""))

			require.Less(t, time.Since(start), 2*time.Second)
			require.False(t, out.Saved)
			require.Contains(t, out.Message, "expired")
			require.Empty(t, mems.recordedCommits())
		})
	}
}

func TestCreateMemoryURLOnlyClient(t *testing.T) {
	for _, server := range memoryServers {
		t.Run(server.protocol, func(t *testing.T) {
			mems := newFakeMemories()
			srv := server.start(t, mems)
			var modes []string
			session := connectWith(t, srv.URL, testOrg, "member", &mcp.ClientOptions{
				ElicitationHandler: func(
					_ context.Context, req *mcp.ElicitRequest,
				) (*mcp.ElicitResult, error) {
					modes = append(modes, req.Params.Mode)
					return &mcp.ElicitResult{Action: "decline"}, nil
				},
				Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
					URL: &mcp.URLElicitationCapabilities{},
				}},
			}, nil)

			out := memoryOutput(t, callCreateMemory(t, session, "note", ""))

			require.Equal(t, []string{"url"}, modes,
				"a URL-only client goes straight to the share page")
			require.False(t, out.Saved)
			require.Len(t, mems.recordedDiscards(), 1)
		})
	}
}

func TestCreateMemoryAwaitShare(t *testing.T) {
	draft := memory.Draft{Org: testOrg, Creator: memoryMember}
	pending := func(memory.StageID) (memory.Status, error) {
		return memory.Status{State: memory.StatePending, Draft: draft}, nil
	}

	t.Run("gives up after the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mems := newFakeMemories()
			mems.status = pending
			tool := &memoryTool{memories: mems, dir: newTestDirectory(), org: testOrg}
			start := time.Now()

			_, out, err := tool.awaitShare(t.Context(), &mcp.CallToolRequest{}, "S", memoryMember)

			require.NoError(t, err)
			require.Equal(t, shareWait, time.Since(start).Round(sharePoll))
			require.False(t, out.Saved)
			require.Equal(t,
				"The memory will be saved when you finish on the share page.", out.Message)
		})
	})

	t.Run("stops when the call is cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mems := newFakeMemories()
			mems.status = pending
			tool := &memoryTool{memories: mems, dir: newTestDirectory(), org: testOrg}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			start := time.Now()

			_, out, err := tool.awaitShare(ctx, &mcp.CallToolRequest{}, "S", memoryMember)

			require.NoError(t, err)
			require.Equal(t, time.Minute, time.Since(start).Round(sharePoll))
			require.False(t, out.Saved)
		})
	})

	t.Run("returns once the share page saves", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mems := newFakeMemories()
			polls := 0
			mems.status = func(memory.StageID) (memory.Status, error) {
				polls++
				if polls < 3 {
					return memory.Status{State: memory.StatePending, Draft: draft}, nil
				}
				return memory.Status{
					State: memory.StateCommitted, Draft: draft, URI: memoryRecord,
				}, nil
			}
			tool := &memoryTool{memories: mems, dir: newTestDirectory(), org: testOrg}
			start := time.Now()

			_, out, err := tool.awaitShare(t.Context(), &mcp.CallToolRequest{}, "S", memoryMember)

			require.NoError(t, err)
			require.Equal(t, 2*sharePoll, time.Since(start))
			require.True(t, out.Saved)
			require.Equal(t, string(memoryRecord), out.URI)
		})
	})
}

func TestCreateMemoryActsAsSessionActor(t *testing.T) {
	mems := newFakeMemories()
	srv := newMemoryTestServer(t, WithMemories(mems))
	session := connectWith(t, srv.URL, testOrg, "group", nil, nil)

	memoryOutput(t, callCreateMemory(t, session, "note", ""))

	draft := mems.onlyDraft(t)
	require.Equal(t, memoryMember, draft.Creator)
	require.Equal(t, testOrg, draft.Org)
	commits := mems.recordedCommits()
	require.Len(t, commits, 1)
	require.Equal(t, memoryMember, commits[0].actor)
}

// manualClient connects a form-capable client that runs multi-round-trip
// retries itself.
func manualClient(t *testing.T, serverURL string) *mcp.ClientSession {
	t.Helper()
	return connectWith(t, serverURL, testOrg, "member", &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			t.Error("a manual client is never asked to elicit")
			return &mcp.ElicitResult{Action: "cancel"}, nil
		},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}, nil)
}

func TestCreateMemoryManualRoundTrip(t *testing.T) {
	mems := newFakeMemories()
	srv := newStatelessMemoryServer(t, mems)
	session := manualClient(t, srv.URL)

	first := callCreateMemory(t, session, "note", "")
	require.True(t, first.NeedsInput())
	require.Contains(t, first.InputRequests, "audience")
	require.NotEmpty(t, first.RequestState)
	require.Empty(t, mems.recordedCommits())

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:           "create_memory",
		Arguments:      map[string]any{"content": "note"},
		InputResponses: mcp.InputResponseMap{"audience": answer("everyone")},
		RequestState:   first.RequestState,
	})
	require.NoError(t, err)
	out := memoryOutput(t, res)
	require.True(t, out.Saved)
	require.Equal(t, "everyone", out.Audience)
	commits := mems.recordedCommits()
	require.Len(t, commits, 1)
	require.Equal(t, memory.StageID(first.RequestState), commits[0].id)
	require.Equal(t, memory.Everyone{}, commits[0].audience)
}

func TestCreateMemoryRetryIgnoresArguments(t *testing.T) {
	mems := newFakeMemories()
	srv := newStatelessMemoryServer(t, mems)
	session := manualClient(t, srv.URL)

	first := callCreateMemory(t, session, "the staged text", "")
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:           "create_memory",
		Arguments:      map[string]any{"content": "something else entirely"},
		InputResponses: mcp.InputResponseMap{"audience": answer("private")},
		RequestState:   first.RequestState,
	})
	require.NoError(t, err)
	require.True(t, memoryOutput(t, res).Saved)

	require.Equal(t, "the staged text", mems.onlyDraft(t).Content)
	commits := mems.recordedCommits()
	require.Len(t, commits, 1)
	require.Equal(t, memory.StageID(first.RequestState), commits[0].id)
}

func TestCreateMemoryRetryWithoutResponse(t *testing.T) {
	mems := newFakeMemories()
	srv := newStatelessMemoryServer(t, mems)
	session := manualClient(t, srv.URL)

	first := callCreateMemory(t, session, "note", "")
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:         "create_memory",
		Arguments:    map[string]any{"content": "note"},
		RequestState: first.RequestState,
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, toolText(res), "call create_memory again")
	require.Empty(t, mems.recordedCommits())
}

func TestCreateMemoryRetryOfExpiredStage(t *testing.T) {
	mems := newFakeMemories()
	srv := newStatelessMemoryServer(t, mems)
	session := manualClient(t, srv.URL)

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:           "create_memory",
		Arguments:      map[string]any{"content": "note"},
		InputResponses: mcp.InputResponseMap{"audience": answer("everyone")},
		RequestState:   "GONE",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, toolText(res), "call create_memory again")
}

// TestCreateMemoryRefusesStageFromAnotherOrg retries with the stage id of a
// draft staged at another org's endpoint: the stage is treated as not found,
// and nothing about it is saved, discarded or shown.
func TestCreateMemoryRefusesStageFromAnotherOrg(t *testing.T) {
	const foreign = memory.StageID("FOREIGN")
	tests := []struct {
		name      string
		responses mcp.InputResponseMap
		// status answers Status for the foreign stage, if set.
		status func(memory.StageID) (memory.Status, error)
	}{
		{
			name:      "commit",
			responses: mcp.InputResponseMap{audienceKey: answer(choiceEveryone)},
		},
		{
			name:      "specific people",
			responses: mcp.InputResponseMap{audienceKey: answer(choiceSpecific)},
		},
		{
			name: "await share",
			responses: mcp.InputResponseMap{
				shareKey: &mcp.ElicitResult{Action: "accept"},
			},
			status: func(memory.StageID) (memory.Status, error) {
				return memory.Status{
					State: memory.StateCommitted,
					Draft: memory.Draft{Org: otherOrg, Creator: memoryMember},
					URI:   memoryRecord,
				}, nil
			},
		},
		{
			name:      "decline",
			responses: mcp.InputResponseMap{audienceKey: &mcp.ElicitResult{Action: "decline"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mems := newFakeMemories()
			mems.drafts[foreign] = memory.Draft{
				Org: otherOrg, Creator: memoryMember, Content: "the other org's secret",
			}
			mems.status = tt.status
			srv := newStatelessMemoryServer(t, mems)
			session := manualClient(t, srv.URL)

			res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
				Name:           "create_memory",
				Arguments:      map[string]any{"content": "note"},
				InputResponses: tt.responses,
				RequestState:   string(foreign),
			})
			require.NoError(t, err)

			require.Empty(t, mems.recordedCommits())
			require.Empty(t, mems.recordedDiscards())
			require.NotContains(t, toolText(res), "secret")
			require.Empty(t, res.InputRequests)
			if !res.IsError {
				out := memoryOutput(t, res)
				require.False(t, out.Saved)
				require.Empty(t, out.URI)
			}
		})
	}
}

func TestCreateMemoryInvalidDraft(t *testing.T) {
	srv := newMemoryTestServer(t, WithMemories(newFakeMemories()))
	session := connectWith(t, srv.URL, testOrg, "member", nil, nil)

	res := callCreateMemory(t, session, "", "")

	require.True(t, res.IsError)
	require.Equal(t,
		"content is required and must be under 32 KB; title under 200 characters", toolText(res))
}

func TestCreateMemoryAuditRedactsContent(t *testing.T) {
	log := &fakeAuditLog{}
	srv := newMemoryTestServer(t, WithMemories(newFakeMemories()), WithAuditLog(log))
	session := connectWith(t, srv.URL, testOrg, "member", nil, nil)

	memoryOutput(t, callCreateMemory(t, session, "the secret plan", "secret title"))

	calls := log.recorded()
	require.Len(t, calls, 1)
	require.Equal(t, "create_memory", calls[0].Tool)
	require.NotContains(t, calls[0].Arguments, "the secret plan")
	require.NotContains(t, calls[0].Arguments, "secret title")
	require.JSONEq(t,
		`{"content":"[redacted, 15 bytes]","title":"[redacted]"}`, calls[0].Arguments)
}

func TestMCPServerToolsListWithMemories(t *testing.T) {
	srv := newMemoryTestServer(t, WithMemories(newFakeMemories()))
	session := connectWith(t, srv.URL, testOrg, "member", nil, nil)
	require.Equal(t, []string{"create_memory", "get_blob", "get_record"}, toolNames(t, session))
}

func TestMemoryStep(t *testing.T) {
	accept := func(audience string) mcp.InputResponseMap {
		return mcp.InputResponseMap{"audience": answer(audience)}
	}
	for _, tc := range []struct {
		name      string
		state     string
		responses mcp.InputResponseMap
		want      memoryStep
	}{
		{"first call", "", nil, stepFirst{}},
		{"first call ignores responses", "", accept("everyone"), stepFirst{}},
		{"everyone", "S", accept("everyone"), stepCommit{audience: memory.Everyone{}}},
		{"private", "S", accept("private"), stepCommit{audience: memory.Private{}}},
		{"specific", "S", accept("specific"), stepAskShare{}},
		{"unknown answer", "S", accept("only-me"), stepBadAnswer{}},
		{"answer missing", "S", mcp.InputResponseMap{
			"audience": &mcp.ElicitResult{Action: "accept"},
		}, stepBadAnswer{}},
		{"audience declined", "S", mcp.InputResponseMap{
			"audience": &mcp.ElicitResult{Action: "decline"},
		}, stepDiscard{}},
		{"audience cancelled", "S", mcp.InputResponseMap{
			"audience": &mcp.ElicitResult{Action: "cancel"},
		}, stepDiscard{}},
		{"share accepted", "S", mcp.InputResponseMap{
			"share": &mcp.ElicitResult{Action: "accept"},
		}, stepAwaitShare{}},
		{"share declined", "S", mcp.InputResponseMap{
			"share": &mcp.ElicitResult{Action: "decline"},
		}, stepDiscard{}},
		{"share wins over audience", "S", mcp.InputResponseMap{
			"audience": answer("everyone"),
			"share":    &mcp.ElicitResult{Action: "accept"},
		}, stepAwaitShare{}},
		{"no responses", "S", nil, stepNoAnswer{}},
		{"response of another kind", "S", mcp.InputResponseMap{
			"audience": &mcp.ListRootsResult{}, //nolint:staticcheck // any response but an elicitation's
		}, stepNoAnswer{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, nextMemoryStep(tc.state, tc.responses))
		})
	}
}

func TestElicitResult(t *testing.T) {
	accepted := &mcp.ElicitResult{Action: "accept"}
	m := mcp.InputResponseMap{
		"elicit": accepted,
		"roots":  &mcp.ListRootsResult{}, //nolint:staticcheck // any response but an elicitation's
		"nil":    (*mcp.ElicitResult)(nil),
	}

	got, ok := elicitResult(m, "elicit")
	require.True(t, ok)
	require.Same(t, accepted, got)
	for _, key := range []string{"roots", "nil", "missing"} {
		_, ok := elicitResult(m, key)
		require.False(t, ok, key)
	}
	_, ok = elicitResult(nil, "elicit")
	require.False(t, ok)
}

func TestElicitSupport(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caps      *mcp.ClientCapabilities
		form, url bool
	}{
		{"no capabilities", nil, false, false},
		{"no elicitation", &mcp.ClientCapabilities{}, false, false},
		{"empty elicitation means form", &mcp.ClientCapabilities{
			Elicitation: &mcp.ElicitationCapabilities{},
		}, true, false},
		{"form", &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
			Form: &mcp.FormElicitationCapabilities{},
		}}, true, false},
		{"url only", &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
			URL: &mcp.URLElicitationCapabilities{},
		}}, false, true},
		{"form and url", &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
			Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{},
		}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form, url := elicitSupport(tc.caps)
			require.Equal(t, tc.form, form)
			require.Equal(t, tc.url, url)
		})
	}
}

func TestAudienceSchema(t *testing.T) {
	everyone := titledConst{Const: "everyone", Title: "Everyone in acme.example.com"}
	private := titledConst{Const: "private", Title: "Private"}
	specific := titledConst{Const: "specific", Title: "Specific people…"}

	two := audienceSchema("acme.example.com", false)
	require.Equal(t, "object", two.Type)
	require.Equal(t, []string{"audience"}, two.Required)
	require.Equal(t, "string", two.Properties["audience"].Type)
	require.Equal(t, []titledConst{everyone, private}, two.Properties["audience"].OneOf)

	three := audienceSchema("acme.example.com", true)
	require.Equal(t, []titledConst{everyone, private, specific}, three.Properties["audience"].OneOf)
}

func TestRedactMemoryArguments(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
	}{
		{"content and title", `{"content":"héllo","title":"t"}`,
			`{"content":"[redacted, 6 bytes]","title":"[redacted]"}`},
		{"content only", `{"content":"hello"}`, `{"content":"[redacted, 5 bytes]"}`},
		{"audience chosen by the model",
			`{"content":"hello","audience":"members","members":["alice.example.com","did:plc:bob"]}`,
			`{"content":"[redacted, 5 bytes]","audience":"members","members":"2"}`},
		{"unparseable", `{"content":`, `{"content":"[redacted]"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.JSONEq(t, tc.want, redactMemoryArguments(json.RawMessage(tc.raw)))
		})
	}
}

// memoryPicker is a member of testOrg a model shares memories with.
const memoryPicker = syntax.DID("did:plc:picker")

// noElicitation fails t if the client is asked anything.
func noElicitation(t *testing.T) *mcp.ClientOptions {
	return formAndURL(func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		t.Error("create_memory asked the user, though the model chose who can see the memory")
		return &mcp.ElicitResult{Action: "decline"}, nil
	})
}

// callCreateMemoryWith calls create_memory on session with args.
func callCreateMemoryWith(
	t *testing.T, session *mcp.ClientSession, args map[string]any,
) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "create_memory", Arguments: args,
	})
	require.NoError(t, err)
	return res
}

func TestCreateMemoryModelChoosesAudience(t *testing.T) {
	for _, tc := range []struct {
		name         string
		args         map[string]any
		wantAudience memory.Audience
		wantOut      string
	}{
		{"everyone", map[string]any{"audience": "everyone"}, memory.Everyone{}, "everyone"},
		{"private", map[string]any{"audience": "private"}, memory.Private{}, "private"},
		{
			"members by DID and handle",
			map[string]any{
				"audience": "members",
				"members":  []string{memoryPicker.String(), "@picker.example.com"},
			},
			memory.Members{DIDs: []syntax.DID{memoryPicker, memoryPicker}},
			"members",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mems := newFakeMemories()
			srv := newMemoryTestServer(t, WithMemories(mems))
			session := connectWith(t, srv.URL, testOrg, "member", noElicitation(t), nil)

			args := map[string]any{"content": "standup moved to 10am"}
			for k, v := range tc.args {
				args[k] = v
			}
			out := memoryOutput(t, callCreateMemoryWith(t, session, args))

			require.True(t, out.Saved)
			require.Equal(t, tc.wantOut, out.Audience)
			commits := mems.recordedCommits()
			require.Len(t, commits, 1)
			require.Equal(t, tc.wantAudience, commits[0].audience)
			require.Equal(t, memoryMember, commits[0].actor)
		})
	}
}

func TestCreateMemoryModelAudienceRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     map[string]any
		wantText string
	}{
		{"unknown audience", map[string]any{"audience": "team"}, "audience"},
		{"members without audience", map[string]any{"members": []string{"did:plc:x"}}, "members"},
		{"members for everyone", map[string]any{
			"audience": "everyone", "members": []string{"did:plc:x"},
		}, "members"},
		{"no members", map[string]any{"audience": "members"}, "members"},
		{"unknown handle", map[string]any{
			"audience": "members", "members": []string{"nobody.example.com"},
		}, "nobody.example.com"},
		{"not an identifier", map[string]any{
			"audience": "members", "members": []string{"not a handle"},
		}, "not a handle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mems := newFakeMemories()
			srv := newMemoryTestServer(t, WithMemories(mems))
			session := connectWith(t, srv.URL, testOrg, "member", noElicitation(t), nil)

			args := map[string]any{"content": "standup moved to 10am"}
			for k, v := range tc.args {
				args[k] = v
			}
			res := callCreateMemoryWith(t, session, args)

			require.True(t, res.IsError)
			require.Contains(t, toolText(res), tc.wantText)
			require.Empty(t, mems.recordedCommits())
			mems.mu.Lock()
			defer mems.mu.Unlock()
			require.Empty(t, mems.drafts, "nothing is staged for an audience refused up front")
		})
	}
}

func TestCreateMemoryModelPicksNonMember(t *testing.T) {
	mems := newFakeMemories()
	mems.commitErr = func(memory.Audience) error {
		return fmt.Errorf("%w: %s", memory.ErrNotMember, memoryPicker)
	}
	srv := newMemoryTestServer(t, WithMemories(mems))
	session := connectWith(t, srv.URL, testOrg, "member", noElicitation(t), nil)

	res := callCreateMemoryWith(t, session, map[string]any{
		"content": "standup moved to 10am", "audience": "members",
		"members": []string{memoryPicker.String()},
	})

	require.True(t, res.IsError)
	require.Contains(t, toolText(res), memoryPicker.String())
	require.Contains(t, toolText(res), "not a member")
	require.Len(t, mems.recordedDiscards(), 1, "the refused draft is discarded")
}
