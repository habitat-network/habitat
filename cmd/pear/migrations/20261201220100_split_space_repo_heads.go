package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/spacecommit"
)

func init() {
	goose.AddMigrationContext(upSplitSpaceRepoHeads, downSplitSpaceRepoHeads)
}

// upSplitSpaceRepoHeads splits space_repos into the writer set (space_repos,
// now always holding the 32-byte commit digest) and the cached LtHash of repos
// this host holds records for (space_repo_heads). A local row held the
// 2048-byte LtHash state: it is copied to a head and its hash becomes the
// digest. A remote row already held a digest and gets no head. The remote
// column is dropped by the next schema migration.
func upSplitSpaceRepoHeads(ctx context.Context, tx *sql.Tx) error {
	postgres, err := isPostgres(ctx, tx)
	if err != nil {
		return err
	}
	// Go migrations also run in tests that apply no schema migrations first.
	for _, table := range []string{"space_repos", "space_repo_heads"} {
		exists, err := tableExists(ctx, tx, table, postgres)
		if err != nil || !exists {
			return err
		}
	}
	type local struct {
		owner, typ, skey, repo string
		state                  []byte
	}
	rows, err := tx.QueryContext(ctx, `SELECT space_owner, space_type, space_skey, repo, hash
		FROM space_repos WHERE remote IS NOT TRUE AND deleted_at IS NULL`)
	if err != nil {
		return err
	}
	var locals []local
	for rows.Next() {
		var l local
		if err := rows.Scan(&l.owner, &l.typ, &l.skey, &l.repo, &l.state); err != nil {
			_ = rows.Close()
			return err
		}
		locals = append(locals, l)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	where := fmt.Sprintf(
		"space_owner = %s AND space_type = %s AND space_skey = %s AND repo = %s",
		bind(postgres, 1), bind(postgres, 2), bind(postgres, 3), bind(postgres, 4),
	)
	hashWhere := fmt.Sprintf(
		"space_owner = %s AND space_type = %s AND space_skey = %s AND repo = %s",
		bind(postgres, 2), bind(postgres, 3), bind(postgres, 4), bind(postgres, 5),
	)
	for _, l := range locals {
		key := []any{l.owner, l.typ, l.skey, l.repo}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_repo_heads
			(space_owner, space_type, space_skey, repo, hash, rev, updated_at)
			SELECT space_owner, space_type, space_skey, repo, hash, rev, updated_at
			FROM space_repos WHERE `+where+` ON CONFLICT DO NOTHING`, key...); err != nil {
			return err
		}
		h := spacecommit.Load(l.state)
		if _, err := tx.ExecContext(ctx,
			"UPDATE space_repos SET hash = "+bind(postgres, 1)+" WHERE "+hashWhere,
			append([]any{h.Sum()}, key...)...); err != nil {
			return err
		}
	}
	return nil
}

// downSplitSpaceRepoHeads restores the combined table: a row with a head gets
// the head's LtHash state back, and one without is marked remote. The remote
// column was re-added, empty, by the schema migration's down.
func downSplitSpaceRepoHeads(ctx context.Context, tx *sql.Tx) error {
	postgres, err := isPostgres(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range []string{"space_repos", "space_repo_heads"} {
		exists, err := tableExists(ctx, tx, table, postgres)
		if err != nil || !exists {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_repos SET remote = true WHERE NOT EXISTS (
		SELECT 1 FROM space_repo_heads h
		WHERE h.space_owner = space_repos.space_owner AND h.space_type = space_repos.space_type
			AND h.space_skey = space_repos.space_skey AND h.repo = space_repos.repo)`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE space_repos SET remote = false, hash = (
		SELECT h.hash FROM space_repo_heads h
		WHERE h.space_owner = space_repos.space_owner AND h.space_type = space_repos.space_type
			AND h.space_skey = space_repos.space_skey AND h.repo = space_repos.repo)
		WHERE remote IS NULL`)
	return err
}
