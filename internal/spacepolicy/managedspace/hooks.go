package managedspace

import (
	"context"

	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// publisher is managedspace's [spacepolicy.Hooks]: with publishPolicy set, the
// policy is published to readers as a record in the authority's repo.
type publisher struct {
	spaces *spaces.Store
}

// Apply implements [spacepolicy.Hooks].
func (p publisher) Apply(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	cfg spacepolicy.Config,
) error {
	policy, err := p.spaces.WithTx(tx).GetSpacePolicy(ctx, space)
	if err != nil {
		return err
	}
	return spacepolicy.SyncPolicyRecord(ctx, p.spaces.WithTx(tx), space, cfg, policy.PublishPolicy)
}

// Discard implements [spacepolicy.Hooks].
func (p publisher) Discard(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) error {
	return spacepolicy.DeleteRecord(
		ctx, p.spaces.WithTx(tx), space, space.SpaceAuthority(),
		habitat_syntax.SpacePolicyCollection, "self",
	)
}
