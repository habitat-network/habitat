package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrInvalidCursor is returned by [Discovery.List] for a cursor it did not
// make.
var ErrInvalidCursor = errors.New("bridge: invalid cursor")

// ListFilter narrows the bridged spaces listed. A zero field matches every
// space.
type ListFilter struct {
	Connection ConnectionID
	SpaceType  syntax.NSID
}

// ReadableSpace is a bridged space with the source of its connection.
type ReadableSpace struct {
	Space  Space
	Source string
}

// RoleSource answers a member's roles in a group. atgrp.Store implements it.
type RoleSource interface {
	// MemberRoles returns the roles member holds in group, as the
	// org.atgrp.policy reads them.
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error)
	// IsMember reports whether actor is a member of group.
	IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
}

// maxCandidateRoles bounds how many roles [Store.ReadableCandidates] walks,
// one UNION branch each: atgrp lets a member hold at most 100, and the
// connection roles granted to them are normally among those.
const maxCandidateRoles = 200

// ErrTooManyRoles is returned by [Store.ReadableCandidates] for a member
// holding more than 200 roles, which atgrp never allows. Listing would need
// more UNION branches than one statement should carry; refusing is fail
// closed.
var ErrTooManyRoles = errors.New("bridge: member holds too many roles to list spaces")

// ReadableCandidates returns, in space order after after, at most limit
// active bridged spaces of group's unsuspended connections that the ledger
// says member may read: through a member grant, through a role of roles or
// a connection role granted to member, through the space's public read, or
// a managed space, which only its managing app can answer for. It is a
// candidate list, wider than what member reads: a grant from an earlier
// membership, a role member no longer holds, or a member who left are all
// listed. Only the enforcer decides; [Discovery.List] asks it.
//
// It runs three statements: group's connections, the connection roles
// granted to member, then a UNION of sub-selects. Each sub-select walks one
// index in space order from the cursor, bounded on the walked column, and
// stops at limit rows, so none reads every space of the group, and a deep
// page reads no more than the first.
func (s *Store) ReadableCandidates(
	ctx context.Context,
	group, member syntax.DID,
	roles []string,
	f ListFilter,
	after habitat_syntax.SpaceURI,
	limit int,
) ([]ReadableSpace, error) {
	branches, sources, err := s.candidateBranches(ctx, group, member, roles, f, after, limit)
	if err != nil || len(branches) == 0 {
		return nil, err
	}
	var (
		parts []string
		args  []any
	)
	for i, b := range branches {
		// SQLite takes ORDER BY and LIMIT in a compound select's parts only
		// inside a subquery.
		parts = append(parts, fmt.Sprintf("SELECT * FROM (%s) AS b%d", b.sql, i))
		args = append(args, b.args...)
	}
	query := strings.Join(parts, " UNION ") + " ORDER BY space LIMIT ?"
	args = append(args, limit)
	var rows []Space
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list readable candidates: %w", err)
	}
	out := make([]ReadableSpace, len(rows))
	for i, row := range rows {
		out[i] = ReadableSpace{Space: row, Source: sources[row.Connection]}
	}
	return out, nil
}

// candidateBranch is one sub-select of [Store.ReadableCandidates].
type candidateBranch struct {
	sql  string
	args []any
}

