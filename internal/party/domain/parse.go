// 用途：把外部輸入（HTTP 邊界的字串）轉成領域列舉型別；這是列舉值唯一的驗證處，HTTP 不另外寫死合法值。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

func invalidEnum(field, msg string) error {
	return ErrInvalid.WithFields(apperr.FieldError{Field: field, Code: ErrInvalid.Code, Message: msg})
}

// ParseKind 轉換隊伍種類。
func ParseKind(raw string) (Kind, error) {
	if k := Kind(raw); k.Valid() {
		return k, nil
	}
	return "", invalidEnum("kind", "種類必須是 STANDARD 或 QUICK")
}

// ParseScope 轉換隊伍範圍。
func ParseScope(raw string) (Scope, error) {
	if s := Scope(raw); s.Valid() {
		return s, nil
	}
	return "", invalidEnum("scope", "範圍必須是 PUBLIC 或 GUILD")
}

// ParseType 轉換目標類型。
func ParseType(raw string) (Type, error) {
	if t := Type(raw); t.Valid() {
		return t, nil
	}
	return "", invalidEnum("type", "類型必須是 BOSS、GROUP 或 TRAINING")
}

// ParseStatus 轉換隊伍狀態。
func ParseStatus(raw string) (Status, error) {
	if s := Status(raw); s.Valid() {
		return s, nil
	}
	return "", invalidEnum("status", "狀態必須是 RECRUITING、ACTIVE、HIDDEN 或 CLOSED")
}
