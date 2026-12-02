package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		func(context.Context, *sql.Tx) error { return nil },
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// This migration gave every legacy community.opensocial group its org.atgrp
// equivalent. It has run everywhere legacy groups existed, and the legacy
// converter it used was removed with the legacy groups, so it now does
// nothing. It stays registered so goose keeps its version.
