// 用途：identity 模組的排程清理用例，處理無有效 session 的訪客過期、已過期訪客帳號清除、
// 過期與撤銷 session 清除。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

const (
	// cleanupAccountBatchSize 是每次游標掃描候選訪客帳號的上限。
	cleanupAccountBatchSize int32 = 100
	// cleanupDeleteBatchSize 是單一交易批次刪除過期紀錄的上限。
	cleanupDeleteBatchSize int32 = 500
	// sessionPurgeRetention 是已過期或已撤銷 session 在清除前保留的時間。
	sessionPurgeRetention = 7 * 24 * time.Hour
	// guestPartyRetention 是訪客參與過的隊伍關團後，角色至少須保留的時間。
	guestPartyRetention = 72 * time.Hour
)

// expireAndPurgeGuests 先結束離線訪客並釋放席位，再刪除不需保留的訪客帳號。
// 前一步失敗不影響後一步；任一步有成功處理的帳號時，錯誤以部分失敗回報。
func (m *Module) expireAndPurgeGuests(ctx context.Context) error {
	expired, expireErr := m.ExpireInactiveGuests(ctx)
	purged, purgeErr := m.PurgeExpiredGuests(ctx)
	err := errors.Join(expireErr, purgeErr)
	if err == nil {
		return nil
	}
	return summarizeCleanupErrors(expired+purged, []error{err})
}

// ExpireInactiveGuests 掃描已無有效 session 的訪客帳號，包含先前遺留的隊伍資格，
// 逐筆在獨立交易內鎖定並重驗條件後標記過期，同時清除過期的 Discord 升級授權。回傳實際過期的帳號數。
func (m *Module) ExpireInactiveGuests(ctx context.Context) (int, error) {
	now := m.clock.Now()
	expired, err := m.runAccountCleanup(
		ctx,
		"訪客過期",
		func(ctx context.Context, afterID uuid.UUID) ([]uuid.UUID, error) {
			return sqlcgen.New(m.pool).ListGuestExpiryCandidates(ctx, sqlcgen.ListGuestExpiryCandidatesParams{
				AfterID:    afterID,
				Now:        now,
				BatchLimit: cleanupAccountBatchSize,
			})
		},
		m.expireGuestAccountIfInactive,
	)
	if err == nil && expired > 0 {
		m.logger.InfoContext(ctx, "訪客過期清理完成", slog.Int("expired_count", expired))
	}
	_, grantErr := m.deleteInBatches(ctx, "刪除過期的 Discord 升級授權", func(ctx context.Context, tx db.Tx) (int64, error) {
		return sqlcgen.New(tx).DeleteExpiredDiscordUpgradesBatch(ctx, sqlcgen.DeleteExpiredDiscordUpgradesBatchParams{
			Cutoff: now, BatchLimit: cleanupDeleteBatchSize,
		})
	})
	return expired, errors.Join(err, grantErr)
}

func (m *Module) expireGuestAccountIfInactive(ctx context.Context, id uuid.UUID) (bool, error) {
	didExpire := false
	var revoked []uuid.UUID
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		didExpire = false
		revoked = nil
		q := sqlcgen.New(tx)
		if _, err := q.LockGuestForExpiry(ctx, id); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return fmt.Errorf("鎖定過期訪客帳號失敗: %w", err)
		}
		sessions, err := q.ListUnrevokedSessionsByAccountForUpdate(ctx, id)
		if err != nil {
			return fmt.Errorf("鎖定訪客未撤銷 session 失敗: %w", err)
		}
		now := m.clock.Now()
		for _, s := range sessions {
			if s.ExpiresAt.After(now) {
				return nil
			}
		}
		_, revoked, err = m.endGuest(ctx, tx, id, now)
		if err != nil {
			return err
		}
		didExpire = true
		return nil
	})
	if err != nil {
		return false, err
	}
	m.forgetAndBroadcastRevoked(ctx, revoked)
	return didExpire, nil
}

// PurgeExpiredGuests 掃描已過期且不再需要保留聊天或隊伍名單的訪客，逐筆在獨立交易內刪除，
// 回傳本次實際刪除的帳號數。
func (m *Module) PurgeExpiredGuests(ctx context.Context) (int, error) {
	closedSince := m.clock.Now().Add(-guestPartyRetention)
	purged, err := m.runAccountCleanup(
		ctx,
		"訪客清除",
		func(ctx context.Context, afterID uuid.UUID) ([]uuid.UUID, error) {
			return sqlcgen.New(m.pool).ListGuestPurgeCandidates(ctx, sqlcgen.ListGuestPurgeCandidatesParams{
				AfterID:     afterID,
				ClosedSince: closedSince,
				BatchLimit:  cleanupAccountBatchSize,
			})
		},
		func(ctx context.Context, id uuid.UUID) (bool, error) {
			return m.purgeExpiredGuestAccount(ctx, id, closedSince)
		},
	)
	if err == nil && purged > 0 {
		m.logger.InfoContext(ctx, "已過期訪客帳號清除完成", slog.Int("purged_count", purged))
	}
	return purged, err
}

