// Package app holds catalog's use cases: one file per use case, query use cases read
// through the store directly, write use cases run exactly one transaction. Data access
// goes through ports.Store; module injects the implementation (app never imports store).
package app

import (
	"log/slog"

	"github.com/tian841224/oneshort-server/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// Service is catalog's use-case entry point.
type Service struct {
	pool   db.Querier
	tx     db.TxRunner
	store  ports.Store
	logger *slog.Logger
}

// NewService builds the service. Every dependency is required.
func NewService(pool db.Querier, tx db.TxRunner, store ports.Store, logger *slog.Logger) *Service {
	return &Service{pool: pool, tx: tx, store: store, logger: logger}
}
