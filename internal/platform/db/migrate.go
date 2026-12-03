// 用途：執行資料庫 migration（更新／降版資料庫結構），以及檢查資料庫是否已是最新版本
// （/readyz 會用到，避免程式在資料庫還沒更新時就接流量）。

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

// Migrator 執行嵌入在執行檔裡的 goose migration（db/migrations）。
type Migrator struct {
	provider *goose.Provider
	close    func() error
}

// NewMigrator 用連線池建立 Migrator，用完要呼叫 Close。
func NewMigrator(pool *pgxpool.Pool) (*Migrator, error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("db: migrations: %w", err)
	}
	return &Migrator{provider: p, close: sqlDB.Close}, nil
}

// Close 釋放底層的 *sql.DB（不會關閉連線池）。
func (m *Migrator) Close() error { return m.close() }

// Up 執行所有尚未套用的 migration。
func (m *Migrator) Up(ctx context.Context) error {
	_, err := m.provider.Up(ctx)
	return err
}

// Down 撤銷最新的一個 migration。
func (m *Migrator) Down(ctx context.Context) error {
	_, err := m.provider.Down(ctx)
	return err
}

// DownTo 降版到指定版本（0 代表全部撤銷）。
func (m *Migrator) DownTo(ctx context.Context, version int64) error {
	_, err := m.provider.DownTo(ctx, version)
	return err
}

// Status 列出每個 migration 與是否已套用。
func (m *Migrator) Status(ctx context.Context) ([]*goose.MigrationStatus, error) {
	return m.provider.Status(ctx)
}

// ExpectedVersion 回傳程式內嵌的最新 migration 版本。
func (m *Migrator) ExpectedVersion() int64 {
	sources := m.provider.ListSources()
	if len(sources) == 0 {
		return 0
	}
	return sources[len(sources)-1].Version
}

// CurrentVersion 回傳資料庫目前記錄的版本。
func (m *Migrator) CurrentVersion(ctx context.Context) (int64, error) {
	v, err := m.provider.GetDBVersion(ctx)
	if err != nil {
		return 0, err
	}
	return v, nil
}

// ErrSchemaOutdated 表示還有 migration 沒套用，由 CheckUpToDate 回傳。
var ErrSchemaOutdated = errors.New("db: schema is not at the expected migration version")

// CheckUpToDate 在資料庫版本不等於 ExpectedVersion 時回傳錯誤（/readyz 使用）。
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
