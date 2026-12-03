package pearserver

import (
	"net/http"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/gorilla/mux"
	"github.com/gorilla/schema"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/llmgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/notify"
	"github.com/habitat-network/habitat/internal/pearapp"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/remotesync"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/spacestream"
)

// PearServer is the consolidated HTTP server for habitat.
// It will own all handler methods and register routes internally.
type PearServer struct {
	router *mux.Router

	domain string

	// db lets a handler run several stores' writes in one transaction.
	db *gorm.DB

	validator authn.RequestValidator
	// authn establishes who is calling, for the handlers that ask the caller
	// what it may do. The rest still use validator.
	authn   *authn.Authenticator
	decoder *schema.Decoder

	// delegations verifies the delegation tokens authorizeSpaceSync takes in
	// its request body.
	delegations *authn.DelegationTokenVerifier
	// credentialRevocations stores the credential jtis space authorities
	// revoke through notifyCredentialsRevoked.
	credentialRevocations *authn.CredentialRevocations

	// dir resolves members' identities, e.g. their handles for getProfiles.
	dir identity.Directory

	hive    hive.Hive
	hostKey atcrypto.PrivateKey
	// kemKeys derives the per-request shared secrets that commit and record
	// MACs are keyed by.
	kemKeys   *spacecommit.KEMKeys
	blobStore spaces.BlobStore

	spacesStore   *spaces.Store
	permStore     perms.Store
	enforcer      *spacepolicy.Enforcer
	memberManager *manager.Manager
	lifecycle     *spacepolicy.Lifecycle
	groups        *atgrp.Store
	provisioner   *atgrp.Provisioner
	notifyStore   notify.Store
	// webhookClient makes the confirmRegistration calls authorizeSpaceSync
	// triggers. Endpoints are caller-supplied, so by default it only connects
	// to public addresses; insecureWebhooks additionally allows http, and is set
	// only when the client was overridden (tests).
	webhookClient *http.Client
	// bskyAppView and profileClient are where and how getProfiles reads
	// Bluesky profiles. profileClient only reaches public addresses unless
	// overridden (tests), since PDS endpoints come from DID documents.
	bskyAppView      string
	profileClient    *http.Client
	insecureWebhooks bool
	mcpGatewayStore  mcpgateway.Store
	// fedSearch answers mcp.search over Habitat records and members'
	// connected MCP servers.
	fedSearch *fedsearch.Service

	// llmStore holds each org's LLM model connections.
	llmStore *llmgateway.Store

	// clientMeta resolves OAuth client metadata/JWKS for verifying client
	// attestations on authorizeSpaceSync.
	clientMeta *clientmetadata.Resolver

	// pdsForwarding proxies requests for remote identities to their real PDS.
	pdsForwarding *forwarding.PDSForwarding

	// emailDomainStore maps email domains to orgs for email-based sign-in.
	emailDomainStore *emaildomain.Store

	// searcher answers searchRecords.
	searcher *search.Searcher

	// searchConfig stores the collections each org surfaces in search.
	searchConfig *searchconfig.Store

	// spaceStream serves network.habitat.space.subscribe.
	spaceStream *spacestream.Server
	// remoteSync fetches external writers' records; nil leaves them unfetched.
	remoteSync *remotesync.Syncer
}

// New creates a PearServer with the given dependencies and prepares
// an internal router for future handler registration.
func New(app *pearapp.App) *PearServer {
	ps := &PearServer{
		router:    mux.NewRouter(),
		domain:    app.Domain,
		db:        app.DB,
		validator: app.Validator,
		authn:     app.Authenticator,
		decoder:   schema.NewDecoder(),
		delegations: authn.NewDelegationTokenVerifier(
			app.HiveDir, app.HostKey, app.DelegationTokensSpent,
		),
		enforcer:              app.Enforcer,
		credentialRevocations: app.CredentialRevocations,
		dir:                   app.DefaultDir,
		hive:                  app.Hive,
		hostKey:               app.HostKey,
		kemKeys:               spacecommit.NewKEMKeys(app.HostKEMKey, app.Hive),
		blobStore:             app.BlobStore,
		spacesStore:           app.SpacesStore,
		permStore:             app.PermStore,
		memberManager:         app.MemberManager,
		lifecycle:             app.SpaceLifecycle,
		groups:                app.Groups,
		provisioner:           atgrp.NewProvisioner(app.DB, app.SpacesStore, app.Hive),
		notifyStore:           app.NotifyStore,
		clientMeta:            app.ClientMetadata,
		mcpGatewayStore:       app.MCPGatewayStore,
		fedSearch:             app.FedSearch,
		llmStore:              app.LLMStore,
		pdsForwarding:         app.PDSForwarding,
		emailDomainStore:      app.EmailDomainStore,
		searcher:              app.Searcher,
		searchConfig:          app.SearchConfig,
		remoteSync:            app.RemoteSync,
		bskyAppView:           app.BskyAppView,
		profileClient:         app.ProfileClient,
	}
	if ps.profileClient == nil {
		ps.profileClient = httpx.NewPublicClient()
	}
	spaceEvents := app.SpaceEvents
	if spaceEvents == nil {
		// Nothing notifies this one, so streams fall back to polling.
		spaceEvents = spacestream.NewBroadcaster()
	}
	if app.WebhookClient != nil {
		ps.webhookClient, ps.insecureWebhooks = app.WebhookClient, true
	} else {
		ps.webhookClient = httpx.NewPublicClient()
	}
	ps.spaceStream = spacestream.NewServer(app.SpacesStore, app.Enforcer, spaceEvents)
	ps.registerRoutes()
	return ps
}

// ServeHTTP implements http.Handler.
func (p *PearServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.router.ServeHTTP(w, r)
}

// Handles reports whether PearServer's own router has a route for r. It is
// meant to be used as a mux.MatcherFunc so a parent router delegates exactly
// the requests PearServer owns, and passes everything else along to its own
// routes, instead of mounting PearServer under a handful of path prefixes that
// have to be kept in sync with registerRoutes.
//
// On a match it also records the inner route's path template as r.Pattern. The
// parent route is a bare matcher with no path template, so otel's mux
// middleware, which runs after matching, would otherwise find no route and
// name every span "HTTP <method> route not found". The parent router copies r
// after matching, so the value set here reaches the middleware.
func (p *PearServer) Handles(r *http.Request, _ *mux.RouteMatch) bool {
	var match mux.RouteMatch
	if !p.router.Match(r, &match) {
		return false
	}
	if match.Route != nil {
		if tmpl, err := match.Route.GetPathTemplate(); err == nil {
			r.Pattern = tmpl
		}
	}
	return true
}
