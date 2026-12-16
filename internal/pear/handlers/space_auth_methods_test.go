package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// TestServer_SpecEndpointsRejectServiceAuth pins that the com.atproto.space and
// com.atproto.memberspace methods accept only the auth the permissioned-data
// proposal (0016) lists for them. Service auth is specified only for
// notifyRepoUpdate and notifyCredentialsRevoked, so a service-auth caller
// is turned away from every other method here.
func TestServer_SpecEndpointsRejectServiceAuth(t *testing.T) {
	// OAuth is not offered and service auth always succeeds, so a handler
	// lets the request through only if it lists service auth.
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(
			authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: owner}},
		),
	)

	space := "at:space/did:plc:org/network.habitat.group/self"
	for _, tc := range []struct {
		nsid    string
		method  string
		handler http.HandlerFunc
		query   []string // query parameters a GET handler accepts
	}{
		{"com.atproto.space.listSpaces", http.MethodGet, ts.Handler(spacehandler.ListSpaces), []string{}},
		{"com.atproto.space.createSpace", http.MethodPost, ts.Handler(spacehandler.CreateSpace), nil},
		{"com.atproto.space.updateSpace", http.MethodPost, ts.Handler(spacehandler.UpdateSpace), nil},
		{"com.atproto.space.getSpace", http.MethodGet, ts.Handler(spacehandler.GetSpace), []string{"space"}},
		{"com.atproto.space.deleteSpace", http.MethodPost, ts.Handler(spacehandler.DeleteSpace), nil},
		{"com.atproto.space.listWriters", http.MethodGet, ts.Handler(spacehandler.ListWriters), []string{"space"}},
		{"com.atproto.space.removeWriter", http.MethodPost, ts.Handler(spacehandler.RemoveWriter), nil},
		{"com.atproto.space.getRecord", http.MethodGet, ts.Handler(spacehandler.GetRecord), []string{"space", "repo", "collection", "rkey"}},
		{"com.atproto.space.listRecords", http.MethodGet, ts.Handler(spacehandler.ListRecords), []string{"space", "repo", "collection"}},
		{"com.atproto.space.getBlob", http.MethodGet, ts.Handler(spacehandler.GetBlob), []string{"space", "repo", "cid"}},
		{"com.atproto.space.listBlobs", http.MethodGet, ts.Handler(spacehandler.ListBlobs), []string{"space", "repo"}},
		{"com.atproto.space.getLatestCommit", http.MethodGet, ts.Handler(spacehandler.GetLatestCommit), []string{"space", "repo"}},
		{"com.atproto.space.getRepo", http.MethodGet, ts.Handler(spacehandler.GetRepo), []string{"space", "repo"}},
		{"com.atproto.space.listRepoOps", http.MethodGet, ts.Handler(spacehandler.ListRepoOps), []string{"space", "repo"}},
		{"com.atproto.space.createRecord", http.MethodPost, ts.Handler(spacehandler.CreateRecord), nil},
		{"com.atproto.space.putRecord", http.MethodPost, ts.Handler(spacehandler.PutRecord), nil},
		{"com.atproto.space.deleteRecord", http.MethodPost, ts.Handler(spacehandler.DeleteRecord), nil},
		{"com.atproto.space.applyWrites", http.MethodPost, ts.Handler(spacehandler.ApplyWrites), nil},
		{"com.atproto.space.clearRecords", http.MethodPost, ts.Handler(spacehandler.ClearRecords), nil},
		{"com.atproto.space.importRepo", http.MethodPost, ts.Handler(spacehandler.ImportRepo), nil},
		{"com.atproto.space.exportSpaceMeta", http.MethodGet, ts.Handler(spacehandler.ExportSpaceMeta), []string{"space"}},
		{"com.atproto.space.importSpaceMeta", http.MethodPost, ts.Handler(spacehandler.ImportSpaceMeta), nil},
		{"com.atproto.memberspace.putMembers", http.MethodPost, ts.Handler(spacehandler.PutMembers), nil},
		{"com.atproto.memberspace.removeMembers", http.MethodPost, ts.Handler(spacehandler.RemoveMembers), nil},
		{"com.atproto.memberspace.listMembers", http.MethodGet, ts.Handler(spacehandler.ListMembers), []string{"space"}},
	} {
		t.Run(tc.nsid, func(t *testing.T) {
			params := url.Values{
				"space":      {space},
				"repo":       {owner.String()},
				"collection": {"network.habitat.note"},
				"rkey":       {"k1"},
				"cid":        {"bafkreigh2akiscaildcqabsyg3dfr6chu3fgpregiymsck7e7aqa4s52zy"},
			}
			body := `{"space":"` + space + `","repo":"` + owner.String() +
				`","collection":"network.habitat.note","rkey":"k1","record":{},"writes":[],` +
				`"spaceType":"network.habitat.group","policy":{"$type":"com.atproto.memberspace.policy"},` +
				`"members":[{"did":"` + owner.String() + `","read":true,"write":true}],` +
				`"dids":["` + owner.String() + `"],"did":"` + owner.String() + `"}`
			target := "/xrpc/" + tc.nsid
			var req *http.Request
			if tc.method == http.MethodGet {
				query := url.Values{}
				for _, k := range tc.query {
					query[k] = params[k]
				}
				req = httptest.NewRequest(tc.method, target+"?"+query.Encode(), http.NoBody)
			} else {
				req = httptest.NewRequest(tc.method, target, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			tc.handler(w, req)
			require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
		})
	}
}
