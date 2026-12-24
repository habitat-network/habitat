package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// maxDepth is how many space relations a walk follows from where it starts,
// spliced into each statement. It bounds the walks over chains and cycles of
// spaces granting to each other.
const maxDepth = "25"

// RoleRef names a role in an Atmosphere Group.
type RoleRef struct {
	Group syntax.DID
	Role  string
}

// Audience is who can read a space: anyone, these users, and whoever holds
// these roles. Roles are left for the reader to resolve.
type Audience struct {
	Public bool
	Users  []syntax.DID
	Roles  []RoleRef
}

// Queries answers who may do what on which space from the access tables, each
// question with one SQL statement.
type Queries struct {
	db *gorm.DB
}

// NewQueries returns queries over db.
func NewQueries(db *gorm.DB) *Queries {
	return &Queries{db: db}
}

// WithTx returns queries that read through tx, so they see its uncommitted
// rows. A nil tx returns q.
func (q *Queries) WithTx(tx *gorm.DB) *Queries {
	if tx == nil {
		return q
	}
	return &Queries{db: tx}
}

// The statements share these fragments. Two walks follow space relations:
//
//   - backward, from a (space, access) node toward its subjects: a space row
//     at node (S, a) leads to (its subject space, its detail);
//   - forward, from what a user holds outward: a space row whose subject is
//     node (T, a)'s space leads to (its space, its access), where its detail
//     is a, or anything when a is the authority's "*".
//
// A row is at node (S, a) when its space is S and its access is a or "*".
// Both walks carry their depth, so UNION leaves a cycle at maxDepth.
const (
	// accessNames lists the vocabulary, so a walk can start at several
	// accesses at once.
	accessNames = `(SELECT 'read' AS access UNION ALL SELECT 'create' UNION ALL
		SELECT 'update' UNION ALL SELECT 'delete' UNION ALL SELECT 'manage:update' UNION ALL
		SELECT 'manage:delete')`

	// backwardNodes is the backward walk from @owner/@type/@skey at each of
	// @accesses.
	backwardNodes = `nodes(s_owner, s_type, s_skey, access, depth) AS (
		SELECT CAST(@owner AS TEXT), CAST(@type AS TEXT), CAST(@skey AS TEXT), v.access, 0
		FROM ` + accessNames + ` v WHERE v.access IN @accesses
		UNION
		SELECT g.subject, g.subject_type, g.subject_skey, g.detail, n.depth + 1
		FROM nodes n JOIN space_grants g ON g.space_owner = n.s_owner
			AND g.space_type = n.s_type AND g.space_skey = n.s_skey
			AND g.access = n.access AND g.subject_kind = 'space'
		WHERE n.depth < ` + maxDepth + `
	)`

	// atNode joins space_grants g to the rows at node n.
	atNode = `space_grants g ON g.space_owner = n.s_owner AND g.space_type = n.s_type
		AND g.space_skey = n.s_skey AND (g.access = n.access OR g.access = '*')`

	// userHolds matches row g when it reaches @user: their own row, a public
	// row (a write one only if they aren't spared from it), or a role they hold.
	userHolds = `((g.subject_kind = 'user' AND g.subject = @user)
		OR (g.subject_kind = 'public' AND (g.access = 'read' OR NOT EXISTS (
			SELECT 1 FROM space_write_blocks b WHERE b.space_owner = g.space_owner
				AND b.space_type = g.space_type AND b.space_skey = g.space_skey
				AND b.did = @user)))
		OR (g.subject_kind = 'role' AND EXISTS (
			SELECT 1 FROM role_assignees r WHERE r.group_did = g.subject
				AND r.role = g.detail AND r.member = @user)))`

	// isStart matches the walk's starting space.
	isStart = `(s_owner = @owner AND s_type = @type AND s_skey = @skey)`
)

