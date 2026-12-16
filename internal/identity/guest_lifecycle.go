// 用途：在呼叫端的帳號交易中結束一次性訪客身分，登入舊會員時提供單次提示。
package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// GuestEndResult 只回報訪客這次離開的結果，不保存於登入的會員帳號。
type GuestEndResult struct {
	LeftParty             bool
	CancelledApplications int
}

// endCaller 結束已鎖定的舊身分。會員只撤銷本次登入，訪客則撤銷帳號的全部 session。
func (m *Module) endCaller(ctx context.Context, tx db.Tx, sessionID, accountID uuid.UUID, kind principal.Kind, now time.Time) (*GuestEndResult, []uuid.UUID, error) {
	if kind == principal.KindGuest {
		return m.endGuest(ctx, tx, accountID, now)
	}
	n, err := sqlcgen.New(tx).RevokeSession(ctx, sqlcgen.RevokeSessionParams{ID: sessionID, AccountID: accountID, RevokedAt: &now})
	if err != nil {
		return nil, nil, fmt.Errorf("identity: 撤銷呼叫端 session 失敗: %w", err)
	}
	if n == 0 {
		return nil, nil, nil
	}
	return nil, []uuid.UUID{sessionID}, nil
}

// 訪客過期後保留角色到清除期限。舊的過期紀錄也可能仍有待釋放的隊伍資格。
func (m *Module) endGuest(ctx context.Context, tx db.Tx, accountID uuid.UUID, now time.Time) (*GuestEndResult, []uuid.UUID, error) {
	q := sqlcgen.New(tx)
	revoked, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{AccountID: accountID, RevokedAt: &now})
	if err != nil {
		return nil, nil, fmt.Errorf("identity: 撤銷訪客 session 失敗: %w", err)
	}
	if err := q.ExpireGuestAccount(ctx, sqlcgen.ExpireGuestAccountParams{ID: accountID, ExpiredAt: &now}); err != nil {
		return nil, nil, fmt.Errorf("identity: 標記訪客過期失敗: %w", err)
	}
	var result GuestEndResult
	if m.parties != nil {
		result.LeftParty, result.CancelledApplications, err = m.parties.OnGuestExpired(ctx, tx, accountID)
		if err != nil {
			return nil, nil, fmt.Errorf("identity: 結束訪客隊伍身分失敗: %w", err)
		}
	}
	if m.messaging != nil {
		if err := m.messaging.LeaveDirectRooms(ctx, tx, accountID); err != nil {
			return nil, nil, fmt.Errorf("identity: 結束訪客私訊失敗: %w", err)
		}
	}
	return &result, revoked, nil
}
