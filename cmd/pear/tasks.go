package main

import (
	"context"

	"github.com/urfave/cli/v3"

	"github.com/habitat-network/habitat/internal/pear/services"
)

// taskCommands returns the tasks `pear run <name>` can run: one-off backfills
// and repeatable maintenance such as reindexing or switching the search index
// generation. To add one, write its command in its own file, wrap its action
// with withTaskServices, and add it to the list below. A task takes its own flags
// and args like any urfave subcommand. Tasks that can run more than once must
// be idempotent or safe to resume, since Cloud Run retries failed jobs.
func taskCommands() []*cli.Command {
	return []*cli.Command{
		reindexCommand(),
		reprojectAccessCommand(),
		dropLegacyFGACommand(),
	}
}

// withTaskServices is withServices for a task: the schema is current, so the
// access tables listen for changes from the start.
func withTaskServices(
	fn func(context.Context, *cli.Command, *services.Services) error,
) cli.ActionFunc {
	return withServices(func(ctx context.Context, cmd *cli.Command, s *services.Services) error {
		s.Access.Listen()
		return fn(ctx, cmd, s)
	})
}
