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

	// AccountParam is the params key a connector or AfterConnect hook sets to
	// report the vendor account (a Slack team name, a Google email). The
	// store moves it to Connection.Account and never stores it in params.
	AccountParam = "account"

	// LoginHostParam is the params key of the host a redirect flow signs in
	// at, for a provider that has a choice (Provider.CheckLoginHost). A
	// connection keeps it, so that reconnecting signs in there again.
	LoginHostParam = "loginHost"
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
	// Client names the org's client row to connect with. "" picks the org's
	// client for the provider's app, else Habitat's (see Store.connectClient).
	Client ClientID
	Name   string
	Params Params
	// Shared lets the org's connectors proxy through the new connection
	// (see Store.SetShared). Only a member connection of a Shareable provider
	// may be shared; asking it of any other is ErrNotShareable. A reconnect
	// keeps the connection's sharing as it is and ignores Shared.
	Shared bool
	// Reconnect, when set, replaces the credential on that connection.
	Reconnect ConnectionID
	Actor     syntax.DID
}

// checkShared refuses in.Shared on a connection that cannot be shared.
func checkShared(p Provider, in ConnectInput) error {
	if in.Shared && in.Reconnect == "" && (in.Member == "" || !p.Shareable) {
		return ErrNotShareable
	}
	return nil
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
	p, ok := s.reg.Get(in.Provider)
	if !ok {
		return Connection{}, ErrUnknownProvider
	}
	if err := checkShared(p, in); err != nil {
		return Connection{}, err
	}
	// connectTarget drops a caller's AccountParam, but not every form gets
	// there.
	in.Params, _ = splitAccount(in.Params)
	// A member's form on a provider that connects the org by redirect (a
	// GitHub token beside the org's App install) uses no client unless in
	// names one; any other form uses the org's or Habitat's client when
	// there is one.
	var client Client
	if in.Client != "" || in.Member == "" || p.Redirect == nil {
		var err error
		_, client, err = s.connectTarget(ctx, &in)
		if errors.Is(err, ErrNoClient) {
			// A form takes its credential from the person, not a client.
			client, err = Client{}, nil
		}
		if err != nil {
			return Connection{}, err
		}
	}
	if p.Form == nil {
		return Connection{}, ErrNotSupported
	}
	cred, params, err := p.Form.Submit(ctx, values, client)
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: submit form: %w", err)
	}
	return s.finishConnect(ctx, p, client, in, cred, mergeParams(in.Params, params), "")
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
	p, client, err := s.connectTarget(ctx, &in)
	if err != nil {
		return "", err
	}
	if p.Redirect == nil {
		return "", ErrNotSupported
	}
	if err := checkShared(p, in); err != nil {
		return "", err
	}
	if in.Params, err = s.withLoginHost(ctx, p, in); err != nil {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("credentials: generate state: %w", err)
	}
	state := base64.RawURLEncoding.EncodeToString(buf)
	authURL, flow, err := p.Redirect.Begin(ctx, BeginInput{
		State:       state,
		RedirectURI: redirectURI,
		Member:      in.Member,
		Params:      in.Params,
		Client:      client,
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

// withLoginHost is in's params, with the login host of the connection it
// reconnects when it names none. Without it, a sandbox's connection would
// sign in to production, and fail as ErrHostChanged.
func (s *Store) withLoginHost(
	ctx context.Context,
	p Provider,
	in ConnectInput,
) (Params, error) {
	if in.Reconnect == "" || p.CheckLoginHost == nil || in.Params[LoginHostParam] != "" {
		return in.Params, nil
	}
	conn, err := s.GetConnection(ctx, in.Org, in.Reconnect)
	if err != nil {
		return nil, err
	}
	// reconnect refuses these too, but only after the sign-in, which would
	// already have shown the connection's host.
	if conn.Member != in.Member || conn.Provider != in.Provider {
		return nil, ErrNotFound
	}
	host := conn.Params[LoginHostParam]
	if host == "" {
		return in.Params, nil
	}
	return mergeParams(in.Params, Params{LoginHostParam: host}), nil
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
	// The flow completes with the client it began with, which it recorded.
	p, ok := s.reg.Get(rec.In.Provider)
	if !ok {
		return Connection{}, ErrUnknownProvider
	}
	client, err := s.usedClient(ctx, rec.In.Org, p, rec.In.Client)
	if err != nil {
		return Connection{}, err
	}
	if p.Redirect == nil {
		return Connection{}, ErrNotSupported
	}
	cred, params, err := p.Redirect.Complete(ctx, CompleteInput{
		Flow:        rec.Flow,
		RedirectURI: rec.RedirectURI,
		Callback:    callback,
		Params:      rec.In.Params,
		Client:      client,
		HTTPClient:  s.ownerClient(rec.In.Member),
	})
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: complete connect: %w", err)
	}
	return s.finishConnect(
		ctx, p, client, rec.In, cred, mergeParams(rec.In.Params, params), "")
}

// mergeParams is base overlaid with over.
func mergeParams(base, over Params) Params {
	merged := Params{}
	maps.Copy(merged, base)
	maps.Copy(merged, over)
	return merged
}

// connectTarget resolves the provider of in and the client it connects
// with, recording on in the client's row ID ("" for Habitat's or none). It
// drops AccountParam from in.Params: only a connector or AfterConnect may
// report the account, so a caller cannot forge it.
func (s *Store) connectTarget(ctx context.Context, in *ConnectInput) (Provider, Client, error) {
	in.Params, _ = splitAccount(in.Params)
	p, ok := s.reg.Get(in.Provider)
	if !ok {
		return Provider{}, Client{}, ErrUnknownProvider
	}
	client, id, err := s.connectClient(ctx, in.Org, p, in.Client)
	if err != nil {
		return Provider{}, Client{}, err
	}
	in.Client = id
	return p, client, nil
}

// finishConnect validates and saves a freshly obtained credential, as a new
// connection or as the replacement credential of in.Reconnect.
func (s *Store) finishConnect(
	ctx context.Context,
	p Provider,
	client Client,
	in ConnectInput,
	cred Credential,
	params Params,
	detail string,
) (Connection, error) {
	if in.Reconnect == "" && in.Name == "" {
		return Connection{}, errors.New("credentials: connection name is required")
	}
	if err := checkShared(p, in); err != nil {
		return Connection{}, err
	}
	if p.AfterConnect != nil {
		var err error
		if params, err = s.afterConnect(ctx, p, client, in.Member, cred, params); err != nil {
			return Connection{}, err
		}
	}
	params, account := splitAccount(params)
	hosts, err := p.Hosts(params)
	if err != nil {
		return Connection{}, fmt.Errorf("credentials: connection hosts: %w", err)
	}
	if len(hosts) == 0 {
		return Connection{}, errors.New("credentials: provider allows no hosts for this connection")
	}
	if in.Reconnect != "" {
		return s.reconnect(ctx, p, in, cred, params, account, hosts)
	}
	pj, err := marshalJSON(params)
	if err != nil {
		return Connection{}, err
	}
	now := s.now()
	row := connectionRow{
		ID:        newID(),
		OrgDID:    string(in.Org),
		MemberDID: string(in.Member),
		Provider:  string(in.Provider),
		ClientID:  string(in.Client),
		Name:      in.Name,
		Account:   account,
		Shared:    in.Shared,
		Params:    pj,
		Status:    string(StatusActive),
		CreatedAt: now,
		UpdatedAt: now,
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.createConnection(tx, row, cred)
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

// splitAccount returns params without AccountParam, and the account it held.
func splitAccount(params Params) (Params, string) {
	account := params[AccountParam]
	rest := maps.Clone(params)
	delete(rest, AccountParam)
	return rest, account
}

// afterConnect runs p's ConnectHook with a client that applies cred, on the
// hosts params allow, and returns the params to store.
func (s *Store) afterConnect(
	ctx context.Context,
	p Provider,
	oc Client,
	member syntax.DID,
	cred Credential,
	params Params,
) (Params, error) {
	rules, err := p.Hosts(params)
	if err != nil {
		return nil, fmt.Errorf("credentials: connection hosts: %w", err)
	}
	src := Source{Credential: cred, Params: params, Client: oc}
	client, release, err := s.hookClient(p, member, src, rules)
	if err != nil {
		return nil, err
	}
	defer release()
	out, err := p.AfterConnect.AfterConnect(ctx, client, params)
	if err != nil {
		return nil, fmt.Errorf("credentials: after connect: %w", err)
	}
	return out, nil
}

func (s *Store) reconnect(
	ctx context.Context,
	p Provider,
	in ConnectInput,
	cred Credential,
	params Params,
	account string,
	hosts []HostRule,
) (Connection, error) {
	row, err := s.getRow(ctx, in.Org, in.Reconnect)
	if err != nil {
		return Connection{}, err
	}
	if row.MemberDID != string(in.Member) {
		return Connection{}, ErrNotFound
	}
	if row.Provider != string(in.Provider) {
		return Connection{}, ErrHostChanged
	}
	var oldParams Params
	if err := unmarshalJSON(row.Params, &oldParams); err != nil {
		return Connection{}, err
	}
	oldHosts, err := p.Hosts(oldParams)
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
				"account":            account,
				"client_id":          string(in.Client),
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
