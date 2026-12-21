// 用途：identity 輸入值的業務規則（純函式，不碰資料庫）：角色顯示資料（暱稱、職業、等級）、
// 角色代碼與玩家代碼正規化、PIN 格式與快速登入相關型別的定義與檢查。
// 職業是否存在由資料庫外鍵 characters_job_class_id_fk 保證，寫入時轉成同一個錯誤。

package identity

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
)

const (
	// MaxCharacterNameLen 是角色名稱與訪客暱稱的上限（字元數），與 characters_name_ck 約束一致；線上角色的名稱搜尋沿用同一個上限。
	MaxCharacterNameLen = 20
	// minCodeLen 與 maxCodeLen 是角色代碼的字元數範圍，與 characters_code_ck 約束一致。
	minCodeLen       = 1
	maxCodeLen       = 8
	minPlayerCodeLen = 6
	maxPlayerCodeLen = 8
	// minPINLen 與 maxPINLen 是快速登入 PIN 的數字位數範圍。
	minPINLen = 4
	maxPINLen = 6
	// providerDiscord 是 auth_identities 與 bans 資料表的 Discord 提供者識別。
	providerDiscord = "DISCORD"
	// devDefaultLevel 是開發環境自動建立角色時未指定等級的預設值。
	devDefaultLevel = 100
)

// devDefaultJobClassID 是開發環境自動建立角色時未指定職業的預設值（初心者）。
const devDefaultJobClassID int16 = 0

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
			Message: "必須為 login 或 link",
		})
	}
	return i, nil
}

// AccountKind 是帳號種類：會員或訪客。
type AccountKind string

// 帳號種類列舉。
const (
	AccountMember AccountKind = "MEMBER"
	AccountGuest  AccountKind = "GUEST"
)

// QuickLoginIntent 限定本次請求只註冊或只登入，避免送出前代碼被占用時切換到別人的帳號。
type QuickLoginIntent string

const (
	QuickLoginIntentRegister QuickLoginIntent = "register"
	QuickLoginIntentLogin    QuickLoginIntent = "login"
)

// Valid 回報快速登入用途是否為已知值。
func (i QuickLoginIntent) Valid() bool {
	return i == QuickLoginIntentRegister || i == QuickLoginIntentLogin
}

// ParseQuickLoginIntent 驗證明示的快速登入用途，空字串也視為無效。
func ParseQuickLoginIntent(raw string) (QuickLoginIntent, error) {
	intent := QuickLoginIntent(raw)
	if !intent.Valid() {
		return "", invalidQuickLoginIntent()
	}
	return intent, nil
}

func invalidQuickLoginIntent() error {
	return apperr.ErrValidation.WithFields(apperr.FieldError{
		Field: "intent", Code: apperr.CodeRequestValidationFailed, Message: "必須為 register 或 login",
	})
}

// resolvedIntent 讓舊版完整的角色資料也受註冊保護。職業 0 是初心者，判斷的是有沒有提供欄位。
// 舊版其餘請求維持原流程，代碼未使用時仍需通過註冊欄位檢查。
func (in QuickLoginInput) resolvedIntent() (QuickLoginIntent, error) {
	if !in.Intent.IsSet() {
		if in.Name != nil && in.JobClassID != nil && in.Level != nil {
			return QuickLoginIntentRegister, nil
		}
		return "", nil
	}
	intent, _ := in.Intent.Value()
	if !intent.Valid() {
		return "", invalidQuickLoginIntent()
	}
	return intent, nil
}

// QuickLoginStatus 是查詢角色代碼狀態的回應值。
type QuickLoginStatus string

// 角色代碼狀態列舉。
const (
	QuickLoginStatusAvailable   QuickLoginStatus = "AVAILABLE"
	QuickLoginStatusRequiresPIN QuickLoginStatus = "REQUIRES_PIN"
	QuickLoginStatusDiscordOnly QuickLoginStatus = "DISCORD_ONLY"
)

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
		bad("name", "此欄位為必填")
	} else {
		trimmed = strings.TrimSpace(*name)
		if utf8.RuneCountInString(*name) > MaxCharacterNameLen || trimmed == "" {
			bad("name", "長度必須為 1 到 %d 個字元", MaxCharacterNameLen)
		}
	}
	if jobClassID == nil {
		bad("job_class_id", "此欄位為必填")
	} else if *jobClassID < 0 {
		bad("job_class_id", "必須為有效的職業代碼")
	}
	if lvl == nil {
		bad("level", "此欄位為必填")
	} else if !level.Valid(*lvl) {
		bad("level", "必須介於 %d 到 %d 之間", level.Min, level.Max)
	}
	if len(fields) > 0 {
		return profile{}, ErrProfileInvalid.WithFields(fields...)
	}
	return profile{name: trimmed, jobClassID: *jobClassID, level: int16(*lvl)}, nil //nolint:gosec // level.Valid 已限制在 1–200
}

