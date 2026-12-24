package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// hostedHere reports whether space has a row here. A space that doesn't is
// either hosted elsewhere, whose repos are kept here for the accounts that
// author them while the authority, which knows the policy, is notified, or
// doesn't exist, which the write itself answers with SpaceNotFound.
func hostedHere(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
) (hosted, ok bool) {
	hosted, err := s.SpacesStore.CheckSpaceExists(r.Context(), space)
	if err != nil {
		httpx.WriteServerError(r.Context(), w, fmt.Errorf("check space host: %w", err))
		return false, false
	}
	return hosted, true
}

// writesAs is the account whose repo and spaces caller writes: the group's for
// a caller acting for one, and its own for any other. It is for asking the
// caller what it may do there, never permission by itself.
func writesAs(caller authn.Caller) (syntax.DID, bool) {
	if acting, ok := caller.AsGroupActor(); ok {
		return acting.Group, acting.Group != ""
	}
	return caller.Subject()
}

// repoWriter authenticates the request as an OAuth session and checks that
// it acts as repo, the repo the request names. It answers failures on w.
func repoWriter(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	rawRepo string,
) (caller authn.Caller, repo syntax.DID, ok bool) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return nil, "", false
	}
	subject, ok := writesAs(caller)
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return nil, "", false
	}
	repo, ok = httpx.ParseDIDInput(ctx, w, rawRepo, "repo")
	if !ok {
		return nil, "", false
	}
	if subject != repo {
		httpx.WriteInvalidRequest(ctx, w, "can't write to other repo", errors.New("wrong repo"))
		return nil, "", false
	}
	return caller, repo, true
}

// writeRecords applies writes to repo in space for caller, which has already
// been asked whether it may write or delete there, and answers any failure
// on w: through the Atmosphere Groups write rules when they govern the space
// and the writer, and as an ordinary write otherwise, which also covers a
// repo kept here for a space hosted elsewhere.
func writeRecords(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) ([]spaces.WriteResult, bool) {
	ctx := r.Context()
	results, handled, ok := guardWrites(s, w, r, caller, space, repo, writes)
	if !ok {
		return nil, false
	}
	if handled {
		return results, true
	}
	results, err := s.SpacesStore.ApplyWrites(ctx, space, repo, writes)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordNotFound):
		httpx.WriteRecordNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordAlreadyExists):
		httpx.WriteRecordAlreadyExists(ctx, w, err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("apply writes: %w", err))
	default:
		return results, true
	}
	return nil, false
}
