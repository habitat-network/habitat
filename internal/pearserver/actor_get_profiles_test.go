package pearserver_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/utils"
)

const avatarCID = "bafkreibme22gw2h7y2h7tg2fhqotaqjucnbc24deqo72b6mkl2egezxhvy"

// profileFixtures serves a fake AppView that knows bskyUser, and a fake PDS
// holding localUser's profile record, which the AppView doesn't know.
func profileFixtures(t *testing.T) (appView string, dir *identity.MockDirectory) {
	t.Helper()
	appViewSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/xrpc/app.bsky.actor.getProfiles", r.URL.Path)
		var profiles []map[string]any
		for _, actor := range r.URL.Query()["actors"] {
			if actor == bskyUser.String() {
				profiles = append(profiles, map[string]any{
					"did":         actor,
					"handle":      "bsky.example",
					"displayName": "Bluesky Person",
					"avatar":      "https://cdn.bsky.app/avatar.jpg",
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"profiles": profiles})
	}))
	t.Cleanup(appViewSrv.Close)

	pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/xrpc/com.atproto.repo.getRecord" || q.Get("repo") != localUser.String() {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": map[string]any{
				"$type":       "app.bsky.actor.profile",
				"displayName": "Local Person",
				"description": "Hosted on Habitat",
				"avatar": map[string]any{
					"$type":    "blob",
					"ref":      map[string]any{"$link": avatarCID},
					"mimeType": "image/jpeg",
					"size":     1234,
				},
			},
		})
	}))
	t.Cleanup(pds.Close)

	d := identity.NewMockDirectory()
	for did, handle := range map[syntax.DID]string{
		bskyUser:  "bsky.example",
		localUser: "local.example",
	} {
		d.Insert(identity.Identity{
			DID:    did,
			Handle: syntax.Handle(handle),
			Services: map[string]identity.ServiceEndpoint{
				"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: pds.URL},
			},
		})
	}
	return appViewSrv.URL, d
}

var (
	bskyUser  = syntax.DID("did:plc:bskyuser")
	localUser = syntax.DID("did:web:local.example")
)

func newProfileServer(
	t *testing.T, caller syntax.DID, ts *pearserver_testutil.TestServer,
) *pearserver_testutil.TestServer {
	t.Helper()
	appView, dir := profileFixtures(t)
	opts := []utils.Opt[pearserver_testutil.TestServer]{
		pearserver_testutil.WithValidator(authntest.NewSuccessValidator(
			&authn.CredentialInfo{Subject: caller, Method: authn.ValidatorMethodOAuth},
		)),
		pearserver_testutil.WithDirectory(dir),
		pearserver_testutil.WithBskyAppView(appView),
	}
	if ts != nil {
		opts = append(opts,
			pearserver_testutil.WithDB(ts.DB),
			pearserver_testutil.WithFGA(ts.FGA),
			pearserver_testutil.WithSpaceStore(ts.SpaceStore),
		)
	}
	return pearserver_testutil.NewTestServer(t, opts...)
}

func TestServer_GetProfiles(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	unknown := syntax.DID("did:plc:unknown")

	t.Run("without an org, reads the AppView, then the PDS, then the handle", func(t *testing.T) {
		ts := newProfileServer(t, alice, nil)
		var out habitat.NetworkHabitatActorGetProfilesOutput
		code := client.Query(ts.Server.GetProfiles, url.Values{
			"dids": {bskyUser.String(), localUser.String(), unknown.String(), bskyUser.String()},
		}, &out)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Profiles, 3)

		bsky, local, none := out.Profiles[0], out.Profiles[1], out.Profiles[2]
		require.Equal(t, "bsky.example", bsky.Handle)
		require.Equal(t, "Bluesky Person", bsky.DisplayName)
		require.Equal(t, "https://cdn.bsky.app/avatar.jpg", bsky.AvatarUrl)

		require.Equal(t, "local.example", local.Handle)
		require.Equal(t, "Local Person", local.DisplayName)
		require.Equal(t, "Hosted on Habitat", local.Bio)
		require.Contains(t, local.AvatarUrl, "/xrpc/com.atproto.sync.getBlob?")
		require.Contains(t, local.AvatarUrl, "cid="+avatarCID)

		require.Equal(t, unknown.String(), none.Handle)
		require.Empty(t, none.DisplayName)
		require.Empty(t, none.AvatarUrl)
	})

	t.Run("with an org, the caller must be a member", func(t *testing.T) {
		creator := newProfileServer(t, admin, nil)
		group := newTestGroup(t, creator, "gardeners", admin)
		query := url.Values{"org": {group}, "dids": {bskyUser.String()}}

		var out habitat.NetworkHabitatActorGetProfilesOutput
		require.Equal(t, http.StatusOK, client.Query(creator.Server.GetProfiles, query, &out))
		require.Equal(t, "Bluesky Person", out.Profiles[0].DisplayName)

		outsider := newProfileServer(t, alice, creator)
		require.Equal(
			t,
			http.StatusUnauthorized,
			client.Query(outsider.Server.GetProfiles, query, &out),
		)
	})

	t.Run("refuses more than 100 dids", func(t *testing.T) {
		ts := newProfileServer(t, alice, nil)
		dids := make([]string, 101)
		for i := range dids {
			dids[i] = syntax.DID("did:plc:x" + string(rune('a'+i%26)) + string(rune('a'+i/26))).
				String()
		}
		var out habitat.NetworkHabitatActorGetProfilesOutput
		require.Equal(
			t,
			http.StatusBadRequest,
			client.Query(ts.Server.GetProfiles, url.Values{"dids": dids}, &out),
		)
	})
}
