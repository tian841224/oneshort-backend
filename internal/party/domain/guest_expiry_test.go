// 用途：驗證訪客身分結束時只移除該訪客，隊長依席位順序交給其他玩家。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestPolicy_PlanGuestDeparture(t *testing.T) {
	lead, first, last := uuid.New(), uuid.New(), uuid.New()
	l, a, b := uuid.New(), uuid.New(), uuid.New()
	roster := []domain.DepartureMember{
		{ID: uuid.New()},
		{ID: uuid.New(), CharacterID: &a, AccountID: &first},
		{ID: uuid.New(), CharacterID: &l, AccountID: &lead, Leader: true},
		{ID: uuid.New(), CharacterID: &b, AccountID: &last},
	}
	quick := domain.Policy{Kind: domain.KindQuick, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	standard := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopePublic, Timing: domain.TimingImmediate}
	for _, tc := range []struct {
		name                             string
		policy                           domain.Policy
		guest, leader                    uuid.UUID
		members                          []domain.DepartureMember
		memberID, characterID, successor uuid.UUID
		close                            bool
		err                              error
	}{
		{"隊員離隊", standard, last, lead, roster, roster[3].ID, b, uuid.Nil, false, nil},
		{"略過手動佔位並依席位順序交接", quick, lead, lead, roster, roster[2].ID, l, roster[1].ID, false, nil},
		{"只剩手動佔位就關團", standard, lead, lead, []domain.DepartureMember{roster[0], roster[2]}, roster[2].ID, l, uuid.Nil, true, nil},
		{"未佔位的帳號", standard, uuid.New(), uuid.Nil, roster, uuid.Nil, uuid.Nil, uuid.Nil, false, domain.ErrMemberNotFound},
		{"缺少隊長時略過離隊者交接", quick, first, uuid.Nil, []domain.DepartureMember{roster[0], roster[1], roster[3]}, roster[1].ID, a, roster[3].ID, false, nil},
		{"缺少隊長且沒有其他玩家就關團", standard, first, uuid.Nil, roster[:2], roster[1].ID, a, uuid.Nil, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := tc.policy.PlanGuestDeparture(tc.guest, tc.members)
			require.ErrorIs(t, err, tc.err)
			if err != nil {
				require.Zero(t, plan)
				return
			}
			require.Equal(t, tc.guest, plan.AccountID)
			require.Equal(t, tc.leader, plan.LeaderID)
			require.Equal(t, []uuid.UUID{tc.memberID}, plan.MemberIDs)
			require.Equal(t, []uuid.UUID{tc.characterID}, plan.CharacterIDs)
			require.Equal(t, "GUEST_EXPIRED", string(plan.Reason))
			require.True(t, plan.Revoke)
			require.Equal(t, tc.successor, plan.SuccessorID)
			require.Equal(t, tc.close, plan.Close)
		})
	}
}
