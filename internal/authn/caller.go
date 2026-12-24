package authn

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

var (
	// ErrDenied means the caller is authenticated but may not do what was
	// asked (HTTP 403). It is wrapped with the reason.
	ErrDenied = errors.New("access denied")
	// ErrSessionRefused is the [ErrDenied] of a group session asked about a
	// space of its own group that its token and its authorizer's current
	// roles do not both let it act on, and of an installed app likewise. It
	// is also the answer to an app that is paused or removed and asks to read
	// across spaces. Whoever answers it may say so, where any other denial hides the space:
	// it is decided the same way whether or not the space exists. What it is
	// wrapped with may differ between the two, so only this error's own text
	// belongs in an answer.
	ErrSessionRefused = fmt.Errorf(
		"%w: the app acting for the group is not allowed this",
		ErrDenied,
	)
	// ErrSpaceNotFound means the space asked about does not exist on this
	// host or was deleted. It wraps spaces.ErrSpaceNotFound or
	// spacepolicy.ErrSpaceDeleted, whichever it was.
	ErrSpaceNotFound = errors.New("space not found")
	// ErrCredentialMismatch is the [ErrDenied] of a space credential asked
	// about a space other than the one it was issued for.
	ErrCredentialMismatch = fmt.Errorf("%w: the space credential is for another space", ErrDenied)
)

// Caller is who a request authenticated as, and answers what they may do.
// It is exactly one of [Account], [GroupSession], [Installation], [Service]
// and [SpaceCredential]. Each type answers every question itself, so the rules
// for one kind of caller sit together and no kind can be mistaken for
// another.
//
// Every question returns nil when the caller may, an error wrapping
// [ErrDenied] with the reason when it may not, [ErrSpaceNotFound] for a space
// that is missing or deleted, and any other error when the answer could not
// be worked out. A Caller made as a struct literal, rather than by an
// [Authenticator] or an [Access], denies everything.
type Caller interface {
	// ReadSpace asks to read every repo in space.
	ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error
	// DelegateRead asks for a delegation token, with which the caller's
	// account asks space's host for a credential to read space. The host
	// decides whether the account may read: this decides whether the caller
	// may ask as the account. The space need not be hosted here, so no
	// space's policy is consulted.
	DelegateRead(ctx context.Context, space habitat_syntax.SpaceURI) error
	// Reads asks to read across spaces, as subscribe, getSnapshot and
	// searchRecords do, and answers what such a read runs as.
	Reads(ctx context.Context) (ReadGrant, error)
	// WriteRepo asks to write records to repo in space. It is the check
	// before a write: rules that depend on the records themselves belong to
	// the write path.
	//
	// A space with no row here is hosted elsewhere: this host only keeps the
	// caller's repo in it, and the space's own host, which holds its policy,
	// decides whether to take that repo. So no policy is asked for such a
	// space, and the caller is checked alone. A space that exists nowhere
	// looks the same here, and the write itself answers it.
	WriteRepo(ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID) error
	// RemoveFromRepo asks to delete records from repo in space. An account
	// takes its own records out of a space whether or not the space still
	// lets it write, so the space's policy is not asked: only whether the
	// caller may act for the repo's account there.
	RemoveFromRepo(ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID) error
	// ManageSpace asks to perform op on space itself.
	ManageSpace(ctx context.Context, space habitat_syntax.SpaceURI, op ManageOp) error
	// HoldAccess asks whether the caller holds a on space, as relations
	// grant it, for relationspace's own methods.
	HoldAccess(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) error
	// GroupMember asks whether the caller acts for a current member of group.
	GroupMember(ctx context.Context, group syntax.DID) error
	// GroupMethod asks to call method, one of the methods a group grants its
	// roles through rpc: permissions, for group.
	GroupMethod(ctx context.Context, group syntax.DID, method syntax.NSID) error
	// MintServiceAuth asks to have this host sign service auth as the
	// caller's account, addressed to aud for the method lxm, as the service
	// proxy and getServiceAuth do. An empty lxm asks for a token good for
	// any method. Only an OAuth session is signed for.
	MintServiceAuth(ctx context.Context, aud string, lxm syntax.NSID) error

	// Subject is the account the caller acts as, whose repo it writes: the
	// person, the group of a group session, or the service's DID. A space
	// credential identifies no account, and neither does an installation, which
	// every endpoint that asks for nothing more must refuse.
	Subject() (syntax.DID, bool)
	// AsGroupSession returns the caller as a group session when it is one,
	// for the group write path, which needs its authorizer and scopes.
	AsGroupSession() (GroupSession, bool)
	// AsGroupActor returns who the caller acts for a group as, and with what
	// scopes, when it is a group session or an installation.
	AsGroupActor() (GroupActor, bool)

	// bind returns the caller checked against access.
	bind(access *Access) Caller
	// spanAttributes name the caller on its request's span, so a trace can
	// be found by the calling account or space.
	spanAttributes() []attribute.KeyValue
}

