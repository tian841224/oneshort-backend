//go:build integration

// 用途：驗證每日在線峰值的台北日期、時間與唯一性約束，以及資料表升降版。

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestDailyStatsMigration(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	const insert = `INSERT INTO stats.daily_stats (day, peak_online, peak_at) VALUES ('2026-12-16', $1, $2::text::timestamptz)`
	for range 2 {
		var kind string
		require.NoError(t, pool.QueryRow(ctx, `SELECT data_type FROM information_schema.columns
			WHERE table_schema = 'stats' AND table_name = 'daily_stats' AND column_name = 'peak_online'`).Scan(&kind))
		require.Equal(t, "integer", kind)
		_, err = pool.Exec(ctx, `INSERT INTO stats.daily_stats(day, peak_online) VALUES ('infinity', 0)`)
		require.True(t, db.IsCheckViolation(err, "daily_stats_peak_ck"), "%v", err)
		for _, tc := range []struct {
			peak int64
			at   any
		}{
			{-1, nil},
			{0, "2026-12-16 04:00:00Z"},
			{1, nil},
			{1, "2026-12-15 15:59:59.999999Z"},
			{1, "2026-12-16 16:00:00Z"},
		} {
			_, err = pool.Exec(ctx, insert, tc.peak, tc.at)
			require.True(t, db.IsCheckViolation(err, "daily_stats_peak_ck"), "%v", err)
		}
		_, err = pool.Exec(ctx, insert, 35, "2026-12-15 16:00:00Z")
		require.NoError(t, err)
		_, err = pool.Exec(ctx, insert, 0, nil)
		require.True(t, db.IsUniqueViolation(err, "daily_stats_pk"), "%v", err)
		_, err = pool.Exec(ctx, `INSERT INTO stats.daily_stats (day, peak_online, peak_at)
            VALUES ('2026-12-17', 0, NULL), ('2026-12-18', 1, '2026-12-18 15:59:59.999999Z')`)
		require.NoError(t, err)
		require.NoError(t, m.DownTo(ctx, 20261215165127))
		var dropped bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('stats.daily_stats') IS NULL`).Scan(&dropped))
		require.True(t, dropped)
		require.NoError(t, m.Up(ctx))
	}
}
