package pearserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/api/bsky"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

// maxProfileDids is getProfiles' limit on dids, from its lexicon.
const maxProfileDids = 100

// appViewTimeout bounds getProfiles' wait for the AppView, which only
// enriches the profiles, so a slow or unreachable one doesn't hold up the
// response.
const appViewTimeout = 5 * time.Second

// profileReadConcurrency bounds getProfiles' concurrent identity lookups.
const profileReadConcurrency = 8

// GetProfiles implements network.habitat.actor.getProfiles: the profiles of
// the people in dids, as Habitat shows them. Each one has the handle their
// DID document claims (resolved through pear's directory, which knows
// Habitat-hosted identities), and their public Bluesky profile from the
// AppView. Someone the AppView doesn't know is just their handle.
//
// Any signed-in caller may look anyone up. With org, the caller must be a
// member of that group.
func (p *PearServer) GetProfiles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
	if !ok {
		return
	}

	var params habitat.NetworkHabitatActorGetProfilesParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	if params.Org != "" {
		org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
		if !ok {
			return
		}
		if !p.requireMember(ctx, w, org, credInfo.Subject) {
			return
		}
	}
	if len(params.Dids) > maxProfileDids {
		httpx.WriteInvalidRequest(
			ctx, w, fmt.Sprintf("at most %d dids", maxProfileDids), nil,
		)
		return
	}
	dids := make([]syntax.DID, 0, len(params.Dids))
	seen := make(map[syntax.DID]bool, len(params.Dids))
	for _, didStr := range params.Dids {
		did, ok := httpx.ParseDIDInput(ctx, w, didStr, "dids")
		if !ok {
			return
		}
		if !seen[did] {
			seen[did] = true
			dids = append(dids, did)
		}
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatActorGetProfilesOutput{
		Profiles: p.ProfileViews(ctx, dids),
	})

}

// ProfileViews resolves dids' profiles, one view per DID in order. Every lookup
// only enriches a view, so a failed one (the AppView down, an identity that
// won't resolve) leaves that person with less rather than failing the request.
// It does no authorization: callers must already be allowed to see these people.
func (p *PearServer) ProfileViews(
	ctx context.Context,
	dids []syntax.DID,
) []habitat.NetworkHabitatActorGetProfilesProfileView {
	appViewCtx, cancel := context.WithTimeout(ctx, appViewTimeout)
	defer cancel()
	bskyProfiles, err := utils.FetchProfiles(appViewCtx, p.bskyAppView, nil, dids)
	if err != nil {
		slog.WarnContext(ctx, "fetch bluesky profiles", "err", err)
	}
	bskyByDID := make(map[syntax.DID]*bsky.ActorDefs_ProfileViewDetailed, len(bskyProfiles))
	for _, profile := range bskyProfiles {
		bskyByDID[syntax.DID(profile.Did)] = profile
	}

	views := make([]habitat.NetworkHabitatActorGetProfilesProfileView, len(dids))
	var wg sync.WaitGroup
	sem := make(chan struct{}, profileReadConcurrency)
	for i, did := range dids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			views[i] = p.profileView(ctx, did, bskyByDID[did])
		}()
	}
	wg.Wait()
	return views
}

// profileView is did's profile: its handle, and fromAppView if the AppView
// had one.
func (p *PearServer) profileView(
	ctx context.Context,
	did syntax.DID,
	fromAppView *bsky.ActorDefs_ProfileViewDetailed,
) habitat.NetworkHabitatActorGetProfilesProfileView {
	view := habitat.NetworkHabitatActorGetProfilesProfileView{
		Did:    did.String(),
		Handle: did.String(),
	}
	ident, err := p.dir.LookupDID(ctx, did)
	if err == nil && !ident.Handle.IsInvalidHandle() {
		view.Handle = ident.Handle.String()
	}
	if fromAppView != nil {
		view.DisplayName = deref(fromAppView.DisplayName)
		view.Bio = deref(fromAppView.Description)
		view.AvatarUrl = deref(fromAppView.Avatar)
	}
	return view
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
