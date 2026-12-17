package main

import (
	"context"
	"fmt"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/urfave/cli/v3"
	"go.opentelemetry.io/otel"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/cmd/pear/migrations"
	"github.com/habitat-network/habitat/internal/log"
	"github.com/habitat-network/habitat/internal/pear/server"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/telemetry"
)

func commands() []*cli.Command {
	return []*cli.Command{
		{
			Name:   "serve",
			Usage:  "Run the pear server",
			Action: withServices(serve),
		},
		{
			Name:   "migrate",
			Usage:  "Apply pending database migrations and exit",
			Action: withServices(migrate),
		},
		{
			Name:  "run",
			Usage: "Run a task (backfills and other operator-run work); see `pear run --help`",
			// Each task is a subcommand, so adding one is adding it to taskCommands.
			Commands: taskCommands(),
		},
	}
}

// withServices adapts fn to a urfave action: it stops on SIGINT or SIGTERM,
// sets up telemetry and logging, builds pear's services from the flags, runs
// fn, and closes the services.
func withServices(
	fn func(ctx context.Context, cmd *cli.Command, s *services.Services) error,
) cli.ActionFunc {
	return func(ctx context.Context, cmd *cli.Command) (err error) {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		cfg, err := configFromFlags(cmd)
		if err != nil {
			return err
		}
		// This needs to happen first so services use the OTel logger
		// installed below by slog.
		otelClose, err := telemetry.SetupOpenTelemetry(ctx, "pear")
		defer func() { _ = otelClose(context.Background()) }()
		if err != nil {
			return fmt.Errorf("setup open telemetry for metric/trace/log collection: %w", err)
		}
		// Install the OTel log handler before building services, so anything
		// that captures slog.Default (River, its UI) logs to OTel. Operators
		// watch tasks and migrations run, so only serve keeps stdout logs
		// behind --debug.
		slog.SetDefault(log.New(log.WithStdout(cfg.Debug || cmd.Name != "serve")))
		ctx, span := otel.Tracer("pear").Start(ctx, cmd.Name)
		defer func() { telemetry.End(span, err) }()

		s, err := services.New(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		return fn(ctx, cmd, s)
	}
}

func serve(ctx context.Context, _ *cli.Command, s *services.Services) error {
	s.Access.Listen()
	return server.Run(ctx, s)
}

func migrate(ctx context.Context, _ *cli.Command, s *services.Services) error {
	if err := migrations.Run(ctx, migrations.PearMigrationContext{
		DB:     s.DB,
		Spaces: s.SpacesStore,
		Relations: func(tx *gorm.DB) migrations.Relations {
			return s.PermStore.WithTx(tx)
		},
		Access: s.Access,
	}); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	// Only now do the access tables exist; the backfill migration filled them.
	s.Access.Listen()
	// Memberspaces recorded their members as relationship roles before the
	// native member list existed; copy them over. This is repeatable, so it
	// runs with every migration until nothing reads the roles for membership.
	if err := s.MemberManager.BackfillMembers(ctx); err != nil {
		return fmt.Errorf("backfill memberspace members: %w", err)
	}
	// MCP servers' clients and members' tokens were stored, encrypted with
	// the credential key, before the credential store; copy them into it.
	// This is repeatable, so it runs with every migration until a later
	// release drops the legacy columns and vault entries.
	if err := s.MCPGatewayStore.MoveLegacyCredentials(ctx, s.Config.CredentialKey); err != nil {
		return fmt.Errorf("move legacy mcp credentials: %w", err)
	}
	// LLM connections' API keys were stored the same way, in api_key_enc; the
	// move is repeatable too.
	if err := s.LLMStore.MoveLegacyKeys(ctx, s.Config.CredentialKey); err != nil {
		return fmt.Errorf("move legacy llm keys: %w", err)
	}
	return nil
}
