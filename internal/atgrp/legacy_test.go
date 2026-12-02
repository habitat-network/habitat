package atgrp

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	legacyGroup    = syntax.DID("did:plc:legacygroup")
	legacyAdmin    = syntax.DID("did:plc:legacyadmin")
	legacyEditor   = syntax.DID("did:plc:legacyeditor")
	outsideMember  = syntax.DID("did:plc:outsidemember")
	localInvitee   = syntax.DID("did:plc:localinvitee")
	outsideInvitee = syntax.DID("did:plc:outsideinvitee")
	filesSpaceType = syntax.NSID("network.habitat.files.space")
	docsSpaceType  = syntax.NSID("network.habitat.docs.space")
)

type relationCall struct {
	subject     habitat_syntax.SpaceURI
	subjectRole habitat_syntax.SpaceRole
	object      habitat_syntax.SpaceURI
	objectRole  habitat_syntax.SpaceRole
}

type fakeRelations struct{ calls []relationCall }

func (f *fakeRelations) SetSpaceRoleRelation(
	_ context.Context,
	subject habitat_syntax.SpaceURI,
	subjectRole habitat_syntax.SpaceRole,
	object habitat_syntax.SpaceURI,
	objectRole habitat_syntax.SpaceRole,
) (habitat_syntax.SpaceRecordURI, error) {
	f.calls = append(f.calls, relationCall{subject, subjectRole, object, objectRole})
	return "", nil
}

type legacyFixture struct {
	db        *gorm.DB
	repo      *spaces.Store
	relations *fakeRelations
	files     habitat_syntax.SpaceURI
	doc       habitat_syntax.SpaceURI
	members   habitat_syntax.SpaceURI
	about     habitat_syntax.SpaceURI
}

func putLegacy(
	t *testing.T, repo *spaces.Store, space habitat_syntax.SpaceURI, author syntax.DID,
	collection string, rkey string, value map[string]any,
) {
	t.Helper()
	value["$type"] = collection
	_, _, err := repo.PutRecord(t.Context(), space, author, syntax.NSID(collection),
		syntax.RecordKey(rkey), spaces_testutil.MustMarshalRecord(t, value))
	require.NoError(t, err)
}

// newLegacyGroup stores a group the way internal/opensocial created and
// managed them.
func newLegacyGroup(t *testing.T) legacyFixture {
	t.Helper()
	ctx := t.Context()
	db := db_testutil.NewDB(t, spaces.Models())
	require.NoError(t, db.Exec(`CREATE TABLE invite_rows (
		id TEXT PRIMARY KEY, org_id TEXT NOT NULL, invitee TEXT NOT NULL,
		roles TEXT NOT NULL, created_at DATETIME NOT NULL)`).Error)
	repo := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{
			legacyGroup, legacyAdmin, legacyEditor, localInvitee,
		}),
	)
	relationspace := spaces.Policy{Type: spaces.PolicyRelationSpace}
	f := legacyFixture{db: db, repo: repo, relations: &fakeRelations{}}
	var err error
	f.about, err = repo.CreateSpace(ctx, legacyGroup, legacyAboutSpaceType, "self", relationspace)
	require.NoError(t, err)
	f.members, err = repo.CreateSpace(
		ctx,
		legacyGroup,
		legacyMembersSpaceType,
		"self",
		relationspace,
	)
	require.NoError(t, err)

	putLegacy(t, repo, f.about, legacyGroup, legacyProfileCollection, "self", map[string]any{
		"name": "Gardeners", "description": "We grow things.", "updatedAt": "2026-10-01T00:00:00Z",
	})
	for key, name := range map[string]string{
		AdminRole: "Admin", MemberRole: "Member", "editors": "Editors", "team-2": "Team 2",
	} {
		putLegacy(t, repo, f.members, legacyGroup, legacyRoleCollection, key,
			map[string]any{"name": name, "updatedAt": "2026-10-01T00:00:00Z"})
	}
	var bindings []any
	for _, action := range legacyActions {
		roles := []any{AdminRole}
		if action == legacyActionInvite || action == legacyActionSpaceCreate {
			roles = append(roles, "editors")
		}
		bindings = append(bindings, map[string]any{"action": action, "roles": roles})
	}
	putLegacy(t, repo, f.members, legacyGroup, legacyPermissionsCollection, "self", map[string]any{
		"bindings": bindings,
		"assignable": []any{
			map[string]any{"role": AdminRole, "roles": []any{AdminRole, MemberRole}},
			map[string]any{"role": "editors", "roles": []any{"team-2"}},
		},
	})
	for did, roles := range map[syntax.DID][]any{
		legacyAdmin:   {MemberRole, AdminRole},
		legacyEditor:  {"editors", "team-2"},
		outsideMember: {MemberRole},
	} {
		putLegacy(t, repo, f.members, legacyGroup, legacyMembershipCollection, did.String(),
			map[string]any{"roles": roles, "updatedAt": "2026-10-02T00:00:00Z"})
	}
	// Only the members this host holds the repos of have a local acceptance.
	for _, did := range []syntax.DID{legacyAdmin, legacyEditor} {
		putLegacy(t, repo, f.members, did, legacyAcceptanceCollection, "self",
			map[string]any{"updatedAt": "2026-10-03T00:00:00Z"})
	}

	f.files, err = repo.CreateSpace(ctx, legacyGroup, filesSpaceType, "photos", relationspace)
	require.NoError(t, err)
	putLegacy(t, repo, f.files, legacyGroup, legacyAccessCollection, "self",
		map[string]any{"roles": []any{MemberRole}})
	f.doc, err = repo.CreateSpace(ctx, legacyGroup, docsSpaceType, "notes", relationspace)
	require.NoError(t, err)
	putLegacy(t, repo, f.doc, legacyGroup, legacyAccessCollection, "self",
		map[string]any{"roles": []any{}})
	putLegacy(t, repo, f.doc, legacyGroup, string(habitat_syntax.SpaceRelationCollection),
		"group-readers", map[string]any{
			"subject": f.members.String(), "subjectRole": "reader", "relation": "writer",
			"createdAt": "2026-10-04T00:00:00Z",
		})

	for _, invitee := range []syntax.DID{localInvitee, outsideInvitee, legacyEditor} {
		require.NoError(t, db.Exec(
			`INSERT INTO invite_rows (id, org_id, invitee, roles, created_at) VALUES (?, ?, ?, ?, ?)`,
			"invite-"+invitee.String(),
			legacyGroup,
			invitee,
			`["member"]`,
			time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC),
		).Error)
	}
	return f
}

