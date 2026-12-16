//go:build integration

// 用途：以多個實例共用 Redis，驗證連線異動、跨日租約與每日活動紀錄的讀寫。

package stats_test

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/stats"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func peakModules(t *testing.T, rdb *redis.Client) (*stats.Module, *stats.Module, *testkit.Clock, string) {
	t.Helper()
	clk := testkit.NewClock()
	clk.Set(time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC))
	key := "test:stats:peak:" + uuid.NewString()
	t.Cleanup(func() {
		_ = rdb.Del(context.Background(), key, key+":observed", key+":daily:2026-12-07", key+":daily:2026-12-08", key+":daily:2026-12-09").Err()
	})
	deps := stats.Deps{Redis: rdb, Clock: clk, PresenceKey: key}
	return stats.New(deps), stats.New(deps), clk, key
}

func TestDailyPeak_CapturesBurstAcrossInstancesAndKeepsFirstTime(t *testing.T) {
	rdb := testkit.NewRedis(t)
	api, worker, clk, key := peakModules(t, rdb)
	ctx := t.Context()
	for range 20 {
		require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	}
	require.NoError(t, worker.BroadcastOnlineCount(ctx))

	clk.Advance(2 * time.Second)
	first := clk.Now()
	ids := make([]uuid.UUID, 15)
	for i := range ids {
		ids[i] = uuid.New()
	}
	instances := []*stats.Module{api, worker}
	for _, err := range testkit.RunConcurrently(len(ids), func(i int) error {
		return instances[i%len(instances)].Register(ctx, ids[i], uuid.Nil)
	}) {
		require.NoError(t, err)
	}
	clk.Advance(time.Second)
	require.NoError(t, api.Unregister(ctx, ids[0], uuid.Nil))
	require.NoError(t, worker.Renew(ctx, ids[0], uuid.Nil))
	for _, id := range ids {
		require.NoError(t, worker.Unregister(ctx, id, uuid.Nil))
	}
	clk.Advance(7 * time.Second)
	require.NoError(t, worker.BroadcastOnlineCount(ctx))
	require.Equal(t, int64(20), api.GetOnlineCount(ctx))
	ttl, err := rdb.PTTL(ctx, key+":daily:2026-12-07").Result()
	require.NoError(t, err)
	require.Greater(t, ttl, 71*time.Hour)
	require.LessOrEqual(t, ttl, 72*time.Hour)

	api.ObserveActivity(ctx)
	got, err := rdb.HGetAll(ctx, key+":daily:2026-12-07").Result()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"peak": "35", "peak_at_ms": strconv.FormatInt(first.UnixMilli(), 10), "activity": "1"}, got)
}

func TestDailyPeak_OnlyLeasesLiveAtMidnightCarryOver(t *testing.T) {
	for _, op := range []string{"register", "renew", "unregister", "broadcast"} {
		t.Run(op, func(t *testing.T) {
			rdb := testkit.NewRedis(t)
			api, worker, clk, key := peakModules(t, rdb)
			ctx := t.Context()
			midnight := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
			clk.Set(midnight.Add(-2 * time.Minute))
			require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
			clk.Advance(time.Second)
			require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
			id := uuid.New()
			clk.Advance(time.Second)
			require.NoError(t, api.Register(ctx, id, uuid.Nil))

			// 第一筆在午夜到期，另外兩筆跨過午夜，等到第一次觀測時三筆都已過期。
			clk.Set(midnight.Add(3 * time.Second))
			switch op {
			case "register":
				require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
			case "renew":
				require.NoError(t, api.Renew(ctx, id, uuid.Nil))
			case "unregister":
				require.NoError(t, api.Unregister(ctx, id, uuid.Nil))
			case "broadcast":
				require.NoError(t, worker.BroadcastOnlineCount(ctx))
			}
			got, err := rdb.HGetAll(ctx, key+":daily:2026-12-08").Result()
			require.NoError(t, err)
			require.Equal(t, map[string]string{"peak": "2", "peak_at_ms": strconv.FormatInt(midnight.UnixMilli(), 10)}, got)
			previous, err := rdb.HGet(ctx, key+":daily:2026-12-07", "peak").Result()
			require.NoError(t, err)
			require.Equal(t, "3", previous)
		})
	}
}

