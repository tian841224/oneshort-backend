// 用途：寫入用例 SeedCatalog，`oneshort seed-catalog` 用來把參照資料 upsert 進資料庫。
// 冪等：重跑同一份資料不會改變任何列，寫入前會先驗證整份資料。
// 檔案讀取與 JSON 解析在資料來源端（db/catalog），這裡只接收已解析的 Seed。

package catalog

import (
	"context"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Seed 是 seed-catalog 一次寫入的完整參照資料。
type Seed struct {
	JobClasses  []JobClass
	Maps        []Map
	RaidTargets []RaidTarget
}

// SeedCounts 是每張表這次新增或內容有變的列數；資料沒變的列不算。
type SeedCounts struct {
	JobClasses  int64
	Maps        int64
	RaidTargets int64
}

// 文字長度上限（字元數），與 migration 的 CHECK 約束一致。
const (
	maxJobClassName = 32
	maxMapText      = 64
	maxTargetName   = 64
)

// Validate 在寫入前檢查整份資料，有任何一筆不對就整份不寫，避免參照資料只更新一半。
func (s Seed) Validate() error {
	var fields []apperr.FieldError
	bad := func(field, format string, args ...any) {
		fields = append(fields, apperr.FieldError{Field: field, Code: ErrSeedInvalid.Code, Message: fmt.Sprintf(format, args...)})
	}
	textOK := func(v string, maxLen int) bool {
		n := utf8.RuneCountInString(v)
		return n >= 1 && n <= maxLen
	}

	jobIDs := map[int16]bool{}
	for i, j := range s.JobClasses {
		f := fmt.Sprintf("job_classes[%d]", i)
		if j.ID < 0 || jobIDs[j.ID] {
			bad(f, "id %d 不能重複且必須大於等於 0", j.ID)
		}
		jobIDs[j.ID] = true
		if !textOK(j.Name, maxJobClassName) {
			bad(f, "名稱長度必須為 1 到 %d 個字元", maxJobClassName)
		}
	}

	mapIDs := map[int32]bool{}
	for i, m := range s.Maps {
		f := fmt.Sprintf("maps[%d]", i)
		if m.ID < 1001 || m.ID > 99999 || mapIDs[m.ID] {
			bad(f, "id %d 不能重複且必須介於 1001 到 99999 之間", m.ID)
		}
		mapIDs[m.ID] = true
		if m.Code != fmt.Sprintf("%05d", m.ID) {
			bad(f, "代碼 %q 必須為補滿 5 位數的 id", m.Code)
		}
		if m.GameMapID != nil && *m.GameMapID <= 0 {
			bad(f, "game_map_id 必須為正整數或 null")
		}
		if !textOK(m.Region, maxMapText) || !textOK(m.Name, maxMapText) {
			bad(f, "地區與名稱長度必須為 1 到 %d 個字元", maxMapText)
		}
	}

	targetIDs, names := map[uuid.UUID]bool{}, map[string]bool{}
	for i, t := range s.RaidTargets {
		f := fmt.Sprintf("raid_targets[%d]", i)
		if t.ID == uuid.Nil || targetIDs[t.ID] {
			bad(f, "id 不能重複且不能為空的 UUID")
		}
		targetIDs[t.ID] = true
		if !t.Kind.Valid() {
			bad(f, "類型 %q 必須為 BOSS 或 GROUP", t.Kind)
		}
		if names[t.Name] {
			bad(f, "名稱 %s 重複", t.Name)
		}
		names[t.Name] = true
		if !textOK(t.Name, maxTargetName) {
			bad(f, "名稱長度必須為 1 到 %d 個字元", maxTargetName)
		}
	}

	if len(fields) > 0 {
		return ErrSeedInvalid.WithFields(fields...)
	}
	return nil
}

// SeedCatalog 把 s upsert 進資料庫，回傳每張表新增或有變動的列數。
// 先驗證整份資料，通過才開交易；整份資料在同一個交易內寫入，從不刪除資料。
func (m *Module) SeedCatalog(ctx context.Context, s Seed) (SeedCounts, error) {
	if err := s.Validate(); err != nil {
		return SeedCounts{}, err
	}
	var result SeedCounts
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		counts, err := upsertSeed(ctx, tx, s)
		if err != nil {
			return err
		}
		result = counts // 最後一步才賦值：callback 遇到衝突可能重跑
		return nil
	})
	if err != nil {
		return SeedCounts{}, err
	}
	m.logger.InfoContext(ctx, "參照資料已寫入",
		slog.Int64("job_classes", result.JobClasses),
		slog.Int64("maps", result.Maps),
		slog.Int64("raid_targets", result.RaidTargets))
	return result, nil
}

// upsertSeed 每張表用一條批次 SQL 寫入整份參照資料，所有 SQL 都用呼叫方的交易。
func upsertSeed(ctx context.Context, tx db.Tx, s Seed) (SeedCounts, error) {
	q := sqlcgen.New(tx)
	var c SeedCounts
	var err error

	jp := sqlcgen.UpsertJobClassesParams{}
	for _, j := range s.JobClasses {
		jp.Ids = append(jp.Ids, j.ID)
		jp.Names = append(jp.Names, j.Name)
	}
	if c.JobClasses, err = q.UpsertJobClasses(ctx, jp); err != nil {
		return SeedCounts{}, fmt.Errorf("catalog.upsertSeed: 寫入職業資料失敗: %w", err)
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
		mp.SortOrders = append(mp.SortOrders, m.SortOrder)
	}
	if c.Maps, err = q.UpsertMaps(ctx, mp); err != nil {
		return SeedCounts{}, fmt.Errorf("catalog.upsertSeed: 寫入地圖資料失敗: %w", err)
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
		return SeedCounts{}, fmt.Errorf("catalog.upsertSeed: 寫入副本目標資料失敗: %w", err)
	}
	return c, nil
}
