package credentials

import (
	"time"

	"gorm.io/datatypes"
)

// integrationRow is the GORM model of an integration: an org's registered
// application for a provider. SecretEnc is sealed with the Sealer, bound to
// its table, id and column.
type integrationRow struct {
	ID        string         `gorm:"column:id;primaryKey;size:36"`
	OrgDID    string         `gorm:"column:org_did;not null;size:255;uniqueIndex:idx_credential_integrations_org_name"`
	Provider  string         `gorm:"column:provider;not null;size:64"`
	Name      string         `gorm:"column:name;not null;size:255;uniqueIndex:idx_credential_integrations_org_name"`
	ClientID  string         `gorm:"column:client_id;not null;default:''"`
	Scopes    datatypes.JSON `gorm:"column:scopes"`
	Config    datatypes.JSON `gorm:"column:config"`
	SecretEnc string         `gorm:"column:secret_enc;not null;default:''"`
	// Preset names a PresetApp whose secret (and client ID, if ClientID is
	// empty) is used instead of a stored one; SecretEnc is then empty.
	Preset    string    `gorm:"column:preset;size:64;not null;default:''"`
	CreatedAt time.Time `gorm:"column:created_at;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

func (integrationRow) TableName() string { return "credential_integrations" }

// connectionRow is the GORM model of a connection. MemberDID is empty for an
// org connection. CredentialEnc is sealed, bound to its table, id and column.
type connectionRow struct {
	ID               string         `gorm:"column:id;primaryKey;size:36"`
	OrgDID           string         `gorm:"column:org_did;not null;size:255;index:idx_credential_connections_org;uniqueIndex:idx_credential_connections_owner_name"`
	MemberDID        string         `gorm:"column:member_did;not null;default:'';size:255;uniqueIndex:idx_credential_connections_owner_name"`
	Provider         string         `gorm:"column:provider;not null;size:64"`
	IntegrationID    string         `gorm:"column:integration_id;not null;default:'';size:36"`
	Name             string         `gorm:"column:name;not null;size:255;uniqueIndex:idx_credential_connections_owner_name"`
	Params           datatypes.JSON `gorm:"column:params"`
	CredentialEnc    string         `gorm:"column:credential_enc;not null;default:''"`
	Status           string         `gorm:"column:status;not null;size:32"`
	ExpiresAt        *time.Time     `gorm:"column:expires_at"`
	SecretExpiresAt  *time.Time     `gorm:"column:secret_expires_at"`
	LastUsedAt       *time.Time     `gorm:"column:last_used_at"`
	LastRefreshError string         `gorm:"column:last_refresh_error;not null;default:''"`
	RefreshFailures  int            `gorm:"column:refresh_failures;not null;default:0"`
	// RefreshRetryAt is when a refresh may next be tried after a transient
	// failure; nil means now.
	RefreshRetryAt *time.Time `gorm:"column:refresh_retry_at"`
	LeaseOwner     string     `gorm:"column:lease_owner;not null;default:''"`
	LeaseUntil     *time.Time `gorm:"column:lease_until"`
	CreatedAt      time.Time  `gorm:"column:created_at;not null"`
	UpdatedAt      time.Time  `gorm:"column:updated_at;not null"`
}

func (connectionRow) TableName() string { return "credential_connections" }

// grantRow lets a consumer use a connection for some actions.
type grantRow struct {
	ConnectionID string         `gorm:"column:connection_id;primaryKey;size:36"`
	Consumer     string         `gorm:"column:consumer;primaryKey;size:255"`
	Actions      datatypes.JSON `gorm:"column:actions"`
	GrantedBy    string         `gorm:"column:granted_by;not null;default:'';size:255"`
	CreatedAt    time.Time      `gorm:"column:created_at;not null"`
}

func (grantRow) TableName() string { return "credential_grants" }

// eventRow is one audit event. It never holds a secret.
type eventRow struct {
	ID           string    `gorm:"column:id;primaryKey;size:36"`
	At           time.Time `gorm:"column:at;not null;index:idx_credential_events_at"`
	OrgDID       string    `gorm:"column:org_did;not null;size:255;index:idx_credential_events_org"`
	ConnectionID string    `gorm:"column:connection_id;not null;default:'';size:36"`
	Consumer     string    `gorm:"column:consumer;not null;default:'';size:255"`
	ActorDID     string    `gorm:"column:actor_did;not null;default:'';size:255"`
	Action       string    `gorm:"column:action;not null;size:64"`
	Outcome      string    `gorm:"column:outcome;not null;size:64"`
	Method       string    `gorm:"column:method;not null;default:'';size:16"`
	Host         string    `gorm:"column:host;not null;default:''"`
	Path         string    `gorm:"column:path;not null;default:''"`
	Detail       string    `gorm:"column:detail;not null;default:''"`
}

func (eventRow) TableName() string { return "credential_events" }

// Models returns the GORM models this package persists, for db.Migrate.
func Models() []any {
	return []any{&integrationRow{}, &connectionRow{}, &grantRow{}, &eventRow{}}
}
