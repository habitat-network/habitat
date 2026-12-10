package pearserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpaudit"
	"github.com/habitat-network/habitat/internal/oauthserver"
)

// ClientInfos looks up how OAuth clients present themselves.
// [*oauthserver.OAuthServer] implements it.
type ClientInfos interface {
	ClientInfo(ctx context.Context, id authn.ClientID) (oauthserver.ClientInfo, error)
}

// ListToolCalls implements network.habitat.mcp.listToolCalls. A member whose
// roles grant the MCP configuration methods sees every call to the org's MCP
// endpoint; any other member only the calls they made or authorized.
func (p *PearServer) ListToolCalls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
	if !ok {
		return
	}

	query := r.URL.Query()
	org, ok := httpx.ParseDIDInput(ctx, w, query.Get("org"), "org")
	if !ok {
		return
	}
	var actor syntax.DID
	if raw := query.Get("actor"); raw != "" {
		if actor, ok = httpx.ParseDIDInput(ctx, w, raw, "actor"); !ok {
			return
		}
	}
	limit := 0
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > mcpaudit.MaxLimit {
			httpx.WriteInvalidRequest(ctx, w, "limit must be between 1 and 100", err)
			return
		}
		limit = n
	}

	if !p.requireMember(ctx, w, org, credInfo.Subject) {
		return
	}
	seesAll, err := p.canConfigureMCP(ctx, org, credInfo.Subject)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check group permission: %w", err))
		return
	}
	if !seesAll {
		if actor != "" && actor != credInfo.Subject {
			httpx.WriteUnauthorized(ctx, w, "caller may only list their own tool calls", nil)
			return
		}
		actor = credInfo.Subject
	}

	page, err := p.mcpAudit.List(ctx, mcpaudit.ListParams{
		Org: org, Actor: actor, Cursor: query.Get("cursor"), Limit: limit,
	})
	if errors.Is(err, mcpaudit.ErrInvalidCursor) {
		httpx.WriteInvalidRequest(ctx, w, "invalid cursor", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}

	clients := p.clientInfos(ctx, page.Calls)
	out := habitat.NetworkHabitatMcpListToolCallsOutput{
		Calls:  make([]habitat.NetworkHabitatMcpListToolCallsToolCall, len(page.Calls)),
		Cursor: page.NextCursor,
	}
	for i, call := range page.Calls {
		info := clients[call.ClientID]
		out.Calls[i] = habitat.NetworkHabitatMcpListToolCallsToolCall{
			Id:         strconv.FormatInt(call.ID, 10),
			CalledAt:   call.CalledAt.UTC().Format(time.RFC3339Nano),
			Actor:      call.Actor.String(),
			Authorizer: call.Authorizer,
			Client: habitat.NetworkHabitatMcpListToolCallsClient{
				ClientId:              string(call.ClientID),
				Name:                  info.Name,
				Uri:                   info.URI,
				LogoUri:               info.LogoURI,
				ImplementationName:    call.ClientName,
				ImplementationVersion: call.ClientVersion,
			},
			SessionId:          call.SessionID,
			Tool:               call.Tool,
			Server:             call.Server,
			ServerTool:         call.ServerTool,
			Arguments:          call.Arguments,
			ArgumentsTruncated: call.ArgumentsTruncated,
			Outcome:            string(call.Outcome),
			Error:              call.Error,
			DurationMs:         call.DurationMs,
			ResultBytes:        call.ResultBytes,
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}

// canConfigureMCP reports whether caller's roles in org grant the MCP
// configuration methods, which also lets them read every member's tool calls.
func (p *PearServer) canConfigureMCP(
	ctx context.Context, org, caller syntax.DID,
) (bool, error) {
	if p.groups == nil {
		return false, nil
	}
	ok, err := p.groups.AllowsMethod(ctx, org, caller, syntax.NSID(atgrp.MCPConfigureMethods[0]))
	annotateAuthz(ctx, org, "rpc:"+atgrp.MCPConfigureMethods[0], ok)
	return ok, err
}

// clientInfos looks up each distinct client among calls once. A client that
// can't be looked up is logged and left unnamed.
func (p *PearServer) clientInfos(
	ctx context.Context, calls []mcpaudit.ToolCall,
) map[authn.ClientID]oauthserver.ClientInfo {
	infos := make(map[authn.ClientID]oauthserver.ClientInfo)
	if p.clients == nil {
		return infos
	}
	for _, call := range calls {
		if call.ClientID == "" {
			continue
		}
		if _, seen := infos[call.ClientID]; seen {
			continue
		}
		info, err := p.clients.ClientInfo(ctx, call.ClientID)
		if err != nil {
			slog.WarnContext(
				ctx,
				"mcp audit: looking up client",
				"client",
				call.ClientID,
				"err",
				err,
			)
		}
		infos[call.ClientID] = info
	}
	return infos
}
