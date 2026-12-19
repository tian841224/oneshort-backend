// 用途：messaging 模組的唯讀查詢（通知列表 keyset 分頁、未讀數與通知偏好查詢）。

package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// NotificationItem 是通知列表與更新已讀回傳的單筆通知項目。
type NotificationItem struct {
	ID        uuid.UUID        `json:"id"`
	Type      NotificationType `json:"type"`
	Data      json.RawMessage  `json:"data"`
	Actor     *ActorProfile    `json:"actor"`
	ReadAt    *time.Time       `json:"read_at"`
	CreatedAt time.Time        `json:"created_at"`
}

// ListNotifications 依 keyset 分頁讀取呼叫者自己的通知列表，並 JOIN 觸發者角色最新資料。
func (m *Module) ListNotifications(ctx context.Context, p principal.Principal, req page.Request[NotificationCursor]) (page.Page[NotificationItem], error) {
	if err := canAccessOwnNotifications(p); err != nil {
		return page.Page[NotificationItem]{}, err
	}
	if req.After != nil && !req.After.Valid() {
		return page.Page[NotificationItem]{}, apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   "cursor",
			Code:    apperr.CodeRequestValidationFailed,
			Message: "分頁游標無效",
		})
	}
	limit := req.Limit
	if limit < 1 || limit > page.MaxLimit {
		limit = page.DefaultLimit
	}
	fetchLimit := int32(limit + 1)

	q := sqlcgen.New(m.pool)
	var items []NotificationItem
	if req.After == nil {
		rows, err := q.ListNotificationsFirstPage(ctx, sqlcgen.ListNotificationsFirstPageParams{
			AccountID: p.AccountID,
			PageLimit: fetchLimit,
		})
		if err != nil {
			return page.Page[NotificationItem]{}, fmt.Errorf("messaging.ListNotifications: 查詢通知列表失敗: %w", err)
		}
		items = make([]NotificationItem, len(rows))
		for i, r := range rows {
			items[i] = toNotificationItem(
				r.ID,
				r.Type,
				r.Data,
				r.ActorCharacterID,
				r.ActorCode,
				r.ActorName,
				r.ActorJobClassID,
				r.ActorLevel,
				r.ReadAt,
				r.CreatedAt,
			)
		}
	} else {
		rows, err := q.ListNotificationsAfterCursor(ctx, sqlcgen.ListNotificationsAfterCursorParams{
			AccountID:       p.AccountID,
			CursorCreatedAt: req.After.CreatedAt.UTC(),
			CursorID:        req.After.ID,
			PageLimit:       fetchLimit,
		})
		if err != nil {
			return page.Page[NotificationItem]{}, fmt.Errorf("messaging.ListNotifications: 查詢下一頁通知列表失敗: %w", err)
		}
		items = make([]NotificationItem, len(rows))
		for i, r := range rows {
			items[i] = toNotificationItem(
				r.ID,
				r.Type,
				r.Data,
				r.ActorCharacterID,
				r.ActorCode,
				r.ActorName,
				r.ActorJobClassID,
				r.ActorLevel,
				r.ReadAt,
				r.CreatedAt,
			)
		}
	}

	return page.Build(items, limit, func(it NotificationItem) NotificationCursor {
		return NotificationCursor{CreatedAt: it.CreatedAt, ID: it.ID}
	})
}

// CountUnreadNotifications 取得呼叫者目前的未讀通知數量。
func (m *Module) CountUnreadNotifications(ctx context.Context, p principal.Principal) (int64, error) {
	if err := canAccessOwnNotifications(p); err != nil {
		return 0, err
	}
	count, err := sqlcgen.New(m.pool).CountUnreadNotifications(ctx, p.AccountID)
	if err != nil {
		return 0, fmt.Errorf("messaging.CountUnreadNotifications: 查詢未讀數量失敗: %w", err)
	}
	return count, nil
}

// GetPreferences 取得呼叫者的通知偏好設定；若尚未設定過，回傳系統預設值且不寫入資料庫。
func (m *Module) GetPreferences(ctx context.Context, p principal.Principal) (Preferences, error) {
	if err := canManageNotificationPreferences(p); err != nil {
		return Preferences{}, err
	}
	row, err := sqlcgen.New(m.pool).FindNotificationPreferences(ctx, p.AccountID)
	if err != nil {
		if db.IsNoRows(err) {
			return DefaultPreferences(), nil
		}
		return Preferences{}, fmt.Errorf("messaging.GetPreferences: 查詢通知偏好失敗: %w", err)
	}
	return Preferences{
		PartyInvites:      row.PartyInvites,
		ApplicationStatus: row.ApplicationStatus,
		DiscordDM:         row.DiscordDm,
		Marketing:         row.Marketing,
	}, nil
}

func toNotificationItem(
	id uuid.UUID,
	typ string,
	data []byte,
	actorCharID *uuid.UUID,
	actorCode *string,
	actorName *string,
	actorJobClassID *int16,
	actorLevel *int16,
	readAt *time.Time,
	createdAt time.Time,
) NotificationItem {
	var actor *ActorProfile
	if actorCharID != nil && actorName != nil && actorJobClassID != nil && actorLevel != nil {
		actor = &ActorProfile{
			ID:         *actorCharID,
			Code:       actorCode,
			Name:       *actorName,
			JobClassID: *actorJobClassID,
			Level:      *actorLevel,
		}
	}
	var readAtUTC *time.Time
	if readAt != nil {
		t := readAt.UTC()
		readAtUTC = &t
	}
	raw := json.RawMessage("{}")
	if len(data) > 0 {
		raw = json.RawMessage(data)
	}
	return NotificationItem{
		ID:        id,
		Type:      NotificationType(typ),
		Data:      raw,
		Actor:     actor,
		ReadAt:    readAtUTC,
		CreatedAt: createdAt.UTC(),
	}
}
