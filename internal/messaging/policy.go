// 用途：messaging 模組的資源存取授權檢查（純函式）。所有查詢與寫入用例皆透過本檔案驗證呼叫者身分。

package messaging

import (
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func canOpenDirect(p principal.Principal, peer uuid.UUID) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if p.CharacterID == uuid.Nil || p.AccountID == peer || peer == uuid.Nil {
		return apperr.ErrValidation
	}
	return nil
}

func canUseDirect(side directSide, participating, writing bool) error {
	if !participating {
		return ErrDirectNotFound
	}
	if writing && (side.left || side.peerLeft) {
		return ErrDirectClosed
	}
	if side.left {
		return ErrDirectNotFound
	}
	return nil
}

// canLeaveDirect 回傳是否要更新狀態。另一方已離開仍可退出，本人重複退出不再發布事件。
func canLeaveDirect(side directSide, participating bool) (bool, error) {
	if !participating {
		return false, ErrDirectNotFound
	}
	return !side.left, nil
}

// canSendGuildChat 只允許鎖定後仍有職務的現任成員發言。
func canSendGuildChat(role string) error {
	if role == "" {
		return apperr.ErrForbidden
	}
	return nil
}

// canAccessOwnNotifications：任何具備有效 session 的使用者（訪客與會員）都可讀取與操作自己的通知。
func canAccessOwnNotifications(p principal.Principal) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	return nil
}

// canManageNotificationPreferences：只有會員可管理後端通知偏好設定。
func canManageNotificationPreferences(p principal.Principal) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if !p.IsMember() {
		return apperr.ErrMemberRequired
	}
	return nil
}
