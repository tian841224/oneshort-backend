// 用途：驗證公會 BOSS 設定與角色配對偏好的領域驗證、重複合併與錯誤欄位回報。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func requireInvalidField(t *testing.T, err error, wantField string) {
	t.Helper()
	testkit.RequireCode(t, err, domain.ErrInvalid.Code)
	var appErr *apperr.Error
	require.ErrorAs(t, err, &appErr)
	require.NotEmpty(t, appErr.Fields)
	require.Equal(t, wantField, appErr.Fields[0].Field)
}

func TestValidateBossConfigs_ValidAndDefaults(t *testing.T) {
	bossA := uuid.New()
	bossB := uuid.New()
	validBosses := map[uuid.UUID]bool{bossA: true, bossB: true}
	validJobs := map[int16]bool{112: true, 122: true, 212: true}

	// 允許 max_count 省略或 null 時預設等於 count，也允許 sum(max_count) > max_members。
	out, err := domain.ValidateBossConfigs([]domain.BossConfigInput{
		{
			RaidTargetID: bossA,
			MaxMembers:   6,
			MinLevel:     100,
			Enabled:      true,
			JobSlots: []domain.JobSlotInput{
				{JobClassIDs: []int16{112, 122}, Count: 1, MaxCount: opt.Absent[int16]()},
				{JobClassIDs: []int16{212}, Count: 2, MaxCount: opt.Null[int16]()},
				{JobClassIDs: []int16{112}, Count: 1, MaxCount: opt.Of[int16](5)},
			},
		},
		{
			RaidTargetID: bossB,
			MaxMembers:   1,
			MinLevel:     1,
			Enabled:      false,
		},
	}, validBosses, validJobs)
	require.NoError(t, err)
	require.Len(t, out, 2)
	require.Equal(t, []domain.JobSlotRule{
		{JobClassIDs: []int16{112, 122}, Count: 1, MaxCount: 1},
		{JobClassIDs: []int16{212}, Count: 2, MaxCount: 2},
		{JobClassIDs: []int16{112}, Count: 1, MaxCount: 5},
	}, out[0].JobSlots)
	require.NotNil(t, out[1].JobSlots)
	require.Empty(t, out[1].JobSlots)

	// 空清單允許清空所有 BOSS 設定。
	cleared, err := domain.ValidateBossConfigs(nil, validBosses, validJobs)
	require.NoError(t, err)
	require.Empty(t, cleared)
}

func TestValidateBossConfigs_RejectsInvalidInputs(t *testing.T) {
	bossA := uuid.New()
	bossUnknown := uuid.New()
	validBosses := map[uuid.UUID]bool{bossA: true}
	validJobs := map[int16]bool{112: true, 122: true}

	cases := map[string]struct {
		inputs    []domain.BossConfigInput
		wantField string
	}{
		"未知或停用目標": {
			inputs:    []domain.BossConfigInput{{RaidTargetID: bossUnknown, MaxMembers: 6, MinLevel: 1}},
			wantField: "items[0].raid_target_id",
		},
		"重複目標": {
			inputs: []domain.BossConfigInput{
				{RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1},
				{RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1},
			},
			wantField: "items[1].raid_target_id",
		},
		"人數上限為 0": {
			inputs:    []domain.BossConfigInput{{RaidTargetID: bossA, MaxMembers: 0, MinLevel: 1}},
			wantField: "items[0].max_members",
		},
		"人數上限超過 6": {
			inputs:    []domain.BossConfigInput{{RaidTargetID: bossA, MaxMembers: 7, MinLevel: 1}},
			wantField: "items[0].max_members",
		},
		"最低等級為 0": {
			inputs:    []domain.BossConfigInput{{RaidTargetID: bossA, MaxMembers: 6, MinLevel: 0}},
			wantField: "items[0].min_level",
		},
		"最低等級超過 200": {
			inputs:    []domain.BossConfigInput{{RaidTargetID: bossA, MaxMembers: 6, MinLevel: 201}},
			wantField: "items[0].min_level",
		},
		"職業欄為空": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: nil, Count: 1}},
			}},
			wantField: "items[0].job_slots[0].job_class_ids",
		},
		"職業重複": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: []int16{112, 112}, Count: 1}},
			}},
			wantField: "items[0].job_slots[0].job_class_ids",
		},
		"職業不存在": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: []int16{999}, Count: 1}},
			}},
			wantField: "items[0].job_slots[0].job_class_ids",
		},
		"count 小於 1": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: []int16{112}, Count: 0}},
			}},
			wantField: "items[0].job_slots[0].count",
		},
		"max_count 小於 count": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 6, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: []int16{112}, Count: 3, MaxCount: opt.Of[int16](2)}},
			}},
			wantField: "items[0].job_slots[0].max_count",
		},
		"max_count 超過 max_members": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 4, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{{JobClassIDs: []int16{112}, Count: 1, MaxCount: opt.Of[int16](5)}},
			}},
			wantField: "items[0].job_slots[0].max_count",
		},
		"需求總人數超過 max_members": {
			inputs: []domain.BossConfigInput{{
				RaidTargetID: bossA, MaxMembers: 4, MinLevel: 1,
				JobSlots: []domain.JobSlotInput{
					{JobClassIDs: []int16{112}, Count: 2},
					{JobClassIDs: []int16{122}, Count: 3},
				},
			}},
			wantField: "items[0].job_slots",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := domain.ValidateBossConfigs(tc.inputs, validBosses, validJobs)
			requireInvalidField(t, err, tc.wantField)
		})
	}
}