// ReadGrant is what a read across spaces runs as. It is either one Space,
// all of it, or a Reader's spaces narrowed by Limit.
type ReadGrant struct {
	// Space is the one space a space credential reads. When set, the read
	// carries that space alone and Reader is empty.
	Space habitat_syntax.SpaceURI
	// Reader is the account the read runs as. The read carries a space only
	// when the space's policy lets Reader read it.
	Reader syntax.DID
	// Limit is how much of each such space the credential covers.
	Limit ReadLimit
	// OneSpace is set for a caller acting for a group, whose Reader may read
	// more than Limit covers, so an index that matches only what Reader may
	// read must be asked about one space, which the caller was checked to
	// read. It is not set for an account, though its Limit is its token's
	// scopes and may cover less too: only streams hold a personal session to
	// its read scopes (see [EnforceAccountScopes]), so it searches all that
	// its account may read.
	OneSpace bool
	// ExpiresAt is when the credential expires, which ends a stream opened
	// with it. It is zero for a credential that is checked another way.
	ExpiresAt time.Time
}

// ReadLimit is how much of each space a credential lets its account read. It
// may change while a read is running, so a long read asks again as it goes.
type ReadLimit interface {
	ReadAccess(ctx context.Context, space habitat_syntax.SpaceURI) (scope.Read, error)
}

// fixedLimit is the [ReadLimit] of a credential whose reach does not change.
type fixedLimit struct{ limit scope.Limit }

func (f fixedLimit) ReadAccess(
	_ context.Context, space habitat_syntax.SpaceURI,
) (scope.Read, error) {
	return f.limit.ReadAccess(space), nil
}

// SpaceAccessChecker reports what a user holds on a space, for
// relationspace's own methods. [access.Queries] implements it.
type SpaceAccessChecker interface {
	Check(
		ctx context.Context,
		user syntax.DID,
		a habitat_syntax.Access,
		space habitat_syntax.SpaceURI,
	) (bool, error)
}

// SpaceAuthorizer decides access to a space under its policy.
// [spacepolicy.Enforcer] implements it.
type SpaceAuthorizer interface {
	Authorize(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error)
}

// ManageOp is an operation on a space itself.
type ManageOp int

const (
	// ManageCreate is creating the space (createSpace).
	ManageCreate ManageOp = iota + 1
	// ManageUpdate is replacing the space's policy (updateSpace).
	ManageUpdate
	// ManageDelete is deleting the space (deleteSpace).
	ManageDelete
	// ManageRemoveWriter is removing a writer from the space.
	ManageRemoveWriter
	// ManageMembers is listing and changing a memberspace's members.
	ManageMembers
	// ManageGetSpace is reading the space's policy (getSpace).
	ManageGetSpace
	// ManageExport is exporting the space's policy, members and writers
	// (exportSpaceMeta).
	ManageExport
	// ManageImport is replacing an existing space's policy, members and
	// writers from an archive (importSpaceMeta).
	ManageImport
)

func (op ManageOp) String() string {
	switch op {
	case ManageCreate:
		return "create"
	case ManageUpdate:
		return "update"
	case ManageDelete:
		return "delete"
	case ManageRemoveWriter:
		return "removeWriter"
	case ManageMembers:
		return "members"
	case ManageGetSpace:
		return "getSpace"
	case ManageExport:
		return "export"
	case ManageImport:
		return "import"
	}
	return "unknown"
}

// manageRule is what an operation on an existing space needs.
type manageRule struct {
	// action is what the space's policy is asked.
	action spacepolicy.Action
	// manage is the space: scope's manage operation covering it. Without
	// one, the operation is a read.
	manage scope.Action
}

// rule is what op needs of the space's policy and of a token's scopes. It
// reports false for [ManageCreate], which no existing space's policy
// decides, and for an unknown op.
func (op ManageOp) rule() (manageRule, bool) {
	switch op {
	case ManageUpdate, ManageRemoveWriter, ManageMembers, ManageExport, ManageImport:
		return manageRule{action: spacepolicy.ActionManage, manage: scope.ActionUpdate}, true
	case ManageDelete:
		return manageRule{action: spacepolicy.ActionManage, manage: scope.ActionDelete}, true
	case ManageGetSpace:
		return manageRule{action: spacepolicy.ActionRead}, true
	case ManageCreate:
	}
	return manageRule{}, false
}

