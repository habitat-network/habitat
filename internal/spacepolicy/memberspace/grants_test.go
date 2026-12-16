package memberspace_test

import (
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var writeAccess = []habitat_syntax.Access{
	habitat_syntax.AccessCreate, habitat_syntax.AccessUpdate, habitat_syntax.AccessDelete,
}

func TestConfigGrants(t *testing.T) {
	writeOnly := syntax.DID("did:plc:writeonly")
	list := fakeMembers{
		reader:    {Read: true},
		writer:    {Read: true, Write: true},
		writeOnly: {Write: true},
		blocked:   {}, // listed, with neither
	}
	read := []habitat_syntax.Access{habitat_syntax.AccessRead}
	readWrite := append([]habitat_syntax.Access{habitat_syntax.AccessRead}, writeAccess...)
	members := []spacepolicy.Grant{
		{Subject: spacepolicy.UserSubject{DID: reader}, Access: read},
		{Subject: spacepolicy.UserSubject{DID: writeOnly}, Access: writeAccess},
		{Subject: spacepolicy.UserSubject{DID: writer}, Access: readWrite},
	}
	tests := []struct {
		name   string
		policy string
		want   []spacepolicy.Grant
	}{
		{"members", `{"$type":"com.atproto.memberspace.policy"}`, members},
		{
			"public read",
			`{"$type":"com.atproto.memberspace.policy","publicRead":true}`,
			append(members, spacepolicy.Grant{Subject: spacepolicy.PublicSubject{}, Access: read}),
		},
		{
			"public write spares members listed without write",
			`{"$type":"com.atproto.memberspace.policy","publicWrite":true}`,
			append(members, spacepolicy.Grant{
				Subject: spacepolicy.PublicSubject{}, Access: writeAccess,
				Except: []syntax.DID{blocked, reader},
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := memberspace.New(list, spacepolicy.NoHooks{}).
				Parse(json.RawMessage(tt.policy))
			require.NoError(t, err)
			grants, err := cfg.Grants(t.Context(), space)
			require.NoError(t, err)
			require.Equal(t, tt.want, grants)
		})
	}
}

// Grants is evaluated inside the transaction that changed the member list, so
// a member added in it counts there and nowhere else until it commits.
func TestConfigGrantsReadsThroughTx(t *testing.T) {
	db := db_testutil.NewDB(t, memberspace.Models())
	store := memberspace.NewStore(db, nil)
	registry, err := spacepolicy.NewRegistry(memberspace.New(store, spacepolicy.NoHooks{}))
	require.NoError(t, err)
	raw := json.RawMessage(`{"$type":"com.atproto.memberspace.policy"}`)

	grants := func(r *spacepolicy.Registry) []spacepolicy.Grant {
		t.Helper()
		cfg, err := r.Parse(raw)
		require.NoError(t, err)
		g, err := cfg.Grants(t.Context(), space)
		require.NoError(t, err)
		return g
	}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, store.WithTx(tx).PutMember(t.Context(), space, reader,
			memberspace.Member{Read: true}))
		require.Len(t, grants(registry.WithTx(tx)), 1, "seen in the transaction")
		require.Empty(t, grants(registry), "not seen outside it")
		return nil
	}))
	require.Len(t, grants(registry), 1, "seen once committed")
}
