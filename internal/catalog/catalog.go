// Package catalog 是唯讀參照資料模組：地圖、BOSS／組隊任務目標、職業。
//
// 用途：本檔案定義 Module 與建構函式、參照資料型別，以及查詢——前端列表 API 用的 List…，
// 和其他模組確認「這個地圖／目標／職業存在嗎」用的 Find…／Has…。
// 查詢直接用 sqlcgen 讀出並轉成本檔案的型別，不經過其他中間型別。
// catalog 是唯讀資料、沒有需要保護的狀態轉換，所以型別欄位公開。
package catalog

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Deps 是 catalog 需要的平台元件，全部必填。
type Deps struct {
	Pool   db.Querier
	Tx     db.TxRunner
	Logger *slog.Logger
}

// Module 是 catalog 模組。catalog 不依賴其他模組、沒有排程工作，所以沒有 Wire 與 Jobs。
type Module struct {
	pool   db.Querier
	tx     db.TxRunner
	logger *slog.Logger
}

// New 建立模組。
func New(d Deps) *Module {
	return &Module{pool: d.Pool, tx: d.Tx, logger: d.Logger.With(slog.String("module", "catalog"))}
}

// RaidTargetKind 是目標種類：BOSS 或 GROUP（組隊任務）。
type RaidTargetKind string

// 目標種類。
const (
	RaidTargetBoss  RaidTargetKind = "BOSS"
	RaidTargetGroup RaidTargetKind = "GROUP"
)

// Valid 回傳 k 是否為已知的種類。
func (k RaidTargetKind) Valid() bool { return k == RaidTargetBoss || k == RaidTargetGroup }

// ParseRaidTargetKind 把外部輸入轉成種類；這是目標種類唯一的驗證處，HTTP 不另外寫死列舉值。
func ParseRaidTargetKind(s string) (RaidTargetKind, error) {
	k := RaidTargetKind(s)
	if !k.Valid() {
		return "", ErrRaidTargetKindInvalid
	}
	return k, nil
}

// Map 是地圖。ID 是我們自己指派的穩定編號（地區代碼 × 1000 + 流水號），
// GameMapID 是遊戲內的地圖 ID，來源沒有時為 nil。「隱藏地圖」只是入口隱藏的一般地圖，由 Region 標示。
type Map struct {
	ID        int32
	GameMapID *int32
	Code      string
	Region    string
	Name      string
	SortOrder int32
}

// RaidTarget 是 BOSS 或組隊任務目標。IsEnabled 為 false 表示已下架，呼叫方決定能不能用。
type RaidTarget struct {
	ID        uuid.UUID
	Kind      RaidTargetKind
	Name      string
	IsEnabled bool
	SortOrder int16
}

// JobClass 是職業，ID 是遊戲職業代碼。
type JobClass struct {
	ID   int16
	Name string
}

// ListMaps 依顯示順序回傳所有地圖（「隱藏地圖」由 Region 標示，排在最後）。
func (m *Module) ListMaps(ctx context.Context) ([]Map, error) {
	rows, err := sqlcgen.New(m.pool).ListMaps(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.ListMaps: 查詢地圖列表失敗: %w", err)
	}
	return convert(rows, mapFromRow), nil
}

// ListRaidTargets 依種類、顯示順序回傳啟用中的目標；kind 為 nil 表示全部種類。
func (m *Module) ListRaidTargets(ctx context.Context, kind *RaidTargetKind) ([]RaidTarget, error) {
	var kindParam *string
	if kind != nil {
		if !kind.Valid() {
			return nil, ErrRaidTargetKindInvalid
		}
		s := string(*kind)
		kindParam = &s
	}
	rows, err := sqlcgen.New(m.pool).ListEnabledRaidTargets(ctx, kindParam)
	if err != nil {
		return nil, fmt.Errorf("catalog.ListRaidTargets: 查詢副本目標列表失敗: %w", err)
	}
	return convert(rows, targetFromRow), nil
}

// ListJobClasses 依職業代碼順序回傳所有職業。
func (m *Module) ListJobClasses(ctx context.Context) ([]JobClass, error) {
	rows, err := sqlcgen.New(m.pool).ListJobClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog.ListJobClasses: 查詢職業列表失敗: %w", err)
	}
	return convert(rows, func(r sqlcgen.CatalogJobClass) JobClass { return JobClass{ID: r.ID, Name: r.Name} }), nil
}

// 以下是給其他模組用的查詢：Find… 回傳 (值, found, err)，
// 查不到是正常結果，由呼叫方決定回哪個錯誤碼；err 只代表非預期的失敗。
// q 可以是連線池或呼叫方的交易，所以其他模組可以在自己的交易內查。

// FindRaidTarget 依 id 查目標。
func (m *Module) FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTarget(ctx, id)
	return found(targetFromRow, r, err, "FindRaidTarget")
}

// FindRaidTargetByName 依完整名稱查目標。
func (m *Module) FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (RaidTarget, bool, error) {
	r, err := sqlcgen.New(q).FindRaidTargetByName(ctx, name)
	return found(targetFromRow, r, err, "FindRaidTargetByName")
}

// FindMap 依 id 查地圖。
func (m *Module) FindMap(ctx context.Context, q db.Querier, id int32) (Map, bool, error) {
	r, err := sqlcgen.New(q).FindMap(ctx, id)
	return found(mapFromRow, r, err, "FindMap")
}

// FindMapByName 依完整名稱查地圖；同名時取顯示順序最前面的一張。
func (m *Module) FindMapByName(ctx context.Context, q db.Querier, name string) (Map, bool, error) {
	r, err := sqlcgen.New(q).FindMapByName(ctx, name)
	return found(mapFromRow, r, err, "FindMapByName")
}

// HasJobClass 回傳職業代碼是否存在。
func (m *Module) HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error) {
	ok, err := sqlcgen.New(q).HasJobClass(ctx, id)
	if err != nil {
		return false, fmt.Errorf("catalog.HasJobClass: 檢查職業是否存在失敗: %w", err)
	}
	return ok, nil
}

func mapFromRow(r sqlcgen.CatalogMap) Map {
	return Map{ID: r.ID, GameMapID: r.GameMapID, Code: r.Code, Region: r.Region, Name: r.Name, SortOrder: r.SortOrder}
}

func targetFromRow(r sqlcgen.CatalogRaidTarget) RaidTarget {
	return RaidTarget{ID: r.ID, Kind: RaidTargetKind(r.Kind), Name: r.Name, IsEnabled: r.IsEnabled, SortOrder: r.SortOrder}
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
		return zero, false, fmt.Errorf("catalog.%s: 查詢失敗: %w", op, err)
	default:
		return conv(row), true, nil
	}
}
