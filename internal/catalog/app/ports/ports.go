// Package ports 定義 catalog 的 app 層需要的資料存取介面；store 實作它、module 注入。
//
// 用途：讓 app 不直接依賴 store（app 只認得這裡的介面），單元測試可以換成 fake。
package ports

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Store 是 app 用到的全部資料存取方法。
type Store interface {
	ListMaps(ctx context.Context, q db.Querier) ([]domain.Map, error)
	ListEnabledRaidTargets(ctx context.Context, q db.Querier, kind *domain.RaidTargetKind) ([]domain.RaidTarget, error)
	ListJobClasses(ctx context.Context, q db.Querier) ([]domain.JobClass, error)
	FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error)
	FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error)
	FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error)
	FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error)
	HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error)
	UpsertSeed(ctx context.Context, tx db.Tx, s domain.Seed) (SeedCounts, error)
}

// SeedCounts 是每張表這次新增或內容有變的列數；資料沒變的列不算。
type SeedCounts struct {
	JobClasses  int64
	Maps        int64
	RaidTargets int64
}
