package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/habitat-network/habitat/internal/memory"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Memories stages and saves memories ([*memory.Service]).
type Memories interface {
	Stage(ctx context.Context, d memory.Draft) (memory.StageID, error)
	Commit(
		ctx context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
	) (habitat_syntax.SpaceRecordURI, error)
	Status(ctx context.Context, id memory.StageID, actor syntax.DID) (memory.Status, error)
	Discard(ctx context.Context, id memory.StageID, actor syntax.DID) error
}

const createMemoryDescription = "Save a memory for the user's org: something the user asked you " +
	"to remember, such as a fact, decision or preference. Pass the text to remember as " +
	"content, and optionally a short title. When the user has said who should see the " +
	"memory, pass it as audience (and members); otherwise leave audience out and Habitat " +
	"asks the user, so never ask them yourself."

type createMemoryInput struct {
	// Content is the text to remember.
	Content string `json:"content"`
	// Title is a short title for the memory.
	Title string `json:"title,omitempty"`
	// Audience is who can see the memory, when the model knows; left out,
	// the user is asked.
	Audience string `json:"audience,omitempty" jsonschema:"Who can see the memory: everyone (everyone in the org), private (only the user) or members (the user and the people in members). Leave it out unless the user said who should see it: Habitat then asks them."`
	// Members are the handles or DIDs of the org members who can see a
	// memory whose audience is "members".
	Members []string `json:"members,omitempty" jsonschema:"With audience members: the handles or DIDs of the org members who can see the memory, besides the user."`
}

type createMemoryOutput struct {
	Saved bool   `json:"saved"`
	URI   string `json:"uri,omitempty"`
	// Audience is who can see the memory: "everyone", "private" or "members".
	Audience string `json:"audience,omitempty"`
	Message  string `json:"message"`
}

// The input request keys of create_memory, which name its steps.
const (
	audienceKey = "audience"
	shareKey    = "share"
)

// The answers of the audience form.
const (
	choiceEveryone = "everyone"
	choicePrivate  = "private"
	choiceSpecific = "specific"
)

// choiceMembers is the audience a model passes, and create_memory reports,
// for a memory shared with some members.
const choiceMembers = "members"

const (
	// shareWait is how long create_memory waits for the user to finish on the
	// share page.
	shareWait = 5 * time.Minute
	// sharePoll is how often create_memory checks whether they have.
	sharePoll = 500 * time.Millisecond
)

var (
	errCallAgain = errors.New(
		"this memory's draft has expired or was not found; call create_memory again to save it")
	errNoAnswer = errors.New(
		"no answer was received for who can see this memory; call create_memory again")
	errBadAnswer = errors.New(
		"the answer for who can see this memory was not understood; call create_memory again")
)

// memoryTool implements the "create_memory" MCP tool at org's endpoint.
type memoryTool struct {
	memories Memories
	dir      identity.Directory
	// origin is pear's public origin, which serves the share page.
	origin string
	org    syntax.DID
}

// addMemoryTool adds the "create_memory" tool, implemented by m, to s.
func addMemoryTool(s *mcp.Server, m *memoryTool) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "create_memory",
		Description: createMemoryDescription,
	}, m.handler())
}

