package module

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog"
	"github.com/tian841224/oneshort-server/internal/catalog/app"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// apiImpl adapts the app service to the public catalog.API, converting domain values
// into the contract DTOs so that no domain type leaks to other modules.
type apiImpl struct {
	svc *app.Service
}

var _ catalog.API = apiImpl{}

func (a apiImpl) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (catalog.RaidTarget, bool, error) {
	t, ok, err := a.svc.FindRaidTarget(ctx, q, id)
	return toRaidTarget(t), ok, err
}

func (a apiImpl) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (catalog.RaidTarget, bool, error) {
	t, ok, err := a.svc.FindRaidTargetByName(ctx, q, name)
	return toRaidTarget(t), ok, err
}

func (a apiImpl) FindMap(ctx context.Context, q db.Querier, id int32) (catalog.Map, bool, error) {
	m, ok, err := a.svc.FindMap(ctx, q, id)
	return toMap(m), ok, err
}

func (a apiImpl) FindMapByName(ctx context.Context, q db.Querier, name string) (catalog.Map, bool, error) {
	m, ok, err := a.svc.FindMapByName(ctx, q, name)
	return toMap(m), ok, err
}

func (a apiImpl) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	return a.svc.HasJobClass(ctx, q, id)
}

func toRaidTarget(t domain.RaidTarget) catalog.RaidTarget {
	return catalog.RaidTarget{ID: t.ID, Kind: catalog.RaidTargetKind(t.Kind), Name: t.Name, IsEnabled: t.IsEnabled}
}

func toMap(m domain.Map) catalog.Map {
	return catalog.Map{ID: m.ID, Code: m.Code, Region: m.Region, Name: m.Name, IsHidden: m.IsHidden}
}