func (m *Module) purgeExpiredGuestAccount(ctx context.Context, id uuid.UUID, closedSince time.Time) (bool, error) {
	deleted := false
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		deleted = false
		q := sqlcgen.New(tx)
		if _, err := q.LockGuestForPurge(ctx, id); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return fmt.Errorf("鎖定待清除訪客帳號失敗: %w", err)
		}
		if m.messaging != nil {
			canPurge, err := m.messaging.OnGuestPurging(ctx, tx, id)
			if err != nil || !canPurge {
				return err
			}
		}
		n, err := q.DeleteExpiredGuestAccount(ctx, sqlcgen.DeleteExpiredGuestAccountParams{ID: id, ClosedSince: closedSince})
		if err != nil {
			return fmt.Errorf("刪除已過期訪客帳號失敗: %w", err)
		}
		deleted = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// runAccountCleanup 以主鍵游標分批掃描候選帳號並逐筆處理；單筆失敗只記錄錯誤並繼續下一筆，
// 若部分成功且部分失敗則回傳 scheduler.Partial，全部失敗則回傳合併後的錯誤。
func (m *Module) runAccountCleanup(
	ctx context.Context,
	op string,
	listFn func(context.Context, uuid.UUID) ([]uuid.UUID, error),
	handleFn func(context.Context, uuid.UUID) (bool, error),
) (int, error) {
	afterID := uuid.Nil
	succeeded := 0
	var errs []error

	for {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			return succeeded, summarizeCleanupErrors(succeeded, errs)
		}
		candidates, err := listFn(ctx, afterID)
		if err != nil {
			errs = append(errs, fmt.Errorf("查詢%s候選帳號失敗: %w", op, err))
			return succeeded, summarizeCleanupErrors(succeeded, errs)
		}
		if len(candidates) == 0 {
			break
		}
		for _, id := range candidates {
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				return succeeded, summarizeCleanupErrors(succeeded, errs)
			}
			done, err := handleFn(ctx, id)
			if err != nil {
				if ctx.Err() != nil {
					errs = append(errs, err)
					return succeeded, summarizeCleanupErrors(succeeded, errs)
				}
				m.logger.ErrorContext(ctx, "清理訪客帳號失敗", slog.String("operation", op), slog.String("account_id", id.String()), slog.Any("error", err))
				errs = append(errs, err)
				continue
			}
			if done {
				succeeded++
			}
		}
		if len(candidates) < int(cleanupAccountBatchSize) {
			break
		}
		afterID = candidates[len(candidates)-1]
	}

	return succeeded, summarizeCleanupErrors(succeeded, errs)
}

func summarizeCleanupErrors(succeeded int, errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	joined := errors.Join(errs...)
	if succeeded > 0 {
		return scheduler.Partial(joined)
	}
	return joined
}

// PurgeInactiveSessions 分批刪除已過期或已撤銷超過保留期的 session，
// 回傳本次實際刪除的總筆數。
func (m *Module) PurgeInactiveSessions(ctx context.Context) (int64, error) {
	cutoff := m.clock.Now().Add(-sessionPurgeRetention)
	expiredDeleted, err := m.deleteInBatches(ctx, "刪除過期 session", func(ctx context.Context, tx db.Tx) (int64, error) {
		return sqlcgen.New(tx).DeleteExpiredSessionsBatch(ctx, sqlcgen.DeleteExpiredSessionsBatchParams{
			Cutoff:     cutoff,
			BatchLimit: cleanupDeleteBatchSize,
		})
	})
	if err != nil {
		return expiredDeleted, err
	}

	revokedDeleted, err := m.deleteInBatches(ctx, "刪除撤銷 session", func(ctx context.Context, tx db.Tx) (int64, error) {
		return sqlcgen.New(tx).DeleteRevokedSessionsBatch(ctx, sqlcgen.DeleteRevokedSessionsBatchParams{
			Cutoff:     &cutoff,
			BatchLimit: cleanupDeleteBatchSize,
		})
	})
	total := expiredDeleted + revokedDeleted
	if err != nil {
		return total, combineDeleteError(total, err)
	}
	if total > 0 {
		m.logger.InfoContext(ctx, "失效 session 清除完成", slog.Int64("deleted_count", total))
	}
	return total, nil
}

func (m *Module) deleteInBatches(ctx context.Context, op string, deleteBatch func(context.Context, db.Tx) (int64, error)) (int64, error) {
	return runDeleteBatches(ctx, int64(cleanupDeleteBatchSize), func(ctx context.Context) (int64, error) {
		var deleted int64
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			deleted = 0
			n, err := deleteBatch(ctx, tx)
			if err != nil {
				return fmt.Errorf("%s失敗: %w", op, err)
			}
			deleted = n
			return nil
		})
		if err != nil {
			return 0, err
		}
		return deleted, nil
	})
}

func runDeleteBatches(ctx context.Context, batchSize int64, runBatch func(context.Context) (int64, error)) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, combineDeleteError(total, err)
		}
		deleted, err := runBatch(ctx)
		if err != nil {
			return total, combineDeleteError(total, err)
		}
		total += deleted
		if deleted < batchSize {
			break
		}
	}
	return total, nil
}

func combineDeleteError(total int64, err error) error {
	if err == nil {
		return nil
	}
	if total > 0 && !errors.Is(err, scheduler.ErrPartial) {
		return scheduler.Partial(err)
	}
	return err
}
