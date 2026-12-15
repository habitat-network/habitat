// Package bridge is the host side of external bridges: the state pear keeps
// about each connection to an outside source, and the safety rules it enforces
// around the spaces a connector creates.
package bridge

import (
	"crypto/rand"
	"math/big"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/datatypes"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ConnectionID identifies a connection: 16 random characters from a-z. It is
// embedded in role ids, which must match ^[a-z-]{3,512}$.
type ConnectionID string

const connectionIDLen = 16

// NewConnectionID returns a fresh random connection id.
func NewConnectionID() ConnectionID {
	const alphabet = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, connectionIDLen)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic("bridge: reading random bytes: " + err.Error())
		}
		b[i] = alphabet[n.Int64()]
	}
	return ConnectionID(b)
}

// Access modes of a connection.
const (
	AccessModeMirror = "mirror"
	// AccessModeDeclared is stored but has no behaviour until its phase.
	AccessModeDeclared = "declared"
	AccessModeOrg      = "org"
	AccessModeAdmins   = "admins"
)

// Space states.
const (
	SpaceStateCreating = "creating"
	SpaceStateActive   = "active"
	SpaceStateDeleting = "deleting"
)

// Grant kinds.
const (
	GrantKindMember = "member"
	GrantKindRole   = "role"
)

// Connection is one group's link to one external source.
type Connection struct {
	ID     ConnectionID `gorm:"primaryKey"`
	Group  syntax.DID   `gorm:"not null;index"`
	Source string       `gorm:"not null"`
	Name   string       `gorm:"not null;default:''"`
	// CredentialsEnc is the encrypted credential blob; the host never logs it.
	CredentialsEnc []byte
	Config         datatypes.JSON
	Enabled        bool `gorm:"not null;default:false"`
	Suspended      bool `gorm:"not null;default:false"`
	SuspendReason  string
	// SuspendRemedy tells an admin how to lift the suspension.
	SuspendRemedy string
	// SuspendEpoch counts the writes that suspended the connection. An
	// access sync lifts a suspension for staleness only if the epoch it read
	// when it began is still the row's: one that began before the suspension
	// read who may read from before it.
	SuspendEpoch int64 `gorm:"not null;default:0"`
	// AccessMode is one of the AccessMode* constants.
	AccessMode     string `gorm:"not null;default:mirror"`
	MirrorPublic   bool   `gorm:"not null;default:false"`
	AccessSyncedAt *time.Time
	// EnabledAt is when [Host.Enable] last turned the connection from
	// disabled to enabled. Staleness counts from it only before the first
	// access sync (from CreatedAt for a connection enabled before it
	// existed); once AccessSyncedAt is set, from that alone.
	EnabledAt   *time.Time
	LockedUntil *time.Time

	AccessEvery time.Duration
	CrawlEvery  time.Duration
	PruneEvery  time.Duration
	LastAccessAt, LastCrawlAt,
	LastPruneAt, LastFullAt *time.Time
	FullEvery          time.Duration
	FullMappingVersion int `gorm:"not null;default:0"`

	CreatedAt time.Time
}

// TableName implements gorm's Tabler.
func (Connection) TableName() string { return "bridge_connections" }

// Space is a space a connection created.
type Space struct {
	// The bridge_spaces_public and bridge_spaces_policy indexes let
	// [Store.ReadableCandidates] walk one connection's public or managed
	// spaces in space order.
	Connection ConnectionID            `gorm:"primaryKey;index:bridge_spaces_public,priority:1;index:bridge_spaces_policy,priority:1"`
	Key        string                  `gorm:"primaryKey"`
	Space      habitat_syntax.SpaceURI `gorm:"not null;uniqueIndex;index:bridge_spaces_public,priority:3;index:bridge_spaces_policy,priority:3"`
	PolicyKind string                  `gorm:"not null;index:bridge_spaces_policy,priority:2"`
	Name       string                  `gorm:"not null;default:''"`
	// URL is the scope's page in the source, if it has one.
	URL       string `gorm:"not null;default:''"`
	Suspended bool   `gorm:"not null;default:false"`
	// PublicRead is the space's policy's publicRead, kept in step with the
	// policy by the kit, for discovery.
	PublicRead bool `gorm:"not null;default:false;index:bridge_spaces_public,priority:2"`
	// State is one of the SpaceState* constants.
	State string `gorm:"not null"`
}

