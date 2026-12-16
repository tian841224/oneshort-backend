// Package scheduler 在 worker 的 leader 上執行背景排程工作。
//
// 用途：定時要做的事（例如每天結算、清理過期資料）註冊成 Job，由這裡負責按時執行。
//
// 選 leader：用一條專用連線取得 PostgreSQL 的 advisory lock，搶到鎖的 worker 就是 leader，
// 只有 leader 會執行工作；其他 worker 待命，leader 掛掉時自動接手，不需要 Redis。
// cron 工作的每次觸發都記錄在 platform.job_runs；(job, scheduled_for) 主鍵可以防止
// 兩個 leader 同時執行同一次觸發、讓重啟後的 leader 補跑漏掉的觸發，
// 並負責重試 FAILED、PARTIAL 與被遺棄的 RUNNING 觸發。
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

// cron 觸發的重試規則。
const (
	// RetryInterval 是 leader 重試 FAILED 或 PARTIAL 觸發的間隔，
	// 也是 RUNNING 狀態多久沒動靜就視為被遺棄的時間。
	RetryInterval = 10 * time.Minute
	// MaxRetries 是一次觸發在第一次嘗試之後最多重試幾次。
	MaxRetries = 5
)

// 執行狀態，存進 platform.job_runs，也當作 job_runs_total 指標的標籤。
const (
	StatusSucceeded = "SUCCEEDED"
	StatusPartial   = "PARTIAL"
	StatusFailed    = "FAILED"
)

// ErrPartial 表示這次執行有部分項目失敗、其餘成功。用 Partial 包裝錯誤，
// 這次觸發就會被記成 PARTIAL 並重試。
var ErrPartial = errors.New("scheduler: 部分項目處理失敗")

// Partial 包裝部分失敗的原因。
func Partial(cause error) error { return fmt.Errorf("%w: %w", ErrPartial, cause) }

// Job 是一個排程工作。Every、Cron 與 Continuous 必須剛好設定其中一個。
type Job struct {
	// Name 格式是 "<模組>.<kebab-case>"。
	Name string
	// Every 表示每隔固定時間執行一次（成為 leader 後馬上執行第一次）。
	Every time.Duration
	// Cron 是標準 5 欄位的 cron 表示式，以 Location 時區計算。
	Cron string
	// CronSecond 是每個排定分鐘的觸發秒數（0 至 59），非 cron 工作必須為零。
	CronSecond int
	Location   *time.Location
	// CatchUp 決定漏掉的觸發（missed）現在是否還要補跑，也決定失敗的觸發要重試到什麼時候。
	// nil 表示永遠不補跑。
	CatchUp func(now, missed time.Time) bool
	// Continuous 表示常駐工作：成為 leader 後持續執行直到失去 leader 或 ctx 取消。
	Continuous bool
	// Run 是實際要做的事。同一個 scheduledFor 重複執行結果必須相同（冪等），
	// 要分小批處理（每批或每筆一個交易），並在 ctx 被取消時結束。
	// 只有部分項目失敗時回傳 Partial(err)。
	Run func(ctx context.Context, scheduledFor time.Time) error
}

// jobName 是合法的工作名稱格式。
var jobName = regexp.MustCompile(`^[a-z]+\.[a-z0-9]+(-[a-z0-9]+)*$`)

// cronParser 解析 5 欄位（分 時 日 月 星期）的 cron 表示式。
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// secondSchedule 將查詢起點和觸發時間反向平移，讓當分鐘尚未到達的秒數也能觸發。
type secondSchedule struct {
	schedule cron.Schedule
	offset   time.Duration
}

func (s secondSchedule) Next(t time.Time) time.Time {
	next := s.schedule.Next(t.Add(-s.offset))
	if next.IsZero() {
		return next
	}
	return next.Add(s.offset)
}

