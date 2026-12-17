package mcpgateway

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/keyval"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// FlowsNamespace is the keyval namespace in-progress authorizations are
// stored under, keyed by their OAuth state, for flowTTL.
const FlowsNamespace = "mcp_oauth_flows"

// flowTTL is how long a member has to finish authorizing with a server once
// they've started.
const flowTTL = 10 * time.Minute

// serverRow is the GORM model for an org's MCP server.
type serverRow struct {
	OrgDID      syntax.DID `gorm:"column:org_did;primaryKey;size:255"`
	Name        ServerName `gorm:"column:name;primaryKey;size:64"`
	Description string     `gorm:"column:description;not null;default:''"`
	URL         string     `gorm:"column:url;not null"`
	AuthType    AuthType   `gorm:"column:auth_type;not null"`
	// IntegrationID is the credentials store integration holding an
	// AuthTypeOAuth server's client and endpoints, or "" for a token or
	// manual server.
	IntegrationID credentials.IntegrationID `gorm:"column:integration_id;size:64;not null;default:''"`
	// Generation is random, and new each time a server is added. Members'
	// tokens are bound to it, so a removed server's tokens, which keyval
	// can't enumerate to delete, never reach one re-added under its name.
	Generation string `gorm:"column:generation;not null"`

	// Legacy: OAuth is the OAuth client configuration of a server added
	// before integrations, in oauth_ columns. New rows leave it empty.
	OAuth oauthConfig `gorm:"embedded;embeddedPrefix:oauth_"`
	// Legacy: OAuthClientSecretEnc is OAuth's client secret encrypted with
	// encrypt.EncryptCBOR, of a server added before integrations. New rows
	// leave it empty.
	OAuthClientSecretEnc string `gorm:"column:oauth_client_secret_enc;not null;default:''"`

	CreatedAt time.Time `gorm:"column:created_at;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

func (serverRow) TableName() string { return "mcp_servers" }

// Models returns the GORM models this package persists, for db.Migrate.
func Models() []any { return []any{&serverRow{}} }

func (r *serverRow) server() *Server {
	return &Server{
		OrgID:       r.OrgDID,
		Name:        r.Name,
		Description: r.Description,
		AuthType:    r.AuthType,
		URL:         r.URL,
	}
}

// grant names did's tokens for r.
func (r *serverRow) grant(did syntax.DID) grant {
	return grant{org: r.OrgDID, server: r.Name, generation: r.Generation, did: did}
}

// flow is an in-progress authorization, as stored in keyval.
type flow struct {
	OrgID      syntax.DID
	Server     ServerName
	Generation string
	DID        syntax.DID
	Verifier   string
}

// OrgMemberships lists the org.atgrp groups a user belongs to, by their
// members spaces. [atgrp.Store] implements it.
type OrgMemberships interface {
	MemberSpaces(ctx context.Context, user syntax.DID) ([]habitat_syntax.SpaceURI, error)
}

// Store manages org MCP server configuration and members' connections to
// those servers. It has three jobs, each its own interface.
type Store interface {
	ServerConfig
	MemberConnections
	ConnectedServers
}

// ServerConfig is an org's MCP servers, as its admins configure them.
type ServerConfig interface {
	// AddServer adds an MCP server to orgID. For an OAuth server it first
	// discovers the server's authorization server and registers pear as a
	// client of it; nobody signs in yet.
	AddServer(ctx context.Context, orgID syntax.DID, server NewServer) (*Server, error)
	// UpdateServer updates an existing org MCP server. It returns
	// ErrServerNotFound if there's no such server.
	UpdateServer(
		ctx context.Context,
		orgID syntax.DID,
		name ServerName,
		update ServerUpdate,
	) (*Server, error)
	// RemoveServer deletes an org's MCP server, with its integration and
	// every connection on it. Members' vault tokens for it are left behind
	// but never used again (see serverRow.Generation).
	RemoveServer(ctx context.Context, orgID syntax.DID, name ServerName) error
	// ListServers lists the MCP servers configured for an org, sorted by
	// name, along with whether did has connected to each one.
	ListServers(ctx context.Context, orgID syntax.DID, did syntax.DID) ([]*ServerWithStatus, error)
}

// MemberConnections is how a member connects to, and disconnects from, their
// org's servers that members reach with their own account. Each call returns
// ErrManualServer for a manual server, which has no per-member connection.
type MemberConnections interface {
	// StartAuthorization begins connecting did to orgID's OAuth server name,
	// returning the authorization URL to send did's browser to; the
	// authorization server redirects back to pear's callback, which calls
	// CompleteAuthorization. It returns ErrTokenRequired for a token server,
	// which is connected to with ConnectWithToken instead.
	StartAuthorization(
		ctx context.Context,
		did syntax.DID,
		orgID syntax.DID,
		name ServerName,
	) (authorizationURL string, err error)
	// CompleteAuthorization finishes the authorization identified by state,
	// exchanging code for the member's tokens and storing them. iss is the
	// authorization response's iss parameter, if any. It returns
	// ErrAuthorizationNotFound for an unknown, used or expired state.
	CompleteAuthorization(ctx context.Context, state, code, iss string) error
	// ConnectWithToken connects did to orgID's token server name with token,
	// did's own access token for it, which is stored encrypted. It returns
	// ErrTokenRequired for an empty token, and ErrTokenNotSupported for an
	// OAuth server, which is connected to with StartAuthorization instead.
	ConnectWithToken(
		ctx context.Context,
		did syntax.DID,
		orgID syntax.DID,
		name ServerName,
		token string,
	) error
	// DisconnectServer deletes did's tokens for orgID's OAuth or token server name, or
	// returns ErrNotConnected if there are none.
	DisconnectServer(ctx context.Context, did syntax.DID, orgID syntax.DID, name ServerName) error
}

type store struct {
	db *gorm.DB
	// creds holds OAuth servers' clients, as integrations.
	creds *credentials.Store
	// vault holds members' tokens.
	vault *tokenVault
	// flows holds in-progress authorizations, keyed by their OAuth state.
	flows  keyval.EncryptedStore
	orgs   OrgMemberships
	client *http.Client
	// callbackURL is pear's OAuth redirect URI, where authorization servers
	// send members' browsers back to.
	callbackURL string
	// presetClients are the OAuth clients pear holds for its presets.
	presetClients map[Preset]PresetClient
}

// NewStore returns a Store keeping server configuration in db, OAuth
// servers' clients as integrations in creds, and members' tokens and
// in-progress authorizations in encKV, which the store namespaces itself.
// client makes every request to MCP servers and their authorization servers,
// and callbackURL is the absolute URL pear serves its OAuth callback at.
func NewStore(
	db *gorm.DB,
	creds *credentials.Store,
	encKV keyval.EncryptedStore,
	orgs OrgMemberships,
	client *http.Client,
	callbackURL string,
	opts ...Option,
) (Store, error) {
	if creds == nil {
		return nil, errors.New("mcpgateway: credential store is required")
	}
	if orgs == nil {
		return nil, errors.New("mcpgateway: org memberships are required")
	}
	if client == nil {
		return nil, errors.New("mcpgateway: http client is required")
	}
	if err := validateServerURL(callbackURL); err != nil {
		return nil, fmt.Errorf("mcpgateway: callback url: %w", err)
	}
	s := &store{
		db:          db,
		creds:       creds,
		vault:       newTokenVault(encKV, client),
		flows:       encKV.Namespace(FlowsNamespace),
		orgs:        orgs,
		client:      client,
		callbackURL: callbackURL,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

func (s *store) getRow(ctx context.Context, orgID syntax.DID, name ServerName) (*serverRow, error) {
	var row serverRow
	err := s.db.WithContext(ctx).
		Where("org_did = ? AND name = ?", orgID, name).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrServerNotFound
	} else if err != nil {
		return nil, fmt.Errorf("get mcp server: %w", err)
	}
	return &row, nil
}

// getMemberRow returns orgID's server name that members connect to
// individually (oauth or token), or ErrManualServer if it's a manual server.
func (s *store) getMemberRow(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
) (*serverRow, error) {
	row, err := s.getRow(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	if row.AuthType == AuthTypeManual {
		return nil, ErrManualServer
	}
	return row, nil
}

// oauthConfig returns row's OAuth client configuration, with its client
// secret, from its integration.
func (s *store) oauthConfig(ctx context.Context, row *serverRow) (*oauthConfig, error) {
	if row.IntegrationID == "" {
		return nil, fmt.Errorf("mcp server %q has no oauth integration", row.Name)
	}
	in, err := s.creds.LegacyIntegrationConfig(ctx, row.OrgDID, row.IntegrationID, mcp.ID)
	if err != nil {
		return nil, fmt.Errorf("get mcp server integration: %w", err)
	}
	ep, err := helpers.MCPOAuthEndpointsFrom(in.Config)
	if err != nil {
		return nil, err
	}
	secret, err := helpers.ClientSecret(in)
	if err != nil {
		return nil, err
	}
	scopes := in.Scopes
	if len(scopes) == 0 {
		scopes = ep.Scopes
	}
	return &oauthConfig{
		Resource:              ep.Resource,
		Issuer:                ep.Issuer,
		AuthURL:               ep.AuthURL,
		TokenURL:              ep.TokenURL,
		IssParameterSupported: ep.IssParameterSupported,
		Scopes:                scopes,
		ClientID:              in.ClientID,
		AuthStyle:             ep.AuthStyle,
		ClientSecret:          secret,
	}, nil
}

// integrationName names the integration of an org's server.
func integrationName(name ServerName) string { return "mcp:" + string(name) }

// putIntegration discovers ns.URL's authorization server, registering
// with it unless ns has a client, and stores the client and endpoints as
// the integration of server name. app is the preset's credentials store
// app, whose secret the integration uses instead of storing one.
func (s *store) putIntegration(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
	ns *NewServer,
	app credentials.PresetID,
) (credentials.IntegrationID, error) {
	var preregistered *helpers.MCPOAuthClient
	if ns.ClientID != "" {
		preregistered = &helpers.MCPOAuthClient{ID: ns.ClientID, Secret: ns.ClientSecret}
	}
	ep, client, err := helpers.DiscoverMCPOAuth(
		ctx, s.client, ns.URL, s.callbackURL, preregistered,
	)
	if err != nil {
		return "", err
	}
	config := ep.Config()
	config["url"] = ns.URL
	in := credentials.NewIntegration{
		Provider: mcp.ID,
		Name:     integrationName(name),
		Scopes:   ep.Scopes,
		Config:   config,
		Preset:   app,
	}
	// A preset's client is pear's, from flags, so rotating it reaches every
	// org: the integration only names it.
	if app == "" {
		in.ClientID = client.ID
		if in.Secret, err = helpers.EncodeClientSecret(client.Secret); err != nil {
			return "", err
		}
	}
	integration, err := s.creds.PutIntegration(ctx, orgID, in)
	if err != nil {
		return "", fmt.Errorf("store mcp server client: %w", err)
	}
	return integration.ID, nil
}

func (s *store) AddServer(ctx context.Context, orgID syntax.DID, ns NewServer) (*Server, error) {
	app, err := s.applyPreset(&ns)
	if err != nil {
		return nil, err
	}
	if err := validateServerName(ns.Name); err != nil {
		return nil, err
	}
	if err := validateServerURL(ns.URL); err != nil {
		return nil, err
	}
	if ns.AuthType != AuthTypeOAuth && ns.AuthType != AuthTypeManual &&
		ns.AuthType != AuthTypeToken {
		return nil, fmt.Errorf("%w: %q", ErrInvalidAuthType, ns.AuthType)
	}
	if ns.ClientSecret != "" && ns.ClientID == "" {
		return nil, ErrClientSecretWithoutID
	}
	if ns.ClientID != "" && ns.AuthType != AuthTypeOAuth {
		return nil, ErrClientNotSupported
	}
	name := ServerName(ns.Name)
	// Checked up front, before registering a client nobody would use.
	if _, err := s.getRow(ctx, orgID, name); err == nil {
		return nil, fmt.Errorf("%w: %q", ErrServerNameTaken, name)
	} else if !errors.Is(err, ErrServerNotFound) {
		return nil, err
	}

	row := &serverRow{
		OrgDID:      orgID,
		Name:        name,
		Description: ns.Description,
		URL:         ns.URL,
		AuthType:    ns.AuthType,
		Generation:  rand.Text(),
	}
	if ns.AuthType == AuthTypeOAuth {
		if row.IntegrationID, err = s.putIntegration(ctx, orgID, name, &ns, app); err != nil {
			return nil, err
		}
	}
	err = s.db.WithContext(ctx).Create(row).Error
	if err != nil && row.IntegrationID != "" {
		// Nothing refers to the integration without its row.
		if delErr := s.creds.DeleteIntegration(
			ctx, orgID, row.IntegrationID, "",
		); delErr != nil {
			err = errors.Join(err, fmt.Errorf("delete mcp server client: %w", delErr))
		}
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return nil, fmt.Errorf("%w: %q", ErrServerNameTaken, name)
	} else if err != nil {
		return nil, fmt.Errorf("insert mcp server: %w", err)
	}
	return row.server(), nil
}

func (s *store) UpdateServer(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
	update ServerUpdate,
) (*Server, error) {
	row, err := s.getRow(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	if update.Description != nil {
		row.Description = *update.Description
	}
	if update.URL != nil && *update.URL != row.URL {
		if row.AuthType != AuthTypeManual {
			return nil, ErrURLImmutable
		}
		if err := validateServerURL(*update.URL); err != nil {
			return nil, err
		}
		row.URL = *update.URL
	}
	if err := s.db.WithContext(ctx).Save(row).Error; err != nil {
		return nil, fmt.Errorf("update mcp server: %w", err)
	}
	return row.server(), nil
}

func (s *store) RemoveServer(ctx context.Context, orgID syntax.DID, name ServerName) error {
	row, err := s.getRow(ctx, orgID, name)
	if err != nil {
		return err
	}
	if row.IntegrationID != "" {
		if err := s.deleteIntegration(ctx, orgID, row.IntegrationID); err != nil {
			return err
		}
	}
	res := s.db.WithContext(ctx).
		Where("org_did = ? AND name = ?", orgID, name).
		Delete(&serverRow{})
	if res.Error != nil {
		return fmt.Errorf("delete mcp server: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrServerNotFound
	}
	return nil
}

// deleteIntegration deletes every connection on the org's integration id,
// so re-adding the server never reuses one, then the integration.
func (s *store) deleteIntegration(
	ctx context.Context,
	orgID syntax.DID,
	id credentials.IntegrationID,
) error {
	conns, err := s.creds.ListIntegrationConnections(ctx, orgID, id)
	if err != nil {
		return fmt.Errorf("list mcp server connections: %w", err)
	}
	for _, c := range conns {
		err := s.creds.DeleteConnection(ctx, orgID, c.ID, "")
		if err != nil && !errors.Is(err, credentials.ErrNotFound) {
			return fmt.Errorf("delete mcp server connection: %w", err)
		}
	}
	err = s.creds.DeleteIntegration(ctx, orgID, id, "")
	if err != nil && !errors.Is(err, credentials.ErrNotFound) {
		return fmt.Errorf("delete mcp server client: %w", err)
	}
	return nil
}

func (s *store) listRows(ctx context.Context, orgID syntax.DID) ([]serverRow, error) {
	var rows []serverRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ?", orgID).
		Order("name").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list mcp servers: %w", err)
	}
	return rows, nil
}

// connected reports whether did can reach row: always for a manual server,
// and for an OAuth server if did holds tokens issued for it.
func (s *store) connected(ctx context.Context, row *serverRow, did syntax.DID) (bool, error) {
	if row.AuthType == AuthTypeManual {
		return true, nil
	}
	_, err := s.vault.get(ctx, row.grant(did))
	if errors.Is(err, ErrNotConnected) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

func (s *store) ListServers(
	ctx context.Context,
	orgID syntax.DID,
	did syntax.DID,
) ([]*ServerWithStatus, error) {
	rows, err := s.listRows(ctx, orgID)
	if err != nil {
		return nil, err
	}
	out := make([]*ServerWithStatus, len(rows))
	for i := range rows {
		connected, err := s.connected(ctx, &rows[i], did)
		if err != nil {
			return nil, err
		}
		out[i] = &ServerWithStatus{Server: rows[i].server(), Connected: connected}
	}
	return out, nil
}

func (s *store) StartAuthorization(
	ctx context.Context,
	did syntax.DID,
	orgID syntax.DID,
	name ServerName,
) (string, error) {
	row, err := s.getMemberRow(ctx, orgID, name)
	if err != nil {
		return "", err
	}
	if row.AuthType == AuthTypeToken {
		return "", ErrTokenRequired
	}
	cfg, err := s.oauthConfig(ctx, row)
	if err != nil {
		return "", err
	}
	state := rand.Text()
	verifier := oauth2.GenerateVerifier()
	if err := s.flows.PutEncrypted(ctx, state, flow{
		OrgID:      orgID,
		Server:     name,
		Generation: row.Generation,
		DID:        did,
		Verifier:   verifier,
	}, flowTTL); err != nil {
		return "", fmt.Errorf("store mcp authorization: %w", err)
	}
	return cfg.authorizationURL(s.callbackURL, state, verifier), nil
}

func (s *store) CompleteAuthorization(ctx context.Context, state, code, iss string) error {
	if state == "" {
		return ErrAuthorizationNotFound
	}
	// Consumed first, so a state can't be replayed even if exchanging fails.
	var f flow
	err := s.flows.ConsumeEncrypted(ctx, state, &f)
	if errors.Is(err, keyval.ErrNotFound) {
		return ErrAuthorizationNotFound
	} else if err != nil {
		return fmt.Errorf("get mcp authorization: %w", err)
	}
	row, err := s.getRow(ctx, f.OrgID, f.Server)
	if err != nil {
		return err
	}
	if row.Generation != f.Generation {
		// Removed, and re-added, while the member was authorizing.
		return ErrServerNotFound
	}
	cfg, err := s.oauthConfig(ctx, row)
	if err != nil {
		return err
	}
	if err := cfg.checkIssuer(iss); err != nil {
		return err
	}
	if code == "" {
		return fmt.Errorf("%w: no authorization code", ErrAuthorizationFailed)
	}
	token, err := cfg.exchange(ctx, s.client, s.callbackURL, code, f.Verifier)
	if err != nil {
		return err
	}
	return s.vault.put(ctx, row.grant(f.DID), token)
}

func (s *store) ConnectWithToken(
	ctx context.Context,
	did syntax.DID,
	orgID syntax.DID,
	name ServerName,
	token string,
) error {
	row, err := s.getMemberRow(ctx, orgID, name)
	if err != nil {
		return err
	}
	if row.AuthType != AuthTypeToken {
		return ErrTokenNotSupported
	}
	if token == "" {
		return ErrTokenRequired
	}
	// A personal access token has no expiry or refresh token.
	return s.vault.put(ctx, row.grant(did), &oauth2.Token{
		AccessToken: token,
		TokenType:   "Bearer",
	})
}

func (s *store) DisconnectServer(
	ctx context.Context,
	did syntax.DID,
	orgID syntax.DID,
	name ServerName,
) error {
	row, err := s.getMemberRow(ctx, orgID, name)
	if err != nil {
		return err
	}
	g := row.grant(did)
	if _, err := s.vault.get(ctx, g); err != nil {
		return err
	}
	return s.vault.delete(ctx, g)
}

func (s *store) ListConnectedServers(
	ctx context.Context,
	did syntax.DID,
	orgID syntax.DID,
) ([]*Server, error) {
	memberSpaces, err := s.orgs.MemberSpaces(ctx, did)
	if err != nil {
		return nil, fmt.Errorf("list member spaces: %w", err)
	}
	if !slices.ContainsFunc(memberSpaces, func(space habitat_syntax.SpaceURI) bool {
		return space.SpaceAuthority() == orgID
	}) {
		return nil, nil
	}
	rows, err := s.listRows(ctx, orgID)
	if err != nil {
		return nil, err
	}
	var out []*Server
	for i := range rows {
		connected, err := s.connected(ctx, &rows[i], did)
		if err != nil {
			return nil, err
		}
		if connected {
			out = append(out, rows[i].server())
		}
	}
	return out, nil
}

func (s *store) Downstream(
	ctx context.Context,
	did syntax.DID,
	orgID syntax.DID,
	name ServerName,
) (*Downstream, error) {
	row, err := s.getRow(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	if row.AuthType == AuthTypeManual {
		return &Downstream{URL: row.URL, Client: s.client}, nil
	}
	g := row.grant(did)
	token, err := s.vault.get(ctx, g)
	if err != nil {
		return nil, err
	}
	if token.needsRefresh() {
		cfg, err := s.oauthConfig(ctx, row)
		if err != nil {
			return nil, err
		}
		if token, err = s.vault.refresh(ctx, g, cfg); err != nil {
			return nil, err
		}
	}
	return &Downstream{
		URL:    row.URL,
		Client: s.client,
		Headers: map[string]string{
			"Authorization": token.oauth2().Type() + " " + token.AccessToken,
		},
	}, nil
}