// handler runs one round of a create_memory call; see nextMemoryStep.
func (m *memoryTool) handler() mcp.ToolHandlerFor[createMemoryInput, createMemoryOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, in createMemoryInput,
	) (*mcp.CallToolResult, createMemoryOutput, error) {
		session, err := sessionAt(req, m.org)
		if err != nil {
			return nil, createMemoryOutput{}, err
		}
		actor := session.Actor
		id := memory.StageID(req.Params.RequestState)
		form, url := elicitSupport(req.ClientCapabilities())

		switch step := nextMemoryStep(req.Params.RequestState, req.Params.InputResponses).(type) {
		case stepFirst:
			return m.first(ctx, req, session.Org, actor, in, form, url)
		case stepCommit:
			if err := m.checkStage(ctx, id, actor); err != nil {
				return nil, createMemoryOutput{}, memoryError(err)
			}
			return m.commit(ctx, id, actor, step.audience)
		case stepAskShare:
			if !url {
				return nil, createMemoryOutput{}, errBadAnswer
			}
			if err := m.checkStage(ctx, id, actor); err != nil {
				return nil, createMemoryOutput{}, memoryError(err)
			}
			return m.askShare(id), createMemoryOutput{}, nil
		case stepAwaitShare:
			return m.awaitShare(ctx, req, id, actor)
		case stepDiscard:
			err := m.checkStage(ctx, id, actor)
			if err == nil {
				err = m.memories.Discard(ctx, id, actor)
			}
			if err != nil && !errors.Is(err, memory.ErrNotFound) {
				return nil, createMemoryOutput{}, memoryError(err)
			}
			return nil, createMemoryOutput{Message: "Nothing was saved."}, nil
		case stepNoAnswer:
			return nil, createMemoryOutput{}, errNoAnswer
		case stepBadAnswer:
			return nil, createMemoryOutput{}, errBadAnswer
		default:
			return nil, createMemoryOutput{}, fmt.Errorf("unknown create_memory step %T", step)
		}
	}
}

// checkStage checks the stage id, which a retry names in its request state,
// was staged at this endpoint's org. One staged at another org's endpoint is
// [memory.ErrNotFound], so a retry can't save, discard or reveal it here.
func (m *memoryTool) checkStage(ctx context.Context, id memory.StageID, actor syntax.DID) error {
	status, err := m.memories.Status(ctx, id, actor)
	if err != nil {
		return err
	}
	return m.ownStage(status)
}

// ownStage is [memory.ErrNotFound] for a stage staged at another org's
// endpoint.
func (m *memoryTool) ownStage(status memory.Status) error {
	if status.Draft.Org != m.org {
		return memory.ErrNotFound
	}
	return nil
}

// first stages the memory in a first call and asks who can see it, or saves
// it privately when the client can't ask.
func (m *memoryTool) first(
	ctx context.Context,
	req *mcp.CallToolRequest,
	org, actor syntax.DID,
	in createMemoryInput,
	form, url bool,
) (*mcp.CallToolResult, createMemoryOutput, error) {
	chosen := in.Audience != "" || len(in.Members) > 0
	var audience memory.Audience
	if chosen {
		a, err := m.modelAudience(ctx, in)
		if err != nil {
			return nil, createMemoryOutput{}, err
		}
		audience = a
	}
	draft := memory.Draft{Org: org, Creator: actor, Title: in.Title, Content: in.Content}
	if info := req.ClientInfo(); info != nil {
		draft.Client = info.Name
	}
	id, err := m.memories.Stage(ctx, draft)
	if err != nil {
		return nil, createMemoryOutput{}, memoryError(err)
	}
	switch {
	case chosen:
		return m.commitChosen(ctx, id, actor, audience)
	case form:
		return &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{audienceKey: &mcp.ElicitParams{
				Mode:            "form",
				Message:         "Who should be able to see this memory?",
				RequestedSchema: audienceSchema(m.orgName(ctx), url),
			}},
			RequestState: string(id),
		}, createMemoryOutput{}, nil
	case url:
		return m.askShare(id), createMemoryOutput{}, nil
	default:
		res, out, err := m.commit(ctx, id, actor, memory.Private{})
		if err == nil {
			out.Message = "Saved privately: this client can't ask who to share the memory " +
				"with, so only its creator can see it."
		}
		return res, out, err
	}
}

// askShare asks the user to choose who can see the stage id on the share
// page.
func (m *memoryTool) askShare(id memory.StageID) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{shareKey: &mcp.ElicitParams{
			Mode:          "url",
			Message:       "Choose who can see this memory",
			URL:           m.origin + "/ui/memory/share?id=" + string(id),
			ElicitationID: string(id),
		}},
		RequestState: string(id),
	}
}

