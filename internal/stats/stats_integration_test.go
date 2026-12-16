//go:build integration

// 用途：stats 模組的整合測試（需要真的 Redis）：驗證在線租約登記／續租／移除／過期、
// GetOnlineCount 唯讀與 Redis 降級、BroadcastOnlineCount 去重與錯誤處理，以及並發安全。

package stats_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/stats"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type recordingDirectPublisher struct {
	mu     sync.Mutex
	events []realtime.DirectEvent
}

func (p *recordingDirectPublisher) PublishDirect(_ context.Context, evs ...realtime.DirectEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, evs...)
}

func (p *recordingDirectPublisher) snapshot() []realtime.DirectEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]realtime.DirectEvent, len(p.events))
	copy(out, p.events)
	return out
}

func newTestStats(t *testing.T, rdb *redis.Client, leaseTTL time.Duration) (*stats.Module, *testkit.Clock, *recordingDirectPublisher, string) {
	t.Helper()
	clk := testkit.NewClock()
	pub := &recordingDirectPublisher{}
	key := "test:stats:presence:" + uuid.NewString()
	m := stats.New(stats.Deps{
		Redis:            rdb,
		Clock:            clk,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Publisher:        pub,
		PresenceKey:      key,
		PresenceLeaseTTL: leaseTTL,
	})
	cleanupPresence(t, rdb, key)
	return m, clk, pub, key
}

func cleanupPresence(t *testing.T, rdb *redis.Client, key string) {
	t.Helper()
	if rdb == nil {
		return
	}
	date := testkit.DefaultNow.In(gamecalendar.Location).Format(time.DateOnly)
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key, key+":observed", key+":daily:"+date).Err() })
}

func TestPresence_RegisterRenewUnregisterAndCount(t *testing.T) {
	rdb := testkit.NewRedis(t)
	m, _, _, _ := newTestStats(t, rdb, 2*time.Minute)
	ctx := context.Background()

	require.Equal(t, int64(0), m.GetOnlineCount(ctx))

	c1, c2, c3 := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, m.Register(ctx, c1, uuid.Nil))
	require.NoError(t, m.Register(ctx, c2, uuid.Nil))
	require.NoError(t, m.Register(ctx, c3, uuid.Nil))
	// 重複登記同一條連線不應重複計數。
	require.NoError(t, m.Register(ctx, c1, uuid.Nil))
	require.Equal(t, int64(3), m.GetOnlineCount(ctx))

	require.NoError(t, m.Unregister(ctx, c2, uuid.Nil))
	require.Equal(t, int64(2), m.GetOnlineCount(ctx))

	// 重複移除或移除 nil ID 皆為冪等。
	require.NoError(t, m.Unregister(ctx, c2, uuid.Nil))
	require.NoError(t, m.Register(ctx, uuid.Nil, uuid.Nil))
	require.NoError(t, m.Renew(ctx, uuid.Nil, uuid.Nil))
	require.NoError(t, m.Unregister(ctx, uuid.Nil, uuid.Nil))
	require.Equal(t, int64(2), m.GetOnlineCount(ctx))
}

func TestPresence_LeaseExpiryAndRenew(t *testing.T) {
	rdb := testkit.NewRedis(t)
	m, clk, _, key := newTestStats(t, rdb, 2*time.Minute)
	ctx := context.Background()

	c1, c2 := uuid.New(), uuid.New()
	require.NoError(t, m.Register(ctx, c1, uuid.Nil))
	require.NoError(t, m.Register(ctx, c2, uuid.Nil))
	require.Equal(t, int64(2), m.GetOnlineCount(ctx))

	// 推進 90 秒並只續租 c1；兩者均尚未過期。
	clk.Advance(90 * time.Second)
	require.NoError(t, m.Renew(ctx, c1, uuid.Nil))
	require.Equal(t, int64(2), m.GetOnlineCount(ctx))

	// 再推進 30 秒（距 c2 登記恰好滿 2 分鐘，c2 到期；c1 尚餘 90 秒）。
	clk.Advance(30 * time.Second)
	require.Equal(t, int64(1), m.GetOnlineCount(ctx))

	// GetOnlineCount 為唯讀操作，不會修改 ZSET 成員。
	rawCard, err := rdb.ZCard(ctx, key).Result()
	require.NoError(t, err)
	require.Equal(t, int64(2), rawCard)

	// BroadcastOnlineCount 會原子清掉已到期的 c2。
	require.NoError(t, m.BroadcastOnlineCount(ctx))
	rawCard, err = rdb.ZCard(ctx, key).Result()
	require.NoError(t, err)
	require.Equal(t, int64(1), rawCard)

	// 再推進 90 秒後 c1 也到期。
	clk.Advance(90 * time.Second)
	require.Equal(t, int64(0), m.GetOnlineCount(ctx))
}

