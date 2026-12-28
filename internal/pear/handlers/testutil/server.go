package testutil

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/gorilla/mux"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/credentials"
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
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/jobs/jobstest"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpsearch"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/routes"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/spacestream"
	"github.com/habitat-network/habitat/internal/utils"
)

// TestServer serves pear's handlers over services built for tests, along with
// the backing stores they share, so tests can seed or inspect data directly.
type TestServer struct {
	// Server routes requests to pear's handlers, as pear does.
	Server http.Handler
	// Services is what the handlers are given.
	Services *services.Services

	// verifiers authenticate requests, by method. See WithVerifier.
	verifiers map[authn.ValidatorMethod]authn.Verifier
	// Relations writes relationspace's relation records.
	Relations relationspace.Policy
	// AccessQueries answers who holds what on which space.
	AccessQueries *access.Queries
	// CredentialRevocations is where notifyCredentialRevoked stores jtis.
	CredentialRevocations *authn.CredentialRevocations
	SpaceStore            *spaces.Store
	// RepoUpdates records the notifyRepoUpdate calls the default SpaceStore
	// queues for writes to spaces hosted elsewhere.
	RepoUpdates    *spaces_testutil.RepoUpdateLog
	MemberManager  *manager.Manager
	SpaceLifecycle *spacepolicy.Lifecycle
	NotifyStore    notify.Store
	// WebhookClient confirms registrations; the default reaches loopback so
	// tests can use httptest servers as endpoints.
	WebhookClient *http.Client
	// BskyAppView is where getProfiles reads Bluesky profiles. The default
	// refuses connections, so tests never reach the real AppView.
	BskyAppView string
	Hive        hive.Hive
	HostKey     atcrypto.PrivateKeyExportable
	// HostKEMKey keys commit MACs for repo owners hive does not manage;
	// derived from HostKey unless set.
	HostKEMKey       *atcrypto.PrivateKeyP256
	DB               *gorm.DB
	McpGatewayStore  mcpgateway.Store
	PDSForwarding    *forwarding.PDSForwarding
	EmailDomainStore *emaildomain.Store
	Directory        identity.Directory
	// SearchIndex backs searchRecords; search is off when it is nil.
	SearchIndex search.Index
	// searchIndexing indexes the server's writes into SearchIndex from jobs,
	// as pear does. See WithSearchIndexing.
	searchIndexing bool
	// credentialClient sends apps' requests through the credential store.
	// See WithCredentialClient.
	credentialClient *http.Client
	// queue works the jobs of the default SpaceStore's events; nil when a
	// SpaceStore was given.
	queue *jobs.Queue
	// LLMStore holds each org's LLM connections; its models come from the
	// factory given to WithLLMModelFactory, by default one that fails.
	LLMStore *llmgateway.Store
	// llmModels builds the models LLMStore calls.
	llmModels llmgateway.ModelFactory
	// credentialClients are Habitat's own OAuth clients; see
	// WithCredentialClients.
	credentialClients map[credentials.AppID]credentials.Client
	// SearchConfig stores the collections each org surfaces in search.
	SearchConfig *searchconfig.Store
	// Enforcer decides space access under each space's policy.
	Enforcer *spacepolicy.Enforcer
}

// WithVerifier authenticates requests presenting method's credential with
// verifier. What the caller it returns may do is checked against the
// server's real policies. A method given no verifier is not offered; with no
// verifier at all, every request is the default owner account's, an OAuth
// session where the handler takes one and service auth where it does not.
func WithVerifier(method authn.ValidatorMethod, verifier authn.Verifier) utils.Opt[TestServer] {
	return func(o *TestServer) {
		if o.verifiers == nil {
			o.verifiers = make(map[authn.ValidatorMethod]authn.Verifier)
		}
		o.verifiers[method] = verifier
	}
}

// The Slack app test servers connect Slack workspaces with.
const (
	SlackClientID      = "slack-client"
	SlackClientSecret  = "slack-client-secret"
	SlackSigningSecret = "slack-signing-secret"
)

// WithCredentialClient sends the requests apps make through the credential
// store with c, so tests can point a provider's host at an httptest server.
// The default store refuses private hosts, as pear does.
func WithCredentialClient(c *http.Client) utils.Opt[TestServer] {
	return func(o *TestServer) { o.credentialClient = c }
}

func WithHostKey(key atcrypto.PrivateKeyExportable) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.HostKey = key
	}
}

