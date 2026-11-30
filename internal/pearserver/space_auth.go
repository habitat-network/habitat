package pearserver

import (
	"net/http"
	"strings"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/utils"
)

// specAuth restricts an endpoint to the auth methods the permissioned-data
// proposal lists for it. The network.habitat.* registrations of the same
// handlers are Habitat's own: members whose account lives on another PDS
// reach them through Atproto-Proxy, which arrives as service auth, so those
// names also accept it. The com.atproto.* names take exactly methods.
func specAuth(
	r *http.Request,
	methods ...authn.ValidatorMethod,
) utils.Opt[authn.EndpointOptions] {
	if strings.HasPrefix(r.URL.Path, "/xrpc/network.habitat.") {
		methods = append(methods[:len(methods):len(methods)], authn.ValidatorMethodServiceAuth)
	}
	return authn.WithMethods(methods...)
}
