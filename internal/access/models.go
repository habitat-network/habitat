// Package access keeps who may reach each space in pear's own database, as
// grant rows written in the same transaction as the change that causes them,
// and answers checks and lists over them.
//
// Only the [Projector] writes the tables, and only inside the caller's
// transaction, so a committed change and the access it implies are never
// out of step.
package access

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// SubjectKind is what a grant row's subject is.
type SubjectKind string

const (
	// SubjectUser is one account: Subject is its DID.
	SubjectUser SubjectKind = "user"
	// SubjectPublic is anyone. Subject is empty.
	SubjectPublic SubjectKind = "public"
	// SubjectRole is the holders of a role in an Atmosphere Group: Subject is
	// the group's DID and Detail the role.
	SubjectRole SubjectKind = "role"
	// SubjectSpace is everyone holding an access on another space: Subject,
	// SubjectType and SubjectSkey are that space and Detail the access.
	SubjectSpace SubjectKind = "space"
)

// allAccess is the access of the authority's row, which stands for every
// access.
const allAccess = "*"

// spaceGrant is one row of space_grants: Subject holds Access on the space.
type spaceGrant struct {
	Space habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	// Access is one [habitat_syntax.Access], or "*" on the authority's row.
	Access      string      `gorm:"primaryKey"`
	SubjectKind SubjectKind `gorm:"primaryKey;index:idx_space_grants_subject,priority:1"`
	Subject     string      `gorm:"primaryKey;index:idx_space_grants_subject,priority:2"`
	SubjectType string      `gorm:"primaryKey;index:idx_space_grants_subject,priority:3"`
	SubjectSkey string      `gorm:"primaryKey;index:idx_space_grants_subject,priority:4"`
	Detail      string      `gorm:"primaryKey;index:idx_space_grants_subject,priority:5"`
}

// TableName implements gorm's tabler.
func (spaceGrant) TableName() string { return "space_grants" }

// spaceWriteBlock is one row of space_write_blocks: a public write grant on
// the space does not reach Did.
type spaceWriteBlock struct {
	Space habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Did   syntax.DID                   `gorm:"primaryKey"`
}

// TableName implements gorm's tabler.
func (spaceWriteBlock) TableName() string { return "space_write_blocks" }

// roleAssignee is one row of role_assignees: Member holds Role in the group
// GroupDid.
type roleAssignee struct {
	GroupDid syntax.DID `gorm:"primaryKey"`
	Role     string     `gorm:"primaryKey"`
	Member   syntax.DID `gorm:"primaryKey;index:idx_role_assignees_member"`
}

// TableName implements gorm's tabler.
func (roleAssignee) TableName() string { return "role_assignees" }

// Models returns the GORM models of the access tables.
func Models() []any { return []any{&spaceGrant{}, &spaceWriteBlock{}, &roleAssignee{}} }
