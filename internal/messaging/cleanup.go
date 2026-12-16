// 用途：分批清除過期的通知與聊天訊息。

package messaging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	// NotificationRetention 是個人通知保留的期限（建立後 7 天）。
	NotificationRetention       = 7 * 24 * time.Hour
	retentionBatchSize    int32 = 500
)

// PurgeExpiredNotifications 分批刪除建立時間超過 7 天的通知，回傳實際刪除總筆數。
// 部分批次成功後若遇到錯誤，回傳 scheduler.Partial 以便追蹤與重試。
func (m *Module) PurgeExpiredNotifications(ctx context.Context) (int64, error) {
	cutoff := m.clock.Now().UTC().Add(-NotificationRetention)
	var total int64

	for {
		if err := ctx.Err(); err != nil {
			return total, wrapPartialCleanupErr(total, err)
		}
		var deleted int64
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			deleted = 0
			n, err := sqlcgen.New(tx).DeleteExpiredNotificationsBatch(ctx, sqlcgen.DeleteExpiredNotificationsBatchParams{
				Cutoff:     cutoff,
				BatchLimit: retentionBatchSize,
			})
			if err != nil {
				return fmt.Errorf("messaging.PurgeExpiredNotifications: 刪除過期通知失敗: %w", err)
			}
			deleted = n
			return nil
		})
		if err != nil {
			return total, wrapPartialCleanupErr(total, err)
		}
		total += deleted
		if deleted < int64(retentionBatchSize) {
			break
		}
	}

	if total > 0 {
		m.logger.InfoContext(ctx, "過期個人通知清除完成", slog.Int64("deleted_count", total))
	}
	return total, nil
}

func wrapPartialCleanupErr(total int64, err error) error {
	if err == nil {
		return nil
	}
	if total > 0 && !errors.Is(err, scheduler.ErrPartial) {
		return scheduler.Partial(err)
	}
	return err
}

func (m *Module) purgeExpiredMessages(ctx context.Context) error {
	now := m.clock.Now().UTC()
	var total int64
	for _, channel := range []string{channelLobby, channelParty, channelGuild, channelDirect} {
		cutoff := now.Add(-textRetention)
		if channel == channelDirect {
			cutoff = now.Add(-directRetention)
		}
		if channel == channelGuild {
			cutoff = now.Add(-guildChatRetention)
		}
		for {
			var deleted int64
			err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
				n, err := sqlcgen.New(tx).DeleteExpiredChatMessagesBatch(ctx, sqlcgen.DeleteExpiredChatMessagesBatchParams{
					ChannelType: channel, Cutoff: cutoff, BatchLimit: retentionBatchSize,
				})
				if err != nil {
					return fmt.Errorf("刪除過期聊天訊息: %w", err)
				}
				deleted = n
				return nil
			})
			if err != nil {
				return wrapPartialCleanupErr(total, err)
			}
			total += deleted
			if deleted < int64(retentionBatchSize) {
				break
			}
		}
	}
	return nil
}
