package wellknown

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// OAuthClientMetadata serves the metadata of pear's OAuth client to members'
// PDSes, at its client ID.
func OAuthClientMetadata(s *services.Services, w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(r.Context(), w, http.StatusOK, s.OAuthClient.ClientMetadata())
}
