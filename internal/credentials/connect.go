package credentials

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/keyval"
)

const (
	flowNamespace = "credential_flows"
	flowTTL       = 10 * time.Minute

	actionConnect      = "connect"
	denyFlowCaller     = "flow_caller"
	denyOrgFlowByState = "org_flow_by_state"
)

var (
	ErrFlowNotFound = errors.New("credentials: connect flow not found or expired")
	ErrNotSupported = errors.New("credentials: provider does not support this connect flow")
	ErrHostChanged  = errors.New("credentials: reconnect changes the connection's hosts")
	// ErrFlowCaller is returned (wrapped in ErrDenied) when a redirect flow
	// is completed by someone other than the actor who started it.
	ErrFlowCaller = errors.New("credentials: connect flow started by another caller")
)

// ConnectInput says what to connect. The zero Reconnect creates a connection.
type ConnectInput struct {
	Org, Member syntax.DID // Member "" for an org connection
	Provider    ProviderID
	Integration IntegrationID // "" uses the provider's preset
	Name        string
	Params      Params
	// Reconnect, when set, replaces the credential on that connection and
	// keeps its grants.
	Reconnect ConnectionID
	Actor     syntax.DID
}

// flowRecord is what a redirect flow keeps between Start and Complete.
type flowRecord struct {
	In          ConnectInput
	RedirectURI string
	Flow        []byte
	// ExpiresAt is unix nanoseconds on the store's clock, checked in addition
	// to the keyval TTL, which runs on wall time.
	ExpiresAt int64
}

// ConnectWithForm connects through a provider's form (an API key, say).
func (s *Store) ConnectWithForm(
	ctx context.Context,
	in ConnectInput,
	values map[string]string,
) (Connection, error) {
	p, cfg, err := s.connectTarget(ctx, in)
	if err != nil {
		return Connection{}, err
	}
	fc, ok := p.(FormConnector)
	if !ok {
		return Connection{}, ErrNotSupported
	}
	cred, params, err := fc.Submit(ctx, values, cfg)
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: submit form: %w", err)
	}
	return s.finishConnect(ctx, p, cfg, in, cred, mergeParams(in.Params, params), "")
}

// StartConnection begins a redirect flow and returns the URL to send the
// user to. The flow lives for ten minutes and completes once, only for
// in.Actor, who is required.
func (s *Store) StartConnection(
	ctx context.Context,
	in ConnectInput,
	redirectURI string,
) (string, error) {
	if in.Actor == "" {
		return "", errors.New("credentials: a redirect flow needs an actor")
	}
	p, cfg, err := s.connectTarget(ctx, in)
	if err != nil {
		return "", err
	}
	rc, ok := p.(RedirectConnector)
	if !ok {
		return "", ErrNotSupported
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("credentials: generate state: %w", err)
	}
	state := base64.RawURLEncoding.EncodeToString(buf)
	authURL, flow, err := rc.Begin(ctx, BeginInput{
		State:       state,
		RedirectURI: redirectURI,
		Params:      in.Params,
		Integration: cfg,
	})
	if err != nil {
		return "", fmt.Errorf("credentials: begin connect: %w", err)
	}
	rec := flowRecord{
		In:          in,
		RedirectURI: redirectURI,
		Flow:        flow,
		ExpiresAt:   s.now().Add(flowTTL).UnixNano(),
	}
	if err := s.flows.Namespace(flowNamespace).PutEncrypted(ctx, state, rec, flowTTL); err != nil {
		return "", fmt.Errorf("credentials: store connect flow: %w", err)
	}
	return authURL, nil
}

// CompleteConnection finishes, for caller, the flow started with state. The
// state is consumed whether or not the provider accepts the callback. A
// caller other than the flow's actor is denied (ErrDenied and ErrFlowCaller),
// so a browser cannot complete someone else's flow and attach the account it
// authorized to their connection.
func (s *Store) CompleteConnection(
	ctx context.Context,
	caller syntax.DID,
	state string,
	callback url.Values,
) (Connection, error) {
	return s.completeConnection(ctx, &caller, state, callback)
}

