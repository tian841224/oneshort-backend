package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// SeedResult reports rows inserted or updated per table.
type SeedResult = ports.SeedCounts

// seedFile mirrors the JSON files in db/catalog.
type seedFile struct {
	JobClasses []struct {
		ID   int16  `json:"id"`
		Name string `json:"name"`
	}
	Maps []struct {
		ID        int32  `json:"id"`
		GameMapID int32  `json:"game_map_id"`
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

// SeedCatalog upserts the reference data from src (write use case: validate first, then
// exactly one transaction). Running it again with the same files changes nothing.
func (s *Service) SeedCatalog(ctx context.Context, src fs.FS) (SeedResult, error) {
	seed, err := readSeed(src)
	if err != nil {
		return SeedResult{}, err
	}
	if err := seed.Validate(); err != nil {
		return SeedResult{}, err
	}

	var result SeedResult
	err = s.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		counts, err := s.store.UpsertSeed(ctx, tx, seed)
		if err != nil {
			return err
		}
		result = counts // assign only as the last step: the callback may be retried
		return nil
	})
	if err != nil {
		return SeedResult{}, err
	}
	s.logger.InfoContext(ctx, "catalog seeded",
		slog.Int64("job_classes", result.JobClasses),
		slog.Int64("maps", result.Maps),
		slog.Int64("raid_targets", result.RaidTargets))
	return result, nil
}

func readSeed(src fs.FS) (domain.Seed, error) {
	var f seedFile
	for name, dst := range map[string]any{
		"job_classes.json":  &f.JobClasses,
		"maps.json":         &f.Maps,
		"raid_targets.json": &f.RaidTargets,
	} {
		b, err := fs.ReadFile(src, name)
		if err != nil {
			return domain.Seed{}, domain.ErrSeedInvalid.WithCause(fmt.Errorf("read %s: %w", name, err))
		}
		if err := json.Unmarshal(b, dst); err != nil {
			return domain.Seed{}, domain.ErrSeedInvalid.WithCause(fmt.Errorf("parse %s: %w", name, err))
		}
	}
	var seed domain.Seed
	for _, j := range f.JobClasses {
		seed.JobClasses = append(seed.JobClasses, domain.JobClass{ID: j.ID, Name: j.Name})
	}
	for _, m := range f.Maps {
		seed.Maps = append(seed.Maps, domain.Map{ID: m.ID, GameMapID: m.GameMapID, Code: m.Code, Region: m.Region, Name: m.Name, IsHidden: m.IsHidden, SortOrder: m.SortOrder})
	}
	for _, t := range f.RaidTargets {
		seed.RaidTargets = append(seed.RaidTargets, domain.RaidTarget{ID: t.ID, Kind: domain.RaidTargetKind(t.Kind), Name: t.Name, IsEnabled: t.IsEnabled, SortOrder: t.SortOrder})
	}
	return seed, nil
}
