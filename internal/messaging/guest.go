// 用途：刪除訪客帳號前，保留尚在聊天可見期限內的訊息與發言角色。
package messaging

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// OnGuestPurging 在訪客帳號鎖內重驗訊息期限。若仍有訊息，這次先不清除帳號。
func (m *Module) OnGuestPurging(ctx context.Context, tx db.Tx, accountID uuid.UUID) (bool, error) {
	if tx == nil || accountID == uuid.Nil {
		return false, fmt.Errorf("messaging.OnGuestPurging: 必須提供交易與帳號 ID")
	}
	recent, err := sqlcgen.New(tx).HasRecentGuestMessages(ctx, sqlcgen.HasRecentGuestMessagesParams{
		AccountID: accountID, Cutoff: m.clock.Now().UTC().Add(-textRetention),
	})
	if err != nil {
		return false, fmt.Errorf("messaging: 確認訪客訊息保留期限失敗: %w", err)
	}
	if recent {
		return false, nil
	}
	direct, err := sqlcgen.New(tx).HasRecentDirectMessages(ctx, sqlcgen.HasRecentDirectMessagesParams{
		AccountID: accountID, Cutoff: m.clock.Now().UTC().Add(-directRetention),
	})
	return !direct, err
}