// CompleteConnectionByState is CompleteConnection without the caller check,
// for callbacks that carry no session: the state alone proves the flow. The
// actor recorded is the flow's. Only member flows may complete this way; an
// org flow is denied (ErrDenied), though its state is consumed.
func (s *Store) CompleteConnectionByState(
	ctx context.Context,
	state string,
	callback url.Values,
) (Connection, error) {
	return s.completeConnection(ctx, nil, state, callback)
}

// completeConnection completes a flow; a nil caller skips the caller check.
func (s *Store) completeConnection(
	ctx context.Context,
	caller *syntax.DID,
	state string,
	callback url.Values,
) (Connection, error) {
	var rec flowRecord
	err := s.flows.Namespace(flowNamespace).ConsumeEncrypted(ctx, state, &rec)
	if errors.Is(err, keyval.ErrNotFound) {
		return Connection{}, ErrFlowNotFound
	}
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: read connect flow: %w", err)
	}
	if s.now().UnixNano() > rec.ExpiresAt {
		return Connection{}, ErrFlowNotFound
	}
	switch {
	case caller == nil && rec.In.Member == "":
		s.record(ctx, Event{
			Org: rec.In.Org, Connection: rec.In.Reconnect, Actor: rec.In.Actor,
			Action: actionConnect, Outcome: outcomeDenied, Detail: denyOrgFlowByState,
		})
		return Connection{}, fmt.Errorf("%w: org flows need a caller", ErrDenied)
	case caller != nil && *caller != rec.In.Actor:
		s.record(ctx, Event{
			Org: rec.In.Org, Connection: rec.In.Reconnect, Actor: *caller,
			Action: actionConnect, Outcome: outcomeDenied, Detail: denyFlowCaller,
		})
		return Connection{}, fmt.Errorf("%w: %w", ErrDenied, ErrFlowCaller)
	}
	p, cfg, err := s.connectTarget(ctx, rec.In)
	if err != nil {
		return Connection{}, err
	}
	rc, ok := p.(RedirectConnector)
	if !ok {
		return Connection{}, ErrNotSupported
	}
	cred, params, err := rc.Complete(ctx, CompleteInput{
		Flow:        rec.Flow,
		RedirectURI: rec.RedirectURI,
		Callback:    callback,
		Params:      rec.In.Params,
		Integration: cfg,
		Client:      s.ownerClient(rec.In.Member),
	})
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: complete connect: %w", err)
	}
	return s.finishConnect(
		ctx, p, cfg, rec.In, cred, mergeParams(rec.In.Params, params), "")
}

// mergeParams is base overlaid with over.
func mergeParams(base, over Params) Params {
	merged := Params{}
	maps.Copy(merged, base)
	maps.Copy(merged, over)
	return merged
}

// connectTarget resolves the provider and integration config of in.
func (s *Store) connectTarget(
	ctx context.Context,
	in ConnectInput,
) (Provider, IntegrationConfig, error) {
	p, ok := s.reg.Get(in.Provider)
	if !ok {
		return nil, IntegrationConfig{}, ErrUnknownProvider
	}
	cfg, err := s.integrationConfig(ctx, s.db, in.Org, in.Integration, in.Provider)
	if err != nil {
		return nil, IntegrationConfig{}, err
	}
	return p, cfg, nil
}

// finishConnect validates and saves a freshly obtained credential, as a new
// connection or as the replacement credential of in.Reconnect.
func (s *Store) finishConnect(
	ctx context.Context,
	p Provider,
	cfg IntegrationConfig,
	in ConnectInput,
	cred Credential,
	params Params,
	detail string,
) (Connection, error) {
	if in.Reconnect == "" && in.Name == "" {
		return Connection{}, errors.New("credentials: connection name is required")
	}
	if h, ok := p.(ConnectHook); ok {
		var err error
		if params, err = s.afterConnect(ctx, p, h, cfg, in.Member, cred, params); err != nil {
			return Connection{}, err
		}
	}
	hosts, err := p.Hosts(params, cfg.Config)
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: connection hosts: %w", err)
	}
	if len(hosts) == 0 {
		return Connection{}, errors.New("credentials: provider allows no hosts for this connection")
	}
	if in.Reconnect != "" {
		return s.reconnect(ctx, p, cfg, in, cred, params, hosts)
	}
	pj, err := marshalJSON(params)
	if err != nil {
		return Connection{}, err
	}
	now := s.now()
	row := connectionRow{
		ID:            newID(),
		OrgDID:        string(in.Org),
		MemberDID:     string(in.Member),
		Provider:      string(in.Provider),
		IntegrationID: string(in.Integration),
		Name:          in.Name,
		Params:        pj,
		Status:        string(StatusActive),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.createConnection(tx, row, cred); err != nil {
			return err
		}
		if in.Member == "" {
			return nil
		}
		return s.insertGrant(
			tx, ConnectionID(row.ID), ConsumerMCPGateway, []Action{ActionProxy}, in.Actor)
	})
	if err != nil {
		return Connection{}, err
	}
	s.record(ctx, Event{
		Org: in.Org, Connection: ConnectionID(row.ID), Actor: in.Actor,
		Action: actionConnect, Outcome: outcomeOK, Detail: detail,
	})
	return s.GetConnection(ctx, in.Org, ConnectionID(row.ID))
}