// allowedBy reports whether held covers the rule's operation on space.
func (m manageRule) allowedBy(held scope.Set, space habitat_syntax.SpaceURI) bool {
	if m.manage == "" {
		return held.ReadAccess(space) == scope.ReadAll
	}
	return held.AllowsManage(space, m.manage)
}

// Groups is what callers are asked about Atmosphere Groups. atgrp.Store
// implements it.
type Groups interface {
	// IsGroup reports whether did is a group account.
	IsGroup(ctx context.Context, did syntax.DID) (bool, error)
	// IsMember reports whether actor is a current member of group.
	IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
	// AllowsMethod reports whether actor's current roles in group grant the
	// rpc: permission for method.
	AllowsMethod(ctx context.Context, group, actor syntax.DID, method syntax.NSID) (bool, error)
	// ActsForGroup reports whether actor may act for group at all right now:
	// a current member, not through an app that is or was installed on group,
	// or an active installation.
	ActsForGroup(ctx context.Context, group syntax.DID, actor groupactor.Actor) (bool, error)
	// SessionPermissions returns the operations both token and actor's
	// current access in group permit, counting a member's grants in space
	// when it is one of group's. An actor that may not act for group holds
	// nothing.
	SessionPermissions(
		ctx context.Context,
		group syntax.DID,
		actor groupactor.Actor,
		token scope.Set,
		space habitat_syntax.SpaceURI,
	) (scope.Set, error)
}

// Access is what callers are checked against: the space policies, the
// relationship roles and the groups of this host. Each [Caller] holds one.
type Access struct {
	policies      SpaceAuthorizer
	spaceAccess   SpaceAccessChecker
	groups        Groups
	accountScopes bool
}

// EnforceAccountScopes makes a personal OAuth session's token scopes limit
// what an [Account] may do, on top of the space's policy.
//
// It is off by default, which is how personal sessions have always been
// treated: only subscribe and writes in a group's configuration spaces read
// their scopes. Clients in use hold tokens that would not cover what they
// do today (sessions with only "atproto", "mcp" or the retired "org:" and
// "transition:generic" scopes, and the app's member sessions, which hold no
// blanket read scope), so turn it on only once those clients request the
// space: and rpc: scopes for everything they call.
func EnforceAccountScopes() utils.Opt[Access] {
	return func(a *Access) { a.accountScopes = true }
}

// NewAccess checks callers against policies for spaces, spaceAccess for
// what relations grant and groups for Atmosphere Groups. All three are
// required: callers of an Access missing one are denied everything.
func NewAccess(
	policies SpaceAuthorizer,
	spaceAccess SpaceAccessChecker,
	groups Groups,
	opts ...utils.Opt[Access],
) *Access {
	access := utils.ResolveOptions(
		Access{policies: policies, spaceAccess: spaceAccess, groups: groups}, opts,
	)
	return &access
}

// Account returns the caller of did's own OAuth session carrying scopes.
func (a *Access) Account(did syntax.DID, scopes scope.Set) Account {
	return Account{DID: did, Scopes: scopes, access: a}
}

// GroupSession returns the caller of group's OAuth session, carrying scopes,
// that the member authorizer authorized.
func (a *Access) GroupSession(group, authorizer syntax.DID, scopes scope.Set) GroupSession {
	return GroupSession{Group: group, Authorizer: authorizer, Scopes: scopes, access: a}
}

// Installation returns the caller of a token issued to client's installation
// id on group, carrying scopes.
func (a *Access) Installation(
	group syntax.DID, id groupactor.InstallationID, client groupactor.ClientID, scopes scope.Set,
) Installation {
	return Installation{Group: group, ID: id, ClientID: client, Scopes: scopes, access: a}
}

// Service returns the caller of a service auth token did signed.
func (a *Access) Service(did syntax.DID) Service {
	return Service{DID: did, access: a}
}

// SpaceCredential returns the caller cred, a verified space credential,
// checked against a.
func (a *Access) SpaceCredential(cred SpaceCredential) SpaceCredential {
	cred.access = a
	return cred
}

// errUnbound is the answer of a caller that has nothing to be checked
// against: a struct literal, or one bound to an incomplete [Access].
var errUnbound = fmt.Errorf("%w: caller is not bound to this host's access rules", ErrDenied)

