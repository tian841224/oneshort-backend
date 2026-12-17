// 用途：宣告 party 模組的業務錯誤碼（格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。
// 輸入不符合規則的 PARTY_INVALID 宣告在 domain/errors.go。

package party

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	// ErrNotFound 表示隊伍不存在，或存在但檢視者無權得知（隱藏、已關閉且不是成員）。
	ErrNotFound = apperr.NotFound("PARTY_NOT_FOUND", "找不到這支隊伍")
	// ErrGuestNotAllowed 表示訪客不能建立或參與這種隊伍（只開放公開且即時的隊伍）。
	ErrGuestNotAllowed = apperr.Forbidden("PARTY_GUEST_NOT_ALLOWED", "訪客只能參與公開的即時隊伍，請先登入")
	// ErrActivityConflict 表示帳號已有角色在另一支即時隊伍。
	ErrActivityConflict = apperr.Conflict("PARTY_ACTIVITY_CONFLICT", "同帳號已有角色在其他即時隊伍，請先離隊")
	// ErrPasswordRequired 表示這支隊伍有密碼，檢視者需要先驗證密碼。
	ErrPasswordRequired = apperr.Forbidden("PARTY_PASSWORD_REQUIRED", "這支隊伍需要密碼，請先輸入密碼")
	// ErrPasswordIncorrect 表示輸入的隊伍密碼不正確。
	ErrPasswordIncorrect = apperr.Forbidden("PARTY_PASSWORD_INCORRECT", "隊伍密碼不正確")
	// ErrPasswordNotRequired 表示這支隊伍沒有設定密碼，不需要驗證。
	ErrPasswordNotRequired = apperr.Conflict("PARTY_PASSWORD_NOT_REQUIRED", "這支隊伍沒有設定密碼")
)

// 申請與審核的錯誤。
var (
	// ErrJoinMethodInvalid 表示請改用這支隊伍允許的加入方式（快速隊伍免審核時只能直接加入）。
	ErrJoinMethodInvalid = apperr.Conflict("PARTY_JOIN_METHOD_INVALID", "請改用這支隊伍允許的加入方式")
	// ErrUnlinkedNotAllowed 表示隊伍不接受未綁定 Discord 的參與者，而申請人是訪客或只有快速登入。
	ErrUnlinkedNotAllowed = apperr.Forbidden("PARTY_UNLINKED_NOT_ALLOWED", "這支隊伍只接受已綁定 Discord 的玩家")
	// ErrAlreadyMember 表示申請的角色已經在這支隊伍裡。
	ErrAlreadyMember = apperr.Conflict("PARTY_ALREADY_MEMBER", "這個角色已經在這支隊伍裡")
	// ErrApplicationExists 表示這個角色對這支隊伍已經有待審申請。
	ErrApplicationExists = apperr.Conflict("PARTY_APPLICATION_EXISTS", "這個角色已經申請過這支隊伍")
	// ErrNoCompatibleSlot 表示沒有任何空席位符合角色的職業與等級。
	ErrNoCompatibleSlot = apperr.Conflict("PARTY_NO_COMPATIBLE_SLOT", "目前沒有符合這個角色的空位")
	// ErrApplicationNotFound 表示申請不存在，或不屬於這支隊伍、也不屬於呼叫者。
	ErrApplicationNotFound = apperr.NotFound("PARTY_APPLICATION_NOT_FOUND", "找不到這筆申請")
	// ErrApplicationNotPending 表示申請已經被處理，不能再審核或取消。
	ErrApplicationNotPending = apperr.Conflict("PARTY_APPLICATION_NOT_PENDING", "這筆申請已經處理過了")
	// ErrApplicantUnavailable 表示申請人的角色已停用或被刪除，目前不能接受；申請仍是待審。
	ErrApplicantUnavailable = apperr.Conflict("PARTY_APPLICANT_UNAVAILABLE", "申請人的角色目前無法加入")
	// ErrConcurrentChange 表示審核期間受影響的隊伍集合變大了，請重新送出。
	ErrConcurrentChange = apperr.Conflict("PARTY_CONCURRENT_CHANGE", "隊伍剛好有變動，請重新操作一次")
)

var (
	// ErrSlotNotFound 表示席位不存在，或不屬於這支隊伍。
	ErrSlotNotFound = apperr.NotFound("PARTY_SLOT_NOT_FOUND", "找不到這個席位")
	// ErrSlotOccupied 表示席位已有成員佔用，不能刪除或改動。
	ErrSlotOccupied = apperr.Conflict("PARTY_SLOT_OCCUPIED", "這個席位已有人佔用")
	// ErrSlotClosed 表示席位目前已關閉招募，無法加入。
	ErrSlotClosed = apperr.Conflict("PARTY_SLOT_CLOSED", "這個席位目前已關閉招募")
	// ErrSlotLimit 表示隊伍的席位數已達上限。
	ErrSlotLimit = apperr.Conflict("PARTY_SLOT_LIMIT", "隊伍最多只能有六個席位")
	// ErrKickLimitReached 表示該帳號已被這支隊伍踢出達三次，不能再加入。
	ErrKickLimitReached = apperr.Forbidden("PARTY_KICK_LIMIT_REACHED", "此帳號已被這支隊伍踢出三次")
)
