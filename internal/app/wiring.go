// Package app is the composition root: the only place that knows every module.
// Wiring order (docs/framework/03 §2.6): platform → every module New → every module
// Wire → check → HTTP server / jobs. Business modules are added from roadmap 0.4 on.
package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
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
	if p.Pool == nil || p.Logger == nil || p.Clock == nil || p.Metrics == nil {
		return nil, errors.New("app: platform is incomplete")
	}
	migrator, err := db.NewMigrator(p.Pool)
	if err != nil {
		return nil, err
	}
	c := &Container{
		Config:   p.Config,
		Logger:   p.Logger,
		Clock:    p.Clock,
		Pool:     p.Pool,
		Tx:       db.NewRunner(p.Pool, db.Hooks{OnRetry: p.Metrics.ObserveTxRetry}),
		Metrics:  p.Metrics,
		Migrator: migrator,
	}
	return c, nil
}

// Jobs collects every module's scheduled jobs.
func (c *Container) Jobs() []scheduler.Job {
	return nil
}

// Close releases resources owned by the container (not the pool, which the caller owns).
func (c *Container) Close() error { return c.Migrator.Close() }
