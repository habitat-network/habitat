package sap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/pkg/sap/credential"
	"github.com/habitat-network/habitat/pkg/sap/writers"
)

// HandleNotifications mounts on mux the methods a space host calls on the
// notification endpoint sap registers through authorizeSpaceSync
// (Config.Endpoint): com.atproto.space.confirmRegistration and
// com.atproto.space.notifySpaceUpdate. Mount them on sap's public listener;
// neither method takes auth beyond the registration's token.
func (s *Sap) HandleNotifications(mux *http.ServeMux) {
	mux.HandleFunc("/xrpc/com.atproto.space.confirmRegistration", s.handleConfirmRegistration)
	mux.HandleFunc("/xrpc/com.atproto.space.notifySpaceUpdate", s.handleNotifySpaceUpdate)
}

// handleConfirmRegistration answers com.atproto.space.confirmRegistration,
// which a space host calls before registering sap's endpoint for a space's
// notifications (see credential.Manager): sap confirms only a registration
// carrying the token it issued for that space, by echoing the challenge.
func (s *Sap) handleConfirmRegistration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceConfirmRegistrationInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space")
	if !ok {
		return
	}
	if !s.validNotifyToken(space, input.Token) {
		httpx.WriteError(ctx, w, "InvalidToken", "unknown registration", http.StatusBadRequest)
		return
	}
	httpx.WriteJSON(ctx, w, comatproto.ComAtprotoSpaceConfirmRegistrationOutput{
		Challenge: input.Challenge,
	})
}

// notifySpaceUpdate is com.atproto.space.notifySpaceUpdate's input with its
// update union decoded: the variant's $type, and the fields any variant
// carries.
type notifySpaceUpdate struct {
	Space  string         `json:"space"`
	Token  string         `json:"token"`
	Update writers.Update `json:"update"`
}

// Variants of notifySpaceUpdate's update besides the writer updates.
const (
	updateSpaceDeleted        = "com.atproto.space.notifySpaceUpdate#spaceDeleted"
	updateRegistrationExpired = "com.atproto.space.notifySpaceUpdate#registrationExpired"
)

// handleNotifySpaceUpdate receives com.atproto.space.notifySpaceUpdate, which a
// space host delivers to the endpoint sap registered for the space: a write
// syncs the repo right away instead of waiting for the next
// crawl (and, for chalk's docs collection, lands in the outbox). The token
// authenticates the delivery: only the host sap registered with holds it.
func (s *Sap) handleNotifySpaceUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input notifySpaceUpdate
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space")
	if !ok {
		return
	}
	if !s.validNotifyToken(space, input.Token) {
		httpx.WriteError(ctx, w, "InvalidToken", "unknown registration", http.StatusBadRequest)
		return
	}
	u := input.Update
	spaceRev, ok := parseOptionalTID(ctx, w, u.SpaceRev, "spaceRev")
	if !ok {
		return
	}
	prevSpaceRev, ok := parseOptionalTID(ctx, w, u.PrevSpaceRev, "prevSpaceRev")
	if !ok {
		return
	}

	var err error
	switch u.Type {
	case writers.TypeRepoWrite:
		repo, ok := httpx.ParseDIDInput(ctx, w, u.Repo, "repo")
		if !ok {
			return
		}
		repoRev, perr := syntax.ParseTID(u.RepoRev)
		if perr != nil {
			httpx.WriteInvalidRequest(ctx, w, "invalid repoRev", perr)
			return
		}
		err = s.engine.NotifyWrite(ctx, space, repo, repoRev, u.Data, spaceRev, prevSpaceRev)
	case writers.TypeRepoRemoved:
		err = s.engine.ObserveSpaceRev(ctx, space, spaceRev, prevSpaceRev)
	case updateRegistrationExpired:
		err = s.registrationExpired(ctx, space, spaceRev)
	case updateSpaceDeleted:
		err = s.spaceDeleted(ctx, space)
	default:
		// An update this version doesn't know; the next crawl converges.
		slog.WarnContext(ctx, "unknown notifySpaceUpdate variant", "type", u.Type)
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("notify space update: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, map[string]string{})
}

// parseOptionalTID parses a TID field that may be absent, replying 400 when it
// is present but malformed.
func parseOptionalTID(
	ctx context.Context,
	w http.ResponseWriter,
	in string,
	name string,
) (syntax.TID, bool) {
	if in == "" {
		return "", true
	}
	tid, err := syntax.ParseTID(in)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid "+name, err)
		return "", false
	}
	return tid, true
}

// validNotifyToken reports whether token is the one sap registered its
// notification endpoint for space with. It is false when sap registers for no
// notifications.
func (s *Sap) validNotifyToken(space habitat_syntax.SpaceURI, token string) bool {
	return s.notifyTokens != nil && s.notifyTokens.Valid(space, token)
}

// registrationExpired answers a registrationExpired update: sap's registration
// for space lapsed at some update before spaceRev. It authorizes again, which
// registers anew, and catches the space up to spaceRev.
func (s *Sap) registrationExpired(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	spaceRev syntax.TID,
) error {
	if err := s.credentials.Reauthorize(ctx, space); err != nil {
		if errors.Is(err, credential.ErrSpaceDeleted) {
			return nil // the deletion is already being dropped
		}
		return fmt.Errorf("reauthorize: %w", err)
	}
	return s.engine.ObserveSpaceRev(ctx, space, spaceRev, "")
}

// spaceDeleted answers a spaceDeleted update. As the protocol asks, the
// deletion is confirmed with authorizeSpaceSync before the space's data is
// dropped: a host that answers SpaceDeleted triggers the drop (see
// credential.Manager.OnSpaceDeleted), and one that still authorizes reads
// leaves the space as it is.
func (s *Sap) spaceDeleted(ctx context.Context, space habitat_syntax.SpaceURI) error {
	err := s.credentials.Reauthorize(ctx, space)
	if err == nil || errors.Is(err, credential.ErrSpaceDeleted) {
		return nil
	}
	return fmt.Errorf("confirm space deletion: %w", err)
}
