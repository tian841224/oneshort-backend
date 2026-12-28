// 用途：驗證離隊與踢人的身分、隊長保護、同帳號訂閱與手動佔位。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func TestPolicy_PlanDeparture(t *testing.T) {
	p := domain.Policy{Scope: domain.ScopePublic, Kind: domain.KindStandard, Timing: domain.TimingImmediate}
	leader, player := uuid.New(), uuid.New()
	l, a, b, c := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	roster := []domain.DepartureMember{
		{ID: uuid.New(), CharacterID: &l, AccountID: &leader, Leader: true},
		{ID: uuid.New(), CharacterID: &a, AccountID: &player},
		{ID: uuid.New(), CharacterID: &b, AccountID: &player},
		{ID: uuid.New(), CharacterID: &c, AccountID: &leader},
		{ID: uuid.New()},
	}
	for _, tc := range []struct {
		name   string
		actor  uuid.UUID
		req    domain.DepartureRequest
		want   []uuid.UUID
		revoke bool
		err    error
	}{
		{"自己的單一角色", player, domain.DepartureRequest{CharacterID: &a}, []uuid.UUID{roster[1].ID}, false, nil},
		{"自己的全部角色", player, domain.DepartureRequest{All: true}, []uuid.UUID{roster[1].ID, roster[2].ID}, true, nil},
		{"全部離隊保留隊長", leader, domain.DepartureRequest{All: true}, []uuid.UUID{roster[3].ID}, false, nil},
		{"指定隊長離隊", leader, domain.DepartureRequest{CharacterID: &l}, nil, false, domain.ErrLeaderCannotLeave},
		{"指定他人角色", player, domain.DepartureRequest{CharacterID: &l}, nil, false, domain.ErrMemberNotFound},
		{"踢隊長", leader, domain.DepartureRequest{KickID: &roster[0].ID}, nil, false, domain.ErrLeaderCannotLeave},
		{"踢自己的分身", leader, domain.DepartureRequest{KickID: &roster[3].ID}, nil, false, apperr.ErrForbidden},
		{"非隊長不能踢人", player, domain.DepartureRequest{KickID: &roster[3].ID}, nil, false, apperr.ErrForbidden},
		{"踢人後還有分身", leader, domain.DepartureRequest{KickID: &roster[1].ID}, []uuid.UUID{roster[1].ID}, false, nil},
		{"移除手動佔位", leader, domain.DepartureRequest{KickID: &roster[4].ID}, []uuid.UUID{roster[4].ID}, false, nil},
		{"未指定目標", leader, domain.DepartureRequest{}, nil, false, domain.ErrInvalid},
		{"不能同時指定全部與單一角色", leader, domain.DepartureRequest{CharacterID: &a, All: true}, nil, false, domain.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := p.PlanDeparture(tc.actor, false, roster, tc.req)
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, plan.MemberIDs)
			require.Equal(t, tc.revoke, plan.Revoke)
		})
	}
}

func TestPolicy_PlanDepartureForOfficer(t *testing.T) {
	leader, player, officer := uuid.New(), uuid.New(), uuid.New()
	l, p := uuid.New(), uuid.New()
	roster := []domain.DepartureMember{
		{ID: uuid.New(), CharacterID: &l, AccountID: &leader, Leader: true},
		{ID: uuid.New(), CharacterID: &p, AccountID: &player},
	}
	for _, tc := range []struct {
		name   string
		scope  domain.Scope
		target uuid.UUID
		err    error
	}{
		{"公會幹部能踢隊員", domain.ScopeGuild, roster[1].ID, nil},
		{"幹部也不能踢隊長", domain.ScopeGuild, roster[0].ID, domain.ErrLeaderCannotLeave},
		{"公會職務不影響公開隊伍", domain.ScopePublic, roster[1].ID, apperr.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := domain.Policy{Kind: domain.KindStandard, Timing: domain.TimingImmediate, Scope: tc.scope}
			plan, err := policy.PlanDeparture(officer, true, roster, domain.DepartureRequest{KickID: &tc.target})
			require.ErrorIs(t, err, tc.err)
			if tc.err == nil {
				require.Equal(t, player, plan.AccountID)
				require.Equal(t, "KICKED", string(plan.Reason))
				require.True(t, plan.Revoke)
			} else {
				require.Empty(t, plan.MemberIDs)
			}
		})
	}
}
