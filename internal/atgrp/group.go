package atgrp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// JoinPolicy is org.atgrp.config's joinPolicy.
type JoinPolicy string

const (
	JoinPolicyOpen     JoinPolicy = "open"
	JoinPolicyApproval JoinPolicy = "approval"
	JoinPolicyInvite   JoinPolicy = "invite"
)

const (
	AboutCollection  = "org.atgrp.about"
	ConfigCollection = "org.atgrp.config"
)

var ErrInvalidJoinPolicy = errors.New("invalid join policy")

// Provisioner creates groups: the group's identity, its meta and members
// spaces with their policies, and the records a new group starts with.
type Provisioner struct {
	db     *gorm.DB
	spaces *spaces.Store
	hive   hive.Hive
}

// NewProvisioner returns a Provisioner that creates group identities with
// hve and stores group state in store.
func NewProvisioner(db *gorm.DB, store *spaces.Store, hve hive.Hive) *Provisioner {
	return &Provisioner{db: db, spaces: store, hive: hve}
}

// WithTx returns a Provisioner that creates groups within tx, so a caller can
// commit a new group together with its own writes.
func (p *Provisioner) WithTx(tx *gorm.DB) *Provisioner {
	return &Provisioner{db: tx, spaces: p.spaces.WithTx(tx), hive: p.hive}
}

// CreateGroupInput describes a new group. The caller has already
// authenticated Creator and decided that they may create a group.
type CreateGroupInput struct {
	// Handle is the group's subdomain handle: lowercase, with no dots or
	// hyphens.
	Handle string
	// Creator becomes the group's admin. It is empty for a group whose first
	// admitted member becomes its admin instead (see Store.Admit), as with an
	// email-domain org.
	Creator syntax.DID
	About   atgrp_api.OrgAtgrpAbout
	// JoinPolicy defaults to [JoinPolicyInvite].
	JoinPolicy JoinPolicy
}

// GroupHandleAvailable reports whether CreateGroup could still take handle,
// or [identity.ErrInvalidHandle] for one it never would. It reserves nothing:
// CreateGroup can still find the handle taken by then.
func (p *Provisioner) GroupHandleAvailable(ctx context.Context, handle string) (bool, error) {
	if err := validateGroupHandle(handle); err != nil {
		return false, err
	}
	available, err := p.hive.OrgHandleAvailable(ctx, handle)
	if err != nil {
		return false, fmt.Errorf("check group handle: %w", err)
	}
	return available, nil
}

// maxGroupHandleLen keeps a group's handle short enough that its members'
// handles, "<member>-<group>" in one DNS label (see hive.MemberLabel), have
// room for the member's name.
const maxGroupHandleLen = 32

// validateGroupHandle checks handle is one lowercase label, which hive puts
// under its domain. It has no hyphen: that is what joins a member's name to
// its group's, so "my-group" would read as member "my" of "group".
func validateGroupHandle(handle string) error {
	if strings.Contains(handle, ".") || handle != strings.ToLower(handle) {
		return identity.ErrInvalidHandle
	}
	if strings.Contains(handle, hive.MemberLabelSeparator) || len(handle) > maxGroupHandleLen {
		return identity.ErrInvalidHandle
	}
	if _, err := syntax.ParseHandle(handle + ".example"); err != nil {
		return identity.ErrInvalidHandle
	}
	return nil
}

