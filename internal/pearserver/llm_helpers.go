package pearserver

import (
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/llmgateway"
)

func llmConnectionToAPI(c *llmgateway.Connection) habitat.NetworkHabitatLlmDefsConnection {
	return habitat.NetworkHabitatLlmDefsConnection{
		Id:          string(c.ID),
		Name:        c.Name,
		Description: c.Description,
		Provider:    string(c.Provider),
		Model:       c.Model,
		BaseUrl:     c.BaseURL,
		HasApiKey:   c.HasAPIKey,
	}
}
