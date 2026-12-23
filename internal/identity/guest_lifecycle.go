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

// endCaller 在資料庫結束已鎖定的舊身分。會員沒有需要結束的資料，登入在提交後才從 Redis 撤銷。
func (m *Module) endCaller(ctx context.Context, tx db.Tx, p principal.Principal, now time.Time) (*GuestEndResult, error) {
	if !p.IsGuest() {
		return nil, nil
	}
	return m.endGuest(ctx, tx, p.AccountID, now)
}

// endGuest 只處理資料庫，呼叫端須在提交後撤銷帳號的全部 session。
// 訪客過期後保留角色到清除期限。舊的過期紀錄也可能仍有待釋放的隊伍資格。
func (m *Module) endGuest(ctx context.Context, tx db.Tx, accountID uuid.UUID, now time.Time) (*GuestEndResult, error) {
	if err := sqlcgen.New(tx).ExpireGuestAccount(ctx, sqlcgen.ExpireGuestAccountParams{ID: accountID, ExpiredAt: &now}); err != nil {
		return nil, fmt.Errorf("identity: 標記訪客過期失敗: %w", err)
	}
	var (
		result GuestEndResult
		err    error
	)
	if m.parties != nil {
		result.LeftParty, result.CancelledApplications, err = m.parties.OnGuestExpired(ctx, tx, accountID)
		if err != nil {
			return nil, fmt.Errorf("identity: 結束訪客隊伍身分失敗: %w", err)
		}
	}
	if m.messaging != nil {
		if err := m.messaging.LeaveDirectRooms(ctx, tx, accountID); err != nil {
			return nil, fmt.Errorf("identity: 結束訪客私訊失敗: %w", err)
		}
	}
	return &result, nil
}
