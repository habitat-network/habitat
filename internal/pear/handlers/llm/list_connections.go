package llm

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListConnections implements network.habitat.llm.listConnections.
func ListConnections(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var params habitat.NetworkHabitatLlmListConnectionsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.llm.listConnections") {
		return
	}

	conns, err := s.LLMStore.List(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list llm connections: %w", err))
		return
	}
	out := make([]habitat.NetworkHabitatLlmDefsConnection, len(conns))
	for i, conn := range conns {
		out[i] = llmConnectionToAPI(conn)
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		habitat.NetworkHabitatLlmListConnectionsOutput{Connections: out},
	)
}
