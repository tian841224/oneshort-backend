// 用途：驗證整隊編輯的版本衝突、換位資格與成員移出規則。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func rosterMember(account uuid.UUID, leader bool, level int16) *domain.RosterMember {
	character := uuid.New()
	return &domain.RosterMember{
		DepartureMember: domain.DepartureMember{ID: uuid.New(), CharacterID: &character, AccountID: &account, Leader: leader},
		Candidate:       domain.Candidate{JobClassID: 100, Level: level},
	}
}

func originalRoster() ([]domain.RosterSlot, domain.Replacement) {
	player := uuid.New()
	roster := make([]domain.RosterSlot, 4)
	roster[0].Member = rosterMember(uuid.New(), true, 80)
	roster[1].Member = rosterMember(player, false, 60)
	roster[2].Member = rosterMember(player, false, 70)
	r := domain.Replacement{Revision: 5}
	for i := range roster {
		id := uuid.New()
		roster[i].SlotSnapshot = domain.SlotSnapshot{ID: id, SlotOrder: int16(i + 1), IsOpen: true}
		seen := opt.Null[uuid.UUID]()
		if m := roster[i].Member; m != nil {
			seen = opt.Of(m.ID)
		}
		r.BaseSlots = append(r.BaseSlots, domain.SlotBase{ID: id, MemberID: seen})
		r.Slots = append(r.Slots, domain.SlotReplacement{ID: &id})
	}
	return roster, r
}

func TestReplacement_Conflicts(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}
	for _, tc := range []struct {
		name   string
		change func([]domain.RosterSlot, *domain.Replacement)
		want   error
	}{
		{"只有房間變動", func(_ []domain.RosterSlot, _ *domain.Replacement) {}, domain.ErrRevisionConflict},
		{"未編輯的空位有人加入", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots[1].Edit.Note = opt.Of("編輯其他格")
			s[3].Member = rosterMember(uuid.New(), false, 50)
		}, domain.ErrRevisionConflict},
		{"正在編輯的空位有人加入", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots[3].Edit.MinLevel = opt.Of(int16(75))
			s[3].Member = rosterMember(uuid.New(), false, 50)
		}, domain.ErrSlotConflict},
		{"明確清空的原空位有人加入", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots[3].MemberID = opt.Null[uuid.UUID]()
			s[3].Member = rosterMember(uuid.New(), false, 50)
		}, domain.ErrSlotConflict},
		{"編輯中的成員已換人", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots[2].MemberID = opt.Null[uuid.UUID]()
			s[2].Member = rosterMember(uuid.New(), false, 70)
		}, domain.ErrSlotConflict},
		{"刪除中的席位有人加入", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots = r.Slots[:3]
			s[3].Member = rosterMember(uuid.New(), false, 80)
		}, domain.ErrSlotConflict},
		{"原成員自行離隊", func(s []domain.RosterSlot, r *domain.Replacement) {
			r.Slots[2].Edit.Note = opt.Of("保留")
			s[2].Member = nil
		}, domain.ErrRevisionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, edit := originalRoster()
			tc.change(current, &edit)
			_, err := policy.PlanReplacement(6, current, edit)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestReplacement_Moves(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}
	current, edit := originalRoster()
	edit.Slots[0].MemberID = opt.Of(current[1].Member.ID)
	edit.Slots[1].MemberID = opt.Of(current[0].Member.ID)
	edit.Slots[0].Edit.MinLevel = opt.Of(int16(61))
	edit.Slots[1].Edit.MinLevel = opt.Of(int16(90))
	_, err := policy.PlanReplacement(5, current, edit)
	require.ErrorIs(t, err, domain.ErrInvalid)
	edit.Slots[0].Edit.MinLevel = opt.Of(int16(60))
	edit.Slots[0].Edit.JobClassIDs = opt.Of([]int16{200})
	_, err = policy.PlanReplacement(5, current, edit)
	require.ErrorIs(t, err, domain.ErrInvalid)
	edit.Slots[0].Edit.JobClassIDs = opt.Of([]int16{100})
	edit.Slots[2].Edit.MinLevel = opt.Of(int16(150))
	plan, err := policy.PlanReplacement(5, current, edit)
	require.NoError(t, err)
	require.Equal(t, current[1].Member.ID, plan.Slots[0].MemberID)
	require.Equal(t, current[0].Member.ID, plan.Slots[1].MemberID)
	require.Equal(t, current[2].Member.ID, plan.Slots[2].MemberID)
	require.Empty(t, plan.Departures)
}

func TestReplacement_ExplicitRemovals(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}
	current, edit := originalRoster()
	edit.Slots = edit.Slots[:2]
	_, err := policy.PlanReplacement(5, current, edit)
	require.ErrorIs(t, err, domain.ErrInvalid)
	edit.RemovedMemberIDs = []uuid.UUID{current[2].Member.ID}
	plan, err := policy.PlanReplacement(5, current, edit)
	require.NoError(t, err)
	require.Len(t, plan.Departures, 1)
	require.False(t, plan.Departures[0].Revoke)
	require.Equal(t, []uuid.UUID{current[2].ID, current[3].ID}, plan.DeletedSlotIDs)
	edit.Slots[1].MemberID = opt.Null[uuid.UUID]()
	plan, err = policy.PlanReplacement(5, current, edit)
	require.NoError(t, err)
	require.Len(t, plan.Departures, 1)
	dep := plan.Departures[0]
	require.True(t, dep.Revoke)
	require.Equal(t, "REMOVED_BY_EDIT", string(dep.Reason))
	require.Equal(t, []uuid.UUID{*current[1].Member.CharacterID, *current[2].Member.CharacterID}, dep.CharacterIDs)
	require.Equal(t, *current[0].Member.AccountID, dep.LeaderID)
}

