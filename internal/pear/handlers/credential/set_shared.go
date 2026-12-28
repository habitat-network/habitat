package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// SetShared implements network.habitat.credential.setShared: the caller
// shares their own member connection with the org's connectors, or stops.
// Another member's connection, an org connection, and one of a Private
// provider answer ConnectionNotFound, as disconnect does.
func SetShared(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialSetSharedInput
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
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.setShared") {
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
	if private(s, conn.Provider) {
		writeConnectionNotFound(ctx, w)
		return
	}
	err = s.Credentials.SetShared(ctx, org, member, id, input.Shared)
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		writeConnectionNotFound(ctx, w)
	case errors.Is(err, credentials.ErrNotShareable):
		httpx.WriteError(ctx, w, "NotShareable",
			"this provider's connections cannot be shared", http.StatusBadRequest)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("set shared: %w", err))
	}
}