const (
	// checkSQL walks backward from the space at the asked accesses and asks
	// whether the user matches a row at any node.
	checkSQL = `WITH RECURSIVE ` + backwardNodes + `
		SELECT COUNT(*) FROM (SELECT 1 FROM nodes n JOIN ` + atNode + `
			WHERE ` + userHolds + ` LIMIT 1) found`

	// checkSpaceSQL walks backward from the space and asks whether the subject
	// space at its access is one of the nodes.
	checkSpaceSQL = `WITH RECURSIVE ` + backwardNodes + `
		SELECT COUNT(*) FROM nodes WHERE s_owner = @subjectOwner
			AND s_type = @subjectType AND s_skey = @subjectSkey AND access = @subjectAccess`

	// listSpacesSQL walks forward from every row reaching the user and keeps
	// the spaces reached at the asked access, or at the authority's "*".
	listSpacesSQL = `WITH RECURSIVE held(s_owner, s_type, s_skey, access, depth) AS (
		SELECT g.space_owner, g.space_type, g.space_skey, g.access, 0
		FROM space_grants g WHERE ` + userHolds + `
		UNION
		SELECT g.space_owner, g.space_type, g.space_skey, g.access, h.depth + 1
		FROM held h JOIN space_grants g ON g.subject_kind = 'space'
			AND g.subject = h.s_owner AND g.subject_type = h.s_type
			AND g.subject_skey = h.s_skey AND (g.detail = h.access OR h.access = '*')
		WHERE h.depth < ` + maxDepth + `
	)
	SELECT DISTINCT s_owner, s_type, s_skey FROM held
	WHERE (access = @access OR access = '*')
		AND (CAST(@spaceType AS TEXT) = '' OR s_type = @spaceType)
	ORDER BY s_owner, s_type, s_skey`

	// listSubjectsSQL walks backward from the space and collects the users of
	// the rows at each node, with role rows expanded to their assignees.
	listSubjectsSQL = `WITH RECURSIVE ` + backwardNodes + `
		SELECT g.subject AS did FROM nodes n JOIN ` + atNode + ` WHERE g.subject_kind = 'user'
		UNION
		SELECT r.member FROM nodes n JOIN ` + atNode + `
			JOIN role_assignees r ON r.group_did = g.subject AND r.role = g.detail
			WHERE g.subject_kind = 'role'
		ORDER BY 1`

	// listRolesSQL walks backward from the space and collects the roles of the
	// rows at each node.
	listRolesSQL = `WITH RECURSIVE ` + backwardNodes + `
		SELECT DISTINCT g.subject AS "group", g.detail AS role
		FROM nodes n JOIN ` + atNode + ` WHERE g.subject_kind = 'role' ORDER BY 1, 2`

	// downstreamSQL walks forward from the space at every access and keeps
	// every space reached but the start.
	downstreamSQL = `WITH RECURSIVE down(s_owner, s_type, s_skey, depth) AS (
		SELECT CAST(@owner AS TEXT), CAST(@type AS TEXT), CAST(@skey AS TEXT), 0
		UNION
		SELECT g.space_owner, g.space_type, g.space_skey, d.depth + 1
		FROM down d JOIN space_grants g ON g.subject_kind = 'space'
			AND g.subject = d.s_owner AND g.subject_type = d.s_type
			AND g.subject_skey = d.s_skey
		WHERE d.depth < ` + maxDepth + `
	)
	SELECT DISTINCT s_owner, s_type, s_skey FROM down WHERE NOT ` + isStart + `
	ORDER BY s_owner, s_type, s_skey`

	// inheritingSQL walks forward from the space at the asked access and keeps
	// the spaces reached at that same access, but the start.
	inheritingSQL = `WITH RECURSIVE inh(s_owner, s_type, s_skey, access, depth) AS (
		SELECT CAST(@owner AS TEXT), CAST(@type AS TEXT), CAST(@skey AS TEXT),
			CAST(@access AS TEXT), 0
		UNION
		SELECT g.space_owner, g.space_type, g.space_skey, g.access, i.depth + 1
		FROM inh i JOIN space_grants g ON g.subject_kind = 'space'
			AND g.subject = i.s_owner AND g.subject_type = i.s_type
			AND g.subject_skey = i.s_skey AND g.detail = i.access
		WHERE i.depth < ` + maxDepth + `
	)
	SELECT DISTINCT s_owner, s_type, s_skey FROM inh
	WHERE access = @access AND NOT ` + isStart + `
	ORDER BY s_owner, s_type, s_skey`

	// audienceSQL walks backward from the space at read and returns the
	// non-space rows at each node.
	audienceSQL = `WITH RECURSIVE ` + backwardNodes + `
		SELECT DISTINCT g.subject_kind, g.subject, g.detail FROM nodes n JOIN ` + atNode + `
		WHERE g.subject_kind IN ('user', 'public', 'role')`
)

// spaceArgs are the named arguments for a walk starting at space.
func spaceArgs(space habitat_syntax.SpaceURI, accesses ...habitat_syntax.Access) map[string]any {
	names := make([]string, 0, len(accesses))
	for _, a := range accesses {
		names = append(names, string(a))
	}
	return map[string]any{
		"owner": string(space.SpaceAuthority()), "type": string(space.SpaceType()),
		"skey": string(space.SpaceKey()), "accesses": names,
	}
}

