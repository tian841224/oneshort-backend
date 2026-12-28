// 用途：公會隊伍建立資格、成員授權與隊長交接。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestNew_Guild(t *testing.T) {
	in := validInput()
	id := uuid.New()
	in.GuildID = ptr(id)
	_, err := domain.New(in)
	require.Contains(t, fieldsOf(t, err), "guild_id")
	in.Scope = domain.ScopeGuild
	in.Kind = domain.KindQuick
	_, err = domain.New(in)
	require.Contains(t, fieldsOf(t, err), "scope")
	in.Kind = domain.KindStandard
	in.GuildID = ptr(uuid.Nil)
	_, err = domain.New(in)
	require.Contains(t, fieldsOf(t, err), "guild_id")
	in.GuildID = ptr(id)
	party, err := domain.New(in)
	require.NoError(t, err)
	*in.GuildID = uuid.Nil
	s := party.Snapshot()
	require.Equal(t, id, *s.GuildID)
	*s.GuildID = uuid.Nil
	require.Equal(t, id, *party.Snapshot().GuildID)
	policy := party.Policy()
	require.True(t, policy.CanView(&id, true))
	require.False(t, policy.CanView(&id, false))
	require.False(t, policy.CanView(nil, true))
	require.False(t, policy.CanPlaceCharacter(false))
	require.True(t, policy.CanPlaceCharacter(true))
}

func TestPolicy_PlanGuildDeparture(t *testing.T) {
	lead, first, last := uuid.New(), uuid.New(), uuid.New()
	roster := []domain.DepartureMember{
		{ID: uuid.New(), CharacterID: ptr(uuid.New()), AccountID: &lead, Leader: true},
		{ID: uuid.New()},
		{ID: uuid.New(), CharacterID: ptr(uuid.New()), AccountID: &lead},
		{ID: uuid.New(), CharacterID: ptr(uuid.New()), AccountID: &first},
		{ID: uuid.New(), CharacterID: ptr(uuid.New()), AccountID: &last},
	}
	policy := domain.Policy{Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled}
	plan, err := policy.PlanGuildDeparture(lead, roster)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{roster[0].ID, roster[2].ID}, plan.MemberIDs)
	require.Equal(t, roster[3].ID, plan.SuccessorID)
	require.False(t, plan.Close)
	require.True(t, plan.Revoke)
	require.Equal(t, "GUILD_LEFT", string(plan.Reason))
	plan, err = policy.PlanGuildDeparture(lead, roster[:3])
	require.NoError(t, err)
	require.True(t, plan.Close)
	plan, err = policy.PlanGuildDeparture(first, roster)
	require.NoError(t, err)
	require.False(t, plan.Close)
	require.Zero(t, plan.SuccessorID)
	_, err = policy.PlanGuildDeparture(uuid.New(), roster)
	require.ErrorIs(t, err, domain.ErrMemberNotFound)
	policy.Scope = domain.ScopePublic
	_, err = policy.PlanGuildDeparture(lead, roster)
	require.ErrorIs(t, err, domain.ErrInvalid)
}
