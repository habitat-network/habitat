package handlers

import (
	"context"
	"errors"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// GroupHostCaller authenticates a request for one of the methods a group's
// host serves its members: the group's MCP servers, LLM connections and
// search. A member reaches them through their own PDS, which signs the call
// as them and forwards it here, so only service auth is taken, and member is
// the account it was signed for. It answers failures on w.
//
// What the member's own session may call is decided where the service auth
// is signed ([authn.Caller.MintServiceAuth]). A group's session is signed
// for as the group, which is not one of its own members and holds none of
// its roles, so it is refused by every question asked of the caller here.
func GroupHostCaller(
	s *services.Services,
	w http.ResponseWriter, r *http.Request,
) (caller authn.Caller, member syntax.DID, ok bool) {
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodServiceAuth)
	if err != nil {
		Fail(w, r, err)
		return nil, "", false
	}
	member, ok = caller.Subject()
	if !ok {
		Fail(w, r, authn.ErrNoCredential)
		return nil, "", false
	}
	return caller, member, true
}

// RequireGroupMember asks whether caller acts for a member of the group org,
// answering on w and returning false if not.
func RequireGroupMember(
	w http.ResponseWriter, r *http.Request, caller authn.Caller, org syntax.DID,
) bool {
	err := caller.GroupMember(r.Context(), org)
	return groupAllows(w, r, org, "member", err, "caller is not a member of this group")
}

// RequireGroupMethod asks whether caller may call method, one of the methods
// Habitat serves for a group, for the group org: their roles must grant
// method's rpc: permission. It answers on w and returns false if not.
func RequireGroupMethod(
	w http.ResponseWriter, r *http.Request, caller authn.Caller, org syntax.DID, method syntax.NSID,
) bool {
	err := caller.GroupMethod(r.Context(), org, method)
	return groupAllows(
		w, r, org, "rpc:"+method.String(), err, "caller's roles do not grant "+method.String(),
	)
}

// groupAllows answers err, from a question asked about the group org, on w.
// A group's methods answer a denial with 401 and why, where a space's
// methods say the space is not there.
func groupAllows(
	w http.ResponseWriter, r *http.Request, org syntax.DID, what string, err error, refusal string,
) bool {
	ctx := r.Context()
	switch {
	case err == nil:
		AnnotateAuthz(ctx, org, what, true)
		return true
	case errors.Is(err, authn.ErrDenied):
		AnnotateAuthz(ctx, org, what, false)
		httpx.WriteUnauthorized(ctx, w, refusal, nil)
	default:
		Fail(w, r, err)
	}
	return false
}

// AnnotateAuthz records on the request's span the group an endpoint acts on,
// what the caller had to hold, and whether they did, so traces can be found
// by group and denied requests told apart from failed ones.
func AnnotateAuthz(ctx context.Context, group syntax.DID, required string, authorized bool) {
	trace.SpanFromContext(ctx).SetAttributes(
		telemetry.Org(group),
		attribute.String("habitat.group.required", required),
		attribute.Bool("habitat.group.authorized", authorized),
	)
}
