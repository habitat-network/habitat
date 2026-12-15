package bridge_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func allowAll(context.Context, habitat_syntax.SpaceURI) (bool, error) { return true, nil }

func discovery(env *bridgetest.Env) *bridge.Discovery {
	return bridge.NewDiscovery(env.Store, env.Groups, env.Enforcer)
}

// listAll pages through everything member may read, by limit, failing on a
// duplicate or an out-of-order space.
func listAll(
	t *testing.T, env *bridgetest.Env, member syntax.DID, f bridge.ListFilter, limit int,
) []habitat_syntax.SpaceURI {
	t.Helper()
	var got []habitat_syntax.SpaceURI
	cursor := ""
	for range 1000 {
		page, next, err := discovery(env).
			List(t.Context(), env.Group, member, f, allowAll, cursor, limit)
		require.NoError(t, err)
		require.LessOrEqual(t, len(page), limit)
		for _, sp := range page {
			if len(got) > 0 {
				require.Less(t, string(got[len(got)-1]), string(sp.Space.Space))
			}
			got = append(got, sp.Space.Space)
		}
		if next == "" {
			return got
		}
		cursor = next
	}
	t.Fatal("paging did not end")
	return nil
}

func sorted(uris ...habitat_syntax.SpaceURI) []habitat_syntax.SpaceURI {
	out := slices.Clone(uris)
	slices.Sort(out)
	if out == nil {
		out = []habitat_syntax.SpaceURI{}
	}
	return out
}

func orEmpty(uris []habitat_syntax.SpaceURI) []habitat_syntax.SpaceURI {
	if uris == nil {
		return []habitat_syntax.SpaceURI{}
	}
	return uris
}

func TestListSpacesMemberList(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	a := createSpace(t, k, "a", memberPolicy())
	b := createSpace(t, k, "b", memberPolicy())
	require.NoError(t, k.Members(a).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	require.NoError(t, k.Members(b).Put(ctx, []bridge.Member{resolve(t, k, env.Bo)}))

	page, next, err := discovery(env).
		List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, allowAll, "", 10)
	require.NoError(t, err)
	require.Empty(t, next)
	require.Len(t, page, 1)
	require.Equal(t, a, page[0].Space.Space)
	require.Equal(t, bridgetest.SourceName, page[0].Source)
	require.Equal(t, "https://fake.test/a", page[0].Space.URL, "the scope's URL is kept")
	require.Equal(t, "a", page[0].Space.Name)
	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{b},
		listAll(t, env, env.Bo.DID, bridge.ListFilter{}, 10),
	)
}

func TestListSpacesConnectionRole(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	role, err := k.Roles().Ensure(ctx, "readers")
	require.NoError(t, err)
	org := createSpace(t, k, "org", atgrpPolicyFor(role))
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), role))

	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{org},
		listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10),
	)
	require.Empty(t, listAll(t, env, env.Bo.DID, bridge.ListFilter{}, 10))
}

func TestListSpacesGroupRole(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	admins := createSpace(t, k, "admins", atgrpPolicyFor(atgrp.AdminRole))
	everyone := createSpace(t, k, "everyone", atgrpPolicyFor(atgrp.MemberRole))

	require.Equal(t, sorted(admins, everyone), listAll(t, env, env.Admin, bridge.ListFilter{}, 10))
	require.Equal(t, []habitat_syntax.SpaceURI{everyone},
		listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10))
}

func TestListSpacesSkipsSuspended(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	open := createSpace(t, k, "open", atgrpPolicy())
	shut := createSpace(t, k, "shut", atgrpPolicy())
	require.NoError(t, env.DB.Model(&bridge.Space{}).
		Where("space = ?", shut).Update("suspended", true).Error)
	other := env.NewConnection()
	k2 := env.KitFor(other, env.Fence)
	theirs := createSpace(t, k2, "theirs", atgrpPolicy())

	require.Equal(t, sorted(open, theirs), listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10))
	require.NoError(t, env.Store.SetSuspended(ctx, other.ID, true, "paused"))
	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{open},
		listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10),
	)
}

