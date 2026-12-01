package atgrp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// This file converts groups of the legacy community.opensocial model into
// Atmosphere Groups. It only adds the org.atgrp side: the legacy spaces,
// records and invites are left as they are, to be removed with the legacy
// code. It reads the legacy records itself, so it doesn't depend on
// internal/opensocial.

const (
	legacyAboutSpaceType   syntax.NSID = "community.opensocial.about"
	legacyMembersSpaceType syntax.NSID = "community.opensocial.members"

	legacyProfileCollection     = "community.opensocial.profile"
	legacyRoleCollection        = "community.opensocial.role"
	legacyPermissionsCollection = "community.opensocial.permissions"
	legacyMembershipCollection  = "community.opensocial.membership"
	legacyAcceptanceCollection  = "community.opensocial.acceptance"
	legacyAccessCollection      = "community.opensocial.access"
)

// The legacy action bindings a role could hold.
const (
	legacyActionInvite             = "invite"
	legacyActionEject              = "eject"
	legacyActionRoleAssign         = "role.assign"
	legacyActionSpaceCreate        = "space.create"
	legacyActionSpaceConfigure     = "space.configure"
	legacyActionSpaceDelete        = "space.delete"
	legacyActionCommunityConfigure = "community.configure"
	legacyActionMcpConfigure       = "mcp.configure"
)

var legacyActions = []string{
	legacyActionInvite, legacyActionEject, legacyActionRoleAssign,
	legacyActionSpaceCreate, legacyActionSpaceConfigure, legacyActionSpaceDelete,
	legacyActionCommunityConfigure, legacyActionMcpConfigure,
}

type legacyProfile struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Avatar      *atdata.Blob `json:"avatar,omitempty"`
}

type legacyRole struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type legacyPermissions struct {
	Bindings []struct {
		Action string   `json:"action"`
		Roles  []string `json:"roles"`
	} `json:"bindings"`
	Assignable []struct {
		Role  string   `json:"role"`
		Roles []string `json:"roles"`
	} `json:"assignable"`
}

type legacyMembership struct {
	Roles     []string `json:"roles"`
	UpdatedAt string   `json:"updatedAt"`
}

type legacyTimestamped struct {
	UpdatedAt string `json:"updatedAt"`
}

type legacyAccess struct {
	Roles []string `json:"roles"`
}

// SpaceRelations grants one space's role holders a role on another space.
// The perms store implements it.
type SpaceRelations interface {
	SetSpaceRoleRelation(
		ctx context.Context,
		subject habitat_syntax.SpaceURI,
		subjectRole habitat_syntax.SpaceRole,
		object habitat_syntax.SpaceURI,
		objectRole habitat_syntax.SpaceRole,
	) (habitat_syntax.SpaceRecordURI, error)
}

// LegacyMigrator converts legacy community.opensocial groups.
type LegacyMigrator struct {
	db        *gorm.DB
	spaces    *spaces.Store
	relations SpaceRelations
	now       func() time.Time
}

// NewLegacyMigrator returns a LegacyMigrator that writes through store and
// relations, and reads the legacy invites and spaceRelations from db. relations
// keeps its own database handle, so pass one bound to db's transaction.
func NewLegacyMigrator(
	db *gorm.DB, store *spaces.Store, relations SpaceRelations,
) *LegacyMigrator {
	return &LegacyMigrator{db: db, spaces: store, relations: relations, now: time.Now}
}

// LegacyMigration reports what converting one group did.
type LegacyMigration struct {
	Group syntax.DID
	// Skipped is set when the group already has an org.atgrp members space.
	Skipped bool
	// RenamedRoles maps legacy role keys that aren't valid org.atgrp role IDs
	// to the IDs they were given.
	RenamedRoles map[string]string
	Members      int
	// Confirmed counts the members whose confirmation was written for them:
	// those whose legacy acceptance this host holds.
	Confirmed int
	// GroupSpaces lists the group's spaces given an org.atgrp policy because
	// their legacy access record named roles.
	GroupSpaces []habitat_syntax.SpaceURI
	Invites     int
	// Relations counts the spaceRelations added for the new members space.
	Relations int
}

