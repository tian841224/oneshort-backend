package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/tian841224/oneshort-backend/db/migrations"
)

// Migrator applies the embedded goose migrations (db/migrations).
type Migrator struct {
	provider *goose.Provider
	close    func() error
}

// NewMigrator builds a Migrator on top of the pool. Call Close when done.
func NewMigrator(pool *pgxpool.Pool) (*Migrator, error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("db: migrations: %w", err)
	}
	return &Migrator{provider: p, close: sqlDB.Close}, nil
}

// Close releases the underlying *sql.DB (not the pool).
func (m *Migrator) Close() error { return m.close() }

// Up applies all pending migrations.
func (m *Migrator) Up(ctx context.Context) error {
	_, err := m.provider.Up(ctx)
	return err
}

// Down rolls back the latest migration.
func (m *Migrator) Down(ctx context.Context) error {
	_, err := m.provider.Down(ctx)
	return err
}

// DownTo rolls back to the given version (0 = everything).
func (m *Migrator) DownTo(ctx context.Context, version int64) error {
	_, err := m.provider.DownTo(ctx, version)
	return err
}

// Status lists every migration with its applied state.
func (m *Migrator) Status(ctx context.Context) ([]*goose.MigrationStatus, error) {
	return m.provider.Status(ctx)
}

// ExpectedVersion is the newest embedded migration version.
func (m *Migrator) ExpectedVersion() int64 {
	sources := m.provider.ListSources()
	if len(sources) == 0 {
		return 0
	}
	return sources[len(sources)-1].Version
}

// CurrentVersion is the version recorded in the database.
func (m *Migrator) CurrentVersion(ctx context.Context) (int64, error) {
	v, err := m.provider.GetDBVersion(ctx)
	if err != nil {
		return 0, err
	}
	return v, nil
}

// ErrSchemaOutdated is returned by CheckUpToDate when migrations are pending.
var ErrSchemaOutdated = errors.New("db: schema is not at the expected migration version")

// CheckUpToDate fails unless the database is at ExpectedVersion (used by /readyz).
func (m *Migrator) CheckUpToDate(ctx context.Context) error {
	cur, err := m.CurrentVersion(ctx)
	if err != nil {
		return err
	}
	if cur != m.ExpectedVersion() {
		return fmt.Errorf("%w: database=%d code=%d", ErrSchemaOutdated, cur, m.ExpectedVersion())
	}
	return nil
}
