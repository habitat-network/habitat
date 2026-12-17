package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func init() {
	goose.AddMigrationContext(
		upCompleteMemberLists,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// OpenLegacyFGA opens the tables OpenFGA kept pear's relationship tuples in,
// before pear stopped using it: pear's own database on Postgres, or the
// "<path>.fga.db" file beside a SQLite database. It returns nil, and no error,
// when there is no such file. The caller closes a SQLite handle it returns.
func OpenLegacyFGA(dsn string, main *gorm.DB) (*gorm.DB, error) {
	if db.ParseDialect(dsn) != db.Sqlite {
		return main, nil
	}
	path := strings.TrimPrefix(dsn, "sqlite://") + ".fga.db"
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat legacy fga store %q: %w", path, err)
	}
	legacy, err := db.New("sqlite://" + path)
	if err != nil {
		return nil, fmt.Errorf("open legacy fga store %q: %w", path, err)
	}
	return legacy, nil
}

// upCompleteMemberLists adds to each memberspace's member list the members
// OpenFGA held a role for but the list lacks. pear used to fill the lists from
// OpenFGA on every migrate; now that OpenFGA is gone, this does it one last
// time. Its down does nothing: the members it adds are ordinary entries.
func upCompleteMemberLists(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	return completeMemberLists(ctx, mc)
}

// legacyMemberRelations are the OpenFGA space relations a member list entry
// stands for, each granting the ones before it: can_read ⊂ can_write ⊂
// can_manage_members ⊂ owner.
var legacyMemberRelations = map[string]memberspace.Member{
	"can_read":           {Read: true},
	"can_write":          {Read: true, Write: true},
	"can_manage_members": {Read: true, Write: true},
	"owner":              {Read: true, Write: true},
}

func completeMemberLists(ctx context.Context, mc PearMigrationContext) error {
	if mc.LegacyFGA == nil {
		return nil
	}
	held, err := legacyMembers(ctx, mc.LegacyFGA)
	if err != nil {
		return err
	}
	if len(held) == 0 {
		return nil
	}
	var rows []struct {
		Owner  syntax.DID
		Type   syntax.NSID
		Skey   habitat_syntax.SpaceKey
		Policy []byte
	}
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Select("owner, type, skey, policy").Find(&rows).Error; err != nil {
		return fmt.Errorf("list spaces: %w", err)
	}
	members := memberspace.NewStore(mc.DB, nil)
	added := false
	for _, row := range rows {
		policy, err := spaces.ParsePolicy(row.Policy)
		if err != nil || policy.Type != spaces.PolicyMemberSpace {
			continue
		}
		uri := habitat_syntax.ConstructSpaceURI(row.Owner, row.Type, row.Skey)
		for did, member := range held[url.QueryEscape(uri.Legacy().String())] {
			if did == row.Owner {
				continue // the authority needs no entry
			}
			if err := members.AddMemberIfMissing(ctx, uri, did, member); err != nil {
				return fmt.Errorf("add %s to %s: %w", did, uri, err)
			}
			added = true
		}
	}
	// The store above announces to no one, so the access tables, last filled
	// by the backfill_space_grants migration, are rebuilt to take the entries.
	if !added || mc.Access == nil {
		return nil
	}
	return mc.Access.ProjectAll(ctx, mc.DB)
}

// legacyMembers reads, from OpenFGA's tables in legacy, the DIDs holding each
// space relation directly, keyed by the space's FGA object id and then DID.
func legacyMembers(
	ctx context.Context,
	legacy *gorm.DB,
) (map[string]map[syntax.DID]memberspace.Member, error) {
	legacy = legacy.WithContext(ctx)
	if !legacy.Migrator().HasTable("tuple") {
		return nil, nil
	}
	// OpenFGA's Postgres tables keep the user whole ("user:<did>"); its SQLite
	// tables split it into type, id and relation.
	user := "_user"
	direct := "user_type = 'user' AND _user LIKE 'user:%'"
	if db.DialectOf(legacy) == db.Sqlite {
		user = "'user:' || user_object_id"
		direct = "user_type = 'user' AND user_object_type = 'user' AND user_relation = ''"
	}
	relations := make([]string, 0, len(legacyMemberRelations))
	for r := range legacyMemberRelations {
		relations = append(relations, r)
	}
	var tuples []struct{ ObjectID, Relation, User string }
	if err := legacy.Table("tuple").
		Select("object_id, relation, "+user+" AS user").
		Where("store IN (?)", legacy.Table("store").Select("id").Where("name = ?", "habitat")).
		Where("object_type = ?", "space").
		Where("relation IN ?", relations).
		Where(direct).
		Find(&tuples).Error; err != nil {
		return nil, fmt.Errorf("read legacy fga tuples: %w", err)
	}
	held := map[string]map[syntax.DID]memberspace.Member{}
	for _, t := range tuples {
		raw, err := url.QueryUnescape(strings.TrimPrefix(t.User, "user:"))
		if err != nil {
			continue
		}
		did, err := syntax.ParseDID(raw)
		if err != nil {
			continue
		}
		if held[t.ObjectID] == nil {
			held[t.ObjectID] = map[syntax.DID]memberspace.Member{}
		}
		m, grant := held[t.ObjectID][did], legacyMemberRelations[t.Relation]
		held[t.ObjectID][did] = memberspace.Member{
			Read:  m.Read || grant.Read,
			Write: m.Write || grant.Write,
		}
	}
	return held, nil
}