// LegacyGroups lists the groups with a legacy members space.
func (m *LegacyMigrator) LegacyGroups(ctx context.Context) ([]syntax.DID, error) {
	var owners []string
	if err := m.db.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", legacyMembersSpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return nil, fmt.Errorf("list legacy groups: %w", err)
	}
	groups := make([]syntax.DID, 0, len(owners))
	for _, owner := range owners {
		did, err := syntax.ParseDID(owner)
		if err != nil {
			return nil, fmt.Errorf("legacy group %q: %w", owner, err)
		}
		groups = append(groups, did)
	}
	return groups, nil
}

// MigrateAll converts every legacy group.
func (m *LegacyMigrator) MigrateAll(ctx context.Context) ([]LegacyMigration, error) {
	groups, err := m.LegacyGroups(ctx)
	if err != nil {
		return nil, err
	}
	reports := make([]LegacyMigration, 0, len(groups))
	for _, group := range groups {
		report, err := m.Migrate(ctx, group)
		if err != nil {
			return nil, fmt.Errorf("migrate %s: %w", group, err)
		}
		reports = append(reports, report)
	}
	return reports, nil
}

// Migrate converts one legacy group in a transaction. A group that already
// has an org.atgrp members space is skipped, so it is safe to run again.
func (m *LegacyMigrator) Migrate(
	ctx context.Context, group syntax.DID,
) (report LegacyMigration, err error) {
	report = LegacyMigration{Group: group, RenamedRoles: map[string]string{}}
	err = m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		done, err := m.spaces.WithTx(tx).CheckSpaceExists(ctx, MembersSpace(group))
		if err != nil {
			return err
		}
		if done {
			report.Skipped = true
			return nil
		}
		return m.withTx(tx).migrate(ctx, group, &report)
	})
	if err != nil {
		return LegacyMigration{}, err
	}
	return report, nil
}

func (m *LegacyMigrator) withTx(tx *gorm.DB) *LegacyMigrator {
	return &LegacyMigrator{db: tx, spaces: m.spaces.WithTx(tx), relations: m.relations, now: m.now}
}

