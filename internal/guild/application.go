// 用途：依公會最新加入方式直接入會或送出申請，審核時在同一交易檢查名額並通知申請人。

package guild

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// JoinGuild 加入公會。重送尚未審核的申請只回傳待審狀態。
func (m *Module) JoinGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID, password, clientIP string) (status domain.JoinStatus, err error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return "", err
	}
	if password != "" {
		if err := domain.ValidatePassword(password); err != nil {
			return "", err
		}
	}
	settings, err := sqlcgen.New(m.pool).GetGuildJoinSettings(ctx, guildID)
	if db.IsNoRows(err) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("guild: 讀取入會設定失敗: %w", err)
	}

	// 先預留兩層額度再比對，避免在持有帳號與公會鎖時等待 Redis 或 bcrypt。
	var verified bool
	if domain.JoinMode(settings.JoinMode) == domain.JoinModePassword && password != "" && settings.PasswordHash != nil {
		for _, limit := range []struct {
			class   ratelimit.Class
			subject string
		}{
			{ratelimit.GuildPassword, p.AccountID.String() + ":" + guildID.String()},
			{ratelimit.GuildPasswordIP, clientIP},
		} {
			d, limitErr := m.limiter.Reserve(ctx, limit.class, limit.subject)
			if limitErr != nil {
				return "", fmt.Errorf("guild: 入會限流判斷失敗: %w", limitErr)
			}
			if !d.Allowed {
				return "", apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
			}
			// 只有鎖內確認的密碼錯誤計次。下一層額度不足或設定改變也要退回。
			defer func() {
				if errors.Is(err, domain.ErrPasswordIncorrect) {
					return
				}
				if refundErr := d.Refund(context.WithoutCancel(ctx)); refundErr != nil {
					m.logger.WarnContext(ctx, "退還公會密碼限流額度失敗", "class", string(limit.class))
				}
			}()
		}
		verified, err = crypto.VerifyPassword(password, *settings.PasswordHash)
		if err != nil {
			return "", err
		}
	}
	return m.applyJoin(ctx, p, guildID, settings, password != "", verified)
}

func (m *Module) applyJoin(ctx context.Context, p principal.Principal, guildID uuid.UUID, settings sqlcgen.GetGuildJoinSettingsRow, supplied, verified bool) (domain.JoinStatus, error) {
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

		if row.JoinMode != settings.JoinMode {
			return ErrJoinSettingsChanged
		}
		var requestID uuid.UUID
		mode := domain.JoinMode(row.JoinMode)
		switch mode {
		case domain.JoinModePassword:
			if row.PasswordHash == nil || settings.PasswordHash == nil || *row.PasswordHash != *settings.PasswordHash {
				return ErrJoinSettingsChanged
			}
			if !supplied {
				return domain.ErrPasswordRequired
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
		// 預讀只用來依序鎖定帳號。取得公會鎖並驗證權限後，還要核對待審申請的申請人與預讀一致。
		q := sqlcgen.New(tx)
		expected, err := q.FindPendingGuildApplicant(ctx, sqlcgen.FindPendingGuildApplicantParams{GuildID: guildID, ID: requestID})
		var related []uuid.UUID
		if err == nil {
			related = []uuid.UUID{expected}
		} else if !db.IsNoRows(err) {
			return fmt.Errorf("guild: 預讀入會申請人失敗: %w", err)
		}
		row, fresh, err := m.lockGuild(ctx, tx, p, guildID, related...)
		if err != nil {
			return err
		}
		role, err := lockCallerRole(ctx, q, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(fresh), role); err != nil {
			return err
		}
		applicant, err := q.GetPendingGuildJoinRequestForUpdate(ctx, sqlcgen.GetPendingGuildJoinRequestForUpdateParams{
			GuildID: guildID, ID: requestID,
		})
		if db.IsNoRows(err) || (err == nil && applicant != expected) {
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
			GuildID: guildID, ID: requestID, Status: string(action.Decision()), Reason: reason, DecidedBy: fresh.AccountID, DecidedAt: m.clock.Now().UTC(),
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
