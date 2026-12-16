// 用途：驗證本週手動補配的時段邊界，以及單次篩選和覆寫 BOSS 設定的規則。

package domain_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPlan_StoresNamedResultLists(t *testing.T) {
	plan := domain.Plan{Parties: []domain.PlannedParty{}, Skipped: []domain.MatchExclusion{}, Unmatched: []domain.MatchExclusion{}}
	data, err := json.Marshal(plan)
	require.NoError(t, err)
	require.JSONEq(t, `{"parties":[],"skipped":[],"unmatched":[]}`, string(data))
}

func TestParseMatchWeek_DefaultsToNextWeek(t *testing.T) {
	for raw, want := range map[string]domain.MatchWeek{"": domain.WeekNext, "NEXT": domain.WeekNext, "CURRENT": domain.WeekCurrent} {
		got, err := domain.ParseMatchWeek(raw)
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.True(t, got.Valid())
	}
	for _, raw := range []string{"LAST", "current", " NEXT "} {
		got, err := domain.ParseMatchWeek(raw)
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)
		require.False(t, got.Valid())
	}
}

func TestValidateMatchHistoryStatus_OnlyAcceptsGenerated(t *testing.T) {
	require.NoError(t, domain.ValidateMatchHistoryStatus("GENERATED"))
	for _, raw := range []string{"", "DRAFT", "CANCELLED", "generated"} {
		testkit.RequireCode(t, domain.ValidateMatchHistoryStatus(raw), domain.ErrInvalid.Code)
	}
}

func matchConfigs() []domain.ValidatedBossConfig {
	return []domain.ValidatedBossConfig{
		{
			RaidTargetID: uuid.UUID{1}, MaxMembers: 4, MinLevel: 90, Enabled: true,
			JobSlots: []domain.JobSlotRule{{JobClassIDs: []int16{112}, Count: 1, MaxCount: 2}},
		},
		{RaidTargetID: uuid.UUID{2}, MaxMembers: 2, MinLevel: 1, Enabled: false},
		{RaidTargetID: uuid.UUID{3}, MaxMembers: 6, MinLevel: 100, Enabled: true},
	}
}

func TestMatchOptions_SelectsOnlyEnabledBossesAndAppliesOneTimeRules(t *testing.T) {
	configs := matchConfigs()
	got, err := (domain.MatchOptions{}).Apply(configs, nil)
	require.NoError(t, err)
	require.Equal(t, []domain.MatchBoss{
		{ValidatedBossConfig: configs[0]},
		{ValidatedBossConfig: configs[2]},
	}, got)

	options := domain.MatchOptions{
		BossIDs: []uuid.UUID{{3}, {1}},
		Overrides: []domain.BossOverride{
			{BossID: uuid.UUID{1}, MinMembers: opt.Of[int16](3)},
			{
				BossID: uuid.UUID{3}, MinLevel: opt.Of[int16](200),
				JobSlots: &[]domain.JobSlotInput{{JobClassIDs: []int16{112, 122}, Count: 2}},
			},
		},
	}
	got, err = options.Apply(configs, map[int16]bool{112: true, 122: true})
	require.NoError(t, err)
	want := matchConfigs()
	want[2].MinLevel = 200
	want[2].JobSlots = []domain.JobSlotRule{{JobClassIDs: []int16{112, 122}, Count: 2, MaxCount: 2}}
	require.Equal(t, []domain.MatchBoss{
		{ValidatedBossConfig: want[0], MinMembers: 3},
		{ValidatedBossConfig: want[2]},
	}, got)

	options = domain.MatchOptions{
		BossIDs: []uuid.UUID{{1}},
		Overrides: []domain.BossOverride{
			{BossID: uuid.UUID{1}, MinMembers: opt.Of[int16](1), MinLevel: opt.Of[int16](1), JobSlots: &[]domain.JobSlotInput{}},
		},
	}
	got, err = options.Apply(configs, nil)
	require.NoError(t, err)
	want[0].MinLevel = 1
	want[0].JobSlots = []domain.JobSlotRule{}
	require.Equal(t, []domain.MatchBoss{{ValidatedBossConfig: want[0], MinMembers: 1}}, got)
	require.Equal(t, matchConfigs(), configs)
}

