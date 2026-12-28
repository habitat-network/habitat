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

// ErrDenied is returned (wrapped) when a use is not allowed.
var ErrDenied = errors.New("credentials: denied")

// ErrNotAuthorized is an ErrDenied that says nothing about the connection: the
// consumer may use none of the provider's connections this way now, as when
// the member who authorized its session lost the role. A connector that took
// it for a connection gone would remove what it mirrored through it.
var ErrNotAuthorized = fmt.Errorf("%w: not authorized", ErrDenied)

// errNotPermitted is the ErrDenied of a connection that isn't there and of one
// that a Permit doesn't allow. It doesn't say which.
var errNotPermitted = fmt.Errorf("%w: no such connection for this session", ErrDenied)

// Denial reasons, recorded as the Detail of the denied event.
const (
	denyNotFound        = "not_found"
	denyInactive        = "inactive"
	denyPaused          = "paused"
	denyNotOwner        = "not_owner"
	denyNotMember       = "not_member"
	denyPrivateProvider = "private_provider"
	// denyNotShared: an external consumer and a member connection its
	// member has not shared (or whose provider cannot be shared).
	denyNotShared = "not_shared"
	// denySharedProxyOnly: a shared member connection asked for anything
	// but proxy, so its token never leaves pear.
	denySharedProxyOnly = "shared_proxy_only"
	// denyPermitRequired: a shared member connection used without an org
	// session's Permit.
	denyPermitRequired = "permit_required"
	// denyScope: a Use with a Permit whose scopes or roles do not allow it.
	denyScope = "scope_or_role_missing"
)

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
// takes effect on the next one. An ErrNotAuthorized refuses the use as false
// does, and is returned to the user of the connection.
type Permit interface {
	Allows(
		ctx context.Context,
		provider ProviderID,
		connection ConnectionID,
		action Action,
	) (bool, error)
	// HoldsAny reports whether some connection, of whatever provider, may be
	// used for action. It is asked of a connection that isn't there: who may
	// use none is refused with ErrNotAuthorized, as for one that is.
	HoldsAny(ctx context.Context, action Action) (bool, error)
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
		if u.Permit == nil {
			return deny(denyNotFound)
		}
		held, err := u.Permit.HoldsAny(ctx, a)
		if err != nil {
			return fail(err)
		}
		_, _ = deny(denyNotFound)
		if !held {
			return connectionRow{}, ErrNotAuthorized
		}
		return connectionRow{}, errNotPermitted
	}
	if err != nil {
		return fail(err)
	}

	if u.Permit != nil {
		ok, err := u.Permit.Allows(ctx, ProviderID(row.Provider), ConnectionID(row.ID), a)
		if errors.Is(err, ErrNotAuthorized) {
			_, _ = deny(denyScope)
			return connectionRow{}, err
		}
		if err != nil {
			return fail(err)
		}
		if !ok {
			_, _ = deny(denyScope)
			return connectionRow{}, errNotPermitted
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

	internal := u.Consumer.Internal()
	if row.MemberDID != "" {
		// Pear's own consumers use a member connection only as its member.
		// Anyone else uses it only if the member shared it: proxy only,
		// through an org session's Permit.
		switch {
		case internal && u.Actor != syntax.DID(row.MemberDID):
			return deny(denyNotOwner)
		case !internal && (!row.Shared || !s.shareable(ProviderID(row.Provider))):
			return deny(denyNotShared)
		case !internal && a != ActionProxy:
			return deny(denySharedProxyOnly)
		case !internal && u.Permit == nil:
			return deny(denyPermitRequired)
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