// validate 檢查工作設定是否正確；cron 工作會回傳解析後的排程。
func (j Job) validate() (cron.Schedule, error) {
	if !jobName.MatchString(j.Name) {
		return nil, fmt.Errorf("排程工作名稱 %q 必須符合 <模組>.<kebab-case> 格式", j.Name)
	}
	if j.Run == nil {
		return nil, fmt.Errorf("排程工作 %s: 必須設定 Run", j.Name)
	}
	if j.CronSecond < 0 || j.CronSecond > 59 || (j.CronSecond != 0 && j.Cron == "") {
		return nil, fmt.Errorf("排程工作 %s: CronSecond 限 cron 工作使用，範圍為 0 至 59", j.Name)
	}
	switch {
	case j.Continuous && j.Every == 0 && j.Cron == "":
		if j.Location != nil || j.CatchUp != nil {
			return nil, fmt.Errorf("排程工作 %s: 常駐工作不得設定 Location 或 CatchUp", j.Name)
		}
		return nil, nil
	case !j.Continuous && j.Every > 0 && j.Cron == "":
		return nil, nil
	case !j.Continuous && j.Every == 0 && j.Cron != "":
		if j.Location == nil {
			return nil, fmt.Errorf("排程工作 %s: cron 工作必須指定 Location（請使用 gamecalendar.Location）", j.Name)
		}
		s, err := cronParser.Parse(j.Cron)
		if err != nil {
			return nil, fmt.Errorf("排程工作 %s: %w", j.Name, err)
		}
		if j.CronSecond != 0 {
			return secondSchedule{schedule: s, offset: time.Duration(j.CronSecond) * time.Second}, nil
		}
		return s, nil
	default:
		return nil, fmt.Errorf("排程工作 %s: Every、Cron 與 Continuous 必須擇一設定", j.Name)
	}
}

// Scheduler 負責選出 leader，並在 leader 上執行註冊的工作。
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

// Option 用來調整 Scheduler（測試會用較短的間隔）。
type Option func(*Scheduler)

// WithRetryInterval 設定非 leader 多久嘗試搶一次 leader 鎖（預設 5 秒）。
func WithRetryInterval(d time.Duration) Option { return func(s *Scheduler) { s.retry = d } }

// WithRetryCheckInterval 設定失敗的 cron 觸發多久重試一次，以及 RUNNING 多久沒動靜視為被遺棄
// （預設 RetryInterval）。
func WithRetryCheckInterval(d time.Duration) Option { return func(s *Scheduler) { s.retryCheck = d } }

// WithLockKey 更換 advisory lock 的 key（測試用來隔開同時執行的排程器）。
func WithLockKey(k int64) Option { return func(s *Scheduler) { s.lockKey = k } }

// DefaultLockKey 是 worker leader 使用的 advisory lock key。
const DefaultLockKey int64 = 0x6f6e6573686f7274 // 字串 "oneshort" 的 ASCII 編碼

// New 驗證所有工作並建立 Scheduler。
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
			return nil, fmt.Errorf("scheduler: 排程工作名稱重複 %s", j.Name)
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

// IsLeader 回報這個程序目前是否持有 leader 鎖。
func (s *Scheduler) IsLeader() bool { return s.isLeader.Load() }

// setLeader 更新 leader 狀態與對應的監控指標。
func (s *Scheduler) setLeader(v bool) {
	s.isLeader.Store(v)
	if s.metrics != nil {
		s.metrics.SetLeader(v)
	}
}

// Run 會一直執行到 ctx 被取消，期間只要有機會就嘗試成為 leader。
func (s *Scheduler) Run(ctx context.Context) error {
	for {
		if err := s.lead(ctx); err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "排程器：嘗試成為 leader 失敗", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.retry):
		}
	}
}

// lead 嘗試成為 leader 一次；成為 leader 後持續執行工作，直到鎖的連線斷掉或 ctx 被取消。
func (s *Scheduler) lead(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("建立資料庫連線失敗: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer closeCancel()
		_ = conn.Close(closeCtx)
	}()

	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, s.lockKey).Scan(&got); err != nil {
		return fmt.Errorf("嘗試取得 leader 鎖失敗: %w", err)
	}
	if !got {
		return nil
	}
	s.setLeader(true)
	defer s.setLeader(false)
	s.logger.InfoContext(ctx, "排程器：成為 leader")

	jobCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, j := range s.jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runJob(jobCtx, j)
		}()
	}

	// 鎖的連線斷了就代表失去 leader 身分：停止所有工作。
	ticker := time.NewTicker(s.probe)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancel()
			wg.Wait()
			return nil
		case <-ticker.C:
			pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(pingCtx)
			pingCancel()
			if err != nil {
				cancel()
				wg.Wait()
				return fmt.Errorf("與 leader 連線中斷: %w", err)
			}
		}
	}
}

