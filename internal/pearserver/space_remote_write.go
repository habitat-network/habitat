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

// hostedHere reports whether space has a row here, so its policy governs who
// may write it. A space that doesn't is either hosted elsewhere, whose repos
// are kept here for the accounts that author them while the authority, which
// knows the policy, is notified, or doesn't exist, which the write itself
// answers with SpaceNotFound.
func (p *PearServer) hostedHere(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
) (hosted, ok bool) {
	hosted, err := p.spacesStore.CheckSpaceExists(r.Context(), space)
	if err != nil {
		httpx.WriteServerError(r.Context(), w, fmt.Errorf("check space host: %w", err))
		return false, false
	}
	return hosted, true
}

// writeRecords applies writes to repo in space and answers any failure on w:
// through the Atmosphere Groups write rules when they govern the space and the
// writer, and as an ordinary write otherwise, which also covers a repo kept
// here for a space hosted elsewhere.
func (p *PearServer) writeRecords(
	w http.ResponseWriter,
	r *http.Request,
	cred *authn.CredentialInfo,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) ([]spaces.WriteResult, bool) {
	ctx := r.Context()
	results, handled, ok := p.guardAtgrpWrites(w, r, cred, space, repo, writes)
	if !ok {
		return nil, false
	}
	if handled {
		return results, true
	}
	results, err := p.spacesStore.ApplyWrites(ctx, space, repo, writes)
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
