package testutil

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpsearch"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/opensocial"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/pearapp"
	"github.com/habitat-network/habitat/internal/pearserver"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/simplespace"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/spacestream"
	"github.com/habitat-network/habitat/internal/utils"
)

// TestServer wraps a constructed *pearserver.PearServer along with the backing
// stores it shares, so tests can seed or inspect data directly.
type TestServer struct {
	Server *pearserver.PearServer

	Validator authn.RequestValidator
	PermStore perms.Store
	// CredentialRevocations is where notifyCredentialRevoked stores jtis.
	CredentialRevocations *authn.CredentialRevocations
	SpaceStore            spaces.Store
	BlobStore             spaces.BlobStore
	OpenSocialStore       *opensocial.Store
	SimpleStore           *simplespace.Store
	NotifyStore           notify.Store
	// WebhookClient confirms registrations; the default reaches loopback so
	// tests can use httptest servers as endpoints.
	WebhookClient *http.Client
	Hive          hive.Hive
	HostKey       atcrypto.PrivateKeyExportable
	// HostKEMKey keys commit MACs for repo owners hive does not manage;
	// derived from HostKey unless set.
	HostKEMKey       *atcrypto.PrivateKeyP256
	DB               *gorm.DB
	FGA              fgastore.Store
	McpGatewayStore  mcpgateway.Store
	PDSForwarding    *forwarding.PDSForwarding
	EmailDomainStore *emaildomain.Store
	Directory        identity.Directory
	// SearchIndex backs searchRecords; search is off when it is nil.
	SearchIndex search.Index
	// LLMStore holds each org's LLM connections; its models come from the
	// factory given to WithLLMModelFactory, by default one that fails.
	LLMStore *llmgateway.Store
	// llmModels builds the models LLMStore calls.
	llmModels llmgateway.ModelFactory
	// SearchConfig stores the collections each org surfaces in search.
	SearchConfig *searchconfig.Store
	// SpaceEvents wakes subscribe streams. The default SpaceStore notifies it;
	// one given with WithSpaceStore doesn't, so its streams only poll.
	SpaceEvents            *spacestream.Broadcaster
	verifySpaceCredentials bool
}

func WithValidator(validator authn.RequestValidator) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.Validator = validator
	}
}

// WithVerifiedSpaceCredentials uses the real key-bound credential method.
// Other authentication methods are disabled in this test mode.
func WithVerifiedSpaceCredentials() utils.Opt[TestServer] {
	return func(o *TestServer) { o.verifySpaceCredentials = true }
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

func WithSpaceStore(store spaces.Store) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.SpaceStore = store
	}
}

func WithNotifyStore(store notify.Store) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.NotifyStore = store
	}
}

func WithFGA(fga fgastore.Store) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.FGA = fga
	}
}

// WithSearchIndex turns search on, over index.
func WithSearchIndex(index search.Index) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.SearchIndex = index
	}
}

// WithLLMModelFactory sets the models LLM connections call, so tests don't
// reach a real provider.
func WithLLMModelFactory(factory llmgateway.ModelFactory) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.llmModels = factory
	}
}

func WithPDSForwarding(f *forwarding.PDSForwarding) utils.Opt[TestServer] {
	return func(o *TestServer) {
		o.PDSForwarding = f
	}
}

