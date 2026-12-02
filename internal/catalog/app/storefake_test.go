package app_test

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// fakeStore is an in-memory ports.Store for unit tests (docs/framework/08 §2). It must
// behave like the real store: "not found" is (zero, false, nil), never an error.
type fakeStore struct {
	maps    []domain.Map
	targets []domain.RaidTarget
	jobs    []domain.JobClass
	seeded  *domain.Seed
}

var _ ports.Store = (*fakeStore)(nil)

func (f *fakeStore) ListVisibleMaps(context.Context, db.Querier) ([]domain.Map, error) {
	var out []domain.Map
	for _, m := range f.maps {
		if !m.IsHidden {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeStore) ListEnabledRaidTargets(_ context.Context, _ db.Querier, kind *domain.RaidTargetKind) ([]domain.RaidTarget, error) {
	var out []domain.RaidTarget
	for _, t := range f.targets {
		if t.IsEnabled && (kind == nil || t.Kind == *kind) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeStore) ListJobClasses(context.Context, db.Querier) ([]domain.JobClass, error) {
	return f.jobs, nil
}

func (f *fakeStore) FindRaidTarget(_ context.Context, _ db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error) {
	for _, t := range f.targets {
		if t.ID == id {
			return t, true, nil
		}
	}
	return domain.RaidTarget{}, false, nil
}

func (f *fakeStore) FindRaidTargetByName(_ context.Context, _ db.Querier, name string) (domain.RaidTarget, bool, error) {
	for _, t := range f.targets {
		if t.Name == name {
			return t, true, nil
		}
	}
	return domain.RaidTarget{}, false, nil
}

func (f *fakeStore) FindMap(_ context.Context, _ db.Querier, id int32) (domain.Map, bool, error) {
	for _, m := range f.maps {
		if m.ID == id {
			return m, true, nil
		}
	}
	return domain.Map{}, false, nil
}

func (f *fakeStore) FindMapByName(_ context.Context, _ db.Querier, name string) (domain.Map, bool, error) {
	for _, m := range f.maps {
		if m.Name == name {
			return m, true, nil
		}
	}
	return domain.Map{}, false, nil
}

func (f *fakeStore) HasJobClass(_ context.Context, _ db.Querier, id int16) (bool, error) {
	for _, j := range f.jobs {
		if j.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) UpsertSeed(_ context.Context, _ db.Tx, s domain.Seed) (ports.SeedCounts, error) {
	f.seeded = &s
	return ports.SeedCounts{JobClasses: int64(len(s.JobClasses)), Maps: int64(len(s.Maps)), RaidTargets: int64(len(s.RaidTargets))}, nil
}