func WithHive(have hive.Hive) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.Hive = have
	}
}

func WithDB(db *gorm.DB) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.DB = db
	}
}

func WithSpaceStore(store *spaces.Store) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.SpaceStore = store
	}
}

func WithNotifyStore(store notify.Store) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.NotifyStore = store
	}
}

// WithSearchIndex turns search on, over index.
func WithSearchIndex(index search.Index) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.SearchIndex = index
	}
}

// WithSearchIndexing indexes what the server's default SpaceStore writes into
// the index given to WithSearchIndex, from jobs as pear does, so a test
// searches what the indexer made instead of seeding the index by hand. Call
// WaitForSearch before searching for a change.
func WithSearchIndexing() utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.searchIndexing = true
	}
}

// WithLLMModelFactory sets the models LLM connections call, so tests don't
// reach a real provider.
func WithLLMModelFactory(factory llmgateway.ModelFactory) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.llmModels = factory
	}
}

// WithCredentialClients sets Habitat's own OAuth client for each app, as
// pear's credential_* flags do. By default there are none.
func WithCredentialClients(clients map[credentials.AppID]credentials.Client) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.credentialClients = clients
	}
}

func WithPDSForwarding(f *forwarding.PDSForwarding) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.PDSForwarding = f
	}
}

// WithBskyAppView points getProfiles at an AppView, such as an httptest
// server.
func WithBskyAppView(url string) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.BskyAppView = url
	}
}

// WithDirectory supplies the identity directory the server resolves members'
// identities through.
func WithDirectory(dir identity.Directory) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.Directory = dir
	}
}