// candidateBranches reads group's connections and the connection roles
// granted to member, and returns the sub-selects of
// [Store.ReadableCandidates], with the source of each connection. It
// returns no branches when no connection matches.
func (s *Store) candidateBranches(
	ctx context.Context,
	group, member syntax.DID,
	roles []string,
	f ListFilter,
	after habitat_syntax.SpaceURI,
	limit int,
) ([]candidateBranch, map[ConnectionID]string, error) {
	if limit <= 0 {
		return nil, nil, nil
	}
	db := s.db.WithContext(ctx)
	conns := db.Model(&Connection{}).
		Where(`"group" = ? AND suspended = ?`, group, false)
	if f.Connection != "" {
		conns = conns.Where("id = ?", f.Connection)
	}
	var cs []Connection
	if err := conns.Order("id").Find(&cs).Error; err != nil {
		return nil, nil, fmt.Errorf("list connections: %w", err)
	}
	if len(cs) == 0 {
		return nil, nil, nil
	}
	ids := make([]ConnectionID, len(cs))
	sources := make(map[ConnectionID]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
		sources[c.ID] = c.Source
	}
	// Connection roles granted to member, by any connection of the group:
	// MemberRoles should already hold them, but the ledger is asked too.
	var granted []string
	err := db.Model(&Grant{}).Distinct("bridge_grants.target").
		Joins("JOIN bridge_connections ON bridge_connections.id = bridge_grants.connection").
		Where(`bridge_connections."group" = ? AND bridge_grants.member = ? AND bridge_grants.kind = ?`,
			group, member, GrantKindRole).
		Order("bridge_grants.target").
		Pluck("bridge_grants.target", &granted).Error
	if err != nil {
		return nil, nil, fmt.Errorf("list role grants: %w", err)
	}
	walked := slices.Clone(roles)
	for _, role := range granted {
		if !slices.Contains(walked, role) {
			walked = append(walked, role)
		}
	}
	if len(walked) > maxCandidateRoles {
		return nil, nil, fmt.Errorf("%w: %d", ErrTooManyRoles, len(walked))
	}

	// Every branch keeps only the active, unsuspended spaces of those
	// connections, matching the filter.
	keep := `s.connection IN ? AND s.state = ? AND s.suspended = ?`
	keepArgs := []any{ids, SpaceStateActive, false}
	if f.SpaceType != "" {
		prefix := string(habitat_syntax.ConstructSpaceURI(group, f.SpaceType, "x"))
		prefix = strings.TrimSuffix(prefix, "x")
		keep += ` AND substr(s.space, 1, ?) = ?`
		keepArgs = append(keepArgs, len(prefix), prefix)
	}
	var branches []candidateBranch
	// branch walks the index whose last column is walk, from the cursor.
	branch := func(from, where, walk string, whereArgs ...any) {
		b := candidateBranch{sql: fmt.Sprintf(
			"SELECT s.* FROM %s WHERE %s AND %s > ? AND %s ORDER BY %s LIMIT ?",
			from, where, walk, keep, walk)}
		b.args = append(b.args, whereArgs...)
		b.args = append(b.args, string(after))
		b.args = append(b.args, keepArgs...)
		b.args = append(b.args, limit)
		branches = append(branches, b)
	}
	// 1. Member grants, on bridge_grants_member_target.
	branch(`bridge_grants g JOIN bridge_spaces s ON s.space = g.target`,
		`g.member = ? AND g.kind = ?`, `g.target`, member, GrantKindMember)
	// 2. Each role, on bridge_space_roles_role.
	for _, role := range walked {
		branch(`bridge_space_roles r JOIN bridge_spaces s ON s.space = r.space`,
			`r."group" = ? AND r.role_id = ?`, `r.space`, group, role)
	}
	// 3 and 4. Each connection's public spaces, on bridge_spaces_public, and
	// its managed spaces, on bridge_spaces_policy.
	for _, id := range ids {
		branch(`bridge_spaces s`, `s.connection = ? AND s.public_read = ?`,
			`s.space`, id, true)
		branch(`bridge_spaces s`, `s.connection = ? AND s.policy_kind = ?`,
			`s.space`, id, spaces.PolicyManagedSpace)
	}
	return branches, sources, nil
}

// Discovery lists the bridged spaces a member can read.
type Discovery struct {
	store    *Store
	roles    RoleSource
	enforcer *spacepolicy.Enforcer
}

