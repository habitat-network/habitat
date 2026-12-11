package pearserver_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/utils"
)

// newTestGroup creates an org.atgrp group in ts's stores with creator as its
// admin, and returns its DID.
func newTestGroup(
	t *testing.T, ts *pearserver_testutil.TestServer, handle string, creator syntax.DID,
) string {
	t.Helper()
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		t.Context(), atgrp.CreateGroupInput{
			Handle:  handle,
			Creator: creator,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: handle},
		},
	)
	require.NoError(t, err)
	return group.String()
}

// admitToGroup makes member a confirmed member of group with its default
// roles, as accepting an invite does.
func admitToGroup(
	t *testing.T, ts *pearserver_testutil.TestServer, group string, member syntax.DID,
) {
	t.Helper()
	require.NoError(t, atgrp.NewStore(ts.DB, ts.SpaceStore).Admit(
		t.Context(), syntax.DID(group), member,
	))
}

// newTestServer returns a TestServer authenticating did as a caller
// reaching the ODS through Atproto-Proxy, i.e. via a service-auth token.
func newTestServer(t *testing.T, did syntax.DID) *pearserver_testutil.TestServer {
	t.Helper()
	return newTestServerAs(t, nil, did, authn.ValidatorMethodServiceAuth)
}

// newTestServerAs returns a TestServer authenticating did with the given
// auth method, for the endpoints that treat the two differently. When ts is
// non-nil the returned server shares ts's backing stores, so state written
// through either is visible to the other; otherwise it gets fresh ones.
func newTestServerAs(
	t *testing.T,
	ts *pearserver_testutil.TestServer,
	did syntax.DID,
	method authn.ValidatorMethod,
) *pearserver_testutil.TestServer {
	t.Helper()
	opts := []utils.Opt[pearserver_testutil.TestServer]{
		pearserver_testutil.WithValidator(
			authntest.NewSuccessValidator(
				&authn.CredentialInfo{Subject: did, Method: method},
			),
		),
		pearserver_testutil.WithVerifier(
			method,
			&authntest.Verifier{Caller: callerFor(did, method)},
		),
	}
	if ts != nil {
		opts = append(
			opts,
			pearserver_testutil.WithDB(ts.DB),
			pearserver_testutil.WithFGA(ts.FGA),
			pearserver_testutil.WithSpaceStore(ts.SpaceStore),
		)
	}
	return pearserver_testutil.NewTestServer(t, opts...)
}

// callerFor is who did is when it authenticates with method: its own OAuth
// session, or service auth its PDS signed for it.
func callerFor(did syntax.DID, method authn.ValidatorMethod) authn.Caller {
	if method == authn.ValidatorMethodServiceAuth {
		return authn.Service{DID: did}
	}
	return authn.Account{DID: did}
}

// newSharedTestServers returns two TestServers, authenticated as admin and
// alice, that share their backing stores.
func newSharedTestServers(
	t *testing.T,
) (*pearserver_testutil.TestServer, *pearserver_testutil.TestServer) {
	t.Helper()
	adminTS := newTestServer(t, admin)
	return adminTS, newTestServerAs(t, adminTS, alice, authn.ValidatorMethodServiceAuth)
}
