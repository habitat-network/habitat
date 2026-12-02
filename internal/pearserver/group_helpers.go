package pearserver

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// handleLabelRegex matches a single handle label per the atproto handle
// grammar (github.com/bluesky-social/indigo/atproto/syntax.ParseHandle),
// minus the "." and repeated-label parts, since group handles are a single
// label (e.g. "acme"), not a full dotted handle.
var handleLabelRegex = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// parseHandle validates that handleStr is a single label suitable for use as
// the group's subdomain (e.g. "acme"), not a full dotted handle.
func parseHandle(ctx context.Context, w http.ResponseWriter, handleStr string) bool {
	if !handleLabelRegex.MatchString(handleStr) {
		httpx.WriteInvalidRequest(ctx, w, fmt.Sprintf("invalid handle: %s", handleStr), nil)
		return false
	}
	return true
}

// writeHandleTaken answers a group creation whose handle already belongs to
// another identity, so clients can tell it apart from a server failure.
func writeHandleTaken(ctx context.Context, w http.ResponseWriter) {
	httpx.WriteError(ctx, w, "HandleTaken", "handle is already taken", http.StatusConflict)
}

// annotateAuthz records on the request's span the group an endpoint acts on,
// what the caller had to hold, and whether they did, so traces can be found
// by group and denied requests told apart from failed ones.
func annotateAuthz(ctx context.Context, group syntax.DID, required string, authorized bool) {
	trace.SpanFromContext(ctx).SetAttributes(
		telemetry.Org(group),
		attribute.String("habitat.group.required", required),
		attribute.Bool("habitat.group.authorized", authorized),
	)
}
