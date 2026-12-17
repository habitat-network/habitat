package wellknown

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/pear/services"
)

// Health is pear's liveness endpoint, used by deploy healthchecks and the
// startup smoke test. It needs no credentials.
func Health(_ *services.Services, w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
