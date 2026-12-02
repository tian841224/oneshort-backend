// Package scheduler runs background jobs on the worker leader (docs/framework/06 §4).
//
// Leader election uses a PostgreSQL session advisory lock on a dedicated connection, so
// several worker processes can run as hot standbys without Redis. Cron firings are
// recorded in platform.job_runs; the (job, scheduled_for) key keeps two leaders from
// running the same firing at once, lets a restarted leader catch up on a missed firing,
// and drives the retry of FAILED, PARTIAL and abandoned RUNNING firings.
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

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler/sqlcgen"
)

// Retry policy of cron firings (docs/framework/06 §4.2).
const (
	// RetryInterval is how often a leader retries a FAILED or PARTIAL firing, and how
	// long a RUNNING firing may stay untouched before it counts as abandoned.
	RetryInterval = 10 * time.Minute
	// MaxRetries is how many times one firing is retried after its first attempt.
	MaxRetries = 5
)

// Run statuses stored in platform.job_runs and used as the job_runs_total label.
const (
	StatusSucceeded = "SUCCEEDED"
	StatusPartial   = "PARTIAL"
	StatusFailed    = "FAILED"
)

// ErrPartial marks a run in which some items failed and the rest succeeded. Wrap it
// with Partial so the firing is recorded as PARTIAL and retried.
var ErrPartial = errors.New("scheduler: some items failed")

// Partial wraps the cause of a partially failed run.
func Partial(cause error) error { return fmt.Errorf("%w: %w", ErrPartial, cause) }

// Job is one scheduled job. Exactly one of Every and Cron must be set.
type Job struct {
	// Name is "<module>.<kebab-case>" and must be listed in docs/framework/06 §4.3.
	Name string
	// Every runs the job at a fixed interval (first run right after becoming leader).
	Every time.Duration
	// Cron is a standard 5-field expression evaluated in Location.
	Cron     string
	Location *time.Location
	// CatchUp decides whether a missed firing (missed) should still run now; it also
	// bounds how long a failed firing keeps being retried. nil = never.
	CatchUp func(now, missed time.Time) bool
	// Run does the work. It must be idempotent for the same scheduledFor, process work in
	// small batches (one transaction per batch or item) and return when ctx is cancelled.
	// Return Partial(err) when only some items failed.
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
			return nil, fmt.Errorf("job %s: cron jobs need a Location (use gamecalendar.Location)", j.Name)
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

	lockKey    int64
	retry      time.Duration
	probe      time.Duration
	retryCheck time.Duration
	isLeader   atomic.Bool
}

// Option tunes a Scheduler (tests use shorter intervals).
type Option func(*Scheduler)

// WithRetryInterval sets how often a follower retries the leader lock (default 5 s).
func WithRetryInterval(d time.Duration) Option { return func(s *Scheduler) { s.retry = d } }

// WithRetryCheckInterval sets how often failed cron firings are retried and after how
// long a RUNNING firing counts as abandoned (default RetryInterval).
func WithRetryCheckInterval(d time.Duration) Option { return func(s *Scheduler) { s.retryCheck = d } }

// WithLockKey changes the advisory lock key (tests isolate parallel schedulers).
func WithLockKey(k int64) Option { return func(s *Scheduler) { s.lockKey = k } }

// DefaultLockKey is the advisory lock key of the worker leader.
const DefaultLockKey int64 = 0x6f6e6573686f7274 // "oneshort"

// New validates the jobs and builds a Scheduler.
func New(pool *pgxpool.Pool, clk clock.Clock, logger *slog.Logger, metrics *observability.Metrics, jobs []Job, opts ...Option) (*Scheduler, error) {
	s := &Scheduler{
		pool: pool, clock: clk, logger: logger, metrics: metrics, jobs: jobs,
		sched: map[string]cron.Schedule{}, lockKey: DefaultLockKey,
		retry: 5 * time.Second, probe: 5 * time.Second, retryCheck: RetryInterval,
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

func (s *Scheduler) setLeader(v bool) {
	s.isLeader.Store(v)
	if s.metrics != nil {
		s.metrics.SetLeader(v)
	}
}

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
	s.setLeader(true)
	defer s.setLeader(false)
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
	// On becoming leader, and then every retryCheck, the latest firing is run if it was
	// missed, failed or abandoned and CatchUp still allows it. claim decides which.
	s.catchUp(ctx, j, cs)
	retry := time.NewTicker(s.retryCheck)
	defer retry.Stop()
	for {
		next := NextFire(cs, j.Location, s.clock.Now())
		timer := time.NewTimer(next.Sub(s.clock.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-retry.C:
			timer.Stop()
			s.catchUp(ctx, j, cs)
		case <-timer.C:
			s.execute(ctx, j, next, true)
		}
	}
}

func (s *Scheduler) catchUp(ctx context.Context, j Job, cs cron.Schedule) {
	if j.CatchUp == nil {
		return
	}
	now := s.clock.Now()
	if prev, ok := PrevFire(cs, j.Location, now); ok && j.CatchUp(now, prev) {
		s.execute(ctx, j, prev, true)
	}
}

func (s *Scheduler) execute(ctx context.Context, j Job, scheduledFor time.Time, record bool) {
	if ctx.Err() != nil {
		return
	}
	var attempt int32
	if record {
		var claimed bool
		var err error
		attempt, claimed, err = s.claim(ctx, j.Name, scheduledFor)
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
	status := StatusSucceeded
	switch {
	case errors.Is(err, ErrPartial):
		status = StatusPartial
	case err != nil:
		status = StatusFailed
	}
	attrs := []any{
		slog.String("job", j.Name), slog.Time("scheduled_for", scheduledFor),
		slog.Int64("duration_ms", elapsed.Milliseconds()), slog.String("status", status),
	}
	if record {
		attrs = append(attrs, slog.Int("attempt", int(attempt)))
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "scheduler: job failed", append(attrs, slog.Any("error", err))...)
	} else {
		s.logger.DebugContext(ctx, "scheduler: job finished", attrs...)
	}
	if s.metrics != nil {
		s.metrics.ObserveJob(j.Name, status, elapsed)
	}
	if record {
		if ferr := s.finish(context.WithoutCancel(ctx), j.Name, scheduledFor, attempt, status, err); ferr != nil {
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

// claim records the start of an attempt; it reports false when the firing must not run
// (already succeeded, still running, or out of retries).
func (s *Scheduler) claim(ctx context.Context, job string, scheduledFor time.Time) (int32, bool, error) {
	now := s.clock.Now()
	attempt, err := sqlcgen.New(s.pool).ClaimJobRun(ctx, sqlcgen.ClaimJobRunParams{
		Job:          job,
		ScheduledFor: scheduledFor,
		StartedAt:    now,
		MaxAttempts:  1 + MaxRetries,
		StaleBefore:  now.Add(-s.retryCheck),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return attempt, true, nil
}

func (s *Scheduler) finish(ctx context.Context, job string, scheduledFor time.Time, attempt int32, status string, runErr error) error {
	var msg *string
	if runErr != nil {
		m := runErr.Error()
		msg = &m
	}
	return sqlcgen.New(s.pool).FinishJobRun(ctx, sqlcgen.FinishJobRunParams{
		FinishedAt:   s.clock.Now(),
		Status:       status,
		Error:        msg,
		Job:          job,
		ScheduledFor: scheduledFor,
		Attempts:     attempt,
	})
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
