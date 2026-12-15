package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Observer is the [spaces.WriteObserver] pear installs on its spaces store.
// It keeps identity_links in step with the link records of every group's
// identity space, and, for a group with a bridge connection, inserts a
// bridge_link_changed job for each principal whose link changes, and a
// bridge_member_changed job for each membership the group creates or
// deletes, in the write's transaction.
type Observer struct {
	queue *jobs.Queue
}

// NewObserver returns an observer that inserts its jobs on queue, which must
// have the bridge's workers registered before the first write it observes:
// River refuses a job of a kind with no worker.
func NewObserver(queue *jobs.Queue) *Observer {
	return &Observer{queue: queue}
}

// ObserveWrites implements [spaces.WriteObserver]. It takes link records
// only from a group's own identity space, written in the group's own repo,
// and ignores every other batch: the link records a member, another account
// or a space hosted elsewhere holds are forgeries the index must never see.
// A link record it cannot index (malformed, at the wrong key, or with a
// method other than the three indexed) is logged and treated as absent: the
// write stands, and drops any row its key had.
//
// Memberships are taken likewise only from a group's own members space,
// written in the group's own repo: a membership record anywhere else names
// no member of any group here.
func (o *Observer) ObserveWrites(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	ops []spaces.ObservedOp,
) error {
	if space == atgrp.MembersSpace(repo) {
		return o.observeMemberships(ctx, tx, space, repo, ops)
	}
	group := space.SpaceAuthority()
	if space != atgrp.IdentitySpace(group) || repo != group ||
		!hasCollection(ops, habitat_syntax.IdentityLinkCollection) {
		return nil
	}
	ok, err := isLocalGroupSpace(ctx, tx, space, group)
	if err != nil || !ok {
		return err
	}
	for _, op := range ops {
		if op.Collection != habitat_syntax.IdentityLinkCollection {
			continue
		}
		if err := o.indexLink(ctx, tx, space, group, op); err != nil {
			return err
		}
	}
	return nil
}

// membershipCollection is the collection of a group's membership records.
const membershipCollection = syntax.NSID(atgrp.MembershipCollection)

// observeMemberships inserts a bridge_member_changed job for each membership
// of group created or deleted in a batch written in its members space. A
// membership's key is its member's DID. An update (a role change) changes
// nobody's membership, and tells nobody; nor does anything of a group with
// no bridge connection. Importing or clearing the members space is a batch
// like any other: it inserts one job per membership.
func (o *Observer) observeMemberships(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	group syntax.DID,
	ops []spaces.ObservedOp,
) error {
	if !hasCollection(ops, membershipCollection) {
		return nil
	}
	ok, err := isLocalGroupSpace(ctx, tx, space, group)
	if err != nil || !ok {
		return err
	}
	// Nothing to tell an account with no connections, such as a user who
	// made a members space of their own: it has no grant to revoke and no
	// connector to tell. A connection made later resolves at run time.
	connected, err := hasConnections(ctx, tx, group)
	if err != nil || !connected {
		return err
	}
	for _, op := range ops {
		if op.Collection != membershipCollection {
			continue
		}
		var joined bool
		switch {
		case op.Prev == nil && op.Value != nil:
			joined = true
		case op.Prev != nil && op.Value == nil:
			joined = false
		default:
			continue
		}
		member, err := syntax.ParseDID(op.Rkey.String())
		if err != nil {
			slog.WarnContext(ctx, "bridge: membership key is not a DID",
				"space", space, "rkey", op.Rkey)
			continue
		}
		args := MemberChangedArgs{Group: group, Member: member, Joined: joined}
		if _, err := o.queue.InsertTx(ctx, tx, args, nil); err != nil {
			return fmt.Errorf("insert member job: %w", err)
		}
	}
	return nil
}

// hasConnections reports whether group has a bridge connection, in any
// state: a removed one may still hold grants until its teardown.
func hasConnections(ctx context.Context, tx *gorm.DB, group syntax.DID) (bool, error) {
	var ids []ConnectionID
	err := tx.WithContext(ctx).Model(&Connection{}).Where(`"group" = ?`, group).
		Limit(1).Pluck("id", &ids).Error
	if err != nil {
		return false, fmt.Errorf("check connections: %w", err)
	}
	return len(ids) > 0, nil
}

// isLocalGroupSpace reports whether space has a row in this store (so is
// not a repo of a space hosted elsewhere) and its authority group is a group
// here, with a members space.
func isLocalGroupSpace(
	ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI, group syntax.DID,
) (bool, error) {
	st := spaces.NewStore(tx, nil, nil, nil, nil)
	for _, uri := range []habitat_syntax.SpaceURI{space, atgrp.MembersSpace(group)} {
		ok, err := st.CheckSpaceExists(ctx, uri)
		if err != nil {
			return false, fmt.Errorf("check space %s: %w", uri, err)
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func hasCollection(ops []spaces.ObservedOp, collection syntax.NSID) bool {
	for _, op := range ops {
		if op.Collection == collection {
			return true
		}
	}
	return false
}

// indexLink applies one link record op to identity_links, and inserts a
// bridge_link_changed job when who the principal resolves to changed (a row
// added or removed, or its subject replaced) and the group has a bridge
// connection. A re-attestation to the same subject changes nothing a
// connector resolves, so tells nobody.
func (o *Observer) indexLink(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	group syntax.DID,
	op spaces.ObservedOp,
) error {
	tx = tx.WithContext(ctx)
	var old LinkRow
	err := tx.Where(`"group" = ? AND rkey = ?`, group, op.Rkey).Take(&old).Error
	found := err == nil
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("read link %s: %w", op.Rkey, err)
	}

	var row *LinkRow
	if op.Value != nil {
		parsed, err := parseLinkRecord(group, op.Rkey, op.Value)
		if err != nil {
			logSkippedLink(ctx, space, op.Rkey, err)
		} else {
			row = &parsed
		}
	}

	switch {
	case row != nil:
		err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "group"}, {Name: "rkey"}},
			UpdateAll: true,
		}).Create(row).Error
		if err != nil {
			return fmt.Errorf("index link %s: %w", op.Rkey, err)
		}
		if found && old.DID == row.DID {
			return nil
		}
		return o.linkChanged(ctx, tx, group, row.Principal())
	case found:
		if err := tx.Where(`"group" = ? AND rkey = ?`, group, op.Rkey).
			Delete(&LinkRow{}).Error; err != nil {
			return fmt.Errorf("unindex link %s: %w", op.Rkey, err)
		}
		return o.linkChanged(ctx, tx, group, old.Principal())
	default:
		return nil
	}
}

// linkChanged inserts the job that tells group's connections p's link
// changed. A group with no bridge connection has nobody to tell, and gets
// no job: every member sign-in writes a link. A connection made later reads
// the index when it resolves, in its first access sync.
func (o *Observer) linkChanged(
	ctx context.Context,
	tx *gorm.DB,
	group syntax.DID,
	p Principal,
) error {
	connected, err := hasConnections(ctx, tx, group)
	if err != nil || !connected {
		return err
	}
	_, err = o.queue.InsertTx(ctx, tx, LinkChangedArgs{Group: group, Principal: p}, nil)
	if err != nil {
		return fmt.Errorf("insert link job: %w", err)
	}
	return nil
}

func logSkippedLink(
	ctx context.Context, space habitat_syntax.SpaceURI, rkey syntax.RecordKey, err error,
) {
	slog.WarnContext(ctx, "bridge: identity link record not indexed",
		"space", space, "rkey", rkey, "err", err)
}