func (m *LegacyMigrator) migrate(
	ctx context.Context, group syntax.DID, report *LegacyMigration,
) error {
	legacyMembers := habitat_syntax.ConstructSpaceURI(group, legacyMembersSpaceType, "self")
	legacyAbout := habitat_syntax.ConstructSpaceURI(group, legacyAboutSpaceType, "self")

	roles, err := m.legacyRoles(ctx, legacyMembers, group)
	if err != nil {
		return err
	}
	ids := roleIDs(slices.Collect(maps.Keys(roles)))
	for legacy, id := range ids {
		if legacy != id {
			report.RenamedRoles[legacy] = id
		}
	}
	permissions, err := m.legacyPermissions(ctx, legacyMembers, group)
	if err != nil {
		return err
	}
	atgrpRoles := convertRoles(roles, permissions, ids)

	var roleList []string
	for id := range atgrpRoles {
		roleList = append(roleList, id)
	}
	slices.Sort(roleList)

	readGrants := make([]spaces.AtgrpGrant, 0, len(roleList))
	membersGrants := make([]spaces.AtgrpGrant, 0, len(roleList))
	for _, id := range roleList {
		readGrants = append(readGrants, spaces.AtgrpGrant{Role: id, Read: true})
		write := id == AdminRole || id == MemberRole
		membersGrants = append(membersGrants, spaces.AtgrpGrant{Role: id, Read: true, Write: write})
	}
	meta, err := createConfigurationSpace(ctx, m.spaces, group, habitat_syntax.AtgrpMetaSpaceType,
		spaces.Policy{Type: spaces.PolicyAtgrp, PublicRead: true, Grants: readGrants})
	if err != nil {
		return err
	}
	members, err := createConfigurationSpace(ctx, m.spaces, group,
		habitat_syntax.AtgrpMembersSpaceType,
		spaces.Policy{Type: spaces.PolicyAtgrp, Grants: membersGrants})
	if err != nil {
		return err
	}

	about, err := m.legacyAbout(ctx, legacyAbout, group)
	if err != nil {
		return err
	}
	// Legacy groups admit by invitation only.
	if err := putMeta(ctx, m.spaces, meta, about, JoinPolicyInvite); err != nil {
		return err
	}

	writes := make([]spaces.Write, 0, len(roleList))
	for _, id := range roleList {
		value, err := spaces.MarshalRecord(atgrpRoles[id])
		if err != nil {
			return err
		}
		writes = append(writes, spaces.Write{
			Action: spaces.WriteCreate, Collection: RoleCollection,
			Rkey: syntax.RecordKey(id), Value: value,
		})
	}
	memberships, err := m.legacyMemberships(ctx, legacyMembers, group, ids)
	if err != nil {
		return err
	}
	for _, member := range memberships {
		value, err := spaces.MarshalRecord(atgrp_api.OrgAtgrpMembership{
			Roles: member.roles, CreatedAt: member.createdAt,
		})
		if err != nil {
			return err
		}
		writes = append(writes, spaces.Write{
			Action: spaces.WriteCreate, Collection: MembershipCollection,
			Rkey: syntax.RecordKey(member.did), Value: value,
		})
	}
	if _, err := m.spaces.ApplyWrites(ctx, members, group, writes); err != nil {
		return fmt.Errorf("write roles and memberships: %w", err)
	}
	report.Members = len(memberships)

	for _, member := range memberships {
		confirmed, err := m.confirm(ctx, legacyMembers, members, member.did)
		if err != nil {
			return err
		}
		if confirmed {
			report.Confirmed++
		}
	}

	store := NewStore(m.db, m.spaces)
	if report.GroupSpaces, err = m.convertSpaces(ctx, store, group, ids, atgrpRoles); err != nil {
		return err
	}
	if report.Invites, err = m.convertInvites(ctx, group, memberships); err != nil {
		return err
	}
	if report.Relations, err = m.addRelations(ctx, legacyMembers, members); err != nil {
		return err
	}
	return nil
}

func decodeLegacy(record *spaces.Record, collection string, out any) error {
	raw, err := json.Marshal(record.Value)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s %s: %w", collection, record.Rkey, err)
	}
	return nil
}

func (m *LegacyMigrator) listLegacy(
	ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID, collection string,
) ([]spaces.Record, error) {
	nsid := syntax.NSID(collection)
	records, err := m.spaces.ListRecords(ctx, space, repo, &nsid)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", collection, err)
	}
	return records, nil
}

// legacyRoles reads the group's role records. The built-in admin and member
// roles are always present, as legacy groups created them and refused their
// deletion.
func (m *LegacyMigrator) legacyRoles(
	ctx context.Context, space habitat_syntax.SpaceURI, group syntax.DID,
) (map[string]legacyRole, error) {
	records, err := m.listLegacy(ctx, space, group, legacyRoleCollection)
	if err != nil {
		return nil, err
	}
	roles := map[string]legacyRole{
		AdminRole:  {Name: "Admin"},
		MemberRole: {Name: "Member"},
	}
	for _, record := range records {
		var role legacyRole
		if err := decodeLegacy(&record, legacyRoleCollection, &role); err != nil {
			return nil, err
		}
		roles[record.Rkey.String()] = role
	}
	return roles, nil
}

// legacyPermissions returns each legacy role's bound actions and the roles it
// may assign. A group without a permissions record let admins do everything.
func (m *LegacyMigrator) legacyPermissions(
	ctx context.Context, space habitat_syntax.SpaceURI, group syntax.DID,
) (legacyPermissions, error) {
	record, err := m.spaces.GetRecord(ctx, space, group, legacyPermissionsCollection, "self")
	if errors.Is(err, spaces.ErrRecordNotFound) {
		var permissions legacyPermissions
		for _, action := range legacyActions {
			permissions.Bindings = append(permissions.Bindings, struct {
				Action string   `json:"action"`
				Roles  []string `json:"roles"`
			}{Action: action, Roles: []string{AdminRole}})
		}
		return permissions, nil
	}
	if err != nil {
		return legacyPermissions{}, fmt.Errorf("get legacy permissions: %w", err)
	}
	var permissions legacyPermissions
	err = decodeLegacy(record, legacyPermissionsCollection, &permissions)
	return permissions, err
}

