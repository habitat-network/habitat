package authn_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var _ authn.Groups = (*atgrp.Store)(nil)

const (
	// The people of the test host.
	admin    syntax.DID = "did:plc:admin"    // created the group: admin and member
	member   syntax.DID = "did:plc:member"   // holds only the member role
	roamer   syntax.DID = "did:plc:roamer"   // holds a role reading other authorities' spaces
	former   syntax.DID = "did:plc:former"   // was an admin, then left
	alice    syntax.DID = "did:plc:alice"    // owns personal spaces
	bob      syntax.DID = "did:plc:bob"      // a member of alice's space
	outsider syntax.DID = "did:plc:outsider" // belongs to nothing

	docsType = syntax.NSID("network.habitat.docs")

	configureMethod = syntax.NSID("network.habitat.llm.addConnection")
)

// fakeAccess is a [authn.SpaceAccessChecker] holding what relations grant in
// memory.
type fakeAccess map[held]bool

type held struct {
	did    syntax.DID
	space  habitat_syntax.SpaceURI
	access habitat_syntax.Access
}

func (f fakeAccess) Check(
	_ context.Context,
	did syntax.DID,
	a habitat_syntax.Access,
	space habitat_syntax.SpaceURI,
) (bool, error) {
	return f[held{did, space, a}], nil
}

// host is a pear host with one group and a few spaces, backed by real
// stores, and the access rules callers are checked against.
type host struct {
	groups   *atgrp.Store
	access   *authn.Access
	enforced *authn.Access // the same rules, with account scopes enforced
	held     fakeAccess

	group syntax.DID
	// Spaces under the group's DID.
	docs   habitat_syntax.SpaceURI // group policy: only admins are granted
	shared habitat_syntax.SpaceURI // group policy: members are granted too
	inbox  habitat_syntax.SpaceURI // memberspace policy, as invite inboxes are
	// Spaces under alice's DID, all memberspaces.
	personal habitat_syntax.SpaceURI // bob reads and writes
	lent     habitat_syntax.SpaceURI // the group's DID reads and writes
	deleted  habitat_syntax.SpaceURI // created, then deleted
	missing  habitat_syntax.SpaceURI // never created
}

func setupHost(t *testing.T) host {
	t.Helper()
	ctx := t.Context()
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	queries := access.NewQueries(db)
	members := memberspace.NewStore(db, nil)
	groups := atgrp.NewStore(db, store)
	_, enforcer, err := policies.NewHosted(
		store, members,
		func(tx *gorm.DB) relationspace.AccessChecker { return queries.WithTx(tx) },
		managedspace.Disabled{},
		groups, "did:web:host.example",
	)
	require.NoError(t, err)

	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	group, err := atgrp.NewProvisioner(db, store, hve).CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  "gardeners",
		Creator: admin,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)

	// A role whose holders read spaces of any authority, not only the
	// group's own as the built-in admin role does.
	_, _, err = store.PutRecord(
		ctx, atgrp.MembersSpace(group), group, atgrp.RoleCollection, "roamer",
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
			DisplayName: "Roamer",
			Permissions: []string{"space:*?authority=*&action=read"},
		}),
	)
	require.NoError(t, err)
	for did, roles := range map[syntax.DID][]string{
		member: {atgrp.MemberRole},
		roamer: {"roamer"},
		former: {atgrp.AdminRole, atgrp.MemberRole},
	} {
		_, err := groups.CreateMembership(ctx, group, did, roles)
		require.NoError(t, err)
	}
	require.NoError(t, groups.Leave(ctx, group, former))

	h := host{groups: groups, group: group, held: fakeAccess{}}
	h.docs, err = groups.CreateSpace(ctx, group, docsType, "docs", spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true, Write: true}},
	})
	require.NoError(t, err)
	h.shared, err = groups.CreateSpace(ctx, group, docsType, "shared", spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: atgrp.MemberRole, Read: true, Write: true,
			Permissions: []string{"space:" + docsType.String() + "?collection=*"},
		}},
	})
	require.NoError(t, err)

	memberspacePolicy := spaces.Policy{Type: spaces.PolicyMemberSpace}
	create := func(authority syntax.DID, skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
		uri, err := store.CreateSpace(ctx, authority, "com.example.space", skey, memberspacePolicy)
		require.NoError(t, err)
		return uri
	}
	h.inbox = create(group, "inbox")
	h.personal = create(alice, "personal")
	h.lent = create(alice, "lent")
	h.deleted = create(alice, "deleted")
	require.NoError(t, store.DeleteSpace(ctx, h.deleted))
	h.missing = habitat_syntax.ConstructSpaceURI(alice, "com.example.space", "missing")
	readWrite := memberspace.Member{Read: true, Write: true}
	require.NoError(t, members.PutMember(ctx, h.personal, bob, readWrite))
	require.NoError(t, members.PutMember(ctx, h.lent, group, readWrite))

	h.access = authn.NewAccess(enforcer, h.held, groups)
	h.enforced = authn.NewAccess(enforcer, h.held, groups, authn.EnforceAccountScopes())
	return h
}

// The token scopes the tests present. Scopes are parsed as granted by self.
func granted(self syntax.DID, raws ...string) scope.Set {
	return scope.Granted(raws, self)
}

const (
	readScope  = "space:*?authority=*&action=read"
	writeScope = "space:*?authority=*&collection=*&action=create&action=update&action=delete"
	// A space: scope naming no action grants every record action, read
	// included, so this one names a write to stay a manage-only grant of reads.
	manageScope = "space:*?authority=*&collection=*&action=delete" +
		"&manage=create&manage=update&manage=delete"
)

var rpcScope = "rpc:" + configureMethod.String() + "?aud=*"

func fullScopes(self syntax.DID) scope.Set {
	return granted(self, "atproto", readScope, writeScope, manageScope, rpcScope)
}

// question is one thing asked of a caller about a space.
type question struct {
	name string
	// lacking is a full set of token scopes but for the one the question
	// needs.
	lacking []string
	ask     func(ctx context.Context, by authn.Caller, space habitat_syntax.SpaceURI) error
}

// spaceQuestions are the questions about an existing space, asked of a
// caller who writes repo.
func spaceQuestions(repo syntax.DID) []question {
	manage := func(op authn.ManageOp) func(
		context.Context, authn.Caller, habitat_syntax.SpaceURI,
	) error {
		return func(ctx context.Context, by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.ManageSpace(ctx, space, op)
		}
	}
	withoutRead := []string{"atproto", writeScope, manageScope, rpcScope}
	withoutManage := []string{"atproto", readScope, writeScope, rpcScope}
	return []question{
		{
			name: "read", lacking: withoutRead,
			ask: func(ctx context.Context, by authn.Caller, space habitat_syntax.SpaceURI) error {
				return by.ReadSpace(ctx, space)
			},
		},
		{
			name: "write", lacking: []string{"atproto", readScope, rpcScope},
			ask: func(ctx context.Context, by authn.Caller, space habitat_syntax.SpaceURI) error {
				return by.WriteRepo(ctx, space, repo)
			},
		},
		{name: "update", lacking: withoutManage, ask: manage(authn.ManageUpdate)},
		{name: "delete", lacking: withoutManage, ask: manage(authn.ManageDelete)},
		{name: "removeWriter", lacking: withoutManage, ask: manage(authn.ManageRemoveWriter)},
		{name: "members", lacking: withoutManage, ask: manage(authn.ManageMembers)},
		{name: "export", lacking: withoutManage, ask: manage(authn.ManageExport)},
		{name: "import", lacking: withoutManage, ask: manage(authn.ManageImport)},
		{name: "getSpace", lacking: withoutRead, ask: manage(authn.ManageGetSpace)},
	}
}

