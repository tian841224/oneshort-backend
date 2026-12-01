package app

import (
	"context"

	"github.com/tian841224/oneshort-server/internal/catalog/domain"
)

// ListRaidTargetsInput filters the list. A nil Kind returns every kind.
// Inputs use plain types; app parses them into domain values (httpapi never imports domain).
type ListRaidTargetsInput struct {
	Kind *string
}

// ListRaidTargets returns enabled targets in display order.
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
