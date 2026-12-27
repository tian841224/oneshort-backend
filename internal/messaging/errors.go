// 用途：宣告 messaging 模組全部業務錯誤碼與 *apperr.Error 實例。

package messaging

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	ErrDirectNotFound       = apperr.NotFound("MESSAGING_DIRECT_NOT_FOUND", "找不到私訊對象、聊天室或訊息")
	ErrDirectClosed         = apperr.Conflict("MESSAGING_DIRECT_CLOSED", "已離開聊天室，雙方無法再私訊")
	ErrChatMessageTooLong   = apperr.Invalid("MESSAGING_CHAT_MESSAGE_TOO_LONG", "訊息過長")
	ErrChatClientIDConflict = apperr.Conflict("MESSAGING_CHAT_CLIENT_ID_CONFLICT", "訊息識別碼已被使用，無法作為這則訊息重送")
	// ErrChatSenderMismatch 表示玩家以為的發言角色不是實際的發言角色，訊息沒有儲存。
	ErrChatSenderMismatch = apperr.Conflict("MESSAGING_CHAT_SENDER_MISMATCH", "畫面上的角色和目前使用的角色不同，訊息沒有送出，請確認角色後再試")
	// ErrNotificationNotFound 表示找不到指定的通知，或該通知不屬於目前呼叫者。
	ErrNotificationNotFound = apperr.NotFound("MESSAGING_NOTIFICATION_NOT_FOUND", "找不到這則通知")
	// ErrNotificationStatusInvalid 表示通知狀態篩選參數不合法。
	ErrNotificationStatusInvalid = apperr.Invalid("MESSAGING_NOTIFICATION_STATUS_INVALID", "不支援的通知狀態篩選條件")
)