func TestBroadcastOnlineCount_DeduplicatesUnchangedCount(t *testing.T) {
	rdb := testkit.NewRedis(t)
	m, clk, pub, _ := newTestStats(t, rdb, 2*time.Minute)
	ctx := context.Background()

	// 首次廣播（0 人）會送出一次。
	require.NoError(t, m.BroadcastOnlineCount(ctx))
	evs := pub.snapshot()
	require.Len(t, evs, 1)
	require.Empty(t, evs[0].ID)
	require.Equal(t, realtime.RoomBroadcast, evs[0].Room)
	require.Equal(t, events.TypeSystemOnlineCount, evs[0].Type)
	require.Equal(t, events.SystemOnlineCount{OnlineCount: 0}, evs[0].Data)
	require.Equal(t, clk.Now().UTC(), evs[0].TS)

	// 人數仍為 0，不應再次推播。
	clk.Advance(10 * time.Second)
	require.NoError(t, m.BroadcastOnlineCount(ctx))
	require.Len(t, pub.snapshot(), 1)

	// 新增 2 條連線後，人數變為 2，應推播。
	c1, c2 := uuid.New(), uuid.New()
	require.NoError(t, m.Register(ctx, c1, uuid.Nil))
	require.NoError(t, m.Register(ctx, c2, uuid.Nil))
	clk.Advance(10 * time.Second)
	require.NoError(t, m.BroadcastOnlineCount(ctx))

	evs = pub.snapshot()
	require.Len(t, evs, 2)
	require.Equal(t, events.SystemOnlineCount{OnlineCount: 2}, evs[1].Data)

	// 人數仍為 2，不應推播。
	clk.Advance(10 * time.Second)
	require.NoError(t, m.BroadcastOnlineCount(ctx))
	require.Len(t, pub.snapshot(), 2)

	// 移除 1 條連線後，人數變為 1，應推播。
	require.NoError(t, m.Unregister(ctx, c1, uuid.Nil))
	clk.Advance(10 * time.Second)
	require.NoError(t, m.BroadcastOnlineCount(ctx))

	evs = pub.snapshot()
	require.Len(t, evs, 3)
	require.Equal(t, events.SystemOnlineCount{OnlineCount: 1}, evs[2].Data)
}

func TestPresence_OnlyBroadcastListChanges(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	pub := &recordingDirectPublisher{}
	key := "test:stats:presence:" + uuid.NewString()
	cleanupPresence(t, rdb, key)
	m := stats.New(stats.Deps{
		Redis: rdb, Clock: clk, Publisher: pub, PresenceKey: key,
		Pool: testkit.NewDB(t), Identity: identity.New(identity.Deps{Clock: clk, Logger: slog.Default()}),
	})
	job := m.Jobs()[0]
	require.Equal(t, "stats.online-broadcast", job.Name)
	ctx := t.Context()
	require.NoError(t, job.Run(ctx, clk.Now()))
	require.NoError(t, job.Run(ctx, clk.Now()))
	evs := pub.snapshot()
	require.Len(t, evs, 2)
	require.Equal(t, events.TypeSystemOnlineCharactersChanged, evs[1].Type)
	require.Equal(t, events.SystemOnlineCharactersChanged{}, evs[1].Data)

	// 匿名連線只會變更人數。
	require.NoError(t, m.Register(ctx, uuid.New(), uuid.Nil))
	require.NoError(t, job.Run(ctx, clk.Now()))
	evs = pub.snapshot()
	require.Len(t, evs, 3)
	require.Equal(t, events.SystemOnlineCount{OnlineCount: 1}, evs[2].Data)
}

