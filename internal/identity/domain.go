// 用途：identity 輸入值的業務規則（純函式，不碰資料庫）：角色顯示資料（暱稱、職業、等級）的檢查與正規化。
// 職業是否存在由資料庫外鍵 characters_job_class_id_fk 保證，寫入時轉成同一個錯誤。

package identity

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// maxCharacterName 是角色名稱與訪客暱稱的上限（字元數），與 characters_name_ck 約束一致（docs/design/01 附錄 §2）。
const maxCharacterName = 20

// profile 是檢查過的角色顯示資料。
type profile struct {
	name       string
	jobClassID int16
	level      int16
}

// newProfile 檢查並正規化角色顯示資料：長度以原始輸入的字元數計，通過後去除前後空白原樣保存
// （docs/framework/07 §3）；去除空白後不能是空字串；等級 1–200；職業代碼不能是負數。
func newProfile(name string, jobClassID int16, lvl int) (profile, error) {
	var fields []apperr.FieldError
	bad := func(field, format string, args ...any) {
		fields = append(fields, apperr.FieldError{Field: field, Code: ErrProfileInvalid.Code, Message: fmt.Sprintf(format, args...)})
	}
	trimmed := strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxCharacterName || trimmed == "" {
		bad("name", "must be 1-%d characters", maxCharacterName)
	}
	if jobClassID < 0 {
		bad("job_class_id", "must be a known job class")
	}
	if !level.Valid(lvl) {
		bad("level", "must be within %d-%d", level.Min, level.Max)
	}
	if len(fields) > 0 {
		return profile{}, ErrProfileInvalid.WithFields(fields...)
	}
	return profile{name: trimmed, jobClassID: jobClassID, level: int16(lvl)}, nil //nolint:gosec // level.Valid 已限制在 1–200
}

// errUnknownJobClass 是職業代碼不存在時的錯誤（由外鍵違反轉換而來）。
func errUnknownJobClass() error {
	return ErrProfileInvalid.WithFields(apperr.FieldError{Field: "job_class_id", Code: ErrProfileInvalid.Code, Message: "must be a known job class"})
}
