// Package store is catalog's data access: it runs sqlc queries and converts rows into
// domain values. It holds no connection and opens no transaction — every method takes
// the Querier (pool or tx) chosen by the caller.
package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/catalog/store/sqlcgen"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// Store is stateless; the zero value is ready to use.
type Store struct{}

var _ ports.Store = Store{} // compile-time check: Store implements what app needs

// ListVisibleMaps returns non-hidden maps in display order.
func (Store) ListVisibleMaps(ctx context.Context, q db.Querier) ([]domain.Map, error) {
	rows, err := sqlcgen.New(q).ListVisibleMaps(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.store.ListVisibleMaps: %w", err)
	}
	out := make([]domain.Map, len(rows))
	for i, r := range rows {
		out[i] = mapFromRow(r)
	}
	return out, nil
}

// ListEnabledRaidTargets returns enabled targets in display order, optionally of one kind.
func (Store) ListEnabledRaidTargets(ctx context.Context, q db.Querier, kind *domain.RaidTargetKind) ([]domain.RaidTarget, error) {
	var k *string
	if kind != nil {
		s := string(*kind)
		k = &s
	}
	rows, err := sqlcgen.New(q).ListEnabledRaidTargets(ctx, k)
	if err != nil {
		return nil, fmt.Errorf("catalog.store.ListEnabledRaidTargets: %w", err)
	}
	out := make([]domain.RaidTarget, len(rows))
	for i, r := range rows {
		out[i] = targetFromRow(r)
	}
	return out, nil
}

// ListJobClasses returns every job class ordered by id.
func (Store) ListJobClasses(ctx context.Context, q db.Querier) ([]domain.JobClass, error) {
	rows, err := sqlcgen.New(q).ListJobClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.store.ListJobClasses: %w", err)
	}
	out := make([]domain.JobClass, len(rows))
	for i, r := range rows {
		out[i] = domain.JobClass{ID: r.ID, Name: r.Name}
	}
	return out, nil
}

// FindRaidTarget returns (target, true) or (zero, false) when the id does not exist.
func (Store) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTarget(ctx, id)
	return found(targetFromRow, r, err, "FindRaidTarget")
}

// FindRaidTargetByName looks a target up by its exact name.
func (Store) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTargetByName(ctx, name)
	return found(targetFromRow, r, err, "FindRaidTargetByName")
}

// FindMap returns (map, true) or (zero, false) when the id does not exist.
func (Store) FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error) {
	r, err := sqlcgen.New(q).FindMap(ctx, id)
	return found(mapFromRow, r, err, "FindMap")
}

// FindMapByName returns the first map with that name in display order.
func (Store) FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error) {
	r, err := sqlcgen.New(q).FindMapByName(ctx, name)
	return found(mapFromRow, r, err, "FindMapByName")
}

// HasJobClass reports whether the job class id exists.
func (Store) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	ok, err := sqlcgen.New(q).HasJobClass(ctx, id)
	if err != nil {
		return false, fmt.Errorf("catalog.store.HasJobClass: %w", err)
	}
	return ok, nil
}

// UpsertSeed writes the whole seed with one set-based statement per table.
// Call it inside a transaction so the catalog never ends up half-updated.
func (Store) UpsertSeed(ctx context.Context, tx db.Tx, s domain.Seed) (ports.SeedCounts, error) {
	q := sqlcgen.New(tx)
	var c ports.SeedCounts
	var err error

	jp := sqlcgen.UpsertJobClassesParams{}
	for _, j := range s.JobClasses {
		jp.Ids = append(jp.Ids, j.ID)
		jp.Names = append(jp.Names, j.Name)
	}
	if c.JobClasses, err = q.UpsertJobClasses(ctx, jp); err != nil {
		return c, fmt.Errorf("catalog.store.UpsertSeed job classes: %w", err)
	}

	mp := sqlcgen.UpsertMapsParams{}
	for _, m := range s.Maps {
		mp.Ids = append(mp.Ids, m.ID)
		mp.GameMapIds = append(mp.GameMapIds, m.GameMapID)
		mp.Codes = append(mp.Codes, m.Code)
		mp.Regions = append(mp.Regions, m.Region)
		mp.Names = append(mp.Names, m.Name)
		mp.Hidden = append(mp.Hidden, m.IsHidden)
		mp.SortOrders = append(mp.SortOrders, m.SortOrder)
	}
	if c.Maps, err = q.UpsertMaps(ctx, mp); err != nil {
		return c, fmt.Errorf("catalog.store.UpsertSeed maps: %w", err)
	}

	tp := sqlcgen.UpsertRaidTargetsParams{}
	for _, t := range s.RaidTargets {
		tp.Ids = append(tp.Ids, t.ID)
		tp.Kinds = append(tp.Kinds, string(t.Kind))
		tp.Names = append(tp.Names, t.Name)
		tp.Enabled = append(tp.Enabled, t.IsEnabled)
		tp.SortOrders = append(tp.SortOrders, t.SortOrder)
	}
	if c.RaidTargets, err = q.UpsertRaidTargets(ctx, tp); err != nil {
		return c, fmt.Errorf("catalog.store.UpsertSeed raid targets: %w", err)
	}
	return c, nil
}

func mapFromRow(r sqlcgen.CatalogMap) domain.Map {
	return domain.Map{ID: r.ID, GameMapID: r.GameMapID, Code: r.Code, Region: r.Region, Name: r.Name, IsHidden: r.IsHidden, SortOrder: r.SortOrder}
}

func targetFromRow(r sqlcgen.CatalogRaidTarget) domain.RaidTarget {
	return domain.RaidTarget{ID: r.ID, Kind: domain.RaidTargetKind(r.Kind), Name: r.Name, IsEnabled: r.IsEnabled, SortOrder: r.SortOrder}
}

// found converts a single-row query result into the (value, found, err) convention.
func found[R, T any](conv func(R) T, row R, err error, op string) (T, bool, error) {
	var zero T
	switch {
	case db.IsNoRows(err):
		return zero, false, nil
	case err != nil:
		return zero, false, fmt.Errorf("catalog.store.%s: %w", op, err)
	default:
		return conv(row), true, nil
	}
}
