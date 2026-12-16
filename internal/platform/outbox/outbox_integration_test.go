//go:build integration

// 用途：outbox 的整合測試（需要真的 PostgreSQL 與 Redis），驗證交易原子性、依序派送、
// 過期積壓改送 system.resync、subscription.revoked 不丟棄、Redis 斷線重試、LISTEN 喚醒與保留清除。

package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeMetrics struct {
	mu          sync.Mutex
	pending     int64
	oldestAge   time.Duration
	failedTotal int
}

func (f *fakeMetrics) SetOutboxPending(count int64, oldestAge time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = count
	f.oldestAge = oldestAge
}

func (f *fakeMetrics) ObserveOutboxFailed(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failedTotal += n
}

func (f *fakeMetrics) snapshot() (pending int64, oldestAge time.Duration, failedTotal int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pending, f.oldestAge, f.failedTotal
}

type drainingMetrics struct {
	fakeMetrics
	afterBatch func()
}

func (m *drainingMetrics) ObserveOutboxFailed(n int) {
	m.fakeMetrics.ObserveOutboxFailed(n)
	m.afterBatch()
}

func TestOutbox_UpdatesMetricsWhileDraining(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)
	require.NoError(t, runner.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx,
			realtime.ToRoom("lobby", "system.notice", nil),
			realtime.ToRoom("lobby", "system.notice", nil),
			realtime.ToRoom("lobby", "system.notice", nil),
		)
	}))
	clk.Advance(30 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	metrics := &drainingMetrics{}
	var pendingDuringDrain []int64
	var agesDuringDrain []time.Duration
	batches := 0
	metrics.afterBatch = func() {
		batches++
		if batches > 1 {
			pending, age, _ := metrics.snapshot()
			pendingDuringDrain = append(pendingDuringDrain, pending)
			agesDuringDrain = append(agesDuringDrain, age)
		}
		clk.Advance(time.Second)
		if batches == 3 {
			cancel()
		}
	}
	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, metrics,
		outbox.WithBatchSize(1),
		outbox.WithChannels("rt:test:events:"+uuid.NewString(), "rt:test:control:"+uuid.NewString()),
	)
	require.NoError(t, disp.Run(ctx))
	require.Equal(t, []int64{2, 1}, pendingDuringDrain)
	require.Equal(t, []time.Duration{31 * time.Second, 32 * time.Second}, agesDuringDrain)
}

// subscribeChannel 訂閱測試專用的 Redis 頻道並等待訂閱生效。
func subscribeChannel(t *testing.T, rdb *redis.Client, channel string) *redis.PubSub {
	t.Helper()
	ps := rdb.Subscribe(context.Background(), channel)
	t.Cleanup(func() { _ = ps.Close() })
	_, err := ps.ReceiveTimeout(context.Background(), 5*time.Second)
	require.NoError(t, err)
	return ps
}

func receiveMessage(t *testing.T, ps *redis.PubSub) string {
	t.Helper()
	raw, err := ps.ReceiveTimeout(context.Background(), 5*time.Second)
	require.NoError(t, err)
	msg, ok := raw.(*redis.Message)
	require.True(t, ok, "預期收到 *redis.Message，實際為 %T", raw)
	return msg.Payload
}