func TestGroupSessionIsBoundedByItsAuthorizer(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	full := fullScopes(h.group)

	// Whatever the policy of a space under the group's DID, where the bare
	// group account would be admitted as the authority.
	for name, space := range map[string]habitat_syntax.SpaceURI{
		"group policy space": h.docs,
		"memberspace":        h.inbox,
	} {
		for _, q := range spaceQuestions(h.group) {
			t.Run(name+"/"+q.name, func(t *testing.T) {
				ask := func(authorizer syntax.DID, scopes scope.Set) error {
					return q.ask(ctx, h.access.GroupSession(h.group, authorizer, scopes), space)
				}
				require.NoError(t, ask(admin, full), "an admin's session with full scopes")
				require.ErrorIs(
					t, ask(member, full), authn.ErrDenied,
					"a plain member's roles do not allow it, whatever the token says",
				)
				require.ErrorIs(
					t, ask(admin, granted(h.group, q.lacking...)), authn.ErrDenied,
					"an admin's token without the scope",
				)
				require.ErrorIs(
					t, ask(former, full), authn.ErrDenied, "the authorizer left the group",
				)
				require.ErrorIs(t, ask("", full), authn.ErrDenied, "no authorizer")
				require.ErrorIs(
					t, ask(h.group, full), authn.ErrDenied,
					"the group account does not authorize its own session",
				)
				require.ErrorIs(
					t, ask(outsider, full), authn.ErrDenied, "the authorizer never was a member",
				)
			})
		}
	}

	// The refusal is the session's own, told apart from every other denial,
	// only in its group's spaces, and whether or not the space exists.
	t.Run("only its own group's spaces refuse the session", func(t *testing.T) {
		missing := habitat_syntax.ConstructSpaceURI(h.group, docsType, "missing")
		for _, q := range spaceQuestions(h.group) {
			for name, session := range map[string]authn.GroupSession{
				"roles":         h.access.GroupSession(h.group, member, full),
				"token":         h.access.GroupSession(h.group, admin, granted(h.group, q.lacking...)),
				"left":          h.access.GroupSession(h.group, former, full),
				"no authorizer": h.access.GroupSession(h.group, "", full),
			} {
				for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox, missing} {
					require.ErrorIs(
						t, q.ask(ctx, session, space), authn.ErrSessionRefused,
						"%s: %s in %s", name, q.name, space,
					)
				}
				err := q.ask(ctx, session, h.personal)
				require.ErrorIs(t, err, authn.ErrDenied, "%s: %s", name, q.name)
				require.NotErrorIs(t, err, authn.ErrSessionRefused, "%s: %s", name, q.name)
			}
			allowed := h.access.GroupSession(h.group, admin, full)
			require.NotErrorIs(t, q.ask(ctx, allowed, missing), authn.ErrDenied, q.name)
			err := q.ask(ctx, h.access.Account(h.group, full), h.docs)
			require.ErrorIs(t, err, authn.ErrDenied, q.name)
			require.NotErrorIs(t, err, authn.ErrSessionRefused, q.name)
		}
		session := h.access.GroupSession(h.group, member, full)
		for name, err := range map[string]error{
			"another repo":  session.WriteRepo(ctx, h.docs, alice),
			"a method":      session.GroupMethod(ctx, h.group, configureMethod),
			"service auth":  session.MintServiceAuth(ctx, "did:web:other.example", configureMethod),
			"another group": session.GroupMember(ctx, alice),
		} {
			require.ErrorIs(t, err, authn.ErrDenied, name)
			require.NotErrorIs(t, err, authn.ErrSessionRefused, name)
		}
	})

	t.Run("a member whose roles grant nothing cannot read", func(t *testing.T) {
		// Such a member is still issued a session, carrying only atproto.
		session := h.access.GroupSession(h.group, member, granted(h.group, "atproto"))
		for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox, h.shared} {
			require.ErrorIs(t, session.ReadSpace(ctx, space), authn.ErrDenied)
		}
		require.ErrorIs(t, session.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied)
	})

	t.Run("a space's own grants count for its members", func(t *testing.T) {
		session := h.access.GroupSession(h.group, member, full)
		require.NoError(t, session.ReadSpace(ctx, h.shared))
		require.NoError(t, session.WriteRepo(ctx, h.shared, h.group))
		require.ErrorIs(
			t, session.ManageSpace(ctx, h.shared, authn.ManageDelete), authn.ErrDenied,
		)
		require.ErrorIs(t, session.ReadSpace(ctx, h.docs), authn.ErrDenied)
	})

	t.Run("writes only the group's repo", func(t *testing.T) {
		session := h.access.GroupSession(h.group, admin, full)
		require.ErrorIs(t, session.WriteRepo(ctx, h.docs, admin), authn.ErrDenied)
		require.ErrorIs(t, session.WriteRepo(ctx, h.docs, alice), authn.ErrDenied)
	})

	t.Run("creates spaces only under its group", func(t *testing.T) {
		fresh := habitat_syntax.ConstructSpaceURI(h.group, docsType, "fresh")
		create := func(authorizer syntax.DID, scopes scope.Set, space habitat_syntax.SpaceURI) error {
			return h.access.GroupSession(h.group, authorizer, scopes).
				ManageSpace(ctx, space, authn.ManageCreate)
		}
		require.NoError(t, create(admin, full, fresh))
		require.ErrorIs(t, create(member, full, fresh), authn.ErrDenied)
		require.ErrorIs(
			t, create(admin, granted(h.group, readScope, writeScope), fresh), authn.ErrDenied,
		)
		require.ErrorIs(t, create(former, full, fresh), authn.ErrDenied)
		require.ErrorIs(t, create("", full, fresh), authn.ErrDenied)
		require.ErrorIs(
			t,
			create(admin, full, habitat_syntax.ConstructSpaceURI(alice, docsType, "fresh")),
			authn.ErrDenied,
		)
	})

	t.Run("another authority's space needs its policy, roles and scopes", func(t *testing.T) {
		// alice's policy admits the group's DID to lent, as any other member.
		require.NoError(t, h.access.GroupSession(h.group, roamer, full).ReadSpace(ctx, h.lent))
		require.ErrorIs(
			t, h.access.GroupSession(h.group, admin, full).ReadSpace(ctx, h.lent),
			authn.ErrDenied, "the admin role covers only the group's own spaces",
		)
		require.ErrorIs(
			t,
			h.access.GroupSession(h.group, roamer, granted(h.group, writeScope)).
				ReadSpace(ctx, h.lent),
			authn.ErrDenied, "the token lacks read",
		)
		require.ErrorIs(
			t, h.access.GroupSession(h.group, roamer, full).ReadSpace(ctx, h.personal),
			authn.ErrDenied, "alice's policy does not admit the group there",
		)
		require.ErrorIs(
			t, h.access.GroupSession(h.group, roamer, full).WriteRepo(ctx, h.lent, h.group),
			authn.ErrDenied, "the role only reads",
		)
		// Without the authorizer check, the policy alone would have let the
		// group's DID in.
		require.ErrorIs(
			t, h.access.GroupSession(h.group, former, full).ReadSpace(ctx, h.lent),
			authn.ErrDenied,
		)
	})

	t.Run("missing and deleted spaces are not found", func(t *testing.T) {
		gone := habitat_syntax.ConstructSpaceURI(h.group, docsType, "gone")
		session := h.access.GroupSession(h.group, admin, full)
		require.ErrorIs(t, session.ReadSpace(ctx, gone), authn.ErrSpaceNotFound)
		// A write asks no policy of a space with no row here: the write
		// itself answers a space that exists nowhere.
		require.NoError(t, session.WriteRepo(ctx, gone, h.group))
		require.ErrorIs(
			t, session.ManageSpace(ctx, gone, authn.ManageUpdate), authn.ErrSpaceNotFound,
		)
		// Someone the group does not answer to learns nothing about it.
		require.ErrorIs(
			t, h.access.GroupSession(h.group, former, full).ReadSpace(ctx, gone),
			authn.ErrDenied,
		)
	})

	t.Run("membership and methods", func(t *testing.T) {
		session := h.access.GroupSession(h.group, admin, full)
		require.NoError(t, session.GroupMember(ctx, h.group))
		require.NoError(t, session.GroupMethod(ctx, h.group, configureMethod))
		require.ErrorIs(t, session.GroupMember(ctx, alice), authn.ErrDenied)
		require.ErrorIs(t, session.GroupMethod(ctx, alice, configureMethod), authn.ErrDenied)

		require.NoError(t, h.access.GroupSession(h.group, member, full).GroupMember(ctx, h.group))
		for name, denied := range map[string]authn.GroupSession{
			"left":            h.access.GroupSession(h.group, former, full),
			"no authorizer":   h.access.GroupSession(h.group, "", full),
			"group as itself": h.access.GroupSession(h.group, h.group, full),
		} {
			require.ErrorIs(t, denied.GroupMember(ctx, h.group), authn.ErrDenied, name)
			require.ErrorIs(
				t, denied.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied, name,
			)
		}
		require.ErrorIs(
			t,
			h.access.GroupSession(h.group, member, full).
				GroupMethod(ctx, h.group, configureMethod),
			authn.ErrDenied, "a plain member's roles do not grant the method",
		)
		require.ErrorIs(
			t,
			h.access.GroupSession(h.group, admin, granted(h.group, readScope, writeScope)).
				GroupMethod(ctx, h.group, configureMethod),
			authn.ErrDenied, "the token lacks the rpc scope",
		)
	})

	t.Run("relationship roles", func(t *testing.T) {
		for _, role := range []habitat_syntax.Access{
			habitat_syntax.AccessRead, habitat_syntax.AccessCreate,
			habitat_syntax.AccessManageUpdate,
		} {
			h.held[held{h.group, h.inbox, role}] = true
			hold := func(authorizer syntax.DID, scopes scope.Set) error {
				return h.access.GroupSession(h.group, authorizer, scopes).
					HoldAccess(ctx, h.inbox, role)
			}
			require.NoError(t, hold(admin, full), role)
			require.ErrorIs(t, hold(member, full), authn.ErrDenied, role)
			require.ErrorIs(t, hold(former, full), authn.ErrDenied, role)
			require.ErrorIs(t, hold(admin, granted(h.group, "atproto")), authn.ErrDenied, role)
		}
		require.ErrorIs(
			t,
			h.access.GroupSession(h.group, admin, full).
				HoldAccess(ctx, h.docs, habitat_syntax.AccessRead),
			authn.ErrDenied, "the group holds no role there",
		)
	})

	t.Run("identity", func(t *testing.T) {
		session := h.access.GroupSession(h.group, admin, full)
		subject, ok := session.Subject()
		require.True(t, ok)
		require.Equal(t, h.group, subject)
		same, ok := session.AsGroupSession()
		require.True(t, ok)
		require.Equal(t, admin, same.Authorizer)
		require.NoError(t, same.ReadSpace(ctx, h.docs))
	})
}

