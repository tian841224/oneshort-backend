// 用途：identity 輸入值的業務規則（純函式，不碰資料庫）：角色顯示資料（暱稱、職業、等級）、
// 角色代碼正規化、PIN 格式與快速登入相關型別的定義與檢查。
// 職業是否存在由資料庫外鍵 characters_job_class_id_fk 保證，寫入時轉成同一個錯誤。

package identity

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

const (
	// maxCharacterName 是角色名稱與訪客暱稱的上限（字元數），與 characters_name_ck 約束一致。
	maxCharacterName = 20
	// minCodeLen 與 maxCodeLen 是角色代碼的字元數範圍，與 characters_code_ck 約束一致。
	minCodeLen = 1
	maxCodeLen = 8
	// minPINLen 與 maxPINLen 是快速登入 PIN 的數字位數範圍。
	minPINLen = 4
	maxPINLen = 6
	// providerDiscord 是 auth_identities 與 bans 資料表的 Discord 提供者識別。
	providerDiscord = "DISCORD"
)

// DiscordIntent 是 Discord OAuth 授權請求的用途。
type DiscordIntent string

// Discord OAuth 授權用途列舉。
const (
	DiscordIntentLogin DiscordIntent = "login"
	DiscordIntentLink  DiscordIntent = "link"
)

// Valid 回報 DiscordIntent 是否為允許的值。
func (i DiscordIntent) Valid() bool {
	return i == DiscordIntentLogin || i == DiscordIntentLink
}

// ParseDiscordIntent 驗證並轉換 Discord OAuth 授權用途。
func ParseDiscordIntent(raw string) (DiscordIntent, error) {
	i := DiscordIntent(raw)
	if !i.Valid() {
		return "", ErrOAuthIntentInvalid.WithFields(apperr.FieldError{
			Field:   "intent",
			Code:    ErrOAuthIntentInvalid.Code,
			Message: "must be login or link",
		})
	}
	return i, nil
}

// QuickLoginStatus 是查詢角色代碼狀態的回應值。
type QuickLoginStatus string

// 角色代碼狀態列舉。
const (
	QuickLoginStatusAvailable   QuickLoginStatus = "AVAILABLE"
	QuickLoginStatusRequiresPIN QuickLoginStatus = "REQUIRES_PIN"
	QuickLoginStatusDiscordOnly QuickLoginStatus = "DISCORD_ONLY"
)

// GuestMergeReason 是訪客合併時單一隊伍的處理結果原因。
type GuestMergeReason string

// GuestMergeItem 是訪客合併在單一隊伍的處理結果。
type GuestMergeItem struct {
	PartyID uuid.UUID
	Reason  GuestMergeReason
}

// GuestMergeResult 是訪客登入既有帳號後的合併摘要。
type GuestMergeResult struct {
	Claimed  []GuestMergeItem
	Skipped  []GuestMergeItem
	Warnings []GuestMergeItem
}

// profile 是檢查過的角色顯示資料。
type profile struct {
	name       string
	jobClassID int16
	level      int16
}

// validateRequiredProfile 檢查並正規化角色顯示資料：三個欄位必填；名稱長度以原始輸入的字元數計，
// 通過後去除前後空白原樣保存，去除空白後不能是空字串；等級 1–200；職業代碼不能是負數。
func validateRequiredProfile(name *string, jobClassID *int16, lvl *int) (profile, error) {
	var fields []apperr.FieldError
	bad := func(field, format string, args ...any) {
		fields = append(fields, apperr.FieldError{Field: field, Code: ErrProfileInvalid.Code, Message: fmt.Sprintf(format, args...)})
	}
	var trimmed string
	if name == nil {
		bad("name", "is required")
	} else {
		trimmed = strings.TrimSpace(*name)
		if utf8.RuneCountInString(*name) > maxCharacterName || trimmed == "" {
			bad("name", "must be 1-%d characters", maxCharacterName)
		}
	}
	if jobClassID == nil {
		bad("job_class_id", "is required")
	} else if *jobClassID < 0 {
		bad("job_class_id", "must be a known job class")
	}
	if lvl == nil {
		bad("level", "is required")
	} else if !level.Valid(*lvl) {
		bad("level", "must be within %d-%d", level.Min, level.Max)
	}
	if len(fields) > 0 {
		return profile{}, ErrProfileInvalid.WithFields(fields...)
	}
	return profile{name: trimmed, jobClassID: *jobClassID, level: int16(*lvl)}, nil //nolint:gosec // level.Valid 已限制在 1–200
}