func TestListSpacesDropsEnforcerDenials(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	listed := createSpace(t, k, "listed", memberPolicy())
	// A ledger row the space's member list does not back.
	require.NoError(t, env.DB.Create(&bridge.Grant{
		Connection: env.Conn.ID, Target: string(listed), Member: env.Ana.DID,
		Kind: bridge.GrantKindMember, Membership: "forged",
	}).Error)
	// A role row for a space that does not exist.
	ghost := habitat_syntax.ConstructSpaceURI(env.Group, bridgetest.ChannelType,
		bridge.SpaceKey(env.Conn.ID, "ghost"))
	require.NoError(t, env.DB.Create(&bridge.Space{
		Connection: env.Conn.ID, Key: "ghost", Space: ghost, PolicyKind: spaces.PolicyAtgrp,
		State: bridge.SpaceStateActive,
	}).Error)
	require.NoError(t, env.DB.Create(&bridge.SpaceRole{
		Space: ghost, RoleID: atgrp.MemberRole, Group: env.Group,
	}).Error)

	got, err := env.Store.ReadableCandidates(t.Context(), env.Group, env.Ana.DID,
		[]string{atgrp.MemberRole}, bridge.ListFilter{}, "", 10)
	require.NoError(t, err)
	require.Len(t, got, 2, "the ledger proposes both")
	require.False(t, env.CanRead(env.Ana.DID, listed))
	require.Empty(t, listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10))
}

func TestListSpacesFilters(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	channel := createSpace(t, k, "c", atgrpPolicy())
	folder, err := k.Spaces().Create(ctx, bridgetest.FolderType, "f", atgrpPolicy(), info("f"))
	require.NoError(t, err)
	other := env.NewConnection()
	theirs := createSpace(t, env.KitFor(other, env.Fence), "c", atgrpPolicy())

	all := listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10)
	require.Equal(t, sorted(channel, folder, theirs), all)
	require.Equal(t, sorted(channel, folder),
		listAll(t, env, env.Ana.DID, bridge.ListFilter{Connection: env.Conn.ID}, 10))
	require.Equal(t, sorted(channel, theirs),
		listAll(t, env, env.Ana.DID, bridge.ListFilter{SpaceType: bridgetest.ChannelType}, 10))
	require.Equal(t, []habitat_syntax.SpaceURI{folder}, listAll(t, env, env.Ana.DID,
		bridge.ListFilter{Connection: env.Conn.ID, SpaceType: bridgetest.FolderType}, 10))
	require.Empty(t, listAll(t, env, env.Ana.DID,
		bridge.ListFilter{Connection: "nosuchconnection"}, 10))

	// The token's scope: allow sees every candidate the enforcer would admit.
	onlyFolders := func(_ context.Context, s habitat_syntax.SpaceURI) (bool, error) {
		return s.SpaceType() == bridgetest.FolderType, nil
	}
	page, _, err := discovery(env).
		List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, onlyFolders, "", 10)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, folder, page[0].Space.Space)
	_, _, err = discovery(env).List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{},
		func(context.Context, habitat_syntax.SpaceURI) (bool, error) {
			return false, fmt.Errorf("scope broke")
		}, "", 10)
	require.ErrorContains(t, err, "scope broke")
}