func (m *LegacyMigrator) legacyAbout(
	ctx context.Context, space habitat_syntax.SpaceURI, group syntax.DID,
) (atgrp_api.OrgAtgrpAbout, error) {
	var profile legacyProfile
	record, err := m.spaces.GetRecord(ctx, space, group, legacyProfileCollection, "self")
	switch {
	case errors.Is(err, spaces.ErrRecordNotFound), errors.Is(err, spaces.ErrSpaceNotFound):
	case err != nil:
		return atgrp_api.OrgAtgrpAbout{}, fmt.Errorf("get legacy profile: %w", err)
	default:
		if err := decodeLegacy(record, legacyProfileCollection, &profile); err != nil {
			return atgrp_api.OrgAtgrpAbout{}, err
		}
	}
	name := strings.TrimSpace(profile.Name)
	if name == "" {
		name = "Group"
	}
	return atgrp_api.OrgAtgrpAbout{
		DisplayName: truncateGraphemes(name, 64),
		Description: profile.Description,
		Avatar:      profile.Avatar,
	}, nil
}

// truncateGraphemes keeps at most n runes, a close enough stand-in for
// graphemes for display names.
func truncateGraphemes(s string, n int) string {
	runes := []rune(s)
	if len(runes) > n {
		return string(runes[:n])
	}
	return s
}

type migratedMember struct {
	did       syntax.DID
	roles     []string
	createdAt string
}

func (m *LegacyMigrator) legacyMemberships(
	ctx context.Context, space habitat_syntax.SpaceURI, group syntax.DID, ids map[string]string,
) ([]migratedMember, error) {
	records, err := m.listLegacy(ctx, space, group, legacyMembershipCollection)
	if err != nil {
		return nil, err
	}
	var out []migratedMember
	for _, record := range records {
		member, err := syntax.ParseDID(record.Rkey.String())
		if err != nil || member == group {
			continue
		}
		var legacy legacyMembership
		if err := decodeLegacy(&record, legacyMembershipCollection, &legacy); err != nil {
			return nil, err
		}
		if len(legacy.Roles) == 0 {
			// A legacy membership with no roles is no membership.
			continue
		}
		// Every legacy member reached the members space, so every member
		// holds the member role, which grants it there.
		roles := []string{MemberRole}
		for _, role := range legacy.Roles {
			if id, ok := ids[role]; ok && !slices.Contains(roles, id) {
				roles = append(roles, id)
			}
		}
		slices.Sort(roles)
		out = append(out, migratedMember{
			did: member, roles: roles, createdAt: m.datetime(legacy.UpdatedAt),
		})
	}
	return out, nil
}

func (m *LegacyMigrator) datetime(raw string) string {
	if t, err := syntax.ParseDatetime(raw); err == nil {
		return t.Time().UTC().Format(time.RFC3339)
	}
	return m.now().UTC().Format(time.RFC3339)
}

// confirm writes member's confirmation into the new members space when this
// host holds their legacy acceptance. A member whose repo lives on another
// PDS confirms from their own app: their roles apply either way, and only the
// roster waits on it.
func (m *LegacyMigrator) confirm(
	ctx context.Context, legacyMembers, members habitat_syntax.SpaceURI, member syntax.DID,
) (bool, error) {
	record, err := m.spaces.GetRecord(
		ctx,
		legacyMembers,
		member,
		legacyAcceptanceCollection,
		"self",
	)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get legacy acceptance: %w", err)
	}
	var acceptance legacyTimestamped
	if err := decodeLegacy(record, legacyAcceptanceCollection, &acceptance); err != nil {
		return false, err
	}
	value, err := spaces.MarshalRecord(atgrp_api.OrgAtgrpConfirmation{
		CreatedAt: m.datetime(acceptance.UpdatedAt),
	})
	if err != nil {
		return false, err
	}
	if _, err := m.spaces.ApplyWrites(ctx, members, member, []spaces.Write{{
		Action: spaces.WriteCreate, Collection: ConfirmationCollection, Rkey: "self", Value: value,
	}}); err != nil {
		return false, fmt.Errorf("write confirmation for %s: %w", member, err)
	}
	return true, nil
}

