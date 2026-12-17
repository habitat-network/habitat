package space

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacestream"
)

// GetSnapshot implements network.habitat.space.getSnapshot: the event log up
// to a pinned tip, paged over plain HTTP, for catching up before following
// network.habitat.space.subscribe. See package spacestream.
func GetSnapshot(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := spacestream.ParseSnapshotQuery(r.URL.Query())
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid query params", err)
		return
	}
	caller, err := s.Authenticator.Authenticate(
		r,
		authn.ValidatorMethodOAuth,
		authn.ValidatorMethodServiceAuth,
		authn.ValidatorMethodSpaceCredential,
	)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	grant, err := caller.Reads(ctx)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	page, err := s.SpaceStream.Snapshot(
		ctx, spacestream.Subscription{Reader: streamReader(grant)}, query,
	)
	if errors.Is(err, spacestream.ErrCredentialMismatch) {
		httpx.WriteInvalidRequest(ctx, w, "invalid spaces filter", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	events := make([]any, len(page.Events))
	for i, e := range page.Events {
		events[i] = json.RawMessage(e)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(habitat.NetworkHabitatSpaceGetSnapshotOutput{
		Events:            events,
		PlannedThroughSeq: int64(page.PlannedThroughSeq),
		TipSeq:            int64(page.TipSeq),
	})
}
