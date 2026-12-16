// 用途：依最新帳號身分與公會職務判斷公會管理、成員操作與即時房間資格。

package domain

import (
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// Actor 表示呼叫端在交易內鎖定重讀後的最新身分屬性。
type Actor struct {
	HasSession      bool
	IsMemberAccount bool
	IsAdmin         bool
}

// CanCreate 判斷呼叫者能否建立公會（僅限會員帳號）。
func CanCreate(a Actor) error {
	return RequireMemberAccount(a)
}

// RequireMemberAccount 限定登入會員，管理員也必須符合相同的職務條件。
func RequireMemberAccount(a Actor) error {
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
	if err := RequireMemberAccount(a); err != nil {
		return err
	}
	if !isActive || !role.Valid() {
		return ErrNotFound
	}
	if role != RoleLeader {
		return ErrForbidden
	}
	return nil
}

// CanJoin 在申請或直接入會前排除重複加入。
func CanJoin(a Actor, role Role) error {
	if err := RequireMemberAccount(a); err != nil {
		return err
	}
	if role.Valid() {
		return ErrAlreadyMember
	}
	return nil
}

// RequireGuildMember 限定現任公會成員，未加入者無法得知內部資源是否存在。
func RequireGuildMember(a Actor, role Role) error {
	if err := RequireMemberAccount(a); err != nil {
		return err
	}
	if !role.Valid() {
		return ErrNotFound
	}
	return nil
}

// RequireGuildOfficer 限定會長與幹部，回覆申請或公告是否存在前先檢查職務。
func RequireGuildOfficer(a Actor, role Role) error {
	if err := RequireGuildMember(a, role); err != nil {
		return err
	}
	if !role.IsOfficerOrHigher() {
		return ErrForbidden
	}
	return nil
}

// AnnouncementWriter 是已取得公會鎖後重讀的發文帳號與職務。
type AnnouncementWriter struct {
	AccountID uuid.UUID
	Role      Role
}

func (w AnnouncementWriter) canUpdateAnnouncement(authorID *uuid.UUID, patch AnnouncementPatch) error {
	// 只要要求寫入內容就要檢查作者，即使值與原文相同。
	if w.Role.IsOfficerOrHigher() && !patch.Title.IsSet() && !patch.Body.IsSet() {
		return nil
	}
	return w.canChangeContent(authorID)
}

func (w AnnouncementWriter) canChangeContent(authorID *uuid.UUID) error {
	if w.Role == RoleLeader || (w.Role == RoleOfficer && authorID != nil && *authorID == w.AccountID) {
		return nil
	}
	return ErrForbidden
}

// CanKick 會長可以移除幹部或成員，幹部僅能移除成員，因此也不能移除自己。
func CanKick(a Actor, role, target Role) error {
	if err := RequireGuildOfficer(a, role); err != nil {
		return err
	}
	if !target.Valid() {
		return ErrMemberNotFound
	}
	if target == RoleLeader || (role == RoleOfficer && target == RoleOfficer) {
		return ErrForbidden
	}
	return nil
}

func canChangeRole(a Actor, active bool, role, target Role) error {
	if err := canLeaderManage(a, active, role); err != nil {
		return err
	}
	if !target.Valid() {
		return ErrMemberNotFound
	}
	if target == RoleLeader {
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