// commit saves the stage id for actor, readable by a.
func (m *memoryTool) commit(
	ctx context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
) (*mcp.CallToolResult, createMemoryOutput, error) {
	uri, err := m.memories.Commit(ctx, id, actor, a)
	if err != nil {
		return nil, createMemoryOutput{}, memoryError(err)
	}
	return nil, m.saved(ctx, uri, a), nil
}

// commitChosen saves the stage id for actor, readable by a, which the model
// chose. When it can't be saved for a, the draft is discarded: the model
// fixes its arguments and calls create_memory again.
func (m *memoryTool) commitChosen(
	ctx context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
) (*mcp.CallToolResult, createMemoryOutput, error) {
	uri, err := m.memories.Commit(ctx, id, actor, a)
	if err == nil {
		return nil, m.saved(ctx, uri, a), nil
	}
	if derr := m.memories.Discard(ctx, id, actor); derr != nil {
		slog.DebugContext(ctx, "mcp: discarding a memory that wasn't saved", "err", derr)
	}
	if errors.Is(err, memory.ErrNotMember) {
		return nil, createMemoryOutput{}, fmt.Errorf(
			"everyone in members must be a member of this organization (%w)", err)
	}
	return nil, createMemoryOutput{}, memoryError(err)
}

// saved is create_memory's output for a memory saved at uri, readable by a.
func (m *memoryTool) saved(
	ctx context.Context, uri habitat_syntax.SpaceRecordURI, a memory.Audience,
) createMemoryOutput {
	out := createMemoryOutput{Saved: true, URI: uri.String()}
	switch a.(type) {
	case memory.Everyone:
		out.Audience = choiceEveryone
		out.Message = "Saved. Everyone in " + m.orgName(ctx) + " can see this memory."
	case memory.Private:
		out.Audience = choicePrivate
		out.Message = "Saved as a private memory."
	case memory.Members:
		out.Audience = choiceMembers
		out.Message = "Saved for the chosen people."
	}
	return out
}

// modelAudience is the audience the model chose for the memory in in, with
// members named by handle resolved to their DIDs.
func (m *memoryTool) modelAudience(
	ctx context.Context, in createMemoryInput,
) (memory.Audience, error) {
	if len(in.Members) > 0 && in.Audience != choiceMembers {
		return nil, errors.New(`members is only for audience "members"`)
	}
	switch in.Audience {
	case choiceEveryone:
		return memory.Everyone{}, nil
	case choicePrivate:
		return memory.Private{}, nil
	case choiceMembers:
		if len(in.Members) == 0 {
			return nil, errors.New(
				`audience "members" needs the handles or DIDs of who can see the memory in members`)
		}
		dids := make([]syntax.DID, 0, len(in.Members))
		for _, member := range in.Members {
			did, err := m.resolveMember(ctx, member)
			if err != nil {
				return nil, err
			}
			dids = append(dids, did)
		}
		return memory.Members{DIDs: dids}, nil
	default:
		return nil, errors.New(`audience must be "everyone", "private" or "members", ` +
			"or left out to ask the user")
	}
}

// resolveMember is the DID of member, a handle (with or without "@") or a
// DID.
func (m *memoryTool) resolveMember(ctx context.Context, member string) (syntax.DID, error) {
	id, err := syntax.ParseAtIdentifier(strings.TrimPrefix(member, "@"))
	if err != nil {
		return "", fmt.Errorf("members: %q is not a handle or DID", member)
	}
	if did, err := id.AsDID(); err == nil {
		return did, nil
	}
	handle, err := id.AsHandle()
	if err != nil {
		return "", fmt.Errorf("members: %q is not a handle or DID", member)
	}
	ident, err := m.dir.LookupHandle(ctx, handle)
	if err != nil {
		return "", fmt.Errorf("members: no account was found for %q", member)
	}
	return ident.DID, nil
}

