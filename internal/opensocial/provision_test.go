package opensocial_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/opensocial"
	opensocial_testutil "github.com/habitat-network/habitat/internal/opensocial/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func newOrgWithoutCreator(t *testing.T, s *opensocial_testutil.TestStore) syntax.DID {
	t.Helper()
	orgDIDStr, err := s.NewOrgWithoutCreator(t.Context(), "acme")
	require.NoError(t, err)
	return syntax.DID(orgDIDStr)
}

func TestStoreProvisionMember(t *testing.T) {
	s := opensocial_testutil.NewTestStore(t)
	org := newOrgWithoutCreator(t, s)
	membersSpace := habitat_syntax.ConstructSpaceURI(org, opensocial.MembersSpaceType, "self")
	first := syntax.DID("did:plc:first")
	second := syntax.DID("did:plc:second")

	// The first member of a creator-less org becomes its admin...
	require.NoError(t, s.ProvisionMember(t.Context(), org, first))
	roles, err := s.GetUserRoles(t.Context(), org, first)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.MemberRoleRkey, opensocial.AdminRoleRkey}, roles)

	// ...with an acceptance record authored under their own repo, so the org
	// shows up in their member spaces.
	_, err = s.SpaceStore.GetRecord(
		t.Context(), membersSpace, first, opensocial.AcceptanceCollection, "self",
	)
	require.NoError(t, err)
	memberSpaces, err := s.ListMemberSpaces(t.Context(), first)
	require.NoError(t, err)
	require.Contains(t, memberSpaces, membersSpace)

	// Everyone after is a plain member.
	require.NoError(t, s.ProvisionMember(t.Context(), org, second))
	roles, err = s.GetUserRoles(t.Context(), org, second)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.MemberRoleRkey}, roles)
	roles, err = s.GetUserRoles(t.Context(), org, first)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.MemberRoleRkey, opensocial.AdminRoleRkey}, roles)
}

// ProvisionMember runs on every email-domain sign-in, not just the first, so
// it must not clobber roles an admin assigned after the member joined.
func TestStoreProvisionMemberKeepsRolesOnResignIn(t *testing.T) {
	s := opensocial_testutil.NewTestStore(t)
	org := newOrgWithoutCreator(t, s)
	first := syntax.DID("did:plc:first")
	second := syntax.DID("did:plc:second")

	require.NoError(t, s.ProvisionMember(t.Context(), org, first))
	require.NoError(t, s.ProvisionMember(t.Context(), org, second))

	// The org admin promotes the first member, and gives the second an extra
	// role on top of member.
	require.NoError(t, s.AssignRoles(
		t.Context(), org, first,
		[]string{opensocial.AdminRoleRkey},
	))
	require.NoError(t, s.AssignRoles(
		t.Context(), org, second,
		[]string{opensocial.MemberRoleRkey, "moderator"},
	))

	// A later sign-in re-runs provisioning for both.
	require.NoError(t, s.ProvisionMember(t.Context(), org, first))
	require.NoError(t, s.ProvisionMember(t.Context(), org, second))

	roles, err := s.GetUserRoles(t.Context(), org, first)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.AdminRoleRkey}, roles)

	roles, err = s.GetUserRoles(t.Context(), org, second)
	require.NoError(t, err)
	require.Equal(t, []string{opensocial.MemberRoleRkey, "moderator"}, roles)
}

func TestStoreProvisionMemberConcurrentFirstSignIns(t *testing.T) {
	s := opensocial_testutil.NewTestStore(t)
	org := newOrgWithoutCreator(t, s)

	const n = 5
	members := make([]syntax.DID, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		members[i] = syntax.DID(fmt.Sprintf("did:plc:member%d", i))
		wg.Go(func() { errs[i] = s.ProvisionMember(t.Context(), org, members[i]) })
	}
	wg.Wait()

	admins := 0
	for i, member := range members {
		require.NoError(t, errs[i])
		roles, err := s.GetUserRoles(t.Context(), org, member)
		require.NoError(t, err)
		if slices.Equal(roles, []string{opensocial.MemberRoleRkey, opensocial.AdminRoleRkey}) {
			admins++
		} else {
			require.Equal(t, []string{opensocial.MemberRoleRkey}, roles)
		}
	}
	require.Equal(t, 1, admins)
}

// failAcceptanceWrites makes every write to the acceptance collection through
// db fail, to exercise ProvisionMember's rollback.
func failAcceptanceWrites(t *testing.T, db *gorm.DB) {
	t.Helper()
	fail := func(tx *gorm.DB) {
		if tx.Statement.Schema == nil || tx.Statement.Schema.Name != "spaceRecord" {
			return
		}
		value := reflect.Indirect(tx.Statement.ReflectValue)
		if value.Kind() != reflect.Struct {
			return
		}
		field := value.FieldByName("Collection")
		if field.IsValid() && field.String() == string(opensocial.AcceptanceCollection) {
			_ = tx.AddError(errors.New("acceptance write failed"))
		}
	}
	const name = "fail_acceptance"
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, fail))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, fail))
}

func TestStoreProvisionMemberRollsBack(t *testing.T) {
	base := opensocial_testutil.NewTestStore(t)
	org := newOrgWithoutCreator(t, base)
	failAcceptanceWrites(t, base.DB)
	member := syntax.DID("did:plc:member")

	require.Error(t, base.ProvisionMember(t.Context(), org, member))

	// The membership write was rolled back along with the failed acceptance.
	roles, err := base.GetUserRoles(t.Context(), org, member)
	require.NoError(t, err)
	require.Empty(t, roles)
}
