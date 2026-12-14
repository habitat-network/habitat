package spacepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Hooks is a policy's side of a space's lifecycle: whatever state the policy
// keeps for a space, such as a member list or the records it publishes to
// readers. Each hook runs in the same transaction as the lifecycle change
// that causes it.
type Hooks interface {
	// Apply runs when cfg becomes the space's policy, or changes within the
	// same $type. It brings the policy's state in line with cfg.
	Apply(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI, cfg Config) error
	// Discard runs when the policy stops applying to the space, because the
	// space moved to another policy or was deleted. It removes the state
	// Apply and the policy's own methods created.
	Discard(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
}

// NoHooks is embedded by policies that keep no state of their own.
type NoHooks struct{}

// Apply implements [Hooks].
func (NoHooks) Apply(context.Context, *gorm.DB, habitat_syntax.SpaceURI, Config) error {
	return nil
}

// Discard implements [Hooks].
func (NoHooks) Discard(context.Context, *gorm.DB, habitat_syntax.SpaceURI) error { return nil }

// ErrSpaceAlreadyExists is returned by [Lifecycle.Create] for a space that
// exists.
var ErrSpaceAlreadyExists = errors.New("space already exists")

// SpaceCleanup removes state about a deleted space that no policy owns, such
// as the relationships recorded for it.
type SpaceCleanup func(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error

// Lifecycle creates, re-policies and deletes spaces. It is the same for every
// policy: the space's policy does the policy-specific work through its
// [Hooks].
type Lifecycle struct {
	db       *gorm.DB
	spaces   *spaces.Store
	registry *Registry
	cleanup  SpaceCleanup
}

// NewLifecycle returns a Lifecycle that stores spaces in store and runs the
// hooks of the policies in registry. cleanup runs when a space is deleted.
func NewLifecycle(
	db *gorm.DB,
	store *spaces.Store,
	registry *Registry,
	cleanup SpaceCleanup,
) *Lifecycle {
	return &Lifecycle{db: db, spaces: store, registry: registry, cleanup: cleanup}
}

// WithTx returns a Lifecycle whose changes run in tx: each change becomes a
// nested transaction of tx, so it commits or rolls back with the caller's.
func (l *Lifecycle) WithTx(tx *gorm.DB) *Lifecycle {
	return &Lifecycle{
		db: tx, spaces: l.spaces.WithTx(tx), registry: l.registry, cleanup: l.cleanup,
	}
}

// Create creates a space owned by authority under policy.
func (l *Lifecycle) Create(
	ctx context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	cfg, err := l.parse(policy)
	if err != nil {
		return "", err
	}
	var uri habitat_syntax.SpaceURI
	err = l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		uri, err = l.spaces.WithTx(tx).CreateSpace(ctx, authority, spaceType, skey, policy)
		if errors.Is(err, spaces.ErrSpaceAlreadyExists) {
			return ErrSpaceAlreadyExists
		} else if err != nil {
			return err
		}
		return l.hooks(cfg).Apply(ctx, tx, uri, cfg)
	})
	if err != nil {
		return "", fmt.Errorf("create space: %w", err)
	}
	return uri, nil
}

// SetPolicy replaces the space's policy. If the $type changes, the old policy
// discards its state first.
func (l *Lifecycle) SetPolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy spaces.Policy,
) error {
	cfg, err := l.parse(policy)
	if err != nil {
		return err
	}
	return l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := l.spaces.WithTx(tx)
		old, err := store.GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		if old.Type != policy.Type {
			if err := l.discard(ctx, tx, uri, old.Type); err != nil {
				return err
			}
		}
		if err := store.SetSpacePolicy(ctx, uri, policy); err != nil {
			return err
		}
		return l.hooks(cfg).Apply(ctx, tx, uri, cfg)
	})
}

// Delete deletes the space, after its policy discards its state.
func (l *Lifecycle) Delete(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	return l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := l.spaces.WithTx(tx)
		old, err := store.GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		if err := l.discard(ctx, tx, uri, old.Type); err != nil {
			return err
		}
		if err := store.DeleteSpace(ctx, uri); err != nil {
			return fmt.Errorf("delete space: %w", err)
		}
		if l.cleanup != nil {
			if err := l.cleanup(ctx, tx, uri); err != nil {
				return fmt.Errorf("clean up space: %w", err)
			}
		}
		return nil
	})
}

// discard runs the discard hook of the policy of type typ. A policy this host
// no longer implements has nothing to discard.
func (l *Lifecycle) discard(
	ctx context.Context,
	tx *gorm.DB,
	uri habitat_syntax.SpaceURI,
	typ string,
) error {
	policy, ok := l.registry.Lookup(syntax.NSID(typ))
	if !ok {
		return nil
	}
	if err := policy.Discard(ctx, tx, uri); err != nil {
		return fmt.Errorf("discard %s: %w", typ, err)
	}
	return nil
}

// parse validates policy against its registered implementation.
func (l *Lifecycle) parse(policy spaces.Policy) (Config, error) {
	raw, err := json.Marshal(policy)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", spaces.ErrInvalidPolicy, err)
	}
	cfg, err := l.registry.Parse(raw)
	switch {
	case errors.Is(err, ErrUnsupportedPolicy):
		return nil, fmt.Errorf("%w: %w", spaces.ErrUnsupportedPolicy, err)
	case errors.Is(err, ErrInvalidPolicy):
		return nil, fmt.Errorf("%w: %w", spaces.ErrInvalidPolicy, err)
	case err != nil:
		return nil, err
	}
	return cfg, nil
}

// hooks returns the hooks of cfg's policy. cfg came from the registry, so its
// policy is registered.
func (l *Lifecycle) hooks(cfg Config) Hooks {
	policy, _ := l.registry.Lookup(cfg.Type())
	return policy
}
