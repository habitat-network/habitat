package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// hostedElsewhere reports whether space belongs to an authority on another
// host. Its repos are kept here for the account that authored them, and the
// authority is notified, because the space's own policy isn't known locally.
// A space this host should have but doesn't reports false, so the caller's
// ordinary path answers SpaceNotFound.
func (p *PearServer) hostedElsewhere(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
) (remote, ok bool) {
	remote, err := p.spacesStore.HostedElsewhere(r.Context(), space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return false, true
	} else if err != nil {
		httpx.WriteServerError(r.Context(), w, fmt.Errorf("check space host: %w", err))
		return false, false
	}
	return remote, true
}

// writeRecords applies writes to repo in space and answers any failure on w:
// as a write to a repo kept here for a space hosted elsewhere when remote is
// set, through the Atmosphere Groups write rules when they govern the space
// and the writer, and as an ordinary write otherwise.
func (p *PearServer) writeRecords(
	w http.ResponseWriter,
	r *http.Request,
	cred *authn.CredentialInfo,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	remote bool,
	writes []spaces.Write,
) ([]spaces.WriteResult, bool) {
	ctx := r.Context()
	var results []spaces.WriteResult
	var err error
	if remote {
		results, err = p.spacesStore.ApplyRemoteWrites(ctx, space, repo, writes)
	} else {
		var handled, ok bool
		results, handled, ok = p.guardAtgrpWrites(w, r, cred, space, repo, writes)
		if !ok {
			return nil, false
		}
		if handled {
			return results, true
		}
		results, err = p.spacesStore.ApplyWrites(ctx, space, repo, writes)
	}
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