// validateDevProfile 檢查並補齊開發環境建立角色時的顯示資料；未提供的欄位套用預設值。
func validateDevProfile(code string, name *string, jobClassID *int16, lvl *int) (profile, error) {
	resolvedName := code
	if name != nil {
		resolvedName = *name
	}
	resolvedJob := devDefaultJobClassID
	if jobClassID != nil {
		resolvedJob = *jobClassID
	}
	resolvedLevel := devDefaultLevel
	if lvl != nil {
		resolvedLevel = *lvl
	}
	return validateRequiredProfile(&resolvedName, &resolvedJob, &resolvedLevel)
}

// NormalizeCode 正規化角色代碼：去除前後空白後把 ASCII 小寫轉大寫（不做全形半形轉換），
// 並驗證為 1–8 碼大寫 ASCII 英數字。寫入、查詢與節流計數都必須使用這個函式。
func NormalizeCode(raw string) (string, error) {
	return normalizeCodeField(raw, "code", minCodeLen, maxCodeLen, ErrCodeInvalid)
}

// normalizePlayerCode 只處理遊戲中的玩家代碼，登入與 PIN 節流仍以角色代碼為準。
func normalizePlayerCode(raw string) (string, error) {
	return normalizeCodeField(raw, "player_code", minPlayerCodeLen, maxPlayerCodeLen, ErrPlayerCodeInvalid)
}

func normalizeCodeField(raw, field string, minLen, maxLen int, invalid *apperr.Error) (string, error) {
	bad := func() error {
		return invalid.WithFields(apperr.FieldError{
			Field: field, Code: invalid.Code, Message: fmt.Sprintf("必須為 %d 到 %d 碼半形英數字", minLen, maxLen),
		})
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < minLen || len(trimmed) > maxLen {
		return "", bad()
	}
	// 先檢查原字元，避免把非 ASCII 的 ſ 等字元轉成英文字母。
	for _, r := range trimmed {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			continue
		}
		return "", bad()
	}
	return strings.ToUpper(trimmed), nil
}

func missingPlayerCode() error {
	return ErrPlayerCodeInvalid.WithFields(apperr.FieldError{
		Field: "player_code", Code: ErrPlayerCodeInvalid.Code, Message: "請先補填玩家代碼",
	})
}

// validatePIN 驗證 PIN 必須為 4–6 位 ASCII 數字（不去除空白）。
func validatePIN(pin string) error {
	return validatePINField("pin", pin)
}

// validateCurrentPIN 驗證變更 PIN 時提供的舊 PIN：必填，格式與 PIN 相同，錯誤指向 current_pin 欄位。
func validateCurrentPIN(pin *string) error {
	if pin == nil {
		return ErrPINInvalid.WithFields(apperr.FieldError{
			Field: "current_pin", Code: ErrPINInvalid.Code, Message: "已設定 PIN 的帳號必須提供目前的 PIN",
		})
	}
	return validatePINField("current_pin", *pin)
}

func validatePINField(field, pin string) error {
	if len(pin) < minPINLen || len(pin) > maxPINLen {
		return ErrPINInvalid.WithFields(apperr.FieldError{
			Field: field, Code: ErrPINInvalid.Code, Message: fmt.Sprintf("必須為 %d 到 %d 位半形數字", minPINLen, maxPINLen),
		})
	}
	for i := range len(pin) {
		if pin[i] < '0' || pin[i] > '9' {
			return ErrPINInvalid.WithFields(apperr.FieldError{
				Field: field, Code: ErrPINInvalid.Code, Message: fmt.Sprintf("必須為 %d 到 %d 位半形數字", minPINLen, maxPINLen),
			})
		}
	}
	return nil
}

