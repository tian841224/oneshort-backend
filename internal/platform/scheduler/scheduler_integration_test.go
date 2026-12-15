//go:build integration

// 用途：排程器的整合測試（需要真的 PostgreSQL），驗證只有一個 leader 與自動接手、漏跑補跑、失敗重試與接手被遺棄的執行。

package scheduler_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// quiet 是丟掉所有輸出的 logger。
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestScheduler_OnlyOneLeaderAndFailover(t *testing.T) {
	pool := testkit.NewDB(t)
	key := time.Now().UnixNano()
	var runsA, runsB atomic.Int32
	job := func(counter *atomic.Int32) []scheduler.Job {
		return []scheduler.Job{{Name: "test.tick", Every: 20 * time.Millisecond, Run: func(context.Context, time.Time) error {
			counter.Add(1)
			return nil
		}}}
	}
	a, err := scheduler.New(pool, clock.System{}, quiet, nil, job(&runsA), scheduler.WithLockKey(key), scheduler.WithRetryInterval(50*time.Millisecond))
	require.NoError(t, err)
	b, err := scheduler.New(pool, clock.System{}, quiet, nil, job(&runsB), scheduler.WithLockKey(key), scheduler.WithRetryInterval(50*time.Millisecond))
	require.NoError(t, err)

	ctxA, stopA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	go func() { _ = a.Run(ctxA); close(doneA) }()
	require.Eventually(t, a.IsLeader, 2*time.Second, 10*time.Millisecond)

	ctxB, stopB := context.WithCancel(context.Background())
	t.Cleanup(stopB)
	go func() { _ = b.Run(ctxB) }()
	time.Sleep(200 * time.Millisecond)
	require.False(t, b.IsLeader(), "follower must not run while the leader holds the lock")
	require.Zero(t, runsB.Load())

	stopA()
	<-doneA
	require.Eventually(t, b.IsLeader, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return runsB.Load() > 0 }, 2*time.Second, 10*time.Millisecond)
	require.Positive(t, runsA.Load())
}

