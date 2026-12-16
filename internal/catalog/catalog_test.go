// 用途：catalog 純規則的單元測試（不需要資料庫）：參照資料寫入前的檢查規則與目標種類解析。

package catalog_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func ptr[T any](v T) *T { return &v }

func validSeed() catalog.Seed {
	return catalog.Seed{
		JobClasses: []catalog.JobClass{{ID: 0, Name: "初心者"}, {ID: 100, Name: "劍士"}},
		Maps: []catalog.Map{
			{ID: 1001, Code: "01001", Region: "楓之島", Name: "大菇菇", SortOrder: 1001},
			{ID: 99001, GameMapID: ptr(int32(103040600)), Code: "99001", Region: "隱藏地圖", Name: "大菇菇", SortOrder: 99001},
		},
		RaidTargets: []catalog.RaidTarget{
			{ID: uuid.MustParse("656afd30-b86c-5987-9cf7-91620d9e2fb8"), Kind: catalog.RaidTargetBoss, Name: "殘暴炎魔", IsEnabled: true, SortOrder: 1},
			{ID: uuid.MustParse("14f5d262-65cb-5199-b89c-267db0511bb0"), Kind: catalog.RaidTargetGroup, Name: "羅密歐與茱麗葉組隊任務", IsEnabled: true, SortOrder: 1},
		},
	}
}

func TestSeedValidate_AcceptsValidSeedWithDuplicateMapNames(t *testing.T) {
	require.NoError(t, validSeed().Validate())
}

func TestSeedValidate_RejectsBrokenData(t *testing.T) {
	cases := map[string]func(s *catalog.Seed){
		"duplicate job class id": func(s *catalog.Seed) { s.JobClasses[1].ID = 0 },
		"negative job class id":  func(s *catalog.Seed) { s.JobClasses[0].ID = -1 },
		"empty job class name":   func(s *catalog.Seed) { s.JobClasses[0].Name = "" },
		"code does not match id": func(s *catalog.Seed) { s.Maps[0].Code = "01002" },
		"duplicate map id":       func(s *catalog.Seed) { s.Maps[1].ID, s.Maps[1].Code = 1001, "01001" },
		"map id out of range":    func(s *catalog.Seed) { s.Maps[0].ID, s.Maps[0].Code = 999, "00999" },
		"zero game map id":       func(s *catalog.Seed) { s.Maps[0].GameMapID = ptr(int32(0)) },
		"map name too long":      func(s *catalog.Seed) { s.Maps[0].Name = strings.Repeat("名", 65) },
		"unknown target kind":    func(s *catalog.Seed) { s.RaidTargets[0].Kind = "RAID" },
		"duplicate target name":  func(s *catalog.Seed) { s.RaidTargets[1].Name = "殘暴炎魔" },
		"duplicate target id":    func(s *catalog.Seed) { s.RaidTargets[1].ID = s.RaidTargets[0].ID },
		"nil target id":          func(s *catalog.Seed) { s.RaidTargets[0].ID = uuid.Nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := validSeed()
			mutate(&s)
			testkit.RequireCode(t, s.Validate(), catalog.ErrSeedInvalid.Code)
		})
	}
}

func TestSeedValidate_CountsCharactersNotBytes(t *testing.T) {
	s := validSeed()
	s.Maps[0].Name = strings.Repeat("名", 64) // 64 個字、192 bytes

	require.NoError(t, s.Validate())
}

func TestParseRaidTargetKind(t *testing.T) {
	k, err := catalog.ParseRaidTargetKind("GROUP")
	require.NoError(t, err)
	require.Equal(t, catalog.RaidTargetGroup, k)

	for _, bad := range []string{"boss", "", "RAID"} {
		_, err = catalog.ParseRaidTargetKind(bad)
		testkit.RequireCode(t, err, catalog.ErrRaidTargetKindInvalid.Code)
	}
}
