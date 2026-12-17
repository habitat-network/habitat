package relationspace

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// legacyRoleGrants is what each relationship role granted before relations
// listed their access. Each role grants what the one below it does.
var legacyRoleGrants = map[string][]habitat_syntax.Access{
	"reader": {habitat_syntax.AccessRead},
	"writer": {
		habitat_syntax.AccessRead,
		habitat_syntax.AccessCreate, habitat_syntax.AccessUpdate, habitat_syntax.AccessDelete,
	},
	"manager": {
		habitat_syntax.AccessRead,
		habitat_syntax.AccessCreate, habitat_syntax.AccessUpdate, habitat_syntax.AccessDelete,
		habitat_syntax.AccessManageUpdate,
	},
	"owner": {
		habitat_syntax.AccessRead,
		habitat_syntax.AccessCreate, habitat_syntax.AccessUpdate, habitat_syntax.AccessDelete,
		habitat_syntax.AccessManageUpdate, habitat_syntax.AccessManageDelete,
	},
}

// legacyRoleCheck is the access that selects a role's holders on a subject
// space: the one only that role and those above it held.
var legacyRoleCheck = map[string]habitat_syntax.Access{
	"reader":  habitat_syntax.AccessRead,
	"writer":  habitat_syntax.AccessCreate,
	"manager": habitat_syntax.AccessManageUpdate,
	"owner":   habitat_syntax.AccessManageDelete,
}

// LegacyRoleGrants returns the access a relation record naming role, as
// records did before they listed access, grants.
func LegacyRoleGrants(role string) ([]habitat_syntax.Access, bool) {
	access, ok := legacyRoleGrants[role]
	return access, ok
}

// LegacyRoleCheck returns the access that a spaceRelation's legacy
// subjectRole stands for on the subject space.
func LegacyRoleCheck(role string) (habitat_syntax.Access, bool) {
	access, ok := legacyRoleCheck[role]
	return access, ok
}

// ParseRelation returns the grant a relation record in collection states, or
// false when the record is not a valid relation. A userRelation is
// {subject: did, access: [...]}; a spaceRelation is {subject: spaceURI,
// subjectAccess, access: [...]}. Records in the older shape, which name one
// role in relation (and subjectRole), are read too.
func ParseRelation(collection syntax.NSID, value map[string]any) (spacepolicy.Grant, bool) {
	access, ok := parseGranted(value)
	if !ok {
		return spacepolicy.Grant{}, false
	}
	subject, _ := value["subject"].(string)
	switch collection {
	case habitat_syntax.UserRelationCollection:
		did, err := syntax.ParseDID(subject)
		if err != nil {
			return spacepolicy.Grant{}, false
		}
		return spacepolicy.Grant{Subject: spacepolicy.UserSubject{DID: did}, Access: access}, true
	case habitat_syntax.SpaceRelationCollection:
		space, err := habitat_syntax.ParseSpaceURI(subject)
		if err != nil {
			return spacepolicy.Grant{}, false
		}
		subjectAccess, ok := parseSubjectAccess(value)
		if !ok {
			return spacepolicy.Grant{}, false
		}
		return spacepolicy.Grant{
			Subject: spacepolicy.SpaceSubject{Space: space, Access: subjectAccess},
			Access:  access,
		}, true
	default:
		return spacepolicy.Grant{}, false
	}
}

// parseGranted reads the access a relation grants: its access list, or the
// role an older record names.
func parseGranted(value map[string]any) ([]habitat_syntax.Access, bool) {
	list, isList := value["access"].([]any)
	if !isList {
		role, _ := value["relation"].(string)
		return LegacyRoleGrants(role)
	}
	if len(list) == 0 {
		return nil, false
	}
	access := make([]habitat_syntax.Access, 0, len(list))
	for _, item := range list {
		s, _ := item.(string)
		a, err := habitat_syntax.ParseAccess(s)
		if err != nil {
			return nil, false
		}
		access = append(access, a)
	}
	return access, true
}

// parseSubjectAccess reads the access a spaceRelation's subjects hold on the
// subject space: subjectAccess, or the role an older record names.
func parseSubjectAccess(value map[string]any) (habitat_syntax.Access, bool) {
	if s, ok := value["subjectAccess"].(string); ok {
		a, err := habitat_syntax.ParseAccess(s)
		return a, err == nil
	}
	role, _ := value["subjectRole"].(string)
	return LegacyRoleCheck(role)
}
