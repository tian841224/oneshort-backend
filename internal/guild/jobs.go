// 用途：在每週配對時點分批找出尚未處理的公會。每個公會各自提交，失敗時由排程器重試。

package guild

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Jobs 提供公會每週四早上八點的自動配對工作，以及每日清除過期配對紀錄的工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{{
		Name:     "guild.weekly-match",
		Cron:     "0 8 * * 4",
		Location: gamecalendar.Location,
		CatchUp:  weeklyMatchDue,
		Run:      m.runWeeklyMatch,
	}, {
		Name:     "guild.match-run-retention",
		Cron:     "0 5 * * *",
		Location: gamecalendar.Location,
		CatchUp:  func(now, missed time.Time) bool { return now.Sub(missed) <= 24*time.Hour },
		Run:      func(ctx context.Context, _ time.Time) error { return m.purgeExpiredMatchRuns(ctx) },
	}}
}

// 只補跑原排程對應的週期，避免跨週後誤建下一批隊伍。
func weeklyMatchDue(now, scheduledFor time.Time) bool {
	return !now.Before(scheduledFor) && now.Before(gamecalendar.NextCycle(scheduledFor).Start)
}

func (m *Module) runWeeklyMatch(ctx context.Context, scheduledFor time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !weeklyMatchDue(m.clock.Now(), scheduledFor) {
		return nil
	}
	cycle := gamecalendar.NextCycle(scheduledFor)
	params := sqlcgen.ListGuildsForWeeklyMatchParams{
		ScheduledFor: scheduledFor, CycleStart: cycle.Start, BatchSize: 100,
	}
	q := sqlcgen.New(m.pool)
	var succeeded, failed int
	var firstErr error
	for {
		ids, err := q.ListGuildsForWeeklyMatch(ctx, params)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return weeklyMatchFailure(succeeded, fmt.Errorf("guild: 查詢每週配對公會失敗: %w", err))
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !m.clock.Now().Before(cycle.Start) {
				return weeklyMatchFailure(succeeded, errors.New("guild: 目標週期開始時仍有公會未完成配對"))
			}
			if err := m.runScheduledMatch(ctx, id, cycle); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failed++
				m.logger.ErrorContext(ctx, "公會每週配對失敗", "guild_id", id, "scheduled_for", scheduledFor, "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			succeeded++
		}
		if len(ids) < int(params.BatchSize) {
			break
		}
		// 失敗的公會留給下一次重試，這次掃描仍須繼續往後翻頁。
		params.AfterID = ids[len(ids)-1]
	}
	if firstErr != nil {
		return weeklyMatchFailure(succeeded, fmt.Errorf("guild: 每週配對成功 %d 個公會，失敗 %d 個: %w", succeeded, failed, firstErr))
	}
	return nil
}

func weeklyMatchFailure(succeeded int, cause error) error {
	if succeeded > 0 {
		return scheduler.Partial(cause)
	}
	return cause
}
