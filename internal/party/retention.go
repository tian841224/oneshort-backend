// 用途：每日清除已關閉超過保留期限的隊伍，參與歷史也只讀取同一段期間。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	// historyRetention 是隊伍歷史的保留期限：已關閉的隊伍自關團起算，離隊的參與紀錄自離隊起算。
	historyRetention = 7 * 24 * time.Hour
	// 整隊刪除會連帶刪除席位、成員與申請，每批較小以維持單一交易的時限。
	closedPartyBatchSize = 100
)

// purgeClosedParties 分批刪除關團已超過保留期限的隊伍，每批一個交易。
// 開著的隊伍連同離隊成員列一律保留，踢出次數依賴這些成員列。
func (m *Module) purgeClosedParties(ctx context.Context) error {
	cutoff := m.clock.Now().UTC().Add(-historyRetention)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var deleted int
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			deleted = 0
			q := sqlcgen.New(tx)
			ids, err := q.LockExpiredClosedParties(ctx, sqlcgen.LockExpiredClosedPartiesParams{Cutoff: cutoff, BatchSize: closedPartyBatchSize})
			if err != nil {
				return fmt.Errorf("party: 鎖定過期的已關閉隊伍失敗: %w", err)
			}
			if len(ids) == 0 {
				return nil
			}
			if err := m.guild.RemoveMatchRunPartyLinks(ctx, tx, ids); err != nil {
				return err
			}
			n, err := q.DeleteClosedParties(ctx, sqlcgen.DeleteClosedPartiesParams{Ids: ids, Cutoff: cutoff})
			if err != nil {
				return fmt.Errorf("party: 刪除過期的已關閉隊伍失敗: %w", err)
			}
			// 已鎖定的隊伍必須全數刪除，否則對照已刪而隊伍仍引用批次，會讓配對紀錄清理違反外鍵。回滾整批。
			if n != int64(len(ids)) {
				return fmt.Errorf("party: 刪除過期的已關閉隊伍數量不符，鎖定 %d 支、刪除 %d 支", len(ids), n)
			}
			deleted = len(ids)
			return nil
		})
		if err != nil {
			if total > 0 {
				return scheduler.Partial(err)
			}
			return err
		}
		total += int64(deleted)
		if deleted < closedPartyBatchSize {
			if total > 0 {
				m.logger.InfoContext(ctx, "已關閉隊伍清除完成", "deleted_count", total)
			}
			return nil
		}
	}
}
