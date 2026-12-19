// 用途：寫入與搬移個人通知、標記已讀及刪除通知。

package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type preparedNotification struct {
	id        uuid.UUID
	accountID uuid.UUID
	typ       NotificationType
	data      []byte
	actorID   *uuid.UUID
}

// MergeAccounts 在雙方帳號已鎖定的交易內搬移既有通知，保留原建立時間與已讀狀態，不重發事件。
func (m *Module) MergeAccounts(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error {
	if tx == nil || sourceID == uuid.Nil || targetID == uuid.Nil || sourceID == targetID {
		return errors.New("messaging.MergeAccounts: 必須提供交易與兩個不同的帳號 ID")
	}
	if err := sqlcgen.New(tx).MoveNotificationsToAccount(ctx, sqlcgen.MoveNotificationsToAccountParams{
		SourceAccountID: sourceID, TargetAccountID: targetID,
	}); err != nil {
		return fmt.Errorf("messaging.MergeAccounts: 搬移個人通知失敗: %w", err)
	}
	return m.mergeDirectRooms(ctx, tx, sourceID, targetID)
}

// Notify 在呼叫端的交易內為指定收件人寫入通知與 notification.created 事件。
func (m *Module) Notify(ctx context.Context, tx db.Tx, items []Notification) error {
	if len(items) == 0 {
		return nil
	}
	if tx == nil {
		return errors.New("messaging.Notify: 必須提供資料庫交易")
	}

	prepared, err := prepareNotifications(items)
	if err != nil {
		return err
	}

	q := sqlcgen.New(tx)
	actors, err := loadActorProfilesMap(ctx, q, prepared)
	if err != nil {
		return err
	}

	now := m.clock.Now().UTC()
	if err := insertPreparedNotifications(ctx, q, prepared, now); err != nil {
		return err
	}
	if m.outbox == nil {
		return nil
	}

	rtEvents := buildNotificationCreatedEvents(prepared, actors, now)
	if err := m.outbox.Enqueue(ctx, tx, rtEvents...); err != nil {
		return fmt.Errorf("messaging.Notify: 寫入即時事件失敗: %w", err)
	}
	return nil
}

func prepareNotifications(items []Notification) ([]preparedNotification, error) {
	prepared := make([]preparedNotification, len(items))
	for i, item := range items {
		if item.AccountID == uuid.Nil {
			return nil, errors.New("messaging.Notify: 通知收件帳號 ID 不可為零值")
		}
		if !item.Type.Valid() {
			return nil, fmt.Errorf("messaging.Notify: 未知的通知類型 %q", item.Type)
		}
		data, err := marshalNotificationData(item.Data)
		if err != nil {
			return nil, fmt.Errorf("messaging.Notify: 序列化通知資料失敗: %w", err)
		}
		var actorID *uuid.UUID
		if item.ActorCharacterID != nil && *item.ActorCharacterID != uuid.Nil {
			id := *item.ActorCharacterID
			actorID = &id
		}
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("messaging.Notify: 產生通知 ID 失敗: %w", err)
		}
		prepared[i] = preparedNotification{
			id:        id,
			accountID: item.AccountID,
			typ:       item.Type,
			data:      data,
			actorID:   actorID,
		}
	}
	return prepared, nil
}

func loadActorProfilesMap(ctx context.Context, q *sqlcgen.Queries, items []preparedNotification) (map[uuid.UUID]ActorProfile, error) {
	seen := make(map[uuid.UUID]struct{})
	ids := make([]uuid.UUID, 0)
	for _, item := range items {
		if item.actorID == nil {
			continue
		}
		if _, ok := seen[*item.actorID]; !ok {
			seen[*item.actorID] = struct{}{}
			ids = append(ids, *item.actorID)
		}
	}
	actors := make(map[uuid.UUID]ActorProfile, len(ids))
	if len(ids) == 0 {
		return actors, nil
	}
	rows, err := q.FindActorProfilesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("messaging.Notify: 查詢觸發者角色資料失敗: %w", err)
	}
	for _, r := range rows {
		actors[r.ID] = ActorProfile{
			ID:         r.ID,
			Code:       r.Code,
			Name:       r.Name,
			JobClassID: r.JobClassID,
			Level:      r.Level,
		}
	}
	return actors, nil
}

func insertPreparedNotifications(ctx context.Context, q *sqlcgen.Queries, items []preparedNotification, now time.Time) error {
	ids := make([]uuid.UUID, len(items))
	accountIDs := make([]uuid.UUID, len(items))
	types := make([]string, len(items))
	datas := make([][]byte, len(items))
	actorIDs := make([]uuid.UUID, len(items))
	createdAts := make([]time.Time, len(items))

	for i, item := range items {
		ids[i] = item.id
		accountIDs[i] = item.accountID
		types[i] = string(item.typ)
		datas[i] = item.data
		if item.actorID != nil {
			actorIDs[i] = *item.actorID
		}
		createdAts[i] = now
	}
	if err := q.InsertNotifications(ctx, sqlcgen.InsertNotificationsParams{
		Ids:               ids,
		AccountIds:        accountIDs,
		Types:             types,
		Datas:             datas,
		ActorCharacterIds: actorIDs,
		CreatedAts:        createdAts,
	}); err != nil {
		return fmt.Errorf("messaging.Notify: 寫入通知失敗: %w", err)
	}
	return nil
}