// convertSpaces gives each of the group's spaces whose legacy access record
// names roles an org.atgrp policy granting those roles read and write, as the
// legacy access record did, and lists it in the members space's index. Spaces
// shared through relations (docs and comments, with no access roles) keep
// their relationspace policy.
func (m *LegacyMigrator) convertSpaces(
	ctx context.Context,
	store *Store,
	group syntax.DID,
	ids map[string]string,
	roles map[string]atgrp_api.OrgAtgrpRole,
) ([]habitat_syntax.SpaceURI, error) {
	var rows []struct {
		Type string
		Skey string
	}
	if err := m.db.WithContext(ctx).Table("spaces").Select("type", "skey").
		Where("owner = ?", group).Order("type, skey").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list group spaces: %w", err)
	}
	var converted []habitat_syntax.SpaceURI
	for _, row := range rows {
		spaceType := syntax.NSID(row.Type)
		if spaceType == legacyAboutSpaceType || spaceType == legacyMembersSpaceType ||
			habitat_syntax.IsAtgrpConfigurationSpaceType(spaceType) {
			continue
		}
		uri := habitat_syntax.ConstructSpaceURI(group, spaceType, habitat_syntax.SpaceKey(row.Skey))
		record, err := m.spaces.GetRecord(ctx, uri, group, legacyAccessCollection, "self")
		if errors.Is(err, spaces.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get access for %s: %w", uri, err)
		}
		var access legacyAccess
		if err := decodeLegacy(record, legacyAccessCollection, &access); err != nil {
			return nil, err
		}
		var grants []spaces.AtgrpGrant
		for _, legacy := range access.Roles {
			id, ok := ids[legacy]
			if !ok || slices.ContainsFunc(grants, func(g spaces.AtgrpGrant) bool {
				return g.Role == id
			}) {
				continue
			}
			if _, ok := roles[id]; ok {
				grants = append(grants, spaces.AtgrpGrant{Role: id, Read: true, Write: true})
			}
		}
		if len(grants) == 0 {
			continue
		}
		slices.SortFunc(grants, func(a, b spaces.AtgrpGrant) int {
			return strings.Compare(a.Role, b.Role)
		})
		if err := store.applySpacePolicy(ctx, uri, spaces.Policy{
			Type: spaces.PolicyAtgrp, Grants: grants,
		}); err != nil {
			return nil, fmt.Errorf("set group policy on %s: %w", uri, err)
		}
		converted = append(converted, uri)
	}
	return converted, nil
}

// convertInvites writes an org.atgrp.invite into the inbox of everyone with a
// pending legacy invite to the group. An inbox this host would hold is
// created if it doesn't exist yet; one on another host gets the invite
// through the remote-space path. Invites never carry roles: the invitee is
// admitted with the group's default roles.
func (m *LegacyMigrator) convertInvites(
	ctx context.Context, group syntax.DID, members []migratedMember,
) (int, error) {
	var rows []struct {
		Invitee   string
		CreatedAt time.Time
	}
	if err := m.db.WithContext(ctx).Table("invite_rows").Select("invitee", "created_at").
		Where("org_id = ?", group).Order("invitee").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("list legacy invites: %w", err)
	}
	count := 0
	for _, row := range rows {
		invitee, err := syntax.ParseDID(row.Invitee)
		if err != nil || invitee == group ||
			slices.ContainsFunc(members, func(m migratedMember) bool {
				return m.did == invitee
			}) {
			continue
		}
		createdAt := row.CreatedAt
		if createdAt.IsZero() {
			createdAt = m.now()
		}
		value, err := spaces.MarshalRecord(atgrp_api.OrgAtgrpInvite{
			CreatedAt: createdAt.UTC().Format(time.RFC3339),
		})
		if err != nil {
			return 0, err
		}
		if err := m.writeInvite(ctx, group, invitee, value); err != nil {
			return 0, fmt.Errorf("invite %s: %w", invitee, err)
		}
		count++
	}
	return count, nil
}

