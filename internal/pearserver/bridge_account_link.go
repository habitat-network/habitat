package pearserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/httpx"
)

// The member methods for linking source accounts. A member reaches them
// through their own PDS, as the MCP methods: service auth only, and the
// member is the account it was signed for.
const (
	startAccountLinkMethod = syntax.NSID("network.habitat.bridge.startAccountLink")
	unlinkAccountMethod    = syntax.NSID("network.habitat.bridge.unlinkAccount")
	listAccountLinksMethod = syntax.NSID("network.habitat.bridge.listAccountLinks")
)

// StartAccountLink implements network.habitat.bridge.startAccountLink.
func (p *PearServer) StartAccountLink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatBridgeStartAccountLinkInput
	group, member, conn, ok := p.bridgeLinkRequest(w, r, startAccountLinkMethod, &input,
		func() (string, string) { return input.Group, input.Connection })
	if !ok {
		return
	}
	authURL, err := p.bridge.StartAccountLink(ctx, group, member, conn)
	if err != nil {
		writeBridgeLinkError(ctx, w, err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatBridgeStartAccountLinkOutput{
		AuthorizationUrl: authURL,
	})
}

// UnlinkAccount implements network.habitat.bridge.unlinkAccount.
func (p *PearServer) UnlinkAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatBridgeUnlinkAccountInput
	group, member, conn, ok := p.bridgeLinkRequest(w, r, unlinkAccountMethod, &input,
		func() (string, string) { return input.Group, input.Connection })
	if !ok {
		return
	}
	if err := p.bridge.UnlinkAccount(ctx, group, member, conn); err != nil {
		writeBridgeLinkError(ctx, w, err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatBridgeUnlinkAccountOutput{})
}

// ListAccountLinks implements network.habitat.bridge.listAccountLinks: the
// caller's own account links in the group. A link names its connection only
// when exactly one of the group's connections has the link's source: a link
// belongs to the source, not to a connection.
func (p *PearServer) ListAccountLinks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if p.bridge == nil {
		httpx.WriteNotSupported(ctx, w, "this host does not run bridges")
		return
	}
	caller, member, ok := p.groupHostCaller(w, r)
	if !ok {
		return
	}
	var params habitat.NetworkHabitatBridgeListAccountLinksParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, params.Group, "group")
	if !ok {
		return
	}
	if !p.requireGroupMethod(w, r, caller, group, listAccountLinksMethod) {
		return
	}

	rows, err := p.bridge.AccountLinks(ctx, group, member)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list account links: %w", err))
		return
	}
	bySource, err := p.connectionsBySource(ctx, group)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	links := make([]habitat.NetworkHabitatBridgeListAccountLinksLink, len(rows))
	for i, row := range rows {
		link := habitat.NetworkHabitatBridgeListAccountLinksLink{
			Source:     row.Source,
			ExternalId: row.Value,
			At:         row.At.UTC().Format(syntax.AtprotoDatetimeLayout),
		}
		link.Connection = string(bySource[row.Source])
		links[i] = link
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatBridgeListAccountLinksOutput{
		Links: links,
	})
}

// connectionsBySource returns the id of group's connection to each source
// it has one to: a group has at most one per source
// ([bridge.Host.CreateConnection]). A group has a handful of connections,
// and the query uses the group index.
func (p *PearServer) connectionsBySource(
	ctx context.Context, group syntax.DID,
) (map[string]bridge.ConnectionID, error) {
	var conns []bridge.Connection
	if err := p.db.WithContext(ctx).Select("id", "source").
		Where(`"group" = ?`, group).Find(&conns).Error; err != nil {
		return nil, fmt.Errorf("list connections of %s: %w", group, err)
	}
	bySource := make(map[string]bridge.ConnectionID, len(conns))
	for _, c := range conns {
		bySource[c.Source] = c.ID
	}
	return bySource, nil
}

// bridgeLinkRequest authenticates a procedure about one connection of a
// group: it decodes the body into input, whose group and connection fields
// fields returns, and checks the caller's roles grant method. It answers
// failures on w.
func (p *PearServer) bridgeLinkRequest(
	w http.ResponseWriter,
	r *http.Request,
	method syntax.NSID,
	input any,
	fields func() (group, conn string),
) (syntax.DID, syntax.DID, bridge.ConnectionID, bool) {
	ctx := r.Context()
	if p.bridge == nil {
		httpx.WriteNotSupported(ctx, w, "this host does not run bridges")
		return "", "", "", false
	}
	caller, member, ok := p.groupHostCaller(w, r)
	if !ok {
		return "", "", "", false
	}
	if err := json.NewDecoder(r.Body).Decode(input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return "", "", "", false
	}
	rawGroup, conn := fields()
	group, ok := httpx.ParseDIDInput(ctx, w, rawGroup, "group")
	if !ok {
		return "", "", "", false
	}
	if conn == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing connection", nil)
		return "", "", "", false
	}
	if !p.requireGroupMethod(w, r, caller, group, method) {
		return "", "", "", false
	}
	return group, member, bridge.ConnectionID(conn), true
}

// writeBridgeLinkError answers err from one of the host's account-link
// methods. A connection of another group is not found, as one that does not
// exist, so a member learns nothing of other groups' connections.
func writeBridgeLinkError(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, bridge.ErrConnectionNotFound):
		httpx.WriteError(ctx, w, "ConnectionNotFound",
			"the group has no such connection", http.StatusBadRequest)
	case errors.Is(err, bridge.ErrConnectionDisabled):
		httpx.WriteError(ctx, w, "ConnectionDisabled",
			"the connection is turned off", http.StatusBadRequest)
	case errors.Is(err, bridge.ErrLinkingNotSupported),
		errors.Is(err, bridge.ErrUnknownSource):
		httpx.WriteError(ctx, w, "LinkingNotSupported",
			"the connection's connector cannot link accounts", http.StatusBadRequest)
	case errors.Is(err, bridge.ErrLinkFailed):
		// The connector could not give its sign-in client: its settings or
		// credentials are wrong. Its words stay in the log.
		slog.WarnContext(ctx, "bridge account link", "err", err)
		httpx.WriteError(ctx, w, "LinkFailed",
			"the connection cannot start a sign-in", http.StatusBadRequest)
	case errors.Is(err, bridge.ErrNotLinked):
		httpx.WriteError(ctx, w, "NotLinked",
			"no account is linked for the connection's source", http.StatusBadRequest)
	case errors.Is(err, bridge.ErrNotMember):
		// The caller's roles granted the method a moment ago.
		httpx.WriteUnauthorized(ctx, w, "caller is not a member of this group", err)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}
