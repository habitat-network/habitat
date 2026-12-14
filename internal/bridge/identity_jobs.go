package bridge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaces"
)

// Jobs that tell connectors when who a principal names changes, without
// waiting for a sync: a group's identity link written or removed, and a
// member joining or leaving. Each is unique by its args while waiting or
// running, so a change that commits while its job runs is skipped as a
// duplicate. Each worker therefore reads what it acts on again at its end,
// and snoozes for zero seconds, to run again, if it changed meanwhile. A
// change that commits after that last read and before River marks the job
// completed is still skipped; the watchdog's sweep is the backstop for a
// leave, and the next access sync for the rest.

// LinkChangedArgs tells the bridge that who a group's link for a principal
// names changed: the link was written to a new subject, or removed. Inserted
// by the [Observer] in the link write's transaction. Its worker inserts a
// bridge_identity job for every connection of the group that watches the
// principal; that job resolves the principal when it runs.
type LinkChangedArgs struct {
	Group     syntax.DID `json:"group"     river:"unique"`
	Principal Principal  `json:"principal" river:"unique"`
}

func (LinkChangedArgs) Kind() string                 { return "bridge_link_changed" }
func (LinkChangedArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueAccess) }
func (LinkChangedArgs) timeout() time.Duration       { return hostDeadline + timeoutGrace }

func (a LinkChangedArgs) work(ctx context.Context, h *Host) error {
	before, err := h.linkView(ctx, a.Group, a.Principal)
	if err != nil {
		return err
	}
	err = h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return h.IdentityChanged(ctx, tx, a.Group, a.Principal)
	})
	if err != nil {
		return err
	}
	after, err := h.linkView(ctx, a.Group, a.Principal)
	if err != nil {
		return err
	}
	if after != before {
		return river.JobSnooze(0)
	}
	return nil
}

// linkView is what a group's link for a principal names: nothing, or a
// subject.
type linkView struct {
	linked  bool
	subject syntax.DID
}

func (h *Host) linkView(ctx context.Context, group syntax.DID, p Principal) (linkView, error) {
	var rows []LinkRow
	err := h.deps.DB.WithContext(ctx).
		Where(`"group" = ? AND rkey = ?`, group, LinkKey(p)).Limit(1).Find(&rows).Error
	if err != nil {
		return linkView{}, fmt.Errorf("read link: %w", err)
	}
	if len(rows) == 0 {
		return linkView{}, nil
	}
	return linkView{linked: true, subject: rows[0].DID}, nil
}

// MemberChangedArgs tells the bridge that member joined group (Joined) or
// left it. Inserted by the [Observer] in the transaction that creates or
// deletes the membership.
type MemberChangedArgs struct {
	Group  syntax.DID `json:"group"  river:"unique"`
	Member syntax.DID `json:"member" river:"unique"`
	Joined bool       `json:"joined" river:"unique"`
}

func (MemberChangedArgs) Kind() string                 { return "bridge_member_changed" }
func (MemberChangedArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueAccess) }
func (MemberChangedArgs) timeout() time.Duration       { return accessDeadline + timeoutGrace }

func (a MemberChangedArgs) work(ctx context.Context, h *Host) error {
	before, err := h.membershipView(ctx, a.Group, a.Member)
	if err != nil {
		return err
	}
	if a.Joined {
		err = h.MemberJoined(ctx, a.Group, a.Member)
	} else {
		err = h.MemberLeft(ctx, a.Group, a.Member)
	}
	if err != nil {
		return err
	}
	after, err := h.membershipView(ctx, a.Group, a.Member)
	if err != nil {
		return err
	}
	if after != before {
		return river.JobSnooze(0)
	}
	if a.Joined {
		return nil
	}
	// A grant made while the job ran, under a membership that has ended
	// since (a quick rejoin and leave), is left to revoke.
	former, err := h.deps.Store.hasFormerGrants(ctx, h.deps.Groups, a.Group, a.Member)
	if err != nil {
		return err
	}
	if former {
		return river.JobSnooze(0)
	}
	return nil
}

// membershipView is the membership someone holds in a group: none, or one
// with its stamp, which differs for every membership.
type membershipView struct {
	member bool
	stamp  string
}

func (h *Host) membershipView(
	ctx context.Context, group, did syntax.DID,
) (membershipView, error) {
	m, err := h.deps.Groups.GetMembership(ctx, group, did)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return membershipView{}, nil
	} else if err != nil {
		return membershipView{}, fmt.Errorf("read membership: %w", err)
	}
	return membershipView{member: true, stamp: m.CreatedAt}, nil
}

// MemberLeft handles member leaving group: it revokes every grant the
// group's connections made to member under a membership member does not hold
// now, first, so that rejoining grants nothing until a connector grants
// again, and then tells the connections watching a principal linked to
// member. A grant made since member rejoined is kept: a late call never
// undoes it. It is idempotent.
func (h *Host) MemberLeft(ctx context.Context, group, member syntax.DID) error {
	if err := h.deps.Store.RevokeFormerMemberGrants(ctx, h.deps, group, member); err != nil {
		return err
	}
	return h.tellLinked(ctx, group, member)
}

// MemberJoined tells the connections of group watching a principal linked to
// member that member joined. It grants nothing itself: a connector told
// decides, resolving the principal when its job runs.
func (h *Host) MemberJoined(ctx context.Context, group, member syntax.DID) error {
	return h.tellLinked(ctx, group, member)
}

// tellLinked inserts, in one transaction, a bridge_identity job for every
// connection of group watching a principal the group links to member.
func (h *Host) tellLinked(ctx context.Context, group, member syntax.DID) error {
	if h.deps.Links == nil {
		return nil
	}
	rows, err := h.deps.Links.ForSubject(ctx, group, member)
	if err != nil || len(rows) == 0 {
		return err
	}
	return h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range rows {
			if err := h.IdentityChanged(ctx, tx, group, row.Principal()); err != nil {
				return err
			}
		}
		return nil
	})
}

// identityView is what a principal resolves to for a connection's group, and
// the membership of the member it names.
type identityView struct {
	member   syntax.DID
	resolved bool
	stamp    string
}

func (r *run) identityView(ctx context.Context, p Principal) (identityView, error) {
	m, resolved, err := r.kit.Identity().Resolve(ctx, p)
	if err != nil || !resolved {
		return identityView{}, err
	}
	membership, err := r.h.membershipView(ctx, r.conn.Group, m.DID())
	if err != nil {
		return identityView{}, err
	}
	return identityView{member: m.DID(), resolved: true, stamp: membership.stamp}, nil
}
