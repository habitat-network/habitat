package relationspace

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ParseRelation returns the grant a relation record in collection states, or
// false when the record is not a valid relation. A userRelation is
// {subject: did, access: [...]}; a spaceRelation is {subject: spaceURI,
// subjectAccess, access: [...]}. The access list names at least one access and
// none twice.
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

// parseGranted reads the access list a relation grants.
func parseGranted(value map[string]any) ([]habitat_syntax.Access, bool) {
	list, ok := value["access"].([]any)
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		names = append(names, s)
	}
	access, err := habitat_syntax.ParseAccessList(names)
	return access, err == nil
}

// parseSubjectAccess reads the access a spaceRelation's subjects hold on the
// subject space.
func parseSubjectAccess(value map[string]any) (habitat_syntax.Access, bool) {
	s, _ := value["subjectAccess"].(string)
	a, err := habitat_syntax.ParseAccess(s)
	return a, err == nil
}