func buildNotificationCreatedEvents(items []preparedNotification, actors map[uuid.UUID]ActorProfile, now time.Time) []realtime.Event {
	rtEvents := make([]realtime.Event, len(items))
	for i, item := range items {
		var actor *events.NotificationActor
		if item.actorID != nil {
			if profile, ok := actors[*item.actorID]; ok {
				actor = &events.NotificationActor{
					ID:         profile.ID,
					Code:       profile.Code,
					Name:       profile.Name,
					JobClassID: profile.JobClassID,
					Level:      profile.Level,
				}
			}
		}
		rtEvents[i] = realtime.ToRoom(
			realtime.AccountRoom(item.accountID),
			events.TypeNotificationCreated,
			events.NotificationCreated{
				NotificationID: item.id,
				Type:           string(item.typ),
				Data:           json.RawMessage(item.data),
				Actor:          actor,
				CreatedAt:      now,
			},
		)
	}
	return rtEvents
}

func (m *Module) lockNotificationSession(ctx context.Context, tx db.Tx, p principal.Principal) (principal.Principal, error) {
	if m.sessions == nil {
		return principal.Principal{}, apperr.ErrInternal
	}
	fresh, err := m.sessions.LockSession(ctx, tx, p)
	if err != nil {
		return principal.Principal{}, err
	}
	if err := canAccessOwnNotifications(fresh); err != nil {
		return principal.Principal{}, err
	}
	return fresh, nil
}

// MarkNotificationRead 將屬於呼叫者的指定通知標記為已讀；已讀通知重呼叫保持原本的 read_at。
// 找不到通知或屬於他人時回傳 ErrNotificationNotFound（404）。
func (m *Module) MarkNotificationRead(ctx context.Context, p principal.Principal, notificationID uuid.UUID) (NotificationItem, error) {
	if err := canAccessOwnNotifications(p); err != nil {
		return NotificationItem{}, err
	}
	if notificationID == uuid.Nil {
		return NotificationItem{}, ErrNotificationNotFound
	}

	var out NotificationItem
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = NotificationItem{}
		fresh, err := m.lockNotificationSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		now := m.clock.Now().UTC()
		affected, err := q.MarkNotificationRead(ctx, sqlcgen.MarkNotificationReadParams{
			ReadAt:    &now,
			ID:        notificationID,
			AccountID: fresh.AccountID,
		})
		if err != nil {
			return fmt.Errorf("messaging.MarkNotificationRead: 更新通知已讀失敗: %w", err)
		}
		if affected == 0 {
			return ErrNotificationNotFound
		}
		row, err := q.FindNotificationByID(ctx, sqlcgen.FindNotificationByIDParams{
			ID:        notificationID,
			AccountID: fresh.AccountID,
		})
		if err != nil {
			if db.IsNoRows(err) {
				return ErrNotificationNotFound
			}
			return fmt.Errorf("messaging.MarkNotificationRead: 讀取通知失敗: %w", err)
		}
		out = toNotificationItem(
			row.ID,
			row.Type,
			row.Data,
			row.ActorCharacterID,
			row.ActorCode,
			row.ActorName,
			row.ActorJobClassID,
			row.ActorLevel,
			row.ReadAt,
			row.CreatedAt,
		)
		return nil
	})
	if err != nil {
		return NotificationItem{}, err
	}
	return out, nil
}

// MarkAllNotificationsRead 將呼叫者目前所有未讀通知標記為已讀，回傳實際更新的筆數。
func (m *Module) MarkAllNotificationsRead(ctx context.Context, p principal.Principal) (int64, error) {
	if err := canAccessOwnNotifications(p); err != nil {
		return 0, err
	}

	var updated int64
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		updated = 0
		fresh, err := m.lockNotificationSession(ctx, tx, p)
		if err != nil {
			return err
		}
		now := m.clock.Now().UTC()
		n, err := sqlcgen.New(tx).MarkAllNotificationsRead(ctx, sqlcgen.MarkAllNotificationsReadParams{
			ReadAt:    &now,
			AccountID: fresh.AccountID,
		})
		if err != nil {
			return fmt.Errorf("messaging.MarkAllNotificationsRead: 批次更新通知已讀失敗: %w", err)
		}
		updated = n
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

// DeleteNotification 刪除屬於呼叫者的單筆通知；找不到或屬於他人回傳 ErrNotificationNotFound（404）。
func (m *Module) DeleteNotification(ctx context.Context, p principal.Principal, notificationID uuid.UUID) error {
	if err := canAccessOwnNotifications(p); err != nil {
		return err
	}
	if notificationID == uuid.Nil {
		return ErrNotificationNotFound
	}

	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.lockNotificationSession(ctx, tx, p)
		if err != nil {
			return err
		}
		n, err := sqlcgen.New(tx).DeleteNotification(ctx, sqlcgen.DeleteNotificationParams{
			ID:        notificationID,
			AccountID: fresh.AccountID,
		})
		if err != nil {
			return fmt.Errorf("messaging.DeleteNotification: 刪除通知失敗: %w", err)
		}
		if n == 0 {
			return ErrNotificationNotFound
		}
		return nil
	})
}

// DeleteReadNotifications 刪除呼叫者所有已讀通知。
func (m *Module) DeleteReadNotifications(ctx context.Context, p principal.Principal, status DeleteStatus) error {
	if err := canAccessOwnNotifications(p); err != nil {
		return err
	}
	if !status.Valid() {
		return ErrNotificationStatusInvalid.WithFields(apperr.FieldError{
			Field:   "status",
			Code:    ErrNotificationStatusInvalid.Code,
			Message: "status 僅支援 read",
		})
	}

	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.lockNotificationSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if _, err := sqlcgen.New(tx).DeleteReadNotifications(ctx, fresh.AccountID); err != nil {
			return fmt.Errorf("messaging.DeleteReadNotifications: 刪除已讀通知失敗: %w", err)
		}
		return nil
	})
}
