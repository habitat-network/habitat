package pearserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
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

// profileReadConcurrency bounds getProfiles' concurrent identity lookups and
// PDS reads.
const profileReadConcurrency = 8

// GetProfiles implements network.habitat.actor.getProfiles: the profiles of
// the people in dids, as Habitat shows them. Each one has the handle their
// DID document claims (resolved through pear's directory, which knows
// Habitat-hosted identities), and their public Bluesky profile: from the
// AppView, else the app.bsky.actor.profile record on their own PDS for an
// account the AppView hasn't indexed. Someone with neither is just their
// handle.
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

	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatActorGetProfilesOutput{
		Profiles: p.buildProfileViews(ctx, dids),
	})
}

// buildProfileViews resolves dids' profiles. Every lookup only enriches a
// view, so a failed one (the AppView or a PDS down, an identity that won't
// resolve) leaves that person with less rather than failing the request.
func (p *PearServer) buildProfileViews(
	ctx context.Context,
	dids []syntax.DID,
) []habitat.NetworkHabitatActorGetProfilesProfileView {
	appViewCtx, cancel := context.WithTimeout(ctx, appViewTimeout)
	defer cancel()
	bskyProfiles, err := utils.FetchProfiles(appViewCtx, p.bskyAppView, p.profileClient, dids)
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
// had one, else the profile record on its PDS.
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
		return view
	}
	if err != nil {
		return view
	}
	pds := ident.PDSEndpoint()
	if pds == "" {
		return view
	}
	record, err := p.readPDSProfile(ctx, pds, did)
	if err != nil {
		slog.DebugContext(ctx, "read profile record", "did", did, "err", err)
		return view
	}
	view.DisplayName = deref(record.DisplayName)
	view.Bio = deref(record.Description)
	if record.Avatar != nil && record.Avatar.Ref.Defined() {
		blob, err := url.Parse(pds)
		if err == nil {
			blob = blob.JoinPath("/xrpc/com.atproto.sync.getBlob")
			blob.RawQuery = url.Values{
				"did": {did.String()},
				"cid": {record.Avatar.Ref.String()},
			}.Encode()
			view.AvatarUrl = blob.String()
		}
	}
	return view
}

// readPDSProfile reads did's app.bsky.actor.profile record from its PDS.
func (p *PearServer) readPDSProfile(
	ctx context.Context,
	pds string,
	did syntax.DID,
) (*bsky.ActorProfile, error) {
	u, err := url.Parse(pds)
	if err != nil {
		return nil, fmt.Errorf("parse pds endpoint: %w", err)
	}
	u = u.JoinPath("/xrpc/com.atproto.repo.getRecord")
	u.RawQuery = url.Values{
		"repo":       {did.String()},
		"collection": {"app.bsky.actor.profile"},
		"rkey":       {"self"},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, err
	}
	res, err := p.profileClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("getRecord: %s", res.Status)
	}
	var out struct {
		Value bsky.ActorProfile `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode profile record: %w", err)
	}
	return &out.Value, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
