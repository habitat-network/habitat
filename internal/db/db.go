package db

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/habitat-network/habitat/internal/utils"
	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/plugin/opentelemetry/tracing"
)

type Dialect string

var (
	Sqlite   Dialect = "sqlite3"
	Postgres Dialect = "postgres"
)

type config struct {
	gormConfig *gorm.Config
}

func WithGORMConfig(cfg *gorm.Config) utils.Opt[config] {
	return func(o *config) {
		o.gormConfig = cfg
	}
}

func New(dsn string, opts ...utils.Opt[config]) (db *gorm.DB, err error) {
	cfg := utils.ResolveOptions(
		config{
			gormConfig: &gorm.Config{
				TranslateError: true,
				// gorm's default logger, except that it leaves out query values,
				// which can be secrets (session IDs, browser IDs, flow records).
				// Raw queries read with .Scan() are not covered: gorm logs their
				// values.
				Logger: logger.New(log.New(os.Stdout, "\r\n", log.LstdFlags), logger.Config{
					SlowThreshold:        200 * time.Millisecond,
					LogLevel:             logger.Warn,
					Colorful:             true,
					ParameterizedQueries: true,
				}),
			},
		},
		opts,
	)
	switch ParseDialect(dsn) {
	case Postgres:
		dsn, err = EnsureUTF8ClientEncoding(dsn)
		if err != nil {
			return nil, err
		}
		db, err = gorm.Open(postgres.Open(dsn), cfg.gormConfig)
		if err != nil {
			return nil, err
		}
	case Sqlite:
		path := strings.TrimPrefix(dsn, "sqlite://")
		db, err = gorm.Open(
			sqlite.Open(
				path+"?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=10000&_txlock=immediate",
			),
			cfg.gormConfig,
		)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported database: %s", dsn)
	}
	if err := db.Use(tracing.NewPlugin(tracing.WithoutQueryVariables())); err != nil {
		return nil, err
	}

	return db, nil
}

// EnsureUTF8ClientEncoding returns the Postgres URL DSN with client_encoding=UTF8
// set, overriding any other value.
//
// Without it the server reports the database's own encoding (e.g. SQL_ASCII or
// LATIN1) as client_encoding, and pgx refuses parameterized simple-protocol
// queries, the mode required behind poolers like PgBouncer. Postgres converts
// between the client and database encodings, so asking for UTF8 is always safe.
func EnsureUTF8ClientEncoding(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse postgres dsn: %w", err)
	}
	q := u.Query()
	q.Set("client_encoding", "UTF8")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// listenPoolSize is how many LISTEN connections pear holds at most: River's
// and the space event log's, with room for a reconnect to overlap.
const listenPoolSize = 4

// ListenPool returns a small pgx pool on the Postgres at dsn for connections
// that LISTEN, which database/sql can't hold, or nil for SQLite, which has no
// LISTEN. The caller closes it.
//
// LISTEN needs a session of its own: through a transaction-mode pooler such
// as PgBouncer the connection succeeds and no notification ever arrives, so
// dsn must reach Postgres directly or through a session-mode pooler.
func ListenPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	if ParseDialect(dsn) != Postgres {
		return nil, nil
	}
	dsn, err := EnsureUTF8ClientEncoding(dsn)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse listen dsn: %w", err)
	}
	cfg.MaxConns = listenPoolSize
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open listen pool: %w", err)
	}
	return pool, nil
}

func ParseDialect(dsn string) Dialect {
	if strings.HasPrefix(dsn, "postgres") {
		return Postgres
	}
	if strings.HasPrefix(dsn, "sqlite") {
		return Sqlite
	}
	return ""
}
