// Package managedspace implements com.atproto.managedspace.policy: access
// decisions are delegated to an external managing app (0016, "managedspace").
package managedspace

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Type is the policy object's $type.
const Type syntax.NSID = "com.atproto.managedspace.policy"

// Access is the managing app's answer: read and write access are independent.
type Access struct {
	Read  bool
	Write bool
}

// Checker asks a managing app what an account may do in a space.
type Checker interface {
	// CheckAccess asks managingApp, a "did#serviceId" reference, on behalf of
	// the space's authority about repo's access to space. client is the
	// attested client_id, or nil when there is none.
	CheckAccess(
		ctx context.Context,
		managingApp string,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		client *spacepolicy.ClientID,
	) (Access, error)
}

// Policy is the managedspace [spacepolicy.Policy].
type Policy struct {
	spacepolicy.Hooks
	checker Checker
}

// New returns the managedspace policy, which asks checker for each decision
// and publishes its policy record into store.
func New(checker Checker, store *spaces.Store) Policy {
	return Policy{Hooks: publisher{spaces: store}, checker: checker}
}

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// WithTx implements [spacepolicy.Policy]. managedspace keeps no state it
// reads: its hooks are handed the transaction they run in.
func (p Policy) WithTx(*gorm.DB) spacepolicy.Policy { return p }

// Parse implements [spacepolicy.Policy].
func (p Policy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var lexicon comatproto.ComAtprotoManagedspacePolicyMain
	if err := json.Unmarshal(raw, &lexicon); err != nil {
		return nil, fmt.Errorf("%w: %w", spacepolicy.ErrInvalidPolicy, err)
	}
	if lexicon.ManagingApp == "" {
		return nil, fmt.Errorf("%w: managingApp is required", spacepolicy.ErrInvalidPolicy)
	}
	return Config{Lexicon: lexicon, checker: p.checker}, nil
}

// Config is a parsed managedspace policy object.
type Config struct {
	Lexicon comatproto.ComAtprotoManagedspacePolicyMain
	checker Checker
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) { return json.Marshal(c.Lexicon) }

// Check implements [spacepolicy.Config]. Reads pass the attested client to the
// managing app. Writes pass none, since a write notification doesn't identify
// the app that made it. Only the authority manages the space. A managing app
// that can't be reached is an error, never an allow.
func (c Config) Check(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error) {
	if req.Action == spacepolicy.ActionManage {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	did, ok := req.Actor.Account()
	if !ok {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	var client *spacepolicy.ClientID
	if req.Action == spacepolicy.ActionRead {
		client = req.Client
	}
	access, err := c.checker.CheckAccess(ctx, c.Lexicon.ManagingApp, req.Space, did, client)
	if err != nil {
		return spacepolicy.Decision{}, fmt.Errorf("check access with managing app: %w", err)
	}
	if (req.Action == spacepolicy.ActionRead && access.Read) ||
		(req.Action == spacepolicy.ActionWrite && access.Write) {
		return spacepolicy.Allow(), nil
	}
	return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
}

// Readers implements [spacepolicy.Config]. The managing app decides access
// per request and can't be enumerated, so only the authority is known to read.
func (Config) Readers(
	context.Context,
	habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	return spacepolicy.Audience{}, nil
}

// Grants implements [spacepolicy.Config]. The managing app decides per
// request, so nobody can be listed beside the authority.
func (Config) Grants(context.Context, habitat_syntax.SpaceURI) ([]spacepolicy.Grant, error) {
	return nil, nil
}
