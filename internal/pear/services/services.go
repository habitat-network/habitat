// Package services holds pear's services: every store and client pear builds
// from its Config. cmd/pear builds one Services with New and hands it to
// whatever runs (the server, migrations, tasks); handlers take it as their
// first argument.
package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"go.laravel.com/session"
	"go.opentelemetry.io/otel"
	"gocloud.dev/blob"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authorize"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/anthropic"
	"github.com/habitat-network/habitat/internal/credentials/providers/fakechat"
	"github.com/habitat-network/habitat/internal/credentials/providers/gemini"
	"github.com/habitat-network/habitat/internal/credentials/providers/genericapikey"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
	"github.com/habitat-network/habitat/internal/credentials/providers/gong"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/credentials/providers/notion"
	"github.com/habitat-network/habitat/internal/credentials/providers/ollama"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	"github.com/habitat-network/habitat/internal/credentials/providers/salesforce"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/decisions"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpsearch"
	"github.com/habitat-network/habitat/internal/mcpserver"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/remotesync"
	"github.com/habitat-network/habitat/internal/repoupdate"
	"github.com/habitat-network/habitat/internal/reranker"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/spacestream"
	"github.com/habitat-network/habitat/internal/webui"
)

// Services holds every store and service pear runs. One instance is shared by
// every request, job and task, so each field must be safe for concurrent use.
type Services struct {
	Config Config

	// DB lets a handler run several stores' writes in one transaction.
	DB *gorm.DB
	// ListenPool holds the Postgres connections that LISTEN: the job queue's,
	// and the one SpacesStore's event log is run with. It is nil on SQLite.
	ListenPool *pgxpool.Pool
	BlobBucket *blob.Bucket
	BlobStore  spaces.BlobStore
	// SpaceBlobs reads blobs from BlobStore that a space references.
	SpaceBlobs *spaces.SpaceBlobs

	// HostKey is the host's signing key: it signs delegation tokens and space
	// credentials.
	HostKey atcrypto.PrivateKeyExportable
	// KEMKeys derives the per-request shared secrets that commit and record
	// MACs are keyed by.
	KEMKeys *spacecommit.KEMKeys
	// HostIdentity is the host's own DID document, served at
	// /.well-known/did.json.
	HostIdentity *identity.Identity
	Hive         hive.Hive
	// DefaultDir resolves identities over the network.
	DefaultDir identity.Directory
	// HiveDir resolves hive-hosted identities locally before falling back to
	// DefaultDir. Only privileged services that do auth may use it.
	HiveDir identity.Directory
	// Identity serves hive identities' DID documents and handles, and the
	// com.atproto.identity methods.
	Identity *habitat_identity.Server

	// Jobs holds pear's durable background jobs, in its database.
	Jobs *jobs.Queue
	// SpaceEvents is where what changes a space announces it; everything
	// that follows from a change listens there.
	SpaceEvents *spaceevents.Dispatcher
	SpacesStore *spaces.Store
	// SpaceStream serves network.habitat.space.subscribe.
	SpaceStream *spacestream.Server
	NotifyStore notify.Store

	// Groups manages Atmosphere Groups spaces, which the generic lifecycle
	// refuses.
	Groups *atgrp.Store
	// Access keeps the access tables in step with every change that can
	// alter who may reach a space, and rebuilds them on demand. It listens only
	// once its Listen is called: pear serve and tasks call it at startup, and
	// pear migrate after the migrations, since older Go migrations write
	// records before the access tables exist.
	Access *access.Projector
	// AccessQueries answers who may reach which space from the access
	// tables.
	AccessQueries *access.Queries
	Provisioner   *atgrp.Provisioner
	// Relations writes relationspace's relation records.
	Relations relationspace.Policy
	// Enforcer decides access to every space under the space's policy.
	Enforcer      *spacepolicy.Enforcer
	MemberManager *manager.Manager
	// SpaceLifecycle creates, re-policies and deletes spaces under any policy.
	SpaceLifecycle *spacepolicy.Lifecycle

	// OAuthClient is pear's OAuth client to members' PDSes.
	OAuthClient      *pdsoauth.App
	EmailDomainStore *emaildomain.Store
	EmailResolver    *habitat_identity.EmailResolver
	// OAuthServer is pear's own OAuth server, for atproto and MCP clients.
	OAuthServer *oauthserver.OAuthServer
	// Authorize serves the part of OAuthServer's flows a browser visits.
	Authorize *authorize.Service
	// Authenticator establishes who is calling. Handlers ask the caller it
	// returns what it may do.
	Authenticator *authn.Authenticator
	// Delegations verifies the delegation tokens authorizeSpaceSync takes.
	Delegations *authn.DelegationTokenVerifier
	// CredentialRevocations holds the space credentials authorities revoked
	// through notifyCredentialsRevoked; a revoked credential is refused.
	CredentialRevocations *authn.CredentialRevocations
	// ClientMetadata resolves OAuth client metadata and JWKS for verifying
	// client attestations on authorizeSpaceSync.
	ClientMetadata *clientmetadata.Resolver

	// WebhookClient makes the confirmRegistration calls authorizeSpaceSync
	// triggers. Endpoints are caller-supplied, so it only reaches public
	// addresses unless InsecureWebhooks, which also allows http.
	WebhookClient    *http.Client
	InsecureWebhooks bool
	// ForwardClient is the client the Atproto-Proxy service proxy reaches
	// caller-named services with.
	ForwardClient *http.Client
	// PDSForwarding proxies requests for remote identities to their PDS.
	PDSForwarding *forwarding.PDSForwarding
	// BskyAppView is the AppView getProfiles reads Bluesky profiles from;
	// empty uses Bluesky's public one.
	BskyAppView string

	// SearchIndex, SearchIndexer and Searcher are nil when search is off.
	SearchIndex   search.Index
	SearchIndexer *search.Indexer
	Searcher      *search.Searcher
	// SearchConfig stores the collections each org surfaces in search.
	SearchConfig *searchconfig.Store
	// FedSearch searches Habitat records and members' connected apps
	// together.
	FedSearch *fedsearch.Service

	MCPGatewayStore mcpgateway.Store
	// MCPServer is pear's own MCP server.
	MCPServer *mcpserver.Server
	LLMStore  *llmgateway.Store
	// Credentials holds third-party credentials: connections, org clients and
	// their audit trail. The MCP and LLM gateways and the credential XRPC
	// methods use it.
	Credentials *credentials.Store
	// CredentialProviders are the providers Credentials serves.
	CredentialProviders *credentials.Registry

	// UISessions stores the browser sign-in pages' server-side sessions. The
	// UI itself is built by server.Run, so only serve needs its build.
	UISessions session.Store
}

