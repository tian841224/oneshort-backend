// 用途：messaging 模組的資源存取授權檢查（純函式）。所有查詢與寫入用例皆透過本檔案驗證呼叫者身分。

package messaging

import (
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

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
