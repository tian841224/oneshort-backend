// 用途：在登入交易內搬移訪客的通知與大廳聊天。

package messaging

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// MergeGuest 沿用 identity 已鎖定帳號與角色的交易，搬移 messaging 資料；不重套偏好或發布事件。
func (m *Module) MergeGuest(ctx context.Context, tx db.Tx, in identity.GuestMergeInput) error {
	if tx == nil || in.GuestAccountID == uuid.Nil || in.TargetAccountID == uuid.Nil || in.GuestAccountID == in.TargetAccountID || in.GuestCharacterID == uuid.Nil || in.TargetCharacterID == uuid.Nil {
		return fmt.Errorf("messaging.MergeGuest: 必須提供交易及不同帳號的有效角色")
	}
	q := sqlcgen.New(tx)
	if err := q.MoveGuestNotifications(ctx, sqlcgen.MoveGuestNotificationsParams{TargetAccountID: in.TargetAccountID, GuestAccountID: in.GuestAccountID}); err != nil {
		return fmt.Errorf("messaging.MergeGuest: 搬移通知失敗: %w", err)
	}
	if in.GuestCharacterID == in.TargetCharacterID {
		return nil
	}
	if err := q.MoveGuestNotificationActors(ctx, sqlcgen.MoveGuestNotificationActorsParams{TargetCharacterID: &in.TargetCharacterID, GuestCharacterID: &in.GuestCharacterID}); err != nil {
		return fmt.Errorf("messaging.MergeGuest: 搬移通知觸發角色失敗: %w", err)
	}
	if err := q.MoveGuestLobbyMessages(ctx, sqlcgen.MoveGuestLobbyMessagesParams{TargetCharacterID: in.TargetCharacterID, GuestCharacterID: in.GuestCharacterID}); err != nil {
		return fmt.Errorf("messaging.MergeGuest: 搬移大廳聊天失敗: %w", err)
	}
	return nil
}
