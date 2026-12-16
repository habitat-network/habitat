// Package pearapp holds pear's application: every store and service pear builds
// from its configuration. cmd/pear constructs one App and passes it to whatever
// runs (the server, migrations, tasks), and handlers such as pearserver take it
// as their only dependency instead of a long list of stores.
package pearapp

import (
	"errors"
	"github.com/habitat-network/habitat/internal/access"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/jackc/pgx/v5/pgxpool"
	"gocloud.dev/blob"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/remotesync"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spaces"
)

// App holds pear's stores and services.
type App struct {
	DB               *gorm.DB
	Domain           string
	HiveDomain       string
	MCPOrigin        string
	OAuthClient      *pdsoauth.App
	Hive             hive.Hive
	DefaultDir       identity.Directory
	HiveDir          identity.Directory
	PDSClientFactory pdsoauth.HttpClientFactory
	EmailDomainStore *emaildomain.Store
	HostKey          atcrypto.PrivateKeyExportable
	// HostKEMKey is the host's #atproto_kem key: space commit MACs for repo
	// owners on external PDSes are keyed against it (habitat-managed owners
	// use their own hive KEM key instead). See spacecommit.KEMKeys.
	HostKEMKey  *atcrypto.PrivateKeyP256
	NotifyStore notify.Store
	Notifier    *notify.Deliverer
	// WebhookClient overrides the client authorizeSpaceSync confirms
	// registrations with (and allows http endpoints); nil uses a client that
	// only reaches public addresses.
	WebhookClient *http.Client
	// ForwardClient is the client the Atproto-Proxy service proxy reaches
	// caller-named services with.
	ForwardClient *http.Client
	// BskyAppView is the AppView getProfiles falls back to for Bluesky
	// profiles; empty uses Bluesky's public one.
	BskyAppView   string
	BlobBucket    *blob.Bucket
	BlobStore     spaces.BlobStore
	SpacesStore   *spaces.Store
	EmailResolver *habitat_identity.EmailResolver
	OAuthServer   *oauthserver.OAuthServer
	ServiceAuth   *authn.AtprotoServiceAuthMethod
	PermStore     perms.Store
	// Enforcer decides access to every space under the space's policy.
	Enforcer *spacepolicy.Enforcer
	// Authenticator establishes who is calling. Handlers ask the caller it
	// returns what it may do.
	Authenticator *authn.Authenticator
	// CredentialRevocations holds the space credentials authorities revoked
	// through notifyCredentialsRevoked; a revoked credential is refused.
	CredentialRevocations *authn.CredentialRevocations
	// DelegationTokensSpent records used delegation token jtis, so each is
	// accepted by authorizeSpaceSync only once.
	DelegationTokensSpent keyval.Store
	MemberManager         *manager.Manager
	// SpaceLifecycle creates, re-policies and deletes spaces under any policy.
	SpaceLifecycle *spacepolicy.Lifecycle
	// Groups manages Atmosphere Groups spaces, which the generic lifecycle
	// refuses.
	Groups *atgrp.Store
	// Access keeps the access tables in step with every change that can
	// alter who may reach a space, and rebuilds them on demand. It listens only
	// once its Listen is called: pear serve and tasks call it at startup, and
	// pear migrate after the migrations, since older Go migrations write
	// records before the access tables exist.
	Access          *access.Projector
	MCPGatewayStore mcpgateway.Store
	LLMStore        *llmgateway.Store
	PDSForwarding   *forwarding.PDSForwarding
	ClientMetadata  *clientmetadata.Resolver
	// SearchIndex is nil when search (--meilisearch_url) is off.
	SearchIndex search.Index
	// SearchIndexer is nil when search (--meilisearch_url) is off.
	SearchIndexer *search.Indexer
	// Searcher is nil when search (--meilisearch_url) is off.
	Searcher     *search.Searcher
	SearchConfig *searchconfig.Store
	// FedSearch searches Habitat records and members' connected apps
	// together.
	FedSearch *fedsearch.Service
	// RemoteSync fetches external writers' records from their PDSes, in the
	// jobs SpacesStore queues when they notifyRepoUpdate, so subscribe
	// streams carry them.
	RemoteSync *remotesync.Syncer
	// Jobs holds pear's durable background jobs, in its database.
	Jobs *jobs.Queue
	// Credentials holds third-party credentials: providers, connections,
	// grants and their audit trail. Nothing uses it yet; the MCP and LLM
	// gateways move onto it.
	Credentials *credentials.Store
	// ListenPool holds the Postgres connections that LISTEN: the job queue's,
	// and the one SpacesStore's event log is run with. It is nil on SQLite.
	ListenPool *pgxpool.Pool
}

