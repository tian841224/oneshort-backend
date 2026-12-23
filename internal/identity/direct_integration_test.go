//go:build integration

// 用途：驗證新私訊要選啟用角色，既有私訊只要求帳號仍有可用角色。
package identity_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
)

func TestDirectPeer_ActiveAccountAndCharacter(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := t.Context()
	check := func(account, character uuid.UUID, canStart, canContinue bool) {
		t.Helper()
		got, found, err := m.FindDirectPeer(ctx, pool, character)
		require.NoError(t, err)
		require.Equal(t, canStart, found)
		if canStart {
			require.Equal(t, account, got)
		} else {
			require.Equal(t, uuid.Nil, got)
		}
		ok, err := m.HasDirectCharacter(ctx, pool, account)
		require.NoError(t, err)
		require.Equal(t, canContinue, ok)
	}
	check(uuid.New(), uuid.New(), false, false)
	guest := newGuest(t, m)
	check(guest.AccountID, guest.CharacterID, true, true)
	clk.Advance(30 * time.Minute)
	n, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	check(guest.AccountID, guest.CharacterID, false, false)

	reg, p := registerMemberPrincipal(t, m, "DIRECT1", "1234", "玩家")
	alt, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0016", Name: "分身", Level: 23, JobClassID: 100,
	})
	require.NoError(t, err)
	check(p.AccountID, alt.ID, true, true)
	require.NoError(t, m.DeleteCharacter(ctx, p, alt.ID))
	check(p.AccountID, alt.ID, false, true)
	require.NoError(t, m.Logout(ctx, reg.Token))
	check(p.AccountID, p.CharacterID, true, true)

	_, err = pool.Exec(ctx, `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		VALUES ($1,$2,'DISCORD','direct-peer',$3)`, uuid.New(), p.AccountID, clk.Now())
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id,provider,subject,reason,created_at,banned_until)
		VALUES ($1,'DISCORD','direct-peer','停權',$2,$3)`, uuid.New(), clk.Now(), clk.Now().Add(time.Hour))
	require.NoError(t, err)
	check(p.AccountID, p.CharacterID, false, false)
	clk.Advance(time.Hour)
	check(p.AccountID, p.CharacterID, true, true)
}