func TestAccountIsDecidedBySpacePolicy(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	account := func(did syntax.DID) authn.Account {
		// A session with no space scopes at all, as most clients hold today.
		return h.access.Account(did, granted(did, "atproto"))
	}

	t.Run("authority is admitted to everything", func(t *testing.T) {
		for _, q := range spaceQuestions(alice) {
			require.NoError(t, q.ask(ctx, account(alice), h.personal), q.name)
		}
	})

	t.Run("member is admitted as the policy says", func(t *testing.T) {
		require.NoError(t, account(bob).ReadSpace(ctx, h.personal))
		require.NoError(t, account(bob).WriteRepo(ctx, h.personal, bob))
		require.NoError(t, account(bob).ManageSpace(ctx, h.personal, authn.ManageGetSpace))
		require.ErrorIs(
			t, account(bob).WriteRepo(ctx, h.personal, alice), authn.ErrDenied,
			"an account writes only its own repo",
		)
		for _, op := range []authn.ManageOp{
			authn.ManageUpdate, authn.ManageDelete, authn.ManageRemoveWriter, authn.ManageMembers,
		} {
			require.ErrorIs(t, account(bob).ManageSpace(ctx, h.personal, op), authn.ErrDenied, op)
		}
	})

	t.Run("non-member is denied", func(t *testing.T) {
		for _, q := range spaceQuestions(outsider) {
			require.ErrorIs(t, q.ask(ctx, account(outsider), h.personal), authn.ErrDenied, q.name)
		}
	})

	t.Run("missing and deleted spaces are not found", func(t *testing.T) {
		for _, q := range spaceQuestions(alice) {
			err := q.ask(ctx, account(alice), h.missing)
			if q.name == "write" {
				// A space with no row here may be hosted elsewhere, and the
				// write itself answers one that exists nowhere.
				require.NoError(t, err, q.name)
			} else {
				require.ErrorIs(t, err, authn.ErrSpaceNotFound, q.name)
				require.ErrorIs(t, err, spaces.ErrSpaceNotFound, q.name)
			}
			err = q.ask(ctx, account(alice), h.deleted)
			require.ErrorIs(t, err, authn.ErrSpaceNotFound, q.name)
			require.ErrorIs(t, err, spacepolicy.ErrSpaceDeleted, q.name)
		}
	})

	t.Run("creates spaces only under its own DID", func(t *testing.T) {
		require.NoError(t, account(alice).ManageSpace(ctx, h.missing, authn.ManageCreate))
		require.ErrorIs(
			t, account(bob).ManageSpace(ctx, h.missing, authn.ManageCreate), authn.ErrDenied,
		)
		require.ErrorIs(
			t, account(alice).ManageSpace(ctx, h.personal, authn.ManageOp(0)), authn.ErrDenied,
		)
	})

	t.Run("group spaces follow members' roles", func(t *testing.T) {
		require.NoError(t, account(admin).ReadSpace(ctx, h.docs))
		require.NoError(t, account(admin).WriteRepo(ctx, h.docs, admin))
		require.ErrorIs(t, account(member).ReadSpace(ctx, h.docs), authn.ErrDenied)
		require.NoError(t, account(member).ReadSpace(ctx, h.shared))
		require.ErrorIs(t, account(former).ReadSpace(ctx, h.shared), authn.ErrDenied)
		require.ErrorIs(
			t, account(admin).ManageSpace(ctx, h.docs, authn.ManageUpdate), authn.ErrDenied,
			"a group's spaces are managed as the group",
		)
	})

	t.Run("a group's bare account is refused", func(t *testing.T) {
		// A token for the group that names no authorizer is not a person,
		// and must not inherit the authority's admission.
		bare := h.access.Account(h.group, fullScopes(h.group))
		for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox} {
			for _, q := range spaceQuestions(h.group) {
				require.ErrorIs(t, q.ask(ctx, bare, space), authn.ErrDenied, q.name)
			}
		}
		fresh := habitat_syntax.ConstructSpaceURI(h.group, "com.example.space", "fresh")
		require.ErrorIs(t, bare.ManageSpace(ctx, fresh, authn.ManageCreate), authn.ErrDenied)
		require.ErrorIs(t, bare.GroupMember(ctx, h.group), authn.ErrDenied)
		require.ErrorIs(t, bare.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied)
		h.held[held{h.group, h.inbox, habitat_syntax.AccessManageDelete}] = true
		require.ErrorIs(
			t, bare.HoldAccess(ctx, h.inbox, habitat_syntax.AccessManageDelete), authn.ErrDenied,
		)
		// Elsewhere it is an ordinary account, as alice's policy admits it.
		require.NoError(t, bare.ReadSpace(ctx, h.lent))
	})

	t.Run("membership and methods", func(t *testing.T) {
		require.NoError(t, account(admin).GroupMember(ctx, h.group))
		require.NoError(t, account(member).GroupMember(ctx, h.group))
		require.ErrorIs(t, account(former).GroupMember(ctx, h.group), authn.ErrDenied)
		require.ErrorIs(t, account(outsider).GroupMember(ctx, h.group), authn.ErrDenied)
		require.NoError(t, account(admin).GroupMethod(ctx, h.group, configureMethod))
		require.ErrorIs(
			t, account(member).GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied,
		)
		require.ErrorIs(
			t, account(former).GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied,
		)
	})

	t.Run("relationship roles", func(t *testing.T) {
		h.held[held{bob, h.personal, habitat_syntax.AccessManageUpdate}] = true
		require.NoError(
			t, account(bob).HoldAccess(ctx, h.personal, habitat_syntax.AccessManageUpdate),
		)
		require.ErrorIs(
			t, account(bob).HoldAccess(ctx, h.personal, habitat_syntax.AccessManageDelete),
			authn.ErrDenied,
		)
		require.ErrorIs(
			t, account(outsider).HoldAccess(ctx, h.personal, habitat_syntax.AccessManageUpdate),
			authn.ErrDenied,
		)
	})

	t.Run("identity", func(t *testing.T) {
		subject, ok := account(alice).Subject()
		require.True(t, ok)
		require.Equal(t, alice, subject)
		_, ok = account(alice).AsGroupSession()
		require.False(t, ok)
	})
}

func TestAccountScopesAreEnforcedOnlyWhenAsked(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	fresh := habitat_syntax.ConstructSpaceURI(alice, "com.example.space", "fresh")

	// By default the token's scopes are not consulted, as before.
	bare := h.access.Account(alice, granted(alice, "atproto"))
	for _, q := range spaceQuestions(alice) {
		require.NoError(t, q.ask(ctx, bare, h.personal), q.name)
	}
	require.NoError(t, bare.ManageSpace(ctx, fresh, authn.ManageCreate))
	require.NoError(
		t, h.access.Account(admin, scope.Set{}).GroupMethod(ctx, h.group, configureMethod),
	)

	// With enforcement, each question needs the scope that covers it.
	for _, q := range spaceQuestions(alice) {
		require.NoError(
			t, q.ask(ctx, h.enforced.Account(alice, fullScopes(alice)), h.personal), q.name,
		)
		require.ErrorIs(
			t, q.ask(ctx, h.enforced.Account(alice, granted(alice, q.lacking...)), h.personal),
			authn.ErrDenied, q.name,
		)
	}
	require.NoError(
		t, h.enforced.Account(alice, fullScopes(alice)).ManageSpace(ctx, fresh, authn.ManageCreate),
	)
	require.ErrorIs(
		t,
		h.enforced.Account(alice, granted(alice, readScope, writeScope)).
			ManageSpace(ctx, fresh, authn.ManageCreate),
		authn.ErrDenied,
	)
	require.NoError(
		t,
		h.enforced.Account(admin, fullScopes(admin)).GroupMethod(ctx, h.group, configureMethod),
	)
	require.ErrorIs(
		t,
		h.enforced.Account(admin, granted(admin, "atproto")).
			GroupMethod(ctx, h.group, configureMethod),
		authn.ErrDenied,
	)
	// Scopes never widen what the policy allows.
	require.ErrorIs(
		t, h.enforced.Account(outsider, fullScopes(outsider)).ReadSpace(ctx, h.personal),
		authn.ErrDenied,
	)
}

