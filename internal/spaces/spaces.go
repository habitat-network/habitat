package spaces

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/datatypes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// space is a space hosted here.
type space struct {
	Owner syntax.DID              `gorm:"primaryKey"`
	Type  syntax.NSID             `gorm:"primaryKey"`
	Skey  habitat_syntax.SpaceKey `gorm:"primaryKey"`
	// Rev is the space's own revision (TID), advanced to a fresh TID on every
	// write to any of its repos. Syncers use it to detect missed
	// notifications and to catch up via listRepos's since.
	Rev syntax.TID
	// Policy is the JSON-encoded space policy. Every space has one.
	Policy    datatypes.JSON
	CreatedAt time.Time
}

// spaceWhere scopes a query on the spaces table, or on the deleted spaces
// one, to uri's row. Both are keyed by the parts of the space URI.
func spaceWhere(uri habitat_syntax.SpaceString) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where(
			"owner = ? AND type = ? AND skey = ?",
			uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey(),
		)
	}
}

// deletedSpace is a deleted space's tombstone. It outlives the space so that
// authorizeSpaceSync keeps answering SpaceDeleted to syncers that missed the
// notifySpaceDeleted, and so pending notifySpaceDeleted retries can tell a
// space that is still deleted from one recreated since. Recreating the space
// removes it.
type deletedSpace struct {
	Owner     syntax.DID              `gorm:"primaryKey"`
	Type      syntax.NSID             `gorm:"primaryKey"`
	Skey      habitat_syntax.SpaceKey `gorm:"primaryKey"`
	DeletedAt time.Time
}

// CreateSpace creates a space governed by policy, which every space must
// have. A policy that doesn't validate returns ErrInvalidPolicy, and a
// group policy, which must be published as well, ErrUnsupportedPolicy.
func (s *Store) CreateSpace(
	ctx context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy Policy,
) (_ habitat_syntax.SpaceURI, err error) {
	ctx, span := tracer.Start(ctx, "spaces.CreateSpace", trace.WithAttributes(
		attribute.String("habitat.space.owner", authority.String()),
		attribute.String("habitat.space.type", spaceType.String()),
	))
	defer func() { telemetry.End(span, err) }()
	rawPolicy, err := encodeSpacePolicy(policy)
	if err != nil {
		return "", err
	}
	if skey == "" {
		// TODO: should this / does this need to be a TID?
		skey = habitat_syntax.NewSkey(s.clock.Next())
	}

	uri := habitat_syntax.ConstructSpaceURI(authority, spaceType, skey)
	span.SetAttributes(telemetry.Space(uri))
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&space{
			Owner:  authority,
			Type:   spaceType,
			Skey:   skey,
			Policy: rawPolicy,
		}).Error; err != nil {
			return err
		}
		// Recreating a deleted space makes it a new space: it no longer
		// answers SpaceDeleted, and pending deletion notices for the old one
		// stop rather than purge syncers' copies of this one. Its deletion
		// leaves the event log with it.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Where("kind = ?", eventSpaceDeleted).
			Delete(&spaceEvent{}).Error; err != nil {
			return err
		}
		if err := tx.
			Scopes(spaceWhere(uri)).
			Delete(&deletedSpace{}).Error; err != nil {
			return err
		}
		// Writes that came before the space was created here were held as
		// a remote space's, with no space revision: give them one.
		if err := s.sequenceWriters(tx, uri); err != nil {
			return err
		}
		return s.dispatch.SpaceCreated.Emit(ctx, tx, spaceevents.SpaceCreated{Space: uri})
	})
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return "", ErrSpaceAlreadyExists
	} else if err != nil {
		return "", err
	}

	return uri, nil
}

