package credentials

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
)

const (
	// ConsumerMCPGateway is the internal consumer ID of the MCP gateway.
	ConsumerMCPGateway ConsumerID = "pear:mcp-gateway"
	// ConsumerLLMGateway is the internal consumer ID of the LLM gateway.
	ConsumerLLMGateway ConsumerID = "pear:llm-gateway"

	internalPrefix = "pear:"
)

// Internal says whether the consumer is one of pear's own.
func (c ConsumerID) Internal() bool { return strings.HasPrefix(string(c), internalPrefix) }

// Action is something a consumer may do with a connection.
type Action string

const (
	ActionProxy  Action = "proxy"
	ActionToken  Action = "token"
	ActionVerify Action = "verify"
)

func (a Action) valid() bool {
	return a == ActionProxy || a == ActionToken || a == ActionVerify
}

// ErrDenied is returned (wrapped) when a use is not allowed.
var ErrDenied = errors.New("credentials: denied")

// Denial reasons, recorded as the Detail of the denied event.
const (
	denyNotFound  = "not_found"
	denyNoGrant   = "no_grant"
	denyInactive  = "inactive"
	denyPaused    = "paused"
	denyNotMember = "not_member"
	// denyScope: a Use with a Permit whose scopes or roles do not allow it.
	denyScope = "scope_or_role_missing"
)

// Grant lets a consumer use a connection for some actions.
type Grant struct {
	Connection ConnectionID
	Consumer   ConsumerID
	Actions    []Action
	GrantedBy  syntax.DID
	CreatedAt  time.Time
}

// Grant lets consumer use the org's connection for actions, replacing any
// earlier action set. A member connection can be granted to internal
// consumers only.
func (s *Store) Grant(
	ctx context.Context,
	org syntax.DID,
	conn ConnectionID,
	consumer ConsumerID,
	actions []Action,
	by syntax.DID,
) error {
	if consumer == "" {
		return errors.New("credentials: grant needs a consumer")
	}
	if len(actions) == 0 {
		return errors.New("credentials: grant needs at least one action")
	}
	for _, a := range actions {
		if !a.valid() {
			return fmt.Errorf("credentials: unknown action %q", a)
		}
	}
	row, err := s.getRow(ctx, org, conn)
	if err != nil {
		return err
	}
	if row.MemberDID != "" && !consumer.Internal() {
		return fmt.Errorf("%w: member connections go to internal consumers only", ErrDenied)
	}
	p, ok := s.reg.Get(ProviderID(row.Provider))
	if !ok {
		return ErrUnknownProvider
	}
	if slices.Contains(actions, ActionToken) {
		if _, ok := p.(TokenExporter); !ok {
			return ErrNotSupported
		}
	}
	if slices.Contains(actions, ActionVerify) {
		if _, ok := p.(WebhookVerifier); !ok {
			return ErrNotSupported
		}
	}
	unique := make([]Action, 0, len(actions))
	strs := make([]string, 0, len(actions))
	for _, a := range actions {
		if !slices.Contains(unique, a) {
			unique = append(unique, a)
			strs = append(strs, string(a))
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.insertGrant(tx, conn, consumer, unique, by)
	})
	if err != nil {
		return err
	}
	s.record(ctx, Event{
		Org: org, Connection: conn, Consumer: consumer, Actor: by,
		Action: "grant", Outcome: outcomeOK, Detail: strings.Join(strs, ","),
	})
	return nil
}

// Revoke ends consumer's access to the connection. Revoking a grant that
// does not exist succeeds.
func (s *Store) Revoke(
	ctx context.Context,
	org syntax.DID,
	conn ConnectionID,
	consumer ConsumerID,
	by syntax.DID,
) error {
	if _, err := s.getRow(ctx, org, conn); err != nil {
		return err
	}
	if err := s.db.WithContext(ctx).
		Where("connection_id = ? AND consumer = ?", conn, consumer).
		Delete(&grantRow{}).Error; err != nil {
		return err
	}
	s.record(ctx, Event{
		Org: org, Connection: conn, Consumer: consumer, Actor: by,
		Action: "revoke", Outcome: outcomeOK,
	})
	return nil
}