// TestDelegateRead checks who may be signed a delegation token, with which an
// account asks a space's host for a credential. The host decides whether the
// account reads the space, so the space need not exist here.
func TestDelegateRead(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	// A space of another host, as far as this one knows.
	elsewhere := habitat_syntax.ConstructSpaceURI(
		"did:plc:elsewhere", "com.example.space", "remote",
	)

	t.Run("an account asks for itself", func(t *testing.T) {
		bare := h.access.Account(outsider, granted(outsider, "atproto"))
		for _, space := range []habitat_syntax.SpaceURI{h.personal, h.missing, elsewhere} {
			require.NoError(t, bare.DelegateRead(ctx, space))
		}
		require.NoError(
			t, h.enforced.Account(alice, fullScopes(alice)).DelegateRead(ctx, elsewhere),
		)
		require.ErrorIs(
			t,
			h.enforced.Account(alice, granted(alice, "atproto", writeScope)).
				DelegateRead(ctx, elsewhere),
			authn.ErrDenied, "with scopes enforced, the token must read the space",
		)
	})

	t.Run("a group's bare account is refused", func(t *testing.T) {
		account := h.access.Account(h.group, fullScopes(h.group))
		for _, space := range []habitat_syntax.SpaceURI{h.docs, elsewhere} {
			require.ErrorIs(t, account.DelegateRead(ctx, space), authn.ErrDenied)
		}
	})

	t.Run("a group session is bounded by its authorizer", func(t *testing.T) {
		full := fullScopes(h.group)
		ask := func(authorizer syntax.DID, scopes scope.Set, space habitat_syntax.SpaceURI) error {
			return h.access.GroupSession(h.group, authorizer, scopes).DelegateRead(ctx, space)
		}
		require.NoError(t, ask(admin, full, h.docs))
		require.NoError(t, ask(member, full, h.shared), "the space grants its members reads")
		require.NoError(t, ask(roamer, full, elsewhere), "a role reading any authority's spaces")

		require.ErrorIs(
			t, ask(member, full, h.docs), authn.ErrDenied, "the member's roles do not read docs",
		)
		require.ErrorIs(
			t, ask(member, full, elsewhere), authn.ErrDenied,
			"the member's roles do not read other authorities' spaces",
		)
		require.ErrorIs(
			t, ask(roamer, granted(h.group, "atproto", writeScope), elsewhere), authn.ErrDenied,
			"the token does not read",
		)
		for _, space := range []habitat_syntax.SpaceURI{h.docs, elsewhere} {
			require.ErrorIs(t, ask(former, full, space), authn.ErrDenied, "the authorizer left")
			require.ErrorIs(t, ask(outsider, full, space), authn.ErrDenied, "never a member")
			require.ErrorIs(t, ask("", full, space), authn.ErrDenied, "no authorizer")
			require.ErrorIs(t, ask(h.group, full, space), authn.ErrDenied, "self-authorized")
		}
	})

	t.Run("service auth and space credentials are refused", func(t *testing.T) {
		require.ErrorIs(t, h.access.Service(alice).DelegateRead(ctx, h.personal), authn.ErrDenied)
		cred := h.access.SpaceCredential(authn.SpaceCredential{Space: h.personal})
		require.ErrorIs(t, cred.DelegateRead(ctx, h.personal), authn.ErrDenied)
	})
}

// TestReads checks what a read across spaces (subscribe, getSnapshot,
// searchRecords) runs as for each kind of caller.
func TestReads(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	elsewhere := habitat_syntax.ConstructSpaceURI(
		"did:plc:elsewhere", "com.example.space", "remote",
	)
	access := func(t *testing.T, grant authn.ReadGrant, space habitat_syntax.SpaceURI) scope.Read {
		t.Helper()
		got, err := grant.Limit.ReadAccess(ctx, space)
		require.NoError(t, err)
		return got
	}

	t.Run("an account reads as itself, within its token", func(t *testing.T) {
		grant, err := h.access.Account(bob, granted(bob, "atproto", readScope)).Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, bob, grant.Reader)
		require.Empty(t, grant.Space)
		require.False(t, grant.OneSpace)
		require.Zero(t, grant.ExpiresAt)
		require.Equal(t, scope.ReadAll, access(t, grant, h.personal))

		// A stream carries no more than the token grants, enforced or not.
		grant, err = h.access.Account(bob, granted(bob, "atproto")).Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, scope.ReadNone, access(t, grant, h.personal))
	})

	t.Run("a service reads as its account, unnarrowed", func(t *testing.T) {
		grant, err := h.access.Service(bob).Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, bob, grant.Reader)
		require.Equal(t, scope.ReadAll, access(t, grant, h.personal))
	})

	t.Run("a group's bare DID is refused", func(t *testing.T) {
		_, err := h.access.Account(h.group, fullScopes(h.group)).Reads(ctx)
		require.ErrorIs(t, err, authn.ErrDenied)
		_, err = h.access.Service(h.group).Reads(ctx)
		require.ErrorIs(t, err, authn.ErrDenied)
	})

	t.Run("a space credential reads its space until it expires", func(t *testing.T) {
		expires := time.Now().Add(time.Hour)
		grant, err := h.access.SpaceCredential(
			authn.SpaceCredential{Space: h.personal, ExpiresAt: expires},
		).Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, h.personal, grant.Space)
		require.Empty(t, grant.Reader)
		require.Equal(t, expires, grant.ExpiresAt)
	})

	t.Run("a group session reads as far as its authorizer does now", func(t *testing.T) {
		full := fullScopes(h.group)
		reads := func(t *testing.T, authorizer syntax.DID, scopes scope.Set) authn.ReadGrant {
			t.Helper()
			grant, err := h.access.GroupSession(h.group, authorizer, scopes).Reads(ctx)
			require.NoError(t, err)
			require.Equal(t, h.group, grant.Reader)
			require.True(t, grant.OneSpace, "the group may read more than its session")
			return grant
		}
		byAdmin := reads(t, admin, full)
		require.Equal(t, scope.ReadAll, access(t, byAdmin, h.docs))
		require.Equal(t, scope.ReadAll, access(t, byAdmin, h.inbox))
		require.Equal(
			t, scope.ReadNone, access(t, byAdmin, elsewhere),
			"the admin role reads only the group's own spaces",
		)

		byMember := reads(t, member, full)
		require.Equal(t, scope.ReadNone, access(t, byMember, h.docs))
		require.Equal(
			t, scope.ReadAll, access(t, byMember, h.shared), "the space grants its members reads",
		)

		require.Equal(t, scope.ReadAll, access(t, reads(t, roamer, full), elsewhere))
		require.Equal(
			t, scope.ReadNone,
			access(t, reads(t, admin, granted(h.group, "atproto", writeScope)), h.docs),
			"the token does not read",
		)

		for _, authorizer := range []syntax.DID{former, outsider, "", h.group} {
			_, err := h.access.GroupSession(h.group, authorizer, full).Reads(ctx)
			require.ErrorIs(t, err, authn.ErrDenied, authorizer)
		}
	})

	t.Run("a group session's grant stops reading when its authorizer leaves", func(t *testing.T) {
		leaver := syntax.DID("did:plc:leaver")
		groups := h.groups
		_, err := groups.CreateMembership(ctx, h.group, leaver, []string{atgrp.AdminRole})
		require.NoError(t, err)
		grant, err := h.access.GroupSession(h.group, leaver, fullScopes(h.group)).Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, scope.ReadAll, access(t, grant, h.docs))

		require.NoError(t, groups.Leave(ctx, h.group, leaver))
		require.Equal(
			t, scope.ReadNone, access(t, grant, h.docs),
			"a stream opened before the authorizer left carries nothing after",
		)
	})
}

