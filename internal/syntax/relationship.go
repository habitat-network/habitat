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

// ParseAccessList returns the access list ss names, in [AllAccess] order. It
// must name at least one access and none twice.
func ParseAccessList(ss []string) ([]Access, error) {
	if len(ss) == 0 {
		return nil, fmt.Errorf("%w: empty list", ErrInvalidAccess)
	}
	seen := make(map[Access]bool, len(ss))
	for _, s := range ss {
		a, err := ParseAccess(s)
		if err != nil {
			return nil, err
		}
		if seen[a] {
			return nil, fmt.Errorf("%w: %q listed twice", ErrInvalidAccess, s)
		}
		seen[a] = true
	}
	list := make([]Access, 0, len(seen))
	for _, a := range AllAccess {
		if seen[a] {
			list = append(list, a)
		}
	}
	return list, nil
}

const (
	UserRelationCollection  syntax.NSID = "network.habitat.relationship.userRelation"
	SpaceRelationCollection syntax.NSID = "network.habitat.relationship.spaceRelation"
)
