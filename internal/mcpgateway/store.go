package mcpgateway

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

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
	// Legacy: Generation bound members' vault tokens to the row they were
	// issued for. Nothing reads it; new rows write a random one because the
	// column is NOT NULL.
	Generation string `gorm:"column:generation;not null"`

	// Legacy: OAuth is the OAuth client configuration of a server added
	// before integrations, in oauth_ columns. New rows leave it empty.
	OAuth legacyOAuthColumns `gorm:"embedded;embeddedPrefix:oauth_"`
	// Legacy: OAuthClientSecretEnc is OAuth's client secret encrypted with
	// encrypt.EncryptCBOR, of a server added before integrations. New rows
	// leave it empty.
	OAuthClientSecretEnc string `gorm:"column:oauth_client_secret_enc;not null;default:''"`

	CreatedAt time.Time `gorm:"column:created_at;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

func (serverRow) TableName() string { return "mcp_servers" }

// Legacy: legacyOAuthColumns are the oauth_ columns of mcp_servers, which
// rows added before integrations hold and nothing in this package reads. They
// are kept, with their names and types, until a later release drops them.
type legacyOAuthColumns struct {
	Resource              string `gorm:"column:resource;not null;default:''"`
	Issuer                string `gorm:"column:issuer;not null;default:''"`
	AuthURL               string `gorm:"column:auth_url;not null;default:''"`
	TokenURL              string `gorm:"column:token_url;not null;default:''"`
	IssParameterSupported bool   `gorm:"column:iss_parameter_supported;not null;default:false"`
	// Scopes are space-separated.
	Scopes    string `gorm:"column:scopes;not null;default:''"`
	ClientID  string `gorm:"column:client_id;not null;default:''"`
	AuthStyle int    `gorm:"column:auth_style;not null;default:0"`
}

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
	// MoveLegacyCredentials copies OAuth servers' clients and members'
	// tokens stored before the credentials store into it. legacyKey is the
	// key they were encrypted with. It's idempotent, so `pear migrate` runs
	// it every time.
	MoveLegacyCredentials(ctx context.Context, legacyKey []byte) error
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
	// every member's connection to it, so a server re-added under its name
	// never reuses them.
	// actor is the admin removing it, for the credential store's audit events.
	RemoveServer(ctx context.Context, orgID syntax.DID, name ServerName, actor syntax.DID) error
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
	// did's own access token for it, replacing any token did gave before. It returns
	// ErrTokenRequired for an empty token, and ErrTokenNotSupported for an
	// OAuth server, which is connected to with StartAuthorization instead.
	ConnectWithToken(
		ctx context.Context,
		did syntax.DID,
		orgID syntax.DID,
		name ServerName,
		token string,
	) error
	// DisconnectServer deletes did's connection to orgID's OAuth or token
	// server name, or returns ErrNotConnected if there is none.
	DisconnectServer(ctx context.Context, did syntax.DID, orgID syntax.DID, name ServerName) error
}

type store struct {
	db *gorm.DB
	// creds holds OAuth servers' clients, as integrations, and members'
	// sign-ins, as their connections.
	creds  *credentials.Store
	orgs   OrgMemberships
	client *http.Client
	// callbackURL is pear's OAuth redirect URI, where authorization servers
	// send members' browsers back to.
	callbackURL string
	// presetClients are the OAuth clients pear holds for its presets.
	presetClients map[Preset]PresetClient
}

// NewStore returns a Store keeping server configuration in db, and OAuth
// servers' clients and members' sign-ins in creds. client makes OAuth
// discovery requests and every request to manual servers (creds' own clients
// reach the others), and callbackURL is the absolute URL pear serves its
// OAuth callback at.
func NewStore(
	db *gorm.DB,
	creds *credentials.Store,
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

// connectionName names did's connection to an org's server, and the server's
// integration.
func connectionName(name ServerName) string { return "mcp:" + string(name) }

// memberConnection finds a member's connection named for row among conns,
// their connections in row's org. It may be stale: one on an integration
// other than row's is left from a server removed while the member was
// signing in to it (see isFor).
func memberConnection(
	row *serverRow,
	conns []credentials.Connection,
) (credentials.Connection, bool) {
	i := slices.IndexFunc(conns, func(c credentials.Connection) bool {
		return c.Provider == mcp.ID && c.Name == connectionName(row.Name)
	})
	if i < 0 {
		return credentials.Connection{}, false
	}
	return conns[i], true
}

// isFor reports whether c, named for row, is a connection to it rather than
// a stale one.
func isFor(c credentials.Connection, row *serverRow) bool {
	return c.Integration == row.IntegrationID
}

// getConnection returns did's connection to row, active or not, or
// ErrNotConnected.
func (s *store) getConnection(
	ctx context.Context,
	row *serverRow,
	did syntax.DID,
) (credentials.Connection, error) {
	conns, err := s.creds.ListConnections(ctx, row.OrgDID, did)
	if err != nil {
		return credentials.Connection{}, fmt.Errorf("list mcp connections: %w", err)
	}
	c, ok := memberConnection(row, conns)
	if !ok || !isFor(c, row) {
		return credentials.Connection{}, ErrNotConnected
	}
	return c, nil
}

// connectInput is how did connects to row, replacing their connection to it
// if they have one. A stale connection in the way is deleted.
func (s *store) connectInput(
	ctx context.Context,
	row *serverRow,
	did syntax.DID,
) (credentials.ConnectInput, error) {
	in := credentials.ConnectInput{
		Org:         row.OrgDID,
		Member:      did,
		Provider:    mcp.ID,
		Integration: row.IntegrationID,
		Name:        connectionName(row.Name),
		Params:      credentials.Params{"url": row.URL},
		Actor:       did,
	}
	conns, err := s.creds.ListConnections(ctx, row.OrgDID, did)
	if err != nil {
		return credentials.ConnectInput{}, fmt.Errorf("list mcp connections: %w", err)
	}
	c, ok := memberConnection(row, conns)
	switch {
	case !ok:
	case isFor(c, row):
		in.Reconnect = c.ID
	default:
		err := s.creds.DeleteConnection(ctx, row.OrgDID, c.ID, did)
		if err != nil && !errors.Is(err, credentials.ErrNotFound) {
			return credentials.ConnectInput{}, fmt.Errorf("delete stale mcp connection: %w", err)
		}
	}
	return in, nil
}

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
	return s.storeIntegration(ctx, orgID, name, ns.URL, ep, client, app, ns.Actor)
}

// storeIntegration stores client and the endpoints ep of the server name at
// serverURL as its integration, replacing any there. app is the preset's
// credentials store app, whose client the integration names instead of
// storing client.
func (s *store) storeIntegration(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
	serverURL string,
	ep helpers.MCPOAuthEndpoints,
	client helpers.MCPOAuthClient,
	app credentials.PresetID,
	actor syntax.DID,
) (credentials.IntegrationID, error) {
	config := ep.Config()
	config["url"] = serverURL
	in := credentials.NewIntegration{
		Provider: mcp.ID,
		Name:     connectionName(name),
		Scopes:   ep.Scopes,
		Config:   config,
		Preset:   app,
		Actor:    actor,
	}
	// A preset's client is pear's, from flags, so rotating it reaches every
	// org: the integration only names it.
	if app == "" {
		var err error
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
			ctx, orgID, row.IntegrationID, ns.Actor,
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

func (s *store) RemoveServer(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
	actor syntax.DID,
) error {
	row, err := s.getRow(ctx, orgID, name)
	if err != nil {
		return err
	}
	if err := s.deleteConnections(ctx, row, actor); err != nil {
		return err
	}
	if row.IntegrationID != "" {
		err := s.creds.DeleteIntegration(ctx, orgID, row.IntegrationID, actor)
		if err != nil && !errors.Is(err, credentials.ErrNotFound) {
			return fmt.Errorf("delete mcp server client: %w", err)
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

// deleteConnections deletes every member's connection to row, so re-adding
// the server never reuses one. A token server has no integration, so its
// connections are those without one named for it.
func (s *store) deleteConnections(
	ctx context.Context,
	row *serverRow,
	actor syntax.DID,
) error {
	conns, err := s.creds.ListIntegrationConnections(ctx, row.OrgDID, row.IntegrationID)
	if err != nil {
		return fmt.Errorf("list mcp server connections: %w", err)
	}
	for _, c := range conns {
		if c.Provider != mcp.ID || c.Name != connectionName(row.Name) {
			continue
		}
		err := s.creds.DeleteConnection(ctx, row.OrgDID, c.ID, actor)
		if err != nil && !errors.Is(err, credentials.ErrNotFound) {
			return fmt.Errorf("delete mcp server connection: %w", err)
		}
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

// connected reports whether a member whose connections in row's org are
// conns can reach row: always for a manual server, else if they have an
// active connection to it. One that needs reauthorization doesn't count.
func connected(row *serverRow, conns []credentials.Connection) bool {
	if row.AuthType == AuthTypeManual {
		return true
	}
	c, ok := memberConnection(row, conns)
	return ok && isFor(c, row) && c.Status == credentials.StatusActive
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
	conns, err := s.creds.ListConnections(ctx, orgID, did)
	if err != nil {
		return nil, fmt.Errorf("list mcp connections: %w", err)
	}
	out := make([]*ServerWithStatus, len(rows))
	for i := range rows {
		out[i] = &ServerWithStatus{
			Server:    rows[i].server(),
			Connected: connected(&rows[i], conns),
		}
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
	in, err := s.connectInput(ctx, row, did)
	if err != nil {
		return "", err
	}
	authURL, err := s.creds.StartConnection(ctx, in, s.callbackURL)
	if err != nil {
		return "", fmt.Errorf("start mcp authorization: %w", err)
	}
	return authURL, nil
}

func (s *store) CompleteAuthorization(ctx context.Context, state, code, iss string) error {
	if state == "" {
		return ErrAuthorizationNotFound
	}
	callback := url.Values{"state": {state}}
	if code != "" {
		callback.Set("code", code)
	}
	if iss != "" {
		callback.Set("iss", iss)
	}
	// The state is consumed first, so it can't be replayed even if
	// completing fails.
	_, err := s.creds.CompleteConnectionByState(ctx, state, callback)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, credentials.ErrFlowNotFound):
		return ErrAuthorizationNotFound
	case errors.Is(err, credentials.ErrNotFound):
		// The server's integration, or the connection being replaced, went
		// while the member was authorizing: the server was removed.
		return ErrServerNotFound
	default:
		// The store keeps no distinction between a response the
		// authorization server refused or pear couldn't verify, and a
		// failure of its own.
		return fmt.Errorf("%w: %w", ErrAuthorizationFailed, err)
	}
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
	in, err := s.connectInput(ctx, row, did)
	if err != nil {
		return err
	}
	if _, err := s.creds.ConnectWithForm(ctx, in, map[string]string{"token": token}); err != nil {
		return fmt.Errorf("store mcp token: %w", err)
	}
	return nil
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
	c, err := s.getConnection(ctx, row, did)
	if err != nil {
		return err
	}
	err = s.creds.DeleteConnection(ctx, orgID, c.ID, did)
	if errors.Is(err, credentials.ErrNotFound) {
		return ErrNotConnected
	} else if err != nil {
		return fmt.Errorf("delete mcp connection: %w", err)
	}
	return nil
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
	conns, err := s.creds.ListConnections(ctx, orgID, did)
	if err != nil {
		return nil, fmt.Errorf("list mcp connections: %w", err)
	}
	var out []*Server
	for i := range rows {
		if connected(&rows[i], conns) {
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
	c, err := s.getConnection(ctx, row, did)
	if err != nil {
		return nil, err
	}
	if c.Status != credentials.StatusActive {
		return nil, ErrNotConnected
	}
	rt, err := s.creds.Transport(ctx, credentials.Use{
		Org:        orgID,
		Connection: c.ID,
		Consumer:   credentials.ConsumerMCPGateway,
		Actor:      did,
	})
	if errors.Is(err, credentials.ErrDenied) {
		// Not a member of the org, or the connection was just marked as
		// needing reauthorization.
		return nil, fmt.Errorf("%w: %w", ErrNotConnected, err)
	} else if err != nil {
		return nil, fmt.Errorf("reach mcp server: %w", err)
	}
	return &Downstream{
		URL: row.URL,
		Client: &http.Client{
			Transport: rt,
			// The transport never follows a redirect, and neither may its
			// client: see credentials.Store.Transport.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}