func TestMigrateLegacyGroup(t *testing.T) {
	f := newLegacyGroup(t)
	ctx := t.Context()
	migrator := NewLegacyMigrator(f.db, f.repo, f.relations)

	groups, err := migrator.LegacyGroups(ctx)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{legacyGroup}, groups)

	reports, err := migrator.MigrateAll(ctx)
	require.NoError(t, err)
	require.Len(t, reports, 1)
	report := reports[0]
	require.False(t, report.Skipped)
	require.Equal(t, map[string]string{"team-2": "team-two"}, report.RenamedRoles)
	require.Equal(t, 3, report.Members)
	require.Equal(t, 2, report.Confirmed)
	require.Equal(t, []habitat_syntax.SpaceURI{f.files}, report.GroupSpaces)
	require.Equal(t, 2, report.Invites)
	require.Equal(t, 1, report.Relations)

	store := NewStore(f.db, f.repo)
	members := MembersSpace(legacyGroup)
	meta := habitat_syntax.ConstructSpaceURI(legacyGroup, habitat_syntax.AtgrpMetaSpaceType, "self")

	t.Run("meta carries about and an invite-only config", func(t *testing.T) {
		policy, err := f.repo.GetSpacePolicy(ctx, meta)
		require.NoError(t, err)
		require.True(t, policy.PublicRead)
		about, err := f.repo.GetRecord(ctx, meta, legacyGroup, AboutCollection, "self")
		require.NoError(t, err)
		require.Equal(t, "Gardeners", about.Value["displayName"])
		require.Equal(t, "We grow things.", about.Value["description"])
		config, err := f.repo.GetRecord(ctx, meta, legacyGroup, ConfigCollection, "self")
		require.NoError(t, err)
		require.Equal(t, "invite", config.Value["joinPolicy"])
	})

	t.Run("roles carry the legacy bindings", func(t *testing.T) {
		admin, err := store.getRole(ctx, legacyGroup, AdminRole)
		require.NoError(t, err)
		require.Equal(t, adminPermissions(), admin.Permissions)
		require.Equal(t, []string{wildcard}, admin.CanAssign)
		editors, err := store.getRole(ctx, legacyGroup, "editors")
		require.NoError(t, err)
		require.Equal(t, []string{
			"include:org.atgrp.authManageMembers", "space:*?action=read&manage=create",
		}, editors.Permissions)
		require.Equal(t, []string{"team-two"}, editors.CanAssign)
		team, err := store.getRole(ctx, legacyGroup, "team-two")
		require.NoError(t, err)
		require.Equal(t, "Team 2", team.DisplayName)
		require.Empty(t, team.Permissions)
		defaults, err := store.DefaultRoles(ctx, legacyGroup)
		require.NoError(t, err)
		require.Equal(t, []string{MemberRole}, defaults)
	})

	t.Run("memberships always include member", func(t *testing.T) {
		for did, roles := range map[syntax.DID][]string{
			legacyAdmin:   {AdminRole, MemberRole},
			legacyEditor:  {"editors", MemberRole, "team-two"},
			outsideMember: {MemberRole},
		} {
			membership, err := store.GetMembership(ctx, legacyGroup, did)
			require.NoError(t, err)
			require.Equal(t, roles, membership.Roles)
			require.Equal(t, "2026-10-02T00:00:00Z", membership.CreatedAt)
		}
	})

	t.Run("local members are confirmed", func(t *testing.T) {
		for did, want := range map[syntax.DID]bool{
			legacyAdmin: true, legacyEditor: true, outsideMember: false,
		} {
			confirmed, err := store.IsConfirmedMember(ctx, legacyGroup, did)
			require.NoError(t, err)
			require.Equal(t, want, confirmed, did)
		}
	})

	t.Run("admins keep Habitat configuration", func(t *testing.T) {
		for did, want := range map[syntax.DID]bool{legacyAdmin: true, legacyEditor: false} {
			ok, err := store.AllowsMethod(ctx, legacyGroup, did, "network.habitat.mcp.addServer")
			require.NoError(t, err)
			require.Equal(t, want, ok, did)
		}
	})

	t.Run("role-gated spaces get a group policy and an index entry", func(t *testing.T) {
		policy, err := f.repo.GetSpacePolicy(ctx, f.files)
		require.NoError(t, err)
		require.Equal(t, spaces.PolicyAtgrp, policy.Type)
		require.Equal(t, []spaces.AtgrpGrant{{Role: MemberRole, Read: true, Write: true}},
			policy.Grants)
		require.Equal(t, []string{f.files.AtSpace().String()}, indexed(t, f.repo, legacyGroup))

		doc, err := f.repo.GetSpacePolicy(ctx, f.doc)
		require.NoError(t, err)
		require.Equal(t, spaces.PolicyRelationSpace, doc.Type)
	})

	t.Run("relations naming the legacy members space name the new one", func(t *testing.T) {
		require.Equal(t, []relationCall{{
			subject: members, subjectRole: habitat_syntax.SpaceRoleReader,
			object: f.doc, objectRole: habitat_syntax.SpaceRoleWriter,
		}}, f.relations.calls)
	})

	t.Run("pending invites land in inboxes", func(t *testing.T) {
		collection := syntax.NSID(InviteCollection)
		for _, invitee := range []syntax.DID{localInvitee, outsideInvitee} {
			invites, err := f.repo.ListRecords(ctx, InboxSpace(invitee), legacyGroup, &collection)
			require.NoError(t, err)
			require.Len(t, invites, 1, invitee)
			require.Equal(t, "2026-10-05T00:00:00Z", invites[0].Value["createdAt"])
		}
		policy, err := f.repo.GetSpacePolicy(ctx, InboxSpace(localInvitee))
		require.NoError(t, err)
		require.True(t, IsInboxPolicy(policy))
		_, err = f.repo.GetSpacePolicy(ctx, InboxSpace(legacyEditor))
		require.ErrorIs(t, err, spaces.ErrSpaceNotFound, "members aren't invited again")
	})

	t.Run("legacy state is left alone", func(t *testing.T) {
		_, err := f.repo.GetRecord(ctx, f.about, legacyGroup, legacyProfileCollection, "self")
		require.NoError(t, err)
		_, err = f.repo.GetRecord(ctx, f.files, legacyGroup, legacyAccessCollection, "self")
		require.NoError(t, err)
		var invites int64
		require.NoError(t, f.db.Table("invite_rows").Count(&invites).Error)
		require.EqualValues(t, 3, invites)
	})

	t.Run("running again skips the group", func(t *testing.T) {
		again, err := migrator.Migrate(ctx, legacyGroup)
		require.NoError(t, err)
		require.True(t, again.Skipped)
		require.Len(t, f.relations.calls, 1)
	})
}