// awaitShare waits for the user to save the stage id on the share page.
func (m *memoryTool) awaitShare(
	ctx context.Context, req *mcp.CallToolRequest, id memory.StageID, actor syntax.DID,
) (*mcp.CallToolResult, createMemoryOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, shareWait)
	defer cancel()
	ticker := time.NewTicker(sharePoll)
	defer ticker.Stop()
	for {
		status, err := m.memories.Status(ctx, id, actor)
		if err == nil {
			err = m.ownStage(status)
		}
		switch {
		case errors.Is(err, memory.ErrNotFound):
			return nil, createMemoryOutput{
				Message: "The share link expired or was cancelled; nothing was saved.",
			}, nil
		case ctx.Err() != nil:
			return nil, createMemoryOutput{
				Message: "The memory will be saved when you finish on the share page.",
			}, nil
		case err != nil:
			return nil, createMemoryOutput{}, memoryError(err)
		case status.State == memory.StateCommitted:
			m.notifyShared(ctx, req, id)
			return nil, createMemoryOutput{
				Saved: true, URI: status.URI.String(),
				Message: "Saved, shared as chosen on the share page.",
			}, nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// notifyShared tells the client the share page's elicitation for id is
// complete. It is best effort: the memory is saved either way.
func (m *memoryTool) notifyShared(
	ctx context.Context, req *mcp.CallToolRequest, id memory.StageID,
) {
	if req.Session == nil {
		return
	}
	err := req.Session.NotifyElicitationComplete(ctx, &mcp.ElicitationCompleteParams{
		ElicitationID: string(id),
	})
	if err != nil {
		slog.DebugContext(ctx, "mcp: notifying elicitation complete", "err", err)
	}
}

// orgName names the org in the audience form: its handle, or "your
// organization" when it has none.
func (m *memoryTool) orgName(ctx context.Context) string {
	ident, err := m.dir.LookupDID(ctx, m.org)
	if err != nil || ident.Handle.IsInvalidHandle() {
		return "your organization"
	}
	return ident.Handle.String()
}

// memoryError is the tool error the model is shown for err from Memories.
func memoryError(err error) error {
	switch {
	case errors.Is(err, memory.ErrInvalidDraft):
		return errors.New(
			"content is required and must be under 32 KB; title under 200 characters")
	case errors.Is(err, memory.ErrNotMember):
		return errors.New("you are not a member of this organization")
	case errors.Is(err, memory.ErrNotFound), errors.Is(err, memory.ErrNotCreator):
		return errCallAgain
	case errors.Is(err, memory.ErrTooManyMembers):
		return fmt.Errorf("a memory can be shared with at most %d people", memory.MaxMembers)
	case errors.Is(err, memory.ErrNoMembers):
		return errors.New("members names nobody besides you")
	case errors.Is(err, memory.ErrCommitInProgress):
		return errors.New("this memory is being saved; call create_memory again shortly")
	default:
		return fmt.Errorf("saving memory: %w", err)
	}
}

// memoryStep is what create_memory does for a call: one of the step* types.
type memoryStep interface{ isMemoryStep() }

type (
	// stepFirst stages the memory and asks who can see it.
	stepFirst struct{}
	// stepCommit saves the memory for audience.
	stepCommit struct{ audience memory.Audience }
	// stepAskShare sends the user to the share page.
	stepAskShare struct{}
	// stepAwaitShare waits for the user to finish on the share page.
	stepAwaitShare struct{}
	// stepDiscard drops the memory, which the user declined to save.
	stepDiscard struct{}
	// stepNoAnswer is a retry with no answer to read.
	stepNoAnswer struct{}
	// stepBadAnswer is a retry whose answer isn't one create_memory offered.
	stepBadAnswer struct{}
)

func (stepFirst) isMemoryStep()      {}
func (stepCommit) isMemoryStep()     {}
func (stepAskShare) isMemoryStep()   {}
func (stepAwaitShare) isMemoryStep() {}
func (stepDiscard) isMemoryStep()    {}
func (stepNoAnswer) isMemoryStep()   {}
func (stepBadAnswer) isMemoryStep()  {}

// nextMemoryStep decides what a create_memory call with the request state
// state and the input responses responses does. A call with no state is a
// first call; a retry's answer to the share page wins over its answer to the
// audience form.
func nextMemoryStep(state string, responses mcp.InputResponseMap) memoryStep {
	if state == "" {
		return stepFirst{}
	}
	if share, ok := elicitResult(responses, shareKey); ok {
		if share.Action != "accept" {
			return stepDiscard{}
		}
		return stepAwaitShare{}
	}
	audience, ok := elicitResult(responses, audienceKey)
	if !ok {
		return stepNoAnswer{}
	}
	if audience.Action != "accept" {
		return stepDiscard{}
	}
	switch audience.Content[audienceKey] {
	case choiceEveryone:
		return stepCommit{audience: memory.Everyone{}}
	case choicePrivate:
		return stepCommit{audience: memory.Private{}}
	case choiceSpecific:
		return stepAskShare{}
	default:
		return stepBadAnswer{}
	}
}

// elicitResult is the elicitation result answering the input request key in
// m, if m holds one.
func elicitResult(m mcp.InputResponseMap, key string) (*mcp.ElicitResult, bool) {
	switch r := m[key].(type) {
	case *mcp.ElicitResult:
		return r, r != nil
	default:
		return nil, false
	}
}

// elicitSupport reports which elicitation modes a client with caps supports.
// A client declaring elicitation with neither mode supports forms.
func elicitSupport(caps *mcp.ClientCapabilities) (form, url bool) {
	if caps == nil || caps.Elicitation == nil {
		return false, false
	}
	e := caps.Elicitation
	return e.Form != nil || e.URL == nil, e.URL != nil
}

// elicitSchema is the JSON schema of an elicitation form.
type elicitSchema struct {
	Type       string                    `json:"type"`
	Properties map[string]elicitProperty `json:"properties"`
	Required   []string                  `json:"required"`
}

// elicitProperty is a single-choice form field.
type elicitProperty struct {
	Type  string        `json:"type"`
	Title string        `json:"title,omitempty"`
	OneOf []titledConst `json:"oneOf"`
}

// titledConst is one choice of an elicitProperty.
type titledConst struct {
	Const string `json:"const"`
	Title string `json:"title"`
}

// audienceSchema is the form asking who can see a memory saved in the org
// named orgName. Choosing specific people is offered only when the client can
// open the share page (offerSpecific).
func audienceSchema(orgName string, offerSpecific bool) elicitSchema {
	choices := []titledConst{
		{Const: choiceEveryone, Title: "Everyone in " + orgName},
		{Const: choicePrivate, Title: "Private"},
	}
	if offerSpecific {
		choices = append(choices, titledConst{Const: choiceSpecific, Title: "Specific people…"})
	}
	return elicitSchema{
		Type: "object",
		Properties: map[string]elicitProperty{
			audienceKey: {Type: "string", Title: "Who can see it", OneOf: choices},
		},
		Required: []string{audienceKey},
	}
}

// redactMemoryArguments is the audit log's copy of create_memory's arguments
// raw, with the memory's text left out: org admins see the audit log, and a
// memory may be private.
func redactMemoryArguments(raw json.RawMessage) string {
	var in createMemoryInput
	if json.Unmarshal(raw, &in) != nil {
		return `{"content":"[redacted]"}`
	}
	redacted := map[string]string{"content": fmt.Sprintf("[redacted, %d bytes]", len(in.Content))}
	if in.Title != "" {
		redacted["title"] = "[redacted]"
	}
	if in.Audience != "" {
		redacted["audience"] = in.Audience
	}
	if len(in.Members) > 0 {
		redacted["members"] = strconv.Itoa(len(in.Members))
	}
	out, err := json.Marshal(redacted)
	if err != nil {
		return `{"content":"[redacted]"}`
	}
	return string(out)
}
