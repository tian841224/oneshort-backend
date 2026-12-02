// Package scheduler runs background jobs on the worker leader (docs/framework/06 §4).
//
// Leader election uses a PostgreSQL session advisory lock on a dedicated connection, so
// several worker processes can run as hot standbys without Redis. Cron firings are
// recorded in platform.job_runs; the (job, scheduled_for) key makes each firing run at
// most once and lets a restarted leader catch up on a missed firing.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"

	"github.com/tian841224/oneshort-server/internal/platform/clock"
	"github.com/tian841224/oneshort-server/internal/platform/observability"
)

// Job is one scheduled job. Exactly one of Every and Cron must be set.
type Job struct {
	// Name is "<module>.<kebab-case>" and must be listed in docs/framework/06 §4.3.
	Name string
	// Every runs the job at a fixed interval (first run right after becoming leader).
	Every time.Duration
	// Cron is a standard 5-field expression evaluated in Location.
	Cron     string
	Location *time.Location
	// CatchUp decides whether a missed firing (missed) should run now. nil = never.
	CatchUp func(now, missed time.Time) bool
	// Run does the work. It must be idempotent for the same scheduledFor, process work in
	// small batches (one transaction per batch or item) and return when ctx is cancelled.
	Run func(ctx context.Context, scheduledFor time.Time) error
}

var jobName = regexp.MustCompile(`^[a-z]+\.[a-z0-9]+(-[a-z0-9]+)*$`)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func (j Job) validate() (cron.Schedule, error) {
	if !jobName.MatchString(j.Name) {
		return nil, fmt.Errorf("job name %q must be <module>.<kebab-case>", j.Name)
	}
	if j.Run == nil {
		return nil, fmt.Errorf("job %s: Run is required", j.Name)
	}
	switch {
	case j.Every > 0 && j.Cron == "":
		return nil, nil
	case j.Every == 0 && j.Cron != "":
		if j.Location == nil {
			return nil, fmt.Errorf("job %s: cron jobs need a Location (use GAME_TIMEZONE)", j.Name)
		}
		s, err := cronParser.Parse(j.Cron)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", j.Name, err)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("job %s: set exactly one of Every and Cron", j.Name)
	}
}

// Scheduler elects a leader and runs the registered jobs on it.
type Scheduler struct {
	pool    *pgxpool.Pool
	clock   clock.Clock
	logger  *slog.Logger
	metrics *observability.Metrics
	jobs    []Job
	sched   map[string]cron.Schedule

	lockKey  int64
	retry    time.Duration
	probe    time.Duration
	isLeader atomic.Bool
}

// Option tunes a Scheduler (tests use shorter intervals).
type Option func(*Scheduler)

// WithRetryInterval sets how often a follower retries the leader lock (default 5 s).
func WithRetryInterval(d time.Duration) Option { return func(s *Scheduler) { s.retry = d } }

// WithLockKey changes the advisory lock key (tests isolate parallel schedulers).
func WithLockKey(k int64) Option { return func(s *Scheduler) { s.lockKey = k } }

// DefaultLockKey is the advisory lock key of the worker leader.
const DefaultLockKey int64 = 0x6f6e6573686f7274 // "oneshort"

// New validates the jobs and builds a Scheduler.
func New(pool *pgxpool.Pool, clk clock.Clock, logger *slog.Logger, metrics *observability.Metrics, jobs []Job, opts ...Option) (*Scheduler, error) {
	s := &Scheduler{
		pool: pool, clock: clk, logger: logger, metrics: metrics, jobs: jobs,
		sched: map[string]cron.Schedule{}, lockKey: DefaultLockKey,
		retry: 5 * time.Second, probe: 5 * time.Second,
	}
	for _, o := range opts {
		o(s)
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		if seen[j.Name] {
			return nil, fmt.Errorf("scheduler: duplicate job %s", j.Name)
		}
		seen[j.Name] = true
		cs, err := j.validate()
		if err != nil {
			return nil, fmt.Errorf("scheduler: %w", err)
		}
		if cs != nil {
			s.sched[j.Name] = cs
		}
	}
	return s, nil
}

// IsLeader reports whether this process currently holds the leader lock.
func (s *Scheduler) IsLeader() bool { return s.isLeader.Load() }

// Run blocks until ctx is cancelled, acquiring leadership whenever possible.
func (s *Scheduler) Run(ctx context.Context) error {
	for {
		if err := s.lead(ctx); err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "scheduler: leadership attempt failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.retry):
		}
	}
}