func TestMigrateLegacyGroupWithoutPermissionsOrProfile(t *testing.T) {
	ctx := t.Context()
	db := db_testutil.NewDB(t, spaces.Models())
	require.NoError(t, db.Exec(`CREATE TABLE invite_rows (
		id TEXT PRIMARY KEY, org_id TEXT NOT NULL, invitee TEXT NOT NULL,
		roles TEXT NOT NULL, created_at DATETIME NOT NULL)`).Error)
	repo := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	legacyMembers, err := repo.CreateSpace(ctx, legacyGroup, legacyMembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	putLegacy(t, repo, legacyMembers, legacyGroup, legacyMembershipCollection,
		legacyAdmin.String(), map[string]any{"roles": []any{AdminRole}, "updatedAt": "bad"})
	putLegacy(t, repo, legacyMembers, legacyGroup, legacyMembershipCollection,
		legacyEditor.String(), map[string]any{"roles": []any{}, "updatedAt": "bad"})

	migrator := NewLegacyMigrator(db, repo, &fakeRelations{})
	migrator.now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
	report, err := migrator.Migrate(ctx, legacyGroup)
	require.NoError(t, err)
	require.Equal(t, 1, report.Members, "a membership without roles is none")

	store := NewStore(db, repo)
	about, err := store.About(ctx, legacyGroup)
	require.NoError(t, err)
	require.Equal(t, "Group", about.DisplayName)
	// A group that never wrote permissions let admins do everything.
	admin, err := store.getRole(ctx, legacyGroup, AdminRole)
	require.NoError(t, err)
	require.Equal(t, adminPermissions(), admin.Permissions)
	membership, err := store.GetMembership(ctx, legacyGroup, legacyAdmin)
	require.NoError(t, err)
	require.Equal(t, []string{AdminRole, MemberRole}, membership.Roles)
	require.Equal(t, "2026-12-01T00:00:00Z", membership.CreatedAt)
}

func TestRolePermissions(t *testing.T) {
	tests := []struct {
		name    string
		actions []string
		want    []string
	}{
		{"none", nil, nil},
		{"configure", []string{legacyActionCommunityConfigure}, []string{
			"include:org.atgrp.authManageAdmin", RPCPermission(ConfigureMethods...),
		}},
		{"eject", []string{legacyActionEject}, []string{"include:org.atgrp.authManageMembers"}},
		{"spaces", []string{legacyActionSpaceConfigure, legacyActionSpaceDelete}, []string{
			"space:*?action=read&manage=update&manage=delete",
		}},
		{
			"mcp",
			[]string{legacyActionMcpConfigure},
			[]string{RPCPermission(MCPConfigureMethods...)},
		},
		{"all", legacyActions, adminPermissions()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actions := map[string]bool{}
			for _, a := range tt.actions {
				actions[a] = true
			}
			got := rolePermissions(actions)
			require.Equal(t, tt.want, got)
			// Every permission parses: none silently grants nothing.
			for _, p := range got {
				parsed, err := parseGroupScope(legacyGroup, p)
				require.NoError(t, err, p)
				require.NotEmpty(t, parsed, p)
			}
		})
	}
}