func TestListSpacesPaging(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	var want []habitat_syntax.SpaceURI
	for i := range 250 {
		want = append(want, createSpace(t, k, fmt.Sprintf("s%03d", i), atgrpPolicy()))
	}
	slices.Sort(want)

	var got []habitat_syntax.SpaceURI
	cursor, pages := "", 0
	for {
		page, next, err := discovery(env).
			List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, allowAll, cursor, 100)
		require.NoError(t, err)
		pages++
		for _, sp := range page {
			got = append(got, sp.Space.Space)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	require.Equal(t, 3, pages)
	require.Equal(t, want, got, "no duplicates, no gaps")
}

func TestListSpacesShortPageKeepsCursor(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	var denied []habitat_syntax.SpaceURI
	for i := range 7 {
		denied = append(denied, createSpace(t, k, fmt.Sprintf("d%d", i), atgrpPolicy()))
	}
	slices.Sort(denied)
	readable := slices.Clone(denied[5:])
	deny := func(_ context.Context, s habitat_syntax.SpaceURI) (bool, error) {
		return slices.Contains(readable, s), nil
	}
	// limit 2 checks at most 6 candidates: none of the first five pass.
	page, next, err := discovery(env).
		List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, deny, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.NotEmpty(t, next, "a short page still has a cursor")
	page, next, err = discovery(env).
		List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, deny, next, 2)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, denied[6], page[0].Space.Space)
	require.Empty(t, next)
}

func TestListSpacesRefusals(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	d := discovery(env)
	_, _, err := d.List(ctx, env.Group, env.Dee.DID, bridge.ListFilter{}, allowAll, "", 10)
	require.ErrorIs(t, err, bridge.ErrNotMember)
	_, _, err = d.List(ctx, env.Group, env.Group, bridge.ListFilter{}, allowAll, "", 10)
	require.ErrorIs(t, err, bridge.ErrNotMember, "the group is the authority, not a member")
	for _, cursor := range []string{"!!!", "bm90LWEtc3BhY2U"} {
		_, _, err = d.List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, allowAll, cursor, 10)
		require.ErrorIs(t, err, bridge.ErrInvalidCursor, cursor)
	}
	_, _, err = d.List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, nil, "", 10)
	require.Error(t, err)
	_, _, err = d.List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, allowAll, "", 0)
	require.Error(t, err)
	got, err := env.Store.ReadableCandidates(ctx, env.Group, env.Ana.DID, nil,
		bridge.ListFilter{}, "", 0)
	require.NoError(t, err)
	require.Empty(t, got)
}