// NewDiscovery returns a Discovery that finds candidates in store's ledger,
// with member's roles from roles, and keeps only those enforcer lets member
// read. enforcer must carry the bridge gate ([NewGate]), as pear's does.
func NewDiscovery(store *Store, roles RoleSource, enforcer *spacepolicy.Enforcer) *Discovery {
	return &Discovery{store: store, roles: roles, enforcer: enforcer}
}

// checkedPerPage is how many candidates, as a multiple of the page size,
// [Discovery.List] checks before it returns a short page.
const checkedPerPage = 3

// List returns a page of at most limit of group's bridged spaces that member
// may read, in space order, after cursor ("" for the first page), and the
// cursor of the next page ("" when there is none).
//
// Every space returned passed allow (the caller's token scope) and
// [spacepolicy.Enforcer.Authorize] for member, with the bridge gate, in this
// call: the ledger only proposes candidates. A page checks at most three
// times limit candidates, so it may hold fewer than limit spaces, or none,
// while a cursor is still returned.
//
// A group's own account is not a member here: it is every space's
// authority. Someone who is not a member of group gets [ErrNotMember].
func (d *Discovery) List(
	ctx context.Context,
	group, member syntax.DID,
	f ListFilter,
	allow func(context.Context, habitat_syntax.SpaceURI) (bool, error),
	cursor string,
	limit int,
) ([]ReadableSpace, string, error) {
	if allow == nil {
		return nil, "", errors.New("bridge: discovery needs an allow function")
	}
	if limit <= 0 {
		return nil, "", fmt.Errorf("bridge: invalid limit %d", limit)
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	if member == group {
		return nil, "", ErrNotMember
	}
	ok, err := d.roles.IsMember(ctx, group, member)
	if err != nil {
		return nil, "", fmt.Errorf("check membership: %w", err)
	}
	if !ok {
		return nil, "", ErrNotMember
	}
	held, err := d.roles.MemberRoles(ctx, group, member)
	if err != nil {
		return nil, "", fmt.Errorf("get member roles: %w", err)
	}
	roles := make([]string, len(held))
	for i, r := range held {
		roles[i] = string(r)
	}

	kept := []ReadableSpace{}
	checked := 0
	for {
		candidates, err := d.store.ReadableCandidates(ctx, group, member, roles, f, after, limit)
		if err != nil {
			return nil, "", err
		}
		for _, c := range candidates {
			checked++
			after = c.Space.Space
			readable, err := d.readable(ctx, member, c.Space.Space, allow)
			if err != nil {
				return nil, "", err
			}
			if readable {
				kept = append(kept, c)
			}
			if len(kept) == limit || checked >= checkedPerPage*limit {
				return kept, encodeCursor(after), nil
			}
		}
		if len(candidates) < limit {
			return kept, "", nil
		}
	}
}

// readable reports whether allow and the enforcer both let member read space.
// A space that is gone is not readable.
func (d *Discovery) readable(
	ctx context.Context,
	member syntax.DID,
	space habitat_syntax.SpaceURI,
	allow func(context.Context, habitat_syntax.SpaceURI) (bool, error),
) (bool, error) {
	allowed, err := allow(ctx, space)
	if err != nil || !allowed {
		return false, err
	}
	decision, err := d.enforcer.Authorize(ctx, spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: member}, Action: spacepolicy.ActionRead,
	})
	if errors.Is(err, spaces.ErrSpaceNotFound) || errors.Is(err, spacepolicy.ErrSpaceDeleted) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("authorize %s: %w", space, err)
	}
	return decision.Allowed, nil
}

func encodeCursor(after habitat_syntax.SpaceURI) string {
	return base64.RawURLEncoding.EncodeToString([]byte(after))
}

func decodeCursor(cursor string) (habitat_syntax.SpaceURI, error) {
	if cursor == "" {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidCursor, err)
	}
	uri, err := habitat_syntax.ParseSpaceURI(string(raw))
	if err != nil || string(uri) != string(raw) {
		return "", fmt.Errorf("%w: not a space URI", ErrInvalidCursor)
	}
	return uri, nil
}
