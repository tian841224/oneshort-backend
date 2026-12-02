package domain_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

func validSeed() domain.Seed {
	return domain.Seed{
		JobClasses: []domain.JobClass{{ID: 0, Name: "初心者"}, {ID: 100, Name: "劍士"}},
		Maps: []domain.Map{
			{ID: 1, Code: "01001", Region: "時間神殿", Name: "三扇門", SortOrder: 1},
			{ID: 2, Code: "01002", Region: "時間神殿", Name: "凍結的過去", SortOrder: 2},
		},
		RaidTargets: []domain.RaidTarget{
			{ID: uuid.New(), Kind: domain.RaidTargetBoss, Name: "殘暴炎魔", IsEnabled: true, SortOrder: 1},
			{ID: uuid.New(), Kind: domain.RaidTargetGroup, Name: "羅密歐", IsEnabled: true, SortOrder: 1},
		},
	}
}

func TestSeedValidate_AcceptsValidSeed(t *testing.T) {
	require.NoError(t, validSeed().Validate())
}

func TestSeedValidate_RejectsBrokenData(t *testing.T) {
	cases := map[string]func(s *domain.Seed){
		"duplicate job class id": func(s *domain.Seed) { s.JobClasses[1].ID = 0 },
		"empty job class name":   func(s *domain.Seed) { s.JobClasses[0].Name = "" },
		"bad map code":           func(s *domain.Seed) { s.Maps[0].Code = "1A" },
		"duplicate map code":     func(s *domain.Seed) { s.Maps[1].Code = "01001" },
		"duplicate map id":       func(s *domain.Seed) { s.Maps[1].ID = 1 },
		"map name too long":      func(s *domain.Seed) { s.Maps[0].Name = strings.Repeat("名", 65) },
		"unknown target kind":    func(s *domain.Seed) { s.RaidTargets[0].Kind = "RAID" },
		"duplicate target name":  func(s *domain.Seed) { s.RaidTargets[1].Name = "殘暴炎魔" },
		"nil target id":          func(s *domain.Seed) { s.RaidTargets[0].ID = uuid.Nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := validSeed()
			mutate(&s)
			testkit.RequireCode(t, s.Validate(), domain.ErrSeedInvalid.Code)
		})
	}
}

func TestSeedValidate_CountsCharactersNotBytes(t *testing.T) {
	s := validSeed()
	s.Maps[0].Name = strings.Repeat("名", 64) // 64 characters, 192 bytes

	require.NoError(t, s.Validate())
}