func TestOutbox_EnqueueRollbackDoesNotPersistAndDispatchPreservesOrder(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)

	eventsCh := "rt:test:events:" + uuid.NewString()
	controlCh := "rt:test:control:" + uuid.NewString()
	ps := subscribeChannel(t, rdb, eventsCh)

	// 回滾的交易不應該留下 outbox 事件。
	errRollback := errors.New("故意回滾")
	err := runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		require.NoError(t, writer.Enqueue(ctx, tx, realtime.Event{
			Room: "party:rollback",
			Type: "party.updated",
			Data: map[string]int{"revision": 1},
		}))
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)

	// 提交的交易寫入兩筆事件。
	createdAt := clk.Now().UTC()
	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx,
			realtime.Event{Room: "party:1", Type: "party.created", Data: map[string]int{"revision": 1}},
			realtime.Event{Room: "party:1", Type: "party.member_joined", Data: map[string]int{"revision": 2}},
		)
	}))

	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, nil, outbox.WithChannels(eventsCh, controlCh))
	processed, more, err := disp.DispatchOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, processed)
	require.False(t, more)

	var first, second realtime.WireEvent
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, ps)), &first))
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, ps)), &second))

	require.Equal(t, "party:1", first.Room)
	require.Equal(t, "party.created", first.Type)
	require.JSONEq(t, `{"revision":1}`, string(first.Data))
	require.Equal(t, createdAt, first.TS)

	require.Equal(t, "party:1", second.Room)
	require.Equal(t, "party.member_joined", second.Type)
	require.JSONEq(t, `{"revision":2}`, string(second.Data))
	require.NotEqual(t, first.ID, second.ID)

	var unpublished int64
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM platform.outbox_events WHERE published_at IS NULL`).Scan(&unpublished))
	require.Zero(t, unpublished)
}

func TestOutbox_StaleNormalEventsSendResyncWhileRevocationStillDelivered(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)
	metrics := &fakeMetrics{}

	eventsCh := "rt:test:events:" + uuid.NewString()
	controlCh := "rt:test:control:" + uuid.NewString()
	eventsPS := subscribeChannel(t, rdb, eventsCh)
	controlPS := subscribeChannel(t, rdb, controlCh)

	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx,
			realtime.Event{Room: "party:1", Type: "party.updated", Data: map[string]int{"revision": 1}},
			realtime.Event{Room: "account:1", Type: realtime.EventSubscriptionRevoked, Data: map[string]string{"room": "party:1"}},
			realtime.Event{Room: "party:2", Type: "party.updated", Data: map[string]int{"revision": 2}},
		)
	}))

	// 模擬派送者停擺 3 分鐘（超過 2 分鐘過期門檻）。
	clk.Advance(3 * time.Minute)

	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, metrics, outbox.WithChannels(eventsCh, controlCh))
	processed, more, err := disp.DispatchOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, processed)
	require.False(t, more)

	// rt:events 只能收到 subscription.revoked，不能收到過期的一般事件。
	var rev realtime.WireEvent
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, eventsPS)), &rev))
	require.Equal(t, realtime.EventSubscriptionRevoked, rev.Type)
	require.Equal(t, "account:1", rev.Room)

	_, err = eventsPS.ReceiveTimeout(context.Background(), 200*time.Millisecond)
	require.Error(t, err, "過期的一般事件不應發布到 rt:events")

	// rt:control 應收到一次 system.resync。
	var ctl realtime.ControlMessage
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, controlPS)), &ctl))
	require.Equal(t, realtime.ControlSystemResync, ctl.Type)

	// 資料庫狀態：1 筆已發布、2 筆已標記 failed_at。
	var publishedCount, failedCount int64
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FILTER (WHERE published_at IS NOT NULL),
		        COUNT(*) FILTER (WHERE failed_at IS NOT NULL)
		 FROM platform.outbox_events`).Scan(&publishedCount, &failedCount))
	require.EqualValues(t, 1, publishedCount)
	require.EqualValues(t, 2, failedCount)

	_, _, failedMetric := metrics.snapshot()
	require.Equal(t, 2, failedMetric)
}

