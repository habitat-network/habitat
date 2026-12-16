package syntax

import (
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Access is one kind of access to a space, named after the space scopes of
// the permissioned data proposal (0016, "OAuth scopes"). There is no implied
// hierarchy: whatever grants access lists each kind it grants.
type Access string

const (
	// AccessRead is reading the space.
	AccessRead Access = "read"
	// AccessCreate is creating records, and so being in the writer set.
	AccessCreate Access = "create"
	// AccessUpdate is updating records.
	AccessUpdate Access = "update"
	// AccessDelete is deleting records.
	AccessDelete Access = "delete"
	// AccessManageUpdate is updateSpace, removeWriter and the policy's own
	// administrative methods.
	AccessManageUpdate Access = "manage:update"
	// AccessManageDelete is deleteSpace.
	AccessManageDelete Access = "manage:delete"
)

// AllAccess is every kind of access, in a fixed order. The values are stored:
// never rename one.
var AllAccess = []Access{
	AccessRead, AccessCreate, AccessUpdate, AccessDelete, AccessManageUpdate, AccessManageDelete,
}

// WriteAccess is the access any one of which makes an account a writer.
var WriteAccess = []Access{AccessCreate, AccessUpdate, AccessDelete}

// ErrInvalidAccess is returned for a string that names no [Access].
var ErrInvalidAccess = errors.New("invalid access")

// ParseAccess returns the [Access] s names.
func ParseAccess(s string) (Access, error) {
	if a := Access(s); slices.Contains(AllAccess, a) {
		return a, nil
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidAccess, s)
}

// SpaceRole is an access-control role held on a space. The hierarchy
// (owner ⇒ manager ⇒ writer ⇒ reader) is enforced by the OpenFGA model
// (internal/fgastore's authModel), not by this package.
type SpaceRole string

const (
	SpaceRoleOwner   SpaceRole = "owner"
	SpaceRoleManager SpaceRole = "manager"
	SpaceRoleWriter  SpaceRole = "writer"
	SpaceRoleReader  SpaceRole = "reader"
)

const (
	UserRelationCollection  syntax.NSID = "network.habitat.relationship.userRelation"
	SpaceRelationCollection syntax.NSID = "network.habitat.relationship.spaceRelation"
)
