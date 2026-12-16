package spacepolicy

import (
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
)

// Registry holds the policies a host implements, by $type.
type Registry struct {
	byType map[syntax.NSID]Policy
}

// NewRegistry returns a registry of policies. Two policies with the same
// $type are an error.
func NewRegistry(policies ...Policy) (*Registry, error) {
	r := &Registry{byType: make(map[syntax.NSID]Policy, len(policies))}
	for _, p := range policies {
		if _, ok := r.byType[p.Type()]; ok {
			return nil, fmt.Errorf("duplicate space policy %s", p.Type())
		}
		r.byType[p.Type()] = p
	}
	return r, nil
}

// WithTx returns a registry whose policies read their state through tx (see
// [Policy.WithTx]).
func (r *Registry) WithTx(tx *gorm.DB) *Registry {
	byType := make(map[syntax.NSID]Policy, len(r.byType))
	for typ, p := range r.byType {
		byType[typ] = p.WithTx(tx)
	}
	return &Registry{byType: byType}
}

// Lookup returns the policy registered for typ.
func (r *Registry) Lookup(typ syntax.NSID) (Policy, bool) {
	p, ok := r.byType[typ]
	return p, ok
}

// Parse decodes a policy object and dispatches it to the policy its $type
// names. An unregistered $type returns [ErrUnsupportedPolicy].
func (r *Registry) Parse(raw json.RawMessage) (Config, error) {
	var head struct {
		Type string `json:"$type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	if head.Type == "" {
		return nil, fmt.Errorf("%w: missing $type", ErrInvalidPolicy)
	}
	p, ok := r.Lookup(syntax.NSID(head.Type))
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedPolicy, head.Type)
	}
	return p.Parse(raw)
}