// elsewhere is an account this host does not serve.
const elsewhere = syntax.DID("did:plc:elsewhere")

func TestWritesToSpacesHostedElsewhere(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	full := fullScopes(h.group)
	theirs := habitat_syntax.ConstructSpaceURI(elsewhere, "com.example.space", "theirs")
	inbox := atgrp.InboxSpace(elsewhere)

	t.Run("an account writes its own repo, whatever the space", func(t *testing.T) {
		// The space's host holds its policy and decides whether to take
		// the repo: this host asks nothing of it.
		require.NoError(t, h.access.Account(bob, fullScopes(bob)).WriteRepo(ctx, theirs, bob))
		require.NoError(t, h.access.Service(bob).WriteRepo(ctx, theirs, bob))
		require.ErrorIs(
			t, h.access.Account(bob, fullScopes(bob)).WriteRepo(ctx, theirs, alice),
			authn.ErrDenied,
		)
		require.ErrorIs(t, h.access.Service(bob).WriteRepo(ctx, theirs, alice), authn.ErrDenied)
	})

	t.Run("an account's scopes count once they are enforced", func(t *testing.T) {
		readOnly := granted(bob, "atproto", readScope)
		require.NoError(t, h.access.Account(bob, readOnly).WriteRepo(ctx, theirs, bob))
		require.ErrorIs(
			t, h.enforced.Account(bob, readOnly).WriteRepo(ctx, theirs, bob), authn.ErrDenied,
		)
		require.NoError(t, h.enforced.Account(bob, fullScopes(bob)).WriteRepo(ctx, theirs, bob))
	})

	t.Run("a group session needs its authorizer's roles", func(t *testing.T) {
		session := func(authorizer syntax.DID, scopes scope.Set) authn.Caller {
			return h.access.GroupSession(h.group, authorizer, scopes)
		}
		// Managing members includes inviting: writing into anyone's inbox.
		require.NoError(t, session(admin, full).WriteRepo(ctx, inbox, h.group))
		require.ErrorIs(t, session(member, full).WriteRepo(ctx, inbox, h.group), authn.ErrDenied)
		require.ErrorIs(t, session(former, full).WriteRepo(ctx, inbox, h.group), authn.ErrDenied)
		require.ErrorIs(t, session("", full).WriteRepo(ctx, inbox, h.group), authn.ErrDenied)
		require.ErrorIs(
			t, session(admin, granted(h.group, "atproto", readScope)).
				WriteRepo(ctx, inbox, h.group),
			authn.ErrDenied, "an admin's token without the scope",
		)
		require.ErrorIs(t, session(admin, full).WriteRepo(ctx, inbox, admin), authn.ErrDenied)
		// No role lets the group write in other spaces of other accounts.
		require.ErrorIs(t, session(admin, full).WriteRepo(ctx, theirs, h.group), authn.ErrDenied)
	})

	t.Run("a group's bare account and a space credential never write", func(t *testing.T) {
		for _, space := range []habitat_syntax.SpaceURI{theirs, inbox, h.personal} {
			require.ErrorIs(
				t, h.access.Account(h.group, full).WriteRepo(ctx, space, h.group), authn.ErrDenied,
			)
			require.ErrorIs(
				t, h.access.Service(h.group).WriteRepo(ctx, space, h.group), authn.ErrDenied,
			)
			require.ErrorIs(
				t, h.access.Account(h.group, full).RemoveFromRepo(ctx, space, h.group),
				authn.ErrDenied,
			)
			cred := h.access.SpaceCredential(authn.SpaceCredential{Space: space})
			require.ErrorIs(t, cred.WriteRepo(ctx, space, bob), authn.ErrDenied)
			require.ErrorIs(t, cred.RemoveFromRepo(ctx, space, bob), authn.ErrDenied)
		}
	})
}

func TestRemoveFromRepo(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	full := fullScopes(h.group)
	account := func(did syntax.DID) authn.Caller { return h.access.Account(did, fullScopes(did)) }

	t.Run("an account takes its records out of a space it cannot write", func(t *testing.T) {
		require.ErrorIs(t, account(outsider).WriteRepo(ctx, h.personal, outsider), authn.ErrDenied)
		for _, space := range []habitat_syntax.SpaceURI{h.personal, h.missing, h.deleted} {
			require.NoError(t, account(outsider).RemoveFromRepo(ctx, space, outsider))
			require.NoError(t, h.access.Service(outsider).RemoveFromRepo(ctx, space, outsider))
		}
		require.ErrorIs(
			t, account(outsider).RemoveFromRepo(ctx, h.personal, alice), authn.ErrDenied,
			"only its own repo",
		)
		require.ErrorIs(
			t, h.access.Service(outsider).RemoveFromRepo(ctx, h.personal, alice), authn.ErrDenied,
		)
	})

	t.Run("an account's scopes count once they are enforced", func(t *testing.T) {
		readOnly := granted(bob, "atproto", readScope)
		require.NoError(t, h.access.Account(bob, readOnly).RemoveFromRepo(ctx, h.personal, bob))
		require.ErrorIs(
			t, h.enforced.Account(bob, readOnly).RemoveFromRepo(ctx, h.personal, bob),
			authn.ErrDenied,
		)
	})

	t.Run("a group session still answers to its authorizer", func(t *testing.T) {
		session := func(authorizer syntax.DID, scopes scope.Set) authn.Caller {
			return h.access.GroupSession(h.group, authorizer, scopes)
		}
		for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox} {
			require.NoError(t, session(admin, full).RemoveFromRepo(ctx, space, h.group))
			require.ErrorIs(
				t, session(member, full).RemoveFromRepo(ctx, space, h.group), authn.ErrDenied,
			)
			require.ErrorIs(
				t, session(former, full).RemoveFromRepo(ctx, space, h.group), authn.ErrDenied,
			)
			require.ErrorIs(
				t, session(admin, granted(h.group, "atproto", readScope)).
					RemoveFromRepo(ctx, space, h.group),
				authn.ErrDenied,
			)
			require.ErrorIs(
				t, session(admin, full).RemoveFromRepo(ctx, space, admin), authn.ErrDenied,
			)
		}
	})
}

func TestServiceIsTrustedAsItsAccountButNeverManages(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()

	require.NoError(t, h.access.Service(alice).ReadSpace(ctx, h.personal))
	require.NoError(t, h.access.Service(alice).WriteRepo(ctx, h.personal, alice))
	require.NoError(t, h.access.Service(bob).ReadSpace(ctx, h.personal))
	require.NoError(t, h.access.Service(bob).WriteRepo(ctx, h.personal, bob))
	require.ErrorIs(t, h.access.Service(bob).WriteRepo(ctx, h.personal, alice), authn.ErrDenied)
	require.ErrorIs(t, h.access.Service(outsider).ReadSpace(ctx, h.personal), authn.ErrDenied)
	require.ErrorIs(
		t, h.access.Service(outsider).WriteRepo(ctx, h.personal, outsider), authn.ErrDenied,
	)
	require.ErrorIs(t, h.access.Service(alice).ReadSpace(ctx, h.missing), authn.ErrSpaceNotFound)
	require.ErrorIs(t, h.access.Service(alice).ReadSpace(ctx, h.deleted), authn.ErrSpaceNotFound)

	t.Run("never manages a space, even as its authority", func(t *testing.T) {
		for _, op := range []authn.ManageOp{
			authn.ManageCreate, authn.ManageUpdate, authn.ManageDelete,
			authn.ManageRemoveWriter, authn.ManageMembers, authn.ManageGetSpace,
			authn.ManageExport, authn.ManageImport,
		} {
			require.ErrorIs(
				t, h.access.Service(alice).ManageSpace(ctx, h.personal, op), authn.ErrDenied, op,
			)
		}
	})

	t.Run("a group's DID is refused", func(t *testing.T) {
		// A group session proxied through service auth loses its authorizer.
		service := h.access.Service(h.group)
		for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox} {
			require.ErrorIs(t, service.ReadSpace(ctx, space), authn.ErrDenied)
			require.ErrorIs(t, service.WriteRepo(ctx, space, h.group), authn.ErrDenied)
		}
		require.ErrorIs(t, service.GroupMember(ctx, h.group), authn.ErrDenied)
		require.ErrorIs(t, service.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied)
		// But for relationship roles, which a group session reaches only
		// through the proxy: there the group's DID holds what it holds.
		require.ErrorIs(
			t, service.HoldAccess(ctx, h.inbox, habitat_syntax.AccessRead), authn.ErrDenied,
		)
		h.held[held{h.group, h.inbox, habitat_syntax.AccessRead}] = true
		require.NoError(t, service.HoldAccess(ctx, h.inbox, habitat_syntax.AccessRead))
		require.ErrorIs(
			t, service.HoldAccess(ctx, h.inbox, habitat_syntax.AccessManageUpdate), authn.ErrDenied,
		)
	})

	t.Run("membership, methods and roles", func(t *testing.T) {
		require.NoError(t, h.access.Service(member).GroupMember(ctx, h.group))
		require.ErrorIs(t, h.access.Service(former).GroupMember(ctx, h.group), authn.ErrDenied)
		require.NoError(t, h.access.Service(admin).GroupMethod(ctx, h.group, configureMethod))
		require.ErrorIs(
			t, h.access.Service(member).GroupMethod(ctx, h.group, configureMethod),
			authn.ErrDenied,
		)
		require.NoError(t, h.access.Service(admin).ReadSpace(ctx, h.docs))
		require.ErrorIs(t, h.access.Service(member).ReadSpace(ctx, h.docs), authn.ErrDenied)

		h.held[held{bob, h.personal, habitat_syntax.AccessCreate}] = true
		require.NoError(
			t, h.access.Service(bob).HoldAccess(ctx, h.personal, habitat_syntax.AccessCreate),
		)
		require.ErrorIs(
			t,
			h.access.Service(outsider).HoldAccess(ctx, h.personal, habitat_syntax.AccessCreate),
			authn.ErrDenied,
		)
	})

	subject, ok := h.access.Service(alice).Subject()
	require.True(t, ok)
	require.Equal(t, alice, subject)
	_, ok = h.access.Service(alice).AsGroupSession()
	require.False(t, ok)
}

