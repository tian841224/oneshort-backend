// 用途：建立隊伍時，隊長把自己的其他角色放進指定空位的規則（純函式，不需要資料庫）。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

var (
	companionA = uuid.MustParse("00000000-0000-7000-8000-0000000000e1")
	companionB = uuid.MustParse("00000000-0000-7000-8000-0000000000e2")
)

// companionInput 是六席隊伍：隊長佔第 1 席，其餘由各測試決定是否指定角色。
func companionInput(slots ...domain.SlotInput) domain.NewInput {
	in := validInput()
	in.Slots = slots
	in.SlotIDs = make([]uuid.UUID, len(slots))
	for i := range in.SlotIDs {
		in.SlotIDs[i] = uuid.MustParse("00000000-0000-7000-8000-00000000f00" + string(rune('0'+i)))
	}
	return in
}

func TestNew_CompanionTakesNamedSlot(t *testing.T) {
	in := companionInput(domain.SlotInput{}, domain.SlotInput{}, domain.SlotInput{CharacterID: &companionA}, domain.SlotInput{}, domain.SlotInput{}, domain.SlotInput{})
	p, err := domain.New(in)
	require.NoError(t, err)
	s := p.Snapshot()

	require.Equal(t, domain.StatusRecruiting, s.Status)
	require.Equal(t, in.SlotIDs[0], s.Leader.SlotID)
	require.Equal(t, []domain.AssignedMember{{SlotID: in.SlotIDs[2], CharacterID: companionA}}, s.AssignedMembers)
}

func TestNew_CompanionsFillingEverySlotMakePartyActive(t *testing.T) {
	in := companionInput(domain.SlotInput{}, domain.SlotInput{CharacterID: &companionA}, domain.SlotInput{CharacterID: &companionB})
	p, err := domain.New(in)
	require.NoError(t, err)
	s := p.Snapshot()

	require.Equal(t, domain.StatusActive, s.Status)
	require.Len(t, s.AssignedMembers, 2)
}

func TestNew_CompanionIsNotRequiredToMatchSlotConditions(t *testing.T) {
	in := companionInput(domain.SlotInput{}, domain.SlotInput{CharacterID: &companionA, JobClassIDs: []int16{100}, MinLevel: ptr(int16(150)), MaxLevel: ptr(int16(160)), IsRequired: true})
	_, err := domain.New(in)
	require.NoError(t, err)
}

func TestNew_CompanionRejectsInvalidPlacement(t *testing.T) {
	leader := validInput().LeaderCharacter
	for name, tc := range map[string]struct {
		slots []domain.SlotInput
		field string
	}{
		"第一席是隊長席":  {[]domain.SlotInput{{CharacterID: &companionA}, {}}, "slots[0].character_id"},
		"同一角色佔兩席":  {[]domain.SlotInput{{}, {CharacterID: &companionA}, {CharacterID: &companionA}}, "slots[2].character_id"},
		"重複放入隊長角色": {[]domain.SlotInput{{}, {CharacterID: &leader}}, "slots[1].character_id"},
		"空的角色 ID":  {[]domain.SlotInput{{}, {CharacterID: ptr(uuid.Nil)}}, "slots[1].character_id"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := domain.New(companionInput(tc.slots...))
			require.Contains(t, fieldsOf(t, err), tc.field)
		})
	}
}

func TestNew_CompanionIsRejectedForGuildMatch(t *testing.T) {
	in := companionInput(domain.SlotInput{}, domain.SlotInput{CharacterID: &companionA})
	in.Match = &domain.GuildMatch{RunID: uuid.New(), CharacterIDs: []uuid.UUID{in.LeaderCharacter, companionA}}
	_, err := domain.New(in)
	require.ErrorIs(t, err, domain.ErrInvalid)
}
