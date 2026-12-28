package credentials

import (
	"time"

	"gorm.io/datatypes"
)

// clientRow is the GORM model of an org's own client for an app. A vendor
// app has one per org, with Name empty; the mcp app has one per server, named
// for it. SecretEnc is sealed with the Sealer, bound to its table, id and
// column.
type clientRow struct {
	ID        string         `gorm:"column:id;primaryKey;size:36"`
	OrgDID    string         `gorm:"column:org_did;not null;size:255;uniqueIndex:idx_credential_clients_org_app_name"`
	App       string         `gorm:"column:app;not null;size:64;uniqueIndex:idx_credential_clients_org_app_name"`
	Name      string         `gorm:"column:name;not null;default:'';size:255;uniqueIndex:idx_credential_clients_org_app_name"`
	ClientID  string         `gorm:"column:client_id;not null;default:''"`
	SecretEnc string         `gorm:"column:secret_enc;not null;default:''"`
	Config    datatypes.JSON `gorm:"column:config"`
	CreatedAt time.Time      `gorm:"column:created_at;not null"`
	UpdatedAt time.Time      `gorm:"column:updated_at;not null"`
}

func (clientRow) TableName() string { return "credential_clients" }

// connectionRow is the GORM model of a connection. MemberDID is empty for an
// org connection. CredentialEnc is sealed, bound to its table, id and column.
type connectionRow struct {
	ID        string `gorm:"column:id;primaryKey;size:36"`
	OrgDID    string `gorm:"column:org_did;not null;size:255;index:idx_credential_connections_org;uniqueIndex:idx_credential_connections_owner_name"`
	MemberDID string `gorm:"column:member_did;not null;default:'';size:255;uniqueIndex:idx_credential_connections_owner_name"`
	Provider  string `gorm:"column:provider;not null;size:64"`
	ClientID  string `gorm:"column:client_id;not null;default:'';size:36"`
	Name      string `gorm:"column:name;not null;size:255;uniqueIndex:idx_credential_connections_owner_name"`
	Account   string `gorm:"column:account;not null;default:''"`
	// Shared is set by a member on their own connection of a Shareable
	// provider: the org's connectors may then proxy through it.
	Shared           bool           `gorm:"column:shared;not null;default:false"`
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
	return []any{&clientRow{}, &connectionRow{}, &eventRow{}}
}