func TestReplacement_RejectsInvalidRoster(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}
	for _, tc := range []struct {
		name string
		edit func(*domain.Replacement)
		want error
	}{
		{"沒有席位", func(r *domain.Replacement) { r.Slots = nil }, domain.ErrInvalid},
		{"超過六格", func(r *domain.Replacement) { r.Slots = append(r.Slots, make([]domain.SlotReplacement, 3)...) }, domain.ErrInvalid},
		{"省略原佔用狀態", func(r *domain.Replacement) { r.BaseSlots[3].MemberID = opt.Absent[uuid.UUID]() }, domain.ErrInvalid},
		{"重複原席位", func(r *domain.Replacement) { r.BaseSlots[1] = r.BaseSlots[0] }, domain.ErrInvalid},
		{"原名單重複成員", func(r *domain.Replacement) { r.BaseSlots[2].MemberID = r.BaseSlots[1].MemberID }, domain.ErrInvalid},
		{"重複席位", func(r *domain.Replacement) { r.Slots[3] = r.Slots[0] }, domain.ErrInvalid},
		{"重複成員", func(r *domain.Replacement) { r.Slots[3].MemberID = r.BaseSlots[1].MemberID }, domain.ErrInvalid},
		{"移出隊長", func(r *domain.Replacement) { r.Slots[0].MemberID = opt.Null[uuid.UUID]() }, domain.ErrLeaderCannotLeave},
		{"新成員", func(r *domain.Replacement) { r.Slots[3].MemberID = opt.Of(uuid.New()) }, domain.ErrReplaceNewMember},
		{"新角色", func(r *domain.Replacement) { r.Slots[3].Edit.CharacterID = opt.Of(uuid.New()) }, domain.ErrReplaceNewMember},
		{"同時保留與移出", func(r *domain.Replacement) {
			id, _ := r.BaseSlots[1].MemberID.Value()
			r.RemovedMemberIDs = []uuid.UUID{id}
			r.Slots[1].MemberID = opt.Of(id)
		}, domain.ErrInvalid},
		{"手動佔位覆蓋真人", func(r *domain.Replacement) { r.Slots[2].Edit.PlaceholderLabel = opt.Of("佔位") }, domain.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, edit := originalRoster()
			tc.edit(&edit)
			_, err := policy.PlanReplacement(5, current, edit)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestReplacement_IsOpen(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}

	for _, tc := range []struct {
		name  string
		setup func([]domain.RosterSlot, *domain.Replacement)
		want  error
	}{
		{
			name: "已佔用成員席位不可關閉",
			setup: func(_ []domain.RosterSlot, r *domain.Replacement) {
				r.Slots[1].Edit.IsOpen = opt.Of(false)
			},
			want: domain.ErrInvalid,
		},
		{
			name: "新增手動佔位的席位不可關閉",
			setup: func(_ []domain.RosterSlot, r *domain.Replacement) {
				r.Slots[3].Edit.PlaceholderLabel = opt.Of("朋友保留")
				r.Slots[3].Edit.IsOpen = opt.Of(false)
			},
			want: domain.ErrInvalid,
		},
		{
			name: "既有手動佔位席位不可關閉",
			setup: func(s []domain.RosterSlot, r *domain.Replacement) {
				label := "朋友保留"
				m := &domain.RosterMember{
					DepartureMember:  domain.DepartureMember{ID: uuid.New()},
					PlaceholderLabel: &label,
				}
				s[3].Member = m
				r.BaseSlots[3].MemberID = opt.Of(m.ID)
				r.Slots[3].Edit.IsOpen = opt.Of(false)
			},
			want: domain.ErrInvalid,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, edit := originalRoster()
			tc.setup(current, &edit)
			_, err := policy.PlanReplacement(5, current, edit)
			require.ErrorIs(t, err, tc.want)
		})
	}

	t.Run("新增席位預設開放、關閉空席保留、移入已關閉席位轉為開放且保留既有 is_required", func(t *testing.T) {
		current, edit := originalRoster()
		current[3].IsOpen = false
		current[2].IsRequired = true

		// 第 3 席（原已佔用且 is_required=true）改備註；第 2 席成員移入原本關閉的第 4 席；原第 2 席清空並關閉；新增第 5 席不指定 is_open。
		edit.Slots[2].Edit.Note = opt.Of("調整備註")
		edit.Slots[3].MemberID = opt.Of(current[1].Member.ID)
		edit.Slots[1].MemberID = opt.Null[uuid.UUID]()
		edit.Slots[1].Edit.IsOpen = opt.Of(false)
		edit.Slots = append(edit.Slots, domain.SlotReplacement{})

		plan, err := policy.PlanReplacement(5, current, edit)
		require.NoError(t, err)
		require.Len(t, plan.Slots, 5)
		require.False(t, plan.Slots[1].IsOpen, "已清空的原第 2 席應關閉")
		require.True(t, plan.Slots[2].IsRequired, "整隊編輯不應將既有 is_required 清為 false")
		require.True(t, plan.Slots[3].IsOpen, "成員移入原本關閉的席位應自動轉為開放")
		require.Equal(t, current[1].Member.ID, plan.Slots[3].MemberID)
		require.True(t, plan.Slots[4].IsOpen, "新增席位未指定 is_open 時預設為開放")
	})
}
