package testutil

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// DIDs and space types the handler tests share.
var (
	Org       = syntax.DID("did:plc:org")
	Owner     = syntax.DID("did:plc:owner")
	Alice     = syntax.DID("did:plc:alice")
	Bob       = syntax.DID("did:plc:bob")
	Admin     = syntax.DID("did:plc:admin")
	GroupType = syntax.NSID("network.habitat.group")
	DocsType  = syntax.NSID("network.habitat.docs")
)

// NewTestGroup creates an org.atgrp group in ts's stores with creator as its
// admin, and returns its DID.
func NewTestGroup(t *testing.T, ts *TestServer, handle string, creator syntax.DID) string {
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

// AdmitToGroup makes member a confirmed member of group with its default
// roles, as accepting an invite does.
func AdmitToGroup(t *testing.T, ts *TestServer, group string, member syntax.DID) {
	t.Helper()
	require.NoError(t, atgrp.NewStore(ts.DB, ts.SpaceStore).Admit(
		t.Context(), syntax.DID(group), member,
	))
}

// NewServiceAuthServer returns a TestServer authenticating did as a caller
// reaching the ODS through Atproto-Proxy, i.e. via a service-auth token.
func NewServiceAuthServer(t *testing.T, did syntax.DID) *TestServer {
	t.Helper()
	return NewTestServerAs(t, nil, did, authn.ValidatorMethodServiceAuth)
}

// NewTestServerAs returns a TestServer authenticating did with the given
// auth method, for the endpoints that treat the two differently. When ts is
// non-nil the returned server shares ts's backing stores, so state written
// through either is visible to the other; otherwise it gets fresh ones.
func NewTestServerAs(
	t *testing.T,
	ts *TestServer,
	did syntax.DID,
	method authn.ValidatorMethod,
) *TestServer {
	t.Helper()
	opts := []utils.Opt[TestServer]{
		WithVerifier(method, &authntest.Verifier{Caller: callerFor(did, method)}),
	}
	if ts != nil {
		opts = append(opts, WithDB(ts.DB), WithSpaceStore(ts.SpaceStore))
	}
	return NewTestServer(t, opts...)
}

// callerFor is who did is when it authenticates with method: its own OAuth
// session, or service auth its PDS signed for it.
func callerFor(did syntax.DID, method authn.ValidatorMethod) authn.Caller {
	if method == authn.ValidatorMethodServiceAuth {
		return authn.Service{DID: did}
	}
	return authn.Account{DID: did}
}

// NewSharedTestServers returns two TestServers, authenticated as Admin and
// Alice, that share their backing stores.
func NewSharedTestServers(t *testing.T) (*TestServer, *TestServer) {
	t.Helper()
	adminTS := NewServiceAuthServer(t, Admin)
	return adminTS, NewTestServerAs(t, adminTS, Alice, authn.ValidatorMethodServiceAuth)
}

// NewOAuthServer returns a TestServer authenticated as caller through its own
// OAuth session.
func NewOAuthServer(t *testing.T, caller syntax.DID) *TestServer {
	t.Helper()
	return NewTestServer(t, WithVerifier(
		authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: caller}},
	))
}

// NewSpace creates a space owned by Org with Owner as a member, and returns
// its URI.
func NewSpace(
	t *testing.T,
	ts *TestServer,
	spaceType syntax.NSID,
	skey string,
) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		Org,
		spaceType,
		habitat_syntax.SpaceKey(skey), spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, Owner))
	return uri
}

// NewRelationSpace creates a space owned by Org under relationspace's
// policy, where relation records decide who holds what.
func NewRelationSpace(
	t *testing.T,
	ts *TestServer,
	spaceType syntax.NSID,
	skey string,
) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := ts.SpaceStore.CreateSpace(t.Context(), Org, spaceType,
		habitat_syntax.SpaceKey(skey), spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	return uri
}
