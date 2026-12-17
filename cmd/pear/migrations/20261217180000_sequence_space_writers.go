package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		upSequenceSpaceWriters,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upSequenceSpaceWriters gives a space revision to every writer of a space
// hosted here that has none. A write into a space before it was created here
// was held as a remote space's writer, with no space revision, and creating
// the space didn't give it one, so listWriters reported an empty spaceRev,
// which clients reject. CreateSpace now sequences such writers itself.
//
// It is safe to run again. Its down does nothing: the revisions it gives are
// ordinary ones.
func upSequenceSpaceWriters(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	return sequenceSpaceWriters(ctx, mc)
}

func sequenceSpaceWriters(ctx context.Context, mc PearMigrationContext) error {
	if mc.Spaces == nil {
		return nil
	}
	return mc.Spaces.SequenceWriters(ctx)
}
