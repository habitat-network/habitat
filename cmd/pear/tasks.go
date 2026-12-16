package main

import "github.com/urfave/cli/v3"

// taskCommands returns the tasks `pear run <name>` can run: one-off backfills
// and repeatable maintenance such as reindexing or switching the search index
// generation. To add one, write its command in its own file, wrap its action
// with withServices, and add it to the list below. A task takes its own flags
// and args like any urfave subcommand. Tasks that can run more than once must
// be idempotent or safe to resume, since Cloud Run retries failed jobs.
func taskCommands() []*cli.Command {
	return []*cli.Command{
		reindexCommand(),
	}
}
