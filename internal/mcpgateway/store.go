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
	OrgDID      syntax.DID `gorm:"column:org_did;primaryKey;size:255;uniqueIndex:idx_mcp_servers_org_provider,priority:1,where:provider <> ''"`
	Name        ServerName `gorm:"column:name;primaryKey;size:64"`
	Description string     `gorm:"column:description;not null;default:''"`
	URL         string     `gorm:"column:url;not null"`
	AuthType    AuthType   `gorm:"column:auth_type;not null"`
	// ClientID is the org's credentials store client holding an
	// AuthTypeOAuth server's client and endpoints, or "" for a token or
	// manual server.
	ClientID credentials.ClientID `gorm:"column:client_id;size:64;not null;default:''"`
	// Provider is the credential provider whose MCP server this is, or "" for
	// a custom server. An org has at most one server per provider (see
	// AddServer). A provider's server has no client: members reach it with
	// their own connections of the provider, and AuthType is derived from the
	// provider's connector when it is added.
	Provider credentials.ProviderID `gorm:"column:provider;size:64;not null;default:'';uniqueIndex:idx_mcp_servers_org_provider,priority:2,where:provider <> ''"`
	// Legacy: Generation bound members' vault tokens to the row they were
	// issued for. Nothing reads it; new rows write a random one because the
	// column is NOT NULL.
	Generation string `gorm:"column:generation;not null"`

	// Legacy: OAuth is the OAuth client configuration of a server added
	// before the credentials store, in oauth_ columns. Nothing reads it; new
	// rows leave it empty.
	OAuth legacyOAuthColumns `gorm:"embedded;embeddedPrefix:oauth_"`
	// Legacy: OAuthClientSecretEnc is OAuth's client secret encrypted with
	// encrypt.EncryptCBOR, of a server added before the credentials store.
	// Nothing reads it; new rows leave it empty.
	OAuthClientSecretEnc string `gorm:"column:oauth_client_secret_enc;not null;default:''"`

	CreatedAt time.Time `gorm:"column:created_at;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

func (serverRow) TableName() string { return "mcp_servers" }

// Legacy: legacyOAuthColumns are the oauth_ columns of mcp_servers, which
// rows added before the credentials store hold and nothing reads. They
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
		Provider:    r.Provider,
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
	// RemoveServer deletes an org's MCP server. A custom server goes with its
	// client and every member's connection to it, so a server re-added under
	// its name never reuses them; a provider's server leaves members'
	// connections, which are their accounts at the provider.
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
	// server name, or returns ErrNotConnected if there is none. For a
	// provider's server that is did's connection of the provider, which
	// every use of it loses.
	DisconnectServer(ctx context.Context, did syntax.DID, orgID syntax.DID, name ServerName) error
}

type store struct {
	db *gorm.DB
	// creds holds OAuth servers' clients, as the org's clients, and members'
	// sign-ins, as their connections.
	creds *credentials.Store
	// reg is creds' providers, whose MCP servers orgs may add.
	reg    *credentials.Registry
	orgs   OrgMemberships
	client *http.Client
	// callbackURL is pear's OAuth redirect URI, where authorization servers
	// send members' browsers back to.
	callbackURL string
}

// NewStore returns a Store keeping server configuration in db, and custom
// servers' clients and members' connections in creds, whose providers are
// reg: the ones with an MCPURL are the servers an org may add by provider.
// client makes OAuth discovery requests and every request to manual servers
// (creds' own clients reach the others), and callbackURL is the absolute URL
// pear serves its OAuth callback at.
func NewStore(
	db *gorm.DB,
	creds *credentials.Store,
	reg *credentials.Registry,
	orgs OrgMemberships,
	client *http.Client,
	callbackURL string,
) (Store, error) {
	if creds == nil {
		return nil, errors.New("mcpgateway: credential store is required")
	}
	if reg == nil {
		return nil, errors.New("mcpgateway: credential providers are required")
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
	return &store{
		db:          db,
		creds:       creds,
		reg:         reg,
		orgs:        orgs,
		client:      client,
		callbackURL: callbackURL,
	}, nil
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

// mcpApp is the app of the org client rows holding custom servers'
// clients, one per server, named for it.
const mcpApp credentials.AppID = "mcp"

// connectionName names did's connection to an org's server.
func connectionName(name ServerName) string { return "mcp:" + string(name) }

// memberConnection finds a member's connection named for row, a custom
// server, among conns, their connections in row's org. It may be stale: one
// on a client other than row's is left from a server removed while the
// member was signing in to it (see isFor).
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
	return c.Client == row.ClientID
}

// providerConnection finds a member's connection of provider among conns,
// their connections in its org: the oldest, if they have several.
func providerConnection(
	provider credentials.ProviderID,
	conns []credentials.Connection,
) (credentials.Connection, bool) {
	var oldest credentials.Connection
	found := false
	for _, c := range conns {
		if c.Provider != provider {
			continue
		}
		if !found || c.CreatedAt.Before(oldest.CreatedAt) ||
			(c.CreatedAt.Equal(oldest.CreatedAt) && c.ID < oldest.ID) {
			oldest, found = c, true
		}
	}
	return oldest, found
}

// connectionTo finds a member's connection to row among conns, their
// connections in row's org, active or not: their connection of row's
// provider, or for a custom server the one named for it.
func connectionTo(
	row *serverRow,
	conns []credentials.Connection,
) (credentials.Connection, bool) {
	if row.Provider != "" {
		return providerConnection(row.Provider, conns)
	}
	c, ok := memberConnection(row, conns)
	return c, ok && isFor(c, row)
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
	c, ok := connectionTo(row, conns)
	if !ok {
		return credentials.Connection{}, ErrNotConnected
	}
	return c, nil
}

// connectInput is how did connects to row, replacing their connection to it
// if they have one. For a custom server, a stale connection in the way is
// deleted; for a provider's server, a new connection is named after the
// provider and none of taken (see providerConnectInput).
func (s *store) connectInput(
	ctx context.Context,
	row *serverRow,
	did syntax.DID,
	taken []string,
) (credentials.ConnectInput, error) {
	if row.Provider != "" {
		return s.providerConnectInput(ctx, row, did, taken)
	}
	in := credentials.ConnectInput{
		Org:      row.OrgDID,
		Member:   did,
		Provider: mcp.ID,
		Client:   row.ClientID,
		Name:     connectionName(row.Name),
		Params:   credentials.Params{"url": row.URL},
		Actor:    did,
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

// maxNameSuffix bounds the suffixes providerConnectInput tries.
const maxNameSuffix = 100

// providerConnectInput is how did connects to row, a provider's server:
// reconnecting their connection of the provider if they have one, else
// creating one named after the provider, with a suffix (" 2", " 3") if did
// has a connection of that name already or it is in taken.
func (s *store) providerConnectInput(
	ctx context.Context,
	row *serverRow,
	did syntax.DID,
	taken []string,
) (credentials.ConnectInput, error) {
	p, ok := s.reg.Get(row.Provider)
	if !ok {
		return credentials.ConnectInput{}, fmt.Errorf("%w: %q", ErrUnknownPreset, row.Provider)
	}
	in := credentials.ConnectInput{
		Org:      row.OrgDID,
		Member:   did,
		Provider: p.ID,
		Actor:    did,
	}
	conns, err := s.creds.ListConnections(ctx, row.OrgDID, did)
	if err != nil {
		return credentials.ConnectInput{}, fmt.Errorf("list mcp connections: %w", err)
	}
	if c, ok := providerConnection(p.ID, conns); ok {
		in.Reconnect = c.ID
		return in, nil
	}
	used := func(name string) bool {
		return slices.Contains(taken, name) ||
			slices.ContainsFunc(
				conns,
				func(c credentials.Connection) bool { return c.Name == name },
			)
	}
	base := p.Name
	if base == "" {
		base = string(p.ID)
	}
	in.Name = base
	for n := 2; used(in.Name); n++ {
		if n > maxNameSuffix {
			return credentials.ConnectInput{}, fmt.Errorf("%w: %q", credentials.ErrNameTaken, base)
		}
		in.Name = fmt.Sprintf("%s %d", base, n)
	}
	return in, nil
}

// providerServer fills ns, a provider's server, from its provider: the URL
// is the provider's MCPURL, and the auth type follows its connect flow.
func (s *store) providerServer(ctx context.Context, orgID syntax.DID, ns *NewServer) error {
	if ns.URL != "" || ns.AuthType != "" || ns.ClientID != "" || ns.ClientSecret != "" {
		return ErrPresetConflict
	}
	p, ok := s.reg.Get(ns.Provider)
	if !ok || p.MCPURL == "" {
		return fmt.Errorf("%w: %q", ErrUnknownPreset, ns.Provider)
	}
	opt, err := s.creds.ConnectOptionFor(ctx, orgID, p.ID)
	if errors.Is(err, credentials.ErrNoClient) {
		return fmt.Errorf("%w: %q", ErrPresetNotConfigured, ns.Provider)
	} else if err != nil {
		return fmt.Errorf("mcp preset connect option: %w", err)
	}
	ns.URL = p.MCPURL
	switch opt.Kind {
	case credentials.ConnectRedirect:
		ns.AuthType = AuthTypeOAuth
	case credentials.ConnectForm:
		ns.AuthType = AuthTypeToken
	default:
		return fmt.Errorf("mcp preset %q: unknown connect kind %q", ns.Provider, opt.Kind)
	}
	var n int64
	err = s.db.WithContext(ctx).Model(&serverRow{}).
		Where("org_did = ? AND provider = ?", orgID, p.ID).
		Count(&n).Error
	if err != nil {
		return fmt.Errorf("find mcp preset server: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %q", ErrProviderServerExists, p.ID)
	}
	return nil
}

// putClient discovers ns.URL's authorization server, registering with it
// unless ns has a client, and stores the client and endpoints as the org's
// client for server name.
func (s *store) putClient(
	ctx context.Context,
	orgID syntax.DID,
	name ServerName,
	ns *NewServer,
) (credentials.ClientID, error) {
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
	var secrets map[string]string
	if client.Secret != "" {
		secrets = map[string]string{helpers.ClientSecretKey: client.Secret}
	}
	oc, err := s.creds.PutClient(ctx, orgID, credentials.NewClient{
		App:      mcpApp,
		Name:     string(name),
		ClientID: client.ID,
		Secrets:  secrets,
		Config:   config,
		Actor:    ns.Actor,
	})
	if err != nil {
		return "", fmt.Errorf("store mcp server client: %w", err)
	}
	return oc.ID, nil
}

func (s *store) AddServer(ctx context.Context, orgID syntax.DID, ns NewServer) (*Server, error) {
	if ns.Provider != "" {
		if err := s.providerServer(ctx, orgID, &ns); err != nil {
			return nil, err
		}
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
		Provider:    ns.Provider,
		Generation:  rand.Text(),
	}
	if ns.AuthType == AuthTypeOAuth && ns.Provider == "" {
		var err error
		if row.ClientID, err = s.putClient(ctx, orgID, name, &ns); err != nil {
			return nil, err
		}
	}
	err := s.db.WithContext(ctx).Create(row).Error
	if err != nil && row.ClientID != "" {
		// Nothing refers to the client without its row.
		if delErr := s.creds.DeleteClient(
			ctx, orgID, row.ClientID, ns.Actor,
		); delErr != nil {
			err = errors.Join(err, fmt.Errorf("delete mcp server client: %w", delErr))
		}
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		// Added since the checks above: under this name, or (by the
		// idx_mcp_servers_org_provider index) for this provider.
		if _, getErr := s.getRow(ctx, orgID, name); ns.Provider != "" &&
			errors.Is(getErr, ErrServerNotFound) {
			return nil, fmt.Errorf("%w: %q", ErrProviderServerExists, ns.Provider)
		}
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
	// A provider's server has no client, and its members' connections are
	// theirs.
	if row.Provider == "" {
		if err := s.deleteConnections(ctx, row, actor); err != nil {
			return err
		}
	}
	if row.ClientID != "" {
		err := s.creds.DeleteClient(ctx, orgID, row.ClientID, actor)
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
// the server never reuses one. A token server has no client, so its
// connections are those without one named for it.
func (s *store) deleteConnections(
	ctx context.Context,
	row *serverRow,
	actor syntax.DID,
) error {
	conns, err := s.creds.ListClientConnections(ctx, row.OrgDID, row.ClientID)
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
	c, ok := connectionTo(row, conns)
	return ok && c.Status == credentials.StatusActive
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
	in, err := s.connectInput(ctx, row, did, nil)
	if err != nil {
		return "", err
	}
	authURL, err := s.creds.StartConnection(ctx, in, s.callbackURL)
	if errors.Is(err, credentials.ErrNoClient) && row.Provider != "" {
		return "", fmt.Errorf("%w: %q", ErrPresetNotConfigured, row.Provider)
	} else if err != nil {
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
		// The server's client, or the connection being replaced, went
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
	field, err := s.tokenField(row)
	if err != nil {
		return err
	}
	var taken []string
	for {
		in, err := s.connectInput(ctx, row, did, taken)
		if err != nil {
			return err
		}
		_, err = s.creds.ConnectWithForm(ctx, in, map[string]string{field: token})
		if row.Provider != "" && in.Reconnect == "" && errors.Is(err, credentials.ErrNameTaken) &&
			len(taken) < maxNameSuffix {
			// Taken since it was listed: try the next name.
			taken = append(taken, in.Name)
			continue
		}
		if err != nil {
			return fmt.Errorf("store mcp token: %w", err)
		}
		return nil
	}
}

// tokenField is the form field a token for row goes in: the mcp provider's
// "token", or the one field of a provider's form.
func (s *store) tokenField(row *serverRow) (string, error) {
	if row.Provider == "" {
		return "token", nil
	}
	p, ok := s.reg.Get(row.Provider)
	if !ok || p.Form == nil {
		return "", fmt.Errorf("%w: %q", ErrUnknownPreset, row.Provider)
	}
	fields := p.Form.Fields()
	if len(fields) != 1 {
		return "", fmt.Errorf(
			"mcp preset %q: its form has %d fields, not 1",
			row.Provider,
			len(fields),
		)
	}
	return fields[0].Name, nil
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
	// A provider's server follows its provider's current MCP URL, not the
	// one stored when it was added.
	downstreamURL := row.URL
	if row.Provider != "" {
		p, ok := s.reg.Get(row.Provider)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownPreset, row.Provider)
		}
		downstreamURL = p.MCPURL
	}
	return &Downstream{
		URL: downstreamURL,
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
