// 用途：排程執行紀錄（platform.job_runs）的清理工作 platform.job-runs-retention。
// 只有 cron 工作會寫入 job_runs，因此由排程套件自己負責清除。

package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler/sqlcgen"
)

const (
	// JobRunsRetention 是 job_runs 清理工作的名稱。
	JobRunsRetention = "platform.job-runs-retention"
	// 最長的補跑期限不到七天，清除已結束的紀錄不會讓已處理的觸發重跑。
	jobRunsRetention = 7 * 24 * time.Hour
	jobRunsBatchSize = 500
	// 與一般交易相同，每批最多 5 秒。
	jobRunsBatchTimeout = 5 * time.Second
)

// RetentionJobs 回傳排程器自己的維護工作，由組裝根與各模組的工作一併註冊。
func RetentionJobs(pool *pgxpool.Pool, clk clock.Clock, logger *slog.Logger) []Job {
	return []Job{{
		Name:     JobRunsRetention,
		Cron:     "30 5 * * *",
		Location: gamecalendar.Location,
		CatchUp:  func(now, missed time.Time) bool { return now.Sub(missed) <= 24*time.Hour },
		Run: func(ctx context.Context, _ time.Time) error {
			return purgeJobRuns(ctx, pool, clk, logger)
		},
	}}
}

// purgeJobRuns 分批刪除已結束且超過保留期限的紀錄，每批一條語句（單一交易）。
func purgeJobRuns(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, logger *slog.Logger) error {
	cutoff := clk.Now().UTC().Add(-jobRunsRetention)
	q := sqlcgen.New(pool)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batchCtx, cancel := context.WithTimeout(ctx, jobRunsBatchTimeout)
		n, err := q.DeleteFinishedJobRuns(batchCtx, sqlcgen.DeleteFinishedJobRunsParams{Cutoff: cutoff, BatchSize: jobRunsBatchSize})
		cancel()
		if err != nil {
			err = fmt.Errorf("scheduler: 清除過期排程紀錄失敗: %w", err)
			if total > 0 {
				return Partial(err)
			}
			return err
		}
		total += n
		if n < jobRunsBatchSize {
			if total > 0 && logger != nil {
				logger.InfoContext(ctx, "排程紀錄清除完成", slog.Int64("deleted_count", total))
			}
			return nil
		}
	}
}
