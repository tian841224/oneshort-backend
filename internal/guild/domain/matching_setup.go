// 用途：驗證公會 BOSS 設定與職業需求範本，並正規化與合併角色配對偏好及每週確認狀態。

package domain

import (
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// MaxBossMembers 是公會配對 BOSS 隊伍的人數上限（同隊伍最大席位數）。
const (
	MaxBossMembers = 6
	MaxJobClassIDs = 64 // 每組職業需求可列的職業數上限
)

// 角色偏好請求在合併重複項目前的筆數上限，遠高於單一帳號的角色數與可選 BOSS 數。
const (
	MaxPreferenceItems   = 100
	MaxPreferenceBossIDs = 64
)

// JobSlotRule 是已驗證並持久化至 jsonb 的單組職業需求範本。
type JobSlotRule struct {
	JobClassIDs []int16 `json:"job_class_ids"`
	Count       int16   `json:"count"`
	MaxCount    int16   `json:"max_count"`
}

// JobSlotInput 是設定 BOSS 職業需求時的單筆輸入。
type JobSlotInput struct {
	JobClassIDs []int16
	Count       int16
	MaxCount    opt.Optional[int16]
}

// BossConfigInput 是更新單一公會 BOSS 設定的輸入。
type BossConfigInput struct {
	RaidTargetID uuid.UUID
	MaxMembers   int16
	MinLevel     int16
	JobSlots     []JobSlotInput
	Enabled      bool
}

// ValidatedBossConfig 是通過所有業務不變量驗證的公會 BOSS 設定。
type ValidatedBossConfig struct {
	RaidTargetID uuid.UUID
	MaxMembers   int16
	MinLevel     int16
	JobSlots     []JobSlotRule
	Enabled      bool
}

// ValidateBossConfigs 驗證整份公會 BOSS 設定並填入預設 max_count。
func ValidateBossConfigs(inputs []BossConfigInput, validBosses map[uuid.UUID]bool, validJobs map[int16]bool) ([]ValidatedBossConfig, error) {
	seenBosses := make(map[uuid.UUID]bool, len(inputs))
	out := make([]ValidatedBossConfig, 0, len(inputs))
	for i, in := range inputs {
		if in.RaidTargetID == uuid.Nil || !validBosses[in.RaidTargetID] {
			return nil, invalidField(fmt.Sprintf("items[%d].raid_target_id", i), "指定的 BOSS 目標不存在或未啟用")
		}
		if seenBosses[in.RaidTargetID] {
			return nil, invalidField(fmt.Sprintf("items[%d].raid_target_id", i), "同一個 BOSS 目標不可重複設定")
		}
		seenBosses[in.RaidTargetID] = true

		if in.MaxMembers < 1 || in.MaxMembers > MaxBossMembers {
			return nil, invalidField(fmt.Sprintf("items[%d].max_members", i), fmt.Sprintf("人數上限必須介於 1 到 %d 之間", MaxBossMembers))
		}
		if !level.Valid(int(in.MinLevel)) {
			return nil, invalidField(fmt.Sprintf("items[%d].min_level", i), fmt.Sprintf("最低等級必須介於 %d 到 %d 之間", level.Min, level.Max))
		}

		slots, err := validateJobSlots(i, in.MaxMembers, in.JobSlots, validJobs)
		if err != nil {
			return nil, err
		}
		out = append(out, ValidatedBossConfig{
			RaidTargetID: in.RaidTargetID,
			MaxMembers:   in.MaxMembers,
			MinLevel:     in.MinLevel,
			JobSlots:     slots,
			Enabled:      in.Enabled,
		})
	}
	return out, nil
}

func validateJobSlots(bossIdx int, maxMembers int16, inputs []JobSlotInput, validJobs map[int16]bool) ([]JobSlotRule, error) {
	rules := make([]JobSlotRule, 0, len(inputs))
	var totalMin int32
	for j, slot := range inputs {
		if len(slot.JobClassIDs) == 0 || len(slot.JobClassIDs) > MaxJobClassIDs {
			return nil, invalidField(fmt.Sprintf("items[%d].job_slots[%d].job_class_ids", bossIdx, j),
				fmt.Sprintf("每組職業需求須包含 1 到 %d 個職業", MaxJobClassIDs))
		}
		seenJobs := make(map[int16]bool, len(slot.JobClassIDs))
		jobIDs := make([]int16, 0, len(slot.JobClassIDs))
		for _, jobID := range slot.JobClassIDs {
			if !validJobs[jobID] {
				return nil, invalidField(fmt.Sprintf("items[%d].job_slots[%d].job_class_ids", bossIdx, j), "職業代碼不存在")
			}
			if seenJobs[jobID] {
				return nil, invalidField(fmt.Sprintf("items[%d].job_slots[%d].job_class_ids", bossIdx, j), "同一組職業需求不可重複指定相同職業")
			}
			seenJobs[jobID] = true
			jobIDs = append(jobIDs, jobID)
		}

		if slot.Count < 1 || slot.Count > maxMembers {
			return nil, invalidField(fmt.Sprintf("items[%d].job_slots[%d].count", bossIdx, j), "最少人數須介於 1 到人數上限之間")
		}
		maxCount := slot.Count
		if v, ok := slot.MaxCount.Value(); ok {
			maxCount = v
		}
		if maxCount < slot.Count || maxCount > maxMembers {
			return nil, invalidField(fmt.Sprintf("items[%d].job_slots[%d].max_count", bossIdx, j), "最多人數須介於最少人數與人數上限之間")
		}

		totalMin += int32(slot.Count)
		if totalMin > int32(maxMembers) {
			return nil, invalidField(fmt.Sprintf("items[%d].job_slots", bossIdx), "職業需求的最少人數總和不可超過人數上限")
		}
		rules = append(rules, JobSlotRule{
			JobClassIDs: jobIDs,
			Count:       slot.Count,
			MaxCount:    maxCount,
		})
	}
	return rules, nil
}

// PreferenceInput 是單一角色配對偏好的請求輸入。
type PreferenceInput struct {
	CharacterID       uuid.UUID
	BossIDs           []uuid.UUID
	TimeSlots         []int
	AutoSchedule      opt.Optional[bool]
	ConfirmedThisWeek opt.Optional[bool]
}

// ExistingPreference 記錄角色目前在該公會與本週期既有的偏好選項，供省略欄位沿用原值。
type ExistingPreference struct {
	AutoSchedule      bool
	ConfirmedThisWeek bool
}

// NormalizedPreference 是完成驗證與同角色合併後的標準化偏好設定。
type NormalizedPreference struct {
	CharacterID       uuid.UUID
	BossIDs           []uuid.UUID
	TimeSlots         []int
	TimeSlotsBits     string
	AutoSchedule      bool
	ConfirmedThisWeek bool
}

type mergedPreference struct {
	charID            uuid.UUID
	bossIDs           []uuid.UUID
	seenBosses        map[uuid.UUID]bool
	slotSet           map[int]bool
	autoSchedule      bool
	confirmedThisWeek bool
}

// NormalizePreferences 驗證每筆偏好並合併重複出現的同一角色（保留首次 Boss 順位、排序去重時段，取最後明確開關值）。
func NormalizePreferences(
	inputs []PreferenceInput,
	ownedActiveChars map[uuid.UUID]bool,
	enabledGuildBosses map[uuid.UUID]bool,
	existing map[uuid.UUID]ExistingPreference,
) ([]NormalizedPreference, error) {
	order := make([]uuid.UUID, 0, len(inputs))
	byChar := make(map[uuid.UUID]*mergedPreference, len(inputs))

	for i, in := range inputs {
		if in.CharacterID == uuid.Nil || !ownedActiveChars[in.CharacterID] {
			return nil, invalidField(fmt.Sprintf("items[%d].character_id", i), "角色不存在、已停用或不屬於目前帳號")
		}
		if len(in.BossIDs) == 0 {
			return nil, invalidField(fmt.Sprintf("items[%d].boss_ids", i), "至少須選擇一個公會已啟用的 BOSS")
		}
		for _, bid := range in.BossIDs {
			if bid == uuid.Nil || !enabledGuildBosses[bid] {
				return nil, invalidField(fmt.Sprintf("items[%d].boss_ids", i), "包含公會未啟用或不存在的 BOSS")
			}
		}
		if len(in.TimeSlots) == 0 {
			return nil, invalidField(fmt.Sprintf("items[%d].time_slots", i), "至少須選擇一個可參加時段")
		}
		for _, slot := range in.TimeSlots {
			if !gamecalendar.ValidSlot(slot) {
				return nil, invalidField(fmt.Sprintf("items[%d].time_slots", i), "時段編號必須介於 0 到 335 之間")
			}
		}
		if in.AutoSchedule.IsNull() {
			return nil, invalidField(fmt.Sprintf("items[%d].auto_schedule", i), "auto_schedule 不可為 null")
		}
		if in.ConfirmedThisWeek.IsNull() {
			return nil, invalidField(fmt.Sprintf("items[%d].confirmed_this_week", i), "confirmed_this_week 不可為 null")
		}

		acc, exists := byChar[in.CharacterID]
		if !exists {
			auto := true
			confirmed := false
			if prev, ok := existing[in.CharacterID]; ok {
				auto = prev.AutoSchedule
				confirmed = prev.ConfirmedThisWeek
			}
			acc = &mergedPreference{
				charID:            in.CharacterID,
				seenBosses:        make(map[uuid.UUID]bool, len(in.BossIDs)),
				slotSet:           make(map[int]bool, len(in.TimeSlots)),
				autoSchedule:      auto,
				confirmedThisWeek: confirmed,
			}
			byChar[in.CharacterID] = acc
			order = append(order, in.CharacterID)
		}

		for _, bid := range in.BossIDs {
			if !acc.seenBosses[bid] {
				acc.seenBosses[bid] = true
				acc.bossIDs = append(acc.bossIDs, bid)
			}
		}
		for _, slot := range in.TimeSlots {
			acc.slotSet[slot] = true
		}
		if v, ok := in.AutoSchedule.Value(); ok {
			acc.autoSchedule = v
		}
		if v, ok := in.ConfirmedThisWeek.Value(); ok {
			acc.confirmedThisWeek = v
		}
	}

	out := make([]NormalizedPreference, 0, len(order))
	for _, cid := range order {
		acc := byChar[cid]
		slots := make([]int, 0, len(acc.slotSet))
		for s := range acc.slotSet {
			slots = append(slots, s)
		}
		slices.Sort(slots)
		bits, ok := gamecalendar.EncodeBitString(slots)
		if !ok {
			return nil, ErrInvalid
		}
		out = append(out, NormalizedPreference{
			CharacterID:       cid,
			BossIDs:           acc.bossIDs,
			TimeSlots:         slots,
			TimeSlotsBits:     bits,
			AutoSchedule:      acc.autoSchedule,
			ConfirmedThisWeek: acc.confirmedThisWeek,
		})
	}
	return out, nil
}

func invalidField(field, msg string) error {
	return ErrInvalid.WithFields(apperr.FieldError{
		Field:   field,
		Code:    ErrInvalid.Code,
		Message: msg,
	})
}