// errUnknownJobClass 是職業代碼不存在時的錯誤（由外鍵違反轉換而來）。
func errUnknownJobClass() error {
	return ErrProfileInvalid.WithFields(apperr.FieldError{Field: "job_class_id", Code: ErrProfileInvalid.Code, Message: "必須為有效的職業代碼"})
}

// validateAvatarURL 檢查頭像連結的長度與格式，不連線。長度以字元數計，與 characters_avatar_url_ck 約束一致；
// 超過上限時讓前端提示縮短網址，其他格式不合與讀取失敗同樣是 MEDIA_IMAGE_UNREADABLE。
func validateAvatarURL(raw string) error {
	if utf8.RuneCountInString(raw) > imagefetch.MaxURLLen {
		return ErrProfileInvalid.WithFields(apperr.FieldError{
			Field: "avatar_url", Code: ErrProfileInvalid.Code, Message: fmt.Sprintf("長度不能超過 %d 個字元", imagefetch.MaxURLLen),
		})
	}
	if err := imagefetch.CheckURL(raw); err != nil {
		return avatarFetchError(err)
	}
	return nil
}

// avatarFetchError 把圖片讀取失敗轉成 avatar_url 的欄位錯誤：超過容量與其他讀取失敗使用不同的欄位錯誤碼。
func avatarFetchError(err error) error {
	cause := imagefetch.ErrUnreadable
	if errors.Is(err, imagefetch.ErrTooLarge) {
		cause = imagefetch.ErrTooLarge
	}
	return ErrProfileInvalid.WithFields(apperr.FieldError{Field: "avatar_url", Code: cause.Code, Message: cause.Message})
}

// characterPatch 是驗證並正規化過的角色部分更新欄位。
type characterPatch struct {
	name       opt.Optional[string]
	code       opt.Optional[string]
	playerCode opt.Optional[string]
	jobClassID opt.Optional[int16]
	level      opt.Optional[int16]
	isActive   opt.Optional[bool]
}

// validateCharacterPatch 檢查部分更新角色的各欄位：有傳值時皆不得為 null；
// 角色登入代碼與遊戲玩家代碼各自正規化，省略的欄位保持原值。
func validateCharacterPatch(
	name opt.Optional[string],
	code, playerCode opt.Optional[string],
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
		bad("name", "不能為 null")
	} else if v, ok := name.Value(); ok {
		trimmed := strings.TrimSpace(v)
		if utf8.RuneCountInString(v) > MaxCharacterNameLen || trimmed == "" {
			bad("name", "長度必須為 1 到 %d 個字元", MaxCharacterNameLen)
		} else {
			out.name = opt.Of(trimmed)
		}
	}
	if jobClassID.IsNull() {
		bad("job_class_id", "不能為 null")
	} else if v, ok := jobClassID.Value(); ok {
		if v < 0 {
			bad("job_class_id", "必須為有效的職業代碼")
		} else {
			out.jobClassID = opt.Of(v)
		}
	}
	if lvl.IsNull() {
		bad("level", "不能為 null")
	} else if v, ok := lvl.Value(); ok {
		if !level.Valid(v) {
			bad("level", "必須介於 %d 到 %d 之間", level.Min, level.Max)
		} else {
			out.level = opt.Of(int16(v)) //nolint:gosec // level.Valid 已限制在 1–200
		}
	}
	if isActive.IsNull() {
		bad("is_active", "不能為 null")
	} else if v, ok := isActive.Value(); ok {
		out.isActive = opt.Of(v)
	}
	if len(fields) > 0 {
		return characterPatch{}, ErrProfileInvalid.WithFields(fields...)
	}
	if code.IsNull() {
		return characterPatch{}, ErrCodeInvalid.WithFields(apperr.FieldError{
			Field: "code", Code: ErrCodeInvalid.Code, Message: "不能為 null",
		})
	}
	if v, ok := code.Value(); ok {
		norm, err := NormalizeCode(v)
		if err != nil {
			return characterPatch{}, err
		}
		out.code = opt.Of(norm)
	}
	if playerCode.IsSet() {
		raw, _ := playerCode.Value()
		norm, err := normalizePlayerCode(raw)
		if err != nil {
			return characterPatch{}, err
		}
		out.playerCode = opt.Of(norm)
	}
	return out, nil
}
