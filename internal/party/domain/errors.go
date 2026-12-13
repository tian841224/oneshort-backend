// 用途：隊伍領域層的錯誤宣告（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// ErrInvalid 是隊伍輸入不符合業務規則；欄位明細放在 apperr.Error.Fields。
var ErrInvalid = apperr.Invalid("PARTY_INVALID", "隊伍資料不合法")

// ErrMemberNotFound 表示指定的成員不在隊上，或無權以該角色離隊。
var ErrMemberNotFound = apperr.NotFound("PARTY_MEMBER_NOT_FOUND", "找不到這名隊伍成員")

// ErrLeaderCannotLeave 表示隊長只能解散隊伍。
var ErrLeaderCannotLeave = apperr.Conflict("PARTY_LEADER_CANNOT_LEAVE", "隊長不能離隊或被踢出")
