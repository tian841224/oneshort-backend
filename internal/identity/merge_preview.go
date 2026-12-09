// 用途：組成會員帳號合併預覽的角色摘要、阻擋原因與警告。

package identity

import (
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
)

// MergeCharacterSummary 是帳號合併預覽中的角色摘要。
type MergeCharacterSummary struct {
	ID         uuid.UUID
	Code       *string
	Name       string
	JobClassID int16
	Level      int16
	IsPrimary  bool
	IsActive   bool
}

// MergeAccountSummary 是帳號合併預覽中的帳號摘要。
type MergeAccountSummary struct {
	ID         uuid.UUID
	HasPIN     bool
	HasDiscord bool
	Characters []MergeCharacterSummary
}

// MergeBlocker 是阻擋帳號合併的項目。
type MergeBlocker struct {
	Code    string
	Message string
}

// MergePreview 是綁定 Discord 遇到既有帳號時的合併預覽。
type MergePreview struct {
	MergeToken    *string
	ExpiresAt     *time.Time
	SourceAccount MergeAccountSummary
	TargetAccount MergeAccountSummary
	Blockers      []MergeBlocker
	Warnings      []string
}

func summarizeCharacters(chars []sqlcgen.IdentityCharacter, accountID uuid.UUID) []MergeCharacterSummary {
	out := []MergeCharacterSummary{}
	for _, c := range chars {
		if c.AccountID != accountID {
			continue
		}
		out = append(out, MergeCharacterSummary{
			ID:         c.ID,
			Code:       c.Code,
			Name:       c.Name,
			JobClassID: c.JobClassID,
			Level:      c.Level,
			IsPrimary:  c.IsPrimary,
			IsActive:   c.DeletedAt == nil,
		})
	}
	return out
}

func buildMergeWarnings(sourceAcc sqlcgen.LockAccountsForUpdateRow, sourceChars, targetChars []MergeCharacterSummary) []string {
	warnings := []string{}
	if sourceAcc.PinHash != nil {
		warnings = append(warnings, "合併後來源帳號將無法再使用快速登入，會保留目前帳號的 PIN")
	}
	if len(sourceChars) > 0 && hasActiveCharacterSummary(targetChars) {
		warnings = append(warnings, "來源帳號的角色將併入目前帳號，主要角色維持目前帳號原本的設定")
	}
	return warnings
}

func hasActiveCharacterSummary(chars []MergeCharacterSummary) bool {
	for _, c := range chars {
		if c.IsActive {
			return true
		}
	}
	return false
}