// New builds pear's services from cfg, each from the ones above it. It starts
// nothing: serve, migrate and the tasks decide what runs.
func New(ctx context.Context, cfg Config) (_ *Services, err error) {
	s := &Services{Config: cfg}
	defer func() {
		if err != nil {
			_ = s.Close()
		}
	}()

	// Outbound calls to hosts that callers and org admins choose only reach
	// public addresses, unless a test bed or local development allows its
	// private network.
	outbound := httpx.NewPublicClient()
	if cfg.AllowPrivateNets {
		outbound = httpx.NewClient()
	}
	s.ForwardClient = outbound
	// authorizeSpaceSync confirms registrations with the same client, and
	// accepts http endpoints, when private networks are allowed.
	s.WebhookClient = httpx.NewPublicClient()
	if cfg.AllowPrivateNets {
		s.WebhookClient, s.InsecureWebhooks = outbound, true
	}

	// Storage
	s.DB, err = db.New(cfg.DB)
	if err != nil {
		return nil, fmt.Errorf("setup database: %w", err)
	}
	// Requires the migrations (run by `pear migrate`) to have created the
	// table, so a store that would fail every Put fails here instead.
	kv, err := keyval.New(ctx, s.DB)
	if err != nil {
		return nil, fmt.Errorf("setup keyval store: %w", err)
	}
	secretKV, err := keyval.NewEncrypted(kv, cfg.CredentialKey)
	if err != nil {
		return nil, fmt.Errorf("setup encrypted keyval store: %w", err)
	}
	s.BlobBucket, err = blob.OpenBucket(ctx, cfg.BlobBucket)
	if err != nil {
		return nil, fmt.Errorf("open blob bucket: %w", err)
	}
	s.BlobStore = spaces.NewBlobStore(s.BlobBucket)
	// On Postgres, a few connections LISTEN, so a job starts when its insert
	// commits and subscribe streams wake when events are numbered, on every
	// pear instance and with no polling. --db must therefore reach Postgres
	// with session semantics.
	s.ListenPool, err = db.ListenPool(ctx, cfg.DB)
	if err != nil {
		return nil, fmt.Errorf("setup listen connections: %w", err)
	}

	// Identity: the host's keys, the hive, and the directories DIDs are
	// resolved through.
	s.HostKey = cfg.HostKey
	// The host's KEM key keys commit MACs for repo owners on external PDSes
	// (habitat-managed owners use their own hive KEM key). It is derived
	// from the host key, so it needs no secret of its own.
	hostKEMKey, err := spacecommit.DeriveKEMKey(s.HostKey)
	if err != nil {
		return nil, fmt.Errorf("derive host kem key: %w", err)
	}
	hv, err := hive.NewHive(cfg.HiveDomain, cfg.Domain, s.DB)
	if err != nil {
		return nil, fmt.Errorf("setup hive (identity service for org): %w", err)
	}
	// did:web:*.test identities (the passthrough login's) sign with a key
	// derived from the host key.
	s.Hive = habitat_identity.NewTestHive(hv, s.HostKey)
	s.KEMKeys = spacecommit.NewKEMKeys(hostKEMKey, s.Hive)
	s.DefaultDir = habitat_identity.NewTestDirectory(
		habitat_identity.NewDirectory(cfg.PLCURL), s.HostKey, cfg.Domain,
	)
	// The hive is tried first, since it resolves DIDs under our own domain
	// locally; resolving them over the network would have this server call
	// itself. Its handle lookups don't fall through for every miss, so .test
	// handles are resolved before reaching it.
	s.HiveDir = habitat_identity.NewTestDirectory(
		habitat_identity.NewWrappedDirectory(s.Hive, s.DefaultDir), s.HostKey, cfg.Domain,
	)
	hostPublicKey, err := s.HostKey.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("get host public key: %w", err)
	}
	hostKEMPublicKey, err := hostKEMKey.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("get host kem public key: %w", err)
	}
	// The host resolves like any other space authority: #atproto signs its
	// space credentials and #atproto_pds is where its spaces are served.
	s.HostIdentity = did.Web(cfg.Domain).
		AtprotoKey(hostPublicKey.Multibase()).
		ATProtoKEMKey(hostKEMPublicKey.Multibase()).
		HabitatKey(hostPublicKey.Multibase()).
		Atgrp(cfg.Origin()).
		ATProtoPDS(cfg.Origin()).
		Build()

	// Jobs and space events. What changes a space announces it on
	// SpaceEvents, in the change's transaction; every listener below runs
	// from a job once the change is committed. Each job's worker is added
	// at the end, once what it uses is built.
	s.Jobs, err = jobs.New(s.DB,
		jobs.WithListenPool(s.ListenPool),
		// The credential store's upkeep; its workers are added below.
		jobs.WithPeriodicJob(10*time.Minute, func() river.JobArgs {
			return credentials.RefreshIdleArgs{}
		}),
		// Daily, and also when an instance starts leading, once per day,
		// so restarts more frequent than daily cannot starve them.
		jobs.WithPeriodicJobOnStart(24*time.Hour, func() river.JobArgs {
			return credentials.ReencryptArgs{}
		}),
		jobs.WithPeriodicJobOnStart(24*time.Hour, func() river.JobArgs {
			return credentials.PruneEventsArgs{}
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("setup job queue: %w", err)
	}
	s.SpaceEvents = spaceevents.New(s.Jobs)
	s.SpacesStore = spaces.NewStore(s.DB.WithContext(ctx), s.Hive, s.SpaceEvents)
	// The event log numbers its events after each change that adds one,
	// which wakes subscribe streams.
	s.SpacesStore.Events().Listen(s.SpaceEvents)
	s.SpaceBlobs = spaces.NewSpaceBlobs(s.SpacesStore, s.BlobStore)
	s.NotifyStore = notify.NewStore(s.DB)
	// Syncers registered through authorizeSpaceSync are sent
	// notifySpaceUpdate as queued jobs.
	notify.NewNotifier(s.NotifyStore, s.Jobs).Listen(s.SpaceEvents)
	// A write to a space hosted elsewhere is announced to the space's
	// authority, and a notifyRepoUpdate from an external writer is followed
	// by a fetch of its records.
	repoupdate.NewQueue(s.Jobs).Listen(s.SpaceEvents)
	remotesync.NewQueue(s.Jobs).Listen(s.SpaceEvents)

	// Groups, permissions and space policies
	s.Groups = atgrp.NewStore(s.DB, s.SpacesStore)
	s.Provisioner = atgrp.NewProvisioner(s.DB, s.SpacesStore, s.Hive)
	s.AccessQueries = access.NewQueries(s.DB)
	accessIn := func(tx *gorm.DB) relationspace.AccessChecker {
		return s.AccessQueries.WithTx(tx)
	}
	s.Relations = relationspace.New(accessIn, s.SpacesStore)
	memberStore := memberspace.NewStore(s.DB, s.SpaceEvents)
	policyRegistry, enforcer, err := policies.NewHosted(
		s.SpacesStore, memberStore, accessIn,
		managedspace.NewClient(s.DefaultDir, s.Hive, httpx.NewPublicClient()),
		s.Groups,
		cfg.HostDID(),
	)
	if err != nil {
		return nil, err
	}
	s.Enforcer = enforcer
	// The access tables are written in the transaction of each change that
	// can alter them, so a committed change is never seen without its grants.
	// Each command registers its listeners once the schema is current: see
	// Services.Access.
	s.Access = access.NewProjector(s.SpacesStore, policyRegistry,
		func(tx *gorm.DB) access.GroupRoles { return s.Groups.WithTx(tx) }, s.SpaceEvents)
	s.MemberManager = manager.NewManager(
		s.DB, s.SpacesStore, memberStore,
		memberspace.NewPublisher(s.SpacesStore, memberStore),
	)
	s.SpaceLifecycle = spacepolicy.NewLifecycle(s.DB, s.SpacesStore, policyRegistry)
	s.SpaceStream = spacestream.NewServer(s.SpacesStore, s.Enforcer, s.SpacesStore.Events())

	// Sign-in: pear's OAuth client to members' PDSes, the login providers,
	// and pear's own OAuth server, which the atproto and MCP endpoints share.
	s.OAuthClient, err = pdsoauth.NewApp(
		pdsoauth.Config{
			ClientID:    cfg.ClientURI + "/client-metadata.json",
			ClientURI:   cfg.ClientURI,
			CallbackURL: cfg.Origin() + signin.CallbackPath,
			Secret:      cfg.OAuthClientSecret,
		},
		pdsoauth.NewStore(
			secretKV.Namespace("pds_oauth_sessions"),
			kv.Namespace("pds_oauth_sessions"),
			kv.Namespace("pds_oauth_requests"),
		),
		s.DefaultDir,
	)
	if err != nil {
		return nil, fmt.Errorf("setup oauth client: %w", err)
	}
	pdsClients, err := pdsoauth.NewHttpClientFactory(s.OAuthClient)
	if err != nil {
		return nil, fmt.Errorf("setup PDS client factory: %w", err)
	}
	s.EmailDomainStore = emaildomain.NewStore(s.DB)
	s.EmailResolver = habitat_identity.NewEmailResolver(
		s.DB, s.EmailDomainStore, s.Hive,
	)
	// An identity minted for an email gets its inbox with it, so groups can
	// invite its owner before they first sign in.
	s.EmailResolver.Spaces = func(tx *gorm.DB) habitat_identity.SpaceCreator {
		return s.SpaceLifecycle.WithTx(tx)
	}
	logins := &login.Router{
		Pds:        login.NewPDSProvider(s.OAuthClient),
		EmailStore: s.EmailDomainStore,
		// Handles ending in .test sign in without authentication. The TLD is
		// reserved and never resolves publicly, so this only affects dev/test.
		Passthrough: login.NewPassthroughProvider(cfg.Origin() + signin.CallbackPath),
		Directory:   s.HiveDir,
		Groups:      s.Groups,
	}
	if cfg.Google.ClientID != "" && cfg.Google.Secret != "" {
		logins.Google, err = login.NewGoogleProvider(
			cfg.Google.ClientID,
			cfg.Google.Secret,
			cfg.Origin()+signin.CallbackPath,
			secretKV.Namespace("google_credentials"),
			kv.Namespace("login"),
		)
		if err != nil {
			return nil, fmt.Errorf("setup google login provider: %w", err)
		}
		slog.InfoContext(ctx, "google login provider enabled")
	}
	// The providers an app may request credentials of at sign-in are the ones
	// the credential store serves.
	hosts := cfg.SourceHosts
	providers := append(
		google.Providers(google.Config{
			Host: hosts.Google, Directory: cfg.CredentialGoogleDirectory,
		}),
		slack.New(slack.Config{Host: hosts.Slack}),
		notion.New(notion.Config{Host: hosts.Notion}),
		salesforce.New(salesforce.Config{Host: hosts.Salesforce}),
		gong.New(gong.Config{Host: hosts.Gong}),
		github.New(github.Config{WebHost: hosts.GitHubWeb, APIHost: hosts.GitHubAPI}),
		genericapikey.New(), mcp.New(),
		openai.New(), anthropic.New(), gemini.New(), ollama.New(),
	)
	if cfg.CredentialTestProviders {
		providers = append(providers, fakechat.New())
	}
	credentialRegistry, err := credentials.NewRegistry(providers...)
	if err != nil {
		return nil, fmt.Errorf("setup credential providers: %w", err)
	}
	s.CredentialProviders = credentialRegistry
	// The store for third-party credentials. Member connections need the
	// member to still be in the org, which Groups answers. Sources are
	// public hosts, except for pear's own consumers, which use outbound;
	// with AllowPrivateNets, apps' requests may reach private hosts too.
	external := httpx.NewPublicClient()
	if cfg.AllowPrivateNets {
		external = outbound
	}
	if gh := cfg.CredentialGitHub; gh.ClientID != "" && gh.ClientSecret == "" {
		slog.WarnContext(ctx, "GitHub can't be connected: its App has no client secret")
	}
	s.Credentials, err = credentials.NewStore(
		s.DB,
		cfg.CredentialSealer,
		secretKV,
		credentialRegistry,
		credentials.WithMembership(s.Groups),
		credentials.WithClients(habitatCredentialClients(cfg)),
		credentials.WithHTTPClients(external, outbound),
	)
	if err != nil {
		return nil, fmt.Errorf("setup credential store: %w", err)
	}

	// Signing in and authorizing apps. The atproto and MCP endpoints sign people
	// in through these same providers, landing back at the one /oauth-callback
	// they are registered with. All of it needs privileged access to look up
	// hive identities, and shares one namespace.
	oauthKV := kv.Namespace("oauth")
	oauthMeter := otel.Meter("habitat-meter")
	people, err := signin.New(
		logins, s.HiveDir, s.EmailResolver, s.Groups.IsGroup, oauthKV, oauthMeter, time.Now,
	)
	if err != nil {
		return nil, fmt.Errorf("setup sign-in: %w", err)
	}
	conns := connections.New(
		s.Credentials, credentialRegistry, s.Groups,
		// The server is built below, from conns.
		func(ctx context.Context, clientID string) ([]string, error) {
			return s.OAuthServer.RedirectURIs(ctx, clientID)
		},
		people, oauthKV, cfg.Origin(),
	)
	s.OAuthServer, err = oauthserver.NewOAuthServer(
		cfg.OAuthServerSecret,
		s.HiveDir,
		s.DB,
		oauthKV,
		oauthMeter,
		cfg.Origin(),
		oauthserver.NewJWTBearerStore(cfg.BuiltinApps...),
		oauthserver.Hooks{
			CheckScopes: conns.CheckRequested,
			CheckHint: func(ctx context.Context, hint string) error {
				_, err := people.Resolve(ctx, hint)
				return err
			},
			CodeExchanged: authorize.RecordAppAccess(s.Groups),
		},
		oauthserver.WithOutboundClient(outbound),
	)
	if err != nil {
		return nil, fmt.Errorf("setup oauth server: %w", err)
	}
	s.Authorize, err = authorize.New(
		s.OAuthServer, people, conns, s.Groups, s.Provisioner, s.HiveDir, oauthKV, oauthMeter,
	)
	if err != nil {
		return nil, fmt.Errorf("setup authorization: %w", err)
	}

	// Who is calling. Service auth is accepted for this instance (aud is its
	// DID, or its DID#<service>), or for it as a hosted repo's PDS
	// (<did>#atproto_pds). Space credentials are signed by the space's
	// authority, for an org a hive identity under our own domain. HiveDir
	// resolves both locally instead of this server fetching its own DID
	// documents over the network.
	s.CredentialRevocations = authn.NewCredentialRevocations(
		kv.Namespace("space_credential_revoked"),
	)
	s.Authenticator = authn.NewAuthenticator(
		authn.NewAccess(s.Enforcer, s.AccessQueries, s.Groups),
		s.OAuthServer,
		authn.NewServiceAuthMethod(s.HiveDir, cfg.HostDID(), cfg.Origin()),
		authn.NewSpaceCredentialAuthMethod(s.HiveDir, s.CredentialRevocations),
	)
	// Each delegation token is accepted by authorizeSpaceSync only once.
	s.Delegations = authn.NewDelegationTokenVerifier(
		s.HiveDir, s.HostKey, kv.Namespace("space_delegation_spent"),
	)
	s.ClientMetadata = clientmetadata.NewResolver(clientmetadata.WithClient(outbound))

	// XRPC calls pear forwards go to a host named by a DID the caller chose
	// (a repo's PDS, an Atproto-Proxy service).
	s.PDSForwarding = forwarding.NewPDSForwarding(
		s.Authenticator, pdsClients, s.DefaultDir, outbound,
	)
	s.Identity, err = habitat_identity.NewServer(
		s.Hive, s.Authenticator, s.PDSForwarding, cfg.Domain, s.HostKey,
		habitat_identity.NewDirectory(cfg.PLCURL),
		habitat_identity.WithEmailResolver(s.EmailResolver),
	)
	if err != nil {
		return nil, fmt.Errorf("setup identity server: %w", err)
	}

	// Search, when --meilisearch_url is set. pear opens the index as it is;
	// `pear run reindex` rebuilds it when its settings or embedder change.
	s.SearchConfig = searchconfig.NewStore(s.SpacesStore)
	if cfg.Search.URL != "" {
		s.SearchIndex, err = search.OpenMeilisearch(
			ctx, cfg.Search.URL, cfg.Search.APIKey, cfg.Search.Index,
			cfg.Search.IndexOptions()...,
		)
		if err != nil {
			return nil, fmt.Errorf("setup search index: %w", err)
		}
		// Space events queue search jobs, committed with each change, which
		// pear's job queue works with the indexer.
		s.SearchIndexer = search.NewIndexer(s.SearchIndex, s.SpacesStore, s.AccessQueries,
			search.WithBlobs(s.BlobStore))
		search.NewQueue(s.Jobs).Listen(s.SpaceEvents)
		search.AddWorkers(s.Jobs, s.SearchIndexer)
		s.Searcher = search.NewSearcher(
			s.SearchIndex, s.Groups, s.SpacesStore,
			search.WithCollections(s.SearchConfig),
		)
	}

	// Org-configured MCP servers: custom servers, with their OAuth clients
	// as org clients and members' sign-ins to them as connections, and the
	// servers of credential providers, which members reach with their own
	// connections of the provider. Org admins choose custom servers' URLs,
	// so OAuth discovery and requests to them only reach public addresses
	// unless allowed for development.
	s.MCPGatewayStore, err = mcpgateway.NewStore(
		s.DB,
		s.Credentials,
		credentialRegistry,
		s.Groups,
		outbound,
		cfg.Origin()+mcpgateway.OAuthCallbackPath,
	)
	if err != nil {
		return nil, fmt.Errorf("setup mcp gateway store: %w", err)
	}
	// Org admins choose their connections' base URLs; the credential store
	// calls them with its private client, which only reaches public
	// addresses unless private networks are allowed for a local model
	// server.
	s.LLMStore, err = llmgateway.NewStore(s.DB, s.Credentials, llmgateway.NewModelFactory())
	if err != nil {
		return nil, fmt.Errorf("setup llm gateway store: %w", err)
	}
	// Federated search over Habitat records (when search is on) and members'
	// connected MCP servers, reranked with Cohere when configured.
	fedResolvers := []fedsearch.Resolver{mcpsearch.NewResolver(
		s.MCPGatewayStore, mcpsearch.NewRegistry(mcpsearch.DefaultProviders()...),
	)}
	if s.Searcher != nil {
		fedResolvers = append(fedResolvers, search.NewResolver(s.Searcher, fedSearchSnippetLength))
	}
	var fedOpts []fedsearch.Option
	if cfg.Rerank.APIKey != "" {
		fedOpts = append(fedOpts, fedsearch.WithReranker(reranker.NewCohere(
			cfg.Rerank.URL, cfg.Rerank.APIKey, cfg.Rerank.Model, httpx.NewClient(),
		)))
	}
	s.FedSearch = fedsearch.NewService(secretKV.Namespace("fedsearch"), fedResolvers, fedOpts...)

	// pear's own MCP server. Its OAuth endpoints share OAuthServer's provider
	// and storage, and Authorize's pages, with the atproto endpoints.
	mcpOpts := []mcpserver.Option{
		mcpserver.WithSearch(s.FedSearch),
		mcpserver.WithMeter(otel.Meter("habitat-meter")),
	}
	if cfg.MCPTextOverrides {
		mcpOpts = append(mcpOpts, mcpserver.WithTextOverrides())
	}
	if cfg.Decisions.URL != "" {
		mcpOpts = append(mcpOpts, mcpserver.WithToolSelector(mcpserver.DecisionSelector{
			Chooser: decisions.New(
				cfg.Decisions.URL, cfg.Decisions.APIKey, cfg.Decisions.Model, httpx.NewClient(),
			),
		}))
	}
	s.MCPServer = mcpserver.New(
		s.OAuthServer,
		s.SpacesStore,
		s.Enforcer,
		s.MCPGatewayStore,
		s.SpaceBlobs,
		s.HiveDir,
		cfg.Origin(),
		s.OAuthServer.MCPIssuer(),
		mcpOpts...,
	)

	s.UISessions = webui.KeyvalSessions(kv.Namespace("ui_sessions"))

	// Job workers, now that what they use is built. Webhook endpoints,
	// external writers' PDSes and remote space authorities are all reached
	// like any other public host, unless a test bed's are on its private
	// network.
	jobs.AddWorker(s.Jobs, notify.NewSender(s.NotifyStore, notify.WithWebhookClient(outbound)))
	remoteSync, err := remotesync.New(s.SpacesStore, s.DefaultDir, s.Hive, s.HostKey, outbound)
	if err != nil {
		return nil, fmt.Errorf("setup remote sync: %w", err)
	}
	jobs.AddWorker(s.Jobs, remoteSync)
	jobs.AddWorker(s.Jobs, repoupdate.New(s.SpacesStore, s.DefaultDir, s.Hive, outbound))
	refreshIdle, reencrypt, pruneEvents := s.Credentials.Workers()
	jobs.AddWorker(s.Jobs, refreshIdle)
	jobs.AddWorker(s.Jobs, reencrypt)
	jobs.AddWorker(s.Jobs, pruneEvents)

	return s, nil
}

// Close releases the connections and bucket s holds.
func (s *Services) Close() error {
	var errs []error
	if s.Credentials != nil {
		// Writes the audit events it still buffers.
		errs = append(errs, s.Credentials.Close())
	}
	if s.ListenPool != nil {
		s.ListenPool.Close()
	}
	if s.BlobBucket != nil {
		errs = append(errs, s.BlobBucket.Close())
	}
	return errors.Join(errs...)
}

// fedSearchSnippetLength is about how many words of context each record
// result of a federated search carries: plenty for an agent, as connected
// apps' results carry up to 2000 characters.
const fedSearchSnippetLength = 300

// habitatCredentialClients is Habitat's shared OAuth client for each app whose
// client ID is configured.
func habitatCredentialClients(cfg Config) map[credentials.AppID]credentials.Client {
	clients := map[credentials.AppID]credentials.Client{}
	if g := cfg.CredentialGoogle; g.ClientID != "" {
		clients[google.App] = credentials.Client{ID: g.ClientID, Secrets: map[string]string{
			helpers.ClientSecretKey: g.Secret,
		}}
	}
	if sl := cfg.CredentialSlack; sl.ClientID != "" {
		clients[slack.App] = credentials.Client{ID: sl.ClientID, Secrets: map[string]string{
			helpers.ClientSecretKey: sl.Secret,
			slack.SigningSecretKey:  sl.SigningSecret,
		}}
	}
	if n := cfg.CredentialNotion; n.ClientID != "" {
		clients[notion.App] = credentials.Client{ID: n.ClientID, Secrets: map[string]string{
			helpers.ClientSecretKey: n.Secret,
		}}
	}
	if sf := cfg.CredentialSalesforce; sf.ClientID != "" {
		clients[salesforce.App] = credentials.Client{ID: sf.ClientID, Secrets: map[string]string{
			helpers.ClientSecretKey: sf.Secret,
		}}
	}
	if g := cfg.CredentialGong; g.ClientID != "" {
		clients[gong.App] = credentials.Client{ID: g.ClientID, Secrets: map[string]string{
			helpers.ClientSecretKey: g.Secret,
		}}
	}
	if gh := cfg.CredentialGitHub; gh.ClientID != "" {
		clients[github.App] = credentials.Client{ID: gh.ClientID, Secrets: github.AppSecret{
			PrivateKey: gh.PrivateKey, WebhookSecret: gh.WebhookSecret, Slug: gh.Slug,
			ClientSecret: gh.ClientSecret,
		}.Secrets()}
	}
	return clients
}
