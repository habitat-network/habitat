package services

import (
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/search"
)

// Config is pear's configuration, already parsed and checked. cmd/pear fills
// it from its flags.
type Config struct {
	// Debug logs every request to stdout.
	Debug bool
	// Port is the port pear serves on.
	Port string
	// Domain is the host pear is reached at; its DID is did:web:<Domain>.
	Domain string
	// HiveDomain is the domain hive-hosted identities' handles are under.
	HiveDomain string
	// ClientURI is the https URI of pear's OAuth client to members' PDSes.
	ClientURI string
	// DB is the database URL, Postgres or sqlite://<path>.
	DB string
	// PLCURL is the PLC directory DIDs are resolved through.
	PLCURL string
	// BlobBucket is the gocloud.dev URL of the bucket blobs are kept in.
	BlobBucket string
	// AllowPrivateNets lets calls to caller- and admin-chosen hosts reach
	// private addresses, for test beds and local development.
	AllowPrivateNets bool
	// CredentialTestProviders registers the credential store's test-only
	// providers (fakechat), for test beds.
	CredentialTestProviders bool
	// BuiltinApps are the OAuth clients allowed the JWT bearer grant.
	BuiltinApps []string
	// UIDevProxy, when set, proxies /ui/ to a dev server instead of serving
	// the build from UIPublicDir.
	UIDevProxy string
	// UIPublicDir holds the pear-pages production build under ui/, Vite's
	// manifest included.
	UIPublicDir string
	// TrustedProxies are the reverse proxies whose X-Forwarded-* headers the
	// /ui/ pages and browser OAuth routes believe.
	TrustedProxies web.Proxies
	// LoginHintCookieDomain is the domain the login hint cookie is set for.
	LoginHintCookieDomain string

	// HostKey is the host's signing key: it signs delegation tokens and space
	// credentials.
	HostKey atcrypto.PrivateKeyExportable
	// OAuthServerSecret is the global secret of pear's OAuth server.
	OAuthServerSecret []byte
	// OAuthClientSecret signs pear's OAuth client sessions with PDSes.
	OAuthClientSecret string
	// CredentialKey encrypts stored credentials (PDS sessions, members' MCP
	// tokens, LLM API keys).
	CredentialKey []byte
	// CredentialSealer seals the third-party credentials Credentials stores.
	// Its keyset can be rotated; pear re-seals stored values daily.
	CredentialSealer *encrypt.Sealer

	// Google is the OAuth app members sign in with Google through; empty
	// turns that sign-in off.
	Google OAuthApp
	// MCPGoogle and MCPSlack are the OAuth apps pear connects the Google and
	// Slack MCP server presets with.
	MCPGoogle OAuthApp
	MCPSlack  OAuthApp
	// SlackConnector is the Slack app connectors install into workspaces.
	SlackConnector SlackApp
	// GitHub is where the github credential provider finds GitHub.
	GitHub GitHubHosts
	// DriveHost, if set, is a fake Google serving the drive credential
	// provider's OAuth pages and APIs. Unset means Google's own hosts.
	DriveHost string
	// MCPTextOverrides serves the MCP server's tool text overrides.
	MCPTextOverrides bool
	// Decisions picks MCP tools with a model when URL is set.
	Decisions Decisions
	// Search turns on record search when URL is set.
	Search Search
	// Rerank reranks federated search results with Cohere when APIKey is set.
	Rerank Rerank
}

// GitHubHosts are GitHub's web and API hosts: github.com and
// api.github.com, or a fake in test beds. Each group brings its own GitHub
// App (an integration), so pear holds no app of its own.
type GitHubHosts struct {
	Web string
	API string
}

// OAuthApp is an OAuth client registered with another service.
type OAuthApp struct {
	ClientID string
	Secret   string
}

// Decisions configures the model that picks which MCP tools a call sees.
type Decisions struct {
	URL    string
	APIKey string
	Model  string
}

// Search configures the Meilisearch index records are searched in.
type Search struct {
	URL    string
	APIKey string
	Index  string
	// Embedder, when set, makes searches hybrid: Meilisearch embeds records
	// and queries itself.
	Embedder *search.Embedder
}

// IndexOptions are the settings of the index Search describes.
func (s Search) IndexOptions() []search.MeilisearchOption {
	if s.Embedder == nil {
		return nil
	}
	return []search.MeilisearchOption{search.WithEmbedder(*s.Embedder)}
}

// Rerank configures the reranker federated search results go through.
type Rerank struct {
	URL    string
	APIKey string
	Model  string
}

// Origin is pear's own https origin.
func (c Config) Origin() string { return "https://" + c.Domain }

// HostDID is pear's own DID.
func (c Config) HostDID() syntax.DID { return syntax.DID("did:web:" + c.Domain) }

// SlackApp is the Slack app connections to Slack workspaces are made with,
// and where Slack is.
type SlackApp struct {
	OAuthApp
	// SigningSecret verifies the app's Events API requests.
	SigningSecret string
	// Host serves Slack's OAuth pages and Web API.
	Host string
}