// ListSpaces returns the URIs of the spaces `member` holds a permissioned
// repo in — the spaces it has written at least one record to — most
// recently written first. A space `member` owns but has never written to is
// not listed, and neither is one whose records it has since deleted.
func (s *Store) ListSpaces(
	ctx context.Context,
	member syntax.DID,
	filterOwner *syntax.DID,
	filterType *syntax.NSID,
) ([]habitat_syntax.SpaceURI, error) {
	// The writer set is the whole answer: spaceRepo holds one row per repo a
	// member has written into a space, keyed by the space URI, so the URIs are
	// read straight out of it. The spaces table is not consulted, which means a
	// space nobody has written to is not listed at all.
	//
	// An emptied repo keeps its row, so it stays in the writer set and answers
	// sync with the empty commit, but an empty repo and a nonexistent one are
	// equivalent (0016, "Repo lifecycle"): a member holds a repo in a space
	// only while it has records there. A remote writer's records live on the
	// repo's own host, so it is listed as written.
	query := s.db.WithContext(ctx).
		Model(&spaceRepo{}).
		Where("repo = ?", member).
		Where(remoteWriter("space_repos") + ` OR EXISTS (
			SELECT 1 FROM space_records r
			WHERE r.space_owner = space_repos.space_owner
				AND r.space_type = space_repos.space_type
				AND r.space_skey = space_repos.space_skey
				AND r.repo = space_repos.repo
		)`)
	if filterOwner != nil || filterType != nil {
		if filterOwner != nil {
			query = query.Where("space_owner = ?", *filterOwner)
		}
		if filterType != nil {
			query = query.Where("space_type = ?", *filterType)
		}
	}

	var rows []spaceRepo
	if err := query.Order("updated_at DESC").
		Select("space_owner", "space_type", "space_skey").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list written spaces: %w", err)
	}
	uris := make([]habitat_syntax.SpaceURI, len(rows))
	for i, row := range rows {
		uris[i] = row.SpaceRef.URI()
	}
	return uris, nil
}

// AllSpaces returns every space stored here, written to or not, in no
// particular order. It is for rebuilding state derived from all of them.
func (s *Store) AllSpaces(ctx context.Context) ([]habitat_syntax.SpaceURI, error) {
	var rows []space
	if err := s.db.WithContext(ctx).Select("owner", "type", "skey").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list spaces: %w", err)
	}
	uris := make([]habitat_syntax.SpaceURI, len(rows))
	for i, row := range rows {
		uris[i] = habitat_syntax.ConstructSpaceURI(row.Owner, row.Type, row.Skey)
	}
	return uris, nil
}

// CheckSpaceExists implements [Store].
func (s *Store) CheckSpaceExists(
	ctx context.Context,
	uri habitat_syntax.SpaceString,
) (bool, error) {
	var sp space
	err := s.db.WithContext(ctx).
		Scopes(spaceWhere(uri)).
		First(&sp).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return true, nil
}

// spaceHostedElsewhere reports whether a space this store has no row for is
// one whose authority is another host, so that repos in it can be kept and
// read here. A space whose authority is hosted here must exist: it is
// ErrSpaceNotFound otherwise.
func (s *Store) spaceHostedElsewhere(
	ctx context.Context,
	uri habitat_syntax.SpaceString,
) (bool, error) {
	if _, err := s.local.LookupDID(ctx, uri.SpaceAuthority()); err == nil {
		return false, ErrSpaceNotFound
	} else if !errors.Is(err, identity.ErrDIDNotFound) {
		return false, fmt.Errorf("look up space authority: %w", err)
	}
	return true, nil
}

// SpaceRev returns the space's current revision, or ErrSpaceNotFound.
func (s *Store) SpaceRev(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) (syntax.TID, error) {
	var sp space
	err := s.db.WithContext(ctx).
		Scopes(spaceWhere(uri)).
		First(&sp).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", ErrSpaceNotFound
	} else if err != nil {
		return "", fmt.Errorf("get space rev: %w", err)
	}
	return sp.Rev, nil
}

// IsSpaceDeleted reports whether the space was deleted and hasn't been
// recreated since. A space that never existed is not deleted.
func (s *Store) IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error) {
	var count int64
	err := s.db.WithContext(ctx).
		Model(&deletedSpace{}).
		Scopes(spaceWhere(uri)).
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("check space deleted: %w", err)
	}
	return count > 0, nil
}

// advanceSpaceRev moves the space's revision to a fresh TID inside tx and
// returns the previous and new revisions. The space row is locked for the
// update so concurrent writes to different repos in the space are sequenced:
// each sees the revision the one before it produced as its previous revision.
func (s *Store) advanceSpaceRev(
	tx *gorm.DB,
	uri habitat_syntax.SpaceString,
) (syntax.TID, syntax.TID, error) {
	var sp space
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Scopes(spaceWhere(uri)).
		First(&sp).Error; err != nil {
		return "", "", fmt.Errorf("lock space: %w", err)
	}
	// Past the stored revision even when it was minted by an instance whose
	// clock runs ahead of this one's.
	cur := revAfter(s.clock, sp.Rev)
	if err := tx.Model(&space{}).
		Scopes(spaceWhere(uri)).
		Update("rev", cur).Error; err != nil {
		return "", "", fmt.Errorf("advance space rev: %w", err)
	}
	return sp.Rev, cur, nil
}

