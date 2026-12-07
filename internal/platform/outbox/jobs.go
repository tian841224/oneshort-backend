// 用途：outbox 排程工作定義：常駐派送工作（platform.outbox-dispatch）與每日保留清除工作（platform.outbox-retention）。

package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	// JobDispatch 是 outbox 常駐派送工作名稱。
	JobDispatch = "platform.outbox-dispatch"
	// JobRetention 是 outbox 每日保留清除工作名稱。
	JobRetention = "platform.outbox-retention"

	retentionCron    = "15 4 * * *"
	retentionCatchUp = 24 * time.Hour
)

// PurgeExpired 分批刪除超過保留期（3 天）且已發布或已失敗的事件。
// 回傳本次刪除的總筆數。
func (d *Dispatcher) PurgeExpired(ctx context.Context) (int64, error) {
	cutoff := d.clock.Now().UTC().Add(-RetentionPeriod)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		var deleted int64
		if err := d.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			n, err := sqlcgen.New(tx).DeleteExpiredOutboxEvents(ctx, sqlcgen.DeleteExpiredOutboxEventsParams{
				Cutoff:    cutoff,
				BatchSize: retentionBatchSize,
			})
			if err != nil {
				return fmt.Errorf("outbox: 清除過期事件失敗: %w", err)
			}
			deleted = n
			return nil
		}); err != nil {
			return total, err
		}
		total += deleted
		if deleted < int64(retentionBatchSize) {
			break
		}
	}
	if total > 0 {
		d.logger.InfoContext(ctx, "outbox：完成過期事件清除", slog.Int64("deleted", total))
	}
	return total, nil
}

// Jobs 回傳 outbox 需要註冊到排程器的工作清單（派送與保留清除）。
func (d *Dispatcher) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:       JobDispatch,
			Continuous: true,
			Run: func(ctx context.Context, _ time.Time) error {
				return d.Run(ctx)
			},
		},
		{
			Name:     JobRetention,
			Cron:     retentionCron,
			Location: gamecalendar.Location,
			CatchUp: func(now, missed time.Time) bool {
				return now.Sub(missed) <= retentionCatchUp
			},
			Run: func(ctx context.Context, _ time.Time) error {
				_, err := d.PurgeExpired(ctx)
				return err
			},
		},
	}
}
