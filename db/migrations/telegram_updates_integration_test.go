//go:build integration

// 用途：驗證 Telegram 更新編號、保留時間索引及版本往返。

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestTelegramUpdatesMigration(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const insert = `INSERT INTO moderation.telegram_updates (update_id, received_at) VALUES ($1, $2)`
	for range 2 {
		_, err = pool.Exec(ctx, insert, int64(4294967299), now)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, insert, int64(4294967299), now)
		require.True(t, db.IsUniqueViolation(err, "telegram_updates_pk"), "%v", err)
		for _, id := range []int64{-1, 0} {
			_, err = pool.Exec(ctx, insert, id, now)
			require.True(t, db.IsCheckViolation(err, "telegram_updates_id_ck"), "%v", err)
		}
		var ok bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('moderation.telegram_updates_received_idx') IS NOT NULL`).Scan(&ok))
		require.True(t, ok)
		require.NoError(t, m.DownTo(ctx, 20261215133656))
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('moderation.telegram_updates') IS NULL`).Scan(&ok))
		require.True(t, ok)
		require.NoError(t, m.Up(ctx))
	}
}
