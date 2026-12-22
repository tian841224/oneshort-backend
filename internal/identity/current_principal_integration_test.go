//go:build integration

// 用途：驗證讀取授權使用呼叫端的資料庫快照，排除已失效的 session 與帳號。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// afterReadSnapshot 在同一筆唯讀交易已取得快照後，讓另一個連線完成升級。
type afterReadSnapshot struct {
	db.TxRunner
	after func(context.Context, db.Tx) error
}

func (r *afterReadSnapshot) RunReadOnly(ctx context.Context, fn db.TxFunc) error {
	return r.TxRunner.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		if after := r.after; after != nil {
			r.after = nil
			if err := after(ctx, tx); err != nil {
				return err
			}
		}
		return fn(ctx, tx)
	})
}

func TestListMyCharacters_GuestUpgradeUsesSingleSnapshot(t *testing.T) {
	m, pool, clk := newModule(t)
	guest := newGuest(t, m)
	ctx := t.Context()
	p, err := m.Resolve(ctx, guest.Token)
	require.NoError(t, err)
	runner := &afterReadSnapshot{TxRunner: db.NewRunner(pool, db.Hooks{})}
	reader := identity.New(identity.Deps{
		Pool: pool, Tx: runner, Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions: &recordingBroadcaster{}, PINPepper: "test-pin-pepper",
	})
	var member identity.QuickLoginResult
	runner.after = func(readCtx context.Context, tx db.Tx) error {
		if _, err := reader.GetCurrentPrincipal(readCtx, tx, p); err != nil {
			return err
		}
		registration := quickRegisterInput("SNAP1", "1234", "新會員")
		registration.PlayerCode = "HIDDEN01"
		var upgradeErr error
		member, upgradeErr = m.QuickLogin(ctx, p, registration)
		return upgradeErr
	}

	list, err := reader.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Equal(t, guest.AccountID, member.AccountID, "唯讀快照建立後由另一個連線完成升級")
	require.Len(t, list, 1)
	require.Nil(t, list[0].PlayerCode)
	require.Nil(t, list[0].Code)
	_, err = reader.ListMyCharacters(ctx, p)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
	current, err := reader.Resolve(ctx, member.Token)
	require.NoError(t, err)
	list, err = reader.ListMyCharacters(ctx, current)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.NotNil(t, list[0].PlayerCode)
	require.Equal(t, "HIDDEN01", *list[0].PlayerCode)
}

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
