package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// UpdateConnection implements network.habitat.llm.updateConnection.
func UpdateConnection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatLlmUpdateConnectionInput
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
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.llm.updateConnection") {
		return
	}

	update := llmgateway.ConnectionUpdate{Actor: member}
	if input.Description != "" {
		update.Description = &input.Description
	}
	if input.Model != "" {
		update.Model = &input.Model
	}
	if input.BaseUrl != "" {
		update.BaseURL = &input.BaseUrl
	}
	if input.ApiKey != "" {
		update.APIKey = &input.ApiKey
	} else if input.ClearApiKey {
		empty := ""
		update.APIKey = &empty
	}

	conn, err := s.LLMStore.Update(ctx, org, llmgateway.ConnectionID(input.Id), update)
	if errors.Is(err, llmgateway.ErrConnectionNotFound) {
		httpx.WriteError(ctx, w, "NotFound", "llm connection not found", http.StatusBadRequest)
		return
	} else if llmgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, "update llm connection", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("update llm connection: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatLlmUpdateConnectionOutput{
		Connection: llmConnectionToAPI(conn),
	})

}
