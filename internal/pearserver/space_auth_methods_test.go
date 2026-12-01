package pearserver_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
)

// TestServer_SpecEndpointsRejectServiceAuth pins that the com.atproto.space and
// com.atproto.memberspace methods accept only the auth the permissioned-data
// proposal (0016) lists for them. Service auth is specified only for
// notifyRepoUpdate and notifyCredentialsRevoked, so a service-auth caller
// is turned away from every other method here.
func TestServer_SpecEndpointsRejectServiceAuth(t *testing.T) {
	// OAuth never claims the request and service auth always succeeds, so a
	// handler lets the request through only if it lists service auth.
	validator := authn.NewValidator(
		authntest.NewCantHandleMethod(),
		authntest.NewSuccessMethod(owner),
		nil,
		nil,
		nil,
	)
	ts := pearserver_testutil.NewTestServer(t, pearserver_testutil.WithValidator(validator))

	space := "at:space/did:plc:org/network.habitat.group/self"
	for _, tc := range []struct {
		nsid    string
		method  string
		handler http.HandlerFunc
		query   []string // query parameters a GET handler accepts
	}{
		{"com.atproto.space.listSpaces", http.MethodGet, ts.Server.ListSpaces, []string{}},
		{"com.atproto.space.createSpace", http.MethodPost, ts.Server.CreateSpace, nil},
		{"com.atproto.space.updateSpace", http.MethodPost, ts.Server.UpdateSpace, nil},
		{"com.atproto.space.getSpace", http.MethodGet, ts.Server.GetSpace, []string{"space"}},
		{"com.atproto.space.deleteSpace", http.MethodPost, ts.Server.DeleteSpace, nil},
		{"com.atproto.space.listWriters", http.MethodGet, ts.Server.ListWriters, []string{"space"}},
		{"com.atproto.space.removeWriter", http.MethodPost, ts.Server.RemoveWriter, nil},
		{"com.atproto.space.getRecord", http.MethodGet, ts.Server.GetRecord, []string{"space", "repo", "collection", "rkey"}},
		{"com.atproto.space.listRecords", http.MethodGet, ts.Server.ListRecords, []string{"space", "repo", "collection"}},
		{"com.atproto.space.getBlob", http.MethodGet, ts.Server.GetBlob, []string{"space", "repo", "cid"}},
		{"com.atproto.space.listBlobs", http.MethodGet, ts.Server.ListBlobs, []string{"space", "repo"}},
		{"com.atproto.space.getLatestCommit", http.MethodGet, ts.Server.GetLatestCommit, []string{"space", "repo"}},
		{"com.atproto.space.getRepo", http.MethodGet, ts.Server.GetRepo, []string{"space", "repo"}},
		{"com.atproto.space.listRepoOps", http.MethodGet, ts.Server.ListRepoOps, []string{"space", "repo"}},
		{"com.atproto.space.createRecord", http.MethodPost, ts.Server.CreateRecord, nil},
		{"com.atproto.space.putRecord", http.MethodPost, ts.Server.PutRecord, nil},
		{"com.atproto.space.deleteRecord", http.MethodPost, ts.Server.DeleteRecord, nil},
		{"com.atproto.space.applyWrites", http.MethodPost, ts.Server.ApplyWrites, nil},
		{"com.atproto.space.clearRecords", http.MethodPost, ts.Server.ClearRecords, nil},
		{"com.atproto.space.importRepo", http.MethodPost, ts.Server.ImportRepo, nil},
		{"com.atproto.space.exportSpaceMeta", http.MethodGet, ts.Server.ExportSpaceMeta, []string{"space"}},
		{"com.atproto.space.importSpaceMeta", http.MethodPost, ts.Server.ImportSpaceMeta, nil},
		{"com.atproto.memberspace.putMembers", http.MethodPost, ts.Server.PutMembers, nil},
		{"com.atproto.memberspace.removeMembers", http.MethodPost, ts.Server.RemoveMembers, nil},
		{"com.atproto.memberspace.listMembers", http.MethodGet, ts.Server.ListMembers, []string{"space"}},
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

// TestServer_HabitatAliasesKeepServiceAuth pins that the network.habitat.*
// names of the same handlers still accept service auth, which is how members
// on another PDS reach them through Atproto-Proxy.
func TestServer_HabitatAliasesKeepServiceAuth(t *testing.T) {
	validator := authn.NewValidator(
		authntest.NewCantHandleMethod(),
		authntest.NewSuccessMethod(owner),
		nil,
		nil,
		nil,
	)
	ts := pearserver_testutil.NewTestServer(t, pearserver_testutil.WithValidator(validator))
	req := httptest.NewRequest(
		http.MethodGet, "/xrpc/network.habitat.space.listSpaces", http.NoBody,
	)
	w := httptest.NewRecorder()
	ts.Server.ListSpaces(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
