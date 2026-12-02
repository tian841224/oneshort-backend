package app

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// Lookups used by the cross-module API (module/api_impl.go). They take the caller's
// Querier so that another module can run them inside its own transaction.

// FindRaidTarget looks a target up by id.
func (s *Service) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error) {
	return s.store.FindRaidTarget(ctx, q, id)
}

// FindRaidTargetByName looks a target up by exact name.
func (s *Service) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error) {
	return s.store.FindRaidTargetByName(ctx, q, name)
}

// FindMap looks a map up by id.
func (s *Service) FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error) {
	return s.store.FindMap(ctx, q, id)
}

// FindMapByName looks a map up by exact name.
func (s *Service) FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error) {
	return s.store.FindMapByName(ctx, q, name)
}

// HasJobClass reports whether the job class exists.
func (s *Service) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	return s.store.HasJobClass(ctx, q, id)
}
