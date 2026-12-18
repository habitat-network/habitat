# Pear migrations

pear applies its migrations with [goose](https://github.com/pressly/goose)
(`migrations.Run`), in version order. The server doesn't migrate on startup:
run `pear migrate` (the `pear-migrate` Cloud Run job, or `moon run pear:migrate`
locally, which `pear:dev` runs first). One-off backfills that aren't schema-bound
can be tasks instead: see `cmd/pear/tasks.go` and `pear run --help`.

There are two kinds of migration:

- **Schema migrations** are SQL files in `cmd/pear/migrations/<dialect>`, one
  directory each for Postgres and SQLite. [Atlas](https://atlasgo.io) writes
  them by diffing the stores' GORM models (each store package's `Models()`,
  gathered by `migrations.Models` and printed by `cmd/pear/schema`) against the
  existing migrations. Tests get the same schema from
  `cmd/pear/testutil.NewPearDB`.
- **Go migrations** live in this package and change data rather than schema.

## Changing the schema

Edit the GORM model, then generate a migration for both dialects:

```sh
moon run pear:migration-diff -- <name>
```

Replaying the Postgres migrations needs Docker. To use a local server instead,
set `ATLAS_POSTGRES_DEV_URL` to a scratch database, e.g.
`postgres://postgres@localhost:5432/dev?sslmode=disable&search_path=public`.

If you edit a generated migration by hand, rehash it with
`moon run pear:migration-hash`. CI runs `moon run pear:migration-check`, which
fails when the migrations were edited without rehashing or don't match the
models.

## Go migrations

```sh
moon run pear:migration-create -- <name> go
```

Atlas ignores Go migrations, so they must not change the schema. A Go migration
that needs pear's components (for example the spaces store) gets them with
`GetPearMigrationContext(ctx, tx)` instead of constructing its own. It returns
the components pear built, already scoped to the migration's transaction.

## River's tables

pear's job queue ([River](https://riverqueue.com), `internal/jobs`) keeps its
jobs in pear's database. River versions its own tables in `river_migration`,
and `migrations.Run` brings them up to the River version pear is built with,
before the goose migrations, since Go migrations that write records insert
jobs. They aren't GORM models, so Atlas doesn't see them
and they never appear in a schema migration. Upgrading River in go.mod is all
it takes to migrate them at the next `pear migrate`.

## Release notes

### Access tables replace OpenFGA

The migrations that fill the access tables (`internal/access`) read OpenFGA's
tuples one last time, to complete the memberspace member lists. After that
release has migrated:

1. Run `pear run reindex` once. Search jobs now ride River; the reindex picks
   up the changes the old in-memory queue lost at shutdown, and the audiences
   that group roles now reach.
2. Then run `pear run drop-legacy-fga`. It drops OpenFGA's tables from pear's
   Postgres database (on SQLite, deletes the `<db>.fga.db` file beside it).
   `pear migrate` never does this: Atlas doesn't know those tables, and Go
   migrations must not change schema. It refuses to run until `pear migrate`
   has completed the member lists, and running it again does nothing.
