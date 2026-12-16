// Package spacepolicy decides who may read, write and manage a space, per the
// space's policy (atproto permissioned data proposal 0016, "Space policy").
//
// Each policy $type is a [Policy] registered in a [Registry]. The [Enforcer]
// applies the rules 0016 sets for every policy and then defers to the space's
// own policy, so a new policy plugs in without changing any caller.
package spacepolicy

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	// ErrUnsupportedPolicy is returned for a policy $type this host doesn't
	// implement. Handlers answer it as 0016's UnsupportedPolicy error.
	ErrUnsupportedPolicy = errors.New("unsupported space policy")
	// ErrInvalidPolicy is returned for a malformed policy object.
	ErrInvalidPolicy = errors.New("invalid space policy")
	// ErrSpaceDeleted is returned for a space that was deleted and not
	// recreated.
	ErrSpaceDeleted = errors.New("space was deleted")
)

// Action is what a request wants to do in a space.
type Action int

const (
	// ActionRead is reading the space: minting a space credential or reading
	// its records.
	ActionRead Action = iota
	// ActionWrite is belonging to the space's writer set, so the writer's
	// records are tracked in listWriters and synced to readers.
	ActionWrite
	// ActionManage is administering the space: updateSpace, removeWriter, and
	// the policy's own administrative methods.
	ActionManage
)

func (a Action) String() string {
	switch a {
	case ActionRead:
		return "read"
	case ActionWrite:
		return "write"
	case ActionManage:
		return "manage"
	default:
		return "unknown"
	}
}

// Actor is who is asking: a [UserActor] or an [AnonymousActor].
type Actor interface {
	// Account returns the actor's DID, or false for an anonymous actor.
	Account() (syntax.DID, bool)
	isActor()
}

// UserActor is an identified account, from OAuth, service auth or a
// delegation token.
type UserActor struct{ DID syntax.DID }

// AnonymousActor is a request that identifies no account, such as a space
// credential request without a delegation token.
type AnonymousActor struct{}

func (UserActor) isActor()      {}
func (AnonymousActor) isActor() {}

// Account implements [Actor].
func (u UserActor) Account() (syntax.DID, bool) { return u.DID, true }

// Account implements [Actor].
func (AnonymousActor) Account() (syntax.DID, bool) { return "", false }

// ClientID is an OAuth client_id.
type ClientID string

// Request is one access decision to make.
type Request struct {
	Space  habitat_syntax.SpaceURI
	Actor  Actor
	Action Action
	// Client is the verified (attested) client_id, or nil when the request
	// carried no client attestation.
	Client *ClientID
}

// DenyReason says why a request was denied, so handlers can answer the
// matching XRPC error.
type DenyReason string

const (
	// DenyNotMember means the policy doesn't grant the actor the action.
	DenyNotMember DenyReason = "NotMember"
	// DenyAppNotAuthorized means the policy limits which apps may read and the
	// request's client is not one of them, or attested no client.
	DenyAppNotAuthorized DenyReason = "AppNotAuthorized"
)

// Decision is the outcome of a [Request].
type Decision struct {
	Allowed bool
	// Reason is set when Allowed is false.
	Reason DenyReason
}

// Allow returns an allowing [Decision].
func Allow() Decision { return Decision{Allowed: true} }

// Deny returns a denying [Decision] for reason.
func Deny(reason DenyReason) Decision { return Decision{Reason: reason} }

// Audience is who may read a space.
type Audience struct {
	// Public is set when anyone may read.
	Public bool
	// Users are the accounts that may read, besides the space's authority.
	Users []syntax.DID
	// Roles are the roles in the space's authority, an org.atgrp group, whose
	// holders may read.
	Roles []string
}

// Policy is one policy $type. It parses that type's policy objects into a
// [Config], which makes the decisions.
type Policy interface {
	// Type is the policy object's $type.
	Type() syntax.NSID
	// Parse validates raw, a policy object of this Type, and returns its
	// canonical configuration. Fields that don't apply are dropped. A
	// malformed object returns an error wrapping [ErrInvalidPolicy].
	Parse(raw json.RawMessage) (Config, error)
	// WithTx returns the policy reading whatever state it keeps through tx,
	// so the configurations it parses see the transaction's own changes. A
	// policy that keeps no state returns itself.
	WithTx(tx *gorm.DB) Policy
	// Hooks is the policy's part in a space's lifecycle. Policies that keep no
	// state embed [NoHooks].
	Hooks
}

// Config is one space's parsed policy object.
type Config interface {
	// Type is the policy object's $type.
	Type() syntax.NSID
	// Check decides req. The [Enforcer] has already admitted the space's
	// authority, so Check is never asked about the authority's own account.
	Check(ctx context.Context, req Request) (Decision, error)
	// Readers lists who may read space, apart from the authority, for
	// consumers that filter by audience (search) rather than ask per request.
	// It answers [Config.Check]'s ActionRead for accounts, without the
	// allowedApps limit, which depends on the request's client.
	Readers(ctx context.Context, space habitat_syntax.SpaceURI) (Audience, error)
	// Grants lists who the policy gives access to space, apart from the
	// authority. It is the whole policy, stored so that access can be listed
	// and checked without asking the policy, except where the policy decides
	// per request and can't be listed (managedspace, allowedApps).
	Grants(ctx context.Context, space habitat_syntax.SpaceURI) ([]Grant, error)
	// MarshalJSON returns the canonical policy object, including $type.
	json.Marshaler
}