func TestRoleIDs(t *testing.T) {
	require.Equal(t, map[string]string{
		"admin":    "admin",
		"team-2":   "team-two-a", // a valid key keeps its own ID
		"team-two": "team-two",
		"a":        "role-a",
		"Ops_Lead": "ops-lead",
		"x9":       "x-nine",
	}, roleIDs([]string{"admin", "team-2", "team-two", "a", "Ops_Lead", "x9"}))
	for _, id := range roleIDs([]string{"team-2", "team-two", "a", "Ops_Lead", "x9", "1"}) {
		require.True(t, ValidRoleID(id), id)
	}
	require.Equal(t, "a", letters(0))
	require.Equal(t, "z", letters(25))
	require.Equal(t, "aa", letters(26))
}

func TestAllowsMethodRefusesNonMembers(t *testing.T) {
	store, _ := testGroupStore(t)
	ok, err := store.AllowsMethod(t.Context(), testGroup, "did:plc:stranger",
		"network.habitat.mcp.addServer")
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = store.AllowsMethod(
		t.Context(),
		testGroup,
		creator,
		"network.habitat.llm.addConnection",
	)
	require.NoError(t, err)
	require.True(t, ok, "a new group's admin configures Habitat")
	ok, err = store.AllowsMethod(t.Context(), testGroup, testGroup, "network.habitat.mcp.addServer")
	require.NoError(t, err)
	require.True(t, ok, "the group account holds everything")
}
