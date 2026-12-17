package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func init() {
	goose.AddMigrationContext(
		upRewriteRelationRecords,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// legacyRoleGrants is what each relationship role granted before relation
// records listed their access. Each role grants what the one below it does.
var legacyRoleGrants = map[string][]habitat_syntax.Access{
	"reader":  habitat_syntax.AllAccess[:1],
	"writer":  habitat_syntax.AllAccess[:4],
	"manager": habitat_syntax.AllAccess[:5],
	"owner":   habitat_syntax.AllAccess,
}

// legacyRoleCheck is the access that selects a role's holders on a subject
// space: the one only that role and those above it held.
var legacyRoleCheck = map[string]habitat_syntax.Access{
	"reader":  habitat_syntax.AccessRead,
	"writer":  habitat_syntax.AccessCreate,
	"manager": habitat_syntax.AccessManageUpdate,
	"owner":   habitat_syntax.AccessManageDelete,
}

// upRewriteRelationRecords rewrites the relation records that name a role
// into the shape that lists access: {relation} becomes {access}, and
// {subjectRole, relation} becomes {subjectAccess, access}. Each is written at
// the key relationspace gives it, and the old record deleted if that key is
// another. Records that already list access are left alone, so running it
// again changes nothing. The access granted is the same before and after, so
// the rebuilt grant rows are too. Its down does nothing: roles can't state
// every access list.
func upRewriteRelationRecords(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	return rewriteRelationRecords(ctx, mc)
}

// relationKey names where a relation record belongs: one record per key.
type relationKey struct {
	space      habitat_syntax.SpaceURI
	collection syntax.NSID
	rkey       syntax.RecordKey
}

// relationGroup is the records found for one key.
type relationGroup struct {
	subject       string
	subjectAccess habitat_syntax.Access
	access        []habitat_syntax.Access
	createdAt     string
	legacy        bool
	rkeys         []string
}

func rewriteRelationRecords(ctx context.Context, mc PearMigrationContext) error {
	if mc.Spaces == nil {
		return nil
	}
	var rows []legacyRecordRow
	if err := mc.DB.WithContext(ctx).Table("space_records").
		Select("space_owner", "space_type", "space_skey", "repo", "collection", "rkey",
			"value_json").
		Where("collection IN ?", []syntax.NSID{
			habitat_syntax.UserRelationCollection, habitat_syntax.SpaceRelationCollection,
		}).
		// Relations elsewhere than the authority's repo grant nothing.
		Where("repo = space_owner").
		Order("space_owner, space_type, space_skey, collection, rkey").
		Find(&rows).Error; err != nil {
		return fmt.Errorf("list relation records: %w", err)
	}
	groups := map[relationKey]*relationGroup{}
	var order []relationKey
	for _, row := range rows {
		key, found, ok := readRelation(row)
		if !ok {
			continue // not a relation in either shape: it grants nothing
		}
		group, seen := groups[key]
		if !seen {
			groups[key] = &found
			order = append(order, key)
			continue
		}
		// Two records for one key granted the union of their access.
		for _, a := range found.access {
			if !slices.Contains(group.access, a) {
				group.access = append(group.access, a)
			}
		}
		group.legacy = group.legacy || found.legacy
		group.rkeys = append(group.rkeys, found.rkeys...)
		if group.createdAt == "" || (found.createdAt != "" && found.createdAt < group.createdAt) {
			group.createdAt = found.createdAt
		}
	}
	rewritten := 0
	for _, key := range order {
		group := groups[key]
		if !group.legacy {
			continue
		}
		if err := writeRelation(ctx, mc.Spaces, key, group); err != nil {
			return err
		}
		rewritten++
	}
	slog.InfoContext(ctx, "rewrote relation records", "relations", rewritten)
	// pear's projector starts listening only after the migrations, so the
	// access tables are rebuilt here, now that every relation lists access.
	if rewritten == 0 || mc.Access == nil {
		return nil
	}
	return mc.Access.ProjectAll(ctx, mc.DB)
}

// readRelation reads a relation record in either shape and returns the key
// it belongs at, or false when it is neither.
func readRelation(row legacyRecordRow) (relationKey, relationGroup, bool) {
	var value map[string]any
	if err := json.Unmarshal(row.ValueJSON, &value); err != nil {
		return relationKey{}, relationGroup{}, false
	}
	collection := syntax.NSID(row.Collection)
	subject, _ := value["subject"].(string)
	createdAt, _ := value["createdAt"].(string)
	group := relationGroup{subject: subject, createdAt: createdAt, rkeys: []string{row.Rkey}}

	if grant, ok := relationspace.ParseRelation(collection, value); ok {
		group.access = slices.Clone(grant.Access)
		if collection == habitat_syntax.SpaceRelationCollection {
			// ParseRelation has checked it names an access.
			s, _ := value["subjectAccess"].(string)
			group.subjectAccess = habitat_syntax.Access(s)
		}
	} else {
		role, _ := value["relation"].(string)
		access, ok := legacyRoleGrants[role]
		if !ok {
			return relationKey{}, relationGroup{}, false
		}
		group.access = slices.Clone(access)
		group.legacy = true
		if collection == habitat_syntax.SpaceRelationCollection {
			subjectRole, _ := value["subjectRole"].(string)
			if group.subjectAccess, ok = legacyRoleCheck[subjectRole]; !ok {
				return relationKey{}, relationGroup{}, false
			}
		}
	}

	key := relationKey{space: row.space(), collection: collection}
	switch collection {
	case habitat_syntax.UserRelationCollection:
		did, err := syntax.ParseDID(subject)
		if err != nil {
			return relationKey{}, relationGroup{}, false
		}
		key.rkey = relationspace.UserRelationRkey(did)
	case habitat_syntax.SpaceRelationCollection:
		space, err := habitat_syntax.ParseSpaceURI(subject)
		if err != nil {
			return relationKey{}, relationGroup{}, false
		}
		key.rkey = relationspace.SpaceRelationRkey(space, group.subjectAccess)
	}
	return key, group, true
}

// writeRelation writes group's relation at key in the shape that lists
// access, and deletes the records it replaces.
func writeRelation(
	ctx context.Context,
	store *spaces.Store,
	key relationKey,
	group *relationGroup,
) error {
	access := make([]string, 0, len(group.access))
	for _, a := range habitat_syntax.AllAccess {
		if slices.Contains(group.access, a) {
			access = append(access, string(a))
		}
	}
	createdAt := group.createdAt
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339)
	}
	var record any = habitat.NetworkHabitatRelationshipUserRelation{
		Subject: group.subject, Access: access, CreatedAt: createdAt,
	}
	if key.collection == habitat_syntax.SpaceRelationCollection {
		record = habitat.NetworkHabitatRelationshipSpaceRelation{
			Subject:       group.subject,
			SubjectAccess: string(group.subjectAccess),
			Access:        access,
			CreatedAt:     createdAt,
		}
	}
	value, err := spaces.MarshalRecord(record)
	if err != nil {
		return fmt.Errorf("marshal %s in %s: %w", key.collection, key.space, err)
	}
	authority := key.space.SpaceAuthority()
	if _, _, err := store.PutRecord(ctx, key.space, authority, key.collection, key.rkey,
		value); err != nil {
		return fmt.Errorf("write %s/%s in %s: %w", key.collection, key.rkey, key.space, err)
	}
	for _, rkey := range group.rkeys {
		if rkey == key.rkey.String() {
			continue
		}
		if err := store.DeleteRecord(ctx, key.space, authority, key.collection, rkey); err != nil {
			return fmt.Errorf("delete %s/%s in %s: %w", key.collection, rkey, key.space, err)
		}
	}
	return nil
}