// runJob 執行一個工作：常駐工作交給 runContinuous、cron 工作交給 runCron，固定間隔工作在這裡迴圈執行。
func (s *Scheduler) runJob(ctx context.Context, j Job) {
	if j.Continuous {
		s.runContinuous(ctx, j)
		return
	}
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

// runContinuous 執行常駐工作直到 ctx 取消；若在 ctx 取消前意外結束或發生 panic，
// 記錄錯誤與失敗指標並在等待後重新啟動。
func (s *Scheduler) runContinuous(ctx context.Context, j Job) {
	for {
		if ctx.Err() != nil {
			return
		}
		startedAt := s.clock.Now()
		start := time.Now()
		err := safeRun(ctx, j, startedAt)
		elapsed := time.Since(start)
		if ctx.Err() != nil {
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				s.logger.ErrorContext(ctx, "排程器：常駐工作在停止時發生錯誤",
					slog.String("job", j.Name),
					slog.Int64("duration_ms", elapsed.Milliseconds()),
					slog.Any("error", err),
				)
			}
			return
		}
		if err != nil {
			s.logger.ErrorContext(ctx, "排程器：常駐工作異常結束，稍後重啟",
				slog.String("job", j.Name),
				slog.Int64("duration_ms", elapsed.Milliseconds()),
				slog.Any("error", err),
			)
			if s.metrics != nil {
				s.metrics.ObserveJob(j.Name, StatusFailed, elapsed)
			}
		} else {
			s.logger.WarnContext(ctx, "排程器：常駐工作提前返回，稍後重啟",
				slog.String("job", j.Name),
				slog.Int64("duration_ms", elapsed.Milliseconds()),
			)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.retry):
		}
	}
}

// runCron 依 cron 排程執行工作，並定期檢查是否有要補跑或重試的觸發。
func (s *Scheduler) runCron(ctx context.Context, j Job, cs cron.Schedule) {
	// 剛成為 leader 時，以及之後每隔 retryCheck，如果最近一次觸發漏跑、失敗或被遺棄，
	// 且 CatchUp 仍允許，就執行它。實際能不能跑由 claim 決定。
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

// catchUp 補跑最近一次觸發（若 CatchUp 允許）。
func (s *Scheduler) catchUp(ctx context.Context, j Job, cs cron.Schedule) {
	if j.CatchUp == nil {
		return
	}
	now := s.clock.Now()
	if prev, ok := PrevFire(cs, j.Location, now); ok && j.CatchUp(now, prev) {
		s.execute(ctx, j, prev, true)
	}
}

// execute 執行工作一次並記錄 log 與指標；record 為 true 時（cron 工作）會先搶執行權並寫入 job_runs。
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
			s.logger.ErrorContext(ctx, "排程器：搶執行權失敗", slog.String("job", j.Name), slog.Any("error", err))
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
		s.logger.ErrorContext(ctx, "排程器：工作執行失敗", append(attrs, slog.Any("error", err))...)
	} else {
		s.logger.DebugContext(ctx, "排程器：工作執行完成", attrs...)
	}
	if s.metrics != nil {
		s.metrics.ObserveJob(j.Name, status, elapsed)
	}
	if record {
		finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		ferr := s.finish(finCtx, j.Name, scheduledFor, attempt, status, err)
		finCancel()
		if ferr != nil {
			s.logger.ErrorContext(ctx, "排程器：記錄執行結果失敗", slog.String("job", j.Name), slog.Any("error", ferr))
		}
	}
}

// safeRun 執行工作並把 panic 轉成錯誤，避免整個 worker 當掉。
func safeRun(ctx context.Context, j Job, scheduledFor time.Time) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("執行時發生 panic: %v", v)
		}
	}()
	return j.Run(ctx, scheduledFor)
}

// claim 記錄一次嘗試開始；不該執行時（已成功、正在執行或重試次數用完）回傳 false。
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

// finish 把這次嘗試的結果寫進 job_runs。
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

// NextFire 回傳 t 之後（不含 t）的第一次觸發時間，以 UTC 表示。
func NextFire(cs cron.Schedule, loc *time.Location, t time.Time) time.Time {
	return cs.Next(t.In(loc)).UTC()
}

// PrevFire 回傳 32 天內、t 當下或之前的最近一次觸發時間。
func PrevFire(cs cron.Schedule, loc *time.Location, t time.Time) (time.Time, bool) {
	cur := t.Add(-32 * 24 * time.Hour)
	var prev time.Time
	found := false
	for {
		next := NextFire(cs, loc, cur)
		if next.IsZero() || next.After(t) {
			return prev, found
		}
		prev, found, cur = next, true, next
	}
}

// ParseCron 公開 cron 解析器，讓單元測試可以驗證工作的 cron 表示式。
func ParseCron(expr string) (cron.Schedule, error) {
	s, err := cronParser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("scheduler: 解析 cron 表示式失敗: %w", err)
	}
	return s, nil
}
