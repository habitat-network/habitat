package space

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacestream"
)

// Subscribe implements network.habitat.space.subscribe: a WebSocket stream of
// the record writes and space deletions this host holds, for every space the
// caller may read. See package spacestream.
func Subscribe(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := spacestream.ParseQuery(r.URL.Query())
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
	sub, err := spacestream.Prepare(spacestream.Subscription{
		Query:     query,
		Reader:    streamReader(grant),
		ExpiresAt: grant.ExpiresAt,
	})
	if errors.Is(err, spacestream.ErrCredentialMismatch) {
		httpx.WriteInvalidRequest(ctx, w, "invalid spaces filter", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	// Once upgraded the response is the stream, so an error ending it can
	// only be logged.
	if err := s.SpaceStream.ServeWebSocket(w, r, sub); err != nil {
		slog.WarnContext(ctx, "subscribe stream ended", "err", err)
	}
}

// streamReader is who a stream granted to a caller is for.
func streamReader(grant authn.ReadGrant) spacestream.Reader {
	if grant.Space != "" {
		return spacestream.SpaceCredentialReader{Space: grant.Space}
	}
	return spacestream.UserReader{DID: grant.Reader, Scope: grant.Limit}
}