func TestDailyPeak_AbsentActivityOnlyAndRenewedOnline(t *testing.T) {
	rdb := testkit.NewRedis(t)
	api, worker, clk, key := peakModules(t, rdb)
	ctx := t.Context()
	day := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	clk.Set(day.Add(-2 * time.Minute))
	id := uuid.New()
	require.NoError(t, api.Register(ctx, id, uuid.Nil))
	clk.Set(day)
	require.NoError(t, worker.BroadcastOnlineCount(ctx))
	require.NoError(t, api.Unregister(ctx, id, uuid.Nil))
	missing, err := rdb.Exists(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Zero(t, missing)
	for range 3 {
		api.ObserveActivity(ctx)
	}
	raw, err := rdb.HGetAll(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"activity": "1"}, raw)
	ttl, err := rdb.PTTL(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Greater(t, ttl, 71*time.Hour)
	require.LessOrEqual(t, ttl, 72*time.Hour)

	clk.Advance(time.Second)
	at := clk.Now()
	require.NoError(t, api.Renew(ctx, id, uuid.Nil))
	clk.Advance(2 * time.Minute)
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	got, err := rdb.HGetAll(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"peak": "1", "peak_at_ms": strconv.FormatInt(at.UnixMilli(), 10), "activity": "1"}, got)
}

func TestDailyPeak_ReadUsesLastObservationWithoutMutating(t *testing.T) {
	ctx := t.Context()
	rdb := testkit.NewRedis(t)
	api, _, clk, key := peakModules(t, rdb)
	midnight := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	clk.Set(midnight.Add(-2 * time.Minute))
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	registered := midnight.Add(2 * time.Millisecond)
	clk.Set(registered)
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))

	// 舊連線在午夜到期，新連線在午夜後才建立，時鐘較慢的實例也只能看到一條。
	readerClock := testkit.NewClock()
	reader := stats.New(stats.Deps{Redis: rdb, PresenceKey: key, Clock: readerClock})
	readerClock.Set(midnight.Add(-time.Millisecond))
	require.Equal(t, int64(1), reader.GetOnlineCount(ctx))
	readerClock.Set(registered.Add(2 * time.Minute))
	require.Zero(t, reader.GetOnlineCount(ctx))

	leases, err := rdb.ZCard(ctx, key).Result()
	require.NoError(t, err)
	require.Equal(t, int64(2), leases)
	observed, err := rdb.Get(ctx, key+":observed").Int64()
	require.NoError(t, err)
	require.Equal(t, registered.UnixMilli(), observed)
	peak, err := rdb.HGetAll(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"peak": "1", "peak_at_ms": strconv.FormatInt(registered.UnixMilli(), 10)}, peak)
}

func TestDailyPeak_OrdersLateOperationsAcrossInstances(t *testing.T) {
	midnight := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{{"same_day", time.Millisecond}, {"past_midnight", -time.Millisecond}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			rdb := testkit.NewRedis(t)
			api, _, clk, key := peakModules(t, rdb)
			slow := testkit.NewClock()
			slow.Set(midnight.Add(tc.offset))
			pub := &recordingDirectPublisher{}
			worker := stats.New(stats.Deps{Redis: rdb, PresenceKey: key, Clock: slow, Publisher: pub})
			first := midnight.Add(2 * time.Millisecond)
			clk.Set(first)
			id := uuid.New()
			require.NoError(t, api.Register(ctx, id, uuid.Nil))
			require.NoError(t, worker.BroadcastOnlineCount(ctx))
			require.NoError(t, worker.Renew(ctx, id, uuid.Nil))
			n, err := rdb.Exists(ctx, key+":daily:2026-12-07").Result()
			require.NoError(t, err)
			require.Zero(t, n)
			at, err := rdb.HGet(ctx, key+":daily:2026-12-08", "peak_at_ms").Int64()
			require.NoError(t, err)
			require.Equal(t, first.UnixMilli(), at)
			events := pub.snapshot()
			require.Len(t, events, 1)
			require.Equal(t, first, events[0].TS)
			clk.Set(first.Add(2*time.Minute - time.Millisecond))
			require.Equal(t, int64(1), api.GetOnlineCount(ctx))
		})
	}
}