// sequenceWriters gives each writer in uri that has no space revision one,
// oldest first, advancing the space's revision for each. Such a writer was
// written while the space was held as one hosted elsewhere, which keeps no
// space revision; listWriters must report one for every writer.
func (s *Store) sequenceWriters(tx *gorm.DB, uri habitat_syntax.SpaceString) error {
	var repos []syntax.DID
	if err := tx.Model(&spaceRepo{}).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("space_rev = ? OR space_rev IS NULL", "").
		Order("updated_at ASC, repo ASC").
		Pluck("repo", &repos).Error; err != nil {
		return fmt.Errorf("list unsequenced writers: %w", err)
	}
	for _, repo := range repos {
		_, spaceRev, err := s.advanceSpaceRev(tx, uri)
		if err != nil {
			return err
		}
		if err := tx.Model(&spaceRepo{}).
			Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).
			Update("space_rev", spaceRev).Error; err != nil {
			return fmt.Errorf("sequence writer %s: %w", repo, err)
		}
	}
	return nil
}

// SequenceWriters gives a space revision to every writer of a space hosted
// here that has none: one written before its space was created here, before
// [Store.CreateSpace] sequenced such writers. It is safe to run again.
func (s *Store) SequenceWriters(ctx context.Context) error {
	var rows []spaceRepo
	if err := s.db.WithContext(ctx).Model(&spaceRepo{}).
		Distinct("space_owner", "space_type", "space_skey").
		Where("space_rev = ? OR space_rev IS NULL", "").
		Where(`EXISTS (
			SELECT 1 FROM spaces sp
			WHERE sp.owner = space_repos.space_owner
				AND sp.type = space_repos.space_type
				AND sp.skey = space_repos.space_skey)`).
		Find(&rows).Error; err != nil {
		return fmt.Errorf("list spaces with unsequenced writers: %w", err)
	}
	for _, row := range rows {
		uri := row.SpaceRef.URI()
		if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return s.sequenceWriters(tx, uri)
		}); err != nil {
			return fmt.Errorf("sequence writers of %s: %w", uri, err)
		}
	}
	return nil
}

func (s *Store) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) (err error) {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		return ErrReservedSpace
	}
	ctx, span := tracer.Start(ctx, "spaces.DeleteSpace", trace.WithAttributes(
		telemetry.Space(uri),
	))
	defer func() { telemetry.End(span, err) }()
	// everything after this point is idempotent — use a transaction
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Drop the records for this space, for good.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRecord{}).Error; err != nil {
			return err
		}
		// And their events: the space's deletion event, below, supersedes
		// them, and replaces the one of an earlier deletion.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceEvent{}).Error; err != nil {
			return err
		}
		// And the repos' logs: a space recreated at this URI starts new ones.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceOp{}).Error; err != nil {
			return err
		}
		// And the blob references those records held.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&blobRef{}).Error; err != nil {
			return err
		}

		// And the copies of external writers' records, with how far they were
		// fetched.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRemoteRecord{}).Error; err != nil {
			return err
		}
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRemoteSync{}).Error; err != nil {
			return err
		}

		// Drop the permissioned repos along with the records they cached a
		// hash of. They are the writer set listSpaces reads, so leaving them
		// behind would keep a deleted space on its writers' listings.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRepo{}).Error; err != nil {
			return err
		}
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRepoHead{}).Error; err != nil {
			return err
		}

		// Drop the space itself
		deleteSpace := tx.
			Scopes(spaceWhere(uri)).
			Delete(&space{})
		if deleteSpace.Error != nil {
			return deleteSpace.Error
		}
		if deleteSpace.RowsAffected == 0 {
			return ErrSpaceNotFound
		}

		if err := putEvent(tx, spaceEvent{
			SpaceRef: habitat_syntax.ToModel(uri),
			Kind:     eventSpaceDeleted,
			// Ordered among pending events like a write made now.
			Rev:  s.clock.Next(),
			Time: time.Now(),
		}); err != nil {
			return err
		}

		// Keep a tombstone so the space answers SpaceDeleted from now on.
		if err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "owner"}, {Name: "type"}, {Name: "skey"},
			},
			DoUpdates: clause.AssignmentColumns([]string{"deleted_at"}),
		}).Create(&deletedSpace{
			Owner:     uri.SpaceAuthority(),
			Type:      uri.SpaceType(),
			Skey:      uri.SpaceKey(),
			DeletedAt: time.Now(),
		}).Error; err != nil {
			return err
		}
		return s.dispatch.SpaceDeleted.Emit(ctx, tx, spaceevents.SpaceDeleted{Space: uri})
	})
	if err != nil {
		return err
	}
	return nil
}
