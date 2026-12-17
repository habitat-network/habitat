package access

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// insertBatch caps the rows of one INSERT.
const insertBatch = 500

// GroupRoles resolves who holds which roles in an Atmosphere Group. It reads
// through the transaction it was built for: atgrp.Store.WithTx(tx) is one.
type GroupRoles interface {
	// MemberRoles returns the roles member holds in group.
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error)
	// Members returns everyone group holds a membership for.
	Members(ctx context.Context, group syntax.DID) ([]syntax.DID, error)
}

// Projector keeps the access tables in step with the policies, member lists,
// relation records and group memberships they are derived from. It listens
// synchronously, so it writes inside the transaction of each change, and a
// failure to write fails the change.
type Projector struct {
	spaces   *spaces.Store
	registry *spacepolicy.Registry
	groups   func(tx *gorm.DB) GroupRoles
	events   *spaceevents.Dispatcher
}

// NewProjector returns a projector reading spaces and their policies from
// spaces and registry and group roles from groups, and announcing on events
// each space whose grants it changes.
func NewProjector(
	spaces *spaces.Store,
	registry *spacepolicy.Registry,
	groups func(tx *gorm.DB) GroupRoles,
	events *spaceevents.Dispatcher,
) *Projector {
	return &Projector{spaces: spaces, registry: registry, groups: groups, events: events}
}

// Listen registers the projector's synchronous listeners on its dispatcher,
// on the changes that can alter access: a space created, its policy (or member
// list) changed, the space deleted, and records written to the authority's
// relation, membership and role collections. Call it once the database has
// the access tables, and before any change is served.
func (p *Projector) Listen() {
	events := p.events
	events.SpaceCreated.Sync(
		func(ctx context.Context, tx *gorm.DB, e spaceevents.SpaceCreated) error {
			return p.syncSpace(ctx, tx, e.Space)
		},
	)
	events.PolicyChanged.Sync(
		func(ctx context.Context, tx *gorm.DB, e spaceevents.PolicyChanged) error {
			return p.syncSpace(ctx, tx, e.Space)
		})
	events.SpaceDeleted.Sync(
		func(ctx context.Context, tx *gorm.DB, e spaceevents.SpaceDeleted) error {
			return p.deleteSpace(ctx, tx, e.Space)
		},
	)
	events.RecordsWritten.Sync(p.recordsWritten)
}

// recordsWritten re-projects what a write to the space's authority's repo
// may have changed. A record anywhere else grants nothing, so it is ignored.
func (p *Projector) recordsWritten(
	ctx context.Context,
	tx *gorm.DB,
	e spaceevents.RecordsWritten,
) error {
	group := e.Repo
	if group != e.Space.SpaceAuthority() {
		return nil
	}
	// Memberships and roles count only in the group's members space.
	groupRecords := e.Space == atgrp.MembersSpace(group)
	relations, roles := false, false
	var members []syntax.DID
	for _, r := range e.Records {
		switch r.Collection {
		case habitat_syntax.UserRelationCollection, habitat_syntax.SpaceRelationCollection:
			relations = true
		case atgrp.RoleCollection:
			roles = roles || groupRecords
		case atgrp.MembershipCollection:
			if member, err := syntax.ParseDID(r.Rkey.String()); groupRecords && err == nil {
				members = append(members, member)
			}
		}
	}
	if relations {
		if err := p.syncSpace(ctx, tx, e.Space); err != nil {
			return err
		}
	}
	if roles {
		// Who holds a role depends on the role's record existing, so every
		// member's roles may have changed.
		return p.syncGroup(ctx, tx, group)
	}
	for _, member := range members {
		if err := p.syncMember(ctx, tx, group, member); err != nil {
			return err
		}
	}
	return nil
}

// syncSpace brings space's grant rows and write blocks in line with its
// policy, and announces AccessChanged if they changed.
func (p *Projector) syncSpace(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) error {
	changed, err := p.replace(ctx, tx, space)
	if err != nil || !changed {
		return err
	}
	return p.events.AccessChanged.Emit(ctx, tx, spaceevents.AccessChanged{Space: space})
}

// replace brings space's rows in line with its policy, and reports whether
// they changed.
func (p *Projector) replace(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) (bool, error) {
	// Everything after the lock reads what the last projection committed.
	if err := lockSpace(tx, space); err != nil {
		return false, err
	}
	want, err := p.project(ctx, tx, space)
	if err != nil {
		return false, err
	}
	var have projection
	if err := tx.Scopes(habitat_syntax.InSpace(space)).Find(&have.grants).Error; err != nil {
		return false, fmt.Errorf("load grants: %w", err)
	}
	if err := tx.Scopes(habitat_syntax.InSpace(space)).Find(&have.blocks).Error; err != nil {
		return false, fmt.Errorf("load write blocks: %w", err)
	}
	if want.equal(have) {
		return false, nil
	}
	if err := clearSpace(tx, space); err != nil {
		return false, err
	}
	return true, want.insert(tx)
}

