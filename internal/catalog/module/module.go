// Package module wires the catalog module and exposes it to the composition root.
package module

import (
	"context"
	"io/fs"
	"log/slog"

	"github.com/tian841224/oneshort-server/internal/catalog"
	"github.com/tian841224/oneshort-server/internal/catalog/app"
	"github.com/tian841224/oneshort-server/internal/catalog/httpapi"
	"github.com/tian841224/oneshort-server/internal/catalog/store"
	"github.com/tian841224/oneshort-server/internal/platform/db"
	"github.com/tian841224/oneshort-server/internal/platform/scheduler"
)

// Deps are the platform components the module needs (no other modules).
type Deps struct {
	Pool   *db.Pool
	Tx     db.TxRunner
	Logger *slog.Logger
}

// Peers are other modules' APIs, injected after every module is built.
// catalog depends on no other module.
type Peers struct{}

// Module is the assembled catalog module.
type Module struct {
	svc  *app.Service
	http *httpapi.Handler
}

// New builds the module.
func New(d Deps) *Module {
	svc := app.NewService(d.Pool, d.Tx, store.Store{}, d.Logger.With(slog.String("module", "catalog")))
	return &Module{svc: svc, http: httpapi.NewHandler(svc)}
}

// Wire injects other modules' APIs (second wiring phase).
func (m *Module) Wire(Peers) {}

// API returns the cross-module contract implementation.
func (m *Module) API() catalog.API { return apiImpl{svc: m.svc} }

// HTTP returns the handler embedded into the composed strict server.
func (m *Module) HTTP() *httpapi.Handler { return m.http }

// Jobs returns the module's scheduled jobs (catalog has none).
func (m *Module) Jobs() []scheduler.Job { return nil }

// SeedCatalog runs the `oneshort seed-catalog` command.
func (m *Module) SeedCatalog(ctx context.Context, src fs.FS) (app.SeedResult, error) {
	return m.svc.SeedCatalog(ctx, src)
}