func TestSpaceCredentialReadsOnlyItsOwnSpace(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	cred := h.access.SpaceCredential(authn.SpaceCredential{Space: h.personal})

	require.NoError(t, cred.ReadSpace(ctx, h.personal))
	// A credential for another space is denied by name, as the mismatch it is.
	for _, other := range []habitat_syntax.SpaceURI{h.lent, h.docs} {
		err := cred.ReadSpace(ctx, other)
		require.ErrorIs(t, err, authn.ErrDenied)
		require.ErrorIs(t, err, authn.ErrCredentialMismatch)
	}
	for _, q := range spaceQuestions(alice) {
		if q.name == "read" {
			continue
		}
		err := q.ask(ctx, cred, h.personal)
		require.ErrorIs(t, err, authn.ErrDenied, q.name)
		require.NotErrorIs(t, err, authn.ErrCredentialMismatch, q.name)
	}
	require.ErrorIs(t, cred.ManageSpace(ctx, h.personal, authn.ManageCreate), authn.ErrDenied)
	// It reads its space, so there it holds read and nothing more.
	require.NoError(t, cred.HoldAccess(ctx, h.personal, habitat_syntax.AccessRead))
	require.ErrorIs(
		t, cred.HoldAccess(ctx, h.lent, habitat_syntax.AccessRead),
		authn.ErrCredentialMismatch,
	)
	for _, role := range []habitat_syntax.Access{
		habitat_syntax.AccessCreate, habitat_syntax.AccessManageUpdate,
		habitat_syntax.AccessManageDelete,
	} {
		err := cred.HoldAccess(ctx, h.personal, role)
		require.ErrorIs(t, err, authn.ErrDenied, role)
		require.NotErrorIs(t, err, authn.ErrCredentialMismatch, role)
	}
	require.ErrorIs(t, cred.GroupMember(ctx, h.group), authn.ErrDenied)
	require.ErrorIs(t, cred.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied)

	_, ok := cred.Subject()
	require.False(t, ok, "a space credential identifies no account")
	_, ok = cred.AsGroupSession()
	require.False(t, ok)
}

// TestCallerDeniesWithoutAccessRules checks the callers fail closed: one made
// as a struct literal, or bound to rules missing a dependency, is denied
// everything, however complete its identity looks.
func TestCallerDeniesWithoutAccessRules(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	full := fullScopes(h.group)
	incomplete := authn.NewAccess(nil, nil, nil)
	app := h.install(t, full, docsSlice...)

	callers := map[string]authn.Caller{
		"zero account":          authn.Account{},
		"zero group session":    authn.GroupSession{},
		"zero service":          authn.Service{},
		"zero space credential": authn.SpaceCredential{},
		"zero installation":     authn.Installation{},

		"literal account": authn.Account{DID: alice, Scopes: fullScopes(alice)},
		"literal group session": authn.GroupSession{
			Group:      h.group,
			Authorizer: admin,
			Scopes:     full,
		},
		"literal service":          authn.Service{DID: alice},
		"literal space credential": authn.SpaceCredential{Space: h.personal},
		"literal installation": authn.Installation{
			Group: h.group, ID: app.ID, ClientID: app.ClientID, Scopes: full,
		},

		"incomplete account":       incomplete.Account(alice, fullScopes(alice)),
		"incomplete group session": incomplete.GroupSession(h.group, admin, full),
		"incomplete service":       incomplete.Service(alice),
		"incomplete space credential": incomplete.SpaceCredential(
			authn.SpaceCredential{Space: h.personal},
		),
		"incomplete installation": incomplete.Installation(h.group, app.ID, app.ClientID, full),

		// Bound, but identifying nobody.
		"empty account":          h.access.Account("", fullScopes(alice)),
		"empty group session":    h.access.GroupSession("", "", full),
		"empty service":          h.access.Service(""),
		"empty space credential": h.access.SpaceCredential(authn.SpaceCredential{}),
		"empty installation":     h.access.Installation("", "", "", full),
	}
	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			for _, space := range []habitat_syntax.SpaceURI{h.personal, h.docs, ""} {
				for _, q := range spaceQuestions(alice) {
					require.ErrorIs(t, q.ask(ctx, caller, space), authn.ErrDenied, q.name)
				}
				require.ErrorIs(
					t, caller.WriteRepo(ctx, space, ""), authn.ErrDenied,
				)
				require.ErrorIs(t, caller.RemoveFromRepo(ctx, space, alice), authn.ErrDenied)
				require.ErrorIs(t, caller.RemoveFromRepo(ctx, space, ""), authn.ErrDenied)
				require.ErrorIs(t, caller.DelegateRead(ctx, space), authn.ErrDenied)
				require.ErrorIs(
					t, caller.ManageSpace(ctx, space, authn.ManageCreate), authn.ErrDenied,
				)
				require.ErrorIs(
					t, caller.HoldAccess(ctx, space, habitat_syntax.AccessRead), authn.ErrDenied,
				)
			}
			_, err := caller.Reads(ctx)
			require.ErrorIs(t, err, authn.ErrDenied)
			for _, group := range []syntax.DID{h.group, ""} {
				require.ErrorIs(t, caller.GroupMember(ctx, group), authn.ErrDenied)
				require.ErrorIs(
					t, caller.GroupMethod(ctx, group, configureMethod), authn.ErrDenied,
				)
			}
		})
	}
}

// TestGroupSessionEndsWhenItsAppIsInstalled checks every question a group
// session answers is refused once its app is installed on the group.
func TestGroupSessionEndsWhenItsAppIsInstalled(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	session := h.access.GroupSession(h.group, admin, fullScopes(h.group))
	session.ClientID = string(testApp)
	other := session
	other.ClientID = "https://other.example.com/client-metadata.json"
	reads, err := session.Reads(ctx)
	require.NoError(t, err)
	ask := func(by authn.GroupSession) map[string]error {
		_, err := by.Reads(ctx)
		answers := map[string]error{
			"reads":    err,
			"delegate": by.DelegateRead(ctx, h.docs),
			"remove":   by.RemoveFromRepo(ctx, h.docs, h.group),
			"member":   by.GroupMember(ctx, h.group),
			"method":   by.GroupMethod(ctx, h.group, configureMethod),
			"mint":     by.MintServiceAuth(ctx, "did:web:service.example", configureMethod),
		}
		for _, q := range spaceQuestions(h.group) {
			answers[q.name] = q.ask(ctx, by, h.docs)
		}
		return answers
	}
	for question, err := range ask(session) {
		require.NoError(t, err, question)
	}

	_, err = h.groups.Install(ctx, atgrp.InstallInput{
		Group: h.group, ClientID: testApp, Scopes: []string{"space:com.example.other?action=read"},
		ApprovedBy: admin, ApprovedAt: time.Now(),
	})
	require.NoError(t, err)

	for question, err := range ask(session) {
		require.ErrorIs(t, err, authn.ErrDenied, question)
	}
	left, err := reads.Limit.ReadAccess(ctx, h.docs)
	require.NoError(t, err)
	require.Equal(t, scope.ReadNone, left, "a read under way stops too")
	for question, err := range ask(other) {
		require.NoError(t, err, question)
	}
}