// New returns an App holding the given stores and services.
func New(
	database *gorm.DB,
	domain string,
	hiveDomain string,
	mcpOrigin string,
	oauthClient *pdsoauth.App,
	hive hive.Hive,
	defaultDir identity.Directory,
	hiveDir identity.Directory,
	pdsClientFactory pdsoauth.HttpClientFactory,
	emailDomainStore *emaildomain.Store,
	hostKey atcrypto.PrivateKeyExportable,
	hostKEMKey *atcrypto.PrivateKeyP256,
	notifyStore notify.Store,
	notifier *notify.Deliverer,
	blobBucket *blob.Bucket,
	blobStore spaces.BlobStore,
	spacesStore *spaces.Store,
	emailResolver *habitat_identity.EmailResolver,
	oauthServer *oauthserver.OAuthServer,
	serviceAuth *authn.AtprotoServiceAuthMethod,
	permStore perms.Store,
	enforcer *spacepolicy.Enforcer,
	authenticator *authn.Authenticator,
	credentialRevocations *authn.CredentialRevocations,
	delegationTokensSpent keyval.Store,
	memberManager *manager.Manager,
	spaceLifecycle *spacepolicy.Lifecycle,
	groups *atgrp.Store,
	accessProjector *access.Projector,
	mcpGatewayStore mcpgateway.Store,
	llmStore *llmgateway.Store,
	pdsForwarding *forwarding.PDSForwarding,
	clientMetadata *clientmetadata.Resolver,
	searchIndex search.Index,
	searchIndexer *search.Indexer,
	searcher *search.Searcher,
	searchConfigStore *searchconfig.Store,
	fedSearch *fedsearch.Service,
	remoteSync *remotesync.Syncer,
	jobQueue *jobs.Queue,
) *App {
	return &App{
		DB:                    database,
		Domain:                domain,
		HiveDomain:            hiveDomain,
		MCPOrigin:             mcpOrigin,
		OAuthClient:           oauthClient,
		Hive:                  hive,
		DefaultDir:            defaultDir,
		HiveDir:               hiveDir,
		PDSClientFactory:      pdsClientFactory,
		EmailDomainStore:      emailDomainStore,
		HostKey:               hostKey,
		HostKEMKey:            hostKEMKey,
		NotifyStore:           notifyStore,
		Notifier:              notifier,
		BlobBucket:            blobBucket,
		BlobStore:             blobStore,
		SpacesStore:           spacesStore,
		EmailResolver:         emailResolver,
		OAuthServer:           oauthServer,
		ServiceAuth:           serviceAuth,
		PermStore:             permStore,
		Enforcer:              enforcer,
		Authenticator:         authenticator,
		CredentialRevocations: credentialRevocations,
		DelegationTokensSpent: delegationTokensSpent,
		MemberManager:         memberManager,
		SpaceLifecycle:        spaceLifecycle,
		Groups:                groups,
		Access:                accessProjector,
		MCPGatewayStore:       mcpGatewayStore,
		LLMStore:              llmStore,
		PDSForwarding:         pdsForwarding,
		ClientMetadata:        clientMetadata,
		SearchIndex:           searchIndex,
		SearchIndexer:         searchIndexer,
		Searcher:              searcher,
		SearchConfig:          searchConfigStore,
		FedSearch:             fedSearch,
		RemoteSync:            remoteSync,
		Jobs:                  jobQueue,
	}
}

// Close releases the resources the App holds.
func (a *App) Close() error {
	var errs []error
	if a.Credentials != nil {
		// Writes the audit events it still buffers.
		errs = append(errs, a.Credentials.Close())
	}
	if a.ListenPool != nil {
		a.ListenPool.Close()
	}
	errs = append(errs, a.BlobBucket.Close())
	return errors.Join(errs...)
}
