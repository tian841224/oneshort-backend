// 用途：給其他模組用的查詢（經 module/api_impl.go 對外公開）。
// 參數 q 由呼叫方決定，所以其他模組可以在自己的交易內查。

package app

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// FindRaidTarget 依 id 查目標。
func (s *Service) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error) {
	return s.store.FindRaidTarget(ctx, q, id)
}

// FindRaidTargetByName 依完整名稱查目標。
func (s *Service) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error) {
	return s.store.FindRaidTargetByName(ctx, q, name)
}

// FindMap 依 id 查地圖。
func (s *Service) FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error) {
	return s.store.FindMap(ctx, q, id)
}

// FindMapByName 依完整名稱查地圖；同名時取顯示順序最前面的一張。
func (s *Service) FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error) {
	return s.store.FindMapByName(ctx, q, name)
}

// HasJobClass 回傳職業代碼是否存在。
func (s *Service) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	return s.store.HasJobClass(ctx, q, id)
}
