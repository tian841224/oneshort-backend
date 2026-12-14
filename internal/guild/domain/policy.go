// 用途：公會領域授權政策（純函式），判斷建立、更新、解散與即時房間訂閱資格。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// Actor 表示呼叫端在交易內鎖定重讀後的最新身分屬性。
type Actor struct {
	HasSession      bool
	IsMemberAccount bool
	IsAdmin         bool
}

// CanCreate 判斷呼叫者能否建立公會（僅限會員帳號）。
func CanCreate(a Actor) error {
	if !a.HasSession {
		return apperr.ErrSessionRequired
	}
	if !a.IsMemberAccount {
		return apperr.ErrMemberRequired
	}
	return nil
}

// CanUpdate 判斷呼叫者能否編輯公會設定（需為啟用公會的會長）。
func CanUpdate(a Actor, isActive bool, role Role) error {
	return canLeaderManage(a, isActive, role)
}

// CanDisband 判斷呼叫者能否解散公會（需為啟用公會的會長）。
func CanDisband(a Actor, isActive bool, role Role) error {
	return canLeaderManage(a, isActive, role)
}

func canLeaderManage(a Actor, isActive bool, role Role) error {
	if !a.HasSession {
		return apperr.ErrSessionRequired
	}
	if !a.IsMemberAccount {
		return apperr.ErrMemberRequired
	}
	if !isActive || !role.Valid() {
		return ErrNotFound
	}
	if role != RoleLeader {
		return ErrForbidden
	}
	return nil
}

// CanSubscribeRoom 判斷持有職務 role 的成員能否訂閱公會房或幹部房。
func CanSubscribeRoom(role Role, officersOnly bool) bool {
	if !role.Valid() {
		return false
	}
	if officersOnly {
		return role.IsOfficerOrHigher()
	}
	return true
}
