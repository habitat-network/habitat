package syntax

import (
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bradenaw/juniper/xmaps"
)

// AppAccessCollection is the collection network.habitat.space.appAccess
// grant records are written into. See ReservedCollections.
const AppAccessCollection syntax.NSID = "network.habitat.space.appAccess"

// InstallationCollection holds, in a group's members space, the apps its
// admins approved to act on their own. Reserved, so that nobody grants an app
// access with an ordinary record write. See ReservedCollections.
const InstallationCollection syntax.NSID = "network.habitat.app.installation"

// CredentialRolePolicyCollection holds, for each role of a group, the
// credential: permissions it grants. It is not reserved: members write it
// through the group's record writes, as they write the role records beside it.
const CredentialRolePolicyCollection syntax.NSID = "network.habitat.credential.rolePolicy"

const (
	AtgrpMetaSpaceType    syntax.NSID = "org.atgrp.meta"
	AtgrpMembersSpaceType syntax.NSID = "org.atgrp.members"
	AtgrpSpaceCollection  syntax.NSID = "org.atgrp.space"
	SpacePolicyCollection syntax.NSID = "com.atproto.space.policy"
	// MemberspaceMemberCollection holds a memberspace's published member list.
	MemberspaceMemberCollection syntax.NSID = "com.atproto.memberspace.member"
)

// IsAtgrpConfigurationSpaceType reports whether only group provisioning
// may create a space of this type.
func IsAtgrpConfigurationSpaceType(spaceType syntax.NSID) bool {
	return spaceType == AtgrpMetaSpaceType || spaceType == AtgrpMembersSpaceType
}

var (
	ReservedCollections = xmaps.Set[syntax.NSID]{
		UserRelationCollection:      struct{}{},
		SpaceRelationCollection:     struct{}{},
		AppAccessCollection:         struct{}{},
		InstallationCollection:      struct{}{},
		AtgrpSpaceCollection:        struct{}{},
		SpacePolicyCollection:       struct{}{},
		MemberspaceMemberCollection: struct{}{},
	}
)