// Discovery answers exactly what the enforcer answers: for every member and
// every bridged space of the group, across every way of being granted, of
// losing a grant and of a connection being shut.
func TestDiscoveryAgreesWithEnforcer(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.Kit()
	role, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	var all []habitat_syntax.SpaceURI
	mk := func(k *bridge.Kit, key string, p spaces.Policy) habitat_syntax.SpaceURI {
		uri := createSpace(t, k, key, p)
		all = append(all, uri)
		return uri
	}
	listed := mk(k, "listed", memberPolicy())
	stale := mk(k, "stale", memberPolicy())
	teamSpace := mk(k, "team", atgrpPolicyFor(role))
	mk(k, "everyone", atgrpPolicy()) // the group's member role
	mk(k, "public-list", spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true})
	mk(k, "public-grp", spaces.Policy{Type: spaces.PolicyAtgrp, PublicRead: true})
	mk(k, "admins", atgrpPolicyFor(atgrp.AdminRole))
	mk(k, "nobody", memberPolicy())

	ana, bo, cy := resolve(t, k, env.Ana), resolve(t, k, env.Bo), resolve(t, k, env.Cy)
	require.NoError(t, k.Members(listed).Put(ctx, []bridge.Member{ana, bo}))
	require.NoError(t, k.Members(stale).Put(ctx, []bridge.Member{cy}))
	require.NoError(t, k.Roles().Assign(ctx, ana, role))
	require.NoError(t, k.Roles().Assign(ctx, cy, role))

	// Connections whose spaces the gate shuts, or does not: one disabled
	// (not yet enabled), one suspended, one being removed.
	shut := map[string]func(bridge.Connection){
		"disabled": func(c bridge.Connection) {
			require.NoError(t, env.DB.Model(&bridge.Connection{}).
				Where("id = ?", c.ID).Update("enabled", false).Error)
		},
		"suspended": func(c bridge.Connection) {
			require.NoError(t, env.Store.SetSuspended(ctx, c.ID, true, "paused"))
		},
		"removing": func(c bridge.Connection) {
			require.NoError(t, env.DB.Model(&bridge.Connection{}).Where("id = ?", c.ID).
				Updates(map[string]any{
					"enabled":        false,
					"suspended":      true,
					"suspend_reason": bridge.SuspendReasonRemoved,
				}).Error)
		},
	}
	for _, name := range []string{"disabled", "suspended", "removing"} {
		c := env.NewConnection()
		ck := env.KitFor(c, env.Fence)
		l := mk(ck, name+"-listed", memberPolicy())
		require.NoError(t, ck.Members(l).Put(ctx, []bridge.Member{resolve(t, ck, env.Ana)}))
		mk(ck, name+"-everyone", atgrpPolicy())
		shut[name](c)
	}

	check := func(stage string, people ...syntax.DID) {
		t.Helper()
		for _, did := range people {
			var want []habitat_syntax.SpaceURI
			for _, uri := range all {
				if env.CanRead(did, uri) {
					want = append(want, uri)
				}
			}
			slices.Sort(want)
			got := listAll(t, env, did, bridge.ListFilter{}, 3)
			require.Equal(t, orEmpty(want), orEmpty(got), "%s: %s", stage, did)
		}
	}
	people := []syntax.DID{env.Admin, env.Ana.DID, env.Bo.DID, env.Cy.DID, env.Eve.DID}
	check("granted", people...)
	require.True(t, env.CanRead(env.Ana.DID, teamSpace))

	// Cy leaves and rejoins: her member grant is from the earlier membership,
	// and the role went with the membership. Bo leaves for good.
	env.RemoveMember(env.Cy.DID)
	env.AddMember(env.Cy.DID)
	env.RemoveMember(env.Bo.DID)
	require.False(t, env.CanRead(env.Cy.DID, stale))
	check("after leaving", env.Admin, env.Ana.DID, env.Cy.DID, env.Eve.DID)
	_, _, err = discovery(
		env,
	).List(ctx, env.Group, env.Bo.DID, bridge.ListFilter{}, allowAll, "", 3)
	require.ErrorIs(t, err, bridge.ErrNotMember)

	// The connection is suspended: nothing of it.
	require.NoError(t, env.Store.SetSuspended(ctx, env.Conn.ID, true, "paused"))
	check("suspended", env.Admin, env.Ana.DID, env.Cy.DID, env.Eve.DID)
}

func spaceRoles(t *testing.T, env *bridgetest.Env) []bridge.SpaceRole {
	t.Helper()
	var rows []bridge.SpaceRole
	require.NoError(t, env.DB.Order("space, role_id").Find(&rows).Error)
	return rows
}

func TestKitMaintainsSpaceRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	roleA, err := k.Roles().Ensure(ctx, "a")
	require.NoError(t, err)
	roleB, err := k.Roles().Ensure(ctx, "b")
	require.NoError(t, err)
	policyA := atgrpPolicyFor(roleA)
	policyA.Grants = append(policyA.Grants, spaces.AtgrpGrant{Role: atgrp.AdminRole})
	uri := createSpace(t, k, "s", policyA)
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: roleA, Group: env.Group}},
		spaceRoles(t, env), "only roles granted read")
	row := ledger(t, env, env.Conn.ID)[0]
	require.False(t, row.PublicRead)
	require.Equal(t, "https://fake.test/s", row.URL)

	policyB := atgrpPolicyFor(roleB)
	policyB.PublicRead = true
	require.NoError(t, k.Spaces().SetPolicy(ctx, uri, policyB))
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: roleB, Group: env.Group}},
		spaceRoles(t, env))
	require.True(t, ledger(t, env, env.Conn.ID)[0].PublicRead)

	// Create of an existing space applies the policy as SetPolicy does.
	_, err = k.Spaces().Create(ctx, bridgetest.ChannelType, "s", policyA, info("s"))
	require.NoError(t, err)
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: roleA, Group: env.Group}},
		spaceRoles(t, env))
	require.False(t, ledger(t, env, env.Conn.ID)[0].PublicRead)

	// A refused kind change changes nothing.
	err = k.Spaces().SetPolicy(ctx, uri, spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.ErrorIs(t, err, bridge.ErrUnsupportedPolicyKind)
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: roleA, Group: env.Group}},
		spaceRoles(t, env))

	// Another kind has no role rows, but keeps its public read.
	list := createSpace(
		t,
		k,
		"list",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true},
	)
	require.Len(t, spaceRoles(t, env), 1)
	publicRead := func(uri habitat_syntax.SpaceURI) bool {
		row, _, err := env.Store.SpaceBySpaceURI(ctx, uri)
		require.NoError(t, err)
		return row.PublicRead
	}
	require.True(t, publicRead(list))
	require.NoError(t, k.Spaces().SetPolicy(ctx, list, memberPolicy()))
	require.False(t, publicRead(list))

	require.NoError(t, k.Spaces().Delete(ctx, uri))
	require.Empty(t, spaceRoles(t, env))
}

func TestDeleteConnectionRowsDropsSpaceRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	createSpace(t, k, "s", atgrpPolicy())
	other := env.NewConnection()
	theirs := createSpace(t, env.KitFor(other, env.Fence), "s", atgrpPolicy())
	require.Len(t, spaceRoles(t, env), 2)
	require.NoError(t, env.Store.DeleteConnectionRows(t.Context(), env.Conn.ID))
	require.Equal(
		t,
		[]bridge.SpaceRole{{Space: theirs, RoleID: atgrp.MemberRole, Group: env.Group}},
		spaceRoles(t, env),
	)
}

// statementCounter counts the statements run on a database, and the most rows
// any statement over the bridge tables returned.
type statementCounter struct {
	mu         sync.Mutex
	on         bool
	statements int
	maxRows    int64
}

func (c *statementCounter) install(t *testing.T, db *gorm.DB) {
	t.Helper()
	record := func(tx *gorm.DB) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.on {
			return
		}
		c.statements++
		if strings.Contains(tx.Statement.SQL.String(), "bridge_") &&
			tx.Statement.RowsAffected > c.maxRows {
			c.maxRows = tx.Statement.RowsAffected
		}
	}
	cb := db.Callback()
	require.NoError(t, cb.Query().After("gorm:query").Register("test:count", record))
	require.NoError(t, cb.Row().After("gorm:row").Register("test:count", record))
	require.NoError(t, cb.Raw().After("gorm:raw").Register("test:count", record))
	require.NoError(t, cb.Create().After("gorm:create").Register("test:count", record))
	require.NoError(t, cb.Update().After("gorm:update").Register("test:count", record))
	require.NoError(t, cb.Delete().After("gorm:delete").Register("test:count", record))
}

func (c *statementCounter) measure(fn func()) (int, int64) {
	c.mu.Lock()
	c.on, c.statements, c.maxRows = true, 0, 0
	c.mu.Unlock()
	fn()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.on = false
	return c.statements, c.maxRows
}

// insertSpaces bulk-inserts n active ledger rows of conn whose spaces were
// never made, each granting role read when role is set.
func insertSpaces(
	t *testing.T, env *bridgetest.Env, conn bridge.ConnectionID, prefix string, n int, role string,
) {
	t.Helper()
	const batch = 1000
	for start := 0; start < n; start += batch {
		var rows []bridge.Space
		var roles []bridge.SpaceRole
		for i := start; i < min(start+batch, n); i++ {
			key := fmt.Sprintf("%s%06d", prefix, i)
			uri := habitat_syntax.ConstructSpaceURI(env.Group, bridgetest.ChannelType,
				bridge.SpaceKey(conn, key))
			rows = append(rows, bridge.Space{
				Connection: conn, Key: key, Space: uri, PolicyKind: spaces.PolicyAtgrp,
				State: bridge.SpaceStateActive,
			})
			if role != "" {
				roles = append(roles, bridge.SpaceRole{Space: uri, RoleID: role, Group: env.Group})
			}
		}
		require.NoError(t, env.DB.Create(&rows).Error)
		if len(roles) > 0 {
			require.NoError(t, env.DB.Create(&roles).Error)
		}
	}
}