func TestOutbox_RedisFailureRetriesAndRecoversCleanly(t *testing.T) {
	pool := testkit.NewDB(t)
	goodRedis := testkit.NewRedis(t)
	badRedis, err := redisx.Open("redis://127.0.0.1:1/0", "oneshort-test")
	require.NoError(t, err)
	t.Cleanup(func() { _ = badRedis.Close() })

	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)
	metrics := &fakeMetrics{}

	eventsCh := "rt:test:events:" + uuid.NewString()
	controlCh := "rt:test:control:" + uuid.NewString()
	eventsPS := subscribeChannel(t, goodRedis, eventsCh)
	controlPS := subscribeChannel(t, goodRedis, controlCh)

	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx,
			realtime.Event{Room: "party:1", Type: "party.updated", Data: map[string]int{"revision": 1}},
			realtime.Event{Room: "account:1", Type: realtime.EventSubscriptionRevoked, Data: map[string]string{"room": "party:1"}},
		)
	}))

	// Redis 斷線 3 分鐘：system.resync 與撤銷都發不出去，不應過早標記 failed_at，改記 attempts 與 last_error。
	clk.Advance(3 * time.Minute)
	badDisp := outbox.NewDispatcher(pool, runner, badRedis, clk, quiet, metrics, outbox.WithChannels(eventsCh, controlCh))
	processed, more, err := badDisp.DispatchOnce(context.Background())
	require.NoError(t, err)
	require.Zero(t, processed)
	require.False(t, more)

	var pendingCount, attemptsSum int64
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*), COALESCE(SUM(attempts), 0)
		 FROM platform.outbox_events
		 WHERE published_at IS NULL AND failed_at IS NULL AND last_error IS NOT NULL`).Scan(&pendingCount, &attemptsSum))
	require.EqualValues(t, 2, pendingCount)
	require.EqualValues(t, 2, attemptsSum)

	// Redis 恢復後，過期一般事件會先成功送出 system.resync 再標記 failed_at，撤銷事件則成功發布。
	goodDisp := outbox.NewDispatcher(pool, runner, goodRedis, clk, quiet, metrics, outbox.WithChannels(eventsCh, controlCh))
	processed, _, err = goodDisp.DispatchOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, processed)

	var rev realtime.WireEvent
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, eventsPS)), &rev))
	require.Equal(t, realtime.EventSubscriptionRevoked, rev.Type)

	var ctl realtime.ControlMessage
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, controlPS)), &ctl))
	require.Equal(t, realtime.ControlSystemResync, ctl.Type)
}

func TestOutbox_RunWakesOnNotifyAndResetsMetricsOnStop(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)
	metrics := &fakeMetrics{}

	eventsCh := "rt:test:events:" + uuid.NewString()
	controlCh := "rt:test:control:" + uuid.NewString()
	eventsPS := subscribeChannel(t, rdb, eventsCh)

	// 刻意把輪詢間隔設成 1 分鐘，確認是由 LISTEN/NOTIFY 立即喚醒。
	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, metrics,
		outbox.WithPollInterval(time.Minute),
		outbox.WithChannels(eventsCh, controlCh),
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- disp.Run(ctx) }()

	// 等 LISTEN 連線建立完成後寫入事件。
	time.Sleep(150 * time.Millisecond)

	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx, realtime.Event{
			Room: "lobby",
			Type: "system.notice",
			Data: map[string]string{"text": "hi"},
		})
	}))

	var ev realtime.WireEvent
	require.NoError(t, json.Unmarshal([]byte(receiveMessage(t, eventsPS)), &ev))
	require.Equal(t, "lobby", ev.Room)
	require.Equal(t, "system.notice", ev.Type)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消後 Dispatcher.Run 未結束")
	}

	pending, age, _ := metrics.snapshot()
	require.Zero(t, pending)
	require.Zero(t, age)
}

func TestOutbox_PurgeExpiredDeletesOnlyFinishedEventsOlderThanRetention(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	now := clk.Now().UTC()

	// 寫入 4 種狀態的事件：4 天前已發布、4 天前已失敗、2 天前已發布、4 天前未發布。
	_, err := pool.Exec(context.Background(), `
		INSERT INTO platform.outbox_events (room, type, data, created_at, published_at, failed_at) VALUES
		('r1', 't1', '{}', $1, $1, NULL),
		('r2', 't2', '{}', $1, NULL, $1),
		('r3', 't3', '{}', $2, $2, NULL),
		('r4', 't4', '{}', $1, NULL, NULL)
	`, now.Add(-4*24*time.Hour), now.Add(-2*24*time.Hour))
	require.NoError(t, err)

	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, nil)
	deleted, err := disp.PurgeExpired(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)

	rows, err := pool.Query(context.Background(), `SELECT room FROM platform.outbox_events ORDER BY room`)
	require.NoError(t, err)
	defer rows.Close()
	var remaining []string
	for rows.Next() {
		var room string
		require.NoError(t, rows.Scan(&room))
		remaining = append(remaining, room)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"r3", "r4"}, remaining)
}

func TestOutbox_CanceledContextDoesNotRecordFailureOrFalseSuccess(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	writer := outbox.NewWriter(clk)
	metrics := &fakeMetrics{}

	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx, realtime.Event{
			Room: "lobby",
			Type: "system.notice",
			Data: map[string]string{"text": "hi"},
		})
	}))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	disp := outbox.NewDispatcher(pool, runner, rdb, clk, quiet, metrics)
	_, _, err := disp.DispatchOnce(canceledCtx)
	require.ErrorIs(t, err, context.Canceled)

	var attempts int32
	var lastErr *string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT attempts, last_error FROM platform.outbox_events LIMIT 1`).Scan(&attempts, &lastErr))
	require.Zero(t, attempts)
	require.Nil(t, lastErr)
	_, _, failedMetric := metrics.snapshot()
	require.Zero(t, failedMetric)

	_, err = disp.PurgeExpired(canceledCtx)
	require.ErrorIs(t, err, context.Canceled)
}

