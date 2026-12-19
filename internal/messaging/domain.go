// 用途：定義 messaging 的通知類型、刪除狀態列舉與通知資料驗證。

package messaging

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// NotificationType 是系統支援的標準個人通知類型，格式為 <聚合>.<過去式動作>。
type NotificationType string

// 標準個人通知類型。
const (
	NotifyPartyApplicationAccepted      NotificationType = "party.application_accepted"
	NotifyPartyApplicationRejected      NotificationType = "party.application_rejected"
	NotifyPartyApplicationAutoCancelled NotificationType = "party.application_auto_cancelled"
	NotifyGuildJoinRequestReviewed      NotificationType = "guild.join_request_reviewed"

	NotifyPartyApplicationCreated NotificationType = "party.application_created"
	NotifyPartyMemberJoined       NotificationType = "party.member_joined"
	NotifyPartyMemberLeft         NotificationType = "party.member_left"

	NotifyPartyMemberKicked  NotificationType = "party.member_kicked"
	NotifyPartyMemberRemoved NotificationType = "party.member_removed"
	NotifyPartyStatusChanged NotificationType = "party.status_changed"
	NotifyPartyClosed        NotificationType = "party.closed"
	NotifyPartyIdleWarning   NotificationType = "party.idle_warning"
)

// Valid 回報 t 是否為已登記的合法通知類型。
func (t NotificationType) Valid() bool {
	switch t {
	case NotifyPartyApplicationAccepted, NotifyPartyApplicationRejected, NotifyPartyApplicationAutoCancelled,
		NotifyGuildJoinRequestReviewed, NotifyPartyApplicationCreated, NotifyPartyMemberJoined, NotifyPartyMemberLeft,
		NotifyPartyMemberKicked, NotifyPartyMemberRemoved, NotifyPartyStatusChanged, NotifyPartyClosed, NotifyPartyIdleWarning:
		return true
	default:
		return false
	}
}

// DeleteStatus 是批次刪除通知端點的狀態篩選條件。
type DeleteStatus string

// DeleteStatusRead 只刪除已讀通知。
const DeleteStatusRead DeleteStatus = "read"

// Valid 回報 s 是否為合法的刪除狀態篩選值。
func (s DeleteStatus) Valid() bool {
	return s == DeleteStatusRead
}

// ParseDeleteStatus 將外部字串解析為 DeleteStatus；未符合時回傳 MESSAGING_NOTIFICATION_STATUS_INVALID。
func ParseDeleteStatus(raw string) (DeleteStatus, error) {
	s := DeleteStatus(strings.TrimSpace(raw))
	if !s.Valid() {
		return "", ErrNotificationStatusInvalid.WithFields(apperr.FieldError{
			Field:   "status",
			Code:    ErrNotificationStatusInvalid.Code,
			Message: "status 僅支援 read",
		})
	}
	return s, nil
}

// NotificationCursor 是通知列表 keyset 分頁的不透明游標鍵值。
type NotificationCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

// Valid 回報游標是否同時包含非零的建立時間與主鍵。
func (c NotificationCursor) Valid() bool {
	return !c.CreatedAt.IsZero() && c.ID != uuid.Nil
}

// marshalNotificationData 將通知 payload 序列化並驗證為 JSON object；nil 轉為空物件 {}。
func marshalNotificationData(data any) ([]byte, error) {
	if data == nil {
		return []byte("{}"), nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return nil, errors.New("通知資料必須為 JSON 物件")
	}
	return trimmed, nil
}
