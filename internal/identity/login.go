// 用途：登入用例共用的角色選取與會員 session 建立，維持一致的有效期與連線資訊處理。

package identity

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
)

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
