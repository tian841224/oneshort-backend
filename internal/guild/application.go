// 用途：依公會最新加入方式直接入會或送出申請，審核時在同一交易檢查名額並通知申請人。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// JoinGuild 加入公會。重送尚未審核的申請只回傳待審狀態。
func (m *Module) JoinGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID, password string) (domain.JoinStatus, error) {
	if password != "" {
		if err := domain.ValidatePassword(password); err != nil {
			return "", err
		}
	}
	var out domain.JoinStatus
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		role, err := lockCallerRole(ctx, q, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.CanJoin(actorOf(fresh), role); err != nil {
			return err
		}

		var verified bool
		var requestID uuid.UUID
		mode := domain.JoinMode(row.JoinMode)
		switch mode {
		case domain.JoinModePassword:
			if password == "" {
				return domain.ErrPasswordRequired
			}
			if row.PasswordHash == nil {
				return domain.ErrPasswordIncorrect
			}
			verified, err = crypto.VerifyPassword(password, *row.PasswordHash)
			if err != nil {
				return err
			}
		case domain.JoinModeApproval:
			requestID, err = uuid.NewV7()
			if err != nil {
				return fmt.Errorf("guild: 產生入會申請 ID 失敗: %w", err)
			}
		}
		var count int32
		if row.Capacity != nil && mode != domain.JoinModeApproval {
			count, err = q.CountGuildMembers(ctx, guildID)
			if err != nil {
				return fmt.Errorf("guild: 計算成員數失敗: %w", err)
			}
		}
		agg := rehydrateGuild(row)
		status, err := agg.RequestJoin(fresh.AccountID, requestID, verified, count)
		if err != nil {
			return err
		}
		now := m.clock.Now().UTC()
		if status == domain.JoinPending {
			n, err := q.InsertGuildJoinRequest(ctx, sqlcgen.InsertGuildJoinRequestParams{
				ID: requestID, GuildID: guildID, AccountID: fresh.AccountID, CreatedAt: now,
			})
			if err != nil {
				return fmt.Errorf("guild: 新增入會申請失敗: %w", err)
			}
			if n == 0 {
				out = status
				return nil
			}
		} else {
			if err := insertMember(ctx, q, guildID, fresh.AccountID, now); err != nil {
				return err
			}
			if err := q.CancelGuildJoinRequests(ctx, sqlcgen.CancelGuildJoinRequestsParams{
				GuildID: guildID, AccountID: &fresh.AccountID, DecidedAt: now,
			}); err != nil {
				return fmt.Errorf("guild: 取消已加入者的待審申請失敗: %w", err)
			}
		}
		if err := m.publish(ctx, tx, agg.PullEvents(), nil); err != nil {
			return err
		}
		out = status
		return nil
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

// ReviewJoinRequest 僅處理指定公會內的待審申請，申請人與審核者都由伺服器決定。
func (m *Module) ReviewJoinRequest(ctx context.Context, p principal.Principal, guildID, requestID uuid.UUID, action domain.ReviewAction, reason *string) error {
	if !action.Valid() {
		return domain.ErrInvalid
	}
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		role, err := lockCallerRole(ctx, q, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.CanReviewJoinRequests(actorOf(fresh), role); err != nil {
			return err
		}
		applicant, err := q.GetPendingGuildJoinRequestForUpdate(ctx, sqlcgen.GetPendingGuildJoinRequestForUpdateParams{
			GuildID: guildID, ID: requestID,
		})
		if db.IsNoRows(err) {
			return domain.ErrJoinRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("guild: 鎖定入會申請失敗: %w", err)
		}
		var count int32
		if row.Capacity != nil && action == domain.ReviewAccept {
			count, err = q.CountGuildMembers(ctx, guildID)
			if err != nil {
				return fmt.Errorf("guild: 計算成員數失敗: %w", err)
			}
		}
		agg := rehydrateGuild(row)
		if err := agg.ReviewJoinRequest(requestID, applicant, action, reason, count); err != nil {
			return err
		}
		decidedAt, err := q.UpdateGuildJoinRequest(ctx, sqlcgen.UpdateGuildJoinRequestParams{
			GuildID: guildID, ID: requestID, Status: action.Decision(), Reason: reason, DecidedBy: fresh.AccountID, DecidedAt: m.clock.Now().UTC(),
		})
		if db.IsNoRows(err) {
			return domain.ErrJoinRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("guild: 寫入審核結果失敗: %w", err)
		}
		if action == domain.ReviewAccept {
			if err := insertMember(ctx, q, guildID, applicant, decidedAt); err != nil {
				return err
			}
		}
		return m.publish(ctx, tx, agg.PullEvents(), nil)
	})
}