func TestMatchOptions_RejectsInvalidSelectionsAndOverrides(t *testing.T) {
	change := domain.BossOverride{BossID: uuid.UUID{1}, MinMembers: opt.Of[int16](2)}
	id := uuid.UUID{1}
	cases := map[string]domain.MatchOptions{
		"unknown boss":        {BossIDs: []uuid.UUID{{9}}},
		"disabled boss":       {BossIDs: []uuid.UUID{{2}}},
		"duplicate boss":      {BossIDs: []uuid.UUID{id, id}},
		"unknown override":    {Overrides: []domain.BossOverride{{BossID: uuid.UUID{9}, MinLevel: opt.Of[int16](90)}}},
		"disabled override":   {Overrides: []domain.BossOverride{{BossID: uuid.UUID{2}, MinLevel: opt.Of[int16](90)}}},
		"duplicate override":  {Overrides: []domain.BossOverride{change, change}},
		"unselected override": {BossIDs: []uuid.UUID{{3}}, Overrides: []domain.BossOverride{change}},
		"empty override":      {Overrides: []domain.BossOverride{{BossID: id}}},
		"null minimum":        {Overrides: []domain.BossOverride{{BossID: id, MinMembers: opt.Null[int16]()}}},
		"zero minimum":        {Overrides: []domain.BossOverride{{BossID: id, MinMembers: opt.Of[int16](0)}}},
		"minimum too high":    {Overrides: []domain.BossOverride{{BossID: id, MinMembers: opt.Of[int16](5)}}},
		"null level":          {Overrides: []domain.BossOverride{{BossID: id, MinLevel: opt.Null[int16]()}}},
		"zero level":          {Overrides: []domain.BossOverride{{BossID: id, MinLevel: opt.Of[int16](0)}}},
		"level too high":      {Overrides: []domain.BossOverride{{BossID: id, MinLevel: opt.Of[int16](201)}}},
		"unknown job": {Overrides: []domain.BossOverride{{
			BossID: id, JobSlots: &[]domain.JobSlotInput{{JobClassIDs: []int16{122}, Count: 1}},
		}}},
		"required seats exceed capacity": {Overrides: []domain.BossOverride{{
			BossID: id, JobSlots: &[]domain.JobSlotInput{{JobClassIDs: []int16{112}, Count: 5}},
		}}},
	}
	for name, options := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := options.Apply(matchConfigs(), map[int16]bool{112: true})
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
			require.Nil(t, got)
		})
	}
}

func TestBuildMatchPlan_IgnoresElapsedSlots(t *testing.T) {
	in := smallRoster()
	in.FirstSlot = 8
	in.Characters[0].TimeSlots = []int{7, 10, 8}
	in.Characters[1].TimeSlots = []int{8, 7}
	in.Characters[2].TimeSlots = []int{7}
	in.Characters[3].TimeSlots = []int{7, 15}
	got, err := domain.BuildMatchPlan(in)
	require.NoError(t, err)
	require.Len(t, got.Parties, 1)
	require.Equal(t, 8, got.Parties[0].TimeSlot)
	require.Equal(t, uuid.UUID{1}, got.Parties[0].Slots[0].CharacterID)
	require.Equal(t, uuid.UUID{2}, got.Parties[0].Slots[1].CharacterID)
	require.Equal(t, []domain.MatchExclusion{{CharacterID: uuid.UUID{3}, Reason: domain.NoEligibleBoss}}, got.Skipped)
	require.Equal(t, []domain.MatchExclusion{{CharacterID: uuid.UUID{4}, Reason: domain.InsufficientCandidates}}, got.Unmatched)
	require.Equal(t, []int{7, 10, 8}, in.Characters[0].TimeSlots)
}

func TestBuildMatchPlan_PreservesSkipReasonsAfterFinalSlot(t *testing.T) {
	in := smallRoster()
	in.FirstSlot = 336
	in.RequireDiscord = true
	in.AssignedCharacterIDs = []uuid.UUID{{1}}
	in.Characters[1].AutoSchedule = false
	in.Characters[2].HasDiscord = true
	in.Characters[2].AutoSchedule = false
	in.Characters[3].HasDiscord = true
	in.Characters[3].TimeSlots = []int{335}
	got, err := domain.BuildMatchPlan(in)
	require.NoError(t, err)
	require.Empty(t, got.Parties)
	require.Empty(t, got.Unmatched)
	require.Equal(t, []domain.MatchExclusion{
		{CharacterID: uuid.UUID{1}, Reason: domain.AlreadyAssigned},
		{CharacterID: uuid.UUID{2}, Reason: domain.DiscordRequired},
		{CharacterID: uuid.UUID{3}, Reason: domain.NotParticipating},
		{CharacterID: uuid.UUID{4}, Reason: domain.NoEligibleBoss},
	}, got.Skipped)
}

func TestBuildMatchPlan_RejectsInvalidFirstSlot(t *testing.T) {
	for _, slot := range []int{-1, 337} {
		in := smallRoster()
		in.FirstSlot = slot
		got, err := domain.BuildMatchPlan(in)
		testkit.RequireCode(t, err, domain.ErrInvalid.Code)
		require.Equal(t, domain.Plan{}, got)
	}
}