type recordingDirectPublisher struct {
	events []realtime.DirectEvent
}

func (p *recordingDirectPublisher) PublishDirect(_ context.Context, events ...realtime.DirectEvent) {
	p.events = append(p.events, events...)
}

func TestWriter_RevocationFastPathRunsAfterCommitOnly(t *testing.T) {
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	direct := &recordingDirectPublisher{}
	writer := outbox.NewWriter(clk, outbox.WithDirectPublisher(direct))

	acctID := uuid.New()
	revEv := realtime.RevokeSubscriptions(acctID, realtime.SubscriptionRevoked{
		Rooms: []string{realtime.PartyRoom(uuid.New())},
	})

	// 回滾時不觸發撤銷快速通道，也不會寫進 outbox。
	err := runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		require.NoError(t, writer.Enqueue(ctx, tx, revEv))
		return context.Canceled
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, direct.events)

	// 提交成功時：一般事件不走快速通道，subscription.revoked 會同時寫入 outbox 並於 commit 後立即走快速通道。
	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx,
			realtime.ToRoom(realtime.RoomLobby, "system.notice", map[string]string{"text": "hi"}),
			revEv,
		)
	}))
	require.Len(t, direct.events, 1)
	require.Equal(t, realtime.EventSubscriptionRevoked, direct.events[0].Type)
	require.Equal(t, realtime.AccountRoom(acctID), direct.events[0].Room)

	var outboxCount int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM platform.outbox_events`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
}

func TestWriter_RevocationsUseOutboxIDs(t *testing.T) {
	pool := testkit.NewDB(t)
	runner := db.NewRunner(pool, db.Hooks{})
	direct := &recordingDirectPublisher{}
	writer := outbox.NewWriter(testkit.NewClock(), outbox.WithDirectPublisher(direct))
	account := uuid.New()
	room := realtime.PartyRoom(uuid.New())
	revocations := []realtime.Event{
		realtime.RevokeSubscriptions(account, realtime.SubscriptionRevoked{Room: room}),
		realtime.RevokeSubscriptions(uuid.New(), realtime.SubscriptionRevoked{Room: room}),
		realtime.RevokeSubscriptions(account, realtime.SubscriptionRevoked{Room: realtime.PartyRoom(uuid.New())}),
	}
	notice := realtime.ToRoom(realtime.RoomLobby, "system.notice", nil)
	require.NoError(t, runner.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
		return writer.Enqueue(ctx, tx, notice, revocations[0], revocations[1], notice, revocations[2])
	}))
	require.Len(t, direct.events, len(revocations))
	for i, ev := range revocations {
		data, err := json.Marshal(ev.Data)
		require.NoError(t, err)
		var id string
		var createdAt time.Time
		require.NoError(t, pool.QueryRow(t.Context(), `
			SELECT id::text, created_at FROM platform.outbox_events
			WHERE room = $1 AND type = $2 AND data = $3::jsonb`, ev.Room, ev.Type, data).Scan(&id, &createdAt))
		got := direct.events[i]
		require.Equal(t, id, got.ID)
		require.Equal(t, ev.Room, got.Room)
		require.Equal(t, ev.Type, got.Type)
		require.Equal(t, createdAt.UTC(), got.TS)
		gotData, err := json.Marshal(got.Data)
		require.NoError(t, err)
		require.JSONEq(t, string(data), string(gotData))
	}
}

type failingDirectMetrics struct {
	failed int
}

func (m *failingDirectMetrics) ObserveRealtimeDirectPublishFailed() { m.failed++ }

func TestPublisher_BlocksInsideRealTx(t *testing.T) {
	pool := testkit.NewDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	runner := db.NewRunner(pool, db.Hooks{})
	metrics := &failingDirectMetrics{}
	pub := realtime.NewPublisher(rdb, clk, quiet, metrics)

	require.NoError(t, runner.Run(context.Background(), func(ctx context.Context, _ db.Tx) error {
		pub.PublishDirect(ctx, realtime.DirectEvent{
			Room: realtime.RoomLobby,
			Type: "chat.message_created",
			Data: map[string]string{"body": "blocked"},
		})
		return nil
	}))
	require.Equal(t, 1, metrics.failed)
}
