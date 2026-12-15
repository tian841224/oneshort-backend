// 用途：驗證公會配對依原席位安排隊長與其他成員，並依實際人數決定狀態。

package domain_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func matchedInput() domain.NewInput {
	in := validInput()
	in.Scope, in.GuildID = domain.ScopeGuild, ptr(uuid.New())
	in.ScheduledAt = ptr(now.Add(4 * time.Hour))
	in.Slots[0] = domain.SlotInput{JobClassIDs: []int16{200, 100}, MinLevel: ptr(int16(70)), IsRequired: true}
	in.Match = &domain.GuildMatch{RunID: uuid.New(), CharacterIDs: []uuid.UUID{uuid.New(), in.LeaderCharacter}}
	return in
}

func TestNew_GuildMatchRetainsLeaderSeatAndOpenSlots(t *testing.T) {
	in := matchedInput()
	p, err := domain.New(in)
	require.NoError(t, err)
	s := p.Snapshot()
	require.Equal(t, &in.Match.RunID, s.GeneratedByMatchRunID)
	require.Equal(t, domain.StatusActive, s.Status)
	require.Equal(t, now.Add(6*time.Hour), s.ActiveUntil)
	require.Equal(t, in.SlotIDs[1], s.Leader.SlotID)
	require.False(t, s.Leader.Exclusive)
	require.Equal(t, []domain.AssignedMember{{SlotID: in.SlotIDs[0], CharacterID: in.Match.CharacterIDs[0]}}, s.AssignedMembers)
	require.Equal(t, []int16{100, 200}, s.Slots[0].JobClassIDs)
	require.True(t, s.Slots[0].IsRequired)

	*s.GeneratedByMatchRunID = uuid.Nil
	s.AssignedMembers[0].CharacterID = uuid.Nil
	require.Equal(t, in.Match.RunID, *p.Snapshot().GeneratedByMatchRunID)
	require.Equal(t, in.Match.CharacterIDs[0], p.Snapshot().AssignedMembers[0].CharacterID)

	in.Slots = append(in.Slots, domain.SlotInput{})
	in.SlotIDs = append(in.SlotIDs, uuid.New())
	in.Match.CharacterIDs = append(in.Match.CharacterIDs, uuid.Nil)
	open, err := domain.New(in)
	require.NoError(t, err)
	require.Equal(t, domain.StatusRecruiting, open.Snapshot().Status)
	require.Len(t, open.Snapshot().AssignedMembers, 1)
}

func TestNew_GuildMatchRequiresValidRosterAndScheduledGuildBoss(t *testing.T) {
	for name, edit := range map[string]func(*domain.NewInput){
		"無配對紀錄":   func(in *domain.NewInput) { in.Match.RunID = uuid.Nil },
		"缺少席位":    func(in *domain.NewInput) { in.Match.CharacterIDs = in.Match.CharacterIDs[:1] },
		"缺少隊長":    func(in *domain.NewInput) { in.Match.CharacterIDs[1] = uuid.New() },
		"必要席空缺":   func(in *domain.NewInput) { in.Match.CharacterIDs[0] = uuid.Nil },
		"同角色重複佔席": func(in *domain.NewInput) { in.Match.CharacterIDs[0] = in.LeaderCharacter },
		"公開":      func(in *domain.NewInput) { in.Scope, in.GuildID = domain.ScopePublic, nil },
		"即時":      func(in *domain.NewInput) { in.ScheduledAt = nil },
		"非首領":     func(in *domain.NewInput) { in.Type = domain.TypeGroup },
		"自訂目標":    func(in *domain.NewInput) { in.TargetRaidID, in.TargetCustomName = nil, ptr("自訂") },
		"需審核":     func(in *domain.NewInput) { in.RequiresApproval = true },
		"需密碼":     func(in *domain.NewInput) { in.RequiresPassword, in.Password = true, "abc" },
	} {
		t.Run(name, func(t *testing.T) {
			in := matchedInput()
			edit(&in)
			p, err := domain.New(in)
			require.Nil(t, p)
			testkit.RequireCode(t, err, domain.ErrInvalid.Code)
		})
	}
}
