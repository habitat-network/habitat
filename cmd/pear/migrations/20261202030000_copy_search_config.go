package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const legacyMembersSpaceType = "community.opensocial.members"

func init() {
	goose.AddMigrationContext(
		upCopySearchConfig,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upCopySearchConfig copies each org's search config records from its legacy
// community.opensocial members space to its org.atgrp members space, where
// search config now lives. Orgs without an org.atgrp members space, and
// records already copied, are skipped, so this is safe to run again. The
// legacy records stay until the legacy spaces are removed, so its down does
// nothing.
func upCopySearchConfig(ctx context.Context, tx *sql.Tx) error {
	// As in upMigrateLegacyGroups: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	if mc.Spaces == nil {
		return nil
	}
	return copySearchConfig(ctx, mc)
}

func copySearchConfig(ctx context.Context, mc PearMigrationContext) error {
	var owners []string
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", legacyMembersSpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return fmt.Errorf("list legacy orgs: %w", err)
	}
	collection := syntax.NSID(searchconfig.Collection)
	for _, owner := range owners {
		org, err := syntax.ParseDID(owner)
		if err != nil {
			return fmt.Errorf("legacy org %q: %w", owner, err)
		}
		target := habitat_syntax.ConstructSpaceURI(
			org,
			habitat_syntax.AtgrpMembersSpaceType,
			"self",
		)
		exists, err := mc.Spaces.CheckSpaceExists(ctx, target)
		if err != nil {
			return fmt.Errorf("check %s: %w", target, err)
		}
		if !exists {
			continue
		}
		legacy := habitat_syntax.ConstructSpaceURI(org, legacyMembersSpaceType, "self")
		records, err := mc.Spaces.ListRecords(ctx, legacy, org, &collection)
		if err != nil {
			return fmt.Errorf("list search config in %s: %w", legacy, err)
		}
		for _, record := range records {
			_, err := mc.Spaces.GetRecord(ctx, target, org, collection, record.Rkey)
			if err == nil {
				continue
			}
			if !errors.Is(err, spaces.ErrRecordNotFound) {
				return fmt.Errorf("get search config %s in %s: %w", record.Rkey, target, err)
			}
			value, err := spaces.MarshalRecord(record.Value)
			if err != nil {
				return fmt.Errorf("marshal search config %s: %w", record.Rkey, err)
			}
			if _, _, err := mc.Spaces.PutRecord(
				ctx, target, org, collection, record.Rkey, value,
			); err != nil {
				return fmt.Errorf("copy search config %s to %s: %w", record.Rkey, target, err)
			}
		}
	}
	return nil
}
