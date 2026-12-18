package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
)

// Disconnect implements network.habitat.credential.disconnect. The caller's
// own member connection is always theirs to delete; an org connection needs
// manage on it from the caller's roles. Another member's connection, and one
// of a Private provider, answer ConnectionNotFound, as listConnections does
// not show them.
func Disconnect(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialDisconnectInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Id == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.disconnect") {
		return
	}

	id := credentials.ConnectionID(input.Id)
	conn, err := s.Credentials.GetConnection(ctx, org, id)
	if errors.Is(err, credentials.ErrNotFound) {
		writeConnectionNotFound(ctx, w)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get connection: %w", err))
		return
	}
	switch {
	case private(s, conn.Provider), conn.Member != "" && conn.Member != member:
		writeConnectionNotFound(ctx, w)
		return
	case conn.Member == "":
		allowed, err := s.Groups.AllowsCredential(
			ctx, org, member, string(conn.Provider), string(conn.ID), scope.CredentialManage,
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check manage permission: %w", err))
			return
		}
		if !allowed {
			handlers.AnnotateAuthz(ctx, org, "credential:manage", false)
			httpx.WriteError(ctx, w, "Forbidden",
				"caller's roles do not allow managing this connection", http.StatusForbidden)
			return
		}
	}

	err = s.Credentials.DeleteConnection(ctx, org, id, member)
	if errors.Is(err, credentials.ErrNotFound) {
		writeConnectionNotFound(ctx, w)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete connection: %w", err))
		return
	}
}

func writeConnectionNotFound(ctx context.Context, w http.ResponseWriter) {
	httpx.WriteError(ctx, w, "ConnectionNotFound", "connection not found", http.StatusNotFound)
}
