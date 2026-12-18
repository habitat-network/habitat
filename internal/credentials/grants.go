package credentials

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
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
	denyNotFound        = "not_found"
	denyInactive        = "inactive"
	denyPaused          = "paused"
	denyNotOwner        = "not_owner"
	denyNotMember       = "not_member"
	denyPrivateProvider = "private_provider"
)

// Use names one use of a connection by a consumer.
type Use struct {
	Org        syntax.DID
	Connection ConnectionID
	Consumer   ConsumerID
	// Actor is the user on whose behalf the consumer acts. It may be empty.
	Actor syntax.DID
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

	internal := u.Consumer.Internal()
	if row.MemberDID != "" {
		if !internal || u.Actor != syntax.DID(row.MemberDID) {
			return deny(denyNotOwner)
		}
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
	if !internal && !s.reg.Requestable(ProviderID(row.Provider)) {
		return deny(denyPrivateProvider)
	}
	return row, nil
}
