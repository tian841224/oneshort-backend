//go:build integration

// 用途：驗證系統管理員必須獨立於玩家登入，並在呼叫端交易中鎖定後重驗。

package identity_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const systemAdminID = "01900000-0000-7000-8000-000000000402"

func TestLockSystemAdmin_RequiresIsolatedAdmin(t *testing.T) {
	m, pool, _ := newModule(t)
	ctx := t.Context()
	id := uuid.MustParse(systemAdminID)
	runner := db.NewRunner(pool, db.Hooks{})
	_, player := registerMemberPrincipal(t, m, "WEBADMIN", "1234", "網站管理員")
	_, err := pool.Exec(ctx, "UPDATE identity.accounts SET is_admin=true WHERE id=$1", player.AccountID)
	require.NoError(t, err)
	require.NoError(t, runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := m.LockSystemAdmin(ctx, tx, id); err != nil {
			return err
		}
		const lock = "SELECT id FROM identity.accounts WHERE id=$1 FOR UPDATE NOWAIT"
		_, err := pool.Exec(ctx, lock, id)
		require.Equal(t, "55P03", db.SQLState(err), "系統帳號必須鎖到呼叫端交易結束")
		_, err = pool.Exec(ctx, lock, player.AccountID)
		return err
	}))
	err = runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return m.LockSystemAdmin(ctx, tx, player.AccountID)
	})
	testkit.RequireCode(t, err, apperr.ErrAdminRequired.Code)

	for name, statement := range map[string]string{
		"帳號不存在": "DELETE FROM identity.accounts WHERE id=$1",
		"已降權":   "UPDATE identity.accounts SET is_admin=false WHERE id=$1",
		"有 PIN": "UPDATE identity.accounts SET pin_hash='existing', account_name='SYSADMIN' WHERE id=$1",
		"已合併":   "UPDATE identity.accounts SET merged_into=(SELECT id FROM identity.accounts WHERE account_name='WEBADMIN') WHERE id=$1",
		"已綁定": `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
			SELECT gen_random_uuid(), id, 'DISCORD', '987', created_at FROM identity.accounts WHERE id=$1`,
		"有停用角色": `INSERT INTO identity.characters (id, account_id, name, job_class_id, level, created_at, updated_at, deleted_at)
			SELECT gen_random_uuid(), id, '已停用', 0, 1, created_at, created_at, created_at FROM identity.accounts WHERE id=$1`,
		"有已撤銷的登入": `INSERT INTO identity.sessions (id, account_id, token_hash, created_at, last_seen_at, expires_at, revoked_at)
			SELECT gen_random_uuid(), id, decode(repeat('00',32),'hex'), created_at, created_at, created_at, created_at
			FROM identity.accounts WHERE id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			err := runner.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
				result, err := tx.Exec(ctx, statement, id)
				require.NoError(t, err)
				require.EqualValues(t, 1, result.RowsAffected())
				return m.LockSystemAdmin(ctx, tx, id)
			})
			testkit.RequireCode(t, err, apperr.ErrAdminRequired.Code)
		})
	}
}

func TestLockSystemAdmin_RechecksBindingAfterWaiting(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := t.Context()
	id := uuid.MustParse(systemAdminID)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		VALUES ($1, $2, 'DISCORD', '123', $3) RETURNING pg_backend_pid()`, uuid.New(), id, clk.Now()).Scan(&blocker))
	done := make(chan error, 1)
	go func() {
		done <- db.NewRunner(pool, db.Hooks{}).Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return m.LockSystemAdmin(ctx, tx, id)
		})
	}()
	banWaitForBlocker(t, pool, blocker)
	require.NoError(t, tx.Commit(ctx))
	testkit.RequireCode(t, <-done, apperr.ErrAdminRequired.Code)
}
