package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	catalogdata "github.com/tian841224/oneshort-server/db/catalog"
	"github.com/tian841224/oneshort-server/internal/platform/clock"
	"github.com/tian841224/oneshort-server/internal/platform/config"
	"github.com/tian841224/oneshort-server/internal/platform/db"
	"github.com/tian841224/oneshort-server/internal/platform/observability"
)

const usage = `usage: oneshort <command>

commands:
  api                 serve HTTP and WebSocket
  worker              run the scheduler (leader election + jobs)
  all                 api + worker in one process
  migrate up|down|status
  seed-catalog        upsert reference data from db/catalog (idempotent)
`

// Main is the whole CLI; cmd/oneshort/main.go only calls it. It returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, args, stdout); err != nil {
		slog.Default().ErrorContext(ctx, "command failed", slog.String("command", args[0]), slog.Any("error", err))
		if errors.Is(err, errUsage) {
			_, _ = io.WriteString(stderr, usage)
			return 2
		}
		return 1
	}
	return 0
}

var errUsage = errors.New("invalid command")

func run(ctx context.Context, args []string, stdout io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := observability.NewLogger(cfg.SlogLevel())

	switch args[0] {
	case "api", "worker", "all":
		return runServer(ctx, cfg, logger, args[0])
	case "migrate":
		if len(args) != 2 {
			return errUsage
		}
		return runMigrate(ctx, cfg, args[1], stdout)
	case "seed-catalog":
		return withContainer(ctx, cfg, logger, 4, func(c *Container) error {
			res, err := c.Catalog.SeedCatalog(ctx, catalogdata.FS)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "seeded catalog: job_classes=%d maps=%d raid_targets=%d\n", res.JobClasses, res.Maps, res.RaidTargets)
			return err
		})
	default:
		return errUsage
	}
}

func runServer(ctx context.Context, cfg config.Config, logger *slog.Logger, mode string) error {
	logger.InfoContext(ctx, "starting", slog.String("mode", mode), slog.Any("config", cfg))
	return withContainer(ctx, cfg, logger, cfg.DBMaxConns, func(c *Container) error {
		switch mode {
		case "api":
			return c.RunAPI(ctx)
		case "worker":
			return c.RunWorker(ctx)
		default:
			return c.RunAll(ctx)
		}
	})
}

func withContainer(ctx context.Context, cfg config.Config, logger *slog.Logger, maxConns int32, fn func(*Container) error) error {
	pool, err := db.Open(ctx, cfg.DBURL, maxConns, "oneshort")
	if err != nil {
		return err
	}
	defer pool.Close()
	c, err := Build(ctx, Platform{
		Config: cfg, Logger: logger, Clock: clock.System{}, Pool: pool, Metrics: observability.NewMetrics(),
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return fn(c)
}

func runMigrate(ctx context.Context, cfg config.Config, action string, stdout io.Writer) error {
	pool, err := db.Open(ctx, cfg.DBURL, 2, "oneshort-migrate")
	if err != nil {
		return err
	}
	defer pool.Close()
	m, err := db.NewMigrator(pool)
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()

	switch action {
	case "up":
		err = m.Up(ctx)
	case "down":
		err = m.Down(ctx)
	case "status":
		statuses, serr := m.Status(ctx)
		if serr != nil {
			return serr
		}
		for _, s := range statuses {
			applied := "pending"
			if !s.AppliedAt.IsZero() {
				applied = s.AppliedAt.UTC().Format("2006-01-02 15:04:05Z")
			}
			if _, werr := fmt.Fprintf(stdout, "%d\t%s\t%s\n", s.Source.Version, applied, s.Source.Path); werr != nil {
				return werr
			}
		}
		return nil
	default:
		return errUsage
	}
	if err != nil {
		return err
	}
	cur, err := m.CurrentVersion(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "migrate %s: database version %d\n", action, cur)
	return err
}
