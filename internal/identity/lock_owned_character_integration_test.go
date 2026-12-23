//go:build integration

// 用途：LockOwnedCharacter 的整合測試（需要真的 PostgreSQL）：只有呼叫者自己、未停用的角色可以被鎖定，
// session 已撤銷時拒絕，且回傳的是鎖定當下的角色資料。

package identity_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// lockOwned 在新的交易內呼叫 LockOwnedCharacter 並回傳結果。
func lockOwned(t *testing.T, m *identity.Module, pool *db.Pool, p principal.Principal, id uuid.UUID) (identity.Character, error) {
	t.Helper()
	var got identity.Character
	err := db.NewRunner(pool, db.Hooks{}).Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		var fresh principal.Principal
		var err error
		got, fresh, err = m.LockOwnedCharacter(ctx, tx, p, id)
		if err == nil {
			require.Equal(t, p.AccountID, fresh.AccountID, "回傳最新的帳號身分")
			require.Equal(t, principal.KindMember, fresh.Kind)
		}
		return err
	})
	return got, err
}

func TestLockOwnedCharacter(t *testing.T) {
	m, pool, _ := newModule(t)
	_, p := registerMemberPrincipal(t, m, "lockown1", "123456", "擁有者")
	_, other := registerMemberPrincipal(t, m, "lockown2", "123456", "別人")

	extra, err := m.CreateCharacter(context.Background(), p, identity.CreateCharacterInput{
		PlayerCode: "TEST0026", Name: "第二角色", JobClassID: 100, Level: 80,
	})
	require.NoError(t, err)

	t.Run("自己的角色回傳最新資料", func(t *testing.T) {
		got, err := lockOwned(t, m, pool, p, extra.ID)
		require.NoError(t, err)
		require.Equal(t, extra.ID, got.ID)
		require.Equal(t, "第二角色", got.Name)
		require.EqualValues(t, 100, got.JobClassID)
		require.EqualValues(t, 80, got.Level)
	})

	t.Run("別人的角色視為不存在", func(t *testing.T) {
		_, err := lockOwned(t, m, pool, other, extra.ID)
		testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)
	})

	t.Run("不存在的角色", func(t *testing.T) {
		_, err := lockOwned(t, m, pool, p, uuid.New())
		testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)
	})

	t.Run("已停用的角色", func(t *testing.T) {
		require.NoError(t, m.DeleteCharacter(context.Background(), p, extra.ID))
		_, err := lockOwned(t, m, pool, p, extra.ID)
		testkit.RequireCode(t, err, identity.ErrCharacterUnavailable.Code)
	})

	t.Run("沒有 session", func(t *testing.T) {
		_, err := lockOwned(t, m, pool, principal.Principal{}, extra.ID)
		testkit.RequireCode(t, err, apperr.ErrSessionRequired.Code)
	})

	t.Run("帳號已結束", func(t *testing.T) {
		_, err := pool.Exec(t.Context(), `UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, p.AccountID, other.AccountID)
		require.NoError(t, err)
		_, err = lockOwned(t, m, pool, p, uuid.New())
		testkit.RequireCode(t, err, apperr.ErrSessionRequired.Code)
	})
}
