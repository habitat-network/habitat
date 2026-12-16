// Package handlers holds pear's HTTP handlers, one file per handler, in a
// subpackage per lexicon group (space, relationship, mcp, ...). A handler is a
// Func: it takes pear's services along with the response writer and request,
// and parses its input and writes its response itself. This package holds
// what handlers in several groups share.
package handlers

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/pear/services"
)

// Func handles one route with pear's services.
type Func func(s *services.Services, w http.ResponseWriter, r *http.Request)

// Adapt makes fn an http.Handler over s.
func Adapt(s *services.Services, fn Func) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fn(s, w, r)
	})
}
