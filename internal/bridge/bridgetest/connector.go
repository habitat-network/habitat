package bridgetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"golang.org/x/oauth2"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// RoomType is the space type of the fake connector's rooms.
const RoomType = syntax.NSID("network.habitat.bridge.fake.room")

const (
	// accountsRole is the connection role held by every member with an
	// account at the source: org-wide rooms grant it read.
	accountsRole = "accounts"
	// fullPass names the full crawl's checkpoint: the host's, which it
	// clears whenever a crawl ends, so a partial crawl is never resumed.
	fullPass = bridge.FullCrawlPass
	// prunePass names the prune's checkpoint: the host's, which it clears
	// when a prune ends.
	prunePass = bridge.PrunePass
	// changesPass names the incremental crawl's checkpoint, which the crawl
	// clears itself when it ends.
	changesPass = "changes"
	// State keys of the fake connector.
	roleKey = "role"
	// retryAfter is how long a run that lost too many reads waits.
	retryAfter = time.Minute
	// createdAt is the creation time of every document the fake writes.
	createdAt = "2026-12-01T10:00:00Z"
)

// flaw is a deliberate defect of the fake connector, for proving that the
// conformance suite catches it.
type flaw int

const (
	flawNone flaw = iota
	// flawContentFirst writes a new room's items before granting its members.
	flawContentFirst
	// flawWidenFirst applies additions before removals.
	flawWidenFirst
	// flawTrustMembers ignores a permissions failure: it keeps the room's
	// last known members and adds whoever joined the room.
	flawTrustMembers
	// flawMoveWhenPartial deletes a space whose policy kind must change even
	// in a partial pass.
	flawMoveWhenPartial
	// flawIgnoreIdentity watches principals but does nothing when told one
	// changed: a link or a membership waits for the next sync.
	flawIgnoreIdentity
	// flawAccessAlwaysWhole does not mark an access sync partial when it
	// could not read a room's permissions: the host counts it as fresh.
	flawAccessAlwaysWhole
	// flawPruneIgnoresSliceDone prunes to the end however often
	// [bridge.Kit.SliceDone] reports true: access work waits behind it.
	flawPruneIgnoresSliceDone
	// flawCrawlIgnoresSliceDone is the same flaw in the full crawl.
	flawCrawlIgnoresSliceDone
)

// fakeConnector is the reference connector over a [Source]. It uses only the
// kit's public API.
type fakeConnector struct {
	src  *Source
	flaw flaw
}

// NewFakeConnector returns the reference connector over src. Its space type
// is [RoomType], one space per room, keyed by the room's id; an item's
// external id is its id at the source.
//
// Policies, in the default mirror access mode: an org-wide room gets an
// org.atgrp.policy granting the connection's "accounts" role, which every
// member with an account at the source holds; any other room a memberspace
// listing its members; a room whose permissions cannot be read a
// personalspace (readable by nobody but the group). In the org access mode
// every room is like an org-wide one; in the admins mode every room is
// readable by nobody. The declared mode has no behaviour yet and mirrors.
//
// It has an access sync, a full crawl (and no incremental one: every sync is
// a full crawl), a prune that runs in slices, an identity watcher and an
// account linker, which
// signs members in through the source's [OAuthServer] ([Source.SetOAuth]).
// Every pass that writes grants applies all removals before any addition,
// and a pass that lost more than a tenth of its reads applies removals only
// and marks its run partial ([bridge.Kit.MarkPartial]); an access sync that
// could not read some room's permissions marks itself partial too. A room whose
// permissions turn from org-wide to listed members, or back, needs a new
// space: a whole pass deletes the old one and creates the new, a partial pass
// only revokes everyone from the old one.
func NewFakeConnector(src *Source) bridge.Connector { return &fakeConnector{src: src} }

// Source implements [bridge.Connector].
func (c *fakeConnector) Source() string { return SourceName }

// SpaceTypes implements [bridge.Connector].
func (c *fakeConnector) SpaceTypes() []syntax.NSID { return []syntax.NSID{RoomType} }