func (q *Queries) count(ctx context.Context, sql string, args map[string]any) (bool, error) {
	var n int64
	if err := q.db.WithContext(ctx).Raw(sql, args).Scan(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// Check reports whether user holds a on space.
func (q *Queries) Check(
	ctx context.Context,
	user syntax.DID,
	a habitat_syntax.Access,
	space habitat_syntax.SpaceURI,
) (bool, error) {
	args := spaceArgs(space, a)
	args["user"] = string(user)
	ok, err := q.count(ctx, checkSQL, args)
	if err != nil {
		return false, fmt.Errorf("check access: %w", err)
	}
	return ok, nil
}

// CheckWrite reports whether user holds any of create, update or delete on
// space, which is what belonging to its writers takes.
func (q *Queries) CheckWrite(
	ctx context.Context,
	user syntax.DID,
	space habitat_syntax.SpaceURI,
) (bool, error) {
	args := spaceArgs(space, habitat_syntax.WriteAccess...)
	args["user"] = string(user)
	ok, err := q.count(ctx, checkSQL, args)
	if err != nil {
		return false, fmt.Errorf("check write access: %w", err)
	}
	return ok, nil
}

// CheckSpace reports whether the holders of subjectAccess on subject hold a
// on space.
func (q *Queries) CheckSpace(
	ctx context.Context,
	subject habitat_syntax.SpaceURI,
	subjectAccess habitat_syntax.Access,
	a habitat_syntax.Access,
	space habitat_syntax.SpaceURI,
) (bool, error) {
	args := spaceArgs(space, a)
	args["subjectOwner"] = string(subject.SpaceAuthority())
	args["subjectType"] = string(subject.SpaceType())
	args["subjectSkey"] = string(subject.SpaceKey())
	args["subjectAccess"] = string(subjectAccess)
	ok, err := q.count(ctx, checkSpaceSQL, args)
	if err != nil {
		return false, fmt.Errorf("check space access: %w", err)
	}
	return ok, nil
}

type spaceRow struct {
	SOwner string
	SType  string
	SSkey  string
}

func (q *Queries) spaces(
	ctx context.Context,
	sql string,
	args map[string]any,
) ([]habitat_syntax.SpaceURI, error) {
	var rows []spaceRow
	if err := q.db.WithContext(ctx).Raw(sql, args).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]habitat_syntax.SpaceURI, 0, len(rows))
	for _, r := range rows {
		out = append(out, habitat_syntax.ConstructSpaceURI(
			syntax.DID(r.SOwner), syntax.NSID(r.SType), habitat_syntax.SpaceKey(r.SSkey)))
	}
	return out, nil
}

// ListSpaces returns the spaces on which user holds a, under every policy:
// those they are the authority of, and those granting to anyone. spaceType,
// if set, keeps only spaces of that type.
func (q *Queries) ListSpaces(
	ctx context.Context,
	user syntax.DID,
	a habitat_syntax.Access,
	spaceType *syntax.NSID,
) ([]habitat_syntax.SpaceURI, error) {
	typ := ""
	if spaceType != nil {
		typ = string(*spaceType)
	}
	out, err := q.spaces(ctx, listSpacesSQL, map[string]any{
		"user": string(user), "access": string(a), "spaceType": typ,
	})
	if err != nil {
		return nil, fmt.Errorf("list spaces: %w", err)
	}
	return out, nil
}

// ListSubjects returns the users who hold a on space, with roles expanded to
// the members holding them, sorted. A public grant names no one.
func (q *Queries) ListSubjects(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) ([]syntax.DID, error) {
	var dids []syntax.DID
	if err := q.db.WithContext(ctx).Raw(listSubjectsSQL, spaceArgs(space, a)).
		Scan(&dids).Error; err != nil {
		return nil, fmt.Errorf("list subjects: %w", err)
	}
	return dids, nil
}

// ListRoles returns the roles through which users hold a on space, directly or
// through other spaces.
func (q *Queries) ListRoles(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) ([]RoleRef, error) {
	var roles []RoleRef
	if err := q.db.WithContext(ctx).Raw(listRolesSQL, spaceArgs(space, a)).
		Scan(&roles).Error; err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	return roles, nil
}

// Downstream returns every space whose access depends on who holds access to
// space, directly or through other spaces.
func (q *Queries) Downstream(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]habitat_syntax.SpaceURI, error) {
	out, err := q.spaces(ctx, downstreamSQL, spaceArgs(space))
	if err != nil {
		return nil, fmt.Errorf("list downstream spaces: %w", err)
	}
	return out, nil
}

// Inheriting returns the spaces, other than space, on which the holders of a
// on space hold a too.
func (q *Queries) Inheriting(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) ([]habitat_syntax.SpaceURI, error) {
	args := spaceArgs(space)
	args["access"] = string(a)
	out, err := q.spaces(ctx, inheritingSQL, args)
	if err != nil {
		return nil, fmt.Errorf("list inheriting spaces: %w", err)
	}
	return out, nil
}

// Audience returns who can read space. Users and roles are sorted.
func (q *Queries) Audience(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (Audience, error) {
	var rows []struct {
		SubjectKind SubjectKind
		Subject     string
		Detail      string
	}
	if err := q.db.WithContext(ctx).Raw(audienceSQL, spaceArgs(space, habitat_syntax.AccessRead)).
		Scan(&rows).Error; err != nil {
		return Audience{}, fmt.Errorf("list audience: %w", err)
	}
	var audience Audience
	for _, r := range rows {
		switch r.SubjectKind {
		case SubjectPublic:
			audience.Public = true
		case SubjectUser:
			audience.Users = append(audience.Users, syntax.DID(r.Subject))
		case SubjectRole:
			audience.Roles = append(audience.Roles,
				RoleRef{Group: syntax.DID(r.Subject), Role: r.Detail})
		}
	}
	slices.Sort(audience.Users)
	audience.Users = slices.Compact(audience.Users)
	slices.SortFunc(audience.Roles, func(a, b RoleRef) int {
		return strings.Compare(string(a.Group)+"#"+a.Role, string(b.Group)+"#"+b.Role)
	})
	return audience, nil
}