// WithDirectory supplies the identity directory RegisterNotify resolves
// service identifiers through, so a test can publish a DID document naming the
// endpoint its syncer should be delivered to.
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
	if ts.Validator == nil {
		ts.Validator = authntest.NewSuccessValidator(&authn.CredentialInfo{Subject: owner})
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
	if ts.FGA == nil {
		fga, err := fgastore.NewMemory(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = fga.Close() })
		ts.FGA = fga
	}
	if ts.DB == nil {
		ts.DB = pear_testutil.NewPearDB(t)
	}
	if ts.Hive == nil {
		hiveRep, err := hive.NewHive("example.com", "pear.example.com", ts.DB)
		require.NoError(t, err)
		ts.Hive = hiveRep
	}
	ts.SpaceEvents = spacestream.NewBroadcaster()
	if ts.SpaceStore == nil {
		ts.SpaceStore = spaces_testutil.NewTestStore(
			t,
			spaces_testutil.WithDB(ts.DB),
			spaces_testutil.WithFGA(ts.FGA),
			spaces_testutil.WithNotifier(ts.SpaceEvents),
		)
	}
	if ts.NotifyStore == nil {
		notifyStore, err := notify.NewStore(ts.DB)
		require.NoError(t, err)
		ts.NotifyStore = notifyStore
	}
	blobStore := spaces_testutil.NewTestBlobStore(t)
	ts.BlobStore = blobStore

	os, err := opensocial.NewStore(ts.DB, ts.SpaceStore, blobStore, ts.Hive)
	require.NoError(t, err)
	ps := perms.NewStore(ts.DB, ts.SpaceStore, ts.FGA, os)
	memberStore := memberspace.NewStore(ts.DB)
	ss := simplespace.NewStore(ts.DB, ts.SpaceStore, ps, memberStore, org)
	enforcer, err := policies.NewEnforcer(ts.SpaceStore, memberStore, ps, org)
	require.NoError(t, err)

	ts.OpenSocialStore = os
	ts.SimpleStore = ss

	// Over the server's own database, so servers sharing it share state.
	kv, err := keyval.New(t.Context(), ts.DB)
	require.NoError(t, err)
	encKV, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	mcpGatewayStore, err := mcpgateway.NewStore(
		ts.DB, encKV, encrypt.TestKey, os, http.DefaultClient, MCPOAuthCallbackURL,
	)
	require.NoError(t, err)
	ts.McpGatewayStore = mcpGatewayStore

	if ts.llmModels == nil {
		ts.llmModels = func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
			return nil, errors.New("no model factory configured")
		}
	}
	ts.LLMStore, err = llmgateway.NewStore(ts.DB, encrypt.TestKey, ts.llmModels)
	require.NoError(t, err)

	if ts.PDSForwarding == nil {
		// Default forwarding points nowhere; getSession's remote-identity path
		// forwards to a caller's real PDS, which tests exercise by injecting
		// their own forwarding via WithPDSForwarding.
		ts.PDSForwarding = forwarding.NewPDSForwarding(
			ts.Validator,
			pdsoauth.NewDummyClientFactory("http://127.0.0.1:1"),
			pdsoauth.NewDummyDirectory("http://127.0.0.1:1"),
		)
	}

	if ts.Directory == nil {
		// Empty by default: most tests never register a notify subscriber, and
		// a resolution attempt against it should fail rather than hit the
		// network. Tests that do register one supply their own via
		// WithDirectory.
		ts.Directory = identity.NewMockDirectory()
	}

	emailDomainStore, err := emaildomain.NewStore(ts.DB)
	require.NoError(t, err)
	ts.EmailDomainStore = emailDomainStore

	ts.SearchConfig = searchconfig.NewStore(ts.SpaceStore)
	var searcher *search.Searcher
	if ts.SearchIndex != nil {
		searcher = search.NewSearcher(
			ts.SearchIndex, os, ts.SpaceStore, search.WithCollections(ts.SearchConfig),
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
	hiveDir := habitat_identity.NewWrappedDirectory(ts.Hive, ts.Directory)
	if ts.verifySpaceCredentials {
		credentials := authn.NewSpaceCredentialAuthMethod(
			hiveDir, ts.CredentialRevocations,
			authn.WithSpaceCredentialModelGate(os.AllowsLegacySpaceCredential),
		)
		disabled := authntest.NewCantHandleMethod()
		ts.Validator = authn.NewValidator(disabled, disabled, credentials, ps, enforcer)
	}
	// Only the fields PearServer reads; the rest of pear's App isn't needed here.
	ts.Server = pearserver.New(&pearapp.App{
		Domain:                "pear.example.com",
		Validator:             ts.Validator,
		CredentialRevocations: ts.CredentialRevocations,
		DelegationTokensSpent: kv.Namespace("space_delegation_spent"),
		DefaultDir:            ts.Directory,
		// Like pear's own, resolving managed identities through the hive first.
		HiveDir:          hiveDir,
		Hive:             ts.Hive,
		HostKey:          ts.HostKey,
		HostKEMKey:       ts.HostKEMKey,
		BlobStore:        blobStore,
		SpacesStore:      ts.SpaceStore,
		OpensocialStore:  os,
		PermStore:        ps,
		Enforcer:         enforcer,
		SimpleStore:      ss,
		NotifyStore:      ts.NotifyStore,
		WebhookClient:    cmp.Or(ts.WebhookClient, http.DefaultClient),
		ClientMetadata:   clientmetadata.NewResolver(),
		MCPGatewayStore:  mcpGatewayStore,
		LLMStore:         ts.LLMStore,
		PDSForwarding:    ts.PDSForwarding,
		EmailDomainStore: emailDomainStore,
		Searcher:         searcher,
		SearchConfig:     ts.SearchConfig,
		FedSearch:        fedSearch,
		SpaceEvents:      ts.SpaceEvents,
	})
	ts.PermStore = ps
	return &ts
}

// MCPOAuthCallbackURL is the OAuth redirect URI the test server's MCP gateway
// registers with MCP servers' authorization servers.
const MCPOAuthCallbackURL = "https://pear.example.com" + pearserver.MCPOAuthCallbackPath

var (
	org   = syntax.DID("did:plc:org")
	owner = syntax.DID("did:plc:owner")
)
