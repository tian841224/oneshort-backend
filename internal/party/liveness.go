// 用途：確認目前帳號仍在隊伍中，依房間規則解除閒置狀態。

package party

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// ConfirmLiveness 只更新活動與隊伍狀態，保留隊長的手動隱藏。
func (m *Module) ConfirmLiveness(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		party, err := m.lockPartySet(ctx, tx, []uuid.UUID{id}, id, fresh.AccountID)
		if errors.Is(err, ErrNotFound) {
			return domain.ErrIdleActionExpired
		}
		if err != nil {
			return err
		}
		access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: id, AccountID: fresh.AccountID})
		if err != nil {
			return err
		}
		if party.Status == string(domain.StatusClosed) || !access.IsMember {
			return domain.ErrIdleActionExpired
		}
		if !party.Policy.CanConfirmLiveness(access.IsMember, access.IsLeader) {
			return apperr.ErrForbidden
		}
		_, err = m.finishPartyChange(ctx, tx, party, nil, m.clock.Now())
		return err
	})
}