// lead tries to become leader once; while leader it runs jobs until the lock connection
// fails or ctx is cancelled.
func (s *Scheduler) lead(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, s.lockKey).Scan(&got); err != nil {
		return fmt.Errorf("try lock: %w", err)
	}
	if !got {
		return nil
	}
	s.isLeader.Store(true)
	defer s.isLeader.Store(false)
	s.logger.InfoContext(ctx, "scheduler: became leader")

	jobCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, j := range s.jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runJob(jobCtx, j)
		}()
	}

	// Losing the lock connection means losing leadership: stop every job.
	ticker := time.NewTicker(s.probe)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancel()
			wg.Wait()
			return nil
		case <-ticker.C:
			if err := conn.Ping(ctx); err != nil {
				cancel()
				wg.Wait()
				return fmt.Errorf("lost leader connection: %w", err)
			}
		}
	}
}

func (s *Scheduler) runJob(ctx context.Context, j Job) {
	if cs, ok := s.sched[j.Name]; ok {
		s.runCron(ctx, j, cs)
		return
	}
	for {
		s.execute(ctx, j, s.clock.Now(), false)
		select {
		case <-ctx.Done():
			return
		case <-time.After(j.Every):
		}
	}
}

func (s *Scheduler) runCron(ctx context.Context, j Job, cs cron.Schedule) {
	now := s.clock.Now()
	if j.CatchUp != nil {
		if prev, ok := PrevFire(cs, j.Location, now); ok && j.CatchUp(now, prev) {
			s.execute(ctx, j, prev, true)
		}
	}
	for {
		next := NextFire(cs, j.Location, s.clock.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		s.execute(ctx, j, next, true)
	}
}

func (s *Scheduler) execute(ctx context.Context, j Job, scheduledFor time.Time, record bool) {
	if ctx.Err() != nil {
		return
	}
	if record {
		claimed, err := s.claim(ctx, j.Name, scheduledFor)
		if err != nil {
			s.logger.ErrorContext(ctx, "scheduler: claim failed", slog.String("job", j.Name), slog.Any("error", err))
			return
		}
		if !claimed {
			return
		}
	}
	start := time.Now()
	err := safeRun(ctx, j, scheduledFor)
	elapsed := time.Since(start)
	status := "SUCCEEDED"
	if err != nil {
		status = "FAILED"
		s.logger.ErrorContext(ctx, "scheduler: job failed", slog.String("job", j.Name),
			slog.Time("scheduled_for", scheduledFor), slog.Int64("duration_ms", elapsed.Milliseconds()), slog.Any("error", err))
	} else {
		s.logger.DebugContext(ctx, "scheduler: job finished", slog.String("job", j.Name),
			slog.Time("scheduled_for", scheduledFor), slog.Int64("duration_ms", elapsed.Milliseconds()))
	}
	if s.metrics != nil {
		s.metrics.JobRuns.WithLabelValues(j.Name, status).Inc()
		s.metrics.JobDuration.WithLabelValues(j.Name).Observe(elapsed.Seconds())
	}
	if record {
		if ferr := s.finish(context.WithoutCancel(ctx), j.Name, scheduledFor, status, err); ferr != nil {
			s.logger.ErrorContext(ctx, "scheduler: record result failed", slog.String("job", j.Name), slog.Any("error", ferr))
		}
	}
}

func safeRun(ctx context.Context, j Job, scheduledFor time.Time) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return j.Run(ctx, scheduledFor)
}

func (s *Scheduler) claim(ctx context.Context, job string, scheduledFor time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO platform.job_runs (job, scheduled_for, started_at, status)
		VALUES ($1, $2, $3, 'RUNNING')
		ON CONFLICT (job, scheduled_for) DO NOTHING`, job, scheduledFor, s.clock.Now())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Scheduler) finish(ctx context.Context, job string, scheduledFor time.Time, status string, runErr error) error {
	var msg *string
	if runErr != nil {
		m := runErr.Error()
		msg = &m
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE platform.job_runs SET finished_at = $3, status = $4, error = $5
		WHERE job = $1 AND scheduled_for = $2`, job, scheduledFor, s.clock.Now(), status, msg)
	return err
}

// NextFire returns the first firing strictly after t, in UTC.
func NextFire(cs cron.Schedule, loc *time.Location, t time.Time) time.Time {
	return cs.Next(t.In(loc)).UTC()
}

// PrevFire returns the latest firing at or before t within the last 32 days.
func PrevFire(cs cron.Schedule, loc *time.Location, t time.Time) (time.Time, bool) {
	cur := t.Add(-32 * 24 * time.Hour)
	var prev time.Time
	found := false
	for {
		next := NextFire(cs, loc, cur)
		if next.After(t) {
			return prev, found
		}
		prev, found, cur = next, true, next
	}
}

// ParseCron exposes the parser so jobs can be validated in unit tests.
func ParseCron(expr string) (cron.Schedule, error) {
	s, err := cronParser.Parse(expr)
	if err != nil {
		return nil, errors.New("scheduler: " + err.Error())
	}
	return s, nil
}
