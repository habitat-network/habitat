package wellknown

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// HostDID serves the host's own DID document, did:web:<domain>.
func HostDID(s *services.Services, w http.ResponseWriter, r *http.Request) {
	did.NewHandler(s.HostIdentity).ServeHTTP(w, r)
}
