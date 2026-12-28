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
	"github.com/habitat-network/habitat/internal/credentials/providers/gong"
	"github.com/habitat-network/habitat/internal/credentials/providers/notion"
	"github.com/habitat-network/habitat/internal/credentials/providers/salesforce"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/mcpserver"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/search"
)

var (
	fDebug                      = "debug"
	fDomain                     = "domain"
	fDB                         = "db"
	fPort                       = "port"
	fPdsCredEncryptKey          = "pds_cred_encrypt_key"
	fCredentialKeyset           = "credential_keyset"
	fSpaceSigningKey            = "space_signing_key"
	fOauthServerSecret          = "oauth_server_secret"
	fOauthClientSecret          = "oauth_client_secret"
	fHiveDomain                 = "hive_domain"
	fGoogleClientID             = "google_client_id"
	fGoogleClientSecret         = "google_client_secret"
	fPdsOauthClientUri          = "pds_oauth_client_uri"
	fUiDevProxy                 = "ui_dev_proxy"
	fUiPublicDir                = "ui_public_dir"
	fTrustedProxies             = "trusted_proxies"
	fPlcURL                     = "plc_url"
	fAllowPrivateNets           = "allow_private_networks"
	fCredentialTestProviders    = "credential_test_providers"
	fBuiltinApps                = "builtin_app"
	fBlobBucket                 = "blob_bucket"
	fMeilisearchURL             = "meilisearch_url"
	fMeilisearchAPIKey          = "meilisearch_api_key"
	fSearchIndex                = "search_index"
	fEmbedderURL                = "embedder_url"
	fEmbedderAPIKey             = "embedder_api_key"
	fEmbedderModel              = "embedder_model"
	fEmbedderDimensions         = "embedder_dimensions"
	fSemanticRatio              = "search_semantic_ratio"
	fSearchMinScore             = "search_min_score"
	fMCPTextOverrides           = "mcp_text_overrides"
	fCredentialGoogleID         = "credential_google_client_id"
	fCredentialGoogleSecret     = "credential_google_client_secret"
	fCredentialGoogleDirectory  = "credential_google_directory"
	fCredentialSlackID          = "credential_slack_client_id"
	fCredentialSlackSecret      = "credential_slack_client_secret"
	fCredentialSlackSigning     = "credential_slack_signing_secret"
	fCredentialNotionID         = "credential_notion_client_id"
	fCredentialNotionSecret     = "credential_notion_client_secret"
	fCredentialSalesforceID     = "credential_salesforce_client_id"
	fCredentialSalesforceSecret = "credential_salesforce_client_secret"
	fCredentialGongID           = "credential_gong_client_id"
	fCredentialGongSecret       = "credential_gong_client_secret"
	fCredentialGitHubID         = "credential_github_client_id"
	fCredentialGitHubKey        = "credential_github_private_key"
	fCredentialGitHubWebhook    = "credential_github_webhook_secret"
	fCredentialGitHubSlug       = "credential_github_slug"
	fCredentialGitHubSecret     = "credential_github_client_secret"
	fSlackHost                  = "slack_host"
	fGitHubWebHost              = "github_web_host"
	fGitHubAPIHost              = "github_api_host"
	fGoogleHost                 = "google_host"
	fNotionHost                 = "notion_host"
	fSalesforceHost             = "salesforce_host"
	fGongHost                   = "gong_host"
	fDecisionsURL               = "decisions_url"
	fDecisionsAPIKey            = "decisions_api_key"
	fDecisionsModel             = "decisions_model"
	fRerankURL                  = "rerank_url"
	fRerankAPIKey               = "rerank_api_key"
	fRerankModel                = "rerank_model"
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
			Usage:   "Let pear reach loopback and private-network addresses (and syncer notification endpoints over http) on outbound calls to hosts that callers and org admins choose: notification endpoints, MCP servers, LLM connections, the sources apps reach through the credential store, the authorities of spaces hosted elsewhere, the PDSes and services pear forwards XRPC calls to, and the metadata and keys of OAuth clients. Pear refuses these by default. For test beds and local development",
			Sources: getSources(fAllowPrivateNets),
		},
		&cli.BoolFlag{
			Name:    fCredentialTestProviders,
			Usage:   "Register the credential store's test-only providers (fakechat, for a fake chat source that connectors are tested against). For test beds",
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
			Name:    fCredentialGoogleID,
			Usage:   "OAuth client ID Habitat uses to connect Google Drive, Calendar, Gmail and Cloud, shared by all orgs; an org can register its own client instead. Register it with pear's /mcp-oauth/callback and /oauth/credential-callback as redirect URIs. Unset leaves Google to orgs' own clients",
			Sources: getSources(fCredentialGoogleID),
		},
		&cli.StringFlag{
			Name:    fCredentialGoogleSecret,
			Usage:   "OAuth client secret for --" + fCredentialGoogleID,
			Sources: getSources(fCredentialGoogleSecret),
		},
		&cli.BoolFlag{
			Name:    fCredentialGoogleDirectory,
			Usage:   "Ask orgs that connect Google Drive to also let Habitat read their domain's users and groups, which the Drive connector needs. The Google OAuth client must have the Admin SDK API enabled and its two directory scopes on the consent screen",
			Sources: getSources(fCredentialGoogleDirectory),
		},
		&cli.StringFlag{
			Name:    fCredentialSlackID,
			Usage:   "OAuth client ID Habitat uses to connect Slack, shared by all orgs; an org can register its own client instead. Register it with pear's /mcp-oauth/callback and /oauth/credential-callback as redirect URIs. Unset leaves Slack to orgs' own clients",
			Sources: getSources(fCredentialSlackID),
		},
		&cli.StringFlag{
			Name:    fCredentialSlackSecret,
			Usage:   "OAuth client secret for --" + fCredentialSlackID,
			Sources: getSources(fCredentialSlackSecret),
		},
		&cli.StringFlag{
			Name:    fCredentialSlackSigning,
			Usage:   "Signing secret of Habitat's Slack app (--" + fCredentialSlackID + "), which verifies Slack's webhooks",
			Sources: getSources(fCredentialSlackSigning),
		},
		&cli.StringFlag{
			Name:    fCredentialNotionID,
			Usage:   "OAuth client ID of Habitat's public Notion integration, shared by all orgs; an org can register its own client instead. Register it with pear's /oauth/credential-callback as redirect URI. Unset leaves Notion to orgs' own clients",
			Sources: getSources(fCredentialNotionID),
		},
		&cli.StringFlag{
			Name:    fCredentialNotionSecret,
			Usage:   "OAuth client secret for --" + fCredentialNotionID,
			Sources: getSources(fCredentialNotionSecret),
		},
		&cli.StringFlag{
			Name:    fCredentialSalesforceID,
			Usage:   "Consumer key of Habitat's Salesforce external client app, shared by all orgs; an org can register its own client instead. Register it with pear's /oauth/credential-callback as callback URL and the api, refresh_token and openid scopes. Unset leaves Salesforce to orgs' own clients",
			Sources: getSources(fCredentialSalesforceID),
		},
		&cli.StringFlag{
			Name:    fCredentialSalesforceSecret,
			Usage:   "Consumer secret for --" + fCredentialSalesforceID,
			Sources: getSources(fCredentialSalesforceSecret),
		},
		&cli.StringFlag{
			Name:    fCredentialGongID,
			Usage:   "OAuth client ID of Habitat's Gong integration, shared by all orgs; an org can register its own client instead. Register it with pear's /oauth/credential-callback as redirect URI and every scope the gong provider asks for. Unset leaves Gong to orgs' own clients",
			Sources: getSources(fCredentialGongID),
		},
		&cli.StringFlag{
			Name:    fCredentialGongSecret,
			Usage:   "OAuth client secret for --" + fCredentialGongID,
			Sources: getSources(fCredentialGongSecret),
		},
		&cli.StringFlag{
			Name:    fCredentialGitHubID,
			Usage:   "Client ID of Habitat's GitHub App, which orgs install to connect GitHub",
			Sources: getSources(fCredentialGitHubID),
		},
		&cli.StringFlag{
			Name:    fCredentialGitHubKey,
			Usage:   "PEM private key of the GitHub App (--" + fCredentialGitHubID + "), which signs its JWTs",
			Sources: getSources(fCredentialGitHubKey),
		},
		&cli.StringFlag{
			Name:    fCredentialGitHubWebhook,
			Usage:   "Webhook secret of the GitHub App (--" + fCredentialGitHubID + ")",
			Sources: getSources(fCredentialGitHubWebhook),
		},
		&cli.StringFlag{
			Name:    fCredentialGitHubSlug,
			Usage:   "Slug of the GitHub App (--" + fCredentialGitHubID + "), which names its install page",
			Sources: getSources(fCredentialGitHubSlug),
		},
		&cli.StringFlag{
			Name:    fCredentialGitHubSecret,
			Usage:   "Client secret of the GitHub App (--" + fCredentialGitHubID + "), which pear checks with that whoever installs it owns the account. Without it no install is taken",
			Sources: getSources(fCredentialGitHubSecret),
		},
		&cli.StringFlag{
			Name:    fSlackHost,
			Usage:   "Host serving Slack's OAuth pages and Web API. A fake Slack's host in test beds",
			Value:   slack.DefaultHost,
			Sources: getSources(fSlackHost),
		},
		&cli.StringFlag{
			Name:    fGitHubWebHost,
			Usage:   "Host serving GitHub's app install pages and sign-in. A fake GitHub's host in test beds",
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
			Name:    fGoogleHost,
			Usage:   "Host of a fake Google serving Google's OAuth pages, token endpoint and product APIs, in test beds. Unset uses Google's own hosts",
			Sources: getSources(fGoogleHost),
		},
		&cli.StringFlag{
			Name:    fNotionHost,
			Usage:   "Host serving Notion's OAuth pages, token endpoint and API. A fake Notion's host in test beds",
			Value:   notion.DefaultHost,
			Sources: getSources(fNotionHost),
		},
		&cli.StringFlag{
			Name:    fSalesforceHost,
			Usage:   "Host serving Salesforce's sign-in pages and token endpoint, for connections that name no sandbox or My Domain. A fake Salesforce's host in test beds",
			Value:   salesforce.DefaultHost,
			Sources: getSources(fSalesforceHost),
		},
		&cli.StringFlag{
			Name:    fGongHost,
			Usage:   "Host serving Gong's OAuth pages and token endpoint. A fake Gong's host in test beds",
			Value:   gong.DefaultHost,
			Sources: getSources(fGongHost),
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
		HostKey:                 hostKey,
		OAuthServerSecret:       oauthServerSecret,
		OAuthClientSecret:       cmd.String(fOauthClientSecret),
		CredentialKey:           credentialKey,
		CredentialSealer:        credentialSealer,
		Google: services.OAuthApp{
			ClientID: cmd.String(fGoogleClientID),
			Secret:   cmd.String(fGoogleClientSecret),
		},
		CredentialGoogle: services.OAuthApp{
			ClientID: cmd.String(fCredentialGoogleID),
			Secret:   cmd.String(fCredentialGoogleSecret),
		},
		CredentialGoogleDirectory: cmd.Bool(fCredentialGoogleDirectory),
		CredentialSlack: services.SlackApp{
			ClientID:      cmd.String(fCredentialSlackID),
			Secret:        cmd.String(fCredentialSlackSecret),
			SigningSecret: cmd.String(fCredentialSlackSigning),
		},
		CredentialNotion: services.OAuthApp{
			ClientID: cmd.String(fCredentialNotionID),
			Secret:   cmd.String(fCredentialNotionSecret),
		},
		CredentialSalesforce: services.OAuthApp{
			ClientID: cmd.String(fCredentialSalesforceID),
			Secret:   cmd.String(fCredentialSalesforceSecret),
		},
		CredentialGong: services.OAuthApp{
			ClientID: cmd.String(fCredentialGongID),
			Secret:   cmd.String(fCredentialGongSecret),
		},
		CredentialGitHub: services.GitHubApp{
			ClientID:      cmd.String(fCredentialGitHubID),
			PrivateKey:    cmd.String(fCredentialGitHubKey),
			WebhookSecret: cmd.String(fCredentialGitHubWebhook),
			Slug:          cmd.String(fCredentialGitHubSlug),
			ClientSecret:  cmd.String(fCredentialGitHubSecret),
		},
		SourceHosts: services.SourceHosts{
			Slack:      cmd.String(fSlackHost),
			GitHubWeb:  cmd.String(fGitHubWebHost),
			GitHubAPI:  cmd.String(fGitHubAPIHost),
			Google:     cmd.String(fGoogleHost),
			Notion:     cmd.String(fNotionHost),
			Salesforce: cmd.String(fSalesforceHost),
			Gong:       cmd.String(fGongHost),
		},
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