func TestListSpacesBoundedQueries(t *testing.T) {
	if testing.Short() {
		t.Skip("bulk inserts 50,000 rows")
	}
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.Kit()
	// Two spaces Ana really reads, through the member role.
	readable := sorted(
		createSpace(t, k, "real-1", atgrpPolicy()),
		createSpace(t, k, "real-2", atgrpPolicy()),
	)
	bulk := env.NewConnection()
	// A connection role granted to Ana in the ledger, which her membership
	// does not name: discovery walks it on its own.
	connRole := bridge.RoleID(bulk.ID, "bulk")
	require.NoError(t, env.DB.Create(&bridge.Grant{
		Connection: bulk.ID, Target: connRole, Member: env.Ana.DID, Kind: bridge.GrantKindRole,
	}).Error)
	insertSpaces(t, env, bulk.ID, "role", 5000, atgrp.MemberRole)
	insertSpaces(t, env, bulk.ID, "conn", 5000, connRole)
	insertSpaces(t, env, bulk.ID, "other", 5000, "")
	counter := &statementCounter{}
	counter.install(t, env.DB)

	const limit = 100
	// The cursor of a deep page: halfway through the candidates.
	var middle []habitat_syntax.SpaceURI
	require.NoError(t, env.DB.Model(&bridge.SpaceRole{}).
		Where("role_id IN ?", []string{atgrp.MemberRole, connRole}).
		Order("space").Offset(5000).Limit(1).Pluck("space", &middle).Error)
	require.Len(t, middle, 1)
	deep := middle[0]
	page := func(after habitat_syntax.SpaceURI) ([]bridge.ReadableSpace, string) {
		cursor := ""
		if after != "" {
			cursor = bridge.EncodeCursor(after)
		}
		got, next, err := discovery(env).
			List(ctx, env.Group, env.Ana.DID, bridge.ListFilter{}, allowAll, cursor, limit)
		require.NoError(t, err)
		return got, next
	}
	type result struct {
		statements int
		rows       int64
		page       []bridge.ReadableSpace
		next       string
	}
	measure := func() (first, deeper result) {
		first.statements, first.rows = counter.measure(func() { first.page, first.next = page("") })
		deeper.statements, deeper.rows = counter.measure(
			func() { deeper.page, deeper.next = page(deep) },
		)
		return first, deeper
	}
	smallFirst, smallDeep := measure()
	insertSpaces(t, env, bulk.ID, "more", 35000, "")
	largeFirst, largeDeep := measure()

	require.Equal(t, smallFirst, largeFirst, "a page's statements do not grow with the group")
	require.Equal(t, smallDeep, largeDeep, "nor does a deep page's")
	for _, r := range []result{largeFirst, largeDeep} {
		require.LessOrEqual(t, r.rows, int64(limit))
		require.NotEmpty(t, r.next, "300 candidates were checked, more remain")
		for _, sp := range r.page {
			require.Contains(t, readable, sp.Space.Space)
		}
	}

	// Each branch walks its index from the cursor, in order, with no sort.
	sqls, args, err := env.Store.CandidateBranches(ctx, env.Group, env.Ana.DID,
		[]string{atgrp.MemberRole}, bridge.ListFilter{}, deep, limit)
	require.NoError(t, err)
	// The column each branch's cursor bounds.
	bounds := []string{"target", "space", "space", "space", "space", "space", "space"}
	require.Len(t, sqls, len(bounds), "member, member role, connection role, 2 per connection")
	analyze(t, env)
	for i, sql := range sqls {
		plan := explain(t, env, sql, args[i])
		requireCursorBoundWalk(t, env, plan, bounds[i], i)
	}
}

