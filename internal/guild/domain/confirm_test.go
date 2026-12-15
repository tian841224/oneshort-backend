// 用途：驗證幹部確認配對草案時的換人限制、名冊異動與已佔席角色的處理。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func confirmationRoster() (domain.PlannedParty, domain.ConfirmationFacts) {
	party := domain.PlannedParty{
		BossID: uuid.UUID{10}, TimeSlot: 8, MinMembers: 3, MinLevel: 100, LeaderCharacterID: uuid.UUID{1},
		Slots: []domain.PlannedSlot{
			{CharacterID: uuid.UUID{1}, JobClassIDs: []int16{112}, Required: true},
			{CharacterID: uuid.UUID{2}, JobClassIDs: []int16{112, 122}, Required: true},
			{CharacterID: uuid.UUID{3}},
			{CharacterID: uuid.UUID{4}},
		},
	}
	facts := domain.ConfirmationFacts{
		EnabledBosses: map[uuid.UUID]bool{party.BossID: true},
		Characters:    make(map[uuid.UUID]domain.MatchCharacter),
	}
	for i, job := range []int16{112, 112, 122, 212, 232} {
		id := uuid.UUID{byte(i + 1)}
		facts.Characters[id] = domain.MatchCharacter{
			NormalizedPreference: domain.NormalizedPreference{CharacterID: id},
			AccountID:            uuid.UUID{20, id[0]}, JobClassID: job, Level: 100,
		}
	}
	return party, facts
}

func TestConfirmMatchPlan_AllowsManualAssignmentsOutsidePreferences(t *testing.T) {
	party, facts := confirmationRoster()
	other := party
	other.TimeSlot = 9
	replacement := facts.Characters[uuid.UUID{5}]
	replacement.AccountID = facts.Characters[uuid.UUID{2}].AccountID
	replacement.BossIDs = []uuid.UUID{{11}}
	replacement.TimeSlots = []int{30}
	facts.Characters[replacement.CharacterID] = replacement
	override := domain.PartyOverride{
		PartyIndex: 1, LeaderCharacterID: uuid.UUID{5},
		CharacterIDs: []uuid.UUID{{2}, {3}, {}, {5}},
	}
	got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{party, other}, []domain.PartyOverride{override}, facts)
	require.NoError(t, err)
	original, _ := confirmationRoster()
	want, _ := confirmationRoster()
	want.TimeSlot = 9
	want.LeaderCharacterID = uuid.UUID{5}
	want.Slots[0].CharacterID = uuid.UUID{2}
	want.Slots[1].CharacterID = uuid.UUID{3}
	want.Slots[2].CharacterID = uuid.Nil
	want.Slots[3].CharacterID = uuid.UUID{5}
	require.Equal(t, []domain.PlannedParty{original, want}, got)
	require.Equal(t, original.Slots, other.Slots)
	require.Equal(t, []uuid.UUID{{2}, {3}, {}, {5}}, override.CharacterIDs)
}

func TestConfirmMatchPlan_RejectsInvalidOverride(t *testing.T) {
	valid := domain.PartyOverride{
		LeaderCharacterID: uuid.UUID{2},
		CharacterIDs:      []uuid.UUID{{1}, {2}, {3}, {}},
	}
	cases := map[string][]domain.PartyOverride{
		"negative index":    {{PartyIndex: -1, LeaderCharacterID: uuid.UUID{2}, CharacterIDs: valid.CharacterIDs}},
		"unknown index":     {{PartyIndex: 1, LeaderCharacterID: uuid.UUID{2}, CharacterIDs: valid.CharacterIDs}},
		"duplicate index":   {valid, valid},
		"missing slot":      {{LeaderCharacterID: uuid.UUID{2}, CharacterIDs: valid.CharacterIDs[:3]}},
		"extra slot":        {{LeaderCharacterID: uuid.UUID{2}, CharacterIDs: []uuid.UUID{{1}, {2}, {3}, {}, {}}}},
		"missing leader":    {{CharacterIDs: valid.CharacterIDs}},
		"non-member leader": {{LeaderCharacterID: uuid.UUID{5}, CharacterIDs: valid.CharacterIDs}},
		"repeat character":  {{LeaderCharacterID: uuid.UUID{2}, CharacterIDs: []uuid.UUID{{1}, {2}, {3}, {2}}}},
		"below minimum":     {{LeaderCharacterID: uuid.UUID{2}, CharacterIDs: []uuid.UUID{{1}, {2}, {}, {}}}},
		"vacant mandatory":  {{LeaderCharacterID: uuid.UUID{2}, CharacterIDs: []uuid.UUID{{}, {2}, {3}, {4}}}},
	}
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			party, facts := confirmationRoster()
			got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{party}, overrides, facts)
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
			require.Nil(t, got)
		})
	}
}

