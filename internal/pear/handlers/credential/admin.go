// Package credential serves network.habitat.credential.*: an org's admins
// connect source accounts and grant apps their use (service auth, through
// the member's PDS, like the LLM and MCP methods), and an app acting as the
// group, through the group's OAuth session, uses a connection it was
// granted without ever seeing its secret.
package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// AddConnection implements network.habitat.credential.addConnection.
func AddConnection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialAddConnectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.addConnection") {
		return
	}
	values := make(map[string]string, len(input.Fields))
	for _, f := range input.Fields {
		values[f.Name] = f.Value
	}
	conn, err := s.Credentials.ConnectWithForm(ctx, credentials.ConnectInput{
		Org:      org,
		Provider: credentials.ProviderID(input.Provider),
		Name:     input.Name,
		Actor:    member,
	}, values)
	if err != nil {
		// An unknown provider, a taken name and the provider's own checks of
		// the fields all mean the input was wrong.
		httpx.WriteInvalidRequest(ctx, w, "add connection", err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialAddConnectionOutput{
		Connection: connectionToAPI(conn, nil),
	})
}

// ListConnections implements network.habitat.credential.listConnections.
func ListConnections(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, r.URL.Query().Get("org"), "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.listConnections") {
		return
	}
	conns, err := s.Credentials.ListConnections(ctx, org, "")
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list connections: %w", err))
		return
	}
	out := habitat.NetworkHabitatCredentialListConnectionsOutput{
		Connections: make([]habitat.NetworkHabitatCredentialDefsConnection, 0, len(conns)),
	}
	for _, c := range conns {
		grants, err := s.Credentials.ListGrants(ctx, org, c.ID)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("list grants: %w", err))
			return
		}
		out.Connections = append(out.Connections, connectionToAPI(c, grants))
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}

// Grant implements network.habitat.credential.grant.
func Grant(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialGrantInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.grant") {
		return
	}
	consumer := credentials.ConsumerID(input.Consumer)
	if consumer.Internal() {
		httpx.WriteInvalidRequest(ctx, w, "grant", errors.New("pear's own consumers are not granted here"))
		return
	}
	actions := make([]credentials.Action, 0, len(input.Actions))
	for _, a := range input.Actions {
		actions = append(actions, credentials.Action(a))
	}
	err := s.Credentials.Grant(ctx, org, credentials.ConnectionID(input.Connection), consumer, actions, member)
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		httpx.WriteError(ctx, w, "ConnectionUnavailable", "no such connection", http.StatusBadRequest)
		return
	case err != nil:
		httpx.WriteInvalidRequest(ctx, w, "grant", err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, struct{}{})
}

func connectionToAPI(c credentials.Connection, grants []credentials.Grant) habitat.NetworkHabitatCredentialDefsConnection {
	out := habitat.NetworkHabitatCredentialDefsConnection{
		Id:       string(c.ID),
		Provider: string(c.Provider),
		Name:     c.Name,
		Status:   string(c.Status),
	}
	for _, g := range grants {
		actions := make([]string, 0, len(g.Actions))
		for _, a := range g.Actions {
			actions = append(actions, string(a))
		}
		out.Grants = append(out.Grants, habitat.NetworkHabitatCredentialDefsGrant{
			Consumer: string(g.Consumer),
			Actions:  actions,
		})
	}
	return out
}

// StartConnection implements network.habitat.credential.startConnection.
func StartConnection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialStartConnectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.startConnection") {
		return
	}
	redirect, err := url.Parse(input.RedirectUri)
	if err != nil || redirect.Scheme != "https" || redirect.Host == "" {
		httpx.WriteInvalidRequest(ctx, w, "start connection", errors.New("redirectUri must be an https URL"))
		return
	}
	authURL, err := s.Credentials.StartConnection(ctx, credentials.ConnectInput{
		Org:      org,
		Provider: credentials.ProviderID(input.Provider),
		Name:     input.Name,
		Actor:    member,
	}, input.RedirectUri)
	if err != nil {
		// An unknown provider, or one that connects without a redirect.
		httpx.WriteInvalidRequest(ctx, w, "start connection", err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialStartConnectionOutput{
		AuthorizationUrl: authURL,
	})
}

// CompleteConnection implements network.habitat.credential.completeConnection.
// The store checks that the caller is the member who started the flow.
func CompleteConnection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialCompleteConnectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.completeConnection") {
		return
	}
	callback, err := url.ParseQuery(input.Callback)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "complete connection", err)
		return
	}
	conn, err := s.Credentials.CompleteConnection(ctx, member, callback.Get("state"), callback)
	switch {
	case errors.Is(err, credentials.ErrDenied):
		httpx.WriteError(ctx, w, "Forbidden", "this connection was started by someone else", http.StatusForbidden)
		return
	case err != nil:
		// An unknown or expired state, or the source refused.
		httpx.WriteInvalidRequest(ctx, w, "complete connection", err)
		return
	}
	if conn.Org != org {
		httpx.WriteInvalidRequest(ctx, w, "complete connection", errors.New("the connection is another group's"))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialCompleteConnectionOutput{
		Connection: connectionToAPI(conn, nil),
	})
}
