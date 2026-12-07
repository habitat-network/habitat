package pearserver

import (
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/opt"
)

func llmConnectionToAPI(c *llmgateway.Connection) habitat.LlmDefs_Connection {
	return habitat.LlmDefs_Connection{
		Id:          string(c.ID),
		Name:        c.Name,
		Description: opt.String(c.Description),
		Provider:    string(c.Provider),
		Model:       c.Model,
		BaseUrl:     opt.String(c.BaseURL),
		HasApiKey:   c.HasAPIKey,
	}
}