// MappingVersion implements [bridge.Connector].
func (c *fakeConnector) MappingVersion() int { return 1 }

// SettingsSchema implements [bridge.Connector]: an optional non-secret
// orgWideRoles string array and a secret token.
func (c *fakeConnector) SettingsSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"orgWideRoles": {"type": "array", "items": {"type": "string"}},
			"token": {"type": "string", "writeOnly": true}
		}
	}`)
}

// Validate implements [bridge.Connector].
func (c *fakeConnector) Validate(context.Context, *bridge.Kit) []bridge.Check {
	check := bridge.Check{Name: "credentials", OK: true, Detail: "the source accepts them"}
	if err := c.src.CheckCredentials(); err != nil {
		check = bridge.Check{
			Name: "credentials", Detail: err.Error(), Remedy: "Reconnect the fake source.",
		}
	}
	return []bridge.Check{check}
}

// SyncAccess implements [bridge.AccessSyncer].
func (c *fakeConnector) SyncAccess(ctx context.Context, k *bridge.Kit) error {
	plan, err := c.applyAccessTo(ctx, k, c.flaw == flawContentFirst)
	if err != nil {
		return err
	}
	if !plan.reads.markPartial(k) && plan.unread && c.flaw != flawAccessAlwaysWhole {
		// Who may read the room is not known: the sync is not a fresh view.
		k.MarkPartial()
	}
	return nil
}

// IdentityChanged implements [bridge.IdentityWatcher]: a watched principal
// that resolves now may be granted, so the access sync runs again.
func (c *fakeConnector) IdentityChanged(
	ctx context.Context, k *bridge.Kit, _ bridge.IdentityChange,
) error {
	if c.flaw == flawIgnoreIdentity {
		return nil
	}
	return c.SyncAccess(ctx, k)
}

// LinkOAuth implements [bridge.AccountLinker] with the source's
// [OAuthServer].
func (c *fakeConnector) LinkOAuth(ctx context.Context, env bridge.LinkEnv) (*oauth2.Config, error) {
	srv, err := c.src.oauthServer()
	if err != nil {
		return nil, err
	}
	return srv.LinkOAuth(ctx, env)
}

// Whoami implements [bridge.AccountLinker] with the source's [OAuthServer].
func (c *fakeConnector) Whoami(
	ctx context.Context, env bridge.LinkEnv, client *http.Client,
) (bridge.LinkedAccount, error) {
	srv, err := c.src.oauthServer()
	if err != nil {
		return bridge.LinkedAccount{}, err
	}
	return srv.Whoami(ctx, env, client)
}

// CrawlAll implements [bridge.FullCrawler]. It applies access first, so
// every space it writes into has its policy, then writes each room's items,
// one room per checkpoint.
func (c *fakeConnector) CrawlAll(ctx context.Context, k *bridge.Kit) error {
	gen, _, err := k.Items().BeginGeneration(ctx)
	if err != nil {
		return err
	}
	if c.flaw == flawContentFirst {
		if err := c.crawlNewRoomsFirst(ctx, k, gen); err != nil {
			return err
		}
	}
	plan, err := c.applyAccess(ctx, k)
	if err != nil {
		return err
	}
	if plan.reads.markPartial(k) {
		// Access was applied in part only: new rooms have no space yet.
		return nil
	}
	var after string
	if _, err := k.State().Checkpoint(ctx, fullPass, "", &after); err != nil {
		return err
	}
	for _, ra := range plan.rooms {
		if after != "" && ra.room.ID <= after {
			continue
		}
		space, ok, err := k.Spaces().Get(ctx, ra.room.ID)
		if err != nil {
			return err
		}
		if ra.failed || !ok {
			// Nothing to write into: keep what the room has.
			if err := k.Items().TouchScope(ctx, ra.room.ID); err != nil {
				return err
			}
		} else if err := c.crawlRoom(ctx, k, space, ra.room.ID, gen, plan.reads); err != nil {
			return err
		}
		if err := k.State().SetCheckpoint(ctx, fullPass, "", ra.room.ID); err != nil {
			return err
		}
		if k.SliceDone() && c.flaw != flawCrawlIgnoresSliceDone {
			return nil
		}
	}
	if err := k.State().ClearCheckpoints(ctx, fullPass); err != nil {
		return err
	}
	plan.reads.markPartial(k)
	return nil
}

// Prune implements [bridge.Pruner]: it deletes the space of every room the
// source no longer has, in key order, saving the key of each space it
// deleted as its checkpoint and returning when [bridge.Kit.SliceDone] says
// its slice is over; the next slice resumes after the checkpoint. Rooms it
// cannot read are left alone. The host clears the checkpoint when the prune
// ends.
func (c *fakeConnector) Prune(ctx context.Context, k *bridge.Kit) error {
	reads := &readTally{}
	rooms, err := c.src.Rooms()
	if cerr := reads.count(err); cerr != nil {
		return cerr
	}
	if err != nil {
		return reads.outcome()
	}
	listed := map[string]bool{}
	for _, r := range rooms {
		listed[r.ID] = true
	}
	ledger, err := k.Spaces().List(ctx)
	if err != nil {
		return err
	}
	slices.SortFunc(ledger, func(a, b bridge.Space) int { return strings.Compare(a.Key, b.Key) })
	var after string
	if _, err := k.State().Checkpoint(ctx, prunePass, "", &after); err != nil {
		return err
	}
	for _, sp := range ledger {
		if listed[sp.Key] || (after != "" && sp.Key <= after) {
			continue
		}
		if err := k.Spaces().Delete(ctx, sp.Space); err != nil {
			return err
		}
		if err := k.State().SetCheckpoint(ctx, prunePass, "", sp.Key); err != nil {
			return err
		}
		if k.SliceDone() && c.flaw != flawPruneIgnoresSliceDone {
			return nil
		}
	}
	return nil
}

// incrementalConnector is the fake connector with an incremental crawl.
type incrementalConnector struct{ *fakeConnector }

// CrawlChanges implements [bridge.IncrementalCrawler]. The fake source keeps
// no change log, so it reads every room that has a space again, writing
// what it finds and deleting nothing, one room per checkpoint, and returns
// when [bridge.Kit.SliceDone] says its slice is over; the next slice
// resumes after the checkpoint. It clears its checkpoint when it ends.
func (c incrementalConnector) CrawlChanges(ctx context.Context, k *bridge.Kit) error {
	reads := &readTally{}
	rooms, err := c.src.Rooms()
	if cerr := reads.count(err); cerr != nil {
		return cerr
	}
	if err != nil {
		return reads.outcome()
	}
	slices.SortFunc(rooms, func(a, b Room) int { return strings.Compare(a.ID, b.ID) })
	var after string
	if _, err := k.State().Checkpoint(ctx, changesPass, "", &after); err != nil {
		return err
	}
	for _, room := range rooms {
		if after != "" && room.ID <= after {
			continue
		}
		space, ok, err := k.Spaces().Get(ctx, room.ID)
		if err != nil {
			return err
		}
		if ok {
			if err := c.crawlRoom(ctx, k, space, room.ID, 0, reads); err != nil {
				return err
			}
		}
		if err := k.State().SetCheckpoint(ctx, changesPass, "", room.ID); err != nil {
			return err
		}
		if k.SliceDone() {
			return nil
		}
	}
	if err := k.State().ClearCheckpoints(ctx, changesPass); err != nil {
		return err
	}
	reads.markPartial(k)
	return nil
}

// readTally counts a pass's reads of the source and those that failed for a
// transient reason.
type readTally struct{ reads, failed int }

// count records one read that returned err. It returns err for a failure
// that ends the pass (revoked credentials, or anything unexpected), and nil
// for success, a transient failure, or a failure the caller handles.
func (r *readTally) count(err error) error {
	r.reads++
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrCredentialsRevoked):
		return &bridge.CredentialsError{Err: err}
	case errors.Is(err, ErrSourceUnavailable):
		r.failed++
		return nil
	case errors.Is(err, ErrPermissionsUnreadable), errors.Is(err, ErrListingUnreadable),
		errors.Is(err, ErrItemUnreadable):
		return nil
	default:
		return err
	}
}

// partial reports whether more than a tenth of the reads failed.
func (r *readTally) partial() bool { return r.failed*10 > r.reads }

// markPartial marks k's run partial when it was, so the host neither counts
// it as fresh nor sweeps after it, and reports whether it was.
func (r *readTally) markPartial(k *bridge.Kit) bool {
	if r.partial() {
		k.MarkPartial()
	}
	return r.partial()
}

// outcome is what a prune returns when it could not list the rooms: a
// snooze, to try again soon.
func (r *readTally) outcome() error {
	if !r.partial() {
		return nil
	}
	return &bridge.SnoozeError{
		Until: time.Now().Add(retryAfter),
		Err:   fmt.Errorf("%w: %d of %d reads failed", ErrSourceUnavailable, r.failed, r.reads),
	}
}

// audienceKind is who a room's space should let read.
type audienceKind int

const (
	audienceNobody audienceKind = iota
	audienceMembers
	audienceAccounts
)

// roomAccess is what an access pass learned of one listed room.
type roomAccess struct {
	room Room
	// failed: its permissions could not be read for a transient reason, so
	// the pass leaves its space alone.
	failed bool
	// keepCurrent: removals are skipped for it (flawTrustMembers only).
	keepCurrent bool
	audience    audienceKind
	members     []string
}

// accessPlan is what an access pass read from the source.
type accessPlan struct {
	rooms    []roomAccess
	listed   map[string]bool
	accounts []string
	// accountsRead: accounts were read, so role holders can be changed.
	accountsRead bool
	reads        *readTally
	// unread: some room's permissions could not be read.
	unread bool
}

// plan reads the source's rooms, their permissions and its accounts.
func (c *fakeConnector) plan(ctx context.Context, k *bridge.Kit) (*accessPlan, error) {
	p := &accessPlan{listed: map[string]bool{}, reads: &readTally{}}
	rooms, err := c.src.Rooms()
	if cerr := p.reads.count(err); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		// Without the list of rooms nothing is known: change nothing.
		return nil, &bridge.SnoozeError{Until: time.Now().Add(retryAfter), Err: err}
	}
	mode := k.Config().AccessMode
	needAccounts := mode == bridge.AccessModeOrg
	for _, room := range rooms {
		p.listed[room.ID] = true
		ra := roomAccess{room: room}
		perms, err := c.src.Permissions(room.ID)
		if cerr := p.reads.count(err); cerr != nil {
			return nil, cerr
		}
		switch {
		case errors.Is(err, ErrPermissionsUnreadable) && c.flaw == flawTrustMembers:
			joined, err := c.src.Members(room.ID)
			if cerr := p.reads.count(err); cerr != nil {
				return nil, cerr
			}
			ra.audience, ra.members, ra.keepCurrent = audienceMembers, joined, true
			ra.failed = err != nil
		case errors.Is(err, ErrPermissionsUnreadable):
			ra.audience = audienceNobody
		case err != nil:
			ra.failed = true
		case perms.OrgWide:
			ra.audience = audienceAccounts
		default:
			ra.audience, ra.members = audienceMembers, perms.Members
		}
		switch mode {
		case bridge.AccessModeAdmins:
			ra.audience, ra.members = audienceNobody, nil
		case bridge.AccessModeOrg:
			ra.audience, ra.members = audienceAccounts, nil
		}
		if !ra.failed && ra.audience == audienceAccounts {
			needAccounts = true
		}
		p.unread = p.unread || err != nil
		p.rooms = append(p.rooms, ra)
	}
	if needAccounts {
		accounts, err := c.src.Accounts()
		if cerr := p.reads.count(err); cerr != nil {
			return nil, cerr
		}
		p.accounts, p.accountsRead = accounts, err == nil
	}
	return p, nil
}

// applyAccess reads the source's permissions and applies them to the
// connection's spaces: every removal first, then, unless the pass lost too
// many reads, every addition.
func (c *fakeConnector) applyAccess(ctx context.Context, k *bridge.Kit) (*accessPlan, error) {
	return c.applyAccessTo(ctx, k, false)
}

// applyAccessTo is applyAccess, limited to rooms that have a space when
// existingOnly (flawContentFirst's access sync: new rooms wait for the crawl).
func (c *fakeConnector) applyAccessTo(
	ctx context.Context, k *bridge.Kit, existingOnly bool,
) (*accessPlan, error) {
	p, err := c.plan(ctx, k)
	if err != nil {
		return nil, err
	}
	a := &applier{c: c, k: k, p: p, existingOnly: existingOnly}
	if err := a.load(ctx); err != nil {
		return nil, err
	}
	if c.flaw == flawWidenFirst {
		if err := a.additions(ctx); err != nil {
			return nil, err
		}
		return p, a.removals(ctx)
	}
	if err := a.removals(ctx); err != nil {
		return nil, err
	}
	if p.reads.partial() {
		return p, nil
	}
	return p, a.additions(ctx)
}

// applier applies one access plan.
type applier struct {
	c *fakeConnector
	k *bridge.Kit
	p *accessPlan
	// existingOnly skips rooms that have no space yet.
	existingOnly bool
	// spaces are the connection's active spaces, by key.
	spaces map[string]bridge.Space
	// role is the id of the accounts role, if it was ever created, and
	// holders who holds it now.
	role    string
	holders []syntax.DID
}

func (a *applier) load(ctx context.Context) error {
	ledger, err := a.k.Spaces().List(ctx)
	if err != nil {
		return err
	}
	a.spaces = map[string]bridge.Space{}
	for _, sp := range ledger {
		if sp.State == bridge.SpaceStateActive {
			a.spaces[sp.Key] = sp
		}
	}
	if _, err := a.k.State().Get(ctx, roleKey, &a.role); err != nil {
		return err
	}
	if a.role == "" {
		return nil
	}
	a.holders, err = a.k.Roles().Holders(ctx, a.role)
	return err
}

// removals narrows: it revokes what the source no longer grants.
func (a *applier) removals(ctx context.Context) error {
	k := a.k
	for key, sp := range a.spaces {
		if a.p.listed[key] {
			continue
		}
		// A room missing from the listing loses its readers now; only a
		// prune deletes its space.
		if err := a.revokeAll(ctx, sp); err != nil {
			return err
		}
	}
	for _, ra := range a.p.rooms {
		sp, ok := a.spaces[ra.room.ID]
		if ra.failed || !ok {
			continue
		}
		switch {
		case ra.audience == audienceNobody:
			if err := a.revokeAll(ctx, sp); err != nil {
				return err
			}
		case (ra.audience == audienceAccounts) != (sp.PolicyKind == spaces.PolicyAtgrp) &&
			a.p.reads.partial() && a.c.flaw != flawMoveWhenPartial:
			// A partial pass makes no space: it only revokes everyone, and
			// leaves the move across to the next whole pass.
			if err := a.revokeAll(ctx, sp); err != nil {
				return err
			}
		case (ra.audience == audienceAccounts) != (sp.PolicyKind == spaces.PolicyAtgrp):
			// The kit cannot move a space between a group policy and another
			// kind: the narrowest way across is to delete it. The additions
			// create it afresh, and the next crawl refills it.
			if err := k.Spaces().Delete(ctx, sp.Space); err != nil {
				return err
			}
			delete(a.spaces, ra.room.ID)
		case ra.audience == audienceMembers && sp.PolicyKind == spaces.PolicyMemberSpace &&
			!ra.keepCurrent:
			want, _, err := a.resolve(ctx, ra.members)
			if err != nil {
				return err
			}
			listed, err := k.Members(sp.Space).List(ctx)
			if err != nil {
				return err
			}
			var gone []syntax.DID
			for _, did := range listed {
				if !slices.ContainsFunc(
					want,
					func(m bridge.Member) bool { return m.DID() == did },
				) {
					gone = append(gone, did)
				}
			}
			if len(gone) > 0 {
				if err := k.Members(sp.Space).RemoveDIDs(ctx, gone); err != nil {
					return err
				}
			}
		}
	}
	if a.role == "" || !a.p.accountsRead {
		return nil
	}
	want, _, err := a.resolve(ctx, a.p.accounts)
	if err != nil {
		return err
	}
	if !a.roleUsed() {
		want = nil
	}
	var kept []syntax.DID
	for _, did := range a.holders {
		if slices.ContainsFunc(want, func(m bridge.Member) bool { return m.DID() == did }) {
			kept = append(kept, did)
			continue
		}
		if err := k.Roles().Unassign(ctx, did, a.role); err != nil {
			return err
		}
	}
	a.holders = kept
	return nil
}

// revokeAll makes sp readable by nobody, keeping its policy kind.
func (a *applier) revokeAll(ctx context.Context, sp bridge.Space) error {
	k := a.k
	switch sp.PolicyKind {
	case spaces.PolicyAtgrp:
		return k.Spaces().SetPolicy(ctx, sp.Space, spaces.Policy{Type: spaces.PolicyAtgrp})
	case spaces.PolicyMemberSpace:
		listed, err := k.Members(sp.Space).List(ctx)
		if err != nil || len(listed) == 0 {
			return err
		}
		return k.Members(sp.Space).RemoveDIDs(ctx, listed)
	default:
		return nil
	}
}

// roleUsed reports whether any room is readable through the accounts role.
func (a *applier) roleUsed() bool {
	return slices.ContainsFunc(a.p.rooms, func(ra roomAccess) bool {
		return !ra.failed && ra.audience == audienceAccounts
	})
}

// additions widens: it creates the spaces of new rooms and grants what the
// source grants.
func (a *applier) additions(ctx context.Context) error {
	k := a.k
	if a.roleUsed() {
		id, err := k.Roles().Ensure(ctx, accountsRole)
		if err != nil {
			return err
		}
		if id != a.role {
			a.role = id
			if err := k.State().Set(ctx, roleKey, id); err != nil {
				return err
			}
		}
	}
	for _, ra := range a.p.rooms {
		if _, ok := a.spaces[ra.room.ID]; ra.failed || (a.existingOnly && !ok) {
			continue
		}
		policy := spaces.Policy{Type: spaces.PolicyPersonalSpace}
		switch {
		case ra.audience == audienceMembers:
			policy = spaces.Policy{Type: spaces.PolicyMemberSpace}
		case ra.audience == audienceAccounts:
			policy = spaces.Policy{
				Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: a.role, Read: true}},
			}
		case a.spaces[ra.room.ID].PolicyKind == spaces.PolicyAtgrp:
			policy = spaces.Policy{Type: spaces.PolicyAtgrp}
		}
		space, err := k.Spaces().Create(ctx, RoomType, ra.room.ID, policy, bridge.SpaceInfo{
			Name: ra.room.Name, URL: "https://fake.test/rooms/" + ra.room.ID,
		})
		if err != nil {
			return err
		}
		if ra.audience == audienceMembers {
			if err := a.grantMembers(ctx, space, ra); err != nil {
				return err
			}
		}
	}
	if a.role == "" || !a.roleUsed() || !a.p.accountsRead {
		return nil
	}
	want, unresolved, err := a.resolve(ctx, a.p.accounts)
	if err != nil {
		return err
	}
	if err := a.watch(ctx, unresolved, accountsRole); err != nil {
		return err
	}
	for _, m := range want {
		if slices.Contains(a.holders, m.DID()) {
			continue
		}
		if err := k.Roles().Assign(ctx, m, a.role); err != nil {
			return err
		}
		a.holders = append(a.holders, m.DID())
	}
	return nil
}

// grantMembers puts the room's members who are not listed yet on the
// space's member list, and watches those who do not resolve.
func (a *applier) grantMembers(
	ctx context.Context, space habitat_syntax.SpaceURI, ra roomAccess,
) error {
	k := a.k
	want, unresolved, err := a.resolve(ctx, ra.members)
	if err != nil {
		return err
	}
	if err := a.watch(ctx, unresolved, ra.room.ID); err != nil {
		return err
	}
	listed, err := k.Members(space).List(ctx)
	if err != nil {
		return err
	}
	var missing []bridge.Member
	for _, m := range want {
		if !slices.Contains(listed, m.DID()) {
			missing = append(missing, m)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return k.Members(space).Put(ctx, missing)
}

// resolve maps emails to the group's members, and returns the principals of
// those that are not members. An email that does not normalize names
// nobody and cannot be watched: it is skipped, in neither list.
func (a *applier) resolve(
	ctx context.Context, emails []string,
) ([]bridge.Member, []bridge.Principal, error) {
	var members []bridge.Member
	var unresolved []bridge.Principal
	for _, e := range emails {
		p := bridge.Principal{Kind: bridge.PrincipalEmail, Value: e}
		if _, err := bridge.NormalizePrincipal(p); err != nil {
			continue
		}
		m, ok, err := a.k.Identity().Resolve(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			members = append(members, m)
		} else {
			unresolved = append(unresolved, p)
		}
	}
	return members, unresolved, nil
}

// watch asks to hear when each principal changes, under tag.
func (a *applier) watch(ctx context.Context, principals []bridge.Principal, tag string) error {
	for _, p := range principals {
		if err := a.k.Identity().Watch(ctx, p, tag); err != nil {
			return err
		}
	}
	return nil
}

// crawlRoom writes a room's items into its space. A listing that fails is an
// outage: the room's items are kept. An item that cannot be read is recorded
// as a failure, and its old records kept.
func (c *fakeConnector) crawlRoom(
	ctx context.Context, k *bridge.Kit, space habitat_syntax.SpaceURI, room string, gen int64,
	reads *readTally,
) error {
	ids, err := c.src.Items(room)
	if cerr := reads.count(err); cerr != nil {
		return cerr
	}
	if err != nil {
		return k.Items().TouchScope(ctx, room)
	}
	for _, id := range ids {
		it, err := c.src.ReadItem(id)
		if cerr := reads.count(err); cerr != nil {
			return cerr
		}
		if err != nil {
			// Fail keeps its old records in the open generation.
			k.Fail(bridge.Failure{ExternalID: id, Reason: err.Error()})
			continue
		}
		_, err = k.Records(space).PutDocument(ctx, id, habitat_api.NetworkHabitatBridgeDocument{
			Title: it.ID, Text: it.Text, CreatedAt: createdAt,
		}, bridge.Origin{URL: "https://fake.test/items/" + it.ID})
		if err != nil {
			return err
		}
	}
	return nil
}

// crawlNewRoomsFirst is flawContentFirst: it writes the items of every room
// that has no space yet into a new space nobody is listed on, before access
// is applied.
func (c *fakeConnector) crawlNewRoomsFirst(ctx context.Context, k *bridge.Kit, gen int64) error {
	rooms, err := c.src.Rooms()
	if err != nil {
		return err
	}
	for _, room := range rooms {
		if _, ok, err := k.Spaces().Get(ctx, room.ID); err != nil || ok {
			if err != nil {
				return err
			}
			continue
		}
		space, err := k.Spaces().Create(ctx, RoomType, room.ID,
			spaces.Policy{Type: spaces.PolicyMemberSpace}, bridge.SpaceInfo{Name: room.Name})
		if err != nil {
			return err
		}
		if err := c.crawlRoom(ctx, k, space, room.ID, gen, &readTally{}); err != nil {
			return err
		}
	}
	return nil
}
