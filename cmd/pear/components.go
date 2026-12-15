package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/fgastore"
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
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pearapp"
	"github.com/habitat-network/habitat/internal/pearserver"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/reranker"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"

	"github.com/urfave/cli/v3"
	"gocloud.dev/blob"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/remotesync"
	"github.com/habitat-network/habitat/internal/repoupdate"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/spacestream"
)

// searchIndexOptions returns the settings of the search index the flags
// describe.
func searchIndexOptions(cmd *cli.Command) []search.MeilisearchOption {
	embedderURL := cmd.String(fEmbedderURL)
	if embedderURL == "" {
		return nil
	}
	// With an embedder, Meilisearch embeds records and queries itself and
	// searches are hybrid.
	return []search.MeilisearchOption{search.WithEmbedder(search.Embedder{
		URL:           embedderURL,
		APIKey:        cmd.String(fEmbedderAPIKey),
		Model:         cmd.String(fEmbedderModel),
		Dimensions:    int(cmd.Int(fEmbedderDimensions)),
		SemanticRatio: cmd.Float(fSemanticRatio),
		MinScore:      cmd.Float(fSearchMinScore),
	})}
}

// setupComponents builds pear's App from the command's flags. It
// doesn't start anything: the server, migrations and tasks decide what to run.
// No bridge connector exists yet, so its bridge host runs none.
func setupComponents(ctx context.Context, cmd *cli.Command) (*pearapp.App, error) {
	return buildComponents(ctx, cmd, bridge.NewRegistry())
}