func TestScheduler_CronCatchUpRunsMissedFiringOnce(t *testing.T) {
	pool := testkit.NewDB(t)
	var runs atomic.Int32
	var got atomic.Value
	job := scheduler.Job{
		Name: "test.daily", Cron: "0 0 * * *", Location: time.UTC,
		CatchUp: func(now, missed time.Time) bool { return now.Sub(missed) < 24*time.Hour },
		Run: func(_ context.Context, at time.Time) error {
			runs.Add(1)
			got.Store(at)
			return nil
		},
	}
	start := func() context.CancelFunc {
		s, err := scheduler.New(pool, clock.System{}, quiet, nil, []scheduler.Job{job},
			scheduler.WithLockKey(time.Now().UnixNano()), scheduler.WithRetryInterval(50*time.Millisecond))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		go func() { _ = s.Run(ctx) }()
		return cancel
	}

	stop := start()
	require.Eventually(t, func() bool { return runs.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	stop()

	// 第二個 leader 不能再執行同一次觸發（由 job_runs 主鍵保證）。
	stop = start()
	time.Sleep(300 * time.Millisecond)
	stop()
	require.EqualValues(t, 1, runs.Load())

	today := time.Now().UTC().Truncate(24 * time.Hour)
	require.Equal(t, today, got.Load().(time.Time))
	var status string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT status FROM platform.job_runs WHERE job = 'test.daily' AND scheduled_for = $1`, today).Scan(&status))
	require.Equal(t, "SUCCEEDED", status)
}

func TestScheduler_CronSecondFiresAndCatchesUpAtTaipeiMidnight(t *testing.T) {
	pool := testkit.NewDB(t)
	today := time.Date(2026, 12, 2, 16, 0, 30, 0, time.UTC)
	yesterday := time.Date(2026, 12, 1, 16, 0, 30, 0, time.UTC)
	for _, tc := range []struct {
		name string
		now  time.Time
		prev time.Time
	}{
		{"before", today.Add(-10 * time.Millisecond), yesterday},
		{"exact", today, today},
		{"after", today.Add(time.Hour), today},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := testkit.NewClock()
			clk.Set(tc.now)
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			var prev, scheduled time.Time
			job := scheduler.Job{
				Name: "test." + tc.name, Cron: "0 0 * * *", CronSecond: 30, Location: taipei(t),
				CatchUp: func(_, missed time.Time) bool {
					prev = missed
					return missed.Equal(today)
				},
				Run: func(_ context.Context, at time.Time) error {
					scheduled = at
					stop()
					return nil
				},
			}
			s, err := scheduler.New(pool, clk, quiet, nil, []scheduler.Job{job})
			require.NoError(t, err)
			require.NoError(t, s.Run(ctx))
			require.Equal(t, tc.prev, prev)
			require.Equal(t, today, scheduled)
			var status string
			require.NoError(t, pool.QueryRow(t.Context(),
				`SELECT status FROM platform.job_runs WHERE job = $1 AND scheduled_for = $2`, job.Name, today).Scan(&status))
			require.Equal(t, scheduler.StatusSucceeded, status)
		})
	}
}

func TestScheduler_RetriesFailedAndPartialFiringsUntilMaxRetries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status string
	}{
		{"failed", errors.New("boom"), scheduler.StatusFailed},
		{"partial", scheduler.Partial(errors.New("item 3")), scheduler.StatusPartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testkit.NewDB(t)
			var runs atomic.Int32
			job := scheduler.Job{
				Name: "test.daily", Cron: "0 0 * * *", Location: time.UTC,
				CatchUp: func(now, missed time.Time) bool { return now.Sub(missed) < 24*time.Hour },
				Run: func(context.Context, time.Time) error {
					runs.Add(1)
					return tc.err
				},
			}
			s, err := scheduler.New(pool, clock.System{}, quiet, nil, []scheduler.Job{job},
				scheduler.WithLockKey(time.Now().UnixNano()), scheduler.WithRetryInterval(50*time.Millisecond),
				scheduler.WithRetryCheckInterval(20*time.Millisecond))
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go func() { _ = s.Run(ctx) }()

			require.Eventually(t, func() bool { return runs.Load() == 1+scheduler.MaxRetries }, 5*time.Second, 10*time.Millisecond)
			time.Sleep(200 * time.Millisecond)
			require.EqualValues(t, 1+scheduler.MaxRetries, runs.Load(), "no attempt beyond MaxRetries")

			var status string
			var attempts int
			require.NoError(t, pool.QueryRow(context.Background(),
				`SELECT status, attempts FROM platform.job_runs WHERE job = 'test.daily'`).Scan(&status, &attempts))
			require.Equal(t, tc.status, status)
			require.Equal(t, 1+scheduler.MaxRetries, attempts)
		})
	}
}

func TestScheduler_TakesOverAbandonedRunningFiring(t *testing.T) {
	pool := testkit.NewDB(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO platform.job_runs (job, scheduled_for, started_at, status)
		VALUES ('test.daily', $1, now() - interval '1 hour', 'RUNNING')`, today)
	require.NoError(t, err)
	var runs atomic.Int32
	job := scheduler.Job{
		Name: "test.daily", Cron: "0 0 * * *", Location: time.UTC,
		CatchUp: func(now, missed time.Time) bool { return now.Sub(missed) < 24*time.Hour },
		Run:     func(context.Context, time.Time) error { runs.Add(1); return nil },
	}
	s, err := scheduler.New(pool, clock.System{}, quiet, nil, []scheduler.Job{job},
		scheduler.WithLockKey(time.Now().UnixNano()), scheduler.WithRetryInterval(50*time.Millisecond))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Run(ctx) }()

	require.Eventually(t, func() bool { return runs.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		var status string
		_ = pool.QueryRow(context.Background(), `SELECT status FROM platform.job_runs WHERE job = 'test.daily'`).Scan(&status)
		return status == scheduler.StatusSucceeded
	}, 2*time.Second, 10*time.Millisecond)
}

func TestScheduler_ContinuousJobRestartsAfterErrorAndStopsOnCancel(t *testing.T) {
	pool := testkit.NewDB(t)
	var starts atomic.Int32
	running := make(chan struct{}, 1)
	job := scheduler.Job{
		Name:       "platform.test-continuous",
		Continuous: true,
		Run: func(ctx context.Context, _ time.Time) error {
			n := starts.Add(1)
			if n == 1 {
				return errors.New("第一次意外失敗")
			}
			select {
			case running <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil
		},
	}
	s, err := scheduler.New(pool, clock.System{}, quiet, nil, []scheduler.Job{job},
		scheduler.WithLockKey(time.Now().UnixNano()), scheduler.WithRetryInterval(30*time.Millisecond))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	select {
	case <-running:
	case <-time.After(3 * time.Second):
		t.Fatal("常駐工作未在失敗後自動重啟")
	}
	require.GreaterOrEqual(t, starts.Load(), int32(2))

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("ctx 取消後 Scheduler.Run 未結束")
	}
}