// testApp is the app the installation tests install.
const testApp groupactor.ClientID = "https://app.example.com/client-metadata.json"

// install installs testApp on h's group for scopes, and returns the caller of
// a token carrying token.
func (h host) install(t *testing.T, token scope.Set, scopes ...string) authn.Installation {
	t.Helper()
	app, err := h.groups.Install(t.Context(), atgrp.InstallInput{
		Group: h.group, ClientID: testApp, Scopes: scopes,
		ApprovedBy: admin, ApprovedAt: time.Now(),
	})
	require.NoError(t, err)
	return h.access.Installation(h.group, app.ID, app.ClientID, token)
}

// The slice the installation tests approve: all of the docs spaces.
var docsSlice = []string{
	"space:" + docsType.String() + "?collection=*",
	"space:" + docsType.String() + "?manage=create&manage=update&manage=delete",
}

func TestInstallationAnswersWithinItsSlice(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	full := fullScopes(h.group)
	app := h.install(t, full, docsSlice...)

	// The group holds every relation asked about, so only the slice refuses.
	relations := []habitat_syntax.Access{
		habitat_syntax.AccessRead, habitat_syntax.AccessCreate,
		habitat_syntax.AccessManageUpdate, habitat_syntax.AccessManageDelete,
	}
	members := atgrp.MembersSpace(h.group)
	for _, a := range relations {
		for _, space := range []habitat_syntax.SpaceURI{h.docs, h.inbox, members, h.lent} {
			h.held[held{h.group, space, a}] = true
		}
	}

	type row struct {
		ask     func(by authn.Caller, space habitat_syntax.SpaceURI) error
		allowed bool // within the slice
	}
	manage := func(op authn.ManageOp, allowed bool) row {
		return row{
			allowed: allowed,
			ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
				return by.ManageSpace(ctx, space, op)
			},
		}
	}
	rows := map[string]row{
		"read": {allowed: true, ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.ReadSpace(ctx, space)
		}},
		"write": {allowed: true, ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.WriteRepo(ctx, space, h.group)
		}},
		"remove": {allowed: true, ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.RemoveFromRepo(ctx, space, h.group)
		}},
		"write another repo": {ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.WriteRepo(ctx, space, admin)
		}},
		"remove from another repo": {
			ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
				return by.RemoveFromRepo(ctx, space, admin)
			},
		},
		"delegate": {ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
			return by.DelegateRead(ctx, space)
		}},
		"create":       manage(authn.ManageCreate, true),
		"update":       manage(authn.ManageUpdate, true),
		"delete":       manage(authn.ManageDelete, true),
		"getSpace":     manage(authn.ManageGetSpace, true),
		"members":      manage(authn.ManageMembers, true),
		"removeWriter": manage(authn.ManageRemoveWriter, false),
		"export":       manage(authn.ManageExport, false),
		"import":       manage(authn.ManageImport, false),
		"unknown":      manage(authn.ManageOp(0), false),
	}
	for _, a := range relations {
		rows["hold "+string(a)] = row{
			allowed: true,
			ask: func(by authn.Caller, space habitat_syntax.SpaceURI) error {
				return by.HoldAccess(ctx, space, a)
			},
		}
	}
	for name, q := range rows {
		t.Run(name, func(t *testing.T) {
			err := q.ask(app, h.docs)
			if q.allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, authn.ErrDenied)
			}
			for _, space := range []habitat_syntax.SpaceURI{h.inbox, members} {
				require.ErrorIs(
					t,
					q.ask(app, space),
					authn.ErrDenied,
					"outside the slice: %s",
					space,
				)
			}
			// The group reads and writes in lent, but another authority's
			// space is never in a slice.
			err = q.ask(app, h.lent)
			require.ErrorIs(t, err, authn.ErrDenied)
			require.NotErrorIs(t, err, authn.ErrSessionRefused, "not one of the group's spaces")

			narrow := h.access.Installation(
				app.Group,
				app.ID,
				app.ClientID,
				granted(h.group, "atproto"),
			)
			require.ErrorIs(t, q.ask(narrow, h.docs), authn.ErrDenied, "the token holds less")
			stale := h.access.Installation(app.Group, "stale", app.ClientID, full)
			require.ErrorIs(t, q.ask(stale, h.docs), authn.ErrDenied, "an earlier installation")
		})
	}

	t.Run("refusals in the group's own spaces are told apart", func(t *testing.T) {
		require.ErrorIs(t, app.ReadSpace(ctx, h.inbox), authn.ErrSessionRefused)
		require.ErrorIs(t, app.DelegateRead(ctx, h.docs), authn.ErrSessionRefused)
		require.ErrorIs(
			t, app.ManageSpace(ctx, h.docs, authn.ManageExport), authn.ErrSessionRefused)
	})

	t.Run("reads across spaces", func(t *testing.T) {
		grant, err := app.Reads(ctx)
		require.NoError(t, err)
		require.Equal(t, h.group, grant.Reader)
		require.Empty(t, grant.Space)
		require.True(t, grant.OneSpace)
		for space, want := range map[habitat_syntax.SpaceURI]scope.Read{
			h.docs: scope.ReadAll, h.inbox: scope.ReadNone,
			members: scope.ReadNone, h.lent: scope.ReadNone,
		} {
			got, err := grant.Limit.ReadAccess(ctx, space)
			require.NoError(t, err)
			require.Equal(t, want, got, space)
		}
	})

	t.Run("never a member, whatever its token says", func(t *testing.T) {
		require.ErrorIs(t, app.GroupMember(ctx, h.group), authn.ErrDenied)
		require.ErrorIs(t, app.GroupMethod(ctx, h.group, configureMethod), authn.ErrDenied)
		require.ErrorIs(
			t, app.MintServiceAuth(ctx, "did:web:other.example", configureMethod), authn.ErrDenied)
	})
}

func TestInstallationReadLimitFollowsRemoval(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	app := h.install(t, fullScopes(h.group), docsSlice...)
	grant, err := app.Reads(ctx)
	require.NoError(t, err)
	reads := func() scope.Read {
		got, err := grant.Limit.ReadAccess(ctx, h.docs)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, scope.ReadAll, reads())

	require.NoError(t, h.groups.RemoveInstallation(ctx, h.group, testApp))
	require.Equal(t, scope.ReadNone, reads(), "a read under way stops too")
	_, err = app.Reads(ctx)
	require.ErrorIs(t, err, authn.ErrSessionRefused, "not told that its spaces are gone")
}

func TestInstallationNamesNoAccount(t *testing.T) {
	h := setupHost(t)
	token := fullScopes(h.group)
	app := h.install(t, token, docsSlice...)

	subject, ok := app.Subject()
	require.False(t, ok)
	require.Empty(t, subject)
	_, ok = app.AsGroupSession()
	require.False(t, ok)
	acts, ok := app.AsGroupActor()
	require.True(t, ok)
	require.Equal(t, authn.GroupActor{
		Group:  h.group,
		Actor:  groupactor.Installation{ID: app.ID, ClientID: testApp},
		Scopes: token,
	}, acts)
}

func TestOnlyGroupCallersAreGroupActors(t *testing.T) {
	access := authn.NewAccess(nil, nil, nil)
	const group = syntax.DID("did:plc:group")
	scopes := fullScopes(group)
	session := access.GroupSession(group, admin, scopes)
	session.ClientID = string(testApp)
	acts, ok := session.AsGroupActor()
	require.True(t, ok)
	require.Equal(t, authn.GroupActor{
		Group: group, Actor: groupactor.Member{DID: admin, ClientID: testApp}, Scopes: scopes,
	}, acts)
	for name, caller := range map[string]authn.Caller{
		"account":          access.Account(group, scopes),
		"service":          access.Service(group),
		"space credential": access.SpaceCredential(authn.SpaceCredential{}),
	} {
		_, ok := caller.AsGroupActor()
		require.False(t, ok, name)
	}
}

func TestManageOpString(t *testing.T) {
	names := map[authn.ManageOp]string{
		authn.ManageCreate: "create", authn.ManageUpdate: "update",
		authn.ManageDelete: "delete", authn.ManageRemoveWriter: "removeWriter",
		authn.ManageMembers: "members", authn.ManageGetSpace: "getSpace",
		authn.ManageExport: "export", authn.ManageImport: "import",
		authn.ManageOp(0): "unknown",
	}
	for op, name := range names {
		require.Equal(t, name, op.String())
	}
}

// failingRules fails every lookup the callers make, as stores that are down
// do.
type failingRules struct{}