// analyze refreshes the planner's statistics for the seeded tables, so the
// plans below are the ones a populated database gets, not an empty table's.
func analyze(t *testing.T, env *bridgetest.Env) {
	t.Helper()
	if env.DB.Name() != "postgres" {
		return
	}
	for _, table := range []string{"bridge_spaces", "bridge_space_roles", "bridge_grants"} {
		require.NoError(t, env.DB.Exec("ANALYZE "+table).Error)
	}
}

// explain returns the database's plan for sql. On Postgres sequential scans
// are switched off for the statement, so a plan that still has one had no
// index to walk instead.
func explain(t *testing.T, env *bridgetest.Env, sql string, args []any) string {
	t.Helper()
	var lines []string
	if env.DB.Name() != "postgres" {
		var rows []struct{ Detail string }
		require.NoError(t, env.DB.Raw("EXPLAIN QUERY PLAN "+sql, args...).Scan(&rows).Error)
		for _, r := range rows {
			lines = append(lines, r.Detail)
		}
		return strings.Join(lines, "\n")
	}
	require.NoError(t, env.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
			return err
		}
		return tx.Raw("EXPLAIN "+sql, args...).Scan(&lines).Error
	}))
	return strings.Join(lines, "\n")
}

// requireCursorBoundWalk checks plan is a bounded walk: an index search
// bounded by the cursor on bound, in index order, with no sort and no full
// scan of a ledger table. Which index serves it is the planner's choice, as
// long as it is one that yields rows in order and so lets LIMIT stop the walk.
func requireCursorBoundWalk(t *testing.T, env *bridgetest.Env, plan, bound string, branch int) {
	t.Helper()
	if env.DB.Name() == "postgres" {
		require.NotContains(t, plan, "Seq Scan", "branch %d:\n%s", branch, plan)
		require.NotContains(t, plan, "Sort", "branch %d:\n%s", branch, plan)
		require.Regexp(t, `Index (Only )?Scan using `, plan, "branch %d:\n%s", branch, plan)
		require.Regexp(t, `Index Cond: .*\b`+bound+` > `, plan, "branch %d:\n%s", branch, plan)
		return
	}
	require.NotContains(t, plan, "TEMP B-TREE", "branch %d:\n%s", branch, plan)
	require.NotRegexp(t, `SCAN (bridge_spaces|bridge_space_roles|s|r)\b`, plan,
		"branch %d:\n%s", branch, plan)
	require.Regexp(t, `SEARCH \w+ USING (COVERING )?INDEX \w+ \(.*\b`+bound+`>\?\)`, plan,
		"branch %d:\n%s", branch, plan)
}

func TestRolesDeleteDropsSpaceRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	role, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	p := atgrpPolicyFor(role)
	p.Grants = append(p.Grants, spaces.AtgrpGrant{Role: atgrp.MemberRole, Read: true})
	uri := createSpace(t, k, "s", p)
	require.Len(t, spaceRoles(t, env), 2)

	require.NoError(t, k.Roles().Delete(ctx, role))
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: atgrp.MemberRole, Group: env.Group}},
		spaceRoles(t, env))
}

func TestReadableCandidatesBoundsRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	roles := make([]string, 201)
	for i := range roles {
		roles[i] = fmt.Sprintf("role-%d", i)
	}
	_, err := env.Store.ReadableCandidates(t.Context(), env.Group, env.Ana.DID, roles,
		bridge.ListFilter{}, "", 10)
	require.ErrorIs(t, err, bridge.ErrTooManyRoles)
	_, err = env.Store.ReadableCandidates(t.Context(), env.Group, env.Ana.DID, roles[:200],
		bridge.ListFilter{}, "", 10)
	require.NoError(t, err)
}
