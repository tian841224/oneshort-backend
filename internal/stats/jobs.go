// 用途：宣告 stats 模組的排程工作，由組裝根註冊到排程器並在 worker leader 上定時執行。

package stats

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/stats/sqlcgen"
)

// Jobs 回傳 stats 模組要註冊到排程器的所有工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{
			Name:  "stats.online-broadcast",
			Every: onlineBroadcastInterval,
			Run: func(ctx context.Context, _ time.Time) error {
				if err := m.BroadcastOnlineCount(ctx); err != nil {
					return err
				}
				return m.broadcastOnlineCharacters(ctx)
			},
		},
		{
			Name:       "stats.daily-snapshot",
			Cron:       "0 0 * * *",
			CronSecond: 30,
			Location:   gamecalendar.Location,
			CatchUp:    dailySnapshotDue,
			Run:        m.runDailySnapshot,
		},
	}
}

func dailySnapshotDue(now, scheduledFor time.Time) bool {
	return !now.Before(scheduledFor) && gamecalendar.DayStart(now).Equal(gamecalendar.DayStart(scheduledFor))
}

func (m *Module) runDailySnapshot(ctx context.Context, scheduledFor time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !dailySnapshotDue(m.clock.Now(), scheduledFor) {
		return nil
	}
	if m.pool == nil || m.tx == nil {
		return errors.New("stats: 未設定每日統計資料庫")
	}
	previous := gamecalendar.DayStartOffset(scheduledFor, -1)
	day := pgtype.Date{Time: previous.In(gamecalendar.Location), Valid: true}
	// 寫入已成功但排程記錄尚未完成時，補跑不再依賴 Redis。
	saved, err := sqlcgen.New(m.pool).HasDailyStats(ctx, day)
	if err != nil {
		return fmt.Errorf("stats: 查詢每日快照失敗: %w", err)
	}
	if saved {
		return nil
	}
	peak, found, err := m.readDaily(ctx, previous)
	if err != nil || !found {
		return err
	}
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return sqlcgen.New(tx).SaveDailyStats(ctx, sqlcgen.SaveDailyStatsParams{
			Day: day, PeakOnline: peak.Online, PeakAt: peak.At,
		})
	})
}
