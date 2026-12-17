package main

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/urfave/cli/v3"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials/providers/github"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/mcpserver"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/search"
)

var (
	fDebug                   = "debug"
	fDomain                  = "domain"
	fDB                      = "db"
	fPort                    = "port"
	fPdsCredEncryptKey       = "pds_cred_encrypt_key"
	fCredentialKeyset        = "credential_keyset"
	fSpaceSigningKey         = "space_signing_key"
	fOauthServerSecret       = "oauth_server_secret"
	fOauthClientSecret       = "oauth_client_secret"
	fHiveDomain              = "hive_domain"
	fGoogleClientID          = "google_client_id"
	fGoogleClientSecret      = "google_client_secret"
	fPdsOauthClientUri       = "pds_oauth_client_uri"
	fUiDevProxy              = "ui_dev_proxy"
	fUiPublicDir             = "ui_public_dir"
	fTrustedProxies          = "trusted_proxies"
	fPlcURL                  = "plc_url"
	fAllowPrivateNets        = "allow_private_networks"
	fCredentialTestProviders = "credential_test_providers"
	fBuiltinApps             = "builtin_app"
	fBlobBucket              = "blob_bucket"
	fMeilisearchURL          = "meilisearch_url"
	fMeilisearchAPIKey       = "meilisearch_api_key"
	fSearchIndex             = "search_index"
	fEmbedderURL             = "embedder_url"
	fEmbedderAPIKey          = "embedder_api_key"
	fEmbedderModel           = "embedder_model"
	fEmbedderDimensions      = "embedder_dimensions"
	fSemanticRatio           = "search_semantic_ratio"
	fSearchMinScore          = "search_min_score"
	fMCPTextOverrides        = "mcp_text_overrides"
	fLoginHintCookieDomain   = "login_hint_cookie_domain"
	fMCPGoogleID             = "mcp_google_client_id"
	fMCPGoogleSecret         = "mcp_google_client_secret"
	fMCPSlackID              = "mcp_slack_client_id"
	fMCPSlackSecret          = "mcp_slack_client_secret"
	fSlackConnectorID        = "slack_connector_client_id"
	fSlackConnectorSecret    = "slack_connector_client_secret"
	fSlackConnectorSigning   = "slack_connector_signing_secret"
	fSlackHost               = "slack_host"
	fGitHubWebHost           = "github_web_host"
	fGitHubAPIHost           = "github_api_host"
	fDriveHost               = "drive_host"
	fDecisionsURL            = "decisions_url"
	fDecisionsAPIKey         = "decisions_api_key"
	fDecisionsModel          = "decisions_model"
	fRerankURL               = "rerank_url"
	fRerankAPIKey            = "rerank_api_key"
	fRerankModel             = "rerank_model"
)

func getFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:    fDebug,
			Usage:   "Enable debug mode",
			Sources: getSources(fDebug),
		},
		&cli.StringFlag{
			Name:     fDomain,
			Required: true,
			Usage:    "The publicly available domain at which the server can be found",
			Sources:  getSources(fDomain),
		},
		&cli.StringFlag{
			Name:    fPort,
			Usage:   "The port on which to run the server",
			Value:   "8000",
			Sources: getSources(fPort),
		},
		&cli.StringFlag{
			Name:     fPdsCredEncryptKey,
			Usage:    "32-byte base64-encoded encryption key for PDS credentials. Can use cmd/keygen to generate",
			Required: true,
			Sources:  getSources(fPdsCredEncryptKey),
		},
		&cli.StringFlag{
			Name:     fCredentialKeyset,
			Usage:    "Base64-encoded Tink JSON keyset of XChaCha20-Poly1305 keys that seals stored third-party credentials. Generate one with `keygen -keyset`; rotate with `keygen -rotate-keyset`, after which pear re-seals stored values daily",
			Required: true,
			Sources:  getSources(fCredentialKeyset),
		},
		&cli.StringFlag{
			Name:     fSpaceSigningKey,
			Usage:    "Multibase-encoded P-256 private key for the single space-host identity. Signs delegation tokens and space credentials, and seeds the host #atproto_kem key that permissioned-repo commit MACs for repo owners on external PDSes are keyed against",
			Sources:  getSources(fSpaceSigningKey),
			Required: true,
		},
		&cli.StringFlag{
			Name:     fOauthServerSecret,
			Usage:    "32-byte base64-encoded secret for the OAuth server. Can use cmd/keygen to generate",
			Required: true,
			Sources:  getSources(fOauthServerSecret),
		},
		&cli.StringFlag{
			Name:     fOauthClientSecret,
			Usage:    "32-byte base64-encoded secret for the OAuth client. Can use cmd/keygen to generate",
			Required: true,
			Sources:  getSources(fOauthClientSecret),
		},
		&cli.StringFlag{
			Name:    fHiveDomain,
			Usage:   "The domain at which the hive hosts identities",
			Sources: getSources(fHiveDomain),
		},
		&cli.StringFlag{
			Name:    fGoogleClientID,
			Usage:   "Google OAuth client ID for Google Sign-In login method",
			Sources: getSources(fGoogleClientID),
		},
		&cli.StringFlag{
			Name:    fGoogleClientSecret,
			Usage:   "Google OAuth client secret for Google Sign-In login method",
			Sources: getSources(fGoogleClientSecret),
		},
		&cli.StringFlag{
			Name:    fPdsOauthClientUri,
			Usage:   "PDS OAuth client ID for PDS login method",
			Sources: getSources(fPdsOauthClientUri),
		},
		&cli.StringFlag{
			Name:    fPlcURL,
			Usage:   "Base URL of the PLC directory used to resolve did:plc identities. Defaults to the public plc.directory; test beds point it at a local server",
			Sources: getSources(fPlcURL),
		},
		&cli.BoolFlag{
			Name:    fAllowPrivateNets,
			Usage:   "Let pear reach loopback and private-network addresses (and syncer notification endpoints over http) on outbound calls to hosts that callers and org admins choose: notification endpoints, MCP servers, LLM connections, the sources apps reach through the credential store, the authorities of spaces hosted elsewhere, and the PDSes and services pear forwards XRPC calls to. Pear refuses these by default. For test beds and local development",
			Sources: getSources(fAllowPrivateNets),
		},
		&cli.BoolFlag{
			Name:    fCredentialTestProviders,
			Usage:   "Register the credential store's test-only providers (fakechat, for the connector SDK's fake chat source). For test beds",
			Sources: getSources(fCredentialTestProviders),
		},
		&cli.StringFlag{
			Name:    fUiDevProxy,
			Usage:   "If set, reverse-proxy the /ui/ pages to this URL (the pear-pages dev server) instead of serving the build from --ui_public_dir. Used in development.",
			Sources: getSources(fUiDevProxy),
		},
		&cli.StringFlag{
			Name:    fUiPublicDir,
			Usage:   "Directory whose ui/ subdirectory holds the pear-pages production build, including Vite's manifest. Ignored when --ui_dev_proxy is set.",
			Value:   "/app/public",
			Sources: getSources(fUiPublicDir),
		},
		&cli.StringSliceFlag{
			Name:  fTrustedProxies,
			Usage: "IP addresses or CIDR networks of the reverse proxies trusted for X-Forwarded-* headers on the /ui/ pages and browser OAuth routes, or * to trust any.",
			// Trust every proxy by default: pear is always deployed behind a
			// TLS-terminating proxy (Cloud Run, or Caddy in dev and e2e), and
			// without the forwarded scheme the Kernel builds http:// redirects
			// from https pages. This only affects the Kernel's routes.
			Value:   []string{"*"},
			Sources: getSources(fTrustedProxies),
		},
		&cli.StringSliceFlag{
			Name:    fBuiltinApps,
			Usage:   "Builtin clients that can retrieve instance token using jwt bearer grants",
			Sources: getSources(fBuiltinApps),
		},

		&cli.StringFlag{
			Name:    fDB,
			Usage:   "Database connection string. On Postgres pear also LISTENs on it, so it must not go through a transaction-mode pooler such as PgBouncer, which delivers no notifications.",
			Value:   "sqlite://repo.db",
			Sources: getSources(fDB),
		},
		&cli.StringFlag{
			Name:    fBlobBucket,
			Usage:   "gocloud.dev bucket connection string for blob storage, with inline credentials (e.g. s3://bucket?region=us-east-1, gs://bucket, file:///var/blobs). Defaults to an in-memory store.",
			Value:   "mem://",
			Sources: getSources(fBlobBucket),
		},
		&cli.StringFlag{
			Name:    fMeilisearchURL,
			Usage:   "URL of the Meilisearch server that indexes space records for search. If unset, search is unavailable.",
			Sources: getSources(fMeilisearchURL),
		},
		&cli.StringFlag{
			Name:    fMeilisearchAPIKey,
			Usage:   "API key for the Meilisearch server",
			Sources: getSources(fMeilisearchAPIKey),
		},
		&cli.StringFlag{
			Name:    fSearchIndex,
			Usage:   "Name of the Meilisearch index of space records; its cursors are in <name>_cursors. Give each pear sharing a Meilisearch server its own",
			Value:   "space_records",
			Sources: getSources(fSearchIndex),
		},
		&cli.StringFlag{
			Name:    fEmbedderURL,
			Usage:   "OpenAI-compatible embeddings endpoint Meilisearch calls to embed records and queries for hybrid search (e.g. http://localhost:11434/v1/embeddings for Ollama, https://<resource>.openai.azure.com/openai/v1/embeddings for Microsoft Foundry). It must be reachable from the Meilisearch server. If unset, search is keyword only.",
			Sources: getSources(fEmbedderURL),
		},
		&cli.StringFlag{
			Name:    fEmbedderAPIKey,
			Usage:   "API key sent as a bearer token to the embeddings endpoint",
			Sources: getSources(fEmbedderAPIKey),
		},
		&cli.StringFlag{
			Name:    fEmbedderModel,
			Usage:   "Embedding model to request; for Microsoft Foundry, the deployment name",
			Sources: getSources(fEmbedderModel),
		},
		&cli.IntFlag{
			Name:    fEmbedderDimensions,
			Usage:   "Size of the model's embeddings. If unset, Meilisearch infers it.",
			Sources: getSources(fEmbedderDimensions),
		},
		&cli.FloatFlag{
			Name:    fSemanticRatio,
			Usage:   "With an embedder, how much hybrid search weighs semantic over keyword matches, from 0 (keyword only) to 1 (semantic only)",
			Value:   0.5,
			Sources: getSources(fSemanticRatio),
		},
		&cli.FloatFlag{
			Name:    fSearchMinScore,
			Usage:   "With an embedder, drop hybrid search hits ranked below this score, from 0 to 1. Semantic search ranks every record, so without it unrelated records trail the results. A good value depends on the model. 0 keeps every hit.",
			Sources: getSources(fSearchMinScore),
		},
		&cli.BoolFlag{
			Name:    fMCPTextOverrides,
			Usage:   "Development only: let MCP requests reword the server instructions and search tool description with the " + mcpserver.TextOverridesHeader + " header, for integration/mcp-evals.",
			Sources: getSources(fMCPTextOverrides),
		},
		&cli.StringFlag{
			Name:    fLoginHintCookieDomain,
			Usage:   "Parent domain (e.g. habitat.network) to scope the signed-in user's login-hint cookie to, so apps on its subdomains can read it and skip asking for a handle. Must cover --domain. Empty keeps the cookie on pear's own host",
			Sources: getSources(fLoginHintCookieDomain),
		},
		&cli.StringFlag{
			Name:    fMCPGoogleID,
			Usage:   "OAuth client ID pear uses for the Google Workspace and Google Cloud MCP presets, shared by all orgs. Register it with pear's /mcp-oauth/callback as a redirect URI. Unset disables the preset",
			Sources: getSources(fMCPGoogleID),
		},
		&cli.StringFlag{
			Name:    fMCPGoogleSecret,
			Usage:   "OAuth client secret for the Google Workspace and Google Cloud MCP presets",
			Sources: getSources(fMCPGoogleSecret),
		},
		&cli.StringFlag{
			Name:    fMCPSlackID,
			Usage:   "OAuth client ID pear uses for the Slack MCP preset, shared by all orgs. Unset disables the preset",
			Sources: getSources(fMCPSlackID),
		},
		&cli.StringFlag{
			Name:    fMCPSlackSecret,
			Usage:   "OAuth client secret for the Slack MCP preset",
			Sources: getSources(fMCPSlackSecret),
		},
		&cli.StringFlag{
			Name:    fSlackConnectorID,
			Usage:   "OAuth client ID of the Slack app connectors install into workspaces (the slack credential provider's preset), shared by all orgs. Unset leaves Slack connections without an app",
			Sources: getSources(fSlackConnectorID),
		},
		&cli.StringFlag{
			Name:    fSlackConnectorSecret,
			Usage:   "OAuth client secret of the Slack connector app",
			Sources: getSources(fSlackConnectorSecret),
		},
		&cli.StringFlag{
			Name:    fSlackConnectorSigning,
			Usage:   "Signing secret of the Slack connector app, which verifies its Events API requests",
			Sources: getSources(fSlackConnectorSigning),
		},
		&cli.StringFlag{
			Name:    fSlackHost,
			Usage:   "Host serving Slack's OAuth pages and Web API. A fake Slack's host in test beds",
			Value:   slack.DefaultHost,
			Sources: getSources(fSlackHost),
		},
		&cli.StringFlag{
			Name:    fGitHubWebHost,
			Usage:   "Host serving GitHub's app install pages. A fake GitHub's host in test beds",
			Value:   github.DefaultWebHost,
			Sources: getSources(fGitHubWebHost),
		},
		&cli.StringFlag{
			Name:    fGitHubAPIHost,
			Usage:   "Host serving GitHub's REST API. A fake GitHub's host in test beds",
			Value:   github.DefaultAPIHost,
			Sources: getSources(fGitHubAPIHost),
		},
		&cli.StringFlag{
			Name:    fDriveHost,
			Usage:   "Host of a fake Google serving Drive's OAuth pages, token endpoint and APIs, in test beds. Unset uses Google's own hosts",
			Sources: getSources(fDriveHost),
		},
		&cli.StringFlag{
			Name:    fDecisionsURL,
			Usage:   "URL of the Jev-format decision endpoint (POST .../systemone) pear uses for tool selection, used as given: https://<resource>.services.ai.azure.com/providers/microsoft/v1/systemone for Azure Foundry, http://localhost:11434/v1/systemone for Ollama. Shared by all orgs. If unset, decisions are unavailable.",
			Sources: getSources(fDecisionsURL),
		},
		&cli.StringFlag{
			Name:    fDecisionsAPIKey,
			Usage:   "API key sent as a bearer token to the Decisions API",
			Sources: getSources(fDecisionsAPIKey),
		},
		&cli.StringFlag{
			Name:    fDecisionsModel,
			Usage:   "Model to request from the Decisions API; for Azure, the deployment name",
			Sources: getSources(fDecisionsModel),
		},
		&cli.StringFlag{
			Name:    fRerankURL,
			Usage:   "Origin of the Cohere Rerank v2 API pear posts to at /v2/rerank, e.g. the endpoint of an Azure AI Foundry Cohere Rerank deployment. Defaults to Cohere's own API.",
			Sources: getSources(fRerankURL),
		},
		&cli.StringFlag{
			Name:    fRerankAPIKey,
			Usage:   "API key sent as a bearer token to the Rerank API. If unset, federated search results are ranked by their rank within each source.",
			Sources: getSources(fRerankAPIKey),
		},
		&cli.StringFlag{
			Name:    fRerankModel,
			Usage:   "Rerank model to request, e.g. rerank-v3.5; for Azure, the deployment name. Required when --rerank_api_key is set.",
			Sources: getSources(fRerankModel),
		},
	}
}

