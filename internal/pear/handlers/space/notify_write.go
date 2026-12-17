package space

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
)

// maxRevClockSkew is how far ahead of this host's clock a notifyWrite rev may
// be before it is rejected as a future timestamp.
const maxRevClockSkew = 5 * time.Minute

// NotifyWrite implements the space-host side of com.atproto.space.notifyRepoUpdate:
// a repo host whose PDS holds a space member's records directly (rather than
// through this host's PutRecord) reports that the repo advanced to a new
// revision, so listWriters can include it. This host records the reported rev
// and commit digest and forwards the notification to any syncers registered
// for the space, exactly as a local write does.
func NotifyWrite(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceNotifyRepoUpdateInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodServiceAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, input.Repo, "repo")
	if !ok {
		return
	}
	// A repo host reports only its own account's repo, and only while the
	// space lets that account write.
	if did, _ := caller.Subject(); did != repo {
		httpx.WriteInvalidRequest(ctx, w, "can't notify for other repo", fmt.Errorf("wrong repo"))
		return
	}
	if err := caller.WriteRepo(ctx, spaceURI, repo); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	rev, err := syntax.ParseTID(input.RepoRev)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "rev must be a TID", err)
		return
	}
	// A rev must not be a future timestamp beyond a short clock skew window,
	// per the spaces proposal; one that is would win every later comparison.
	if rev.Time().After(time.Now().Add(maxRevClockSkew)) {
		httpx.WriteInvalidRequest(ctx, w, "rev is in the future", nil)
		return
	}

	err = s.SpacesStore.RegisterRemoteWrite(
		ctx, spaceURI, repo, rev, []byte(input.Data),
	)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("register remote write: %w", err))
		return
	}
}
