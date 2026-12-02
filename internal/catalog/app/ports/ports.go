// Package ports declares what catalog's use cases need from data access. app depends
// only on these interfaces; store implements them and module injects the implementation,
// so app never imports store (docs/framework/03 §1).
package ports

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// Store is catalog's data access as seen by the use cases.
type Store interface {
	ListVisibleMaps(ctx context.Context, q db.Querier) ([]domain.Map, error)
	ListEnabledRaidTargets(ctx context.Context, q db.Querier, kind *domain.RaidTargetKind) ([]domain.RaidTarget, error)
	ListJobClasses(ctx context.Context, q db.Querier) ([]domain.JobClass, error)
	FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error)
	FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error)
	FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error)
	FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error)
	HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error)
	UpsertSeed(ctx context.Context, tx db.Tx, s domain.Seed) (SeedCounts, error)
}

// SeedCounts is the number of rows inserted or updated per table.
type SeedCounts struct {
	JobClasses  int64
	Maps        int64
	RaidTargets int64
}
