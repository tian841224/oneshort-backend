// 用途：隊伍刪除前移除配對對照，並每日清除沒有任何隊伍指向且超過保留期限的配對紀錄。

package guild

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	// matchRunRetention 是配對紀錄的保留期限：已生成者看最後一支隊伍的關團時間（由隊伍清理決定），
	// 草案與取消者看所屬週期的結束時間。
	matchRunRetention = 7 * 24 * time.Hour
	matchRunBatchSize = 500
)

// RemoveMatchRunPartyLinks 在隊伍整隊刪除前移除它們的配對對照；呼叫端須已鎖住這些隊伍並沿用同一個交易。
func (m *Module) RemoveMatchRunPartyLinks(ctx context.Context, tx db.Tx, partyIDs []uuid.UUID) error {
	if len(partyIDs) == 0 {
		return nil
	}
	if err := sqlcgen.New(tx).DeleteMatchRunPartyLinks(ctx, partyIDs); err != nil {
		return fmt.Errorf("guild: 移除配對隊伍對照失敗: %w", err)
	}
	return nil
}

// purgeExpiredMatchRuns 分批刪除沒有隊伍指向的已生成紀錄，以及週期結束已滿保留期限的草案與取消紀錄，每批一個交易。
func (m *Module) purgeExpiredMatchRuns(ctx context.Context) error {
	// 週期結束滿保留期限，等同週期起點不晚於「現在減去保留期限再減去一個週期」。
	cycle := gamecalendar.CurrentCycle(m.clock.Now())
	cycleStartCutoff := m.clock.Now().UTC().Add(-matchRunRetention - cycle.End.Sub(cycle.Start))
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var deleted int64
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			deleted = 0
			n, err := sqlcgen.New(tx).DeleteExpiredMatchRuns(ctx, sqlcgen.DeleteExpiredMatchRunsParams{CycleStartCutoff: cycleStartCutoff, BatchSize: matchRunBatchSize})
			if err != nil {
				return fmt.Errorf("guild: 清除過期配對紀錄失敗: %w", err)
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
		if deleted < matchRunBatchSize {
			if total > 0 {
				m.logger.InfoContext(ctx, "過期配對紀錄清除完成", "deleted_count", total)
			}
			return nil
		}
	}
}