// afterConnect runs p's ConnectHook with a client that applies cred, on the
// hosts params allow, and returns the params to store.
func (s *Store) afterConnect(
	ctx context.Context,
	p Provider,
	h ConnectHook,
	cfg IntegrationConfig,
	member syntax.DID,
	cred Credential,
	params Params,
) (Params, error) {
	rules, err := p.Hosts(params, cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("credentials: connection hosts: %w", err)
	}
	src := Source{Credential: cred, Params: params, Integration: cfg}
	client, release, err := s.hookClient(p, member, src, rules)
	if err != nil {
		return nil, err
	}
	defer release()
	out, err := h.AfterConnect(ctx, client, params)
	if err != nil {
		return nil, fmt.Errorf("credentials: after connect: %w", err)
	}
	return out, nil
}

func (s *Store) reconnect(
	ctx context.Context,
	p Provider,
	cfg IntegrationConfig,
	in ConnectInput,
	cred Credential,
	params Params,
	hosts []HostRule,
) (Connection, error) {
	row, err := s.getRow(ctx, in.Org, in.Reconnect)
	if err != nil {
		return Connection{}, err
	}
	if row.MemberDID != string(in.Member) {
		return Connection{}, ErrNotFound
	}
	if row.Provider != string(in.Provider) || row.IntegrationID != string(in.Integration) {
		return Connection{}, ErrHostChanged
	}
	var oldParams Params
	if err := unmarshalJSON(row.Params, &oldParams); err != nil {
		return Connection{}, err
	}
	oldHosts, err := p.Hosts(oldParams, cfg.Config)
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: connection hosts: %w", err)
	}
	if !sameHosts(oldHosts, hosts) {
		return Connection{}, ErrHostChanged
	}
	pj, err := marshalJSON(params)
	if err != nil {
		return Connection{}, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.saveCredential(tx, in.Reconnect, cred); err != nil {
			return err
		}
		return tx.Model(&connectionRow{}).
			Where("org_did = ? AND id = ?", in.Org, in.Reconnect).
			Updates(map[string]any{
				"params":             pj,
				"status":             string(StatusActive),
				"refresh_failures":   0,
				"refresh_retry_at":   nil,
				"last_refresh_error": "",
				"lease_owner":        "",
				"lease_until":        nil,
				"updated_at":         s.now(),
			}).Error
	})
	if err != nil {
		return Connection{}, err
	}
	s.record(ctx, Event{
		Org: in.Org, Connection: in.Reconnect, Actor: in.Actor,
		Action: "reconnect", Outcome: outcomeOK,
	})
	return s.GetConnection(ctx, in.Org, in.Reconnect)
}

// insertGrant lets consumer use the connection for actions, within tx. It
// replaces the actions of an existing grant.
func (s *Store) insertGrant(
	tx *gorm.DB,
	conn ConnectionID,
	consumer ConsumerID,
	actions []Action,
	by syntax.DID,
) error {
	aj, err := marshalJSON(actions)
	if err != nil {
		return err
	}
	return tx.Save(&grantRow{
		ConnectionID: string(conn),
		Consumer:     string(consumer),
		Actions:      aj,
		GrantedBy:    string(by),
		CreatedAt:    s.now(),
	}).Error
}
