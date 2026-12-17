package llm

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// AddConnection implements network.habitat.llm.addConnection.
func AddConnection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatLlmAddConnectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.llm.addConnection") {
		return
	}

	conn, err := s.LLMStore.Add(ctx, org, llmgateway.NewConnection{
		Name:        input.Name,
		Description: input.Description,
		Provider:    llmgateway.Provider(input.Provider),
		Model:       input.Model,
		BaseURL:     input.BaseUrl,
		APIKey:      input.ApiKey,
		Actor:       member,
	})
	if llmgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, "add llm connection", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add llm connection: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatLlmAddConnectionOutput{
		Connection: llmConnectionToAPI(conn),
	})

}
