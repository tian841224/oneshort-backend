// 用途：登入用例共用的角色選取與會員 session 建立，維持一致的有效期與連線資訊處理。

package identity

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// LoginCharacter 是登入或升級成功後使用的角色摘要。
type LoginCharacter struct {
	ID         uuid.UUID
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
}

func (c *LoginCharacter) id() *uuid.UUID {
	if c == nil {
		return nil
	}
	return &c.ID
}

type memberSession struct {
	id                uuid.UUID
	tokenHash         []byte
	createdAt         time.Time
	expiresAt         time.Time
	absoluteExpiresAt time.Time
	userAgent         *string
	ip                *netip.Addr
}

func newMemberSession(id uuid.UUID, tokenHash []byte, userAgent string, ip netip.Addr, now time.Time) memberSession {
	return memberSession{
		id:                id,
		tokenHash:         tokenHash,
		createdAt:         now,
		expiresAt:         now.Add(memberSessionWindow),
		absoluteExpiresAt: now.Add(memberSessionAbsoluteMax),
		userAgent:         truncateUserAgent(userAgent),
		ip:                validIP(ip),
	}
}

func (s memberSession) insert(ctx context.Context, q *sqlcgen.Queries, accountID uuid.UUID, characterID *uuid.UUID) error {
	return q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
		ID:                 s.id,
		TokenHash:          s.tokenHash,
		AccountID:          accountID,
		CurrentCharacterID: characterID,
		CreatedAt:          s.createdAt,
		ExpiresAt:          s.expiresAt,
		AbsoluteExpiresAt:  &s.absoluteExpiresAt,
		UserAgent:          s.userAgent,
		Ip:                 s.ip,
	})
}

// finishGuestUpgrade 讓快速登入和 Discord 使用相同的角色寫入與 session 輪替。
// 撞碼、職業不存在或舊 session 已撤銷都須回滾整筆升級。
func (s memberSession) finishGuestUpgrade(ctx context.Context, q *sqlcgen.Queries, oldSessionID uuid.UUID, ch sqlcgen.UpgradeGuestCharacterParams) ([]uuid.UUID, error) {
	if err := checkPlayerCodeAvailable(ctx, q, ch.PlayerCode); err != nil {
		return nil, err
	}
	n, err := q.UpgradeGuestCharacter(ctx, ch)
	if mapped := mapCharacterConstraintErr(err); mapped != nil {
		return nil, mapped
	}
	if err != nil {
		return nil, fmt.Errorf("identity: 升級訪客角色失敗: %w", err)
	}
	if n != 1 {
		return nil, fmt.Errorf("identity: 升級訪客角色預期影響 1 筆，實際為 %d 筆", n)
	}
	// 升級後帳號沿用原 ID，任何殘留的訪客 session 都可能取得會員權限。
	revoked, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
		AccountID: ch.AccountID, RevokedAt: &s.createdAt,
	})
	if err != nil {
		return nil, fmt.Errorf("identity: 撤銷訪客 session 失敗: %w", err)
	}
	if !slices.Contains(revoked, oldSessionID) {
		return nil, apperr.ErrSessionRequired
	}
	if err := s.insert(ctx, q, ch.AccountID, &ch.ID); err != nil {
		return nil, fmt.Errorf("identity: 建立升級後的 session 失敗: %w", err)
	}
	return revoked, nil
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