func getSources(name string) cli.ValueSourceChain {
	return cli.NewValueSourceChain(
		cli.EnvVar("HABITAT_" + strings.ToUpper(name)),
	)
}

// configFromFlags reads pear's configuration off cmd's flags. It is the one
// place the flags are read: keys and secrets are parsed and flag
// combinations checked here, so services.New gets values it can use as they
// are.
func configFromFlags(cmd *cli.Command) (services.Config, error) {
	hostKey, err := atcrypto.ParsePrivateMultibase(cmd.String(fSpaceSigningKey))
	if err != nil {
		return services.Config{}, fmt.Errorf("parse space-host signing key: %w", err)
	}
	oauthServerSecret, err := encrypt.ParseKey(cmd.String(fOauthServerSecret))
	if err != nil {
		return services.Config{}, fmt.Errorf(
			"parse oauth server secret for login provider: %w",
			err,
		)
	}
	credentialKey, err := encrypt.ParseKey(cmd.String(fPdsCredEncryptKey))
	if err != nil {
		return services.Config{}, fmt.Errorf("load PDS encryption key: %w", err)
	}
	credentialSealer, err := parseCredentialKeyset(cmd.String(fCredentialKeyset))
	if err != nil {
		return services.Config{}, err
	}
	if cmd.String(fRerankAPIKey) != "" && cmd.String(fRerankModel) == "" {
		return services.Config{}, fmt.Errorf(
			"--%s is required when --%s is set", fRerankModel, fRerankAPIKey,
		)
	}
	proxies, err := web.ParseProxies(cmd.StringSlice(fTrustedProxies)...)
	if err != nil {
		return services.Config{}, fmt.Errorf("parsing --%s: %w", fTrustedProxies, err)
	}
	domain := cmd.String(fDomain)
	return services.Config{
		Debug:                   cmd.Bool(fDebug),
		Port:                    cmd.String(fPort),
		Domain:                  domain,
		HiveDomain:              cmp.Or(cmd.String(fHiveDomain), domain),
		ClientURI:               "https://" + cmp.Or(cmd.String(fPdsOauthClientUri), domain),
		DB:                      cmd.String(fDB),
		PLCURL:                  cmd.String(fPlcURL),
		BlobBucket:              cmd.String(fBlobBucket),
		AllowPrivateNets:        cmd.Bool(fAllowPrivateNets),
		CredentialTestProviders: cmd.Bool(fCredentialTestProviders),
		BuiltinApps:             cmd.StringSlice(fBuiltinApps),
		UIDevProxy:              cmd.String(fUiDevProxy),
		UIPublicDir:             cmd.String(fUiPublicDir),
		TrustedProxies:          proxies,
		LoginHintCookieDomain:   cmd.String(fLoginHintCookieDomain),
		HostKey:                 hostKey,
		OAuthServerSecret:       oauthServerSecret,
		OAuthClientSecret:       cmd.String(fOauthClientSecret),
		CredentialKey:           credentialKey,
		CredentialSealer:        credentialSealer,
		Google: services.OAuthApp{
			ClientID: cmd.String(fGoogleClientID),
			Secret:   cmd.String(fGoogleClientSecret),
		},
		MCPGoogle: services.OAuthApp{
			ClientID: cmd.String(fMCPGoogleID),
			Secret:   cmd.String(fMCPGoogleSecret),
		},
		MCPSlack: services.OAuthApp{
			ClientID: cmd.String(fMCPSlackID),
			Secret:   cmd.String(fMCPSlackSecret),
		},
		SlackConnector: services.SlackApp{
			OAuthApp: services.OAuthApp{
				ClientID: cmd.String(fSlackConnectorID),
				Secret:   cmd.String(fSlackConnectorSecret),
			},
			SigningSecret: cmd.String(fSlackConnectorSigning),
			Host:          cmd.String(fSlackHost),
		},
		GitHub: services.GitHubHosts{
			Web: cmd.String(fGitHubWebHost),
			API: cmd.String(fGitHubAPIHost),
		},
		DriveHost:        cmd.String(fDriveHost),
		MCPTextOverrides: cmd.Bool(fMCPTextOverrides),
		Decisions: services.Decisions{
			URL:    cmd.String(fDecisionsURL),
			APIKey: cmd.String(fDecisionsAPIKey),
			Model:  cmd.String(fDecisionsModel),
		},
		Search: services.Search{
			URL:      cmd.String(fMeilisearchURL),
			APIKey:   cmd.String(fMeilisearchAPIKey),
			Index:    cmd.String(fSearchIndex),
			Embedder: embedderFromFlags(cmd),
		},
		Rerank: services.Rerank{
			URL:    cmd.String(fRerankURL),
			APIKey: cmd.String(fRerankAPIKey),
			Model:  cmd.String(fRerankModel),
		},
	}, nil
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

// embedderFromFlags returns the embedder the flags describe, or nil when
// --embedder_url is unset.
func embedderFromFlags(cmd *cli.Command) *search.Embedder {
	url := cmd.String(fEmbedderURL)
	if url == "" {
		return nil
	}
	return &search.Embedder{
		URL:           url,
		APIKey:        cmd.String(fEmbedderAPIKey),
		Model:         cmd.String(fEmbedderModel),
		Dimensions:    int(cmd.Int(fEmbedderDimensions)),
		SemanticRatio: cmd.Float(fSemanticRatio),
		MinScore:      cmd.Float(fSearchMinScore),
	}
}