func TestDailyPeak_PersistsMidnightLeasesAfterExpiry(t *testing.T) {
	ctx := t.Context()
	rdb := testkit.NewRedis(t)
	api, worker, clk, key := peakModules(t, rdb)
	midnight := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	clk.Set(midnight.Add(-119 * time.Second))
	departed := uuid.New()
	for _, id := range []uuid.UUID{uuid.New(), departed} {
		require.NoError(t, api.Register(ctx, id, uuid.Nil))
	}
	clk.Advance(time.Second)
	require.NoError(t, api.Unregister(ctx, departed, uuid.Nil))
	// 縮短 Redis 實際等待時間，讓租約集合在下一次觀測之前自然過期。
	require.NoError(t, rdb.PExpire(ctx, key, time.Millisecond).Err())
	require.Eventually(t, func() bool { n, err := rdb.Exists(ctx, key).Result(); return err == nil && n == 0 }, time.Second, 5*time.Millisecond)
	clk.Set(midnight.Add(time.Minute))
	require.NoError(t, worker.BroadcastOnlineCount(ctx))
	require.Zero(t, worker.GetOnlineCount(ctx))
	pool := testkit.NewDB(t)
	fire := time.Date(2026, 12, 8, 16, 0, 30, 0, time.UTC)
	clk.Set(fire)
	require.NoError(t, snapshotJob(t, pool, rdb, clk, key).Run(ctx, fire))
	var peak int
	var at time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT peak_online, peak_at FROM stats.daily_stats WHERE day='2026-12-08'`).Scan(&peak, &at))
	require.Equal(t, 1, peak)
	require.True(t, midnight.Equal(at), "%v", at)
}

func TestDailyPeak_DropsMidnightProjectionOnLastDeparture(t *testing.T) {
	ctx := t.Context()
	rdb := testkit.NewRedis(t)
	api, _, clk, key := peakModules(t, rdb)
	clk.Set(time.Date(2026, 12, 7, 15, 59, 58, 0, time.UTC))
	id := uuid.New()
	require.NoError(t, api.Register(ctx, id, uuid.Nil))
	clk.Advance(time.Second)
	require.NoError(t, api.Unregister(ctx, id, uuid.Nil))
	n, err := rdb.Exists(ctx, key+":daily:2026-12-08").Result()
	require.NoError(t, err)
	require.Zero(t, n)
}

type midnightClock struct {
	early  atomic.Bool
	start  chan struct{}
	resume chan struct{}
	done   <-chan struct{}
}

func (c *midnightClock) Now() time.Time {
	midnight := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	if c.early.CompareAndSwap(false, true) {
		close(c.start)
		select {
		case <-c.resume:
		case <-c.done:
		}
		return midnight.Add(-time.Millisecond)
	}
	return midnight
}

func TestDailyPeak_MidnightRequestsFinishInReverseOrder(t *testing.T) {
	rdb := testkit.NewRedis(t)
	_, _, _, key := peakModules(t, rdb)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	clk := &midnightClock{start: make(chan struct{}), resume: make(chan struct{}), done: ctx.Done()}
	api := stats.New(stats.Deps{Redis: rdb, PresenceKey: key, Clock: clk})
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.ObserveActivity(ctx)
	}()
	select {
	case <-clk.start:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	api.ObserveActivity(ctx)
	close(clk.resume)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, date := range []string{"2026-12-07", "2026-12-08"} {
		v, err := rdb.HGet(ctx, key+":daily:"+date, "activity").Result()
		require.NoError(t, err, date)
		require.Equal(t, "1", v)
	}
}

func TestDailyPeak_ActivityRetriesAfterRedisRecovers(t *testing.T) {
	rdb := testkit.NewRedis(t)
	_, _, clk, key := peakModules(t, rdb)
	var log bytes.Buffer
	api := stats.New(stats.Deps{Redis: rdb, Clock: clk, PresenceKey: key, Logger: slog.New(slog.NewTextHandler(&log, nil))})
	ctx := t.Context()
	daily := key + ":daily:2026-12-07"
	require.NoError(t, rdb.Set(ctx, daily, "invalid", time.Minute).Err())
	for _, err := range testkit.RunConcurrently(12, func(_ int) error {
		api.ObserveActivity(ctx)
		return nil
	}) {
		require.NoError(t, err)
	}
	require.Equal(t, 1, strings.Count(log.String(), "level=WARN"))
	require.NotContains(t, log.String(), key)
	require.NoError(t, rdb.Del(ctx, daily).Err())
	clk.Advance(time.Second)
	api.ObserveActivity(ctx)
	require.Equal(t, "1", rdb.HGet(ctx, daily, "activity").Val())
	require.NoError(t, rdb.Del(ctx, daily).Err())
	api.ObserveActivity(ctx)
	require.ErrorIs(t, rdb.HGet(ctx, daily, "activity").Err(), redis.Nil)
	clk.Advance(59 * time.Second)
	api.ObserveActivity(ctx)
	require.Equal(t, "1", rdb.HGet(ctx, daily, "activity").Val())
}

func TestDailyPeak_RejectsInvalidDataAndRedisErrors(t *testing.T) {
	rdb := testkit.NewRedis(t)
	api, worker, clk, key := peakModules(t, rdb)
	ctx := t.Context()
	day := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC)
	fire := time.Date(2026, 12, 7, 16, 0, 30, 0, time.UTC)
	pool := testkit.NewDB(t)
	run := snapshotJob(t, pool, rdb, clk, key).Run
	clk.Set(fire)
	dailyKey := key + ":daily:2026-12-07"
	for _, fields := range []map[string]string{
		{"activity": "0"},
		{"activity": "1", "peak": "1"},
		{"peak_at_ms": "0"},
		{"peak": "nan", "peak_at_ms": "2"},
		{"peak": "-1", "peak_at_ms": strconv.FormatInt(day.UnixMilli(), 10)},
		{"peak": "2147483648", "peak_at_ms": strconv.FormatInt(day.UnixMilli(), 10)},
		{"peak": "1", "peak_at_ms": "nan"},
		{"peak": "1", "peak_at_ms": strconv.FormatInt(day.UnixMilli()-1, 10)},
	} {
		require.NoError(t, rdb.Del(ctx, dailyKey).Err())
		require.NoError(t, rdb.HSet(ctx, dailyKey, fields).Err())
		require.Error(t, run(ctx, fire), "%v", fields)
	}

	require.NoError(t, rdb.Set(ctx, dailyKey, "invalid", time.Minute).Err())
	clk.Set(testkit.DefaultNow)
	require.NoError(t, api.Register(ctx, uuid.New(), uuid.Nil))
	require.Equal(t, int64(1), worker.GetOnlineCount(ctx))
	clk.Set(fire)
	require.Error(t, run(ctx, fire))
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats.daily_stats`).Scan(&count))
	require.Zero(t, count)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, run(canceled, fire), context.Canceled)
	offline := snapshotJob(t, pool, nil, clk, key)
	require.Error(t, offline.Run(ctx, fire))
}
