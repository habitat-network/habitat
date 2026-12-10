package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/habitat-network/habitat/internal/mcpaudit"
)

// AuditLog records every tool call made through the MCP server.
// [*mcpaudit.Store] implements it.
type AuditLog interface {
	Record(ctx context.Context, call mcpaudit.ToolCall) error
}

// WithAuditLog records every tools/call in log: who called which tool through
// which client, and how it went.
func WithAuditLog(log AuditLog) Option {
	return func(o *options) { o.audit = log }
}

// auditTimeout bounds writing one entry, which happens after the call has
// returned and outlives the request's own context.
const auditTimeout = 5 * time.Second

// auditMiddleware records each tools/call made to org's endpoint in log once
// it returns. A failure to record is logged and doesn't fail the call.
func auditMiddleware(log AuditLog, org syntax.DID) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			start := time.Now()
			result, err := next(ctx, method, req)

			entry := toolCallEntry(org, call, start)
			entry.DurationMs = time.Since(start).Milliseconds()
			setOutcome(&entry, result, err)

			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
			defer cancel()
			if rerr := log.Record(recordCtx, entry); rerr != nil {
				slog.WarnContext(ctx, "mcp: recording tool call", "tool", entry.Tool, "err", rerr)
			}
			return result, err
		}
	}
}

// toolCallEntry describes call, made to org's endpoint at start, before its
// outcome is known.
func toolCallEntry(org syntax.DID, call *mcp.CallToolRequest, start time.Time) mcpaudit.ToolCall {
	entry := mcpaudit.ToolCall{
		Org:       org,
		CalledAt:  start.UTC(),
		Tool:      call.Params.Name,
		Arguments: auditArguments(call.Params),
	}
	if session, err := sessionOf(call); err == nil {
		entry.Actor = session.Actor
		entry.ClientID = session.ClientID
		// A group session acts as the group, authorized by session.Actor.
		if session.Caller != nil {
			if subject, ok := session.Caller.Subject(); ok && subject != session.Actor {
				entry.Actor = subject
				entry.Authorizer = session.Actor.String()
			}
		}
	}
	if call.Session != nil {
		entry.SessionID = call.Session.ID()
		if init := call.Session.InitializeParams(); init != nil && init.ClientInfo != nil {
			entry.ClientName = init.ClientInfo.Name
			entry.ClientVersion = init.ClientInfo.Version
		}
	}
	entry.Server, entry.ServerTool = connectedTarget(call.Params)
	return entry
}

// auditArguments is the audit log's copy of the arguments of the call
// params. A memory's text is left out of it.
func auditArguments(params *mcp.CallToolParamsRaw) string {
	if params.Name == "create_memory" {
		return redactMemoryArguments(params.Arguments)
	}
	return string(params.Arguments)
}

// connectedTarget names the connected server and tool a call runs: the
// namespaced tool itself, or the tool call_tool was asked to run. Both are
// empty for pear's own tools.
func connectedTarget(params *mcp.CallToolParamsRaw) (server, tool string) {
	name := params.Name
	if name == "call_tool" {
		var in callToolInput
		if json.Unmarshal(params.Arguments, &in) != nil {
			return "", ""
		}
		name = in.Name
	}
	server, tool, ok := splitNamespacedTool(name)
	if !ok {
		return "", ""
	}
	return server, tool
}

// setOutcome fills in how a call that returned result and err went.
func setOutcome(entry *mcpaudit.ToolCall, result mcp.Result, err error) {
	if err != nil {
		entry.Outcome = mcpaudit.OutcomeError
		entry.Error = err.Error()
		return
	}
	entry.Outcome = mcpaudit.OutcomeOK
	if result == nil {
		return
	}
	if raw, merr := json.Marshal(result); merr == nil {
		entry.ResultBytes = int64(len(raw))
	}
	res, ok := result.(*mcp.CallToolResult)
	if !ok || !res.IsError {
		return
	}
	entry.Outcome = mcpaudit.OutcomeToolError
	var text []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text = append(text, t.Text)
		}
	}
	entry.Error = strings.Join(text, "\n")
}