func TestConfirmMatchPlan_RejectsWholeDraftWhenEligibilityChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*domain.ConfirmationFacts)
	}{
		{"boss disabled", func(f *domain.ConfirmationFacts) { f.EnabledBosses[uuid.UUID{10}] = false }},
		{"no active membership", func(f *domain.ConfirmationFacts) { delete(f.Characters, uuid.UUID{1}) }},
		{"discord required", func(f *domain.ConfirmationFacts) { f.RequireDiscord = true }},
		{"below level", func(f *domain.ConfirmationFacts) {
			c := f.Characters[uuid.UUID{1}]
			c.Level = 99
			f.Characters[c.CharacterID] = c
		}},
		{"wrong job despite possible swap", func(f *domain.ConfirmationFacts) {
			c := f.Characters[uuid.UUID{1}]
			c.JobClassID = 122
			f.Characters[c.CharacterID] = c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			party, facts := confirmationRoster()
			first := domain.PlannedParty{
				BossID: uuid.UUID{11}, TimeSlot: 2, MinLevel: 1, MinMembers: 1, LeaderCharacterID: uuid.UUID{5},
				Slots: []domain.PlannedSlot{{CharacterID: uuid.UUID{5}}},
			}
			facts.EnabledBosses[first.BossID] = true
			leader := facts.Characters[first.LeaderCharacterID]
			leader.HasDiscord = true
			facts.Characters[leader.CharacterID] = leader
			tc.change(&facts)
			got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{first, party}, nil, facts)
			testkit.RequireCode(t, err, domain.ErrMatchIneligible.Code)
			require.Nil(t, got)
		})
	}
}

func TestConfirmMatchPlan_SkipsStartedPartiesWithoutRenumbering(t *testing.T) {
	party, facts := confirmationRoster()
	previous := party
	previous.BossID = uuid.UUID{11}
	previous.TimeSlot = 7
	draft := []domain.PlannedParty{previous, party}
	overrides := []domain.PartyOverride{{
		PartyIndex: 1, LeaderCharacterID: uuid.UUID{2},
		CharacterIDs: []uuid.UUID{{1}, {2}, {}, {4}},
	}}
	facts.FirstSlot = 8
	got, err := domain.ConfirmMatchPlan(draft, overrides, facts)
	require.NoError(t, err)
	want, _ := confirmationRoster()
	want.Slots[2].CharacterID = uuid.Nil
	want.LeaderCharacterID = uuid.UUID{2}
	require.Equal(t, []domain.PlannedParty{want}, got)

	facts.FirstSlot = 9
	got, err = domain.ConfirmMatchPlan(draft, overrides, facts)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestConfirmMatchPlan_DropsOnlyPartiesNoLongerViable(t *testing.T) {
	party, facts := confirmationRoster()
	belowMinimum, _ := confirmationRoster()
	belowMinimum.MinMembers = 4
	missingJob, _ := confirmationRoster()
	missingJob.Slots[1].JobClassIDs = []int16{112}
	facts.AssignedCharacterIDs = []uuid.UUID{{1}}
	got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{belowMinimum, party, missingJob}, nil, facts)
	require.NoError(t, err)
	want, _ := confirmationRoster()
	want.LeaderCharacterID = uuid.UUID{2}
	want.Slots[0].CharacterID = uuid.UUID{2}
	want.Slots[1].CharacterID = uuid.UUID{3}
	want.Slots[2].CharacterID = uuid.Nil
	require.Equal(t, []domain.PlannedParty{want}, got)
	original, _ := confirmationRoster()
	require.Equal(t, original, party)

	facts.AssignedCharacterIDs = []uuid.UUID{{1}, {4}}
	got, err = domain.ConfirmMatchPlan([]domain.PlannedParty{party}, nil, facts)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestConfirmMatchPlan_SelectsLeaderBeforeMovingAsFewMembersAsPossible(t *testing.T) {
	party, facts := confirmationRoster()
	party.Slots[0].JobClassIDs = []int16{112, 122}
	party.Slots[1], party.Slots[3] = party.Slots[3], party.Slots[1]
	facts.AssignedCharacterIDs = []uuid.UUID{{1}}
	delete(facts.Characters, uuid.UUID{1})

	got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{party}, nil, facts)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, uuid.UUID{4}, got[0].LeaderCharacterID)
	require.Equal(t, []domain.PlannedSlot{
		{CharacterID: uuid.UUID{3}, JobClassIDs: []int16{112, 122}, Required: true},
		{CharacterID: uuid.UUID{4}},
		{},
		{CharacterID: uuid.UUID{2}, JobClassIDs: []int16{112, 122}, Required: true},
	}, got[0].Slots)
}

func TestConfirmMatchPlan_LeavesVacatedOptionalSeatEmpty(t *testing.T) {
	party, facts := confirmationRoster()
	facts.AssignedCharacterIDs = []uuid.UUID{{3}}
	got, err := domain.ConfirmMatchPlan([]domain.PlannedParty{party}, nil, facts)
	require.NoError(t, err)
	want, _ := confirmationRoster()
	want.Slots[2].CharacterID = uuid.Nil
	require.Equal(t, []domain.PlannedParty{want}, got)
}
