// 用途：登入用例共用的角色選取與會員 session 建立，維持一致的有效期與連線資訊處理。

package identity

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// LoginCharacter 是登入或升級成功後使用的角色摘要。
type LoginCharacter struct {
	ID         uuid.UUID
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
}

func newMemberSession(accountID uuid.UUID, character *LoginCharacter, tokenHash []byte, userAgent string, ip netip.Addr, now time.Time) newSession {
	absoluteExpiresAt := now.Add(memberSessionAbsoluteMax)
	s := newSession{
		accountID:         accountID,
		kind:              principal.KindMember,
		tokenHash:         tokenHash,
		createdAt:         now,
		expiresAt:         now.Add(memberSessionWindow),
		absoluteExpiresAt: &absoluteExpiresAt,
		userAgent:         userAgent,
		ip:                ip,
	}
	if character != nil {
		s.characterID = character.ID
	}
	return s
}

// upgradeGuestCharacter 讓快速登入和 Discord 使用相同的角色寫入。撞碼或職業不存在都須回滾整筆升級。
func upgradeGuestCharacter(ctx context.Context, q *sqlcgen.Queries, ch sqlcgen.UpgradeGuestCharacterParams) error {
	if err := checkPlayerCodeAvailable(ctx, q, ch.PlayerCode); err != nil {
		return err
	}
	n, err := q.UpgradeGuestCharacter(ctx, ch)
	if mapped := mapCharacterConstraintErr(err); mapped != nil {
		return mapped
	}
	if err != nil {
		return fmt.Errorf("identity: 升級訪客角色失敗: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("identity: 升級訪客角色預期影響 1 筆，實際為 %d 筆", n)
	}
	return nil
}

// pickLoginCharacter 選出登入後的目前角色，沒有可用角色時回傳 nil，仍可登入。
func pickLoginCharacter(chars []sqlcgen.IdentityCharacter, accountID uuid.UUID) *LoginCharacter {
	c := pickPrimaryOrFirstActiveCharacter(chars, accountID)
	if c == nil {
		return nil
	}
	return &LoginCharacter{ID: c.ID, PlayerCode: c.PlayerCode, Name: c.Name, JobClassID: c.JobClassID, Level: c.Level}
}

func pickPrimaryOrFirstActiveCharacter(chars []sqlcgen.IdentityCharacter, accountID uuid.UUID) *sqlcgen.IdentityCharacter {
	var first *sqlcgen.IdentityCharacter
	for i := range chars {
		c := &chars[i]
		if c.AccountID != accountID || c.DeletedAt != nil {
			continue
		}
		if c.IsPrimary {
			return c
		}
		if first == nil || c.CreatedAt.Before(first.CreatedAt) || (c.CreatedAt.Equal(first.CreatedAt) && c.ID.String() < first.ID.String()) {
			first = c
		}
	}
	return first
}
