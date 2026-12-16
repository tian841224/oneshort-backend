// 用途：讀取並解析本目錄的參照資料 JSON，轉成 catalog.Seed 交給 `oneshort seed-catalog` 寫入。
// 檔案讀取與 JSON 格式只在這裡處理；資料內容是否合法由 catalog.Seed.Validate 檢查。

package catalogdata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog"
)

// seedFiles 對應三個 JSON 檔的格式。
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

// Load 解析執行檔內嵌的參照資料。
func Load() (catalog.Seed, error) { return Parse(FS) }

// Parse 讀取 src 裡的 job_classes.json、maps.json、raid_targets.json 並轉成 catalog.Seed。
// 缺檔或 JSON 格式錯誤時回傳錯誤；不檢查資料內容。
func Parse(src fs.FS) (catalog.Seed, error) {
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
			return catalog.Seed{}, fmt.Errorf("catalogdata: 讀取 %s 失敗: %w", file.name, err)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(file.dst); err != nil {
			return catalog.Seed{}, fmt.Errorf("catalogdata: 解析 %s 失敗: %w", file.name, err)
		}
	}
	var seed catalog.Seed
	for _, j := range f.JobClasses {
		seed.JobClasses = append(seed.JobClasses, catalog.JobClass{ID: j.ID, Name: j.Name})
	}
	for _, m := range f.Maps {
		seed.Maps = append(seed.Maps, catalog.Map{
			ID: m.ID, GameMapID: m.GameMapID, Code: m.Code, Region: m.Region,
			Name: m.Name, SortOrder: m.SortOrder,
		})
	}
	for _, t := range f.RaidTargets {
		seed.RaidTargets = append(seed.RaidTargets, catalog.RaidTarget{
			ID: t.ID, Kind: catalog.RaidTargetKind(t.Kind), Name: t.Name,
			IsEnabled: t.IsEnabled, SortOrder: t.SortOrder,
		})
	}
	return seed, nil
}
