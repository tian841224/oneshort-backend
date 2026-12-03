// 用途：寫入用例 SeedCatalog，`oneshort seed-catalog` 用來把 db/catalog/*.json 寫進資料庫。
// 冪等：重跑同一份資料不會改變任何列。也是「先驗證、再開一個交易」寫法的參照範例。

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/catalog/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// seedFiles 對應 db/catalog 的三個 JSON 檔。
type seedFiles struct {
	JobClasses []struct {
		ID   int16  `json:"id"`
		Name string `json:"name"`
	}
	Maps []struct {
		ID        int32  `json:"id"`
		GameMapID *int32 `json:"game_map_id"`
		Code      string `json:"code"`
		Region    string `json:"region"`
		Name      string `json:"name"`
		IsHidden  bool   `json:"is_hidden"`
		SortOrder int32  `json:"sort_order"`
	}
	RaidTargets []struct {
		ID        uuid.UUID `json:"id"`
		Kind      string    `json:"kind"`
		Name      string    `json:"name"`
		IsEnabled bool      `json:"is_enabled"`
		SortOrder int16     `json:"sort_order"`
	}
}

// SeedCatalog 讀取 src 裡的參照資料並 upsert 進資料庫，回傳每張表新增或有變動的列數。
// 先驗證整份資料，通過才開交易；整份資料在同一個交易內寫入。
func (s *Service) SeedCatalog(ctx context.Context, src fs.FS) (ports.SeedCounts, error) {
	seed, err := readSeed(src)
	if err != nil {
		return ports.SeedCounts{}, err
	}
	if err := seed.Validate(); err != nil {
		return ports.SeedCounts{}, err
	}

	var result ports.SeedCounts
	err = s.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		counts, err := s.store.UpsertSeed(ctx, tx, seed)
		if err != nil {
			return err
		}
		result = counts // 最後一步才賦值：callback 遇到衝突可能重跑
		return nil
	})
	if err != nil {
		return ports.SeedCounts{}, err
	}
	s.logger.InfoContext(ctx, "參照資料已寫入",
		slog.Int64("job_classes", result.JobClasses),
		slog.Int64("maps", result.Maps),
		slog.Int64("raid_targets", result.RaidTargets))
	return result, nil
}

// readSeed 讀取並解析三個 JSON 檔，轉成 domain.Seed。
func readSeed(src fs.FS) (domain.Seed, error) {
	var f seedFiles
	for _, file := range []struct {
		name string
		dst  any
	}{
		{"job_classes.json", &f.JobClasses},
		{"maps.json", &f.Maps},
		{"raid_targets.json", &f.RaidTargets},
	} {
		b, err := fs.ReadFile(src, file.name)
		if err != nil {
			return domain.Seed{}, domain.ErrSeedInvalid.WithCause(fmt.Errorf("read %s: %w", file.name, err))
		}
		if err := json.Unmarshal(b, file.dst); err != nil {
			return domain.Seed{}, domain.ErrSeedInvalid.WithCause(fmt.Errorf("parse %s: %w", file.name, err))
		}
	}
	var seed domain.Seed
	for _, j := range f.JobClasses {
		seed.JobClasses = append(seed.JobClasses, domain.JobClass{ID: j.ID, Name: j.Name})
	}
	for _, m := range f.Maps {
		seed.Maps = append(seed.Maps, domain.Map{
			ID: m.ID, GameMapID: m.GameMapID, Code: m.Code, Region: m.Region,
			Name: m.Name, IsHidden: m.IsHidden, SortOrder: m.SortOrder,
		})
	}
	for _, t := range f.RaidTargets {
		seed.RaidTargets = append(seed.RaidTargets, domain.RaidTarget{
			ID: t.ID, Kind: domain.RaidTargetKind(t.Kind), Name: t.Name,
			IsEnabled: t.IsEnabled, SortOrder: t.SortOrder,
		})
	}
	return seed, nil
}