// buildComponents is setupComponents with the bridge host running the
// connectors of registry.
func buildComponents(
	ctx context.Context, cmd *cli.Command, registry *bridge.Registry,
) (*pearapp.App, error) {
	meter := otel.Meter("habitat-meter")

	// One client for outbound calls to hosts that callers and org admins
	// choose. It only reaches public addresses, unless a test bed or local
	// development allows its private network.
	allowPrivate := cmd.Bool(fAllowPrivateNets)
	outboundClient := httpx.NewPublicClient()
	if allowPrivate {
		outboundClient = httpx.NewClient()
	}

	// The gorm handle is named database so that db keeps referring to
	// internal/db.
	database, err := db.New(cmd.String(fDB))
	if err != nil {
		return nil, fmt.Errorf("setup database: %w", err)
	}
	fgaStore, err := setupFGA(ctx, cmd)
	if err != nil {
		return nil, fmt.Errorf("setup fga store: %w", err)
	}

	oauthSecret, err := encrypt.ParseKey(cmd.String(fOauthServerSecret))
	if err != nil {
		return nil, fmt.Errorf("parse oauth server secret for login provider: %w", err)
	}

	// Requires the migrations (run by `pear migrate`) to have created the table.
	// Failing here is fatal: a store that silently failed to build would turn
	// every Put into a runtime error later.
	kv, err := keyval.New(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("setup keyval store: %w", err)
	}

	credKey, err := encrypt.ParseKey(cmd.String(fPdsCredEncryptKey))
	if err != nil {
		return nil, fmt.Errorf("load PDS encryption key: %w", err)
	}
	encryptedKV, err := keyval.NewEncrypted(kv, credKey)
	if err != nil {
		return nil, fmt.Errorf("setup encrypted keyval store: %w", err)
	}
	pdsOAuthStore := pdsoauth.NewStore(
		encryptedKV.Namespace("pds_oauth_sessions"),
		kv.Namespace("pds_oauth_sessions"),
		kv.Namespace("pds_oauth_requests"),
	)

	domain := cmd.String(fDomain)
	var clientUri string
	if cmd.String(fPdsOauthClientUri) != "" {
		clientUri = "https://" + cmd.String(fPdsOauthClientUri)
	}
	if clientUri == "" {
		clientUri = "https://" + domain
	}
	hiveDomain := cmd.String(fHiveDomain)
	if hiveDomain == "" {
		hiveDomain = domain
	}

	// Habitat's single host signing key signs delegation tokens and space
	// credentials.
	hostKey, err := atcrypto.ParsePrivateMultibase(cmd.String(fSpaceSigningKey))
	if err != nil {
		return nil, fmt.Errorf("parse space-host signing key: %w", err)
	}
	hive, err := hive.NewHive(hiveDomain, domain, database.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("setup hive (identity service for org): %w", err)
	}
	// did:web:*.test identities (the passthrough login's) sign with a key
	// derived from the host key.
	hive = habitat_identity.NewTestHive(hive, hostKey)
	// Be careful about where this is passed, because only privileged services that are doing auth
	// should be able to fallback to the hive directory implementation
	defaultDir := habitat_identity.NewTestDirectory(
		habitat_identity.NewDirectory(cmd.String(fPlcURL)), hostKey, domain,
	)
	// hive is the base directory (tried first) since it resolves DIDs under our
	// own domain locally; falling back to defaultDir's network resolution first
	// would make this server make an outbound HTTP request back to itself for
	// any locally-hosted DID.
	// The hive's handle lookups don't fall through to defaultDir for every
	// miss, so .test handles are resolved before reaching it.
	hiveDir := habitat_identity.NewTestDirectory(
		habitat_identity.NewWrappedDirectory(hive, defaultDir), hostKey, domain,
	)

	oauthClient, err := pdsoauth.NewApp(
		pdsoauth.Config{
			ClientID:    clientUri + "/client-metadata.json",
			ClientURI:   clientUri,
			CallbackURL: "https://" + domain + "/oauth-callback",
			Secret:      cmd.String(fOauthClientSecret),
		},
		pdsOAuthStore,
		defaultDir,
	)
	if err != nil {
		return nil, fmt.Errorf("setup oauth client: %w", err)
	}
	pdsClientFactory, err := pdsoauth.NewHttpClientFactory(oauthClient)
	if err != nil {
		return nil, fmt.Errorf("setup PDS client factory: %w", err)
	}

	emailDomainStore, err := emaildomain.NewStore(database.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("setup email domain store: %w", err)
	}

	loginRouter := &login.Router{
		Pds:        login.NewPDSProvider(oauthClient),
		EmailStore: emailDomainStore,
	}
	// Handles ending in .test sign in without authentication. The TLD is
	// reserved and never resolves publicly, so this only affects dev/test.
	loginRouter.Passthrough = login.NewPassthroughProvider(
		"https://" + domain + "/oauth-callback",
	)
	loginRouter.Directory = hiveDir
	googleClientID := cmd.String(fGoogleClientID)
	googleClientSecret := cmd.String(fGoogleClientSecret)
	if googleClientID != "" && googleClientSecret != "" {
		googleProvider, err := login.NewGoogleProvider(
			googleClientID,
			googleClientSecret,
			"https://"+domain+"/oauth-callback",
			encryptedKV.Namespace("google_credentials"),
			kv.Namespace("login"),
		)
		if err != nil {
			return nil, fmt.Errorf("setup google login provider: %w", err)
		}
		loginRouter.Google = googleProvider
		slog.InfoContext(ctx, "google login provider enabled")
	}

	// The host's KEM key keys permissioned-repo commit MACs for repo owners on
	// external PDSes (habitat-managed owners use their own hive KEM key
	// instead). It is derived from the host key rather than configured, so it
	// needs no secret of its own, but is a dedicated key all the same.
	hostKEMKey, err := spacecommit.DeriveKEMKey(hostKey)
	if err != nil {
		return nil, fmt.Errorf("derive host kem key: %w", err)
	}

	notifyStore, err := notify.NewStore(database.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("setup notify store: %w", err)
	}
	// Durable background jobs, kept in pear's database. Each job's worker is
	// registered with jobs.AddWorker, once what it uses is built.
	// The bridge's queues and periodic jobs ride on it. River's rescue delay
	// stays at its default: the rescuer leaves a job inside its worker's
	// Timeout alone, so the bridge's long jobs need no longer delay.
	jobQueue, err := jobs.New(database, bridge.QueueOptions()...)
	if err != nil {
		return nil, fmt.Errorf("setup job queue: %w", err)
	}
	// The bridge's workers are registered before anything can write: the
	// observer below inserts bridge jobs in the space writes it watches, and
	// River refuses a job of a kind with no worker. Their host is built
	// further down, once its dependencies exist; a job worked before then
	// fails and is retried.
	var bridgeHost *bridge.Host
	bridge.RegisterWorkers(jobQueue, func() *bridge.Host { return bridgeHost })
	// The bridge's observer keeps groups' identity links indexed and tells
	// the bridge of link and membership changes, in each write's transaction.
	bridgeObserver := bridge.NewObserver(jobQueue)

	// Syncers registered through authorizeSpaceSync are sent notifySpaceUpdate
	// as queued jobs. Their endpoints are reached like any other public host
	// unless a test bed's syncers are on its private network.
	notifier := notify.NewNotifier(notifyStore, jobQueue)
	jobs.AddWorker(
		jobQueue,
		notify.NewSender(notifyStore, notify.WithWebhookClient(outboundClient)),
	)

	// With Meilisearch configured, the search indexer follows space writes
	// like any other syncer, so the spaces store notifies it alongside the
	// registered ones.
	// Subscribe streams (network.habitat.space.subscribe) are woken by every
	// write too.
	spaceEvents := spacestream.NewBroadcaster()
	notifiers := spaces.Notifiers{notifier, spaceEvents}
	blobBucket, err := blob.OpenBucket(ctx, cmd.String(fBlobBucket))
	if err != nil {
		return nil, fmt.Errorf("open blob bucket: %w", err)
	}
	blobStore := spaces.NewBlobStore(blobBucket)

	// pear opens the search index as it is; `pear run reindex` rebuilds it
	// when its settings or the embedder change.
	var searchIndex search.Index
	var searchIndexer *search.Indexer
	if meilisearchURL := cmd.String(fMeilisearchURL); meilisearchURL != "" {
		searchIndex, err = search.OpenMeilisearch(
			ctx,
			meilisearchURL,
			cmd.String(fMeilisearchAPIKey),
			cmd.String(fSearchIndex),
			searchIndexOptions(cmd)...,
		)
		if err != nil {
			return nil, fmt.Errorf("setup search index: %w", err)
		}
		searchIndexer = search.NewIndexer(searchIndex, search.WithBlobs(blobStore))
		notifiers = append(notifiers, searchIndexer)
	}

	// A write to a space hosted elsewhere queues a notifyRepoUpdate job for
	// the space's authority in the write's transaction, and a notifyRepoUpdate
	// from an external writer queues a fetch of its records in its own.
	spacesStore := spaces.NewStore(
		database.WithContext(ctx), notifiers, hive,
		repoupdate.NewQueue(jobQueue), remotesync.NewQueue(jobQueue),
		spaces.WithWriteObserver(bridgeObserver),
	)

	emailResolver := habitat_identity.NewEmailResolver(
		database.WithContext(ctx), emailDomainStore, hive,
	)

	// The MCP endpoints sign users in through this same loginRouter (see
	// OAuthServer.HandleMCPAuthorizeSubmit): whichever login method a user's
	// org configures (PDS, Google, or password) is what an MCP client's login
	// runs too, landing back at the one /oauth-callback those providers are
	// registered with. Identity is resolved through pear's own resolveIdentity
	// endpoint (see api-docs/docs/quickstart.mdx), which
	// already rewrites pear-hosted accounts' PDS pointer to pear itself — so
	// those accounts redirect to pear's own atproto OAuth server, and remote
	// accounts resolve exactly the way any other client following that doc
	// would see them.
	mcpOrigin := "https://" + domain
	groups := atgrp.NewStore(database, spacesStore)
	loginRouter.Groups = groups
	// Group links are written through the observed spaces store, which keeps
	// their index. A Google sign-in to an org attests the member's email.
	identityLinks := bridge.NewLinkStore(database, spacesStore, groups)
	loginRouter.Links = identityLinks

	oauthServer, err := oauthserver.NewOAuthServer(
		oauthSecret,
		loginRouter,
		// OAuth server needs privileged access to lookup hive-hosted identities
		hiveDir,
		database.WithContext(ctx),
		kv.Namespace("oauth"),
		meter,
		"https://"+domain,
		oauthserver.NewJWTBearerStore(
			cmd.StringSlice(fBuiltinApps)...,
		),
		groups,
		atgrp.NewProvisioner(database, spacesStore, hive),
		emailResolver,
		oauthserver.CookieDomain(cmd.String(fLoginHintCookieDomain)),
	)
	if err != nil {
		return nil, fmt.Errorf("setup oauth server: %w", err)
	}

	// Service auth is accepted for this instance (aud is its DID, or its
	// DID#<service>), or for it as a hosted repo's PDS (<did>#atproto_pds).
	// hiveDir resolves the issuer and that audience: an org hosted here
	// resolves locally, where over the network its did:web would point back
	// at ourselves and fail in local dev.
	serviceAuth := authn.NewServiceAuthMethod(
		hiveDir,
		syntax.DID("did:web:"+domain),
		"https://"+domain,
	)

	permStore := perms.NewStore(database, spacesStore, fgaStore, groups)
	credentialRevocations := authn.NewCredentialRevocations(
		kv.Namespace("space_credential_revoked"),
	)
	// Credentials are signed by the space's authority, which for an org is a hive
	// identity under this server's own domain: hiveDir resolves it locally
	// instead of this server fetching its own DID document over the network.
	spaceCredential := authn.NewSpaceCredentialAuthMethod(hiveDir, credentialRevocations)
	memberStore := memberspace.NewStore(database)
	policyRegistry, enforcer, err := policies.NewHosted(
		spacesStore, memberStore, permStore,
		managedspace.NewClient(defaultDir, hive, httpx.NewPublicClient()),
		groups,
		syntax.DID("did:web:"+domain),
	)
	if err != nil {
		return nil, err
	}
	// The bridge gate keeps bridged spaces members only and gives them a kill
	// switch; it leaves every other space type alone.
	bridgeStore := bridge.NewStore(database)
	enforcer = enforcer.WithGate(bridge.NewGate(bridgeStore, groups))
	authenticator := authn.NewAuthenticator(
		authn.NewAccess(enforcer, permStore, groups),
		oauthServer,
		serviceAuth,
		spaceCredential,
	)

	memberManager := manager.NewManager(
		database, spacesStore, permStore, memberStore,
		memberspace.NewPublisher(spacesStore, memberStore),
	)
	spaceLifecycle := spacepolicy.NewLifecycle(
		database, spacesStore, policyRegistry, perms.SpaceCleanup(permStore),
	)
	// An identity minted for an email gets its inbox with it, so groups can
	// invite its owner before they first sign in.
	emailResolver.Spaces = func(tx *gorm.DB) habitat_identity.SpaceCreator {
		return spaceLifecycle.WithTx(tx)
	}

	// The search index keeps its own copy of each space's readers: the host
	// tells it when a suspension or a revocation changes them with no write.
	bridgeDeps := bridge.Deps{
		DB:        database,
		Store:     bridgeStore,
		Spaces:    spacesStore,
		Lifecycle: spaceLifecycle,
		Groups:    groups,
		Members: func(tx *gorm.DB) bridge.MemberLists {
			return memberManager.WithTx(tx)
		},
		// An email at the group's own domain is minted an identity, as a
		// sign-in through the domain would; anything else resolves only
		// through the group's links.
		Resolver:  bridge.NewLinkResolver(identityLinks, emailDomainStore, emailResolver),
		Links:     identityLinks,
		Blobs:     blobStore,
		SecretKey: credKey,
		Relations: permStore,
	}
	if searchIndexer != nil {
		bridgeDeps.ReadersChanged = searchIndexer
	}
	// With the empty registry setupComponents passes, the host creates no
	// connection and runs no job beyond its idle schedule tick. Its workers
	// were registered with the queue above. Members link source accounts by signing in at the source,
	// which sends them back to pear's callback; flows in progress are kept
	// encrypted. Sources are reached like any other caller-chosen host.
	bridgeHost = bridge.NewHost(bridgeDeps, registry, jobQueue).
		WithAccountLinking(bridge.LinkFlowOptions{
			Flows:       encryptedKV,
			CallbackURL: "https://" + domain + pearserver.BridgeLinkCallbackPath,
			HTTPClient:  outboundClient,
		})

	// Store for org-configured MCP servers and members' OAuth tokens for them.
	// Org admins choose the servers' URLs, so OAuth discovery and token
	// requests only reach public addresses unless allowed for development.
	mcpGatewayStore, err := mcpgateway.NewStore(
		database,
		encryptedKV,
		credKey,
		groups,
		outboundClient,
		"https://"+domain+pearserver.MCPOAuthCallbackPath,
		mcpgateway.WithPresetClients(map[mcpgateway.Preset]mcpgateway.PresetClient{
			mcpgateway.PresetGoogleDrive: {
				ID:     cmd.String(fMCPGoogleID),
				Secret: cmd.String(fMCPGoogleSecret),
			},
			mcpgateway.PresetGoogleCloud: {
				ID:     cmd.String(fMCPGoogleID),
				Secret: cmd.String(fMCPGoogleSecret),
			},
			mcpgateway.PresetGoogleCalendar: {
				ID:     cmd.String(fMCPGoogleID),
				Secret: cmd.String(fMCPGoogleSecret),
			},
			mcpgateway.PresetGmail: {
				ID:     cmd.String(fMCPGoogleID),
				Secret: cmd.String(fMCPGoogleSecret),
			},
			mcpgateway.PresetSlack: {
				ID:     cmd.String(fMCPSlackID),
				Secret: cmd.String(fMCPSlackSecret),
			},
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("setup mcp gateway store: %w", err)
	}

	// Org admins choose their connections' base URLs, so pear only calls
	// public addresses, unless private networks are allowed for a local model
	// server.
	llmStore, err := llmgateway.NewStore(
		database,
		credKey,
		llmgateway.NewModelFactory(outboundClient),
	)
	if err != nil {
		return nil, fmt.Errorf("setup llm gateway store: %w", err)
	}

	// XRPC calls pear forwards go to a host named by a DID the caller chose
	// (a repo's PDS, an Atproto-Proxy service).
	pdsForwarding := forwarding.NewPDSForwarding(
		authenticator,
		pdsClientFactory,
		defaultDir,
		outboundClient,
	)

	searchConfigStore := searchconfig.NewStore(spacesStore)
	var searcher *search.Searcher
	if searchIndex != nil {
		searcher = search.NewSearcher(
			searchIndex, groups, spacesStore,
			search.WithCollections(searchConfigStore),
		)
	}

	fedSearch, err := setupFedSearch(cmd, encryptedKV, searcher, mcpGatewayStore)
	if err != nil {
		return nil, err
	}

	// External writers (members on their own PDSes) only notifyRepoUpdate;
	// the remote syncer works the fetch job each one queues, pulling their
	// records from there so subscribe streams carry them, and wakes the
	// streams as it stores them. Their PDSes come from DID documents, so
	// they are reached like any other caller-chosen host.
	remoteSync, err := remotesync.New(
		spacesStore, defaultDir, hive, hostKey, outboundClient, spaceEvents,
	)
	if err != nil {
		return nil, fmt.Errorf("setup remote sync: %w", err)
	}
	jobs.AddWorker(jobQueue, remoteSync)

	// A repo kept here in a space hosted elsewhere tells that space's authority
	// when it changes; the authority is reached like any other public host
	// unless a test bed's hosts are on a private network.
	jobs.AddWorker(jobQueue, repoupdate.New(spacesStore, defaultDir, hive, outboundClient))

	app := pearapp.New(
		database,
		domain,
		hiveDomain,
		mcpOrigin,
		oauthClient,
		hive,
		defaultDir,
		hiveDir,
		pdsClientFactory,
		emailDomainStore,
		hostKey,
		hostKEMKey,
		notifyStore,
		notifier,
		blobBucket,
		blobStore,
		spacesStore,
		emailResolver,
		oauthServer,
		serviceAuth,
		permStore,
		enforcer,
		authenticator,
		credentialRevocations,
		kv.Namespace("space_delegation_spent"),
		memberManager,
		spaceLifecycle,
		groups,
		mcpGatewayStore,
		llmStore,
		pdsForwarding,
		clientmetadata.NewResolver(),
		searchIndex,
		searchIndexer,
		searcher,
		searchConfigStore,
		fedSearch,
		spaceEvents,
		remoteSync,
		jobQueue,
	)
	// With private networks allowed, authorizeSpaceSync confirms registrations
	// with the same client and also accepts http endpoints.
	if allowPrivate {
		app.WebhookClient = outboundClient
	}
	app.ForwardClient = outboundClient
	app.Bridge = bridgeHost
	// Discovery re-checks every space it lists with the gated enforcer every
	// read goes through.
	app.BridgeDiscovery = bridge.NewDiscovery(bridgeStore, groups, enforcer)
	app.LoginRouter = loginRouter
	return app, nil
}

// fedSearchSnippetLength is about how many words of context each record
// result of a federated search carries: plenty for an agent, as connected
// apps' results carry up to 2000 characters.
const fedSearchSnippetLength = 300

// setupFedSearch builds the federated search over Habitat records (when
// searcher is set) and members' connected MCP servers, reranked with Cohere
// when --rerank_api_key is set.
func setupFedSearch(
	cmd *cli.Command,
	encryptedKV keyval.EncryptedStore,
	searcher *search.Searcher,
	mcpGatewayStore mcpgateway.Store,
) (*fedsearch.Service, error) {
	resolvers := []fedsearch.Resolver{mcpsearch.NewResolver(
		mcpGatewayStore, mcpsearch.NewRegistry(mcpsearch.DefaultProviders()...),
	)}
	if searcher != nil {
		resolvers = append(resolvers, search.NewResolver(searcher, fedSearchSnippetLength))
	}
	var opts []fedsearch.Option
	if key := cmd.String(fRerankAPIKey); key != "" {
		model := cmd.String(fRerankModel)
		if model == "" {
			return nil, fmt.Errorf("--%s is required when --%s is set", fRerankModel, fRerankAPIKey)
		}
		opts = append(opts, fedsearch.WithReranker(
			reranker.NewCohere(cmd.String(fRerankURL), key, model, httpx.NewClient()),
		))
	}
	return fedsearch.NewService(encryptedKV.Namespace("fedsearch"), resolvers, opts...), nil
}

func setupFGA(ctx context.Context, cmd *cli.Command) (fgastore.Store, error) {
	dsn := cmd.String(fDB)
	// Share the main Postgres database for FGA when one is configured; only fall
	// back to a separate SQLite file when the main store is SQLite.
	if db.ParseDialect(dsn) == db.Postgres {
		dsn, err := db.EnsureUTF8ClientEncoding(dsn)
		if err != nil {
			return nil, err
		}
		fga, err := fgastore.NewPostgres(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("setup fga store with postgres: %w", err)
		}
		return fga, nil
	}
	// Use a separate SQLite file for FGA to avoid lock conflicts between
	// mattn/go-sqlite3 (used by GORM) and modernc.org/sqlite (used by OpenFGA).
	// Strip the "sqlite://" scheme (as internal/db does) so we hand OpenFGA a
	// plain filesystem path rather than a URI it parses as a host.
	fgaPath := strings.TrimPrefix(cmd.String(fDB), "sqlite://") + ".fga.db"
	fga, err := fgastore.NewSQLite(ctx, fgaPath)
	if err != nil {
		return nil, fmt.Errorf("setup fga sqlite store %q: %w", fgaPath, err)
	}
	return fga, nil
}