// CreateGroup creates a group in one transaction, as the spec's "Creating a
// group" describes: a DID and handle, the meta and members spaces each with a
// policy, about and config records, an admin role that grants every
// permission, a default member role, and a membership giving the creator (if
// any) the admin and member roles.
//
// The meta space is publicly readable. Both spaces are readable by every role,
// and members may write to the members space (their confirmation lives there).
func (p *Provisioner) CreateGroup(ctx context.Context, in CreateGroupInput) (syntax.DID, error) {
	if err := validateGroupHandle(in.Handle); err != nil {
		return "", err
	}
	if in.Creator != "" {
		if _, err := syntax.ParseDID(in.Creator.String()); err != nil {
			return "", fmt.Errorf("invalid creator DID: %w", err)
		}
	}
	if in.About.DisplayName == "" {
		return "", fmt.Errorf("%w: about needs a displayName", ErrInvalidRecord)
	}
	joinPolicy := in.JoinPolicy
	if joinPolicy == "" {
		joinPolicy = JoinPolicyInvite
	}
	switch joinPolicy {
	case JoinPolicyOpen, JoinPolicyApproval, JoinPolicyInvite:
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidJoinPolicy, joinPolicy)
	}

	var group syntax.DID
	err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		id, err := p.hive.WithTx(tx).MintOrgIdentity(ctx, in.Handle)
		if err != nil {
			return fmt.Errorf("mint group identity: %w", err)
		}
		group = id.DID
		groupSpaces := p.spaces.WithTx(tx)
		meta, err := createConfigurationSpace(
			ctx, groupSpaces, group, habitat_syntax.AtgrpMetaSpaceType,
			spaces.Policy{
				Type:       spaces.PolicyAtgrp,
				PublicRead: true,
				Grants: []spaces.AtgrpGrant{
					{Role: AdminRole, Read: true},
					{Role: MemberRole, Read: true},
				},
			},
		)
		if err != nil {
			return err
		}
		if _, err := createConfigurationSpace(
			ctx, groupSpaces, group, habitat_syntax.AtgrpMembersSpaceType,
			spaces.Policy{
				Type: spaces.PolicyAtgrp,
				Grants: []spaces.AtgrpGrant{
					{Role: AdminRole, Read: true, Write: true},
					{Role: MemberRole, Read: true, Write: true},
				},
			},
		); err != nil {
			return err
		}
		if err := putMeta(ctx, groupSpaces, meta, in.About, joinPolicy); err != nil {
			return err
		}
		// Bootstrap takes the group lock once the members space exists. The new
		// DID and both spaces are still private to this transaction.
		if err := NewStore(tx, groupSpaces).Bootstrap(ctx, group, in.Creator); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("create group: %w", err)
	}
	return group, nil
}

func createConfigurationSpace(
	ctx context.Context,
	store *spaces.Store,
	group syntax.DID,
	spaceType syntax.NSID,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	// Storage needs a baseline policy on insert. This seed never leaves the
	// caller's transaction: SetGroupSpacePolicy replaces and publishes it there.
	uri, err := store.CreateSpace(
		ctx, group, spaceType, "self", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	if err != nil {
		return "", fmt.Errorf("create %s space: %w", spaceType, err)
	}
	if err := spaces.SetGroupSpacePolicy(ctx, store, uri, policy); err != nil {
		return "", fmt.Errorf("set %s space policy: %w", spaceType, err)
	}
	return uri, nil
}

func putMeta(
	ctx context.Context,
	store *spaces.Store,
	meta habitat_syntax.SpaceURI,
	about atgrp_api.OrgAtgrpAbout,
	joinPolicy JoinPolicy,
) error {
	group := meta.SpaceAuthority()
	aboutValue, err := spaces.MarshalRecord(about)
	if err != nil {
		return fmt.Errorf("marshal about: %w", err)
	}
	configValue, err := spaces.MarshalRecord(
		atgrp_api.OrgAtgrpConfig{JoinPolicy: string(joinPolicy)},
	)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if _, err := store.ApplyWrites(ctx, meta, group, []spaces.Write{
		{Action: spaces.WriteCreate, Collection: AboutCollection, Rkey: "self", Value: aboutValue},
		{
			Action:     spaces.WriteCreate,
			Collection: ConfigCollection,
			Rkey:       "self",
			Value:      configValue,
		},
	}); err != nil {
		return fmt.Errorf("write about and config: %w", err)
	}
	return nil
}