func (m *LegacyMigrator) writeInvite(
	ctx context.Context, group, invitee syntax.DID, value spaces.MarshaledRecord,
) error {
	inbox := InboxSpace(invitee)
	write := []spaces.Write{{
		Action: spaces.WriteCreate, Collection: InviteCollection,
		Rkey: syntax.RecordKey(syntax.NewTIDNow(0).String()), Value: value,
	}}
	remote, err := m.spaces.HostedElsewhere(ctx, inbox)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		if _, err := m.spaces.CreateSpace(ctx, invitee, InboxSpaceType, "self", spaces.Policy{
			Type: spaces.PolicyMemberSpace, PublicWrite: true,
		}); err != nil {
			return fmt.Errorf("create inbox: %w", err)
		}
		remote = false
	} else if err != nil {
		return err
	}
	if remote {
		_, err = m.spaces.ApplyRemoteWrites(ctx, inbox, group, write)
	} else {
		_, err = m.spaces.ApplyWrites(ctx, inbox, group, write)
	}
	return err
}

// addRelations grants, for every spaceRelation naming the legacy members space
// as its subject, the same role to the new members space's holders. The
// legacy relation stays until the legacy spaces are removed.
func (m *LegacyMigrator) addRelations(
	ctx context.Context, legacyMembers, members habitat_syntax.SpaceURI,
) (int, error) {
	var rows []struct {
		SpaceOwner string
		SpaceType  string
		SpaceSkey  string
		Repo       string
		ValueJSON  []byte `gorm:"column:value_json"`
	}
	if err := m.db.WithContext(ctx).Table("space_records").
		Select("space_owner", "space_type", "space_skey", "repo", "value_json").
		Where("collection = ?", habitat_syntax.SpaceRelationCollection).
		Order("space_owner, space_type, space_skey, rkey").
		Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("list space relations: %w", err)
	}
	count := 0
	for _, row := range rows {
		object := habitat_syntax.ConstructSpaceURI(
			syntax.DID(row.SpaceOwner), syntax.NSID(row.SpaceType),
			habitat_syntax.SpaceKey(row.SpaceSkey),
		)
		if row.Repo != row.SpaceOwner {
			continue
		}
		var relation struct {
			Subject     string `json:"subject"`
			SubjectRole string `json:"subjectRole"`
			Relation    string `json:"relation"`
		}
		if err := json.Unmarshal(row.ValueJSON, &relation); err != nil {
			continue
		}
		subject, err := habitat_syntax.ParseSpaceURI(relation.Subject)
		if err != nil || subject.Canonical() != legacyMembers.Canonical() {
			continue
		}
		if _, err := m.relations.SetSpaceRoleRelation(
			ctx, members, habitat_syntax.SpaceRole(relation.SubjectRole),
			object, habitat_syntax.SpaceRole(relation.Relation),
		); err != nil {
			return 0, fmt.Errorf("relate %s to %s: %w", object, members, err)
		}
		count++
	}
	return count, nil
}