func TestPresence_ConcurrentOperations(t *testing.T) {
	rdb := testkit.NewRedis(t)
	m, _, _, _ := newTestStats(t, rdb, 2*time.Minute)
	ctx := context.Background()

	const workers = 20
	ids := make([]uuid.UUID, workers)
	for i := range ids {
		ids[i] = uuid.New()
	}

	errs := testkit.RunConcurrently(workers, func(i int) error {
		if err := m.Register(ctx, ids[i], uuid.Nil); err != nil {
			return err
		}
		if err := m.Renew(ctx, ids[i], uuid.Nil); err != nil {
			return err
		}
		_ = m.GetOnlineCount(ctx)
		if i%2 == 0 {
			return m.Unregister(ctx, ids[i], uuid.Nil)
		}
		return nil
	})
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int64(workers/2), m.GetOnlineCount(ctx))
}

func newDeadRedis(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:                  "127.0.0.1:1",
		DialTimeout:           20 * time.Millisecond,
		ReadTimeout:           20 * time.Millisecond,
		MaxRetries:            -1,
		DialerRetries:         -1,
		PoolTimeout:           20 * time.Millisecond,
		ContextTimeoutEnabled: true,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestPresence_RedisUnavailableDegradesGracefully(t *testing.T) {
	badRDB := newDeadRedis(t)

	pub := &recordingDirectPublisher{}
	clk := testkit.NewClock()
	m := stats.New(stats.Deps{
		Redis:       badRDB,
		Clock:       clk,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Publisher:   pub,
		PresenceKey: "test:stats:bad:" + uuid.NewString(),
	})

	ctx := context.Background()
	require.Equal(t, int64(0), m.GetOnlineCount(ctx))

	err := m.BroadcastOnlineCount(ctx)
	require.Error(t, err)
	require.Empty(t, pub.snapshot())
}

func TestBroadcastOnlineCount_ErrorDoesNotOverwriteLastBroadcast(t *testing.T) {
	rdb := testkit.NewRedis(t)

	clk := testkit.NewClock()
	pub := &recordingDirectPublisher{}
	key := "test:stats:presence:" + uuid.NewString()
	cleanupPresence(t, rdb, key)

	// 用實際可用的 Redis 先登記 1 條連線並成功廣播一次。
	good := stats.New(stats.Deps{
		Redis:       rdb,
		Clock:       clk,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Publisher:   pub,
		PresenceKey: key,
	})
	ctx := context.Background()
	require.NoError(t, good.Register(ctx, uuid.New(), uuid.Nil))
	require.NoError(t, good.BroadcastOnlineCount(ctx))
	require.Len(t, pub.snapshot(), 1)

	// 在同一個實例以已取消的 context 觸發錯誤（例如關機或失去 leader），確認不會破壞先前基準。
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	require.Error(t, good.BroadcastOnlineCount(canceledCtx))
	require.Len(t, pub.snapshot(), 1)

	// 恢復正常呼叫時，人數仍為 1 應被去重略過；變為 2 時才送出。
	require.NoError(t, good.BroadcastOnlineCount(ctx))
	require.Len(t, pub.snapshot(), 1)
	require.NoError(t, good.Register(ctx, uuid.New(), uuid.Nil))
	require.NoError(t, good.BroadcastOnlineCount(ctx))
	evs := pub.snapshot()
	require.Len(t, evs, 2)
	require.Equal(t, events.SystemOnlineCount{OnlineCount: 2}, evs[1].Data)
}
