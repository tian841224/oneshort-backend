// 用途：在公開內容異動的交易內送出重讀提示，不傳送公告內容或操作者資訊。

package moderation

import (
	"context"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func broadcastAnnouncements(ctx context.Context, tx db.Tx, writer *outbox.Writer) error {
	return writer.Enqueue(ctx, tx, realtime.ToRoom(realtime.RoomBroadcast, events.TypeSystemAnnouncementsChanged, events.SystemAnnouncementsChanged{}))
}

func broadcastNotice(ctx context.Context, tx db.Tx, writer *outbox.Writer) error {
	return writer.Enqueue(ctx, tx, realtime.ToRoom(realtime.RoomBroadcast, events.TypeSystemNoticeUpdated, events.SystemNoticeUpdated{}))
}