// convertRoles turns legacy roles and their action bindings into org.atgrp
// roles. ids maps legacy keys to role IDs.
func convertRoles(
	roles map[string]legacyRole, permissions legacyPermissions, ids map[string]string,
) map[string]atgrp_api.OrgAtgrpRole {
	actions := map[string]map[string]bool{}
	for _, binding := range permissions.Bindings {
		for _, role := range binding.Roles {
			if actions[role] == nil {
				actions[role] = map[string]bool{}
			}
			actions[role][binding.Action] = true
		}
	}
	assignable := map[string][]string{}
	for _, binding := range permissions.Assignable {
		assignable[binding.Role] = append(assignable[binding.Role], binding.Roles...)
	}
	out := make(map[string]atgrp_api.OrgAtgrpRole, len(roles))
	for key, legacy := range roles {
		id := ids[key]
		role := atgrp_api.OrgAtgrpRole{
			DisplayName: truncateGraphemes(strings.TrimSpace(legacy.Name), 64),
			Description: legacy.Description,
			Default:     id == MemberRole,
			Permissions: rolePermissions(actions[key]),
		}
		if role.DisplayName == "" {
			role.DisplayName = id
		}
		if actions[key][legacyActionCommunityConfigure] {
			// A role that could rewrite the permissions record could grant
			// itself anything, including every assignment.
			role.CanAssign = []string{wildcard}
		} else {
			for _, legacy := range assignable[key] {
				if id, ok := ids[legacy]; ok && !slices.Contains(role.CanAssign, id) {
					role.CanAssign = append(role.CanAssign, id)
				}
			}
			slices.Sort(role.CanAssign)
		}
		out[id] = role
	}
	return out
}

// rolePermissions maps legacy actions to org.atgrp permissions. A role bound
// to every action gets the permissions of a new group's admin role.
func rolePermissions(actions map[string]bool) []string {
	if len(actions) == 0 {
		return nil
	}
	if !slices.ContainsFunc(legacyActions, func(a string) bool { return !actions[a] }) {
		return adminPermissions()
	}
	var out []string
	if actions[legacyActionCommunityConfigure] {
		out = append(out, "include:org.atgrp.authManageAdmin")
	} else if actions[legacyActionInvite] || actions[legacyActionEject] ||
		actions[legacyActionRoleAssign] {
		out = append(out, "include:org.atgrp.authManageMembers")
	}
	var manage []string
	for _, pair := range [][2]string{
		{legacyActionSpaceCreate, "create"},
		{legacyActionSpaceConfigure, "update"},
		{legacyActionSpaceDelete, "delete"},
	} {
		if actions[pair[0]] {
			manage = append(manage, "manage="+pair[1])
		}
	}
	if len(manage) > 0 {
		out = append(out, "space:*?action=read&"+strings.Join(manage, "&"))
	}
	var methods []string
	if actions[legacyActionCommunityConfigure] {
		methods = append(methods, ConfigureMethods...)
	}
	if actions[legacyActionMcpConfigure] {
		methods = append(methods, MCPConfigureMethods...)
	}
	if len(methods) > 0 {
		out = append(out, RPCPermission(methods...))
	}
	return out
}

// roleIDs maps each legacy role key to a valid org.atgrp role ID: lowercase
// letters and hyphens, at least 3 characters. Valid keys are kept; others get
// the closest free ID.
func roleIDs(keys []string) map[string]string {
	slices.Sort(keys)
	ids := make(map[string]string, len(keys))
	taken := map[string]bool{}
	for _, key := range keys {
		if ValidRoleID(key) {
			ids[key] = key
			taken[key] = true
		}
	}
	for _, key := range keys {
		if _, ok := ids[key]; ok {
			continue
		}
		base := sanitizeRoleID(key)
		id := base
		for n := 0; taken[id]; n++ {
			id = base + "-" + letters(n)
		}
		ids[key] = id
		taken[id] = true
	}
	return ids
}

// letters spells n in base 26 with the letters a to z.
func letters(n int) string {
	out := string(rune('a' + n%26))
	for n /= 26; n > 0; n /= 26 {
		n--
		out = string(rune('a'+n%26)) + out
	}
	return out
}

var digitNames = []string{
	"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine",
}

func sanitizeRoleID(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteString("-" + digitNames[r-'0'] + "-")
		default:
			b.WriteRune('-')
		}
	}
	id := strings.Trim(b.String(), "-")
	for strings.Contains(id, "--") {
		id = strings.ReplaceAll(id, "--", "-")
	}
	if len(id) > 500 {
		id = strings.Trim(id[:500], "-")
	}
	if len(id) < 3 {
		id = strings.Trim("role-"+id, "-")
	}
	return id
}
