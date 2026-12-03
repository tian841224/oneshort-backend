// Package domain 放 catalog 的業務規則：參照資料的型別，以及寫入前的資料檢查。
//
// 用途：catalog 是唯讀參照資料，沒有需要保護的狀態變化，所以型別是欄位公開的單純值；
// 有不變量要維護的聚合（例如隊伍）要改用不公開欄位（docs/framework/03 §2.2）。
package domain

import (
	"fmt"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// RaidTargetKind 是目標種類：BOSS 或 GROUP（組隊任務）。
type RaidTargetKind string

// 目標種類。
const (
	RaidTargetBoss  RaidTargetKind = "BOSS"
	RaidTargetGroup RaidTargetKind = "GROUP"
)

// Valid 回傳 k 是否為已知的種類。
func (k RaidTargetKind) Valid() bool { return k == RaidTargetBoss || k == RaidTargetGroup }

// ParseRaidTargetKind 把外部輸入轉成種類；由 app 呼叫，httpapi 只傳字串、不 import domain。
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

// RaidTarget 是 BOSS 或組隊任務目標。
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

// Seed 是 seed-catalog 一次寫入的完整參照資料。
type Seed struct {
	JobClasses  []JobClass
	Maps        []Map
	RaidTargets []RaidTarget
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
			bad(f, "id %d must be unique and >= 0", j.ID)
		}
		jobIDs[j.ID] = true
		if !textOK(j.Name, maxJobClassName) {
			bad(f, "name must be 1-%d characters", maxJobClassName)
		}
	}

	mapIDs := map[int32]bool{}
	for i, m := range s.Maps {
		f := fmt.Sprintf("maps[%d]", i)
		if m.ID < 1001 || m.ID > 99999 || mapIDs[m.ID] {
			bad(f, "id %d must be unique and within 1001-99999", m.ID)
		}
		mapIDs[m.ID] = true
		if m.Code != fmt.Sprintf("%05d", m.ID) {
			bad(f, "code %q must be the id padded to 5 digits", m.Code)
		}
		if m.GameMapID != nil && *m.GameMapID <= 0 {
			bad(f, "game_map_id must be positive or null")
		}
		if !textOK(m.Region, maxMapText) || !textOK(m.Name, maxMapText) {
			bad(f, "region and name must be 1-%d characters", maxMapText)
		}
	}

	targetIDs, names := map[uuid.UUID]bool{}, map[string]bool{}
	for i, t := range s.RaidTargets {
		f := fmt.Sprintf("raid_targets[%d]", i)
		if t.ID == uuid.Nil || targetIDs[t.ID] {
			bad(f, "id must be a unique non-nil UUID")
		}
		targetIDs[t.ID] = true
		if !t.Kind.Valid() {
			bad(f, "kind %q must be BOSS or GROUP", t.Kind)
		}
		if names[t.Name] {
			bad(f, "duplicate name %s", t.Name)
		}
		names[t.Name] = true
		if !textOK(t.Name, maxTargetName) {
			bad(f, "name must be 1-%d characters", maxTargetName)
		}
	}

	if len(fields) > 0 {
		return ErrSeedInvalid.WithFields(fields...)
	}
	return nil
}
