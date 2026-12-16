//go:build integration

// 用途：私訊升降版不得遺失聊天室的永久禁止關係。
package migrations_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestDirectRoomsMigration(t *testing.T) {
	ctx := t.Context()
	pool := identityDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	const before = 20261215181413
	for range 2 {
		require.NoError(t, m.DownTo(ctx, before))
		require.NoError(t, m.Up(ctx))
	}
	const insert = `INSERT INTO messaging.direct_rooms (id,low_account_id,high_account_id,low_left,high_left,updated_at) VALUES ($1,least($2::uuid,$3::uuid),greatest($2::uuid,$3::uuid),true,true,$4)`
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		return exec(tx, insert, newID(), f.member, f.member, now)
	})
	require.True(t, db.IsCheckViolation(err, "direct_rooms_order_ck"), "%v", err)
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		mustExec(t, tx, insert, newID(), f.member, f.guest, now)
		return exec(tx, insert, newID(), f.member, f.guest, now)
	})
	require.True(t, db.IsUniqueViolation(err, "direct_rooms_pair_uq"), "%v", err)
	// 降版開始時房間尚未提交。取得鎖後必須看見這筆資料並拒絕刪表。
	done := make(chan error, 1)
	err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		mustExec(t, tx, insert, newID(), f.member, f.guest, now)
		var pid int
		require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
		go func() { done <- m.DownTo(ctx, before) }()
		require.Eventually(t, func() bool {
			var blocked bool
			err := pool.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
				AND wait_event_type='Lock' AND $1::int=ANY(pg_blocking_pids(pid))
			)`, pid).Scan(&blocked)
			return err == nil && blocked
		}, 4*time.Second, 20*time.Millisecond)
		return tx.Commit(ctx)
	})
	require.NoError(t, err)
	require.ErrorContains(t, <-done, "direct rooms still exist")
	require.ErrorContains(t, m.DownTo(ctx, before), "direct rooms still exist")
	var n int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM messaging.direct_rooms WHERE low_left AND high_left").Scan(&n))
	require.Equal(t, 1, n)
}
