//go:build integration

// 用途：驗證讀取授權使用呼叫端的資料庫快照，排除已失效的 session 與帳號。

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestGetCurrentPrincipal_UsesCallerSnapshot(t *testing.T) {
	m, pool, _ := newModule(t)
	ctx := context.Background()
	_, p := registerMemberPrincipal(t, m, "snapshot", "123456", "管理員")
	err := db.NewRunner(pool, db.Hooks{}).RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := m.GetCurrentPrincipal(ctx, tx, p)
		require.NoError(t, err)
		require.Equal(t, p, got)

		_, err = pool.Exec(ctx, `UPDATE identity.accounts SET is_admin = true WHERE id = $1`, p.AccountID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `UPDATE identity.sessions SET current_character_id = NULL WHERE id = $1`, p.SessionID)
		require.NoError(t, err)
		got, err = m.GetCurrentPrincipal(ctx, tx, p)
		require.NoError(t, err)
		require.Equal(t, p, got, "同一個讀取交易內維持原來的角色和權限")
		return nil
	})
	require.NoError(t, err)

	admin, err := m.GetCurrentPrincipal(ctx, pool, p)
	require.NoError(t, err)
	require.Equal(t, principal.Principal{
		AccountID: p.AccountID, Kind: principal.KindMember, IsAdmin: true, SessionID: p.SessionID,
	}, admin)
	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET is_admin = false WHERE id = $1`, p.AccountID)
	require.NoError(t, err)
	got, err := m.GetCurrentPrincipal(ctx, pool, admin)
	require.NoError(t, err)
	require.False(t, got.IsAdmin)
}

func TestGetCurrentPrincipal_RejectsInactiveOrUnrelatedSession(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	_, first := registerMemberPrincipal(t, m, "verify01", "123456", "甲會員")
	_, second := registerMemberPrincipal(t, m, "verify02", "123456", "乙會員")
	reject := func(p principal.Principal) {
		t.Helper()
		got, err := m.GetCurrentPrincipal(ctx, pool, p)
		testkit.RequireCode(t, err, apperr.ErrSessionRequired.Code)
		require.Equal(t, principal.Principal{}, got)
	}
	reject(principal.Principal{})
	mismatch := first
	mismatch.SessionID = second.SessionID
	reject(mismatch)
	mismatch.SessionID = uuid.New()
	reject(mismatch)

	_, err := pool.Exec(ctx, `UPDATE identity.sessions SET current_character_id = $2 WHERE id = $1`, first.SessionID, second.CharacterID)
	require.NoError(t, err)
	got, err := m.GetCurrentPrincipal(ctx, pool, first)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, got.CharacterID, "不可回傳其他帳號的角色")

	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, first.AccountID, second.AccountID)
	require.NoError(t, err)
	reject(first)
	_, err = pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at = $2 WHERE id = $1`, second.SessionID, clk.Now())
	require.NoError(t, err)
	reject(second)

	guest := newGuest(t, m)
	p, err := m.Resolve(ctx, guest.Token)
	require.NoError(t, err)
	got, err = m.GetCurrentPrincipal(ctx, pool, p)
	require.NoError(t, err)
	require.Equal(t, p, got)
	_, err = pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = $2, is_primary = false WHERE id = $1`, p.CharacterID, clk.Now())
	require.NoError(t, err)
	got, err = m.GetCurrentPrincipal(ctx, pool, p)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, got.CharacterID, "不可回傳已停用的角色")
	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET guest_expired_at = $2 WHERE id = $1`, p.AccountID, clk.Now())
	require.NoError(t, err)
	reject(p)

	now := clk.Now()
	token, _ := memberSession(t, pool, now, now.Add(time.Minute), now.Add(time.Hour))
	p, err = m.Resolve(ctx, token)
	require.NoError(t, err)
	require.True(t, p.IsAdmin)
	clk.Set(now.Add(time.Minute))
	reject(p)
}
