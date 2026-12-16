//go:build integration

// 用途：驗證跨日快照讀取 Redis 與寫入 PostgreSQL 的邊界、重試和不覆寫。

package stats_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/stats"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func snapshotJob(t *testing.T, pool *db.Pool, rdb *redis.Client, clk *testkit.Clock, key string) scheduler.Job {
	t.Helper()
	worker := stats.New(stats.Deps{Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Clock: clk, Redis: rdb, PresenceKey: key})
	for _, job := range worker.Jobs() {
		if job.Name == "stats.daily-snapshot" {
			return job
		}
	}
	t.Fatal("缺少每日在線快照排程")
	return scheduler.Job{}
}

func TestDailySnapshot_TaipeiMidnightAndConcurrentRetries(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	api, _, clk, key := peakModules(t, rdb)
	run := snapshotJob(t, pool, rdb, clk, key).Run
	first := time.Date(2026, 12, 7, 15, 59, 59, 400000000, time.UTC)
	clk.Set(first)
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	fire := time.Date(2026, 12, 7, 16, 0, 30, 0, time.UTC)
	clk.Set(fire)
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	for _, err := range testkit.RunConcurrently(6, func(_ int) error { return run(ctx, fire) }) {
		require.NoError(t, err)
	}
	require.NoError(t, rdb.HSet(ctx, key+":daily:2026-12-07", "peak", 99).Err())
	clk.Advance(12 * time.Hour)
	require.NoError(t, run(ctx, fire))
	closed := testkit.NewRedis(t)
	require.NoError(t, closed.Close())
	require.NoError(t, snapshotJob(t, pool, closed, clk, key).Run(ctx, fire))
	var count, peak int64
	var at time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats.daily_stats`).Scan(&count))
	require.Equal(t, int64(1), count)
	require.NoError(t, pool.QueryRow(ctx, `SELECT peak_online, peak_at FROM stats.daily_stats WHERE day='2026-12-07'`).Scan(&peak, &at))
	require.Equal(t, int64(2), peak)
	require.True(t, first.Equal(at), "%v", at)
}

func TestDailySnapshot_RollbackAndRetry(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	api, _, clk, key := peakModules(t, rdb)
	ctx := t.Context()
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	forbidden := db.NewRunner(pool, db.Hooks{Begin: []db.BeginHook{func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Exec(ctx, "SET TRANSACTION READ ONLY")
		return err
	}}})
	worker := stats.New(stats.Deps{Pool: pool, Tx: forbidden, Clock: clk, Redis: rdb, PresenceKey: key})
	fire := time.Date(2026, 12, 7, 16, 0, 30, 0, time.UTC)
	clk.Set(fire)
	require.Error(t, worker.Jobs()[1].Run(ctx, fire))
	var n int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM stats.daily_stats").Scan(&n))
	require.Zero(t, n)
	clk.Advance(10 * time.Minute)
	require.NoError(t, snapshotJob(t, pool, rdb, clk, key).Run(ctx, fire))
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM stats.daily_stats WHERE peak_online=1 AND peak_at=$1", testkit.DefaultNow).Scan(&n))
	require.Equal(t, 1, n)
}

func TestDailySnapshot_MissingAndUnavailableAreDifferent(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	api, _, clk, key := peakModules(t, rdb)
	run := snapshotJob(t, pool, rdb, clk, key).Run
	fire := time.Date(2026, 12, 7, 16, 0, 30, 0, time.UTC)
	clk.Set(fire)
	require.NoError(t, run(ctx, fire))
	closed := testkit.NewRedis(t)
	require.NoError(t, closed.Close())
	require.Error(t, snapshotJob(t, pool, closed, clk, key).Run(ctx, fire))
	daily := key + ":daily:2026-12-07"
	require.NoError(t, rdb.HSet(ctx, daily, "peak", "5").Err())
	require.Error(t, run(ctx, fire))
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats.daily_stats`).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, rdb.Del(ctx, daily).Err())
	clk.Set(testkit.DefaultNow)
	api.ObserveActivity(ctx)
	require.NoError(t, run(ctx, fire))
	clk.Set(time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC))
	require.NoError(t, run(ctx, fire))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats.daily_stats`).Scan(&count))
	require.Zero(t, count)
	clk.Set(fire.Add(10 * time.Minute))
	require.NoError(t, run(ctx, fire))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats.daily_stats WHERE day='2026-12-07' AND peak_online=0 AND peak_at IS NULL`).Scan(&count))
	require.Equal(t, 1, count)
}
