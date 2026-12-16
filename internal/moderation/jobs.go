// 用途：即使機器人已停用，仍分批清理超過七天的 Telegram 更新編號。

package moderation

import (
	"context"
	"fmt"
	"time"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

// Jobs 回傳管理模組的排程工作。
func (m *Module) Jobs() []scheduler.Job {
	return []scheduler.Job{{
		Name:     "moderation.telegram-update-retention",
		Cron:     "30 4 * * *",
		Location: gamecalendar.Location,
		CatchUp:  func(now, missed time.Time) bool { return now.Sub(missed) <= 24*time.Hour },
		Run:      m.purgeTelegramUpdates,
	}}
}

func (m *Module) purgeTelegramUpdates(ctx context.Context, _ time.Time) error {
	params := sqlcgen.DeleteExpiredTelegramUpdatesParams{
		Cutoff: m.clock.Now().UTC().Add(-7 * 24 * time.Hour), BatchSize: 500,
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var count int64
		if err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			var err error
			count, err = sqlcgen.New(tx).DeleteExpiredTelegramUpdates(ctx, params)
			return err
		}); err != nil {
			return fmt.Errorf("moderation: 清除 Telegram 過期更新編號失敗: %w", err)
		}
		if count < int64(params.BatchSize) {
			return nil
		}
	}
}
