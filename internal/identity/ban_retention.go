// 用途：每日清除結束超過保留期限的封禁紀錄；永久封禁與仍有效的封禁不受影響。

package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	banRetention     = 7 * 24 * time.Hour
	banRetentionSize = 500
)

// purgeExpiredBans 分批刪除解除或到期已超過保留期限的封禁，每批一個交易。
func (m *Module) purgeExpiredBans(ctx context.Context) error {
	cutoff := m.clock.Now().UTC().Add(-banRetention)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var deleted int64
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			deleted = 0
			n, err := sqlcgen.New(tx).DeleteExpiredBans(ctx, sqlcgen.DeleteExpiredBansParams{Cutoff: cutoff, BatchSize: banRetentionSize})
			if err != nil {
				return fmt.Errorf("identity: 清除過期封禁紀錄失敗: %w", err)
			}
			deleted = n
			return nil
		})
		if err != nil {
			if total > 0 {
				return scheduler.Partial(err)
			}
			return err
		}
		total += deleted
		if deleted < banRetentionSize {
			if total > 0 {
				m.logger.InfoContext(ctx, "過期封禁紀錄清除完成", "deleted_count", total)
			}
			return nil
		}
	}
}
