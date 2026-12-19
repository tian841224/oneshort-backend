// 用途：隊伍領域層的錯誤宣告（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// ErrGuestNotAllowed 表示訪客不能建立或參與這種隊伍。
var ErrGuestNotAllowed = apperr.Forbidden("PARTY_GUEST_NOT_ALLOWED", "訪客只能參與公開的即時隊伍，請先登入")

// ErrUnlinkedNotAllowed 表示此房間要求參與者綁定 Discord。
var ErrUnlinkedNotAllowed = apperr.Forbidden("PARTY_UNLINKED_NOT_ALLOWED", "這支隊伍只接受已綁定 Discord 的玩家")

// ErrInvalid 是隊伍輸入不符合業務規則；欄位明細放在 apperr.Error.Fields。
var ErrInvalid = apperr.Invalid("PARTY_INVALID", "隊伍資料不合法")

// ErrVisibilityConflict 表示指定的隱藏操作與隊伍目前狀態不符。
var ErrVisibilityConflict = apperr.Conflict("PARTY_VISIBILITY_CONFLICT", "隊伍狀態已變更，請重新讀取")

// ErrIdleActionExpired 讓過期的提醒不透露隊伍或成員是否仍存在。
var ErrIdleActionExpired = apperr.NotFound("PARTY_IDLE_ACTION_EXPIRED", "已無法確認這支隊伍的活動狀態")

// ErrMemberNotFound 表示指定的成員不在隊上，或無權以該角色離隊。
var ErrMemberNotFound = apperr.NotFound("PARTY_MEMBER_NOT_FOUND", "找不到這名隊伍成員")

// ErrLeaderCannotLeave 表示隊長只能解散隊伍。
var ErrLeaderCannotLeave = apperr.Conflict("PARTY_LEADER_CANNOT_LEAVE", "隊長不能離隊或被踢出")

// ErrRevisionConflict 表示編輯開始後隊伍已有變動，需重新讀取。
var ErrRevisionConflict = apperr.Conflict("PARTY_REVISION_CONFLICT", "隊伍已有變動，請重新讀取隊伍")

// ErrSlotConflict 表示要改動的席位換了佔用者，需隊長重新確認。
var ErrSlotConflict = apperr.Conflict("PARTY_SLOT_CONFLICT", "要調整的席位已有新成員，請重新確認名單")

// ErrReplaceNewMember 表示整隊編輯指定了不在隊伍內的成員。
var ErrReplaceNewMember = apperr.Conflict("PARTY_REPLACE_NEW_MEMBER", "整隊編輯只能移動或移出現有成員")
