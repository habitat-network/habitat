package pearserver_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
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
