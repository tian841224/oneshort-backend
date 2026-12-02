// Package app is the composition root: the only place that knows every module.
// Wiring order (docs/framework/03 §2.6): platform → every module New → every module
// Wire → check → HTTP server / jobs.
package app

import (
	"context"
	"fmt"
	"log/slog"

	catalogmodule "github.com/tian841224/oneshort-server/internal/catalog/module"
	"github.com/tian841224/oneshort-server/internal/platform/clock"
	"github.com/tian841224/oneshort-server/internal/platform/config"
	"github.com/tian841224/oneshort-server/internal/platform/db"
	"github.com/tian841224/oneshort-server/internal/platform/observability"
	"github.com/tian841224/oneshort-server/internal/platform/principal"
	"github.com/tian841224/oneshort-server/internal/platform/scheduler"
)

// Container holds the platform components and every module.
type Container struct {
	Config   config.Config
	Logger   *slog.Logger
	Clock    clock.Clock
	Pool     *db.Pool
	Tx       db.TxRunner
	Metrics  *observability.Metrics
	Migrator *db.Migrator

	// Resolver turns session cookies into principals; nil until identity exists (Phase 1).
	Resolver principal.Resolver

	Catalog *catalogmodule.Module
}

// Platform is what Build needs from the caller (tests pass a test database and clock).
type Platform struct {
	Config  config.Config
	Logger  *slog.Logger
	Clock   clock.Clock
	Pool    *db.Pool
	Metrics *observability.Metrics
}

// Build creates every module and wires them together.
func Build(_ context.Context, p Platform) (*Container, error) {
	migrator, err := db.NewMigrator(p.Pool)
	if err != nil {
		return nil, err
	}
	c := &Container{
		Config:   p.Config,
		Logger:   p.Logger,
		Clock:    p.Clock,
		Pool:     p.Pool,
		Tx:       db.NewRunner(p.Pool),
		Metrics:  p.Metrics,
		Migrator: migrator,
	}

	// Phase 1: New (platform dependencies only).
	c.Catalog = catalogmodule.New(catalogmodule.Deps{Pool: c.Pool, Tx: c.Tx, Logger: c.Logger})

	// Phase 2: Wire (other modules' APIs).
	c.Catalog.Wire(catalogmodule.Peers{})

	if err := c.check(); err != nil {
		_ = migrator.Close()
		return nil, err
	}
	return c, nil
}

func (c *Container) check() error {
	if c.Catalog == nil || c.Pool == nil || c.Logger == nil || c.Clock == nil || c.Metrics == nil {
		return fmt.Errorf("app: wiring incomplete")
	}
	return nil
}

// Jobs collects every module's scheduled jobs.
func (c *Container) Jobs() []scheduler.Job {
	var jobs []scheduler.Job
	jobs = append(jobs, c.Catalog.Jobs()...)
	return jobs
}

// Close releases resources owned by the container (not the pool, which the caller owns).
func (c *Container) Close() error { return c.Migrator.Close() }