// NormalizeCode 正規化角色代碼：去除前後空白後把 ASCII 小寫轉大寫（不做全形半形轉換），
// 並驗證為 1–8 碼大寫 ASCII 英數字。寫入、查詢與節流計數都必須使用這個函式。
func NormalizeCode(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(trimmed)
	if n < minCodeLen || n > maxCodeLen {
		return "", ErrCodeInvalid.WithFields(apperr.FieldError{
			Field: "code", Code: ErrCodeInvalid.Code, Message: fmt.Sprintf("must be %d-%d ASCII letters or digits", minCodeLen, maxCodeLen),
		})
	}
	var b strings.Builder
	b.Grow(n)
	for _, r := range trimmed {
		switch {
		case 'a' <= r && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9'):
			b.WriteRune(r)
		default:
			return "", ErrCodeInvalid.WithFields(apperr.FieldError{
				Field: "code", Code: ErrCodeInvalid.Code, Message: fmt.Sprintf("must be %d-%d ASCII letters or digits", minCodeLen, maxCodeLen),
			})
		}
	}
	return b.String(), nil
}

// validatePIN 驗證 PIN 必須為 4–6 位 ASCII 數字（不去除空白）。
func validatePIN(pin string) error {
	if len(pin) < minPINLen || len(pin) > maxPINLen {
		return ErrPINInvalid.WithFields(apperr.FieldError{
			Field: "pin", Code: ErrPINInvalid.Code, Message: fmt.Sprintf("must be %d-%d digits", minPINLen, maxPINLen),
		})
	}
	for i := range len(pin) {
		if pin[i] < '0' || pin[i] > '9' {
			return ErrPINInvalid.WithFields(apperr.FieldError{
				Field: "pin", Code: ErrPINInvalid.Code, Message: fmt.Sprintf("must be %d-%d digits", minPINLen, maxPINLen),
			})
		}
	}
	return nil
}

// errUnknownJobClass 是職業代碼不存在時的錯誤（由外鍵違反轉換而來）。
func errUnknownJobClass() error {
	return ErrProfileInvalid.WithFields(apperr.FieldError{Field: "job_class_id", Code: ErrProfileInvalid.Code, Message: "must be a known job class"})
}

// characterPatch 是驗證並正規化過的角色部分更新欄位。
type characterPatch struct {
	name       opt.Optional[string]
	code       opt.Optional[string]
	jobClassID opt.Optional[int16]
	level      opt.Optional[int16]
	isActive   opt.Optional[bool]
}

// validateCharacterPatch 檢查部分更新角色的各欄位：有傳值時皆不得為 null；
// 名稱長度以原始輸入字元數計並去除前後空白、職業代碼非負數、等級 1–200、代碼正規化且 1–8 碼英數字。
func validateCharacterPatch(
	name opt.Optional[string],
	code opt.Optional[string],
	jobClassID opt.Optional[int16],
	lvl opt.Optional[int],
	isActive opt.Optional[bool],
) (characterPatch, error) {
	var fields []apperr.FieldError
	bad := func(field, format string, args ...any) {
		fields = append(fields, apperr.FieldError{Field: field, Code: ErrProfileInvalid.Code, Message: fmt.Sprintf(format, args...)})
	}
	var out characterPatch
	if name.IsNull() {
		bad("name", "cannot be null")
	} else if v, ok := name.Value(); ok {
		trimmed := strings.TrimSpace(v)
		if utf8.RuneCountInString(v) > maxCharacterName || trimmed == "" {
			bad("name", "must be 1-%d characters", maxCharacterName)
		} else {
			out.name = opt.Of(trimmed)
		}
	}
	if jobClassID.IsNull() {
		bad("job_class_id", "cannot be null")
	} else if v, ok := jobClassID.Value(); ok {
		if v < 0 {
			bad("job_class_id", "must be a known job class")
		} else {
			out.jobClassID = opt.Of(v)
		}
	}
	if lvl.IsNull() {
		bad("level", "cannot be null")
	} else if v, ok := lvl.Value(); ok {
		if !level.Valid(v) {
			bad("level", "must be within %d-%d", level.Min, level.Max)
		} else {
			out.level = opt.Of(int16(v)) //nolint:gosec // level.Valid 已限制在 1–200
		}
	}
	if isActive.IsNull() {
		bad("is_active", "cannot be null")
	} else if v, ok := isActive.Value(); ok {
		out.isActive = opt.Of(v)
	}
	if len(fields) > 0 {
		return characterPatch{}, ErrProfileInvalid.WithFields(fields...)
	}
	if code.IsNull() {
		return characterPatch{}, ErrCodeInvalid.WithFields(apperr.FieldError{
			Field: "code", Code: ErrCodeInvalid.Code, Message: "cannot be null",
		})
	}
	if v, ok := code.Value(); ok {
		norm, err := NormalizeCode(v)
		if err != nil {
			return characterPatch{}, err
		}
		out.code = opt.Of(norm)
	}
	return out, nil
}
