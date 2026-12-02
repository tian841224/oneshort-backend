//go:build integration

package scheduler_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/platform/clock"
	"github.com/tian841224/oneshort-server/internal/platform/scheduler"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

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

	// A second leader for the same firing must not run it again (job_runs key).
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