var errRulesDown = errors.New("rules store is down")

func (failingRules) Authorize(
	context.Context, spacepolicy.Request,
) (spacepolicy.Decision, error) {
	return spacepolicy.Decision{}, errRulesDown
}

func (failingRules) Check(
	context.Context, syntax.DID, habitat_syntax.Access, habitat_syntax.SpaceURI,
) (bool, error) {
	return false, errRulesDown
}

func (failingRules) IsGroup(context.Context, syntax.DID) (bool, error) {
	return false, errRulesDown
}

func (failingRules) IsMember(context.Context, syntax.DID, syntax.DID) (bool, error) {
	return false, errRulesDown
}

func (failingRules) AllowsMethod(
	context.Context, syntax.DID, syntax.DID, syntax.NSID,
) (bool, error) {
	return false, errRulesDown
}

func (failingRules) ActsForGroup(
	context.Context, syntax.DID, groupactor.Actor,
) (bool, error) {
	return false, errRulesDown
}

func (failingRules) SessionPermissions(
	context.Context, syntax.DID, groupactor.Actor, scope.Set, habitat_syntax.SpaceURI,
) (scope.Set, error) {
	return scope.Set{}, errRulesDown
}

// TestCallerReportsWhatItCouldNotDecide checks a failed lookup is neither an
// allowance nor a denial: the caller reports it, for a server error.
func TestCallerReportsWhatItCouldNotDecide(t *testing.T) {
	ctx := t.Context()
	const group = syntax.DID("did:plc:group")
	space := habitat_syntax.ConstructSpaceURI(alice, "com.example.space", "personal")
	owned := habitat_syntax.ConstructSpaceURI(group, "com.example.space", "owned")
	down := authn.NewAccess(failingRules{}, failingRules{}, failingRules{})
	callers := map[string]authn.Caller{
		"account":           down.Account(bob, fullScopes(bob)),
		"authority":         down.Account(alice, fullScopes(alice)),
		"service":           down.Service(bob),
		"service authority": down.Service(alice),
		"group session":     down.GroupSession(group, admin, fullScopes(group)),
	}
	for name, caller := range callers {
		subject, ok := caller.Subject()
		require.True(t, ok, name)
		asked := map[string]error{
			"read":   caller.ReadSpace(ctx, space),
			"write":  caller.WriteRepo(ctx, space, subject),
			"role":   caller.HoldAccess(ctx, space, habitat_syntax.AccessRead),
			"member": caller.GroupMember(ctx, group),
			"method": caller.GroupMethod(ctx, group, configureMethod),
		}
		for question, err := range asked {
			require.ErrorIs(t, err, errRulesDown, name+" "+question)
			require.NotErrorIs(t, err, authn.ErrDenied, name+" "+question)
		}
	}
	for _, name := range []string{"account", "authority", "group session"} {
		err := callers[name].ManageSpace(ctx, space, authn.ManageUpdate)
		require.ErrorIs(t, err, errRulesDown, name)
		require.NotErrorIs(t, err, authn.ErrDenied, name)
	}
	// Delegating asks whether the account is a group, or what its member holds.
	for _, name := range []string{"account", "group session"} {
		err := callers[name].DelegateRead(ctx, space)
		require.ErrorIs(t, err, errRulesDown, name)
		require.NotErrorIs(t, err, authn.ErrDenied, name)
	}
	for _, name := range []string{"account", "service", "group session"} {
		_, err := callers[name].Reads(ctx)
		require.ErrorIs(t, err, errRulesDown, name)
		require.NotErrorIs(t, err, authn.ErrDenied, name)
	}
	// An installation names no account, so it is asked on its own.
	app := down.Installation(group, "id", testApp, fullScopes(group))
	_, err := app.Reads(ctx)
	for question, err := range map[string]error{
		"read": app.ReadSpace(ctx, owned), "write": app.WriteRepo(ctx, owned, group),
		"role":   app.HoldAccess(ctx, owned, habitat_syntax.AccessRead),
		"update": app.ManageSpace(ctx, owned, authn.ManageUpdate), "reads": err,
	} {
		require.ErrorIs(t, err, errRulesDown, question)
		require.NotErrorIs(t, err, authn.ErrDenied, question)
	}
	// Creating under one's own DID asks whether that DID is a group.
	err = down.Account(group, fullScopes(group)).ManageSpace(ctx, owned, authn.ManageCreate)
	require.ErrorIs(t, err, errRulesDown)
	require.NotErrorIs(t, err, authn.ErrDenied)
}

func TestMintServiceAuth(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	const aud = "did:web:host.example#atgrp"
	const lxm = syntax.NSID("network.habitat.mcp.listServers")

	t.Run("an account is signed for in its own name", func(t *testing.T) {
		require.NoError(t, h.access.Account(alice, granted(alice, "atproto")).
			MintServiceAuth(ctx, aud, lxm))
		require.NoError(t, h.access.Account(outsider, scope.Set{}).MintServiceAuth(ctx, aud, ""))
		require.ErrorIs(
			t, h.access.Account("", scope.Set{}).MintServiceAuth(ctx, aud, lxm), authn.ErrDenied,
		)
	})

	t.Run("an account's rpc scopes count once they are enforced", func(t *testing.T) {
		holds := granted(alice, "atproto", "rpc:"+lxm.String()+"?aud=*")
		require.NoError(t, h.enforced.Account(alice, holds).MintServiceAuth(ctx, aud, lxm))
		for name, ask := range map[string]syntax.NSID{
			"another method": "network.habitat.mcp.addServer",
			"any method":     "",
		} {
			require.ErrorIs(
				t, h.enforced.Account(alice, holds).MintServiceAuth(ctx, aud, ask),
				authn.ErrDenied, name,
			)
		}
		require.ErrorIs(
			t, h.enforced.Account(alice, granted(alice, "atproto")).MintServiceAuth(ctx, aud, lxm),
			authn.ErrDenied,
		)
	})

	t.Run("a group is signed for only through a current member's session", func(t *testing.T) {
		holds := granted(h.group, "atproto", "rpc:"+lxm.String()+"?aud=*")
		require.ErrorIs(
			t, h.access.Account(h.group, holds).MintServiceAuth(ctx, aud, lxm), authn.ErrDenied,
			"the group's own account",
		)
		for _, authorizer := range []syntax.DID{admin, member} {
			require.NoError(
				t, h.access.GroupSession(h.group, authorizer, holds).MintServiceAuth(ctx, aud, lxm),
			)
		}
		for name, authorizer := range map[string]syntax.DID{
			"left the group": former, "never joined": outsider, "the group": h.group, "nobody": "",
		} {
			require.ErrorIs(
				t, h.access.GroupSession(h.group, authorizer, holds).MintServiceAuth(ctx, aud, lxm),
				authn.ErrDenied, name,
			)
		}
	})

	t.Run("a group session needs the method from its token and its roles", func(t *testing.T) {
		session := func(authorizer syntax.DID, methods ...string) authn.Caller {
			scopes := []string{"atproto"}
			for _, method := range methods {
				scopes = append(scopes, "rpc:"+method+"?aud=*")
			}
			return h.access.GroupSession(h.group, authorizer, granted(h.group, scopes...))
		}
		const relation = syntax.NSID("network.habitat.relationship.setUserRelation")
		require.NoError(t, session(member, relation.String()).MintServiceAuth(ctx, aud, relation))
		require.ErrorIs(
			t, session(member, lxm.String()).MintServiceAuth(ctx, aud, relation), authn.ErrDenied,
			"the token holds another method",
		)
		require.ErrorIs(
			t, session(member).MintServiceAuth(ctx, aud, relation), authn.ErrDenied,
			"the token holds no method",
		)
		require.ErrorIs(
			t, session(member, relation.String()).MintServiceAuth(ctx, aud, ""), authn.ErrDenied,
			"a token for any method",
		)
		// Only an admin's roles grant configuring the group.
		require.NoError(
			t, session(admin, configureMethod.String()).MintServiceAuth(ctx, aud, configureMethod),
		)
		require.ErrorIs(
			t, session(member, configureMethod.String()).MintServiceAuth(ctx, aud, configureMethod),
			authn.ErrDenied,
		)
	})

	t.Run("only an OAuth session is signed for", func(t *testing.T) {
		require.ErrorIs(t, h.access.Service(alice).MintServiceAuth(ctx, aud, lxm), authn.ErrDenied)
		credential := h.access.SpaceCredential(authn.SpaceCredential{Space: h.personal})
		require.ErrorIs(t, credential.MintServiceAuth(ctx, aud, lxm), authn.ErrDenied)
	})
}
