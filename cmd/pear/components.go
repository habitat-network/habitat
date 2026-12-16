package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"github.com/habitat-network/habitat/internal/access"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/genericapikey"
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

	"github.com/riverqueue/river"
	"github.com/urfave/cli/v3"
	"gocloud.dev/blob"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/remotesync"
	"github.com/habitat-network/habitat/internal/repoupdate"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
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
func setupComponents(ctx context.Context, cmd *cli.Command) (*pearapp.App, error) {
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
	credentialSealer, err := parseCredentialKeyset(cmd.String(fCredentialKeyset))
	if err != nil {
		return nil, err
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
	// On Postgres, a few connections LISTEN, so a job starts when its insert
	// commits and subscribe streams wake when events are numbered, on every
	// pear instance and with no polling. They are made on --db, which must
	// therefore reach Postgres with session semantics.
	listenPool, err := db.ListenPool(ctx, cmd.String(fDB))
	if err != nil {
		return nil, fmt.Errorf("setup listen connections: %w", err)
	}
	jobQueue, err := jobs.New(database,
		jobs.WithListenPool(listenPool),
		// The credential store's upkeep; its workers are registered below.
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

	// What changes a space announces it on spaceEvents, in the transaction of
	// the change; everything that follows from a change listens there. Every
	// listener below is asynchronous: it runs from a job once the change is
	// committed. All of them are registered here, before pear serves.
	spaceEvents := spaceevents.New(jobQueue)

	// Syncers registered through authorizeSpaceSync are sent notifySpaceUpdate
	// as queued jobs. Their endpoints are reached like any other public host
	// unless a test bed's syncers are on its private network.
	notifier := notify.NewNotifier(notifyStore, jobQueue)
	notifier.Listen(spaceEvents)
	jobs.AddWorker(
		jobQueue,
		notify.NewSender(notifyStore, notify.WithWebhookClient(outboundClient)),
	)
	// A write to a space hosted elsewhere is announced to the space's
	// authority, and a notifyRepoUpdate from an external writer is followed
	// by a fetch of its records.
	repoupdate.NewQueue(jobQueue).Listen(spaceEvents)
	remotesync.NewQueue(jobQueue).Listen(spaceEvents)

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
		// With Meilisearch configured, the search indexer follows space
		// writes like any other listener.
		searchIndexer = search.NewIndexer(searchIndex, search.WithBlobs(blobStore))
		searchIndexer.Listen(spaceEvents)
	}

	spacesStore := spaces.NewStore(database.WithContext(ctx), hive, spaceEvents)
	// The event log numbers its events after each change that adds one,
	// which wakes subscribe streams (network.habitat.space.subscribe).
	spacesStore.Events().Listen(spaceEvents)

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
	memberStore := memberspace.NewStore(database, spaceEvents)
	policyRegistry, enforcer, err := policies.NewHosted(
		spacesStore, memberStore, permStore,
		managedspace.NewClient(defaultDir, hive, httpx.NewPublicClient()),
		groups,
		syntax.DID("did:web:"+domain),
	)
	if err != nil {
		return nil, err
	}
	// The access tables are written in the transaction of each change that
	// can alter them, so a committed change is never seen without its grants.
	// Its listeners are registered by each command once the schema is current:
	// see App.Access.
	accessProjector := access.NewProjector(spacesStore, policyRegistry,
		func(tx *gorm.DB) access.GroupRoles { return groups.WithTx(tx) }, spaceEvents)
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
	// records from there so subscribe streams carry them; the store wakes
	// the streams as it stores them. Their PDSes come from DID documents, so
	// they are reached like any other caller-chosen host.
	remoteSync, err := remotesync.New(spacesStore, defaultDir, hive, hostKey, outboundClient)
	if err != nil {
		return nil, fmt.Errorf("setup remote sync: %w", err)
	}
	jobs.AddWorker(jobQueue, remoteSync)

	// A repo kept here in a space hosted elsewhere tells that space's authority
	// when it changes; the authority is reached like any other public host
	// unless a test bed's hosts are on a private network.
	jobs.AddWorker(jobQueue, repoupdate.New(spacesStore, defaultDir, hive, outboundClient))

	// The store for third-party credentials. Nothing calls it yet; the MCP
	// and LLM gateways move onto it. Member connections need the member to
	// still be in the org, which groups answers. Sources are public hosts,
	// except for pear's own consumers, which use outboundClient.
	credentialRegistry, err := credentials.NewRegistry(genericapikey.New())
	if err != nil {
		return nil, fmt.Errorf("setup credential providers: %w", err)
	}
	credentialStore, err := credentials.NewStore(
		database,
		credentialSealer,
		encryptedKV,
		credentialRegistry,
		credentials.WithMembership(groups),
		credentials.WithHTTPClients(httpx.NewPublicClient(), outboundClient),
	)
	if err != nil {
		return nil, fmt.Errorf("setup credential store: %w", err)
	}
	refreshIdle, reencrypt, pruneEvents := credentialStore.Workers()
	jobs.AddWorker(jobQueue, refreshIdle)
	jobs.AddWorker(jobQueue, reencrypt)
	jobs.AddWorker(jobQueue, pruneEvents)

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
		accessProjector,
		mcpGatewayStore,
		llmStore,
		pdsForwarding,
		clientmetadata.NewResolver(),
		searchIndex,
		searchIndexer,
		searcher,
		searchConfigStore,
		fedSearch,
		remoteSync,
		jobQueue,
	)
	// With private networks allowed, authorizeSpaceSync confirms registrations
	// with the same client and also accepts http endpoints.
	if allowPrivate {
		app.WebhookClient = outboundClient
	}
	app.ForwardClient = outboundClient
	app.ListenPool = listenPool
	app.Credentials = credentialStore
	return app, nil
}

// parseCredentialKeyset builds the credential store's sealer from the
// --credential_keyset value. Its errors name the flag but never carry the
// value, which is key material.
func parseCredentialKeyset(value string) (*encrypt.Sealer, error) {
	keysetJSON, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("--%s is not valid base64", fCredentialKeyset)
	}
	sealer, err := encrypt.NewSealer(keysetJSON)
	if err != nil {
		return nil, fmt.Errorf(
			"--%s is not a Tink JSON keyset of XChaCha20-Poly1305 keys (generate one with keygen -keyset)",
			fCredentialKeyset,
		)
	}
	return sealer, nil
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
