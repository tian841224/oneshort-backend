//go:build integration

// 用途：驗證讀取授權使用呼叫端的資料庫快照，排除已結束的帳號、種類不符的身分與不屬於自己的角色。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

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
		Pool: pool, Tx: runner, Redis: testkit.NewRedis(t), Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions: &recordingBroadcaster{}, PINPepper: "test-pin-pepper",
	})
	var member identity.QuickLoginResult
	runner.after = func(readCtx context.Context, tx db.Tx) error {
		if _, err := reader.GetCurrentPrincipal(readCtx, tx, p); err != nil {
			return err
		}
		registration := quickRegisterInput("SNAP1", "1234", "新會員")
		registration.PlayerCode = ptrStr("HIDDEN01")
		var upgradeErr error
		member, upgradeErr = m.QuickLogin(ctx, p, registration)
		return upgradeErr
	}

	list, err := reader.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Equal(t, guest.AccountID, member.AccountID, "唯讀快照建立後由另一個連線完成升級")
	require.Len(t, list, 1)
	require.Nil(t, list[0].PlayerCode)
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
	_, p := registerMemberPrincipal(t, m, "snapshot", "123456", "快照會員")
	err := db.NewRunner(pool, db.Hooks{}).RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := m.GetCurrentPrincipal(ctx, tx, p)
		require.NoError(t, err)
		require.Equal(t, p, got)

		_, err = pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = created_at, is_primary = false WHERE id = $1`, p.CharacterID)
		require.NoError(t, err)
		got, err = m.GetCurrentPrincipal(ctx, tx, p)
		require.NoError(t, err)
		require.Equal(t, p, got, "同一個讀取交易內維持原來的角色")
		return nil
	})
	require.NoError(t, err)

	got, err := m.GetCurrentPrincipal(ctx, pool, p)
	require.NoError(t, err)
	require.Equal(t, principal.Principal{
		AccountID: p.AccountID, Kind: principal.KindMember, SessionID: p.SessionID,
	}, got)
}

func TestGetCurrentPrincipal_RejectsInactiveOrUnrelatedIdentity(t *testing.T) {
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
	mismatch.AccountID = uuid.New()
	reject(mismatch)
	mismatch = first
	mismatch.Kind = principal.KindGuest
	reject(mismatch)

	borrowed := first
	borrowed.CharacterID = second.CharacterID
	got, err := m.GetCurrentPrincipal(ctx, pool, borrowed)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, got.CharacterID, "不可回傳其他帳號的角色")

	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, first.AccountID, second.AccountID)
	require.NoError(t, err)
	reject(first)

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
}