// lockSpace serializes projections of space until tx ends. Member writes, for
// one, take no lock of their own, so two transactions could otherwise each
// replace the space's rows from what they saw before the other committed. It
// is a no-op outside Postgres, where SQLite serializes whole transactions.
func lockSpace(tx *gorm.DB, space habitat_syntax.SpaceURI) error {
	if tx.Name() != "postgres" {
		return nil
	}
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('space_grants'), hashtext(?))`,
		string(space)).Error; err != nil {
		return fmt.Errorf("lock space grants: %w", err)
	}
	return nil
}

// deleteSpace removes a deleted space's rows. Rows on other spaces that name
// it as a subject stay: the records that produced them still exist, and they
// reach nobody while the space has no rows of its own.
func (p *Projector) deleteSpace(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) error {
	if err := clearSpace(tx, space); err != nil {
		return err
	}
	return p.events.AccessChanged.Emit(ctx, tx, spaceevents.AccessChanged{Space: space})
}

func clearSpace(tx *gorm.DB, space habitat_syntax.SpaceURI) error {
	if err := tx.Scopes(habitat_syntax.InSpace(space)).Delete(&spaceGrant{}).Error; err != nil {
		return fmt.Errorf("delete grants: %w", err)
	}
	if err := tx.Scopes(habitat_syntax.InSpace(space)).
		Delete(&spaceWriteBlock{}).
		Error; err != nil {
		return fmt.Errorf("delete write blocks: %w", err)
	}
	return nil
}

// projection is the rows one space should have.
type projection struct {
	grants []spaceGrant
	blocks []spaceWriteBlock
}

// equal reports whether p and o hold the same rows, in any order.
func (p projection) equal(o projection) bool {
	return sameRows(p.grants, o.grants) && sameRows(p.blocks, o.blocks)
}

func sameRows[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[T]bool, len(a))
	for _, row := range a {
		set[row] = true
	}
	for _, row := range b {
		if !set[row] {
			return false
		}
	}
	return true
}

func (p projection) insert(tx *gorm.DB) error {
	if len(p.grants) > 0 {
		if err := tx.CreateInBatches(p.grants, insertBatch).Error; err != nil {
			return fmt.Errorf("insert grants: %w", err)
		}
	}
	if len(p.blocks) > 0 {
		if err := tx.CreateInBatches(p.blocks, insertBatch).Error; err != nil {
			return fmt.Errorf("insert write blocks: %w", err)
		}
	}
	return nil
}

// project returns the rows space should have: the authority's, and those of
// its policy's grants. A space that no longer exists should have none, and a
// policy this host can't parse grants nothing beyond the authority.
func (p *Projector) project(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) (projection, error) {
	raw, err := p.spaces.WithTx(tx).GetRawSpacePolicy(ctx, space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return projection{}, nil
	} else if err != nil {
		return projection{}, fmt.Errorf("get policy: %w", err)
	}
	ref := habitat_syntax.ToModel(space)
	rows := newRows(ref)
	rows.grant(allAccess, SubjectUser, string(space.SpaceAuthority()), "", "", "")
	cfg, err := p.registry.WithTx(tx).Parse(raw)
	if errors.Is(err, spacepolicy.ErrInvalidPolicy) ||
		errors.Is(err, spacepolicy.ErrUnsupportedPolicy) {
		return rows.projection(), nil
	} else if err != nil {
		return projection{}, fmt.Errorf("parse policy: %w", err)
	}
	grants, err := cfg.Grants(ctx, space)
	if err != nil {
		return projection{}, fmt.Errorf("list grants: %w", err)
	}
	for _, g := range grants {
		rows.add(g)
	}
	return rows.projection(), nil
}

// rows collects one space's rows without duplicates.
type rows struct {
	space  habitat_syntax.SpaceRefModel
	grants map[spaceGrant]bool
	blocks map[spaceWriteBlock]bool
}

func newRows(space habitat_syntax.SpaceRefModel) *rows {
	return &rows{
		space: space, grants: map[spaceGrant]bool{}, blocks: map[spaceWriteBlock]bool{},
	}
}

func (r *rows) grant(access string, kind SubjectKind, subject, typ, skey, detail string) {
	r.grants[spaceGrant{
		Space: r.space, Access: access, SubjectKind: kind, Subject: subject,
		SubjectType: typ, SubjectSkey: skey, Detail: detail,
	}] = true
}

// add adds a policy grant's rows: one per access it grants, and a write
// block for each account a public write grant spares.
func (r *rows) add(g spacepolicy.Grant) {
	var kind SubjectKind
	var subject, typ, skey, detail string
	switch s := g.Subject.(type) {
	case spacepolicy.UserSubject:
		kind, subject = SubjectUser, string(s.DID)
	case spacepolicy.PublicSubject:
		kind = SubjectPublic
	case spacepolicy.RoleSubject:
		kind, subject, detail = SubjectRole, string(s.Group), s.Role
	case spacepolicy.SpaceSubject:
		kind, detail = SubjectSpace, string(s.Access)
		subject = string(s.Space.SpaceAuthority())
		typ, skey = string(s.Space.SpaceType()), string(s.Space.SpaceKey())
	default:
		return
	}
	writes := false
	for _, a := range g.Access {
		r.grant(string(a), kind, subject, typ, skey, detail)
		writes = writes || slices.Contains(habitat_syntax.WriteAccess, a)
	}
	if kind == SubjectPublic && writes {
		for _, did := range g.Except {
			r.blocks[spaceWriteBlock{Space: r.space, Did: did}] = true
		}
	}
}

func (r *rows) projection() projection {
	var p projection
	for g := range r.grants {
		p.grants = append(p.grants, g)
	}
	for b := range r.blocks {
		p.blocks = append(p.blocks, b)
	}
	return p
}

// syncGroup re-projects the roles of everyone who holds or held one in group.
func (p *Projector) syncGroup(ctx context.Context, tx *gorm.DB, group syntax.DID) error {
	members, err := p.groups(tx).Members(ctx, group)
	if err != nil {
		return fmt.Errorf("list group members: %w", err)
	}
	var held []syntax.DID
	if err := tx.Model(&roleAssignee{}).Where("group_did = ?", group).
		Distinct().Pluck("member", &held).Error; err != nil {
		return fmt.Errorf("load role assignees: %w", err)
	}
	for _, member := range held {
		if !slices.Contains(members, member) {
			members = append(members, member)
		}
	}
	for _, member := range members {
		if err := p.syncMember(ctx, tx, group, member); err != nil {
			return err
		}
	}
	return nil
}

// syncMember brings member's rows in role_assignees for group in line with
// the roles they hold. Nothing is announced: no space's grants change, and
// nothing downstream keeps roles expanded.
func (p *Projector) syncMember(ctx context.Context, tx *gorm.DB, group, member syntax.DID) error {
	held, err := p.groups(tx).MemberRoles(ctx, group, member)
	if errors.Is(err, atgrp.ErrInvalidRecord) {
		// A membership or role record that doesn't validate grants nothing.
		held = nil
	} else if err != nil {
		return fmt.Errorf("get member roles: %w", err)
	}
	want := make([]roleAssignee, 0, len(held))
	for _, role := range held {
		want = append(want, roleAssignee{GroupDid: group, Role: string(role), Member: member})
	}
	var have []roleAssignee
	if err := tx.Where("group_did = ? AND member = ?", group, member).
		Find(&have).
		Error; err != nil {
		return fmt.Errorf("load member roles: %w", err)
	}
	if sameRows(want, have) {
		return nil
	}
	if err := tx.Where("group_did = ? AND member = ?", group, member).
		Delete(&roleAssignee{}).Error; err != nil {
		return fmt.Errorf("delete member roles: %w", err)
	}
	if len(want) == 0 {
		return nil
	}
	if err := tx.Create(&want).Error; err != nil {
		return fmt.Errorf("insert member roles: %w", err)
	}
	return nil
}

// ProjectAll rebuilds the access tables from current state, inside tx. It
// brings each space's rows in line under the same lock as a live change, then
// drops rows left by spaces and groups that no longer exist, so it is safe to
// run beside traffic. It announces nothing: whatever is derived from access
// is rebuilt on its own.
func (p *Projector) ProjectAll(ctx context.Context, tx *gorm.DB) error {
	spaceURIs, err := p.spaces.WithTx(tx).AllSpaces(ctx)
	if err != nil {
		return err
	}
	for _, space := range spaceURIs {
		if _, err := p.replace(ctx, tx, space); err != nil {
			return fmt.Errorf("project %s: %w", space, err)
		}
		if space.SpaceType() != habitat_syntax.AtgrpMembersSpaceType {
			continue
		}
		if err := p.syncGroup(ctx, tx, space.SpaceAuthority()); err != nil {
			return fmt.Errorf("project group %s: %w", space.SpaceAuthority(), err)
		}
	}
	return dropOrphans(tx)
}

// spaceExists matches rows whose space is still in the spaces table.
const spaceExists = `EXISTS (SELECT 1 FROM spaces s WHERE s.owner = space_owner
	AND s.type = space_type AND s.skey = space_skey)`

// dropOrphans deletes the rows of spaces that are gone, and the role
// assignees of groups whose members space is gone.
func dropOrphans(tx *gorm.DB) error {
	for _, model := range []any{&spaceGrant{}, &spaceWriteBlock{}} {
		if err := tx.Where("NOT " + spaceExists).Delete(model).Error; err != nil {
			return fmt.Errorf("drop orphaned rows: %w", err)
		}
	}
	if err := tx.Where(`NOT EXISTS (SELECT 1 FROM spaces s WHERE s.owner = group_did
		AND s.type = ? AND s.skey = ?)`, habitat_syntax.AtgrpMembersSpaceType, "self").
		Delete(&roleAssignee{}).Error; err != nil {
		return fmt.Errorf("drop orphaned role assignees: %w", err)
	}
	return nil
}
