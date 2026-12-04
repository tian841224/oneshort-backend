// 用途：查詢用例 ListRaidTargets，GET /catalog/raid-targets 用來列出啟用中的 BOSS／組隊任務目標。

package app

import (
	"context"

	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
)

// ListRaidTargetsInput 是查詢條件；Kind 為 nil 表示全部種類。
type ListRaidTargetsInput struct {
	Kind *string
}

// ListRaidTargets 依種類、顯示順序回傳啟用中的目標。
func (s *Service) ListRaidTargets(ctx context.Context, in ListRaidTargetsInput) ([]RaidTargetView, error) {
	var kind *domain.RaidTargetKind
	if in.Kind != nil {
		k, err := domain.ParseRaidTargetKind(*in.Kind)
		if err != nil {
			return nil, err
		}
		kind = &k
	}
	targets, err := s.store.ListEnabledRaidTargets(ctx, s.pool, kind)
	if err != nil {
		return nil, err
	}
	out := make([]RaidTargetView, len(targets))
	for i, t := range targets {
		out[i] = RaidTargetView{ID: t.ID, Kind: string(t.Kind), Name: t.Name, SortOrder: t.SortOrder}
	}
	return out, nil
}