func TestNormalizePreferences_MergesAndDefaults(t *testing.T) {
	charA := uuid.New()
	charB := uuid.New()
	boss1 := uuid.New()
	boss2 := uuid.New()
	owned := map[uuid.UUID]bool{charA: true, charB: true}
	bosses := map[uuid.UUID]bool{boss1: true, boss2: true}
	existing := map[uuid.UUID]domain.ExistingPreference{
		charA: {AutoSchedule: false, ConfirmedThisWeek: true},
	}

	// charA 重複出現兩次：保留 boss 首次順序、時段排序去重，並取最後明確值；
	// charB 是新角色，省略 auto_schedule 預設 true、confirmed_this_week 預設 false。
	out, err := domain.NormalizePreferences([]domain.PreferenceInput{
		{
			CharacterID:       charA,
			BossIDs:           []uuid.UUID{boss2, boss1, boss2},
			TimeSlots:         []int{48, 0},
			AutoSchedule:      opt.Of(true),
			ConfirmedThisWeek: opt.Of(false),
		},
		{
			CharacterID: charB,
			BossIDs:     []uuid.UUID{boss1},
			TimeSlots:   []int{10},
		},
		{
			CharacterID:       charA,
			BossIDs:           []uuid.UUID{boss1},
			TimeSlots:         []int{335, 0},
			AutoSchedule:      opt.Absent[bool](),
			ConfirmedThisWeek: opt.Of(true),
		},
	}, owned, bosses, existing)
	require.NoError(t, err)
	require.Len(t, out, 2)

	require.Equal(t, charA, out[0].CharacterID)
	require.Equal(t, []uuid.UUID{boss2, boss1}, out[0].BossIDs)
	require.Equal(t, []int{0, 48, 335}, out[0].TimeSlots)
	require.Len(t, out[0].TimeSlotsBits, 336)
	require.Equal(t, byte('1'), out[0].TimeSlotsBits[0])
	require.Equal(t, byte('1'), out[0].TimeSlotsBits[48])
	require.Equal(t, byte('1'), out[0].TimeSlotsBits[335])
	require.True(t, out[0].AutoSchedule)
	require.True(t, out[0].ConfirmedThisWeek)

	require.Equal(t, charB, out[1].CharacterID)
	require.Equal(t, []uuid.UUID{boss1}, out[1].BossIDs)
	require.Equal(t, []int{10}, out[1].TimeSlots)
	require.True(t, out[1].AutoSchedule)
	require.False(t, out[1].ConfirmedThisWeek)

	// 既有角色全部省略時維持原值。
	kept, err := domain.NormalizePreferences([]domain.PreferenceInput{
		{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{5}},
	}, owned, bosses, existing)
	require.NoError(t, err)
	require.False(t, kept[0].AutoSchedule)
	require.True(t, kept[0].ConfirmedThisWeek)

	// 既有確認為 true 時，明確傳入 false 應取消確認。
	cancelled, err := domain.NormalizePreferences([]domain.PreferenceInput{
		{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{5}, ConfirmedThisWeek: opt.Of(false)},
	}, owned, bosses, existing)
	require.NoError(t, err)
	require.False(t, cancelled[0].AutoSchedule)
	require.False(t, cancelled[0].ConfirmedThisWeek)
}

func TestNormalizePreferences_RejectsInvalidInputs(t *testing.T) {
	charA := uuid.New()
	otherChar := uuid.New()
	boss1 := uuid.New()
	disabledBoss := uuid.New()
	owned := map[uuid.UUID]bool{charA: true}
	bosses := map[uuid.UUID]bool{boss1: true}

	cases := map[string]struct {
		inputs    []domain.PreferenceInput
		wantField string
	}{
		"非本人或已停用角色": {
			inputs:    []domain.PreferenceInput{{CharacterID: otherChar, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{0}}},
			wantField: "items[0].character_id",
		},
		"空 boss_ids": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: nil, TimeSlots: []int{0}}},
			wantField: "items[0].boss_ids",
		},
		"未在公會啟用的 Boss": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{disabledBoss}, TimeSlots: []int{0}}},
			wantField: "items[0].boss_ids",
		},
		"空 time_slots": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{}}},
			wantField: "items[0].time_slots",
		},
		"負數時段": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{-1}}},
			wantField: "items[0].time_slots",
		},
		"時段等於 336": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{336}}},
			wantField: "items[0].time_slots",
		},
		"auto_schedule 明確 null": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{0}, AutoSchedule: opt.Null[bool]()}},
			wantField: "items[0].auto_schedule",
		},
		"confirmed_this_week 明確 null": {
			inputs:    []domain.PreferenceInput{{CharacterID: charA, BossIDs: []uuid.UUID{boss1}, TimeSlots: []int{0}, ConfirmedThisWeek: opt.Null[bool]()}},
			wantField: "items[0].confirmed_this_week",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := domain.NormalizePreferences(tc.inputs, owned, bosses, nil)
			requireInvalidField(t, err, tc.wantField)
		})
	}
}