// TableName implements gorm's Tabler.
func (Space) TableName() string { return "bridge_spaces" }

// Grant is a read grant a connection made to a member, on a space or a role.
type Grant struct {
	Connection ConnectionID `gorm:"primaryKey"`
	// Target is a space URI or a role id.
	Target string `gorm:"primaryKey;index:bridge_grants_member_target,priority:2"`
	// bridge_grants_member_target finds a member's grants, and lets
	// discovery walk them in target order.
	Member syntax.DID `gorm:"primaryKey;index:bridge_grants_member_target,priority:1"`
	// Kind is GrantKindMember or GrantKindRole.
	Kind string `gorm:"not null"`
	// Membership is the stamp of the group membership the member held when
	// the grant was made (atgrp's membership createdAt). The gate admits a
	// member through a member grant only while they hold that same
	// membership, so leaving and rejoining voids the grant until a connector
	// grants again. Empty on rows from before it was kept: the gate blocks
	// their member on the space until a connector grants again.
	Membership string `gorm:"not null;default:''"`
}

// TableName implements gorm's Tabler.
func (Grant) TableName() string { return "bridge_grants" }

// SpaceRole records that the org.atgrp.policy of a bridged space grants the
// role RoleID read, for discovery. The kit keeps it in step with the policy.
// Group is the space's authority: role ids such as "member" are the same in
// every group, so the bridge_space_roles_role index is per group.
type SpaceRole struct {
	Space  habitat_syntax.SpaceURI `gorm:"primaryKey;index:bridge_space_roles_role,priority:3"`
	RoleID string                  `gorm:"primaryKey;index:bridge_space_roles_role,priority:2"`
	Group  syntax.DID              `gorm:"not null;index:bridge_space_roles_role,priority:1"`
}

// TableName implements gorm's Tabler.
func (SpaceRole) TableName() string { return "bridge_space_roles" }

// Role is a role a connection created.
type Role struct {
	Connection ConnectionID `gorm:"primaryKey"`
	RoleID     string       `gorm:"primaryKey"`
}

// TableName implements gorm's Tabler.
func (Role) TableName() string { return "bridge_roles" }

// Watch records that a connection watches a principal's changes.
type Watch struct {
	Connection ConnectionID `gorm:"primaryKey"`
	Principal  string       `gorm:"primaryKey;index"`
	Tag        string       `gorm:"primaryKey"`
}

// TableName implements gorm's Tabler.
func (Watch) TableName() string { return "bridge_watches" }

// Item maps an external object to the record written for it.
type Item struct {
	Connection ConnectionID `gorm:"primaryKey"`
	ExternalID string       `gorm:"primaryKey"`
	Collection syntax.NSID  `gorm:"primaryKey;uniqueIndex:bridge_items_record,priority:2"`

	Space       habitat_syntax.SpaceURI `gorm:"not null;uniqueIndex:bridge_items_record,priority:1"`
	Rkey        syntax.RecordKey        `gorm:"not null;uniqueIndex:bridge_items_record,priority:3"`
	ContentHash string                  `gorm:"not null;default:''"`
	Generation  int64                   `gorm:"not null;default:0"`
}

// TableName implements gorm's Tabler.
func (Item) TableName() string { return "bridge_items" }

// State is a connector's opaque key/value state. Checkpoints are State rows
// too: Key is "cp/<pass>/<scope key>", so each scope has its own row.
type State struct {
	Connection ConnectionID `gorm:"primaryKey"`
	Key        string       `gorm:"primaryKey"`
	Value      []byte
}

// TableName implements gorm's Tabler.
func (State) TableName() string { return "bridge_state" }

// FailureRow records an external object that could not be synced.
type FailureRow struct {
	Connection  ConnectionID `gorm:"primaryKey"`
	ExternalID  string       `gorm:"primaryKey"`
	Reason      string       `gorm:"not null;default:''"`
	Attempts    int          `gorm:"not null;default:0"`
	LastTriedAt time.Time
}

// TableName implements gorm's Tabler.
func (FailureRow) TableName() string { return "bridge_failures" }

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{
		&Connection{},
		&Space{},
		&Grant{},
		&SpaceRole{},
		&Role{},
		&Watch{},
		&Item{},
		&State{},
		&FailureRow{},
		&CoverageRow{},
		&LinkRow{},
	}
}
