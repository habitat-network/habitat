package pearserver

import (
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/opt"
)

func mcpServerToAPI(s *mcpgateway.Server) habitat.McpDefs_Server {
	return habitat.McpDefs_Server{
		Id:          string(s.Name),
		Name:        string(s.Name),
		Description: opt.String(s.Description),
		AuthType:    string(s.AuthType),
		Url:         opt.String(s.URL),
	}
}