// ListGrants lists the grants on the org's connection.
func (s *Store) ListGrants(
	ctx context.Context,
	org syntax.DID,
	conn ConnectionID,
) ([]Grant, error) {
	if _, err := s.getRow(ctx, org, conn); err != nil {
		return nil, err
	}
	var rows []grantRow
	if err := s.db.WithContext(ctx).Where("connection_id = ?", conn).
		Order("consumer").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Grant, 0, len(rows))
	for _, r := range rows {
		var actions []Action
		if err := unmarshalJSON(r.Actions, &actions); err != nil {
			return nil, err
		}
		out = append(out, Grant{
			Connection: ConnectionID(r.ConnectionID),
			Consumer:   ConsumerID(r.Consumer),
			Actions:    actions,
			GrantedBy:  syntax.DID(r.GrantedBy),
			CreatedAt:  r.CreatedAt,
		})
	}
	return out, nil
}

// Use names one use of a connection by a consumer.
type Use struct {
	Org        syntax.DID
	Connection ConnectionID
	Consumer   ConsumerID
	// Actor is the user on whose behalf the consumer acts. It may be empty.
	Actor syntax.DID
	// Permit, when set, authorizes the use instead of a grant row: an app's
	// org session, whose credential scopes and authorizer's live roles say
	// what it may do. The connection's other checks (active, consumer not
	// paused, member still in the org) apply either way.
	Permit Permit
}

// Permit decides whether a use of connection, a connection of provider, may
// perform action. It is asked on every use, so a change of scope or role
// takes effect on the next one.
type Permit interface {
	Allows(ctx context.Context, provider ProviderID, connection ConnectionID, action Action) (bool, error)
}

// authorize checks that u may perform a on the connection and returns its
// row. Checks run in a fixed order; every denial wraps ErrDenied and is
// recorded before authorize returns.
func (s *Store) authorize(ctx context.Context, u Use, a Action) (connectionRow, error) {
	deny := func(reason string) (connectionRow, error) {
		s.record(ctx, Event{
			Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
			Action: string(a), Outcome: outcomeDenied, Detail: reason,
		})
		return connectionRow{}, fmt.Errorf("%w: %s", ErrDenied, reason)
	}
	fail := func(err error) (connectionRow, error) {
		s.record(ctx, Event{
			Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
			Action: string(a), Outcome: outcomeError, Detail: "check_failed",
		})
		return connectionRow{}, fmt.Errorf("credentials: authorize: %w", err)
	}

	row, err := s.getRow(ctx, u.Org, u.Connection)
	if errors.Is(err, ErrNotFound) {
		return deny(denyNotFound)
	}
	if err != nil {
		return fail(err)
	}

	if u.Permit != nil {
		ok, err := u.Permit.Allows(ctx, ProviderID(row.Provider), ConnectionID(row.ID), a)
		if err != nil {
			return fail(err)
		}
		if !ok {
			return deny(denyScope)
		}
	} else {
		var g grantRow
		err = s.db.WithContext(ctx).
			Where("connection_id = ? AND consumer = ?", row.ID, u.Consumer).Take(&g).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return deny(denyNoGrant)
		}
		if err != nil {
			return fail(err)
		}
		var actions []Action
		if err := unmarshalJSON(g.Actions, &actions); err != nil {
			return fail(err)
		}
		if !slices.Contains(actions, a) {
			return deny(denyNoGrant)
		}
	}

	if Status(row.Status) != StatusActive {
		return deny(denyInactive)
	}

	paused, err := s.consumer.Paused(ctx, u.Org, u.Consumer)
	if err != nil {
		return fail(err)
	}
	if paused {
		return deny(denyPaused)
	}

	if row.MemberDID != "" {
		if s.members == nil {
			return deny(denyNotMember)
		}
		ok, err := s.members.IsMember(ctx, u.Org, syntax.DID(row.MemberDID))
		if err != nil {
			return fail(err)
		}
		if !ok {
			return deny(denyNotMember)
		}
	}
	return row, nil
}