// ready returns a when callers can be checked against it.
func (a *Access) ready() (*Access, error) {
	if a == nil || a.policies == nil || a.spaceAccess == nil || a.groups == nil {
		return nil, errUnbound
	}
	return a, nil
}

func denied(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDenied, fmt.Sprintf(format, args...))
}

// notFound returns err as [ErrSpaceNotFound] when it says the space is
// missing or deleted, and err itself otherwise.
func notFound(err error) error {
	if errors.Is(err, spaces.ErrSpaceNotFound) || errors.Is(err, spacepolicy.ErrSpaceDeleted) {
		return fmt.Errorf("%w: %w", ErrSpaceNotFound, err)
	}
	return err
}

// policy asks space's policy whether the account did may do action. The
// space's authority is always admitted.
func (a *Access) policy(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	action spacepolicy.Action,
) error {
	if did == "" {
		return denied("caller identifies no account")
	}
	decision, err := a.policies.Authorize(ctx, spacepolicy.Request{
		Space:  space,
		Actor:  spacepolicy.UserActor{DID: did},
		Action: action,
	})
	if err != nil {
		return notFound(fmt.Errorf("check space policy: %w", err))
	}
	if !decision.Allowed {
		return denied("the space's policy does not let %s %s (%s)", did, action, decision.Reason)
	}
	return nil
}

// writePolicy asks space's policy whether the account did may write there,
// and asks nothing for a space with no row here (see [Caller.WriteRepo]). A
// deleted space is still [ErrSpaceNotFound].
func (a *Access) writePolicy(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
) error {
	err := a.policy(ctx, did, space, spacepolicy.ActionWrite)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return nil
	}
	return err
}

// notGroupAuthority denies did acting as the authority of space when did is
// a group: a group acts only through a session one of its members
// authorized, never as its bare account.
func (a *Access) notGroupAuthority(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
) error {
	if did != space.SpaceAuthority() {
		return nil
	}
	return a.notGroup(ctx, did)
}

// notGroup denies did when it is a group account.
func (a *Access) notGroup(ctx context.Context, did syntax.DID) error {
	isGroup, err := a.groups.IsGroup(ctx, did)
	if err != nil {
		return fmt.Errorf("check group account: %w", err)
	}
	if isGroup {
		return denied("a group acts only through a session authorized by one of its members")
	}
	return nil
}

// holdsAccess checks that did holds access on space.
func (a *Access) holdsAccess(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	access habitat_syntax.Access,
) error {
	if did == "" {
		return denied("caller identifies no account")
	}
	ok, err := a.spaceAccess.Check(ctx, did, access, space)
	if err != nil {
		return notFound(fmt.Errorf("check space access: %w", err))
	}
	if !ok {
		return denied("%s does not hold %s on the space", did, access)
	}
	return nil
}

// member checks that actor is a current member of group, in their own name.
func (a *Access) member(ctx context.Context, group, actor syntax.DID) error {
	if actor == "" || actor == group {
		return denied("the group account is not one of its members")
	}
	ok, err := a.groups.IsMember(ctx, group, actor)
	if err != nil {
		return fmt.Errorf("check group member: %w", err)
	}
	if !ok {
		return denied("%s is not a member of the group", actor)
	}
	return nil
}

// method checks that actor's current roles in group grant method, in their
// own name.
func (a *Access) method(ctx context.Context, group, actor syntax.DID, method syntax.NSID) error {
	if actor == "" || actor == group {
		return denied("the group account is not one of its members")
	}
	ok, err := a.groups.AllowsMethod(ctx, group, actor, method)
	if err != nil {
		return fmt.Errorf("check group permission: %w", err)
	}
	if !ok {
		return denied("the roles %s holds do not grant %s", actor, method)
	}
	return nil
}

// rpcTo is the rpc: operation of calling lxm at aud, the audience of a
// service auth token: a service's DID, with or without the fragment naming
// which of its services. An empty lxm is every method.
func rpcTo(aud string, lxm syntax.NSID) scope.RPC {
	method := scope.Selector(lxm)
	if lxm == "" {
		method = scope.Any
	}
	return scope.RPC{Method: method, Aud: scope.Selector(aud)}
}

// rpcName names the call [rpcTo] describes, for a denial.
func rpcName(aud string, lxm syntax.NSID) string {
	if lxm == "" {
		return "any method at " + aud
	}
	return lxm.String() + " at " + aud
}
