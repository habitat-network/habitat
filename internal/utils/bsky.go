package utils

import (
	"context"
	"net/http"

	"github.com/bluesky-social/indigo/api/bsky"
	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bradenaw/juniper/xslices"
)

const (
	// PublicAppView is Bluesky's public AppView, which serves anyone's
	// profile and social graph without authentication.
	PublicAppView = "https://public.api.bsky.app"
	host          = PublicAppView
)

func FetchFollowers(ctx context.Context, did syntax.DID) ([]syntax.DID, error) {
	client := atclient.NewAPIClient(host)

	output, err := bsky.GraphGetFollowers(ctx, client, did.String(), "", 0, "")
	if err != nil {
		return nil, err
	}

	followers := xslices.Map(output.Followers, func(a *bsky.ActorDefs_ProfileView) syntax.DID {
		return syntax.DID(a.Did)
	})

	return followers, nil
}

// maxBskyProfilesPerCall is app.bsky.actor.getProfiles' own limit on the
// number of actors accepted in a single request.
const maxBskyProfilesPerCall = 25

// FetchProfiles batch-fetches public Bluesky profiles for dids from the
// AppView at appView (PublicAppView if empty) over httpClient (the default
// if nil), chunking the request to respect its per-call actor limit. dids
// with no Bluesky account are simply absent from the result.
func FetchProfiles(
	ctx context.Context,
	appView string,
	httpClient *http.Client,
	dids []syntax.DID,
) ([]*bsky.ActorDefs_ProfileViewDetailed, error) {
	if len(dids) == 0 {
		return nil, nil
	}
	if appView == "" {
		appView = PublicAppView
	}
	client := atclient.NewAPIClient(appView)
	if httpClient != nil {
		client.Client = httpClient
	}

	var profiles []*bsky.ActorDefs_ProfileViewDetailed
	for chunkStart := 0; chunkStart < len(dids); chunkStart += maxBskyProfilesPerCall {
		chunkEnd := min(chunkStart+maxBskyProfilesPerCall, len(dids))
		actors := xslices.Map(
			dids[chunkStart:chunkEnd],
			func(d syntax.DID) string { return d.String() },
		)
		output, err := bsky.ActorGetProfiles(ctx, client, actors)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, output.Profiles...)
	}
	return profiles, nil
}
