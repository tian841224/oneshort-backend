// 用途：比對固定公會配對名單、席位與未入選原因，並驗證輸入順序不影響結果。

package domain_test

import (
	"bytes"
	"embed"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

//go:embed testdata/matching/*.json
var matchFixtures embed.FS

func TestBuildMatchPlan_Golden(t *testing.T) {
	const dir = "testdata/matching"
	files, err := matchFixtures.ReadDir(dir)
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		t.Run(file.Name(), func(t *testing.T) {
			raw, err := matchFixtures.ReadFile(dir + "/" + file.Name())
			require.NoError(t, err)
			require.True(t, json.Valid(raw))
			var tc struct {
				Input domain.MatchInput
				Want  domain.Plan
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			require.NoError(t, decoder.Decode(&tc))
			for range 2 {
				before, err := json.Marshal(tc.Input)
				require.NoError(t, err)
				got, err := domain.BuildMatchPlan(tc.Input)
				require.NoError(t, err)
				require.Equal(t, tc.Want, got)
				after, err := json.Marshal(tc.Input)
				require.NoError(t, err)
				require.Equal(t, string(before), string(after))
				slices.Reverse(tc.Input.Characters)
				slices.Reverse(tc.Input.Bosses)
				slices.Reverse(tc.Input.BossIDs)
			}
		})
	}
}

func TestBuildMatchPlan_InvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*domain.MatchInput)
	}{
		{"missing boss", func(in *domain.MatchInput) { in.Bosses[0].RaidTargetID = uuid.Nil }},
		{"duplicate boss", func(in *domain.MatchInput) { in.Bosses = append(in.Bosses, in.Bosses[0]) }},
		{"too many seats", func(in *domain.MatchInput) { in.Bosses[0].MaxMembers = 7 }},
		{"negative minimum", func(in *domain.MatchInput) { in.Bosses[0].MinMembers = -1 }},
		{"minimum above capacity", func(in *domain.MatchInput) { in.Bosses[0].MinMembers = 3 }},
		{"level requirement", func(in *domain.MatchInput) { in.Bosses[0].MinLevel = 201 }},
		{"empty job rule", func(in *domain.MatchInput) { in.Bosses[0].JobSlots[0].JobClassIDs = nil }},
		{"zero required", func(in *domain.MatchInput) { in.Bosses[0].JobSlots[0].Count = 0 }},
		{"cap below required", func(in *domain.MatchInput) { in.Bosses[0].JobSlots[0].Count = 2 }},
		{"cap above capacity", func(in *domain.MatchInput) { in.Bosses[0].JobSlots[0].MaxCount = 3 }},
		{"too many required", func(in *domain.MatchInput) {
			b := &in.Bosses[0]
			b.JobSlots = append(b.JobSlots, b.JobSlots[0], b.JobSlots[0])
		}},
		{"missing account", func(in *domain.MatchInput) { in.Characters[0].AccountID = uuid.Nil }},
		{"missing character", func(in *domain.MatchInput) { in.Characters[0].CharacterID = uuid.Nil }},
		{"duplicate character", func(in *domain.MatchInput) { in.Characters = append(in.Characters, in.Characters[0]) }},
		{"invalid level", func(in *domain.MatchInput) { in.Characters[0].Level = 0 }},
		{"no slots", func(in *domain.MatchInput) { in.Characters[0].TimeSlots = nil }},
		{"negative slot", func(in *domain.MatchInput) { in.Characters[0].TimeSlots = []int{-1} }},
		{"skipped with invalid slot", func(in *domain.MatchInput) {
			in.Characters[0].AutoSchedule = false
			in.Characters[0].TimeSlots = []int{0, 336}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := smallRoster()
			tc.change(&in)
			got, err := domain.BuildMatchPlan(in)
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
			require.Equal(t, domain.Plan{}, got)
		})
	}
}

func smallRoster() domain.MatchInput {
	boss := domain.MatchBoss{ValidatedBossConfig: domain.ValidatedBossConfig{
		RaidTargetID: uuid.UUID{10}, MaxMembers: 2, MinLevel: 1, Enabled: true,
		JobSlots: []domain.JobSlotRule{{JobClassIDs: []int16{112, 122}, Count: 1, MaxCount: 1}},
	}}
	in := domain.MatchInput{Bosses: []domain.MatchBoss{boss}}
	for i := byte(1); i <= 4; i++ {
		in.Characters = append(in.Characters, domain.MatchCharacter{
			AccountID: uuid.UUID{20, i}, JobClassID: 112, Level: 100,
			NormalizedPreference: domain.NormalizedPreference{
				CharacterID: uuid.UUID{i}, BossIDs: []uuid.UUID{boss.RaidTargetID}, TimeSlots: []int{0}, AutoSchedule: true,
			},
		})
	}
	return in
}

// 四名同等級、同順位的角色選三人。列舉所有職業組合，分別測試帳號互異與任兩人共用帳號。
func TestBuildMatchPlan_OverlappingJobsExhaustive(t *testing.T) {
	jobs := [...]int16{112, 122, 132, 212}
	for _, pair := range [][2]int{{0, 0}, {0, 1}, {0, 2}, {0, 3}, {1, 2}, {1, 3}, {2, 3}} {
		in := smallRoster()
		in.Characters[pair[1]].AccountID = in.Characters[pair[0]].AccountID
		boss := &in.Bosses[0]
		boss.MaxMembers = 3
		boss.JobSlots = append(boss.JobSlots, domain.JobSlotRule{JobClassIDs: []int16{112, 132}, Count: 1, MaxCount: 1})
		for combination := range 4 * 4 * 4 * 4 {
			n := combination
			for i := range in.Characters {
				in.Characters[i].JobClassID = jobs[n%len(jobs)]
				n /= len(jobs)
			}
			got, err := domain.BuildMatchPlan(in)
			require.NoError(t, err)
			want := firstEligibleTrio(in.Characters)
			if want == nil {
				require.Empty(t, got.Parties, "pair=%v combination=%d", pair, combination)
				require.Len(t, got.Unmatched, 4)
				for _, c := range got.Unmatched {
					require.Equal(t, domain.JobRequirementsUnmet, c.Reason)
				}
				continue
			}
			require.Len(t, got.Parties, 1, "pair=%v combination=%d", pair, combination)
			party := got.Parties[0]
			require.Len(t, party.Slots, 3)
			require.Equal(t, want[0], party.LeaderCharacterID)
			for i, id := range want {
				require.Equal(t, id, party.Slots[i].CharacterID, "pair=%v combination=%d", pair, combination)
			}
		}
	}
}

// 直接按角色 ID 列出所有三人組。兩組需求都要有人符合，且至少兩人能坐指定席。
func firstEligibleTrio(chars []domain.MatchCharacter) []uuid.UUID {
	for _, trio := range [][3]int{{0, 1, 2}, {0, 1, 3}, {0, 2, 3}, {1, 2, 3}} {
		a, b, c := chars[trio[0]], chars[trio[1]], chars[trio[2]]
		if a.AccountID == b.AccountID || a.AccountID == c.AccountID || b.AccountID == c.AccountID {
			continue
		}
		count := map[int16]int{}
		for _, i := range trio {
			count[chars[i].JobClassID]++
		}
		if count[112]+count[122] >= 1 && count[112]+count[132] >= 1 && count[212] <= 1 {
			return []uuid.UUID{a.CharacterID, b.CharacterID, c.CharacterID}
		}
	}
	return nil
}
