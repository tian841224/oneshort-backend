// 用途：將公會領域事件轉換為 outbox 即時事件與訂閱撤銷通知，於同一資料庫交易內寫入。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func (m *Module) publish(ctx context.Context, tx db.Tx, domainEvents []domain.Event, memberAccountIDs []uuid.UUID) error {
	if len(domainEvents) == 0 {
		return nil
	}
	var outboxEvents []realtime.Event
	for _, ev := range domainEvents {
		switch e := ev.(type) {
		case domain.GuildCreatedEvent:
			outboxEvents = append(outboxEvents, realtime.ToRoom(
				realtime.GuildRoom(e.GuildID),
				events.TypeGuildCreated,
				events.GuildCreated{GuildID: e.GuildID},
			))
		case domain.GuildUpdatedEvent:
			outboxEvents = append(outboxEvents, realtime.ToRoom(
				realtime.GuildRoom(e.GuildID),
				events.TypeGuildUpdated,
				events.GuildUpdated{GuildID: e.GuildID},
			))
		case domain.GuildDisbandedEvent:
			guildRoom := realtime.GuildRoom(e.GuildID)
			officersRoom := realtime.GuildOfficersRoom(e.GuildID)
			payload := events.GuildDisbanded{GuildID: e.GuildID}
			outboxEvents = append(outboxEvents, realtime.ToRoom(guildRoom, events.TypeGuildDisbanded, payload))
			for _, accID := range memberAccountIDs {
				outboxEvents = append(outboxEvents,
					realtime.ToRoom(realtime.AccountRoom(accID), events.TypeGuildDisbanded, payload),
					// subscription.revoked 寫入 outbox 時，由注入直接發布器的 outbox.Writer 透過 db.AfterCommit 自動在交易提交後走撤銷快速通道發布。
					realtime.RevokeSubscriptions(accID, realtime.SubscriptionRevoked{
						Rooms: []string{guildRoom, officersRoom},
					}),
				)
			}
		default:
			return fmt.Errorf("guild.publish: 未處理的領域事件 %T", ev)
		}
	}
	return m.outbox.Enqueue(ctx, tx, outboxEvents...)
}
