// Package store 是 catalog 的資料存取：執行 sqlc 查詢，把資料列轉成 domain 值。
//
// 用途：實作 app/ports.Store，由 module 注入 app。Store 不持有連線、不開交易，
// 每個方法都用呼叫方給的 Querier（連線池或交易）。
package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/catalog/store/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Store 沒有狀態，零值即可使用。
type Store struct{}

var _ ports.Store = Store{} // 編譯期確認實作了 app 需要的介面

// ListMaps 依顯示順序回傳所有地圖。
func (Store) ListMaps(ctx context.Context, q db.Querier) ([]domain.Map, error) {
	rows, err := sqlcgen.New(q).ListMaps(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.store.ListMaps: %w", err)
	}
	return convert(rows, mapFromRow), nil
}

// ListEnabledRaidTargets 依種類、顯示順序回傳啟用中的目標；kind 為 nil 表示全部種類。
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
	return convert(rows, targetFromRow), nil
}

// ListJobClasses 依職業代碼順序回傳所有職業。
func (Store) ListJobClasses(ctx context.Context, q db.Querier) ([]domain.JobClass, error) {
	rows, err := sqlcgen.New(q).ListJobClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.store.ListJobClasses: %w", err)
	}
	return convert(rows, func(r sqlcgen.CatalogJobClass) domain.JobClass {
		return domain.JobClass{ID: r.ID, Name: r.Name}
	}), nil
}

// FindRaidTarget 依 id 查目標；不存在時回 (零值, false, nil)。
func (Store) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (domain.RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTarget(ctx, id)
	return found(targetFromRow, r, err, "FindRaidTarget")
}

// FindRaidTargetByName 依完整名稱查目標。
func (Store) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (domain.RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTargetByName(ctx, name)
	return found(targetFromRow, r, err, "FindRaidTargetByName")
}

// FindMap 依 id 查地圖；不存在時回 (零值, false, nil)。
func (Store) FindMap(ctx context.Context, q db.Querier, id int32) (domain.Map, bool, error) {
	r, err := sqlcgen.New(q).FindMap(ctx, id)
	return found(mapFromRow, r, err, "FindMap")
}

// FindMapByName 依完整名稱查地圖，同名時取顯示順序最前面的一張。
func (Store) FindMapByName(ctx context.Context, q db.Querier, name string) (domain.Map, bool, error) {
	r, err := sqlcgen.New(q).FindMapByName(ctx, name)
	return found(mapFromRow, r, err, "FindMapByName")
}

// HasJobClass 回傳職業代碼是否存在。
func (Store) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	ok, err := sqlcgen.New(q).HasJobClass(ctx, id)
	if err != nil {
		return false, fmt.Errorf("catalog.store.HasJobClass: %w", err)
	}
	return ok, nil
}

// UpsertSeed 每張表用一條批次 SQL 寫入整份參照資料。要在交易內呼叫，才不會只寫一半。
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
		var gameMapID int32 // 0 代表沒有，SQL 會轉成 NULL
		if m.GameMapID != nil {
			gameMapID = *m.GameMapID
		}
		mp.Ids = append(mp.Ids, m.ID)
		mp.GameMapIds = append(mp.GameMapIds, gameMapID)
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

// convert 把多筆資料列逐一轉換。
func convert[R, T any](rows []R, conv func(R) T) []T {
	out := make([]T, len(rows))
	for i, r := range rows {
		out[i] = conv(r)
	}
	return out
}

// found 把單筆查詢的結果轉成 (值, found, err)：查不到不是錯誤。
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