// NewTestServer returns a PearServer wired with throwaway storage, along with
// the stores backing it so tests can seed or inspect records directly. Only
// options are applied if provided; dependencies are otherwise created fresh.
// A generated host key is used by default so delegation-token and
// credential-signing handlers can be exercised.
func NewTestServer(t *testing.T, opts ...utils.Opt[TestServer]) *TestServer {
	t.Helper()

	ts := utils.ResolveOptions(TestServer{}, opts)
	if ts.verifiers == nil {
		ts.verifiers = map[authn.ValidatorMethod]authn.Verifier{
			authn.ValidatorMethodOAuth: &authntest.Verifier{
				Caller: authn.Account{DID: owner},
			},
			authn.ValidatorMethodServiceAuth: &authntest.Verifier{
				Caller: authn.Service{DID: owner},
			},
		}
	}
	if ts.HostKey == nil {
		key, err := atcrypto.GeneratePrivateKeyK256()
		require.NoError(t, err)
		ts.HostKey = key
	}
	if ts.HostKEMKey == nil {
		kemKey, err := spacecommit.DeriveKEMKey(ts.HostKey)
		require.NoError(t, err)
		ts.HostKEMKey = kemKey
	}
	if ts.DB == nil {
		ts.DB = pear_testutil.NewPearDB(t)
	}
	if ts.Hive == nil {
		hiveRep, err := hive.NewHive("example.com", "pear.example.com", ts.DB)
		require.NoError(t, err)
		ts.Hive = hiveRep
	}
	require.False(t, ts.searchIndexing && ts.SearchIndex == nil,
		"WithSearchIndexing needs WithSearchIndex")
	var events *spaceevents.Dispatcher
	if ts.SpaceStore == nil {
		ts.RepoUpdates = &spaces_testutil.RepoUpdateLog{}
		// As in pear, the store's event log numbers events and wakes
		// subscribe streams from the dispatch jobs of the store's events.
		queue, err := jobs.New(ts.DB, jobs.WithPollInterval(100*time.Millisecond))
		require.NoError(t, err)
		ts.queue = queue
		events = spaceevents.New(queue)
		ts.SpaceStore = spaces_testutil.NewTestStore(
			t,
			spaces_testutil.WithEvents(events),
			spaces_testutil.WithListener(ts.RepoUpdates.Listen),
			spaces_testutil.WithDB(ts.DB),
			spaces_testutil.WithLocalIdentities(ts.Hive),
		)
		ts.SpaceStore.Events().Listen(events)
	}
	if ts.NotifyStore == nil {
		ts.NotifyStore = notify.NewStore(ts.DB)
	}
	blobStore := spaces_testutil.NewTestBlobStore(t)

	ts.AccessQueries = access.NewQueries(ts.DB)
	accessIn := func(tx *gorm.DB) relationspace.AccessChecker {
		return ts.AccessQueries.WithTx(tx)
	}
	ts.Relations = relationspace.New(accessIn, ts.SpaceStore)
	memberStore := memberspace.NewStore(ts.DB, events)
	ss := manager.NewManager(
		ts.DB, ts.SpaceStore, memberStore, memberspace.NewPublisher(ts.SpaceStore, memberStore),
	)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	registry, enforcer, err := policies.NewHosted(
		ts.SpaceStore,
		memberStore,
		accessIn,
		managedspace.Disabled{},
		groups,
		org,
	)
	require.NoError(t, err)
	if ts.queue != nil {
		// As in pear, the access tables follow each change in its transaction,
		// and search indexes from jobs committed with it.
		access.NewProjector(ts.SpaceStore, registry,
			func(tx *gorm.DB) access.GroupRoles { return groups.WithTx(tx) }, events).Listen()
		if ts.searchIndexing {
			search.NewQueue(ts.queue).Listen(events)
			search.AddWorkers(ts.queue, search.NewIndexer(
				ts.SearchIndex, ts.SpaceStore, access.NewQueries(ts.DB),
			))
		}
		jobstest.Run(t, ts.queue)
	}
	lifecycle := spacepolicy.NewLifecycle(ts.DB, ts.SpaceStore, registry)

	ts.MemberManager = ss
	ts.SpaceLifecycle = lifecycle
	ts.Enforcer = enforcer

	// Over the server's own database, so servers sharing it share state.
	kv, err := keyval.New(t.Context(), ts.DB)
	require.NoError(t, err)
	encKV, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	// The providers pear serves, and the test-only fake chat source's.
	credentialRegistry, err := credentials.NewRegistry(append(
		google.Providers(google.Config{}),
		slack.New(slack.Config{}), notion.New(notion.Config{}),
		salesforce.New(salesforce.Config{}), gong.New(gong.Config{}), github.New(github.Config{}),
		genericapikey.New(), mcp.New(),
		openai.New(), anthropic.New(), gemini.New(), ollama.New(),
		fakechat.New(),
	)...)
	require.NoError(t, err)
	credentialOpts := []credentials.Option{
		credentials.WithMembership(groups),
		credentials.WithClients(ts.credentialClients),
	}
	if ts.credentialClient != nil {
		credentialOpts = append(credentialOpts,
			credentials.WithHTTPClients(ts.credentialClient, ts.credentialClient))
	}
	creds, err := credentials.NewStore(
		ts.DB, encrypt.TestSealer(t), encKV, credentialRegistry, credentialOpts...,
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	mcpGatewayStore, err := mcpgateway.NewStore(
		ts.DB,
		creds,
		credentialRegistry,
		atgrp.NewStore(ts.DB, ts.SpaceStore),
		http.DefaultClient,
		MCPOAuthCallbackURL,
	)
	require.NoError(t, err)
	ts.McpGatewayStore = mcpGatewayStore

	if ts.llmModels == nil {
		ts.llmModels = func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
			return nil, errors.New("no model factory configured")
		}
	}
	ts.LLMStore, err = llmgateway.NewStore(ts.DB, creds, ts.llmModels)
	require.NoError(t, err)

	if ts.PDSForwarding == nil {
		// Default forwarding points nowhere; getSession's remote-identity path
		// forwards to a caller's real PDS, which tests exercise by injecting
		// their own forwarding via WithPDSForwarding.
		ts.PDSForwarding = forwarding.NewPDSForwarding(
			authn.NewAuthenticator(nil, ts.verifiers[authn.ValidatorMethodOAuth], nil, nil),
			pdsoauth.NewDummyClientFactory("http://127.0.0.1:1"),
			pdsoauth.NewDummyDirectory("http://127.0.0.1:1"),
			httpx.NewClient(),
		)
	}

	if ts.Directory == nil {
		// Empty by default: most tests never register a notify subscriber, and
		// a resolution attempt against it should fail rather than hit the
		// network. Tests that do register one supply their own via
		// WithDirectory.
		ts.Directory = identity.NewMockDirectory()
	}

	ts.EmailDomainStore = emaildomain.NewStore(ts.DB)

	ts.SearchConfig = searchconfig.NewStore(ts.SpaceStore)
	var searcher *search.Searcher
	if ts.SearchIndex != nil {
		searcher = search.NewSearcher(
			ts.SearchIndex, groups, ts.SpaceStore, search.WithCollections(ts.SearchConfig),
		)
	}

	// Over the server's own database too, so a cursor works on any server
	// sharing it.
	fedResolvers := []fedsearch.Resolver{mcpsearch.NewResolver(
		mcpGatewayStore, mcpsearch.NewRegistry(mcpsearch.DefaultProviders()...),
	)}
	if searcher != nil {
		fedResolvers = append(fedResolvers, search.NewResolver(searcher, 0))
	}
	fedSearch := fedsearch.NewService(encKV.Namespace("fedsearch"), fedResolvers)
	t.Cleanup(fedSearch.Wait)

	ts.CredentialRevocations = authn.NewCredentialRevocations(
		kv.Namespace("space_credential_revoked"),
	)
	authenticator := authn.NewAuthenticator(
		authn.NewAccess(enforcer, ts.AccessQueries, groups),
		ts.verifiers[authn.ValidatorMethodOAuth],
		ts.verifiers[authn.ValidatorMethodServiceAuth],
		ts.verifiers[authn.ValidatorMethodSpaceCredential],
	)
	// Only the fields the handlers read; the rest of pear's services aren't
	// needed here.
	hiveDir := habitat_identity.NewWrappedDirectory(ts.Hive, ts.Directory)
	ts.Services = &services.Services{
		Config:                services.Config{Domain: "pear.example.com"},
		DB:                    ts.DB,
		Authenticator:         authenticator,
		CredentialRevocations: ts.CredentialRevocations,
		Delegations: authn.NewDelegationTokenVerifier(
			hiveDir, ts.HostKey, kv.Namespace("space_delegation_spent"),
		),
		DefaultDir: ts.Directory,
		// Like pear's own, resolving managed identities through the hive first.
		HiveDir:             hiveDir,
		Hive:                ts.Hive,
		HostKey:             ts.HostKey,
		KEMKeys:             spacecommit.NewKEMKeys(ts.HostKEMKey, ts.Hive),
		BlobStore:           blobStore,
		SpaceBlobs:          spaces.NewSpaceBlobs(ts.SpaceStore, blobStore),
		SpacesStore:         ts.SpaceStore,
		SpaceStream:         spacestream.NewServer(ts.SpaceStore, enforcer, ts.SpaceStore.Events()),
		AccessQueries:       ts.AccessQueries,
		Relations:           ts.Relations,
		Enforcer:            enforcer,
		MemberManager:       ss,
		SpaceLifecycle:      lifecycle,
		Groups:              groups,
		Provisioner:         atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive),
		NotifyStore:         ts.NotifyStore,
		WebhookClient:       cmp.Or(ts.WebhookClient, http.DefaultClient),
		InsecureWebhooks:    true,
		BskyAppView:         cmp.Or(ts.BskyAppView, "http://127.0.0.1:1"),
		ClientMetadata:      clientmetadata.NewResolver(),
		MCPGatewayStore:     mcpGatewayStore,
		Credentials:         creds,
		CredentialProviders: credentialRegistry,
		LLMStore:            ts.LLMStore,
		PDSForwarding:       ts.PDSForwarding,
		EmailDomainStore:    ts.EmailDomainStore,
		Searcher:            searcher,
		SearchConfig:        ts.SearchConfig,
		FedSearch:           fedSearch,
	}
	router := mux.NewRouter()
	routes.RegisterHandlers(router, ts.Services)
	ts.Server = router
	return &ts
}

// MCPOAuthCallbackURL is the OAuth redirect URI the test server's MCP gateway
// registers with MCP servers' authorization servers.
const MCPOAuthCallbackURL = "https://pear.example.com" + mcpgateway.OAuthCallbackPath

var (
	org   = syntax.DID("did:plc:org")
	owner = syntax.DID("did:plc:owner")
)

// Handler returns fn as an http.HandlerFunc over ts's services.
func (ts *TestServer) Handler(fn handlers.Func) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { fn(ts.Services, w, r) }
}

// WaitForSearch waits until the server has indexed every change made so far.
// The server must index with WithSearchIndexing.
func (ts *TestServer) WaitForSearch(t *testing.T) {
	t.Helper()
	require.True(t, ts.searchIndexing, "WaitForSearch needs WithSearchIndexing")
	jobstest.Drain(t, ts.queue)
}
