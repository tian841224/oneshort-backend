// 用途：將公會領域事件轉換為 outbox 即時事件與訂閱撤銷通知，於同一資料庫交易內寫入。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func (m *Module) publish(ctx context.Context, tx db.Tx, domainEvents []domain.Event, memberAccountIDs []uuid.UUID) error {
	if len(domainEvents) == 0 {
		return nil
	}
	outboxEvents, notifications, err := guildEvents(domainEvents, memberAccountIDs)
	if err != nil {
		return err
	}
	if len(notifications) > 0 {
		if err := m.notifier.Notify(ctx, tx, notifications); err != nil {
			return err
		}
	}
	return m.outbox.Enqueue(ctx, tx, outboxEvents...)
}

func guildEvents(domainEvents []domain.Event, memberAccountIDs []uuid.UUID) ([]realtime.Event, []messaging.Notification, error) {
	var outboxEvents []realtime.Event
	var notifications []messaging.Notification
	for _, ev := range domainEvents {
		switch e := ev.(type) {
		case domain.MatchCompleted:
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.GuildRoom(e.GuildID), events.TypeGuildMatchCompleted,
				events.GuildMatchCompleted{GuildID: e.GuildID, RunID: e.RunID, PartyCount: e.PartyCount}))
			for _, a := range e.Assignments {
				outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.AccountRoom(a.AccountID), events.TypeGuildMatchAssigned,
					events.GuildMatchAssigned{GuildID: e.GuildID, RunID: e.RunID, PartyID: a.PartyID, CharacterIDs: a.CharacterIDs}))
			}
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
		case domain.AnnouncementCreated:
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.GuildRoom(e.GuildID),
				events.TypeGuildAnnouncementCreated, events.GuildAnnouncementChanged(e)))
		case domain.AnnouncementUpdated:
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.GuildRoom(e.GuildID),
				events.TypeGuildAnnouncementUpdated, events.GuildAnnouncementChanged(e)))
		case domain.AnnouncementDeleted:
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.GuildRoom(e.GuildID),
				events.TypeGuildAnnouncementDeleted, events.GuildAnnouncementChanged(e)))
		case domain.JoinRequestCreated:
			outboxEvents = append(outboxEvents, realtime.ToRoom(
				realtime.GuildOfficersRoom(e.GuildID), events.TypeGuildJoinRequestCreated,
				events.GuildJoinRequestCreated{GuildID: e.GuildID, RequestID: e.RequestID},
			))
		case domain.JoinRequestReviewed:
			notifications = append(notifications, messaging.Notification{
				AccountID: e.AccountID, Type: messaging.NotifyGuildJoinRequestReviewed,
				Data: messaging.GuildJoinRequestReviewedData{
					GuildID: e.GuildID, GuildName: e.GuildName, RequestID: e.RequestID, Status: string(e.Status), Reason: e.Reason,
				},
			})
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.AccountRoom(e.AccountID), events.TypeGuildJoinRequestReviewed,
				events.GuildJoinRequestReviewed{GuildID: e.GuildID, RequestID: e.RequestID, Status: string(e.Status), Reason: e.Reason}))
		case domain.MemberJoined:
			outboxEvents = append(outboxEvents, realtime.ToRoom(realtime.GuildRoom(e.GuildID), events.TypeGuildMemberJoined,
				events.GuildMemberJoined{GuildID: e.GuildID, AccountID: e.AccountID}))
		case domain.MemberLeft:
			payload := events.GuildMemberLeft{GuildID: e.GuildID, AccountID: e.AccountID}
			outboxEvents = append(outboxEvents,
				revokeGuildRooms(e.GuildID, e.AccountID),
				realtime.ToRoom(realtime.GuildRoom(e.GuildID), events.TypeGuildMemberLeft, payload),
				realtime.ToRoom(realtime.AccountRoom(e.AccountID), events.TypeGuildMemberLeft, payload),
			)
		case domain.MemberRoleChanged:
			if e.LostManagement() {
				outboxEvents = append(outboxEvents, realtime.RevokeSubscriptions(e.AccountID, realtime.SubscriptionRevoked{
					Room: realtime.GuildOfficersRoom(e.GuildID),
				}))
			}
			payload := events.GuildMemberRoleChanged{GuildID: e.GuildID, AccountID: e.AccountID, Role: string(e.Role)}
			outboxEvents = append(outboxEvents,
				realtime.ToRoom(realtime.GuildRoom(e.GuildID), events.TypeGuildMemberRoleChanged, payload),
				realtime.ToRoom(realtime.AccountRoom(e.AccountID), events.TypeGuildMemberRoleChanged, payload),
			)
		case domain.GuildDisbandedEvent:
			guildRoom := realtime.GuildRoom(e.GuildID)
			payload := events.GuildDisbanded{GuildID: e.GuildID}
			outboxEvents = append(outboxEvents, realtime.ToRoom(guildRoom, events.TypeGuildDisbanded, payload))
			for _, accID := range memberAccountIDs {
				outboxEvents = append(outboxEvents,
					realtime.ToRoom(realtime.AccountRoom(accID), events.TypeGuildDisbanded, payload),
					revokeGuildRooms(e.GuildID, accID),
				)
			}
		default:
			return nil, nil, fmt.Errorf("guild.publish: 未處理的領域事件 %T", ev)
		}
	}
	return outboxEvents, notifications, nil
}

func revokeGuildRooms(guildID, accountID uuid.UUID) realtime.Event {
	return realtime.RevokeSubscriptions(accountID, realtime.SubscriptionRevoked{
		Rooms: []string{realtime.GuildRoom(guildID), realtime.GuildOfficersRoom(guildID)},
	})
}
