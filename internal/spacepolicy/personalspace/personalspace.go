// Package personalspace implements com.atproto.personalspace.policy: only the
// space's authority has access (0016, "personalspace").
package personalspace

import (
	"context"
	"encoding/json"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Type is the policy object's $type.
const Type syntax.NSID = "com.atproto.personalspace.policy"

// Policy is the personalspace [spacepolicy.Policy].
type Policy struct{ spacepolicy.NoHooks }

// New returns the personalspace policy.
func New() Policy { return Policy{} }

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// WithTx implements [spacepolicy.Policy]. personalspace keeps no state.
func (p Policy) WithTx(*gorm.DB) spacepolicy.Policy { return p }

// Parse implements [spacepolicy.Policy]. personalspace has no configuration,
// so any other fields are dropped.
func (Policy) Parse(json.RawMessage) (spacepolicy.Config, error) { return Config{}, nil }

// Config is a personalspace policy object. It has no fields.
type Config struct {
	Lexicon comatproto.ComAtprotoPersonalspacePolicyMain
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// Check implements [spacepolicy.Config]. The authority is admitted by the
// enforcer, and nobody else has access.
func (Config) Check(context.Context, spacepolicy.Request) (spacepolicy.Decision, error) {
	return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
}

// Readers implements [spacepolicy.Config]: only the authority reads.
func (Config) Readers(
	context.Context,
	habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	return spacepolicy.Audience{}, nil
}

// Grants implements [spacepolicy.Config]: nobody but the authority.
func (Config) Grants(context.Context, habitat_syntax.SpaceURI) ([]spacepolicy.Grant, error) {
	return nil, nil
}

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) { return json.Marshal(c.Lexicon) }
