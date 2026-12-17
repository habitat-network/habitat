package memberspace_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const publisherAuthority = syntax.DID("did:plc:authority")

type publisherFixture struct {
	db        *gorm.DB
	spaces    *spaces.Store
	members   *memberspace.Store
	publisher *memberspace.Publisher
}

func newPublisherFixture(t *testing.T) *publisherFixture {
	t.Helper()
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	members := memberspace.NewStore(db, nil)
	return &publisherFixture{
		db: db, spaces: store, members: members,
		publisher: memberspace.NewPublisher(store, members),
	}
}

func (f *publisherFixture) create(
	t *testing.T,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, memberspace.Config) {
	t.Helper()
	uri, err := f.spaces.CreateSpace(
		t.Context(), publisherAuthority, "com.example.space", "", policy)
	require.NoError(t, err)
	raw, err := policy.MarshalJSON()
	require.NoError(t, err)
	cfg, err := memberspace.New(f.members, f.publisher).Parse(raw)
	require.NoError(t, err)
	config, ok := cfg.(memberspace.Config)
	require.True(t, ok)
	return uri, config
}

func (f *publisherFixture) published(
	t *testing.T,
	uri habitat_syntax.SpaceURI,
	collection syntax.NSID,
) []string {
	t.Helper()
	records, err := f.spaces.ListRecords(t.Context(), uri, publisherAuthority, &collection)
	require.NoError(t, err)
	var keys []string
	for _, r := range records {
		keys = append(keys, string(r.Rkey))
	}
	return keys
}

func (f *publisherFixture) apply(
	t *testing.T,
	uri habitat_syntax.SpaceURI,
	cfg memberspace.Config,
) {
	t.Helper()
	require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
		return f.publisher.Apply(t.Context(), tx, uri, cfg)
	}))
}

func TestPublisherApplyPublishesWhatThePolicyAsksFor(t *testing.T) {
	f := newPublisherFixture(t)
	ctx := t.Context()
	uri, cfg := f.create(t, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishPolicy: true, PublishMembers: true,
	})
	require.NoError(t, f.members.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true}))

	f.apply(t, uri, cfg)
	require.Equal(t, []string{"self"}, f.published(t, uri, habitat_syntax.SpacePolicyCollection))
	require.Equal(t, []string{"did:plc:a"},
		f.published(t, uri, habitat_syntax.MemberspaceMemberCollection))

	// A member dropped from the list is unpublished on the next apply.
	require.NoError(t, f.members.DeleteMember(ctx, uri, "did:plc:a"))
	f.apply(t, uri, cfg)
	require.Empty(t, f.published(t, uri, habitat_syntax.MemberspaceMemberCollection))
}

func TestPublisherDiscardRemovesTheSpacesState(t *testing.T) {
	f := newPublisherFixture(t)
	ctx := t.Context()
	uri, cfg := f.create(t, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishPolicy: true, PublishMembers: true,
	})
	require.NoError(t, f.members.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true}))
	f.apply(t, uri, cfg)

	require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
		return f.publisher.Discard(ctx, tx, uri)
	}))
	require.Empty(t, f.published(t, uri, habitat_syntax.SpacePolicyCollection))
	require.Empty(t, f.published(t, uri, habitat_syntax.MemberspaceMemberCollection))
	entries, err := f.members.ListMembers(ctx, uri)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestPublisherPublishMemberFollowsPublishMembers(t *testing.T) {
	f := newPublisherFixture(t)
	publish := func(uri habitat_syntax.SpaceURI, member *memberspace.Member) {
		t.Helper()
		require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
			return f.publisher.PublishMember(context.Background(), tx, uri, "did:plc:a", member)
		}))
	}

	quiet, _ := f.create(t, spaces.Policy{Type: spaces.PolicyMemberSpace})
	publish(quiet, &memberspace.Member{Read: true})
	require.Empty(t, f.published(t, quiet, habitat_syntax.MemberspaceMemberCollection))

	loud, _ := f.create(t, spaces.Policy{Type: spaces.PolicyMemberSpace, PublishMembers: true})
	publish(loud, &memberspace.Member{Read: true, Write: true})
	require.Equal(t, []string{"did:plc:a"},
		f.published(t, loud, habitat_syntax.MemberspaceMemberCollection))
	publish(loud, nil)
	require.Empty(t, f.published(t, loud, habitat_syntax.MemberspaceMemberCollection))
}
